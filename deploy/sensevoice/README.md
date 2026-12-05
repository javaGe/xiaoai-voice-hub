# SenseVoice 本地离线 STT Sidecar（Phase 2 预留）

模式 A（`本地 STT → Agent → 标准中文 TTS`）默认推荐使用轻量级 **SenseVoice-Small (sherpa-onnx)** HTTP sidecar，实现：
- 中英粤日韩多语种混合识别，CPU 单句延迟约 100~200ms
- 零外部语音识别 API 费用、无公网延迟
- 与 Go 主程序完全解耦（不引入 CGo 交叉编译复杂度）

约定 HTTP 接口（Phase 2 交付具体镜像与启动脚本）：
- `POST http://127.0.0.1:4401/asr`
- Request Body：原始 `16000Hz / 1ch / S16_LE` PCM 或 WAV
- Response JSON：`{"text": "识别文本", "language": "zh", "latency_ms": 140}`
