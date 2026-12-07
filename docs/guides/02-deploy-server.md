# 02 · 部署 XiaoAI Voice Hub 服务端

本指南介绍如何在 Linux 服务器（或树莓派/软路由）上编译、配置并托管运行 `xiaoai-voice-hub` 服务端。

---

## 1. 拉取代码并编译（Go 1.24+）

```bash
git clone https://github.com/javaGe/xiaoai-voice-hub.git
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
# 必填：音箱 WSS 连接密码
XIAOAI_WS_PASSWORD=<刚刚生成的随机密码>

# 模式 B（按需 · Gemini Live 英语陪练 / 原生语音）
GEMINI_API_KEY=<你的 Gemini API Key>

# 模式 A（默认 · 智能模式对接 Hermes / OpenAI 兼容 Agent）
AGENT_API_KEY=<你的 Agent API Key（若本地无需鉴权可留空）>

# 可选：开启语音点歌（media.enabled: true）时配置
# XIAOAI_MEDIA_PUBLIC_URL=https://voice.example.com
# XIAOAI_MEDIA_CONTROL_TOKEN=<随机生成，供本机 Agent 调用 :4398>
# XIAOAI_MEDIA_STREAM_SECRET=<随机生成，留空则启动时自动生成>
```

### 2.2 核对 `/opt/xiaoai-voice-hub/config.yaml`
关键配置项说明（详见 `configs/config.example.yaml`）：
- `server.host`：使用 Cloudflare Tunnel / 本机反代时建议监听 **`127.0.0.1`**，端口默认 **`4399`**。
- `speaker.capture_backend`：默认 **`usock`**（硬件唤醒 + 连续对话 + 休眠零连接）。
- `dialog.default_mode`：
  - 推荐默认 **`modular`**（模式 A：本地离线 SenseVoice STT → Hermes / OpenAI Agent → 流式分句 Edge-TTS，普通话清晰且零实时语音 API 费用）；喊「切换语音模式 / 切换英语模式」按需惰性切入 `native_live`。
  - 若只想先体验纯 Gemini Live（无需部署本地 STT Sidecar），可暂设为 `native_live` 并将 `engines.modular.enabled` 设为 `false`。
- `engines.native_live.speech.voice`：推荐 **`Leda`**（年轻柔和，练口语亲切）或 **`Kore`**（沉稳干练，念中文长文稳重）。
- `media.enabled`：需要语音点歌、切歌、调音量与自动电台续播时设为 `true`，并在服务器安装 `yt-dlp` 与 `ffmpeg`。
- `telemetry.data_dir`：建议 `/opt/xiaoai-voice-hub/data`，自动输出实时状态 `state.json` 与对话账本 `dialogs.jsonl`。

---

## 2.5 部署本地离线 SenseVoice STT Sidecar（使用模式 A 时）

模式 A 默认通过 `http://127.0.0.1:4401/asr` 调用本地 `sherpa-onnx` SenseVoice 模型（约 228MB，纯 CPU 离线免费），并附带 `/tts` 兜底端点：
- 完整安装与 `systemd` 沙箱托管命令见 **[deploy/sensevoice/README.md](../../deploy/sensevoice/README.md)**。
- 部署完成后本地验证：
  ```bash
  curl -s http://127.0.0.1:4401/health
  # 期望返回: {"ok": true, "asr_ready": true}
  ```

> 若你已将 `engines.modular.stt.provider` 切换为 `whisper_http` 或 `openai_asr`，可跳过本地 Sidecar 部署。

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
