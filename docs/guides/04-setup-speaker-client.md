# 04 · 安装音箱端客户端、联调与开机自启

> **客户端来源**：音箱端使用 [`cxjava/open-xiaoai`](https://github.com/cxjava/open-xiaoai)（MIT License）预编译的 Go ARMv7 单二进制客户端。服务端完全兼容标准客户端协议，无需改写音箱端代码。

---

## 1. 一键安装到音箱（推荐）

在你的 Mac / Linux 电脑上直接执行本仓库提供的安装脚本（将 IP、域名和密码替换为实际值）：
```bash
./hardware/oh2p/install-client.sh \
  --ip 192.168.1.100 \
  --ws-url "wss://voice.example.com?u=xiaoai&p=YOUR_WS_PASSWORD"
```
*(若音箱 SSH 需要旧版 Dropbear 兼容算法，额外加 `--legacy-ssh`。)*

脚本会自动完成：
1. 下载 `client_Linux_armv7.tar.gz` 与官方守护脚本 `init.sh`。
2. 上传并解压到音箱 `/data/open-xiaoai/`。
3. 写入 `/data/open-xiaoai/server.txt`：
   ```text
   -capture-backend=usock wss://voice.example.com?u=xiaoai&p=YOUR_WS_PASSWORD
   ```
   > **硬件红线**：`-capture-backend=usock` 必须使用**等号**连接，否则音箱端 `init.sh` 的 `preflight()` 会把 `usock` 误判为非法 URL 导致启动失败。

---

## 2. 前台试运行与语音联调

SSH 登录音箱并在前台启动，便于直观观察连接日志：
```bash
ssh root@192.168.1.100
/data/open-xiaoai/init.sh start
```

正常连上后，你会听到音箱播报欢迎语（`你好，小爱语音中枢已连接`），同时服务端日志出现：
- `✅ 已连接`
- `🎙️ start_recording OK (16kHz mono)`
- `🔈 start_play OK (24kHz mono)`

此时按以下清单做 5 项联调验收：
1. **硬件唤醒**：喊「小爱同学」→ 开口说话（中英文均可），正常 1~2 秒回复。
2. **连续对话**：AI 讲完后无需再喊唤醒词，直接继续追问。
3. **实时北京时间**：问「现在几点了，今天星期几？」→ 验证与北京时间分秒不差。
4. **唤醒词秒打断**：让它背一首长诗或讲一个长故事，中途喊「小爱同学」→ 验证立即停播并承接新问题。
5. **主动/静音休眠**：说「再见」或静音等待 45 秒 → 服务端日志打印进入休眠且按需断开 Gemini，不再产生任何空闲连接与费用。

---

## 3. 配置开机自启（后台守护）

前台按 `Ctrl+C` 停止试运行后，在音箱 SSH 中执行（或重新运行 `install-client.sh` 并加上 `--enable-autostart`）：
```sh
cat <<'EOF' > /data/init.sh
#!/bin/sh
sleep 10
/data/open-xiaoai/init.sh daemon
EOF
chmod +x /data/init.sh
/data/open-xiaoai/init.sh daemon
/data/open-xiaoai/init.sh status
```
看到输出 `running` 即全部完成！以后断电重启，音箱会在开机 10 秒后自动启动守护进程并重连服务端。

日常音箱端常用运维命令：
```sh
/data/open-xiaoai/init.sh status   # 查看状态
/data/open-xiaoai/init.sh stop     # 停止客户端
/data/open-xiaoai/init.sh daemon   # 后台启动
```

下一步：[05 · 双模式切换、音色选择与技能扩展](05-dual-mode-and-skills.md)。
