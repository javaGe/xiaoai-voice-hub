# AI Agent 专属 0→1 搭建执行剧本（AI Setup Runbook）

> **面向读者**：本文件专供 **Codex / Claude Code / Antigravity 等 AI Coding Agent** 阅读执行。
> 当用户要求你「帮我从 0 到 1 搭建这个小爱音箱 AI 语音项目」时，严格按下面 6 个 Stage 推进。每个 Stage 都明确划分了 **AI 自动执行的命令**、**需要引导用户手动完成的动作** 以及 **进入下一阶段的硬性验收门禁**。

---

## 全局安全与协作规则（执行前必读）
1. **绝不在聊天记录、代码、配置模板或 Git 提交中输出用户的真实密钥、小米密码、`passToken`、真实公网域名或内网 IP**。需要用户填写敏感信息时，创建 `.env`（`chmod 600`）后让用户自行编辑保存。
2. **物理硬件操作必须等待用户明确确认**：拔插电源、插拔 Type-C 线、点击 macOS 权限弹窗、在 Cloudflare 后台配路由等操作由用户完成，AI 负责提前挂好监听与后续校验。
3. **严守硬件红线**：阅读 `AGENTS.md` 中的 6 条不变量，不得在排障时随意删掉 `AudioPacer`、`8192B` 分片、`25s` Ping、`-capture-backend=usock` 等号格式或 `playRestartMu`。

---

## Stage 0 · 硬件确认与环境体检
- **询问用户确认 5 件事**：
  1. 音箱型号是否为 `OH2P` 且固件版本为 `1.62.2`（叮嘱**切勿升级固件**）。
  2. 本地刷机电脑操作系统（macOS Silicon / Intel / Windows）以及是否有一根支持数据传输的 Type-C 线（优先 USB-A 转 C）。
  3. 服务端部署环境（海外 Linux 服务器 SSH 别名 / 本地主机）及是否已有 Cloudflare Tunnel 或域名。
  4. 计划启用的引擎组合：
     - **完整双模式（推荐）**：模式 A（本地 SenseVoice STT + Hermes/OpenAI 兼容 Agent + Edge-TTS）+ 模式 B（Google Gemini Live）。
     - **极简模式 B**：仅先用 Gemini Live（需 Google Gemini API Key，未申请则引导打开 `https://aistudio.google.com/app/apikey`）。
  5. 是否需要启用语音点歌（`media.enabled: true`，需在服务器安装 `yt-dlp` 与 `ffmpeg`）。
- **AI 自动执行**：
  - 运行 `./scripts/doctor.sh` 检查本机工具链。
  - macOS 缺少依赖时执行 `brew install libusb-compat squashfs`（无需强迫用户装 Docker，本机有 Node.js + Python3 + squashfs 即可打包）。
- **门禁**：型号/固件确认无误，本机依赖齐全。

---

## Stage 1 · 制作 `OH2P 1.62.2` 补丁固件
- **AI 自动执行**：
  - `cd hardware/oh2p/client-patch && cp .env.example .env`
  - 提示用户往 `.env` 填入 `MI_USER`（强调**纯数字小米 ID**，非手机号）、`MI_PASS`、`MI_DID`、`SSH_PASSWORD`。
  - 用户保存后执行 `npm install && npm run build`。
  - 若遇到登录验证码/风控报错：引导用户浏览器登录 `https://account.xiaomi.com` → DevTools → Application → Cookies 复制 `passToken` 填入 `MI_TOKEN`，再重跑 `npm run build`。
- **门禁**：`hardware/oh2p/client-patch/assets/mico_all_616cd9d93_1.62.2/root-patched.squashfs` 与 `root.squashfs` 均生成且大小正常（~30MB）。

---

## Stage 2 · USB Type-C 线刷并验证 SSH
- **AI 自动执行**：
  - `cd hardware/oh2p/flash-tool && ./fetch-flash-bin.sh`
  - 在带 PTY/TTY 的后台会话启动 `./flash-watch-macos.sh`（0.1s 高频轮询）。
- **引导用户操作**：
  - Type-C 线插好不动（若 C-to-C 抓不到，让用户换 USB-A 转 C 线接扩展坞）。
  - **拔掉音箱电源线**（不是拔 Type-C 线），等 3 秒再插回电源；有 macOS 配件弹窗点「允许」。
- **捕获成功后 AI 执行刷机三连**（同一目录）：
  ```bash
  ./flash delay 15
  ./flash switch boot0
  ./flash system system0 ../client-patch/assets/mico_all_616cd9d93_1.62.2/root-patched.squashfs
  ```
- **引导用户验证 SSH**：
  - 拔掉 Type-C 线与电源，重新插电开机等 40 秒。
  - 若 AI 沙箱受 macOS 本地网络/TUN 代理限制报 `No route to host`，引导用户在 macOS 自带「终端」执行 `ssh root@<音箱IP>` 验证登录（必要时附 Dropbear 兼容参数）。
- **安全收尾**：SSH 成功后立即提醒并清理 `hardware/oh2p/client-patch/{.env,.mi.json,temp}`。
- **门禁**：音箱可通过 SSH `root` 登录。

---

## Stage 3 · 部署服务端 `xiaoai-voice-hub`
- **AI 自动执行（目标 Linux 服务器）**：
  - 检查服务器 Go 1.24+ 环境与 Google Gemini API 连通性。
  - 编译并跑单测：`go test -race ./... && go build -o bin/voice-hub ./cmd/voice-hub`。
  - 部署至 `/opt/xiaoai-voice-hub/`，生成 `config.yaml` 与 `.env`（`chmod 600`，`XIAOAI_WS_PASSWORD` 随机生成，`AGENT_API_KEY` / `GEMINI_API_KEY` 等留给用户填入或从安全渠道注入）。
  - 若启用模式 A（默认 `modular`），按 `deploy/sensevoice/README.md` 部署本地离线 SenseVoice Sidecar 并确认 `curl -s http://127.0.0.1:4401/health` 返回 `ok: true`。
  - 若启用语音点歌（`media.enabled: true`），确认服务器已安装 `yt-dlp` 与 `ffmpeg`，并在 `.env` 配置 `XIAOAI_MEDIA_PUBLIC_URL=https://<子域名>` 与随机 `XIAOAI_MEDIA_CONTROL_TOKEN`。
  - 安装并启动 `deploy/systemd/xiaoai-voice-hub.service`。
- **门禁**：`systemctl is-active xiaoai-voice-hub` 为 `active`，且本地 `curl -i http://127.0.0.1:4399/` 返回 `HTTP/1.1 401 Unauthorized`。

---

## Stage 4 · 暴露公网 WSS（Cloudflare Tunnel / 反代）
- **引导用户操作**（若使用 Cloudflare Tunnel）：
  - 在 Cloudflare Zero Trust → Tunnels → Public Hostname 添加 `<子域名>` → `HTTP` → `127.0.0.1:4399`。
- **AI 自动校验**：
  - `./scripts/doctor.sh --wss-url https://<子域名>`
- **门禁**：公网 `https://<子域名>` 返回 `HTTP 401`（路由通畅且鉴权生效）。

---

## Stage 5 · 安装音箱客户端、联调与开机自启
- **执行部署**：
  - 使用 `./hardware/oh2p/install-client.sh --ip <音箱IP> --ws-url "wss://<子域名>?u=xiaoai&p=<密码>"`（若本机受本地网络权限限制，将生成的 3 条命令发给用户在系统终端执行）。
  - 确认 `/data/open-xiaoai/server.txt` 中是 **`-capture-backend=usock`**（带等号）。
- **前台联调验收**：
  - 音箱播报欢迎语；服务端 `data/state.json` 显示 `speaker_connected: true`。
  - 实测 6 项：喊「小爱同学」唤醒 → 连续多轮对话 → 问实时北京时间 → 长文播报中途喊「小爱同学」打断 → 喊「切换语音模式 / 切回智能模式」验证双模式切换（若启用点歌顺手测「放一首歌 / 下一首 / 暂停」）→ 说「再见」休眠并断开 Gemini。
- **设为开机自启**：
  - 写入 `/data/init.sh`（含 `sleep 10`）并执行 `/data/open-xiaoai/init.sh daemon && /data/open-xiaoai/init.sh status` 确认 `running`。
- **最终收尾**：在仓库根目录运行 `./scripts/sanitize-check.sh` 确保未残留任何本地敏感凭证。
