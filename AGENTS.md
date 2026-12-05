# AGENTS.md — XiaoAI Voice Hub 开发协作指南

本仓库处于从真机原型走向正式开源项目的重构与开发阶段。开始编码前，请按顺序阅读以下文档：

1. `docs/architecture.md` — 系统分层、接口契约、状态机与硬件红线
2. `docs/protocol.md` — 与 `open-xiaoai` 音箱客户端的线协议规范
3. `docs/roadmap.md` — 当前阶段任务与验收标准
4. `configs/config.example.yaml` — 配置结构约定
5. `docs/guides/ai-setup-runbook.md` — 若用户要求你协助**从 0 到 1 刷机与部署**，严格按此剧本执行

---

## 1. 架构核心原则

- **服务端演进优先，不强耦合音箱端改动**：所有双模式路由、流式节流、技能编排、Agent 对接都应在服务端完成，直接兼容标准 `open-xiaoai` 客户端（`-capture-backend=usock` / `noop`）。
- **双模式严格解耦**：通过统一的 `VoiceEngine` 接口隔离模式 A（`STT → Agent → TTS`）与模式 B（`Gemini Live`），网关、状态机、`AudioPacer`、技能总线和遥测不得写死单一引擎的私有逻辑。
- **模式 B 必须惰性连接（Lazy Connect）**：当系统处于模式 A 或休眠态时，禁止后台保持 Gemini Live 连接，避免无意义的空闲重连和 API 费用。
- **技能总线双引擎共享**：所有工具定义（JSON Schema + 执行器 + 风险等级）只写一份，统一适配给 Agent 引擎和 Gemini Function Calling。

---

## 2. 不可破坏的硬件与协议不变量（真实真机踩坑总结）

修改网关、音频流或状态机时，**必须**持续满足以下约束（均有真实 `OH2P 1.62.2` 设备故障背景）：

1. **下行音频必须按 1.0x 节流（`AudioPacer`）**：音箱端 `play.go` 的 `dataCh` 仅缓冲 100 帧且满时静默丢帧。无论上游是 Gemini Live（实测可达 1.36x 突发）还是 TTS（可达 5x~10x 突发），一律必须经过 `AudioPacer` 以 24kHz S16LE（`48000 B/s`，`4800B/100ms` 帧，`600ms` pre-roll）节流发送。
2. **WebSocket 二进制分片上限 8192B**：下游 `sendPlayStream` 单次发送原始 PCM 切片不超过 `8192B`（JSON/Base64 封装后远低于 `coder/websocket` 默认 32769B 读限制）。
3. **25 秒 WebSocket Ping 保活**：Cloudflare Tunnel / 反向代理会在约 130 秒无数据时断开空闲 WSS，必须保持 25s Ping / 10s Timeout。
4. **唤醒词打断去重与锁保护**：
   - `speech.usock` 唤醒时会成对到达 `kws` 与 `speech(Keyword)`，打断触发 `stop_play + start_play` 必须去重，仅执行一次。
   - `sendPlayStream` 与打断重建播放器之间必须有读写锁（`playRestartMu`）防竞态。
   - 打断后必须递增 `turnGen`、立即 `Reset()` 节流队列，并忽略被掐断回合后续可能到达的 `TurnComplete`，防止误挂旧尾音计时导致麦克风锁死。
5. **会话异常必须释放麦克风**：上游断连、超时或报错时，必须触发 `OnTurnAborted` 解禁麦克风并恢复空闲休眠计时器，禁止 `isAISpeaking` 永久卡死在 `true`。
6. **首启播报去重**：`greeting` 仅在服务进程首次连接成功时播报一次，断线重连不得反复播报。

---

## 3. 代码与测试约定

- **语言与运行时**：优先使用 Go（单一静态二进制，低内存，便于部署在 ARM64/AMD64 云服务器、树莓派或家庭软路由）。如需本地 STT 推理（如 `sherpa-onnx`），优先通过 CGo 绑定或轻量本地 sidecar（HTTP/Unix Socket）解耦，保证纯 Go 核心可独立编译测试。
- **单元测试必覆项**：
  - `AudioPacer`：突发节流、字节完整性、上游停顿重锚定、`Reset()` 即时切断。
  - 对话状态机：唤醒、配对事件去重打断、结束口令匹配、静音休眠、异常解禁、模式切换。
  - 文本流式分句器：中英混排标点切句、首句低延迟切分、Markdown/代码块清洗（避免 TTS 念出符号）。
  - 技能注册表：参数校验、超时控制、结果截断摘要、危险操作二次确认。
- **安全与脱敏红线**：
  - 严禁将任何真实 API Key、Basic Auth 密码、个人域名、内网 IP、小米账号凭证写入代码、配置模板、测试用例或文档。
  - 严禁在未明确要求的情况下执行 `git commit` 或推送远程仓库。
