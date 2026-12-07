# XiaoAI Voice Hub

> 把小米小爱音箱升级为**双模式 AI 语音中枢 + 个人 Agent 语音入口 + 流媒体音乐播放器**的开源 Go 服务端网关。

[![Go Version](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-34d399.svg)](LICENSE)
[![Device Verified](https://img.shields.io/badge/Verified-Xiaomi_OH2P_1.62.2-22d3ee.svg)](hardware/supported-devices.yaml)
[![Architecture](https://img.shields.io/badge/Mode-Dual_Voice_Engine-a78bfa.svg)](#为什么采用双模式共存)
[![Security](https://img.shields.io/badge/Secrets-Sanitized_%26_Zero_Public_Ports-fb7185.svg)](#安全与隐私设计)

[功能亮点](#核心能力) · [系统架构](#系统架构) · [快速开始](#快速开始quick-start) · [AI 自动搭建](#路径-a直接让-ai-帮你从-0-到-1-搭建推荐) · [语音指令](#内置语音指令速查) · [文档导航](#文档导航) · [项目进度](#项目进度)

---

## 这是什么项目？

只需在云服务器、树莓派或家庭软路由上部署本网关，**无需修改 `open-xiaoai` 音箱端代码**，即可让已开启 SSH 的小爱音箱同时具备三大核心能力：

1. **模式 A（默认 · 智能模式）**：`本地离线 SenseVoice STT → Hermes / OpenAI 兼容 / CLI Agent → 流式分句清洗 → 标准中文 Edge-TTS / HTTP TTS`
   - 播音级标准普通话、**零实时语音 API 费用**、可直连你的个人 Agent（如 Hermes 或任意 OpenAI 兼容接口）完成查资料、联网问答、日程/消息派活等复杂任务。
2. **模式 B（按需 · 语音 / 英语模式）**：`Google Gemini Live 端到端原生实时语音`
   - **惰性按需连接（Lazy Connect）**，平时休眠或处于模式 A 时保持断开（**0 连接、0 费用**）；喊一句「切换英语模式」或「切换语音模式」即可进入超低延迟原生对话与英语发音纠音，聊完休眠自动断开回归默认模式 A。
3. **语音点歌与流媒体播控**：
   - 支持**本地曲库 / `yt-dlp`（YouTube、SoundCloud、Bilibili）/ 外部 HTTP 音源**三级可插拔回退；采用**滚动临时缓存 + 播完即删**（常驻仅占 ~10–15MB 磁盘）、HMAC 短时签名音频流、高频切歌/暂停/调音量**零 LLM 延迟本地直截**，以及唤醒自动压低背景音。

---

## 系统架构

### 1. 双模式 AI 语音中枢总体架构

![XiaoAI Voice Hub 双模式总体架构图](docs/assets/architecture-overview.svg)

### 2. 语音点歌与流媒体播放全链路架构

![XiaoAI Voice Hub 语音点歌与流媒体播放架构图](docs/assets/media-playback-architecture.svg)

---

## 为什么采用「双模式共存」？

| 维度 | 模式 A：智能模式（`modular`，默认） | 模式 B：语音 / 英语模式（`native_live`，按需） |
| :--- | :--- | :--- |
| **核心链路** | `16kHz PCM → 本地 SenseVoice STT → Agent → 流式分句 → Edge-TTS → 24kHz PCM` | `16kHz PCM → Gemini Live → 24kHz PCM` |
| **中文播报质量** | 播音级标准普通话（晓晓 / 云希等，自动清洗 Markdown 与网址） | 原生端到端语音，中文偶带轻度外语腔 |
| **API 成本结构** | STT / TTS 可完全免费，仅消耗 Agent 文本 Token | 按实时音视频 Token 计费（**休眠 / 模式 A 期间断开 = 0 费用**） |
| **Agent 派活能力** | 直接接入 Hermes / OpenAI 兼容 / CLI Agent，支持持久记忆与复杂任务 | 原生挂载共享 Skill Bus Function Calling |
| **英语发音陪练** | 仅文本识别，无法捕捉发音细节 | 原生音频直入直出，可听发音细节并逐句纠音 |
| **实测首字延迟** | 约 `1.8 ~ 2.8s`（首句 8 字遇标点即并行合成） | 约 `1.0 ~ 1.5s`（建连期 FIFO 缓冲防吞开头字） |

---

## 核心能力

- **零侵入兼容 `open-xiaoai` 客户端**：支持 `-capture-backend=usock` 硬件离线唤醒（待机 0 录音上传）与 `noop` 回退，无需改写音箱端二进制；停止客户端即可一键还原原生小爱。
- **真机实战打磨的音频稳定性（`AudioPacer`）**：所有下行语音统一经 `1.0x` 实时节流队列（`4800B / 100ms`、`600ms` pre-roll）与 `8192B` 分片发送，彻底根治音箱 `aplay` 缓冲溢出的卡顿、叠音与半途静音。
- **毫秒级唤醒打断（Barge-In）**：长文朗读途中喊「小爱同学」，去重配对事件、递增回合代数 `turnGen`、瞬间 `Reset()` 清空节流队列并丢弃旧回合残留包，立即承接新问题。
- **完整的连接与会话防呆**：内置 `25s` WebSocket Ping 保活（适配 Cloudflare Tunnel ~130s 空闲超时）、Gemini `SessionResumption + GoAway` 突破 10 分钟连接上限、异常强制解禁麦克风、45 秒静音自动休眠。
- **统一技能总线 & 流媒体播控**：内置精确北京时间工具 `get_current_time`（根治 UTC+8 时差）、音箱媒体控制工具 `speaker_media`、本机回环控制口 `127.0.0.1:4398`（支持 Agent 异步 `defer` 点歌与预缓自动电台）。
- **脱敏遥测与实时监控**：自动记录 `data/state.json` 与按大小/条数自动轮转的 `data/dialogs.jsonl`；可选开启内网 SSE 实时监控 `/live/stream`（强制 Bearer 令牌鉴权 + 自动正则密钥脱敏）。

---

## 快速开始（Quick Start）

![XiaoAI Voice Hub 从 0 到 1 部署路线图与双模式状态流转](docs/assets/quickstart-workflow.svg)

本项目同时为 **AI Coding Agent** 和 **人类开发者** 准备了可直接落地的搭建路径：

### 路径 A：直接让 AI 帮你从 0 到 1 搭建（推荐）

如果你正在使用 **Codex / Claude Code / Cursor / Antigravity** 等 AI 编程助手，克隆本仓库后，直接把下面这段话发给它即可：

```text
请先阅读本仓库的 AGENTS.md 和 docs/guides/ai-setup-runbook.md，
然后严格按 Stage 0 ~ Stage 5 带我从 0 到 1 搭建 XiaoAI Voice Hub。
每完成一个 Stage 请先做门禁校验再推进；所有密钥、小米凭证、域名和内网 IP 只能让我写入权限 0600 的 .env，绝对不要写入代码、日志或 Git 提交。
```

AI 会自动完成环境体检、引导你安全配置凭证与线刷音箱、在服务器编译并托管服务端（含可选 SenseVoice STT sidecar）、配置 WSS 隧道与音箱开机自启，并在收尾前运行 `./scripts/sanitize-check.sh` 校验脱敏。

---

### 路径 B：开发者手工分步部署

#### Step 0 · 检查硬件与环境
- 确认音箱为已验证机型（如 **Xiaomi 智能音箱 Pro `OH2P`，固件 `1.62.2`，切勿升级固件**），准备一根支持数据传输的 Type-C 线与一台 Linux 服务器（Go `1.24+` 或 Docker）。
- 运行环境自检脚本：
  ```bash
  git clone https://github.com/javaGe/xiaoai-voice-hub.git
  cd xiaoai-voice-hub
  ./scripts/doctor.sh
  ```
- 详见 [00 · 准备工作与前置条件清单](docs/guides/00-prerequisites.md)。

#### Step 1 · 音箱免拆机刷机并开启 SSH（若已开启 SSH 可跳过）
- 使用内置工具打包补丁固件并通过 A/B 双分区线刷（保留 `boot1` 原厂完整备份，支持随时救砖）：
  ```bash
  # 1. 打包补丁固件（详见 hardware/oh2p/client-patch/README.md）
  cd hardware/oh2p/client-patch
  cp .env.example .env && chmod 600 .env   # 填入纯数字 MI_USER / MI_PASS / MI_DID / SSH_PASSWORD
  npm ci && npm run build
  rm -f .env .mi.json                      # 打包完成后立即清理敏感凭证

  # 2. 捕获 U-Boot 并线刷（macOS 示例）
  cd ../flash-tool
  ./fetch-flash-bin.sh
  ./flash-watch-macos.sh
  ```
- 验收门禁：`ssh root@<音箱IP>` 登录成功。详见 [01 · 补丁固件打包、USB 线刷与开启 SSH](docs/guides/01-flash-speaker.md)。

#### Step 2 · 部署服务端（含可选本地离线 SenseVoice STT）
1. **编译并准备脱敏配置（Linux 服务器）**：
   ```bash
   go test -race ./...
   go build -trimpath -ldflags="-s -w" -o bin/voice-hub ./cmd/voice-hub

   sudo mkdir -p /opt/xiaoai-voice-hub/data
   sudo cp bin/voice-hub /opt/xiaoai-voice-hub/
   sudo cp configs/config.example.yaml /opt/xiaoai-voice-hub/config.yaml
   sudo cp configs/env.example /opt/xiaoai-voice-hub/.env
   sudo chmod 600 /opt/xiaoai-voice-hub/.env
   ```
   编辑 `/opt/xiaoai-voice-hub/.env`（用 `openssl rand -hex 12` 生成 `XIAOAI_WS_PASSWORD`，按需填入 `AGENT_API_KEY` / `GEMINI_API_KEY` / `XIAOAI_MEDIA_PUBLIC_URL`），按需调整 `config.yaml`。

2. **（使用模式 A 时）部署本地离线 SenseVoice STT Sidecar**（仅监听 `127.0.0.1:4401`，CPU 免费运行）：
   - 按 [deploy/sensevoice/README.md](deploy/sensevoice/README.md) 约 2 分钟完成部署并验证 `curl -s http://127.0.0.1:4401/health`。
   - 若仅先体验模式 B（Gemini Live），可在 `config.yaml` 中设 `dialog.default_mode: "native_live"`、`engines.modular.enabled: false`，无需部署 Sidecar。

3. **托管启动（`systemd` 或 Docker Compose）**：
   ```bash
   sudo cp deploy/systemd/xiaoai-voice-hub.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now xiaoai-voice-hub
   curl -i http://127.0.0.1:4399/   # 门禁：看到 HTTP/1.1 401 Unauthorized 即成功
   ```
   - Docker 部署与详细参数见 [02 · 部署 XiaoAI Voice Hub 服务端](docs/guides/02-deploy-server.md)。

#### Step 3 · 配置公网加密 WSS 入口
- **推荐 Cloudflare Tunnel（零公网端口暴露）**：在 Cloudflare Zero Trust 中将 `voice.example.com` 指向 `HTTP -> 127.0.0.1:4399`。
- 也可使用 [Caddy](deploy/reverse-proxy/Caddyfile.example) 或 [Nginx](deploy/reverse-proxy/nginx.conf.example)。
- 验收门禁：`./scripts/doctor.sh --wss-url https://voice.example.com` 返回 `HTTP 401`。详见 [03 · 配置公网 WSS 加密入口](docs/guides/03-network-tunnel.md)。

#### Step 4 · 安装音箱客户端并设为开机自启
```bash
./hardware/oh2p/install-client.sh \
  --ip 192.168.1.100 \
  --ws-url "wss://voice.example.com?u=xiaoai&p=YOUR_WS_PASSWORD" \
  --enable-autostart
```
- 验收门禁：音箱播报欢迎语，且服务端 `data/state.json` 显示 `speaker_connected: true`。详见 [04 · 安装音箱客户端与开机自启](docs/guides/04-setup-speaker-client.md)。

#### Step 5 · 6 项真机验收
1. 喊「小爱同学」唤醒并提问，验证 1~3 秒内流式播报且支持连续多轮追问。
2. 问「现在几点了，今天星期几？」，验证北京时间精确无 8 小时偏差。
3. 长文播报中途喊「小爱同学」，验证毫秒级打断并承接新问题。
4. 喊「切换英语模式 / 切换语音模式」切入 Gemini Live 练口语，再喊「切回智能模式」回归模式 A。
5. （启用 `media.enabled: true`）尝试「放一首晴天」「下一首」「音量调到 40」「暂停播放」。
6. 说「再见」或静音 45 秒，确认休眠并自动释放模式 B 连接。

---

## 内置语音指令速查

| 场景 | 语音口令示例（可在 `config.yaml` 自定义） | 说明 |
| :--- | :--- | :--- |
| **切换至模式 B** | `切换语音模式` / `进入语音模式` / `切换英语模式` / `进入英语模式` | 按需惰性连接 Gemini Live，可携带最近 N 轮摘要 |
| **切回模式 A** | `切换智能模式` / `切回智能模式` / `切回中文模式` | 立即断开 Gemini Live，回归免费本地 STT + Agent + TTS |
| **随时打断** | 播报中途直接喊 `小爱同学` | 毫秒级清空节流队列、停止旧播报并听取新指令 |
| **主动休眠** | `再见` / `拜拜` / `停止` / `结束对话` / `退出对话` | 礼貌道别后进入休眠（或静音 45 秒自动休眠） |
| **高频媒体直截** | `下一首` / `切歌` / `上一首` / `暂停` / `继续` / `停止播放` | **零 LLM 延迟**本地拦截执行，不消耗大模型 Token |
| **音量与循环模式** | `大声点` / `小声点` / `音量调到 50` / `单曲循环` / `列表循环` / `随机播放` | 直接通过音箱 `ubus` / 本地队列生效 |
| **点歌与实时时间** | `放一首周杰伦的晴天` / `放点适合写代码的轻音乐` / `现在几点了` | Agent / Skill Bus 自动检索转码、续播电台或查询时间 |

---

## 项目目录结构

```text
xiaoai-voice-hub/
├── cmd/voice-hub/                # Go 服务端主入口（单二进制，支持 -config / -capture-backend）
├── internal/
│   ├── audio/                    # AudioPacer 1.0x 实时节流器与单测
│   ├── config/                   # YAML 配置加载、${ENV_VAR} 展开与严格校验
│   ├── gateway/                  # open-xiaoai WebSocket 协议网关（Auth/Ping/8KB分片/RPC）
│   ├── session/                  # 对话状态机（唤醒去重、Barge-In、休眠、双模式路由）
│   ├── engine/
│   │   ├── modular/              # 模式 A 引擎（STT → Agent → 流式分句 → TTS）
│   │   └── geminilive/           # 模式 B 引擎（Gemini Live 惰性连接、FIFO 缓冲、GoAway）
│   ├── stt/                      # SenseVoice 本地 / Whisper HTTP / OpenAI ASR 适配器
│   ├── agent/                    # Hermes / OpenAI-Compatible / CLI Agent 适配器
│   ├── tts/                      # 流式分句清洗器、Edge-TTS 与 HTTP TTS 适配器
│   ├── media/                    # 可插拔音源（本地/yt-dlp/HTTP）、滚动缓存、HMAC 签名流与回环控制口
│   ├── skills/                   # 双引擎共享技能总线（core/time、speaker/media）
│   └── telemetry/                # state.json、自动轮转 dialogs.jsonl 与内网脱敏 SSE 流
├── deploy/
│   ├── sensevoice/               # 本地离线 SenseVoice + Edge-TTS 兜底 Python Sidecar 与 systemd 沙箱
│   ├── systemd/                  # xiaoai-voice-hub systemd 服务模板
│   ├── docker/                   # 多阶段 Dockerfile 与 docker-compose.yml
│   └── reverse-proxy/            # Cloudflare Tunnel、Caddy 与 Nginx 示例
├── hardware/oh2p/                # OH2P 补丁固件脚本、0.1s 高频刷机脚本与音箱一键装机脚本
├── configs/                      # 脱敏配置模板 config.example.yaml 与密钥模板 env.example
├── docs/                         # 架构图 SVG、协议规范、路线图、0→1 指南与 AI Setup Runbook
└── scripts/                      # 环境体检 doctor.sh 与提交前防泄露门禁 sanitize-check.sh
```

---

## 安全与隐私设计

- **最小暴露面**：默认全部内部服务仅监听 `127.0.0.1`（主网关 `:4399`、媒体控制口 `:4398`、SenseVoice Sidecar `:4401`），推荐经 Cloudflare Tunnel 零公网入站端口暴露唯一 WSS 入口。
- **分级鉴权与防注入**：
  - WebSocket 强制 HTTP Basic Auth 校验；
  - 媒体播放流 `/media/stream/{id}.mp3` 使用短时有效 `HMAC-SHA256` 常量时间验签，仅放行已登记曲目；
  - 下发音箱的播放 URL 做严格防 Shell / JSON 注入校验；
  - 可选 SSE 实时监控 `/live/stream` 强制配置令牌且内置正则脱敏，避免日志输出 API Key。
- **密钥零入库门禁**：所有真实密钥仅保存在权限 `0600` 的 `.env` 中，已在 `.gitignore` 中全面屏蔽。每次提交或分享代码前请运行：
  ```bash
  ./scripts/sanitize-check.sh
  ```
- 详见 [SECURITY.md](SECURITY.md)。

---

## 文档导航

### 从 0 到 1 完整搭建指南（人类 & AI 通用）
- **[00 · 准备工作与前置条件清单](docs/guides/00-prerequisites.md)**：机型矩阵、线材、小米账号、API Key 与主机依赖。
- **[01 · 补丁固件打包、USB 线刷与开启 SSH](docs/guides/01-flash-speaker.md)**：`OH2P 1.62.2` 免拆机线刷、0.1s 高频 U-Boot 捕获与双分区救砖。
- **[02 · 部署 XiaoAI Voice Hub 服务端](docs/guides/02-deploy-server.md)**：Go 编译、模式 A/B 配置、SenseVoice Sidecar、`systemd` 与 Docker Compose。
- **[03 · 公网 WSS 加密接入](docs/guides/03-network-tunnel.md)**：Cloudflare Tunnel（零端口暴露）、Caddy 与 Nginx 配置。
- **[04 · 安装音箱客户端与开机自启](docs/guides/04-setup-speaker-client.md)**：一键部署 ARMv7 客户端、`-capture-backend=usock` 联调与 `/data/init.sh`。
- **[05 · 双模式切换、音色、点歌与技能扩展](docs/guides/05-dual-mode-and-skills.md)**：模式 A/B 分工、音色选型、媒体控制 API 与遥测观测。
- **[06 · 高频踩坑与排查速查表](docs/guides/06-troubleshooting.md)**：全链路真机踩坑 FAQ。
- **[AI Agent 专属 0→1 执行剧本](docs/guides/ai-setup-runbook.md)**：面向 Codex / Claude Code / Antigravity 的 Stage 0~5 协作脚本。

### 架构与工程文档
- **[系统架构设计](docs/architecture.md)** · **[音箱线协议规范](docs/protocol.md)** · **[开发路线图](docs/roadmap.md)**
- **[硬件与刷机配套说明](hardware/README.md)** · **[SenseVoice Sidecar 说明](deploy/sensevoice/README.md)**
- **[配置模板](configs/config.example.yaml)** · **[环境变量模板](configs/env.example)** · **[AI 开发协作约束](AGENTS.md)**
- **[贡献指南](CONTRIBUTING.md)** · **[安全政策](SECURITY.md)** · **[免责声明](DISCLAIMER.md)** · **[开源协议 (MIT)](LICENSE)**

---

## 项目进度

- ✅ **Phase 1 · 网关底座与模式 B（Gemini Live）**：`open-xiaoai` 协议网关、1.0x `AudioPacer`、对话状态机、惰性按需建连、建连期防吞字 FIFO 缓冲、`GoAway/SessionResumption`、`get_current_time`、遥测账本与内网脱敏 SSE 监控。
- ✅ **Phase 2 · 模式 A（模块化管道）与双模式无缝切换**：本地离线 SenseVoice Sidecar、Hermes / OpenAI-Compatible / CLI Agent 适配、流式分句与语音清洗、Edge-TTS / HTTP TTS、一句话口令切换双模式及上下文交接。
- ✅ **Phase 3（部分完成）· 语音点歌与流媒体播控**：`internal/media` + `internal/skills/speaker`（本地 / `yt-dlp` / 外部 HTTP 三级音源、64MB 滚动缓存播完即删、HMAC 签名流、自动电台续播、高频语音直截、唤醒背景音压低）。
- ✅ **Phase 4 · 开源工程化**：全套 0→1 文档与 AI Runbook、架构图与部署图、`systemd` / Docker 模板、GitHub Actions CI 与安全脱敏门禁。
- 🚧 **后续扩展（欢迎 PR）**：`skills/smarthome`（Home Assistant / 米家控制）、`skills/agentops`（受控白名单服务器巡检与高风险二次确认）、更多小爱音箱机型适配。

---

## 致谢与来源声明

本项目在设计、协议兼容与硬件刷机脚本方面参考并整合了以下优秀开源项目（详见各子目录 `NOTICE.md` 与 `LICENSE`）：

- [cxjava/open-xiaoai](https://github.com/cxjava/open-xiaoai)（MIT License：音箱端 Go ARMv7 客户端、`speech.usock` 硬件唤醒接管与基础线协议）
- [idootop/open-xiaoai](https://github.com/idootop/open-xiaoai)（MIT License：原始小爱音箱固件补丁思路与 macOS 刷机脚本基础）
- [stevenjoezhang/xiaoai-agent](https://github.com/stevenjoezhang/xiaoai-agent)（LGPL-3.0：`hardware/oh2p/client-patch/` 内嵌补丁脚本与 `OH2P 1.62.2` macOS 适配）
- [k2-fsa/sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx)（Apache-2.0：本地离线 SenseVoice 语音识别运行时）
