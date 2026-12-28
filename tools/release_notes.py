#!/usr/bin/env python3
"""Generate release notes with explicit kernel and change details."""
import argparse
from dataclasses import dataclass
import hashlib
from pathlib import Path
import re
import subprocess


@dataclass(frozen=True)
class CommitNote:
    sha: str
    subject: str
    body: str


def parse_commit_log(raw):
    commits = []
    for record in raw.split('\x1e'):
        record = record.strip('\r\n')
        if not record:
            continue
        fields = record.split('\x1f', 2)
        if len(fields) != 3:
            continue
        sha, subject, body = (field.strip() for field in fields)
        if sha and subject:
            commits.append(CommitNote(sha, subject, body))
    return commits


def collect_commits(root, commit, previous=None):
    root = Path(root)

    def valid(ref):
        return subprocess.run(
            ['git', '-C', str(root), 'cat-file', '-e', ref + '^{commit}'],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        ).returncode == 0

    if not valid(commit):
        raise ValueError('Unknown git commit: ' + commit)
    revision, limit = commit, ['-n', '1']
    if previous and valid(previous):
        ancestor = subprocess.run(
            ['git', '-C', str(root), 'merge-base', '--is-ancestor', previous, commit],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        if ancestor.returncode == 0:
            revision, limit = previous + '..' + commit, []
    output = subprocess.check_output(
        [
            'git', '-C', str(root), 'log', '--reverse', '--no-merges',
            '--format=%x1e%h%x1f%s%x1f%b', *limit, revision, '--',
            '.', ':(exclude)docs', ':(exclude).github',
        ],
        text=True,
    )
    return parse_commit_log(output)


def classify(subject):
    match = re.match(r'^(fix|feat)(?:\([^)]*\))?!?:\s*(.+)$', subject, re.IGNORECASE)
    if not match:
        return 'other', subject
    return match.group(1).lower(), match.group(2)


def render_release_notes(
    apk,
    kernel_version,
    module_profile,
    openwrt_version,
    dsp,
    commit,
    repo,
    commits,
    previous_commit='',
):
    apk = Path(apk)
    match = re.fullmatch(r'e5-sip-gateway-(.+)\.apk', apk.name)
    if not match:
        raise ValueError('Unexpected APK filename: ' + apk.name)
    payload = apk.read_bytes()
    digest = hashlib.sha256(payload).hexdigest()
    short_commit = commit[:7]
    commit_url = 'https://github.com/' + repo + '/commit/' + commit

    lines = [
        '## 版本与内核',
        '- APK：`' + apk.name + '`',
        '- 软件版本：`' + match.group(1) + '`',
        '- **MU300 内核：`' + kernel_version + '`**（Image、kernel.config、内核模块）',
        '- 模块 profile：`' + module_profile + '`',
        '- OpenWrt 目标：`' + openwrt_version + ' / aarch64_generic`',
        '- DSP：`' + dsp + '`（已打包）',
        '- 构建提交：[`' + short_commit + '`](' + commit_url + ')',
    ]
    if previous_commit:
        lines.append(
            '- 变更范围：`' + previous_commit[:7] + '..' + short_commit + '`'
        )
    lines.extend([
        '- APK 大小：`' + str(len(payload)) + '` 字节',
        '- SHA-256：`' + digest + '`',
        '',
        '## 本次修复与功能变更',
    ])

    groups = {'fix': [], 'feat': [], 'other': []}
    for item in commits:
        kind, subject = classify(item.subject)
        groups[kind].append((item, subject))
    headings = {
        'fix': '### 修复',
        'feat': '### 新增功能',
        'other': '### 其他变更',
    }
    wrote_change = False
    for kind in ('fix', 'feat', 'other'):
        if not groups[kind]:
            continue
        if wrote_change:
            lines.append('')
        wrote_change = True
        lines.append(headings[kind])
        for item, subject in groups[kind]:
            lines.append('- `' + item.sha + '` ' + subject)
            body = item.body.replace('\\r\\n', '\n').replace('\\n', '\n')
            detail_lines = [
                line.strip()[2:].strip() if line.strip().startswith('- ') else line.strip()
                for line in body.splitlines()
                if line.strip()
                and not re.match(r'^(Co-authored-by|Signed-off-by):', line.strip())
            ]
            for detail in detail_lines:
                lines.append('  - ' + detail)
    if not wrote_change:
        lines.append('- 本次未检测到代码修复或功能变更（仅构建或发布配置更新）。')

    lines.extend([
        '',
        '## 验证状态',
        '- 自动构建已执行 Go 竞态测试、`go vet`、前端/API 回归和 APK 打包。',
        '- 真机升级与短信/通话结果以设备实测记录为准。',
        '',
        '## 安装',
        '```sh',
        'apk add --allow-untrusted ' + apk.name,
        '```',
        '',
    ])
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--root', type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument('--apk', type=Path, required=True)
    parser.add_argument('--kernel-version', required=True)
    parser.add_argument('--module-profile', default='6.18')
    parser.add_argument('--openwrt-version', default='25.12.5')
    parser.add_argument('--dsp', default='agdsp.bin')
    parser.add_argument('--commit', required=True)
    parser.add_argument('--previous-commit', default='')
    parser.add_argument('--repo', required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()

    commits = collect_commits(args.root, args.commit, args.previous_commit or None)
    notes = render_release_notes(
        args.apk,
        args.kernel_version,
        args.module_profile,
        args.openwrt_version,
        args.dsp,
        args.commit,
        args.repo,
        commits,
        args.previous_commit,
    )
    args.output.write_text(notes, encoding='utf-8')


if __name__ == '__main__':
    main()
