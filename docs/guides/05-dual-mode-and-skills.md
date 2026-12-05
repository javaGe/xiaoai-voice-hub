# 05 · 双模式切换、音色选择与技能扩展

---

## 1. 双模式演进与分工

| 模式 | 配置值 | 核心链路 | 适用场景 | 成本特点 |
| :--- | :--- | :--- | :--- | :--- |
| **模式 A（模块化管道）** | `modular` | `16kHz PCM → SenseVoice STT → Hermes/Agent → 流式分句 → Edge-TTS → 24kHz PCM` | 日常中文问答、标准无口音普通话播报、服务器 Agent 派活 | STT/TTS 可完全免费，仅消耗 Agent 文本 token |
| **模式 B（原生实时语音）** | `native_live` | `16kHz PCM → Gemini Live → 24kHz PCM` | 英语口语陪练、发音纠正、超低延迟真人感对话 | 惰性按需连接，休眠/模式 A 下 0 连接、0 费用 |

- **Phase 1（当前可用）**：已完整交付统一网关底座、`AudioPacer`、状态机、统一 `Skill Bus`（内置 `get_current_time`）以及**模式 B（Gemini Live 唤醒按需建连 + 建连期防吞字缓冲 + GoAway 无缝续传）**。
- **Phase 2（下一步）**：接入本地 SenseVoice STT sidecar、Hermes / OpenAI-Compatible Agent、流式分句清洗器与 Edge-TTS，实现一句话口令双模式切换（如「切换英语模式」/「切回中文模式」）。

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
- **规划扩展（Phase 3）**：
  - `skills/speaker`：通过 `open-xiaoai` 的 `run_shell` RPC 调用 `ubus mediaplayer` / `mphelper`，支持音乐播放、音量调节、切歌与 `player_wakeup` 背景音压低（ducking）。
  - `skills/smarthome`：Home Assistant / 米家设备控制。
  - `skills/agentops`：受控白名单桥接 `hermes` / `codex` / `dsh`，自带输出摘要截断（默认 600 字）与高风险操作语音二次确认。

---

## 4. 实时观测与日常运维

服务端在 `telemetry.data_dir`（默认 `./data`）下自动维护两个文件：
- `state.json`：实时状态快照（当前引擎模式、对话状态 `sleeping/listening/speaking`、音箱在线状态、Gemini 就绪状态、麦克风收发/丢弃计数）。
- `dialogs.jsonl`：每轮对话账本（`session_id`、用户/AI 文本、音频时长、首包延迟、token 统计），内置按保留天数/最大条数/最大文件大小的自动轮转压缩，不会撑爆磁盘。
