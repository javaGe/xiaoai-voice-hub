# XiaoAI Voice Hub 架构设计文档

## 1. 背景、痛点与设计目标

### 1.1 问题背景

在将小米智能音箱（如 `OH2P` / 固件 `1.62.2`，运行 `open-xiaoai` ARMv7 客户端）接入大模型的真实实践中，单一语音链路存在明显的结构性权衡：

- **纯端到端原生实时语音（如 Gemini Live）**：
  - 优势：声音直进直出，首字延迟极低（~1~1.5s），能捕捉用户的真实英语发音与语调细节，适合英语口语陪练。
  - 痛点：按实时音视频 token 计费成本高；中文普通话带外语腔；调用本地 Agent 仍需多经过一层实时模型中转。
- **纯模块化语音管道（`STT → Agent → TTS`）**：
  - 优势：本地离线 STT（如 SenseVoice）与免费标准 TTS（如 Edge-TTS / 本地开源 TTS）零 API 费用；中文普通话字正腔圆；可直接把音箱作为 Hermes / 自定义 Agent 的原生语音入口，仅消耗 Agent 自身文本 token。
  - 痛点：声音被转成文字后丢失原始发音细节，不适合英语纠音；多两道编解码中转，延迟略高（流式优化后约 1.8~2.8s）。

### 1.2 核心设计目标

1. **双模式无缝共存（Dual-Engine Coexistence）**：默认走**模式 A（本地 STT → Agent → 标准 TTS）**负责日常中文问答、媒体/设备控制与 Agent 派活；按需一句口令切入**模式 B（Gemini Live 原生语音）**负责英语口语陪练。
2. **模式 B 惰性按需连接（Zero Idle Cost）**：日常处于模式 A 或休眠时，不维持 Gemini Live 连接，实现零空闲重连、零额外 token 消耗。
3. **零音箱端改动兼容**：服务端完全兼容标准 `open-xiaoai` 音箱客户端协议（`speech.usock` 与 `noop`），所有演进与个性化扩展均在服务端完成。
4. **嵌入式硬件级播放稳定性**：将真机验证过的 1.0x 节流队列（`AudioPacer`）、唤醒词打断（Barge-In）、25s 隧道心跳、8KB 分片、异常防锁死等能力下沉为共享底座。
5. **统一技能与设备控制总线（Unified Skill Bus）**：一次编写工具插件，同时赋能模式 A 的 Agent 与模式 B 的 Function Calling，支持音乐播放、智能家居与服务器 Agent 编排。

---

## 2. 总体架构与分层设计

系统采用 **6 层模块化单体架构（Go）**，兼顾低延迟内存通信、单一二进制部署与清晰的代码边界。

```mermaid
flowchart TB
    subgraph Edge["边缘设备层 (小爱音箱 · open-xiaoai client)"]
        HW["麦克风阵列 / 硬件唤醒 (mipns)<br/>speech.usock (16kHz S16LE)"]
        SPK["ALSA 播放器 (aplay 24kHz S16LE)<br/>100 帧缓冲"]
        SYS["系统控制面<br/>ubus mediaplayer / mphelper / shell"]
    end

    subgraph L1["1. 接入与设备网关层 (internal/gateway)"]
        WSS["WSS Server + Basic Auth<br/>25s Ping Keepalive + 单设备顶替"]
        CODEC["open-xiaoai 协议编解码<br/>Text(RPC/Event) + Binary(8KB 分片 Stream)"]
    end

    subgraph L2["2. 对话协调与音频状态机 (internal/session & internal/audio)"]
        SM["Dialog Coordinator<br/>Sleeping / Listening / Thinking / Speaking / Switching"]
        BARGE["Barge-In 控制器<br/>kws+Keyword 去重 / stop_play+start_play 读写锁"]
        PACER["AudioPacer<br/>FIFO 1.0x 实时节流 (4800B/100ms, 600ms pre-roll)"]
    end

    subgraph L3["3. 双引擎抽象与路由层 (internal/engine)"]
        ROUTER["VoiceEngine Router<br/>口令切换 / 上下文摘要交接 / 休眠回归默认"]
        subgraph ModeA["模式 A · 模块化 Agent 管道 (默认)"]
            STT["STT Provider<br/>SenseVoice (本地) / Whisper"]
            AGENT["Agent Provider<br/>Hermes / OpenAI-Compat / CLI"]
            SEG["流式分句 & 文本清洗器"]
            TTS["TTS Provider<br/>Edge-TTS / CosyVoice / Kokoro → 24kHz PCM"]
        end
        subgraph ModeB["模式 B · 原生实时语音 (按需惰性连接)"]
            GEMINI["Gemini Live Engine<br/>SessionResumption / GoAway / ContextCompression"]
        end
    end

    subgraph L4["4. 共享技能与控制总线 (internal/skills)"]
        REG["Tool Registry<br/>Schema 导出 / 风险分级 / 二次确认 / 摘要截断"]
        T_CORE["基础工具<br/>精确时区时间 / 提醒"]
        T_MEDIA["音箱媒体控制<br/>音乐 / 音量 / 暂停 / 提示音"]
        T_HOME["智能家居<br/>Home Assistant / 米家"]
        T_OPS["服务器 Agent<br/>Hermes / Codex / dsh"]
    end

    subgraph L5["5. 配置与可观测性层 (internal/config & internal/telemetry)"]
        CFG["YAML + .env 配置加载"]
        TEL["state.json 快照 + dialogs.jsonl 账本<br/>分阶段延迟打点 + 自动压缩轮转"]
    end

    HW -->|上行 16kHz PCM + kws/speech 事件| WSS
    WSS <--> CODEC
    CODEC <--> SM
    SM <--> BARGE
    SM <--> ROUTER
    ROUTER <--> ModeA
    ROUTER <--> ModeB
    STT --> AGENT --> SEG --> TTS --> PACER
    GEMINI --> PACER
    PACER -->|1.0x PCM 帧| CODEC -->|下行 8KB 分片| SPK
    AGENT <--> REG
    GEMINI <--> REG
    REG --> T_CORE & T_MEDIA & T_HOME & T_OPS
    T_MEDIA -.->|run_shell RPC| CODEC -.-> SYS
    SM -.-> TEL
    ROUTER -.-> TEL
```

---

## 3. 核心子系统详细设计

### 3.1 设备接入与链路保活（`internal/gateway`）

- **传输层**：监听本地环回（如 `127.0.0.1:4399`），由上游反向代理或 Cloudflare Tunnel 终结 TLS 提供 `wss://` 接入；服务端校验 HTTP Basic Auth（兼容 `?u=...&p=...` 由客户端转为 Basic Header）。
- **隧道保活**：固定每 **25 秒** 发送 WebSocket `Ping`（超时 **10 秒**），彻底避免 Cloudflare Tunnel / Nginx 在 ~130 秒静默后主动断开连接。
- **帧大小控制**：所有发往音箱的 `play` 二进制流强制按 **`8192B`** 切分（经 JSON/Base64 编码后约 ~11KB，远小于 `coder/websocket` 默认 32769B 读限制）。
- **单设备顶替与并发锁**：新设备连接接入时优雅关闭旧连接且不误清理新连接状态；`sendPlayStream`（读锁）与打断重建播放器 `stop_play + start_play`（写锁）共用 `sync.RWMutex`，消除并发写管道竞态。
- **首启播报去重**：通过 `hasGreeted` 原子标记确保进程生命周期内仅首次连接成功时播放上线欢迎语，断网重连不反复播报。

---

### 3.2 对话状态机与唤醒打断（`internal/session`）

#### 状态流转

```mermaid
stateDiagram-v2
    [*] --> Sleeping: 启动/重连 (usock 模式)
    Sleeping --> Listening: 收到 kws / speech:Keyword
    Listening --> Thinking: 用户说完 (speech:End 或 VAD 静音)
    Thinking --> Speaking: 收到首包音频 (OnTurnStart)
    Speaking --> Listening: Pacer 推完 + 尾音 guard + continue_dialog
    Speaking --> Listening: 唤醒词打断 (Barge-In)
    Thinking --> Listening: 唤醒词打断 / 上游异常恢复 (OnTurnAborted)
    Listening --> Switching: 命中模式切换口令
    Switching --> Listening: 目标引擎就绪 + 播报确认音
    Speaking --> Sleeping: 命中结束口令 (播完道别后)
    Listening --> Sleeping: 静音超时 (默认 45s)
    Sleeping --> [*]: 设备断开
```

#### 关键状态机机制

1. **唤醒与配对事件去重**：在 `speech.usock` 模式下，每次喊「小爱同学」客户端会紧挨着发送 `Event: kws` 与 `Event: speech(type=Keyword)`。状态机通过原子交换 `wasSpeaking := isAISpeaking.Swap(false)` 对同一轮播报内的连续唤醒事件自动去重，保证打断重置只触发一次。
2. **唤醒词打断（Barge-In）**：
   - 立即递增 `turnGen` 使旧回合一切尾音定时器失效。
   - 调用 `playoutPacer.Reset()` 清空服务端待播队列。
   - 通知当前引擎取消本轮生成（模式 A 取消 `turnCtx` 中止 Agent/TTS；模式 B 置位 `dropCurrentTurnAudio` 丢弃旧回合残留音频包并忽略随之而来的旧 `TurnComplete`）。
   - 异步串行执行 `stop_play` + `start_play` 清空音箱 ALSA 缓冲，立刻开放麦克风收听用户新指令。
3. **异常自愈防锁死**：任何上游超时、断连或错误都必须回调 `OnTurnAborted()`，释放 `isAISpeaking`、重新触发 `continue_dialog` 并重启 45s 空闲休眠计时器，杜绝“静音后不再理人”的状态锁死。
4. **主动休眠与自动休眠**：
   - 命中结束口令（如 `再见`、`拜拜`、`停止`、`结束`、`结束对话`、`退出对话`）时，等待 AI 播完简短道别语后调用 `enterSleep()`（`stop_recording` + 重新 `start_recording` 使 `usock` 回到等待唤醒态）。
   - 若开启 `reset_mode_on_sleep: true`，休眠时自动停用模式 B（断开 Gemini Live）并切回默认模式 A。

---

### 3.3 音频流与 1.0x 节流播放（`internal/audio`）

- **统一音频规格**：
  - 上行采集：`16000Hz` / `1ch` / `S16_LE`（`32000 B/s`）。
  - 下行播放：`24000Hz` / `1ch` / `S16_LE`（`48000 B/s`）。模式 A 若 TTS 输出 MP3/Opus 或其他采样率（如 16kHz/22.05kHz），在进入 `AudioPacer` 前统一解码并重采样至 24kHz S16LE。
- **为什么必须引入 `AudioPacer`**：
  - `open-xiaoai` 音箱端 `play.go` 的内存缓冲通道 `dataCh` 仅 100 帧且满时**直接静默丢帧**。
  - 实测 Gemini Live 背诵长文时推送速率可达 **1.36x**，而 Edge-TTS / 本地 TTS 合成速率更可达 **5x ~ 10x**。若直接透传，播放 30~40 秒就会灌满音箱缓冲导致丢帧、卡顿、叠音与提前静音。
- **`AudioPacer` 工作原理**：
  - 服务端维护无界 FIFO 字节缓冲（单轮结束/重置后自动回收超大容量的底层数组）。
  - 按严格 **1.0x 时钟**每 100ms 吐出一帧 `4800B`（24kHz×2B×0.1s），同时允许提前推送 **`600ms`（约 6 帧）pre-roll** 覆盖网络抖动，使音箱端队列始终稳定在 ~6 帧（远低于 100 帧上限）。
  - **上游停顿重锚定**：若上游因思考或网络卡顿短暂断流，时钟自动向前重新锚定，防止恢复后突发补发灌爆音箱。
  - **精准尾音解禁**：仅当 `AudioPacer` 真正将最后一帧推出后，才开始计算 `tail_guard_ms`（1200ms），随后下发 `continue_dialog` 并开放麦克风，彻底消除长文尾音提前开麦回声自激问题。

---

### 3.4 双语音引擎抽象与路由（`internal/engine`）

#### 核心接口契约

```go
type Mode string

const (
    ModeModular    Mode = "modular"     // 模式 A：STT -> Agent -> TTS
    ModeNativeLive Mode = "native_live" // 模式 B：Gemini Live
)

// VoiceEngine 统一屏蔽模式 A 与模式 B 的底层差异
type VoiceEngine interface {
    Mode() Mode
    // Activate 在切换到该模式或会话唤醒时调用（支持惰性建连）
    Activate(ctx context.Context, seedContext string) error
    // Deactivate 在切出该模式或休眠时调用（模式 B 在此释放外部长连接）
    Deactivate(ctx context.Context) error
    // PushAudio 接收 16kHz S16LE 上行音频帧
    PushAudio(pcm16k []byte) error
    // EndOfSpeech 收到 speech:End 时通知引擎本句输入结束
    EndOfSpeech() error
    // Interrupt 用户通过唤醒词打断当前输出
    Interrupt() error
}

// EngineCallbacks 由引擎回调给 Dialog Coordinator 与 AudioPacer
type EngineCallbacks struct {
    OnUserTranscript func(text string, final bool)
    OnTurnStart      func()
    OnAudio24k       func(pcm24k []byte)
    OnAIText         func(text string)
    OnTurnFinished   func(userText, aiText string)
    OnTurnAborted    func(err error)
}
```

#### 模式 A：模块化 Agent 管道（默认）

```text
16kHz PCM 帧 ──▶ 话语缓冲 + 端点检测 (speech:End 优先 + 服务端轻量 VAD 兜底)
                        │ (单句完整音频)
                        ▼
                 STT Provider (本地 SenseVoice / sherpa-onnx，~150ms，0 费用)
                        │ (用户纯文本)
                        ▼
               [路由拦截检查：模式切换口令 / 本地极速指令]
                        │ (普通对话或复杂任务)
                        ▼
                 Agent Provider (Hermes / OpenAI-Compat / CLI，流式 Token + Skill Bus)
                        │ (流式文本块)
                        ▼
                 流式分句 & 语音清洗器 (去 Markdown，首句 ≥8 字遇标点即切)
                        │ (有序短句队列)
                        ▼
                 TTS Provider (Edge-TTS / CosyVoice / Kokoro → 24kHz S16LE)
                        │ (有序 PCM 流)
                        ▼
                    AudioPacer ──▶ 小爱音箱
```

- **首字延迟优化（Streaming Sentence Pipeline）**：
  - 不等待 Agent 生成整段回复再合成语音，而是边收流式文本边按标点（`。！？；：\n` 及超长句逗号）切句。
  - 首个短句（8~15 字）立即送入 TTS 合成并送入 `AudioPacer` 播放；同时预合成第 2、3 句，通过严格有序通道（Ordered Queue）保证多句不乱序、句间无缝衔接。
  - 打断（`Interrupt()`）时立即 `cancel(turnCtx)`，同时终止正在运行的 Agent 流、待合成句子队列与 TTS 请求。
- **STT 选型策略**：
  - 默认推荐本地离线 **SenseVoice-Small（ONNX / sherpa-onnx）**：中英粤日韩多语混合识别强，CPU 推理约 100~200ms，内存占用 ~300~500MB，完全免费且无公网延迟；部署上推荐独立轻量 sidecar（HTTP / Unix Socket）避免 Go 主程序 CGo 跨平台编译痛点。
  - 同时预留标准 HTTP ASR 接口（兼容 Whisper / OpenAI Audio / 云端 ASR）。
- **Agent 后端适配**：
  - **Hermes 适配器**：优先走 HTTP / Gateway 流式接口（如 OpenAI-Compatible `/v1/chat/completions` 或 Hermes 原生接口），也支持受控 CLI 子进程流式读取，并维护稳定的 `session_key` 保持长期对话记忆。
  - **OpenAI-Compatible 通用适配器**：可直接对接任意支持 Function Calling 的模型网关，配合内置 `Skill Bus` 执行多轮工具调用。
- **TTS 选型策略**：
  - 默认内置 **Edge-TTS**（`zh-CN-XiaoxiaoNeural` / `zh-CN-YunxiNeural`）：零费用、播音级普通话、流式输出快，通过内存解码（如 `mp3` → `24kHz S16LE`）喂入 `AudioPacer`。
  - 可插拔扩展本地开源 TTS（Kokoro / CosyVoice / Piper）或商业云端 TTS（火山豆包 / 阿里云），统一实现 `TTSProvider.SynthesizeStream(ctx, text) (io.ReadCloser, error)`。

#### 模式 B：原生端到端实时语音（按需惰性连接）

- 基于 Gemini Live API（`gemini-3.1-flash-live-preview`），封装并继承全部已验证特性：
  - **惰性生命周期**：仅当 `Activate()` 被调用时建立 WebSocket 会话；`Deactivate()` 时清理 `resumeHandle` 并关闭会话，彻底消除休眠期的空闲断连与资源占用。
  - **长会话连续性**：开启 `SessionResumption` 与 `ContextWindowCompression`（滑动窗口）；收到 `GoAway` 时若正在说话则等待当轮播完再以 150ms 间隔无缝续传重连。
  - **精准打断防护**：维护 `turnInProgress` 与 `dropCurrentTurnAudio`，防止 `Interrupted` 后紧跟的 `TurnComplete` 误触 `OnTurnFinished`。
  - **共享技能挂载**：连接配置中自动将 `Skill Bus` 的工具声明转为 `[]*genai.Tool`，收到 `ToolCall` 时统一交由 `Skill Bus` 执行并返回 `SendToolResponse`。

#### 模式切换机制

- **触发方式**：
  - 模式 A 下：STT 识别出切换口令（如「切换英语模式」「我要练英语」）→ 直接由路由器拦截（不发给 Agent），播放短提示音/语音「已切换到英语陪练模式」→ 激活模式 B。
  - 模式 B 下：监听 `InputTranscription` 命中切回口令（如「切回中文模式」「退出英语模式」）→ 播完简短确认后断开模式 B → 激活模式 A。
  - 休眠触发：若配置 `reset_mode_on_sleep: true`，静音超时或说「再见」进入休眠时自动释放模式 B，下次唤醒回归模式 A。
- **上下文交接（可选）**：模式切换时可从最近对话缓存中抽取最近 `carry_context_turns` 轮的简短摘要，作为 `seedContext` 注入新引擎，保持话题连贯。

---

### 3.5 共享技能与设备控制总线（`internal/skills`）

#### 统一工具契约

```go
type RiskLevel int

const (
    RiskSafe   RiskLevel = iota // 只读或无害操作：直接执行（如查时间、调音量、播音乐）
    RiskMedium                  // 状态变更：记录审计日志后执行（如开关灯、查询服务器状态）
    RiskHigh                    // 高风险/破坏性操作：需语音二次确认（如重启服务、修改生产配置）
)

type Tool interface {
    Name() string
    Description() string
    ParametersSchema() map[string]any // 标准 JSON Schema
    Risk() RiskLevel
    Execute(ctx context.Context, args map[string]any) (string, error)
}
```

#### 规划的四大技能域

1. **基础工具（`skills/core`）**：
   - `get_current_time`：直接读取服务器 `Asia/Shanghai`（或指定 IANA 时区）实时时钟，返回自然中文口语时间（如「下午5点31分」）与 24 小时制/星期，彻底根治大模型时区幻觉。
   - 后续可扩展倒计时/闹钟/日程提醒。
2. **音箱媒体与硬件控制（`skills/speaker`）**：
   - 通过 `open-xiaoai` 的 `run_shell` RPC 调用音箱原生 `ubus` / `mphelper` 接口（详见 `docs/protocol.md`）：
     - 媒体播控：`play_music_url`、`media_pause`、`media_resume`、`media_next`、`media_prev`、`set_volume`。
     - 本地提示音：`play_local_sound`（毫秒级播放 `/usr/share/sound/*.opus`，适合模式切换/工具执行中提示音）。
   - **音频焦点协同**：AI 开始对话时可调用 `player_wakeup(start)` 自动压低背景音乐音量（ducking），播完或休眠时调用 `player_wakeup(stop)` 恢复音乐播放。
3. **智能家居控制（`skills/smarthome`）**：
   - **Home Assistant 适配器**：对接 HA REST / WebSocket API，提供设备状态查询与控制（灯光、空调、窗帘、场景）。
   - **米家适配器（预留）**：支持后续通过 `miio` / 云端协议控制米家生态设备。
4. **服务器 Agent 编排（`skills/agentops`）**：
   - 将 `hermes`、`codex`、`dsh` 封装为受控白名单工具（严禁向模型暴露任意无限制 `bash`）：
     - **输出摘要与截断**：强制将执行结果裁剪/提炼至 `max_result_chars`（默认 600 字）以内再返回给大模型，防止上千行终端日志耗尽 token 或让音箱念十分钟日志。
     - **异步长任务回报**：耗时超过阈值（如 8 秒）的任务先语音回复「已派发给后台执行，完成后告诉你」，完成后主动播报结果摘要。
     - **高风险语音确认**：命中 `RiskHigh` 操作时，返回待确认令牌，要求用户明确语音回复「确认执行」后方可执行。

---

### 3.6 配置、安全与可观测性（`internal/config` & `internal/telemetry`）

- **密钥隔离**：`config.yaml` 仅保存非敏感参数，敏感字段支持 `${ENV_VAR}` 占位符，运行时从 `.env` 或 systemd `EnvironmentFile`（权限 `600`）加载。
- **实时状态快照（`state.json`）**：记录当前模式（`modular` / `native_live`）、对话状态、音箱在线状态、引擎健康度、麦克风收发计数。
- **对话与性能账本（`dialogs.jsonl`）**：
  - 记录每轮 `session_id`、`mode`、`user_text`、`ai_text`、`tool_calls`、`audio_ms`、`tokens`。
  - 分阶段延迟打点：`stt_ms`、`agent_ttft_ms`、`tts_ttfb_ms`、`total_ttfa_ms`，方便持续调优体感延迟。
  - 保留自动截断压缩策略（按最大条数与文件大小限制），防止长期运行撑爆磁盘。

---

## 4. 来自真实硬件验证的工程红线

以下约束已在小米智能音箱 Pro（`OH2P`，固件 `1.62.2`）+ Linux ARM64 服务器 + Cloudflare Tunnel 环境下逐一实测踩坑并验证修复，重构时**必须完整保留**：

| 编号 | 踩坑现象 | 根本原因 | 必须保留的架构设计 |
| :--- | :--- | :--- | :--- |
| 1 | 长文朗读 40s 后卡顿、叠音、半途无声 | 上游 1.36x~10x 突发推流撑爆音箱 `play.go` 的 100 帧无阻塞队列，触发静默丢帧 | 服务端强制经过 `AudioPacer`（1.0x，4800B/帧，600ms pre-roll） |
| 2 | 下行音频包触发连接异常断开 | `coder/websocket` 默认单帧读上限 32769B | `sendPlayStream` 强制按 `8192B` 分片 |
| 3 | 闲置约 2 分钟音箱频繁断线重连 | Cloudflare Tunnel 空闲超时（~130s）触发 EOF | 服务端 25s Ping / 10s Timeout 心跳保活 |
| 4 | 喊「小爱同学」打断后 50 秒不理人 | 唤醒产生 `kws`+`Keyword` 双事件；Gemini `Interrupted` 后紧跟 `TurnComplete` 误挂旧尾音计时 | 打断事件去重 + 递增 `turnGen` + `Reset()` Pacer + 忽略非活跃回合的 `TurnComplete` |
| 5 | 连续聊满 10 分钟后突然卡死 | Gemini Live 单连接 10 分钟硬上限断开时 `isAISpeaking` 未复位 | `SessionResumption` + `GoAway` 平滑续传 + `OnTurnAborted` 强制解禁麦克风 |
| 6 | 问当前时间总差 8 小时 | 实时模型内部时钟为 UTC，纯靠提示词心算容易漏加 8 小时 | 通过 `get_current_time` 工具直读服务器 `Asia/Shanghai` 时钟 |
| 7 | 音箱端启动 `-capture-backend usock` 报错 | 客户端 `init.sh` 的 `preflight()` 按空格解析 URL 参数 | 文档与部署配置统一强调使用 `-capture-backend=usock`（带等号） |

---

## 5. 推荐代码目录结构

```text
xiaoai-voice-hub/
├── cmd/
│   └── voice-hub/
│       └── main.go                 # 进程入口、依赖装配、优雅退出
├── internal/
│   ├── config/                     # YAML + 环境变量展开与校验
│   ├── gateway/                    # WSS 服务、BasicAuth、25s Keepalive、open-xiaoai 协议/RPC
│   ├── session/                    # 对话状态机、唤醒/打断/休眠/模式切换编排
│   ├── audio/                      # AudioPacer 1.0x 节流器、PCM 重采样/解码工具
│   ├── engine/
│   │   ├── engine.go               # VoiceEngine 接口与 Router
│   │   ├── modular/                # 模式 A：VAD + STT + Agent + 流式分句 + TTS 流水线
│   │   └── geminilive/             # 模式 B：Gemini Live 惰性连接、GoAway、SessionResumption
│   ├── stt/                        # SenseVoice HTTP / Whisper / OpenAI ASR 适配器
│   ├── agent/                      # Hermes / OpenAI-Compatible / CLI 适配器
│   ├── tts/                        # Edge-TTS / CosyVoice / Kokoro 适配器 + 分句清洗器
│   ├── skills/                     # Tool Registry、风险控制与各领域插件
│   │   ├── core/                   # get_current_time 等基础工具
│   │   ├── speaker/                # ubus/mphelper 音量、音乐、提示音控制
│   │   ├── smarthome/              # Home Assistant / 米家适配器
│   │   └── agentops/               # 受控服务器 Agent 派活（Hermes/Codex/dsh）
│   └── telemetry/                  # state.json、dialogs.jsonl、延迟打点与日志轮转
├── configs/
│   └── config.example.yaml         # 完整脱敏配置模板
├── deploy/                         # systemd 单元模板、Docker Compose、SenseVoice sidecar 示例
└── docs/
    ├── architecture.md             # 本文档
    ├── protocol.md                 # open-xiaoai 通信协议规范
    └── roadmap.md                  # 分阶段开发路线图
```

---

## 6. 未来演进边界

- **多音箱房间管理**：当前网关为单设备模型，后续可在 `gateway` 引入 `device_id` 会话表，将 `session`、`AudioPacer` 与 `VoiceEngine` 实例按设备隔离，支持家里多台小爱音箱接入同一中枢。
- **Web 控制台**：基于 `state.json` 与 `dialogs.jsonl` 提供轻量只读/配置界面，查看实时对话记录、延迟曲线、切换音色与管理技能开关。
