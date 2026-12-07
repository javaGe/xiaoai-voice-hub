# SenseVoice 本地离线语音识别 Sidecar

本目录提供与 `xiaoai-voice-hub` 模式 A（智能模式）配套的轻量本地语音识别服务：

- 基于 `sherpa-onnx` + **SenseVoice**（中/英/粤/日/韩多语种量化 ONNX 模型），纯 CPU 运行、完全离线免费；
- 仅监听 `127.0.0.1:4401`，提供 `POST /asr`（16kHz WAV/PCM → 文本）与可选 `POST /tts`（`edge-tts` 兜底）；
- 通过独立无特权用户与 `systemd` 沙箱隔离运行。

## 快速部署（Ubuntu ARM64 / AMD64）

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin xiaoai-stt
sudo mkdir -p /opt/xiaoai-sensevoice
sudo cp server.py requirements.txt /opt/xiaoai-sensevoice/

sudo python3 -m venv /opt/xiaoai-sensevoice/venv
sudo /opt/xiaoai-sensevoice/venv/bin/pip install --no-cache-dir -r /opt/xiaoai-sensevoice/requirements.txt

# 下载 SenseVoice int8 模型（约 228MB）
curl -fL https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17.tar.bz2 \
  -o /tmp/sensevoice.tar.bz2
sudo tar -xjf /tmp/sensevoice.tar.bz2 -C /opt/xiaoai-sensevoice
sudo mv /opt/xiaoai-sensevoice/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17 /opt/xiaoai-sensevoice/model
rm -f /tmp/sensevoice.tar.bz2

sudo chown -R xiaoai-stt:xiaoai-stt /opt/xiaoai-sensevoice
sudo cp xiaoai-sensevoice.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now xiaoai-sensevoice.service
curl -s http://127.0.0.1:4401/health
```
