# XiaoAI Voice Hub 分阶段开发路线图

本路线图记录 `xiaoai-voice-hub` 的演进规划与当前交付状态。当前 **Phase 1、Phase 2、Phase 3（音箱媒体播放）与 Phase 4 已完成并在真机全链路跑通**。

---

## Phase 1：统一网关底座与模式 B（Gemini Live）模块化迁移（✅ 已完成）

**目标**：搭好 `xiaoai-voice-hub` 的 Go 项目骨架，将已在真机验证稳定的核心能力沉淀为干净、可复用的底层包，先保证现有 Gemini Live 体验 100% 不回退且达到开源代码质量。

**核心交付物**
- 初始化 `go.mod` 与目录结构（`cmd/voice-hub`、`internal/{config,gateway,session,audio,engine,skills,telemetry}`）。
- `internal/config`：支持 `config.yaml` + `${ENV_VAR}` 环境变量展开与参数合法性校验。
- `internal/gateway`：独立实现 `open-xiaoai` WebSocket 协议（Basic Auth、25s Ping、8KB 分片、RPC 调用、单设备顶替、`playRestartMu` 锁）。
- `internal/audio`：迁移并完善 1.0x `AudioPacer` 节流器及单测。
- `internal/session`：实现独立于具体引擎的对话状态机（唤醒、配对去重打断、结束口令、45s 静音休眠、异常解禁）。
- `internal/skills`：实现统一 `ToolRegistry`（Schema、风险等级、结果截断）与内置 `get_current_time` 工具。
- `internal/engine/geminilive`：实现 `VoiceEngine` 接口，加入**惰性连接（Lazy Connect）**，完整保留 `SessionResumption`、`GoAway` 与 `ContextWindowCompression`。
- `internal/telemetry`：输出 `state.json` 与自动轮转的 `dialogs.jsonl`。

**验收标准**
- `go test -race ./...` 全绿。
- 真机连接小爱音箱测试：唤醒、长文 3 分钟连续播报不卡顿、中途喊「小爱同学」秒打断、问北京时间分秒不差、说「再见」或静音 45s 正常休眠。

---

## Phase 2：模式 A（本地 STT → Agent → 标准中文 TTS）与双模式无缝切换（✅ 已完成）

**目标**：落地默认中文智能助手与 Agent 派活链路，彻底解决普通话口音与日常 Gemini token 消耗问题，并实现双模式一句话切换。

**核心交付物**
- `internal/stt`：
  - 接入本地离线 **SenseVoice（sherpa-onnx）** sidecar 适配器（附 `deploy/sensevoice/` 启动模板）。
  - 提供通用 HTTP ASR 适配接口（兼容 Whisper / OpenAI Audio）。
- `internal/agent`：
  - 接入 **Hermes Agent** 适配器（支持 HTTP 流式 / CLI 子进程，支持 `session_key` 持久记忆）。
  - 接入通用 **OpenAI-Compatible** 流式对话 + Tool Calling 适配器。
- `internal/tts`：
  - 编写流式分句与语音文本清洗器（去除 Markdown、按首句最小字数+标点切分）。
  - 接入免费 **Edge-TTS** 适配器（晓晓/云希）并将音频实时解码重采样为 `24kHz S16LE` 喂入 `AudioPacer`。
  - 预留本地开源 TTS（CosyVoice / Kokoro）HTTP 适配器。
- `internal/engine/modular`：串通 `speech:End / VAD → STT → Agent → 流式分句 → TTS → AudioPacer`，实现打断即时取消上下文与分阶段延迟打点（`stt_ms` / `agent_ttft_ms` / `tts_ttfb_ms`）。
- `internal/engine/router`：
  - 支持语音口令在模式 A（默认）与模式 B（英语陪练）之间切换。
  - 模式 A 期间 Gemini Live 保持断开（0 连接、0 费用）；休眠自动回归模式 A。
  - 可选携带最近 N 轮对话摘要跨模式交接。

**验收标准**
- 默认唤醒后走模式 A：普通话播报清晰无外语腔，首字延迟 ≤ 2.8s，且 Gemini API 零请求。
- 喊「切换英语模式」后 2 秒内切入 Gemini Live 正常练英语；喊「切回中文模式」或休眠后自动断开 Gemini 并回归模式 A。
- 模式 A 长文播报期间同样支持喊「小爱同学」秒打断。

---

## Phase 3：共享技能扩展（音乐控制 ✅ / 智能家居与 AgentOps 🚧）

**目标**：释放越狱音箱与服务器中枢的个性化能力，让两种语音模式都能真正“控制设备、播放音乐、替你干活”。

**核心交付物**
- `internal/skills/speaker`：
  - 音量调节、暂停/继续/切歌、通过 `ubus mediaplayer` 播放网络音频/电台/自建音乐库（如 Navidrome/Subsonic URL）。
  - 语音交互与背景音乐之间的 `player_wakeup` ducking 协同。
- `internal/skills/smarthome`：
  - Home Assistant 适配器（读取实体状态、开关设备、触发场景）。
  - 米家控制扩展接口。
- `internal/skills/agentops`：
  - 白名单方式桥接 `hermes` / `codex` / `dsh` 等服务器任务。
  - 实现高风险操作语音二次确认机制与异步长任务完成播报。

**验收标准**
- 可通过语音控制音箱播歌、调音量、暂停，且喊「小爱同学」对话时背景音乐自动压低、聊完恢复。
- 可通过语音查询或控制至少一类智能家居设备，或派发受控服务器只读巡检任务并听取百字摘要汇报。

---

## Phase 4：开源工程化与社区发布准备（✅ 已完成）

**目标**：降低普通用户从 0 到 1 部署的门槛，达到可直接公开到 GitHub 的发布水准。

**核心交付物**
- `deploy/`：提供 `systemd` 服务模板、`Dockerfile`、`docker-compose.yml`（含可选 SenseVoice STT 容器）。
- CI 工作流（GitHub Actions）：自动执行 `go test -race`、`golangci-lint` 与多架构（`linux/amd64`, `linux/arm64`）release 构建。
- 完善开源文档：快速开始指南、硬件刷机前置说明链接、音色与 STT/TTS 选型表、常见问题排查（FAQ）。
- 补充项目架构图（SVG/PNG）与开源协议文件（由项目维护者选定 MIT / Apache-2.0）。
