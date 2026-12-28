from pathlib import Path
import runpy
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
release_notes = runpy.run_path(str(ROOT / 'tools/release_notes.py'))


class ReleaseNotes(unittest.TestCase):
    def test_groups_fixes_and_features_with_details(self):
        raw = (
            '\x1eabc1234\x1ffix: always push incoming SMS\x1f'
            'Keep APNs enabled even with an older SIP registration.\\n'
            '- Reject stale SIP bindings.\x1f'
            '\x1edef5678\x1ffeat(delivery): show kernel version\x1f'
        )
        commits = release_notes['parse_commit_log'](raw)
        with tempfile.TemporaryDirectory() as directory:
            apk = Path(directory) / 'e5-sip-gateway-0.4.0-r32.apk'
            apk.write_bytes(b'fixture-apk')
            notes = release_notes['render_release_notes'](
                apk,
                '6.18.54',
                '6.18',
                '25.12.5',
                'agdsp.bin',
                'abcdef0123456789',
                'TomCatXue/mifi-sip-openwrt',
                commits,
                '1234567890',
            )
        self.assertIn('**MU300 内核：`6.18.54`**', notes)
        self.assertIn('### 修复', notes)
        self.assertIn('always push incoming SMS', notes)
        self.assertIn('Keep APNs enabled even with an older SIP registration.', notes)
        self.assertIn('Reject stale SIP bindings.', notes)
        self.assertNotIn('\\n', notes)
        self.assertIn('### 新增功能', notes)
        self.assertIn('show kernel version', notes)
        self.assertIn('`1234567..abcdef0`', notes)

    def test_empty_change_range_has_explicit_fallback(self):
        with tempfile.TemporaryDirectory() as directory:
            apk = Path(directory) / 'e5-sip-gateway-0.4.0-r33.apk'
            apk.write_bytes(b'fixture-apk')
            notes = release_notes['render_release_notes'](
                apk,
                '6.18.54',
                '6.18',
                '25.12.5',
                'agdsp.bin',
                'abcdef0123456789',
                'TomCatXue/mifi-sip-openwrt',
                [],
            )
        self.assertIn('未检测到代码修复或功能变更', notes)
        self.assertIn('apk add --allow-untrusted e5-sip-gateway-0.4.0-r33.apk', notes)


if __name__ == '__main__':
    unittest.main()
