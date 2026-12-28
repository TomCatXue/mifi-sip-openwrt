# YakPhone 扫码与自建推送配置

## 入口

在 LuCI 打开“服务 → SIP 蜂窝网关 → Clients”，可使用以下两个入口：

- 账号行的“扫描绑定”：弹窗顶部可切换 Linphone / YakPhone。
- Clients 工具栏的“YakPhone 配置”：直接打开首个启用账号的 YakPhone 配置页。

YakPhone 页面显示当前已启用账号、服务器、端口、UDP 传输和二维码，并提供：

- “复制 JSON”：复制完整的 `yakphone.sip-account` 账号 JSON；
- “保存 QR 图片”：保存二维码 PNG；
- “YakPhone 自建推送”：粘贴 YakPhone 导出的推送 JSON，保存并启用或停用。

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
    "disableVideo": true,
    "enabledAudioCodecs": ["PCMU"]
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

## RPC 与测试

- `yak_provision`：由 LuCI ACL 写权限控制，返回账号 JSON、PNG data URL 和连接元数据。
- `yak_push_get`：读权限，返回脱敏配置与本地服务状态。
- `yak_push_save`：写权限，校验并原子保存三份配置，随后重启与健康检查。
- `yak_push_clear`：写权限，幂等停用网关推送。

离线测试覆盖二维码 JSON/PNG、禁用账号或网关拒绝生成、推送字段校验、保留
已有 API key/展示字段、文件权限、脱敏查询、开发环境签名键边界、重启失败回滚、
幂等停用以及 LuCI 平台切换、复制 JSON 和错误保留输入。真实 YakPhone 扫码
与自建推送送达仍需在设备安装新 APK 后确认。
