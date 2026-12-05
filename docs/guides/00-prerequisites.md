# 00 · 准备工作与前置条件清单

在动手刷机与部署前，请逐项核对以下条件，能省掉 80% 的排查时间。

---

## 1. 硬件与机型要求

| 机型 | 型号代码 | 验证状态 | 黄金固件版本 | 是否需拆机 | 刷机方式 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Xiaomi 智能音箱 Pro** | `OH2P` | ✅ 真机全流程验证 | **`1.62.2`** | ❌ 无需拆机 | 底部凹槽 Type-C 口线刷 |
| **小爱音箱 Pro** | `LX06` | 社区支持 | 参考 `open-xiaoai` | ❌ 无需拆机 | 参考 `open-xiaoai` |

> **关键提醒**：
> 1. 查看音箱底部标签确认型号为 `OH2P`，并在「米家 App → 音箱 → 设置 → 固件更新」确认版本为 `1.62.2`。**切勿点击任何固件升级！**
> 2. 准备一根**支持数据传输的 Type-C 数据线**（纯充电线不行）。在 Apple Silicon Mac（M1/M2/M3/M4）上，若双头 Type-C 线无法触发 U-Boot 识别，**强烈建议改用「USB-A 转 Type-C 数据线」接扩展坞/转接头**。
> 3. 建议在路由器后台将音箱的局域网 IP 绑定为静态 IP，方便后续 SSH 运维。

---

## 2. 账号与 API Key 准备

### 2.1 小米账号信息（仅用于一次性下载原厂底包）
- **小米纯数字账号 ID（`MI_USER`）**：打开「米家 App → 我的 → 点顶部头像 → 小米账号」获取纯数字 ID。**不要用手机号**，否则拉取 OTA 固件易报 `401 Unauthorized`。
- **小米账号密码（`MI_PASS`）** 与 **音箱名称（`MI_DID`）**（例如 `Xiaomi智能音箱Pro`）。
- 如遇登录风控/验证码，按 `01-flash-speaker.md` 获取浏览器 Cookie 中的 `passToken`（`MI_TOKEN`）即可。

### 2.2 Google Gemini API Key（模式 B：英语口语陪练 / 实时语音）
1. 打开 [Google AI Studio](https://aistudio.google.com/app/apikey)（需要可用地区网络，如美国/新加坡/日本）。
2. 点击 **Create API key** 创建并妥善保存（以 `AIza` 开头）。Free Tier 免费层即可跑通联调与日常体验。
3. 在你的服务器上验证网络与 Key 是否通畅：
   ```bash
   curl -s "https://generativelanguage.googleapis.com/v1beta/models?key=YOUR_GEMINI_API_KEY" | head -n 20
   ```
   能返回包含 `models/gemini-` 的 JSON 列表即表示通过。

> **关于订阅说明**：个人 ChatGPT Plus / Google One 订阅无法直接用于音箱实时语音流，必须通过官方开发者 API Key 或自建/开源语音管道（模式 A）接入。

---

## 3. 主机与工具环境准备

### 3.1 本地刷机电脑（推荐 macOS，Windows 见说明）
- **macOS**：安装 [Homebrew](https://brew.sh/)、`git`、`Node.js`（v20+）、`Python 3`，以及刷机/解包必需依赖：
  ```bash
  brew install libusb-compat squashfs
  ```
  > 若本机已有 Node.js、Python 3 和 `squashfs`，**无需安装 Docker**，可直接本机制作补丁固件。
- **Windows**：需安装 Git Bash、Docker Desktop 与 Amlogic USB 驱动，使用 Amlogic USB Burning Tool 或 Linux/WSL 刷写。

### 3.2 服务端主机（云服务器 / 树莓派 / 家庭软路由）
- 推荐 **Linux（AMD64 / ARM64）**，例如海外轻量 VPS（直连 Gemini API 延迟低，实测美西节点约 65ms）。
- 安装 **Go 1.24+**（或 Docker）与公网 WSS 暴露方式之一：
  - **Cloudflare Tunnel（强烈推荐）**：零公网端口开放、不影响已有 443 服务、自动提供 `wss://`。
  - **Caddy / Nginx**：自有域名 + 443 端口反向代理。

可执行一键体检脚本检查当前环境：
```bash
./scripts/doctor.sh
```

准备好后进入下一步：[01 · 制作补丁固件、USB 线刷与开启 SSH](01-flash-speaker.md)。
