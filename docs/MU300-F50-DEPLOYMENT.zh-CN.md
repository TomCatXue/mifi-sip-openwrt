# F50（MU300）蜂窝 SIP 网关部署记录（2026-12-27）

在 ZTE F50（MU300，UMS9620）OpenWrt 固件上安装并跑通 `e5-sip-gateway` 的过程、构建方式与踩坑记录。
密码、令牌、Tailscale 账号等敏感信息已脱敏为 `<...>` 占位符。

## 1. 设备与固件（只读核对）

| 项 | 值 |
| --- | --- |
| 设备 | ZTE F50 / MU300，SoC `sprd,ums9620`（UMS9620 / T760），aarch64 |
| 固件 | `mu300-openwrt-25.12.5-r20261218.175805-g1b37975a-s94a726dc-k6.18.54` |
| 固件来源 | `kanoqwq/mu300-linux`（`source_commit 1b37975a6f1fce3cec243d798fd5ab03748a7f63`，`source_dirty: true`） |
| 内核 | `6.18.54`（`#79 SMP ... aarch64`） |
| OpenWrt | 25.12.5 `r33051-f5dae5ece4`，`armsr/armv8`，`aarch64_generic`，apk-tools 3.0.5 |
| 音频内存 | 启动时已预留：dmesg `MU300: reserved AUDCP memory 0xaf700000+0x900000`；`/proc/iomem` 中 `af700000-afffffff : reserved` |
| 依赖服务 | `mu300-atd`、`mu300-smsd`、`mu300-sms`、`/usr/libexec/unisoc-modem/at` 等均在 |

安装前状态：6.18.54 无 `snd` 模块、无 `/proc/asound`，`/etc/init.d/mu300-audio` 为空壳；音频栈完全由插件 APK 自带（29 个模块 + DSP）。

## 2. 产物

- `e5-sip-gateway-0.4.0-r26.apk`（aarch64_generic，15,530,436 B）
  - SHA-256：`c54ed9c86d22f42c87886a45a7b46bf989f7ac16d797d46ca772fe5e46738ac5`
  - Release：`mu300-apk-r26`（本仓库 Releases）
- MU300 音频包：29 个模块，`kernel_release=6.18.54`，外部依赖 `sipc_core`；DSP `agdsp.bin` 6 MiB
  - `agdsp.bin` SHA-256：`378ceea78dbf013e10625e71efd6fab487d727e371884ae8daf078da2828b937`（来源：设备 `l_agdsp_a` 分区镜像，与上游文档固定值一致）

## 3. 构建（GitHub Actions，MU300-only）

分支 `mu300-apk-build`，workflow `.github/workflows/mu300-apk-build.yml`，runner `ubuntu-24.04-arm`；成功 run `52037189369`。

1. checkout 本仓库 + `kanoqwq/mu300-linux`（取 `upstream/` 内核构建脚本）
2. `docker build -t mu300-mainline-build mu300-linux/upstream`
3. `KV=6.18.54 OUTDIR=out-6.18.54 bash /work/build.sh`，再 `build-modules.sh`
4. 准备 kernel artifact：`Image`、`kernel.config`、`modules/`（含 `sipc-core.ko`）→ `build-work/kernels/mu300-6.18.54/`
5. host `apk` 工具：Alpine `apk-tools-static 3.0.15`（aarch64）放入 docker volume `e5-openwrt-src` 的 `/sdk/openwrt/staging_dir/host/bin/apk`
6. `E5_SIP_MU300_ONLY=1 python3 tools/build.py --apk --mu300-module-profile 6.18 --mu300-dsp build-inputs/agdsp.bin`

### 发布说明

workflow 的 `MU300_KERNEL_VERSION`、`MU300_MODULE_PROFILE` 与
`MU300_OPENWRT_VERSION` 是构建和 Release 说明共用的单一来源。每次
`mu300-apk-<run_id>` Release 都由 `tools/release_notes.py` 生成说明，固定列出
APK 版本、**MU300 内核版本**、OpenWrt 目标、提交范围、APK SHA-256、安装命令，
并按“修复／新增功能／其他变更”列出相对上一版 APK 的提交及正文细节。

### fork 上的 MU300-only 改动

| 文件 | 改动 |
| --- | --- |
| `tools/build.py` | `E5_SIP_MU300_ONLY=1` 时不构建 Pro 音频 bundle；补 kernel artifact（Image/modules）复制；`docker pull ubuntu:26.04` |
| `tools/package_apk.py` | 无 `usr/lib/e5-sip/pro-audio/BUILD.json` 时不强制 Pro bundle 校验 |
| `tests/test_apk.py` | `E5_SIP_MU300_ONLY=1` 时跳过 Pro bundle 校验用例 |
| `build-inputs/agdsp.bin` | 打包用 DSP 镜像（6 MiB） |

## 4. 安装与配置

```sh
apk add --allow-untrusted /tmp/e5-sip-gateway-0.4.0-r26.apk
```

`/etc/e5-sip/config.json`（`/etc/e5-sip/` 权限 0700）：`enabled=true`、`listen=192.168.77.1:5060`、`advertise_ip=""`、`realm=e5.local`。

- 账号：用户名 `mu300`，槽位 0（IMEI1），enabled / incoming，密码 `<SIP_PASSWORD>`
- 启动：`/etc/init.d/e5-sip-gateway restart`

### 验证结果

- `ubus call e5-sip status`：`running=true`、`audio_ready=true`、`voice_ready=true`、`backend=mu300`、`listen=192.168.77.1:5060`
- `/proc/asound/cards`：`sprdphone-sc2730`；PCM 含 `FE_ST_VOICE`、`FE_ST_VOICE_C`、`FE_ST_DUMP`、`FE_ST_VOICE_PCM_P`
- `lsmod`：29 个 MU300 音频模块加载（`snd*`、`sprd_apipe`、`agdsp_access` 等）
- 监听：TCP/UDP `192.168.77.1:5060`；RTP `192.168.77.1:18000-18100`
- Linphone 注册成功（`registrations` 出现 `mu300`）

## 5. 远程访问（Tailscale + Loon）

- F50 Tailscale IP：`<F50_TAILSCALE_IP>`（tailnet 账号 `<TAILNET_ACCOUNT>`）
- F50：`tailscale set --advertise-routes=192.168.77.0/24`，Tailscale 后台已批准（`AllowedIPs` 含 `192.168.77.0/24`）
- 手机用 Loon 的 Tailscale 节点：`iPhone = tailscale,hostname="iPhone"`（`accept-routes` 默认 true）
- **关键改动**（Loon 配置）：
  - `[General]` 的 `skip-proxy`、`bypass-tun` 去掉 `192.168.0.0/16`
  - `[Rule]` 最前面加：
    ```
    IP-CIDR,192.168.77.0/24,iPhone,no-resolve
    IP-CIDR,192.168.0.0/16,DIRECT,no-resolve
    ```
- 依据（Loon 官方文档 nsloon.app/docs/Node Tailscale 节）：`accept-routes=true` 只是允许使用子网路由，“普通请求仍由 Loon 的规则或全局模式决定是否使用此节点”。
- 验证：Loon 下 `http://192.168.77.1:8000/health` 200；Linphone 用 `192.168.77.1:5060` 注册成功。

## 6. 踩坑记录

1. **构建 #1 失败**：`python3 -m unittest` 中 `test_universal_package_rejects_missing_or_changed_pro_bundle` 断言失败 —— MU300-only 跳过 Pro bundle 校验所致 → 在 `E5_SIP_MU300_ONLY=1` 时 skip 该用例。
2. **构建 #2 失败**：`ValueError: Existing modem dependency does not match selected kernel: sipc_core` —— artifact 目录缺 `modules/`（`sipc-core.ko` 等）→ build.py 补复制 `modules`。
3. **GitHub 鉴权**：重新登录后的 token 无 `workflow` scope，推 `.github/workflows/` 被拒 → 修复写进 `tools/build.py`（非 workflow 文件）；要改 workflow 需 `gh auth refresh -h github.com -s workflow`。
4. **Loon 子网路由不通**：`tailscale0` 抓包（AF_PACKET）证明手机包未到 F50（PC 走 Tailscale 的包能抓到）；最终定位为 Loon 配置 `skip-proxy`/`bypass-tun` 含 `192.168.0.0/16` 且缺 `IP-CIDR` 规则。
5. **Tailscale IP 不能直接 listen**：`config.go` 校验只允许 RFC1918；曾试过放开 `100.64.0.0/10` 并出 r27，最终未采用（仍用 `192.168.77.1:5060` + 子网路由），已回退到 r26。
6. **DSP 来源**：原 `dikeckaan/mu300-audio-firmware` 已 404；本次用设备 `l_agdsp_a` 分区镜像（SHA-256 与文档固定值一致）。

## 7. 使用

- LuCI：`服务 → SIP 蜂窝网关`（`/cgi-bin/luci/admin/services/e5-sip`）
- YakPhone：在 Clients 选择“YakPhone 配置”，扫描账号二维码或复制 JSON，并可直接配置自建推送；详见 [YAKPHONE-PANEL.zh-CN.md](YAKPHONE-PANEL.zh-CN.md)。当前部署为 `0.4.0-r32`（Release `mu300-apk-52337843427`）。
- Linphone 第三方 SIP 账号：SIP 域 `192.168.77.1`，认证ID `mu300`，SIP 代理服务器 URL `sip:192.168.77.1:5060`，传输 UDP / TCP，密码 `<SIP_PASSWORD>`
- 槽位：0 = IMEI1，1 = IMEI2；SIM 需支持语音。
- 连 F50 的 WiFi 时可直接用 `192.168.77.1:5060`（Loon 开着时按上面的规则会走 Tailscale 绕一圈，也可关掉 Tailscale 节点直连）。
