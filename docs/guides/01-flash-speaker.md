# 01 · 制作补丁固件、USB 线刷与开启 SSH（OH2P `1.62.2`）

> **风险提示**：请先阅读根目录 `DISCLAIMER.md`。本流程利用 `OH2P` 双分区机制，仅刷写 `system0` 并保留原厂 `system1` 作为救砖后路；写入过程中切勿拔线或断电。
>
> **脚本来源说明**：本仓库 `hardware/oh2p/client-patch/` 内嵌自 [`stevenjoezhang/xiaoai-agent`](https://github.com/stevenjoezhang/xiaoai-agent)（LGPL-3.0，基于 [`idootop/open-xiaoai`](https://github.com/idootop/open-xiaoai) MIT）；`hardware/oh2p/flash-tool/` 整合了 `@khadas/utils` 刷机流程与本项目的 `0.1s` 高频 U-Boot 捕获脚本。

---

## 第一步：制作 `1.62.2` 补丁固件

补丁会在原厂 `1.62.2` 根文件系统中注入 4 项改动（详见 `hardware/oh2p/client-patch/patches/`）：
1. `01-ssh.patch`：固化 Dropbear SSH 服务。
2. `02-login.patch`：设置自定义 root 登录密码。
3. `03-ota.patch`：禁用小米官方自动 OTA 升级，防止补丁被覆盖。
4. `04-start.patch`：增加 `/data/init.sh` 开机自启钩子。

### 1.1 配置 `.env`
```bash
cd hardware/oh2p/client-patch
cp .env.example .env
```
编辑 `.env`，填入：
- `MI_USER`：小米**纯数字账号 ID**（切勿用手机号）。
- `MI_PASS`：小米账号密码。
- `MI_DID`：音箱在米家 App 中的名称（如 `Xiaomi智能音箱Pro`）。
- `SSH_PASSWORD`：刷机后音箱 SSH 的 `root` 密码（建议改成自己的密码，默认 `open-xiaoai`）。

> **若登录触发风控/验证码（常见）**：
> 1. 浏览器打开 [小米账号官网](https://account.xiaomi.com/) 完成登录与验证码验证。
> 2. 按 `Option + Command + I` 打开开发者工具 → **Application** → **Cookies** → `https://account.xiaomi.com`。
> 3. 复制 `passToken` 的值，取消 `.env` 中 `MI_TOKEN=...` 的注释并粘贴保存。

### 1.2 安装依赖并一键构建（macOS 免 Docker）
```bash
npm install
npm run build
```
构建成功后会在 `assets/mico_all_616cd9d93_1.62.2/` 下生成：
- `root.squashfs`（原厂镜像，请备份留作救砖）
- `root-patched.squashfs`（约 30MB，已自动补回 `/dev/console` 并按原厂 `xz` 参数打包）

*(注：如使用 Docker 打包，请参考 `hardware/oh2p/client-patch/README.md`，Apple Silicon 需开启 Rosetta `linux/amd64` 模拟。)*

---

## 第二步：USB Type-C 线刷（最易踩坑，严格按顺序操作）

### 2.1 下载并校验 macOS 刷机工具
```bash
cd ../flash-tool
./fetch-flash-bin.sh
```

### 2.2 高频捕获 U-Boot 握手窗口
`OH2P` 上电瞬间的 U-Boot 握手窗口**不到 1 秒**，原版 `sleep 1` 极易错过。请使用增强版高频监听脚本：
```bash
./flash-watch-macos.sh
```
监听启动后，操作硬件：
1. 将支持数据传输的 **Type-C 线**插在音箱底部凹槽与 Mac 之间并**保持不动**（若 C-to-C 线始终抓不到，请换 **USB-A 转 Type-C 线**接扩展坞）。
2. **拔掉音箱电源线**（不是拔 Type-C 线！），确认指示灯完全熄灭，等 3 秒再**重新插上电源**（无需按任何物理按键）。
3. 如 macOS 弹出「允许配件连接」，立即点**允许**。

看到 `✅ 成功捕获音箱 U-Boot 刷机模式！` 即表示握手成功，音箱停留在刷机等待状态。

### 2.3 执行刷机三连（切勿拔线或断电）
在同一个终端窗口依次执行：
```bash
# 1. 设置启动延时 15 秒（以后方便救砖）
./flash delay 15

# 2. 切换默认启动分区为 boot0
./flash switch boot0

# 3. 将补丁固件写入 system0 分区（保留原厂 system1）
./flash system system0 ../client-patch/assets/mico_all_616cd9d93_1.62.2/root-patched.squashfs
```
> 若写入 `system0` 时偶发 USB I/O 报错，重新拔插电源触发 `flash-watch-macos.sh` 后重跑上述三条命令即可。

刷写成功后，**拔掉 Type-C 线与电源线**，等待 3 秒重新插电开机。

---

## 第三步：验证 SSH 登录并清理本地敏感文件

### 3.1 登录音箱 SSH
等待约 30~60 秒音箱连上 Wi-Fi，在米家 App（音箱 → 设置 → 网络信息）或路由器后台查看音箱局域网 IP，在**系统自带终端**执行：
```bash
ssh root@<音箱局域网IP>
```
首次连接输入 `yes` 回车，然后输入 `.env` 里设置的 `SSH_PASSWORD`。看到 `root@...:~#` 即表示刷机彻底成功！

> **排查提示**：
> - 若较新版本 OpenSSH 连接超时或报算法不兼容，改用：
>   ```bash
>   ssh -4 -o IPQoS=none \
>     -o HostKeyAlgorithms=+ssh-rsa \
>     -o PubkeyAcceptedAlgorithms=+ssh-rsa \
>     -o KexAlgorithms=+diffie-hellman-group14-sha1,diffie-hellman-group1-sha1 \
>     root@<音箱局域网IP>
>   ```
> - 若在 IDE 终端出现 `No route to host`，通常是 macOS 本地网络隐私权限或代理 TUN 模式拦截，请直接在 macOS 自带「终端（Terminal）」中执行。

### 3.2 清理小米账号敏感凭证（重要）
确认 SSH 正常登录后，立即清理打包阶段留下的小米凭证：
```bash
cd ../client-patch
rm -f .env .mi.json
rm -rf temp
```

---

## 附：万一需要恢复原厂系统（救砖指南）
因为原厂系统完整保留在 `boot1` / `system1`，随时可用同样方式进入 U-Boot 握手后执行：
```bash
cd hardware/oh2p/flash-tool
./flash-watch-macos.sh
./flash switch boot1
```
断电重启即可秒回原厂系统；也可将备份的原厂 `root.squashfs` 重新刷回 `system0`。

下一步：[02 · 部署 XiaoAI Voice Hub 服务端](02-deploy-server.md)。
