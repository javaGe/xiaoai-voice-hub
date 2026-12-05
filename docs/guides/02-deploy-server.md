# 02 · 部署 XiaoAI Voice Hub 服务端

本指南介绍如何在 Linux 服务器（或树莓派/软路由）上编译、配置并托管运行 `xiaoai-voice-hub` 服务端。

---

## 1. 拉取代码并编译（Go 1.24+）

```bash
git clone https://github.com/<your-org>/xiaoai-voice-hub.git
cd xiaoai-voice-hub

# 运行全部单元测试（含竞态检测）
go test -race ./...

# 编译静态二进制
go build -trimpath -ldflags="-s -w" -o bin/voice-hub ./cmd/voice-hub
```

推荐部署目录为 `/opt/xiaoai-voice-hub`：
```bash
sudo mkdir -p /opt/xiaoai-voice-hub/data
sudo cp bin/voice-hub /opt/xiaoai-voice-hub/
sudo cp configs/config.example.yaml /opt/xiaoai-voice-hub/config.yaml
sudo cp configs/env.example /opt/xiaoai-voice-hub/.env
sudo chmod 600 /opt/xiaoai-voice-hub/.env
```

---

## 2. 配置密钥与业务参数

### 2.1 生成随机 WebSocket 认证密码并填写 `.env`
```bash
openssl rand -hex 12
```
编辑 `/opt/xiaoai-voice-hub/.env`（注意权限保持 `600`）：
```env
XIAOAI_WS_PASSWORD=<刚刚生成的随机密码>
GEMINI_API_KEY=<你的 Gemini API Key>
```

### 2.2 核对 `/opt/xiaoai-voice-hub/config.yaml`
关键配置项说明（详见 `configs/config.example.yaml`）：
- `server.host`：使用 Cloudflare Tunnel / 本机反代时建议监听 **`127.0.0.1`**，端口默认 **`4399`**。
- `speaker.capture_backend`：默认 **`usock`**（硬件唤醒 + 连续对话 + 休眠零连接）。
- `dialog.default_mode`：
  - Phase 1 当前直接启用 `native_live`（Gemini Live 惰性按需连接，平时休眠自动断开零消耗）。
  - Phase 2 完成后默认切为 `modular`（本地 STT → Agent → 标准中文 TTS），按需口令切入 `native_live`。
- `engines.native_live.speech.voice`：推荐 **`Leda`**（年轻柔和，练口语亲切）或 **`Kore`**（沉稳干练，念中文长文稳重）。
- `telemetry.data_dir`：建议 `/opt/xiaoai-voice-hub/data`，自动输出实时状态 `state.json` 与对话账本 `dialogs.jsonl`。

---

## 3. 配置 `systemd` 开机自启（推荐）

```bash
sudo cp deploy/systemd/xiaoai-voice-hub.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now xiaoai-voice-hub
sudo systemctl status xiaoai-voice-hub --no-pager
```

查看实时日志与状态：
```bash
sudo journalctl -u xiaoai-voice-hub -f
cat /opt/xiaoai-voice-hub/data/state.json
```

---

## 4. Docker Compose 部署（可选）

```bash
cp configs/env.example .env
cp configs/config.example.yaml configs/config.yaml
chmod 600 .env
# 编辑 .env 与 configs/config.yaml 后启动：
docker compose -f deploy/docker/docker-compose.yml up -d --build
```

下一步：[03 · 配置公网 WSS 加密入口（Cloudflare Tunnel / 反代）](03-network-tunnel.md)。
