# YakPhone 扫码与自建推送配置

## 入口

在 LuCI 打开“服务 → SIP 蜂窝网关 → Clients”，可使用以下两个入口：

- 账号行的“扫描绑定”：弹窗顶部可切换 Linphone / YakPhone。
- Clients 工具栏的“YakPhone 配置”：直接打开首个启用账号的 YakPhone 配置页。

YakPhone 页面显示当前已启用账号、服务器、端口、UDP/TCP 传输和二维码，并提供：

- “复制 JSON”：复制完整的 `yakphone.sip-account` 账号 JSON；
- “保存 QR 图片”：保存二维码 PNG；
- “重新生成”：按当前传输协议重新生成账号二维码与 JSON；
- “YakPhone 自建推送”：粘贴 YakPhone 导出的推送 JSON，保存并启用、停用或发送唤醒测试。

账号二维码和 JSON 从 90 秒开始逐秒倒计时，归零后自动隐藏并清空，防止凭据长期
停留在页面上。

## 账号二维码格式

二维码与“账号 JSON”内容一致，类型为 `yakphone.sip-account`，版本为 `1`。
字段来自 YakPhone 1.8 IPA 中的账号导入实现；仅 `server` 与 `username` 为必填，
本插件会显式写入以下局域网配置：

```json
{
  "type": "yakphone.sip-account",
  "version": 1,
  "account": {
    "name": "mu300",
    "server": "192.168.77.1",
    "port": 5060,
    "transport": "UDP",
    "username": "mu300",
    "password": "<SIP_PASSWORD>",
    "displayName": "mu300",
    "expires": 300,
    "isEnabled": true,
    "randomContactUsername": false,
    "dtmfMode": "auto",
    "customSIPHeaders": [],
    "srtpMode": "none",
    "disableVideo": true,
    "enabledAudioCodecs": ["PCMU"],
    "outboundProxy": null,
    "outboundProxy2": null,
    "mediaNATMode": "auto",
    "stunServer": null,
    "turnServer": null,
    "turnUsername": null,
    "turnPassword": null,
    "forceRelayOnWifi": false,
    "callerIDMode": "default",
    "callerIDHeader": "p_preferred_identity",
    "preferredIdentity": null,
    "clientCertPEM": null,
    "caCertPEM": null
  }
}
```

服务器地址优先取“通告地址”，否则取 SIP 监听地址的主机部分；端口和账号密码
来自当前已启用的网关账号。与 Linphone 临时配置链接不同，YakPhone 二维码直接
包含 SIP 凭据，因此页面会警告只能交给受信任设备，且不会把完整 JSON 写入日志。

## 自建推送配置

“YakPhone 自建推送”接收 YakPhone 导出的以下字段：

```json
{
  "alert_token": "<ORDINARY_APNS_TOKEN>",
  "endpoint": "https://api.push.apple.com",
  "environment": "production",
  "push_secret": "<32_BYTE_BASE64_SECRET>",
  "token": "<VOIP_APNS_TOKEN>",
  "topic": "com.yakteam.phone.voip"
}
```

状态接口只返回脱敏摘要，不展示已有推送配置内容；保存后写入以下文件（目录 `0700`、文件
`0600`）：

- `/etc/yakphone-push/server.yml`：仅监听 `127.0.0.1:8787`，API key 保留已有值
  或随机生成；
- `/etc/yakphone-push/config.yml`：写入 VoIP 与普通通知令牌、32 字节密钥和
  `production` 环境，并保留原有来电/短信展示字段；
- `/etc/e5-sip/push.json`：启用网关来电与短信转发，并保留已有 API key、
  `caller_domain` 与可选 `sms_url`。

校验覆盖十六进制 APNs 令牌、严格 Base64 的 32 字节 `push_secret`、环境值、
`com.yakteam.phone.voip` topic 以及 production / development 对应的 APNs
endpoint。`development` 只能沿用设备上已存在的 APNs 签名密钥字段，不会凭空
生成或暴露签名私钥。

保存会先原子写入三个文件，再重启 `yakphone-push` 与 `e5-sip-gateway`；推送
服务需通过 `/healthz` 健康检查才会返回成功。重启失败时恢复旧文件。停用只把
`push.json` 的 `enabled` 置为 `false` 并重启网关，保留已写入的 YakPhone 令牌
和密钥，便于后续重新保存启用。

页面状态只返回 `configured`、`enabled`、`running`、`environment`、令牌尾号
4 位和 `has_push_secret`，不返回完整令牌、push secret 或本地 API key。
“发送唤醒测试”只使用本机已保存的 `http://127.0.0.1:8787/v1/call` 和 API key；
它不读取或回显三项凭据文件，也不会调用第三方托管服务。
该操作只验证 VoIP 推送唤醒和 SIP 注册，不会创建可接通的 SIP 来电或真实蜂窝来电；
测试接听必须从另一部手机实际拨打 F50 的 SIM 卡。

## 来电推送与重绑定

- 账号启用来电推送后，蜂窝电话处于振铃状态时即发送通话唤醒，不因残留的旧 SIP
  注册绑定而跳过；同一蜂窝呼叫只推送一次。
- SIP 客户端在来电响铃期间首次注册，或注册地址/传输协议发生变化时，网关会取消
  旧 INVITE，向新地址重新发送 INVITE，并在客户端应答后更新 RTP peer 地址。
- 客户端以 SIP `486` 或 `603` 拒接时，网关将拒接同步到蜂窝来电，并抑制同一条
  已拒接呼叫被再次投递；后续新的蜂窝来电不受影响。

## RPC 与测试

- `yak_provision`：由 LuCI ACL 写权限控制，接收 `username` 和 `transport`，返回账号 JSON、PNG data URL 和连接元数据。
- `yak_push_get`：读权限，返回脱敏配置与本地服务状态。
- `yak_push_save`：写权限，校验并原子保存三份配置，随后重启与健康检查。
- `yak_push_clear`：写权限，幂等停用网关推送。
- `yak_push_test`：写权限，经已保存的本机 API key 发送一次测试来电推送。

离线测试覆盖二维码 JSON/PNG、禁用账号或网关拒绝生成、推送字段校验、保留
已有 API key/展示字段、文件权限、脱敏查询、开发环境签名键边界、重启失败回滚、
幂等停用、UDP/TCP 重新生成、90 秒逐秒倒计时与自动隐藏、唤醒测试、来电重注册重发 INVITE、
RTP peer 更新和 SIP 拒接传递，以及 LuCI 平台切换、复制 JSON 和错误保留输入。

## 实机部署记录（2026-12-28）

- GitHub Actions Run `52298149029` 构建成功，Release 为
  `mu300-apk-52298149029`，产物 `e5-sip-gateway-0.4.0-r30.apk`
  （18,311,333 B，SHA-256
  `d9f3f639466296b68d3040371b07eb0acdaa1aa95029c1a7365a13ca52ead799`），
  与 GitHub Release API 返回的 asset digest 一致。
- F50 已由 r29 升级至 r30；升级前后 `/etc/e5-sip/config.json`、
  `/etc/e5-sip/push.json`、`/etc/yakphone-push/config.yml` 与
  `server.yml` 的 SHA-256 全部保持不变。
- 设备实测 `yak_provision`：返回 `yakphone.sip-account` v1、`192.168.77.1:5060`、
  UDP、PCMU、300 秒及有效 PNG；JSON 中账号凭据与网关配置一致（未输出凭据）。
- 设备实测 `yak_push_get`：`configured/enabled/running=true`、`production`、
  令牌尾号与 `has_push_secret=true`；`ubus` 与四个 RPC 名称均可见。
- 使用当前已生效配置执行一次幂等 `yak_push_save`：令牌、通知令牌、32 字节
  push secret、API key、环境与启用状态全部保留；三个运行文件权限均为 `0600`，
  `/etc/yakphone-push` 为 `0700`，`/healthz` 返回 `{"ok":true}`，网关随后恢复
  `running=true` 且音频/语音就绪。
- r30 静态 JS 与带摘要参数的 CSS 已由 LuCI 正常提供；自动浏览器会话登录因
  当前管理账号凭据与先前提供的不一致而未完成，页面交互已由
  Playwright DOM 测试覆盖，手机实扫二维码与推送送达仍待用户复验。

## 短信通知去重（2026-12-28，r31）

YakPhone 1.8 日志显示：同一条 59 字短信在客户端唤醒注册期间先触发一次可见
APNs 通知，随后又收到三次 SIP `MESSAGE`（`[Message] Received`），每个都进入
本地通知路径。客户端 IPA 有通话/推送去重标识，但没有发现短信 `MESSAGE` 的
Call-ID 或内容去重。

网关现按以下规则投递：

- 目标账号当前有有效 SIP 注册时，只通过 SIP `MESSAGE` 投递，不发送 APNs；
- 目标账号离线时先持久化待投递队列，再发送 APNs；APNs 返回 2xx 后该短信从
  SIP 队列退休，不再重复投递；
- APNs 失败时保留队列，待客户端注册后回退为 SIP `MESSAGE`；
- 推送按 native `SIM + SMS ID` 去重，并且只有队列保存成功后才启动推送；
- REGISTER 处理不再同步刷新待发短信队列，而是在 REGISTER 响应返回后延迟
  100ms 刷新，避免在客户端尚未完成注册时提前触发 UDP 重传。

回归测试覆盖：离线推送成功时不发送 SIP MESSAGE、推送失败时回退 SIP、在线
时不发送 APNs、推送进行中注册不提前投递、REGISTER 响应返回前不发送排队短信。

GitHub Actions Run `52333758678` 构建 r31 成功；Release 为
`mu300-apk-52333758678`，产物 `e5-sip-gateway-0.4.0-r31.apk`
（18,317,433 B，SHA-256
`ac14a12331d0b2e4a00a3fc7167e607d43a25ffe62333e9b5cb39409106750c1`），
与 GitHub Release API digest 一致。F50 已升级至 r31，升级前后四份运行配置
哈希保持不变，网关、推送服务、音频与语音状态正常；真实短信只弹一次的最终
用户侧复验仍待下一条短信确认。

## 短信恢复推送（2026-12-28，r32）

r31 上线后，YakPhone 后台挂起时仍存在的旧 SIP 注册绑定会让网关误判账号在线，
从而跳过 APNs；SIP `MESSAGE` 又无法在锁屏/后台及时形成系统通知，导致短信到达
但手机完全没有通知。

r32 改为：只要匹配到启用账号并配置了 YakPhone 推送，就始终先发 APNs；APNs
返回 2xx 后从 SIP 队列移除该短信，只有 APNs 失败才保留队列并回退 SIP。队列、
按 native `SIM + SMS ID` 的去重、先持久化后推送以及 REGISTER 响应后延迟投递
等 r31 修复继续保留。

GitHub Actions Run `52337843427` 构建 r32 成功，Release 为
`mu300-apk-52337843427`，产物 `e5-sip-gateway-0.4.0-r32.apk`
（18,316,982 B，SHA-256
`d16fe2ce4759f233b893a0abc72351bd0f95976343e0d1645801a2bba650809d`），
与 GitHub Release API digest 一致。F50 已由 r31 升级至 r32，升级前后
`/etc/e5-sip/config.json`、`/etc/e5-sip/push.json`、
`/etc/yakphone-push/config.yml` 与 `/etc/yakphone-push/server.yml` 的 SHA-256
全部保持不变；网关、音频、语音和 YakPhone Push `/healthz` 均正常。

2026-12-29 00:49:45 的实机测试短信只触发一次 `push_sms_accepted`，本地
YakPhone Push 同步转发的 APNs 请求返回 2xx；`pro-sms-delivery.json` 显示
`Last=12`、`Pending=[]`，确认 APNs 成功后没有回退到 SIP `MESSAGE`。用户侧
确认该测试短信恰好弹出一次通知，r31 的短信静默回归已闭环。

## 来电韧性、测试推送与二维码增强（2026-12-29，r33）

- 来电推送不再因残留的旧 SIP 注册绑定而跳过；同一蜂窝呼叫只推送一次，观察器
  暂时不可用也不会清空推送去重状态。
- 客户端在响铃期间首次注册或更换端点/传输协议时，网关取消旧 INVITE，向新地址
  重新发送 INVITE；客户端应答后更新 RTP peer 地址与旧地址过滤。
- SIP `486/603` 拒接会调用蜂窝后端的 `RejectIncoming`，并抑制同一条已拒接呼叫
  被重新投递；新的蜂窝来电不受影响。
- YakPhone 账号 JSON 补齐 28 个字段；二维码支持 UDP/TCP 切换，90 秒后自动隐藏
  并清空 JSON，可点击“重新生成”。新增推送唤醒测试按钮和 `yak_push_test` RPC。

GitHub Actions Run `52362412719` 构建 r33 成功，Release 为
`mu300-apk-52362412719`，产物 `e5-sip-gateway-0.4.0-r33.apk`
（18,327,543 B，SHA-256
`95dee4ef49d5c9ce8da8659901221f48733a2633430b6d14e0b0ace12d60316b`），
与 Release API digest 一致。F50 已由 r32 升级至 r33，升级前后四份运行配置
SHA-256 全部保持不变；网关、音频、语音与 YakPhone Push `/healthz` 正常。
实机调用 `yak_provision` 验证 TCP 模式成功，返回 28 个账号字段；真实蜂窝来电
重注册/拒接及唤醒测试按钮仍需后续实机复验。r34 将按钮文案明确为“发送唤醒测试”，
并提示该操作不会创建可接通的电话。
