# 06 · 高频踩坑与排查速查表（真机实战总结）

以下所有条目均来自小米智能音箱 Pro（`OH2P` / 固件 `1.62.2`）+ Apple Silicon Mac + Linux ARM64 服务器 + Cloudflare Tunnel 真实搭建过程中的实测踩坑与根因修复。

| 阶段 | 症状 | 根本原因 | 解决方案 |
| :--- | :--- | :--- | :--- |
| **固件打包** | 登录小米账号报 `401 Unauthorized` | `MI_USER` 填了手机号或触发登录风控验证码 | `MI_USER` 必须填纯数字小米账号 ID；触发风控则用浏览器登录 `account.xiaomi.com` 复制 `passToken` 填入 `MI_TOKEN` |
| **USB 线刷** | 反复拔插永远捕获不到 U-Boot | 1) 拔成了 Type-C 线而非电源线；2) 双头 C-to-C 线不触发识别；3) 原版 `sleep 1` 错过 <1s 握手窗口 | 保持数据线不动（优先 USB-A 转 C 线接扩展坞），使用 `./flash-watch-macos.sh`（0.1s 轮询）后**拔插电源线** |
| **USB 线刷** | 刷 `system0` 途中报 USB I/O 错误 | 线材或扩展坞瞬间抖动 | 重新拔插电源进入 U-Boot，重跑 `delay 15` / `switch boot0` / `system system0` 即可 |
| **SSH 登录** | `ssh root@<IP>` 超时或报算法错误 | 新版 OpenSSH 默认禁用 Dropbear 旧算法或 Wi-Fi QoS 异常 | 加 `-4 -o IPQoS=none -o HostKeyAlgorithms=+ssh-rsa -o PubkeyAcceptedAlgorithms=+ssh-rsa -o KexAlgorithms=+diffie-hellman-group14-sha1,diffie-hellman-group1-sha1` |
| **SSH 登录** | macOS 某些终端报 `No route to host` | macOS 本地网络隐私权限或代理 TUN 模式拦截局域网网段 | 换 macOS 自带「终端（Terminal）」操作，或为局域网网段添加代理直连规则 |
| **音箱启动** | `init.sh start` 报非法 URL | `server.txt` 写成了 `-capture-backend usock`（空格分隔） | 必须带等号写成 `-capture-backend=usock wss://...` |
| **公网连通** | 闲置约 2 分钟音箱反复断线重连 | Cloudflare Tunnel 空闲超时（~130s）触发 EOF | 本项目已内置 `25s` Ping / `10s` Timeout 心跳保活，确认未把 `ws_keepalive_interval_sec` 调大超过 60s |
| **语音播放** | 下行语音触发 `StatusMessageTooBig` 断连 | `coder/websocket` 单帧默认上限 32769B | 本项目 `gateway` 强制按 `8192B` 分片发送（Base64 后 ~11KB） |
| **长文播报** | 朗读超过 30~40 秒卡顿、叠音、半途无声 | 上游 1.36x~10x 突发推流撑爆音箱 100 帧缓冲触发静默丢帧 | 本项目所有下行音频强制经 `AudioPacer` 1.0x（`4800B/100ms`、`600ms` pre-roll）推送 |
| **唤醒打断** | 喊「小爱同学」打断后 50 秒不理人 | `kws`+`speech(Keyword)` 成对触发；旧回合残留 `TurnComplete` 误挂旧尾音计时 | 本项目已做唤醒去重 + 递增 `turnGen` + `Reset()` Pacer + `dropCurrentTurnAudio` 丢弃旧回合尾包 |
| **长对话** | 连续聊满 10 分钟后突然卡死不理人 | Gemini Live 单连接 10 分钟硬上限断开时 `isAISpeaking` 未复位 | 本项目已启用 `SessionResumption` + `GoAway` 平滑续传 + `OnTurnAborted` 强制解禁麦克风 |
| **时间播报** | 问北京时间总是慢 8 小时 | 实时模型内部时钟为 UTC | 本项目内置 `get_current_time` 工具直读服务器 `Asia/Shanghai` 时钟 |
| **按需建连** | 唤醒后第一句话开头被吞掉几个字 | 惰性建连耗时 ~500ms 期间麦克风已在录音 | 本项目在建连阶段启用有界 FIFO 音频缓冲（`SessionManager`），连上后按序全量 flush |
| **模式 A 识别** | 唤醒后无回复或报 STT 连接被拒 | 本地 SenseVoice Sidecar 未启动或端口非 `127.0.0.1:4401` | 按 `deploy/sensevoice/README.md` 启动服务并验证 `curl -s http://127.0.0.1:4401/health` |
| **语音点歌** | 点歌提示检索失败或音箱无声 | 未安装 `yt-dlp`/`ffmpeg`，或 `.env` 未填 `XIAOAI_MEDIA_PUBLIC_URL` | 在服务端安装 `yt-dlp` 与 `ffmpeg`；确认 `XIAOAI_MEDIA_PUBLIC_URL` 为音箱可访问的 `https://<域名>`；机房 IP 遇 YouTube 验证可配置 `media.ytdlp.cookies_file` |
| **媒体控制 API** | 本机脚本调用 `:4398` 返回 `401` 或无法绑定非回环 IP | 已设置 `XIAOAI_MEDIA_CONTROL_TOKEN` 或尝试将 `control_addr` 设为公网 IP | 请求头附带 `Authorization: Bearer <token>`；出于安全设计，`media.control_addr` 强制仅允许绑定回环地址 |
