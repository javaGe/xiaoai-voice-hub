# 05 · 双模式切换、音色选择与技能扩展

---

## 1. 双模式演进与分工

| 模式 | 配置值 | 核心链路 | 适用场景 | 成本特点 |
| :--- | :--- | :--- | :--- | :--- |
| **模式 A（模块化管道）** | `modular` | `16kHz PCM → SenseVoice STT → Hermes/Agent → 流式分句 → Edge-TTS → 24kHz PCM` | 日常中文问答、标准无口音普通话播报、服务器 Agent 派活 | STT/TTS 可完全免费，仅消耗 Agent 文本 token |
| **模式 B（原生实时语音）** | `native_live` | `16kHz PCM → Gemini Live → 24kHz PCM` | 英语口语陪练、发音纠正、超低延迟真人感对话 | 惰性按需连接，休眠/模式 A 下 0 连接、0 费用 |

两种模式均已完整跑通并支持一句话口令无缝切换（可在 `config.yaml` 的 `dialog.mode_switch` 中自定义）：
- **切入模式 B**：喊「切换语音模式」「进入语音模式」「切换英语模式」「进入英语模式」；切换时可自动携带最近 `carry_context_turns`（默认 4 轮）对话摘要。
- **切回模式 A**：喊「切换智能模式」「切回智能模式」「切回中文模式」；或在说「再见」/ 静音 45 秒休眠后自动断开 Gemini Live 并回归默认模式 A（`reset_mode_on_sleep: true`）。

---

## 2. Gemini Live 常用音色参考（模式 B）

修改 `config.yaml` 中的 `engines.native_live.speech.voice` 并重启服务即可切换：
- **`Leda`（Youthful / 年轻柔和）**：语气亲切自然，适合日常闲聊与英语口语陪练（默认推荐）。
- **`Kore`（Firm / 沉稳干练）**：声线稳重、吐字扎实，念中文问答与长文时声调最稳。
- **`Zephyr`（Bright / 明亮清脆）**：音色偏明亮活泼。

---

## 3. 共享技能总线（`internal/skills`）

所有工具只需实现一次 `skills.Tool` 接口即可同时注册给模式 A 的 Agent 与模式 B 的 Gemini Function Calling：
- **已内置（Phase 1）**：`get_current_time`（直读服务器 `Asia/Shanghai` 或指定 IANA 时区，返回中文口语时间、24 小时制、日期与星期，彻底根治 UTC+8 时差问题）。
- **已内置（Phase 3 · 音箱媒体播放 `media` + `skills/speaker`）**：
  - 支持**滚动临时缓存 + 播完即删**（默认仅占当前与预缓下一首共 ~10–15MB 硬盘），通过现有 WSS 域名暴露带短时 HMAC 签名的 `/media/stream/<id>.mp3` 供音箱拉流，不暴露曲库或控制口。
  - 音源可插拔：本地目录（`local_dirs`）→ `yt-dlp`（默认 `youtube` 主源 + `bilibili` 兜底，自动转 128k MP3 并支持 YouTube Mix 自动电台续播）→ 外部 HTTP 音源（兼容 `lx-go` 接口）。
  - 控制 API 强制仅绑定 `127.0.0.1:4398` 供同机 Hermes 调用；同时内置高频语音直截（下一首、上一首、暂停、继续、停止播放、大声点/小声点/音量调到 XX、单曲循环/列表循环/随机播放）与唤醒 `player_wakeup` 背景音压低协同。
    - 常用回环接口：`GET /api/media/status`、`POST /api/media/play`、`POST /api/media/play_list`、`POST /api/media/pause`、`POST /api/media/resume`、`POST /api/media/stop`、`POST /api/media/next`、`POST /api/media/prev`、`POST /api/media/volume`、`POST /api/media/mode`。
  - 服务端前置依赖（启用 `media.ytdlp.enabled: true` 时）：在 VPS 上安装 `yt-dlp` 与 `ffmpeg`（如 `pipx install yt-dlp` 或系统包管理器安装），并在 `.env` 填入 `XIAOAI_MEDIA_PUBLIC_URL=https://your-voice-domain`。
- **规划扩展（Phase 3）**：
  - `skills/smarthome`：Home Assistant / 米家设备控制。
  - `skills/agentops`：受控白名单桥接 `hermes` / `codex` / `dsh`，自带输出摘要截断（默认 600 字）与高风险操作语音二次确认。

---

## 4. 实时观测与日常运维

服务端在 `telemetry.data_dir`（默认 `./data`）下自动维护两个文件：
- `state.json`：实时状态快照（当前引擎模式、对话状态 `sleeping/listening/speaking`、音箱在线状态、Gemini 就绪状态、麦克风收发/丢弃计数）。
- `dialogs.jsonl`：每轮对话账本（`session_id`、用户/AI 文本、音频时长、首包延迟、token 统计），内置按保留天数/最大条数/最大文件大小的自动轮转压缩，不会撑爆磁盘。
- **可选实时监控 SSE 流（`/live/stream`）**：在 `.env` 同时配置 `XIAOAI_LIVE_ADDR`（建议仅绑定 `127.0.0.1:4400` 或内网/VPN 地址）与 `XIAOAI_LIVE_TOKEN` 后启用，强制 Bearer 令牌鉴权，并自动对推送草稿与日志中的疑似密钥进行正则脱敏。
