# 音箱端通信协议规范（兼容 `open-xiaoai`）

本文档记录 `xiaoai-voice-hub` 服务端与运行在小爱音箱上的 `open-xiaoai` 客户端之间的 WebSocket 通信协议，供 `internal/gateway` 与 `internal/skills/speaker` 开发直接参考。

---

## 1. 连接建立与认证

- **客户端发起连接**：音箱端通过 `/data/open-xiaoai/server.txt` 配置启动参数并主动连接服务端，例如：
  ```text
  -capture-backend=usock wss://voice.example.com?u=xiaoai&p=your-password
  ```
  > 注意：`-capture-backend=usock` 必须使用等号连接，避免音箱端 `init.sh` 的 `preflight()` 将 `usock` 误判为非法 URL。
- **认证方式**：客户端将 URL 查询参数 `u` / `p` 转为标准 HTTP `Authorization: Basic <base64(user:pass)>` 请求头；服务端在 WebSocket 握手前完成校验。
- **保活机制**：服务端每 `25s` 发送一次 WebSocket `Ping` 帧，超时 `10s` 未收到 `Pong` 则主动断开等待音箱重连。

---

## 2. 消息封装格式

WebSocket 上承载两类帧：

### 2.1 Text 帧（控制信令：RPC 请求、响应、事件）

采用顶层 tagged envelope JSON：

```json
{"Request":  {"id": "uuid", "command": "start_play", "payload": {...}}}
{"Response": {"id": "uuid", "code": 0, "msg": "success", "data": {...}}}
{"Event":    {"id": "uuid", "event": "kws", "data": {...}}}
```

### 2.2 Binary 帧（音频流：`record` / `play`）

二进制消息体内容为 JSON 序列化的 `Stream` 对象（其中 `bytes` 按 Go 标准库规则自动进行 Base64 编码）：

```json
{
  "id": "uuid",
  "tag": "record | play",
  "bytes": "<base64-encoded-raw-pcm>",
  "data": null
}
```

- **上行 `tag="record"`**：音箱采集的 `16000Hz / 1ch / S16_LE` 原始 PCM。
- **下行 `tag="play"`**：服务端下发的 `24000Hz / 1ch / S16_LE` 原始 PCM。
- **分片硬约束**：单条 `play` 消息的原始 `bytes` 长度**不得超过 `8192B`**（Base64 + JSON 封装后约 11KB，确保不触发默认 32769B WebSocket 读上限）。

---

## 3. 客户端暴露的 RPC 指令集（服务端 → 音箱）

服务端可通过 `Request` 主动调用以下音箱端命令：

| Command | Payload | 作用 |
| :--- | :--- | :--- |
| `get_version` | `null` | 获取音箱客户端版本 |
| `start_recording` | `AudioConfig`（见下） | 启动采集（`usock` 模式下接管 `/tmp/mico_aivs_lab/usock/speech.usock`） |
| `stop_recording` | `null` | 停止采集（配合再次 `start_recording` 可在 `usock` 下复位到休眠等待唤醒态） |
| `start_play` | `AudioConfig`（见下） | 启动音箱 `aplay` 流式播放管道 |
| `stop_play` | `null` | 立即杀死 `aplay` 并清空缓冲（用于唤醒词打断） |
| `continue_dialog` | `null` | 通知 `speech.usock` + `pnshelper` 开启下一轮连续拾音 |
| `finish_dialog` | `null` | 结束当前 `usock` 会话 |
| `stop_tts` | `null` | 终止音箱原生 TTS 播报 |
| `run_shell` | `"shell command string"` | 在音箱上执行 shell 命令并返回 `{stdout, stderr, exit_code}` |

### 标准 `AudioConfig` 参数

```json
// start_recording（上行 16kHz）
{
  "backend": "usock",
  "pcm": "noop",
  "channels": 1,
  "bits_per_sample": 16,
  "sample_rate": 16000,
  "period_size": 360,
  "buffer_size": 1440
}

// start_play（下行 24kHz）
{
  "pcm": "noop",
  "channels": 1,
  "bits_per_sample": 16,
  "sample_rate": 24000,
  "period_size": 360,
  "buffer_size": 1440
}
```

> **硬件缓冲提示**：音箱端 `AudioPlayer.Play()` 内部通道容量为 `100` 帧且为非阻塞写入（满即静默丢弃），因此服务端必须通过 `AudioPacer` 按 1.0x 速率匀速投喂。

---

## 4. 音箱上报事件（音箱 → 服务端）

| `event` | `data` 示例 | 触发时机与服务端处理 |
| :--- | :--- | :--- |
| `kws` | `{"Type":"Keyword"}` | 检测到唤醒词「小爱同学」；进入对话或触发打断 |
| `speech` | `{"type":"Keyword","turn_id":1}` | `usock` 唤醒流就绪（常与 `kws` 成对到达，服务端必须去重） |
| `speech` | `{"type":"FollowUp","turn_id":2}` | `continue_dialog` 后的连续对话新一轮拾音开始 |
| `speech` | `{"type":"End","turn_id":1}` | 硬件判定本句语音结束（模式 A 触发 STT；模式 B 发 `AudioStreamEnd`） |
| `speech` | `{"type":"Cancelled","turn_id":1}` | 本轮拾音被取消（如再次唤醒打断） |
| `instruction` | 文件监听行事件 | 音箱原生指令日志变化（调试/扩展参考） |
| `playing` | 播放状态枚举 | 音箱原生播放器状态变化 |

---

## 5. 音箱本地媒体与控制原语参考（供 `skills/speaker` 使用）

通过 `run_shell` RPC 可直接调用固件内置命令（已在 `open-xiaoai` 客户端 `speaker.go` 中验证）：

- **播放网络音频 URL**：
  ```sh
  ubus -t 5 call mediaplayer player_play_url '{"url":"https://example.com/song.mp3","type":1}'
  ```
- **播放暂停 / 继续 / 切歌 / 播报状态**：
  ```sh
  mphelper play
  mphelper pause
  mphelper mute_stat
  ubus -t 1 call mediaplayer player_play_operation '{"action":"next","media":"wakeup_local"}'
  ubus -t 1 call mediaplayer player_play_operation '{"action":"prev","media":"wakeup_local"}'
  ```
- **音频焦点与背景音乐压低（Ducking）**：
  ```sh
  ubus -t 1 call mediaplayer player_wakeup '{"action":"start"}'
  ubus -t 1 call mediaplayer player_wakeup '{"action":"stop"}'
  ```
- **毫秒级播放内置提示音（`.opus`）**：
  ```sh
  ubus -t 1 call mediaplayer player_play_url '{"url":"file:///usr/share/common_sound/multirounds_tone.opus","type":1}'
  ```
- **原生离线/系统 TTS 提示**：
  ```sh
  /usr/sbin/tts_play.sh '你好，小爱语音中枢已连接'
  ```
