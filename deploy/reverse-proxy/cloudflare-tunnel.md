# Cloudflare Tunnel 配置指南（推荐，零端口暴露）

如果你的云服务器已部署 `cloudflared`（Zero Trust 托管隧道），无需在防火墙放行任何公网端口，也无需改动现有的 `443` 端口服务：

1. 登录 **Cloudflare Zero Trust** → **Networks** → **Tunnels** → 选择你的服务器隧道 → **Public Hostname**。
2. 点击 **Add a public hostname**：
   - **Subdomain / Domain**：例如 `voice.example.com`
   - **Service Type**：`HTTP`
   - **URL**：`127.0.0.1:4399`
3. 保存后等待 10~30 秒，在本地终端验证：
   ```bash
   curl -i https://voice.example.com/
   ```
   看到返回 **`HTTP/2 401`**（`Unauthorized`）即表示公网 WSS 路由通畅，且服务端 Basic Auth 密码保护已生效。
4. **重要保活说明**：Cloudflare Tunnel 空闲约 130 秒会断连，`xiaoai-voice-hub` 服务端已内置 `25s` WebSocket Ping / `10s` Timeout 心跳保活，无需额外配置。
