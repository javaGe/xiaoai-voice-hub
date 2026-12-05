# 03 · 配置公网 WSS 加密入口

音箱端客户端需要通过加密 WebSocket（`wss://`）连接服务端。根据你的服务器网络条件任选一种方案：

---

## 方案 A：Cloudflare Tunnel（强烈推荐，零端口暴露）

适合已有 Cloudflare 托管域名的用户：**不暴露服务器真实 IP、不开防火墙端口、不影响现有 443 服务**。

1. 在服务器安装并登录 `cloudflared`（如已有 Zero Trust 托管隧道可跳过）。
2. 打开 Cloudflare Zero Trust 后台 → **Networks** → **Tunnels** → 选中你的隧道 → **Public Hostname**。
3. 新增一条路由：
   - **Subdomain + Domain**：例如 `voice.example.com`
   - **Service Type**：`HTTP`
   - **URL**：`127.0.0.1:4399`
4. 保存后等待约 15 秒验证：
   ```bash
   curl -i https://voice.example.com/
   ```
   看到 **`HTTP/2 401`**（`Unauthorized`）即表示路由通畅且 Basic Auth 密码校验已生效。

> **关于 130 秒断连问题**：Cloudflare Tunnel 空闲约 130 秒会触发连接超时。`xiaoai-voice-hub` 已内置 **25 秒 Ping / 10 秒 Timeout** 保活，无需额外调整 Cloudflare 配置。

---

## 方案 B：Caddy 反向代理（自有公网 IP + 443 端口）

参考 `deploy/reverse-proxy/Caddyfile.example`：
```caddyfile
voice.example.com {
    reverse_proxy 127.0.0.1:4399 {
        flush_interval -1
    }
}
```
Caddy 会自动申请并续期 Let's Encrypt 证书。

---

## 方案 C：Nginx 反向代理

参考 `deploy/reverse-proxy/nginx.conf.example`，务必保留：
- `proxy_http_version 1.1;`
- `Upgrade` / `Connection "upgrade"` 头
- `proxy_read_timeout 3600s;` 与 `proxy_buffering off;`

---

## 方案 D：纯局域网部署（树莓派 / NAS）

如果服务端和音箱在同一局域网内，也可将 `server.host` 设为 `0.0.0.0`（或局域网 IP），音箱端直接连 `ws://<局域网IP>:4399?u=xiaoai&p=<密码>`（局域网明文连接无需公网域名，但仍建议保留密码认证）。

下一步：[04 · 安装音箱客户端、联调与开机自启](04-setup-speaker-client.md)。
