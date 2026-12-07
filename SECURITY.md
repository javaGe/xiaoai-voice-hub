# 安全政策（Security Policy）

## 安全设计原则

XiaoAI Voice Hub 默认遵循**最小暴露面**与**凭据隔离**原则：

1. **零公网入站端口（推荐）**：主网关默认仅监听 `127.0.0.1:4399`，推荐通过 Cloudflare Tunnel 终结 TLS；所有 WebSocket 握手强制校验 HTTP Basic Auth。
2. **内部控制面强制回环**：
   - 媒体控制 API（`media.control_addr`，默认 `127.0.0.1:4398`）在配置校验层强制拒绝非回环地址，并支持 Bearer 令牌鉴权。
   - SenseVoice 本地 Sidecar（`127.0.0.1:4401`）通过无特权用户与 `systemd` 沙箱运行。
   - 可选实时监控 SSE（`/live/stream`）要求同时配置监听地址与强令牌，并对推送文本执行正则密钥脱敏。
3. **短时签名音频流与防注入**：
   - 音箱拉流端点 `/media/stream/{id}.mp3` 使用 `HMAC-SHA256` 常量时间验签与短时过期机制，且仅允许访问已登记缓存曲目。
   - 下发至音箱 `ubus` / `run_shell` 的媒体 URL 经过严格的字符与协议白名单校验，防止命令或 JSON 注入。
4. **凭据零入库**：
   - 所有真实密钥应仅保存在权限 `0600` 的 `.env` 文件中，切勿写入 `config.yaml` 或提交至 Git。
   - 本地固件打包完成后，务必删除 `hardware/oh2p/client-patch/.env` 与 `.mi.json`。
   - 仓库自带 `./scripts/sanitize-check.sh` 并在 GitHub Actions CI 中强制拦截疑似密钥与敏感文件。

## 报告安全漏洞

如你发现了潜在的安全漏洞（例如鉴权绕过、命令注入、SSRF、路径穿越或敏感信息泄露）：

- **请勿**直接在公开 Issue 中披露可利用的细节或 PoC。
- 请通过 GitHub 仓库的 **Security → Report a vulnerability**（Private Vulnerability Reporting）提交报告，或在 Issue 中仅留言请求私密联系渠道。
- 请尽可能附带受影响版本/提交哈希、复现步骤、潜在影响范围与修复建议，我们会在确认后尽快响应并发布修复。
