# XiaoAI Voice Hub

将已开启 SSH / 运行 `open-xiaoai` 客户端的小米小爱音箱，升级为**双模式 AI 语音中枢**的服务端项目。

无需修改音箱端现有客户端，只需在云端或局域网服务器部署本网关，即可让同一台小爱音箱同时拥有：

- **模式 A（默认 · 中文智能助手与 Agent 派活）**：`本地离线 STT → Hermes / 自定义 Agent → 标准中文 TTS` —— 播音级标准普通话、零实时语音 API token 消耗、原生执行服务器任务与技能。
- **模式 B（按需 · 英语口语陪练与原生实时语音）**：`Gemini Live 端到端语音` —— 惰性按需连接，日常不使用时零连接、零费用；喊一句「切换英语模式」即可听发音纠音、做超低延迟真人对话。
- **共享技能与设备控制层**：统一工具总线同时服务两种模式，持续扩展精确时间、音箱音乐/音量控制、智能家居（Home Assistant / 米家）以及服务器 Agent 编排（Hermes / Codex / dsh）。

---

## 为什么采用「双模式共存」？

| 维度 | 模式 A：模块化 Agent 管道（默认） | 模式 B：原生端到端实时语音（按需） |
| :--- | :--- | :--- |
| **核心链路** | `PCM → 本地 STT → Agent → 标准 TTS → PCM` | `PCM → Gemini Live → PCM` |
| **中文播报质量** | 播音级标准普通话（Edge-TTS / 本地开源 TTS） | 原生语音略带外语腔 |
| **API 费用结构** | 仅消耗 Agent 自身文本 token（STT/TTS 可完全免费） | 按实时音视频 token 计费（平时休眠不连接 = 0 费用） |
| **干活与工具能力** | 直接对接 Hermes / 自定义 Agent，复杂任务更强 | 支持 Function Calling，适合轻量实时工具 |
| **英语发音陪练** | 仅识别文字，无法捕捉发音细节 | 原生音频直入直出，可听发音细节并纠音 |
| **典型首字延迟** | 约 1.8 ~ 2.8s（按句流式 TTS） | 约 1.0 ~ 1.5s |

---

## 核心特性

- **兼容 `open-xiaoai` 音箱端协议**：支持 `speech.usock` 硬件唤醒接管与 `noop` 回退，复用音箱原生唤醒词，无需改写音箱端二进制。
- **生产级播放稳定性（`AudioPacer`）**：服务端内置 1.0x 实时节流队列，解决上游模型/TTS 突发推流撑爆音箱有限 `aplay` 缓冲导致的卡顿、叠音与半途静音。
- **唤醒词随时打断（Barge-In）**：长文播报期间喊「小爱同学」毫秒级清空队列、重置播放器并丢弃旧回合残留包，立即承接新指令。
- **完善的会话生命周期**：支持结束口令主动休眠、静音超时自动休眠、WebSocket 心跳保活（适配 Cloudflare Tunnel / Nginx 反向代理）、Gemini `GoAway` 平滑续传。
- **插件化技能总线**：统一工具接口，支持风险分级与危险操作语音确认，避免长日志撑爆上下文。

---

## 架构概览

![XiaoAI Voice Hub 架构概览](docs/assets/architecture-overview.svg)

```mermaid
flowchart LR
    Speaker["小爱音箱 (open-xiaoai client)<br/>speech.usock / aplay / ubus"]
    GW["Device Gateway<br/>WSS + Auth + 25s Keepalive + 8KB 分片"]
    SM["Dialog Coordinator<br/>唤醒 / 打断 / 休眠 / 模式切换"]
    PACER["AudioPacer<br/>1.0x 实时节流队列"]

    subgraph Engines["双语音引擎路由 (VoiceEngine Router)"]
        ModeA["模式 A (默认)<br/>本地 STT → Hermes / Agent → 标准 TTS"]
        ModeB["模式 B (按需)<br/>Gemini Live 原生语音 (惰性连接)"]
    end

    subgraph Skills["共享技能与控制总线 (Skill Bus)"]
        S1["基础工具 (精确时间 / 提醒)"]
        S2["音箱媒体 (音乐 / 音量 / 提示音)"]
        S3["智能家居 (HA / 米家)"]
        S4["服务器 Agent (Hermes / Codex / dsh)"]
    end

    Speaker <-->|WSS Text+Binary| GW
    GW <--> SM
    SM <--> Engines
    Engines --> PACER --> GW
    Engines <--> Skills
    S2 -.->|run_shell / ubus RPC| GW
```

---

## 文档导航

### 从 0 到 1 完整搭建指南（人类 & AI 通用）
- **[00 · 准备清单与环境检查](docs/guides/00-prerequisites.md)**：机型矩阵、线材、小米账号、Gemini API Key 与主机依赖。
- **[01 · 补丁固件打包、USB 线刷与开启 SSH](docs/guides/01-flash-speaker.md)**：`OH2P 1.62.2` 免拆机线刷、0.1s 高频 U-Boot 捕获与双分区救砖。
- **[02 · 部署 XiaoAI Voice Hub 服务端](docs/guides/02-deploy-server.md)**：Go 编译、配置模板、`systemd` 与 Docker Compose。
- **[03 · 公网 WSS 加密接入](docs/guides/03-network-tunnel.md)**：Cloudflare Tunnel（零端口暴露）、Caddy 与 Nginx 配置。
- **[04 · 安装音箱客户端与开机自启](docs/guides/04-setup-speaker-client.md)**：一键部署 ARMv7 客户端、`-capture-backend=usock` 联调与 `/data/init.sh`。
- **[05 · 双模式切换、音色与技能扩展](docs/guides/05-dual-mode-and-skills.md)**：模式 A/B 分工、音色选型与工具总线。
- **[06 · 高频踩坑与排查速查表](docs/guides/06-troubleshooting.md)**：全链路真机踩坑 FAQ。
- **[AI Agent 专属 0→1 执行剧本](docs/guides/ai-setup-runbook.md)**：可直接把本仓库交给 Codex / Claude Code 等 AI 工具，按 Stage 0~5 一步步协作搭完。

### 架构与工程规范
- **[架构设计文档](docs/architecture.md)**：完整分层设计、状态机、`AudioPacer` 原理、双模式引擎抽象、技能总线、硬件工程红线与 Go 目录结构。
- **[音箱通信协议规范](docs/protocol.md)**：`open-xiaoai` WebSocket 帧格式、客户端 RPC 清单、事件语义与音箱 `ubus` 控制原语参考。
- **[分阶段开发路线图](docs/roadmap.md)**：Phase 1 ~ Phase 4 的清晰拆解、交付物与验收标准。
- **[硬件与刷机配套目录](hardware/README.md)**：内嵌补丁脚本（含上游来源与独立协议说明）、高频刷机脚本与音箱一键装机脚本。
- **[配置模板](configs/config.example.yaml)**：完整的脱敏配置示例（密钥模板见 [configs/env.example](configs/env.example)）。
- **[AI 协作与开发约束](AGENTS.md)**：面向后续开发会话的工程规范与不可破坏的硬件不变量。
- **[免责声明](DISCLAIMER.md)** 与 **[开源协议 (MIT)](LICENSE)**。

---

## 项目状态

当前已完成 **0→1 全链路文档/脚本体系与 Phase 1 服务端核心**：
- ✅ 0→1 硬件刷机脚本内嵌、音箱端部署脚本、全套实操指南与 AI Runbook。
- ✅ Phase 1 Go 服务端核心：统一 `open-xiaoai` 网关底座、1.0x `AudioPacer`、对话状态机、共享 `Skill Bus`（内置精确北京时间 `get_current_time`）、模式 B Gemini Live（唤醒按需惰性建连 + 建连期防吞字缓冲 + `GoAway`/`SessionResumption`）、`state.json`/`dialogs.jsonl` 遥测与全套竞态单测。
- 🚧 Phase 2（下一步）：模式 A 本地离线 SenseVoice STT → Hermes/OpenAI Agent → 流式分句 Edge-TTS 与双模式一句话切换。

---

## 致谢与来源声明

本项目在设计、协议兼容与硬件刷机脚本方面参考并整合了以下优秀开源项目（详见各子目录 `NOTICE.md` 与 `LICENSE`）：
- [cxjava/open-xiaoai](https://github.com/cxjava/open-xiaoai)（MIT License：音箱端 Go ARMv7 客户端、`speech.usock` 硬件唤醒接管与基础线协议）
- [idootop/open-xiaoai](https://github.com/idootop/open-xiaoai)（MIT License：原始小爱音箱固件补丁思路与 macOS 刷机脚本基础）
- [stevenjoezhang/xiaoai-agent](https://github.com/stevenjoezhang/xiaoai-agent)（LGPL-3.0：`hardware/oh2p/client-patch/` 内嵌补丁脚本与 `OH2P 1.62.2` macOS 适配）
