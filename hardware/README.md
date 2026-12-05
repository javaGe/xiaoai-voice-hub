# 硬件刷机与音箱端配套工具 (`hardware/`)

本目录收纳「从原厂小爱音箱到接入 `xiaoai-voice-hub` 服务端」所需的全部音箱端辅助脚本、补丁与配置模板。

## 目录说明

- `supported-devices.yaml`：已验证机型、推荐固件版本与免拆机/刷机注意事项。
- `oh2p/client-patch/`：小爱音箱固件解包、打补丁（Dropbear SSH、自定义 root 密码、禁用自动 OTA、`/data/init.sh` 开机自启钩子）与 `squashfs` 重打包脚本。
  - **参考来源**：完整参考并内嵌自 [`stevenjoezhang/xiaoai-agent`](https://github.com/stevenjoezhang/xiaoai-agent)（`deploy/client-patch`，LGPL-3.0），其上游源自 [`idootop/open-xiaoai`](https://github.com/idootop/open-xiaoai)（MIT）。详见 `oh2p/client-patch/NOTICE.md` 与 `oh2p/client-patch/LICENSE`。
- `oh2p/flash-tool/`：macOS USB Type-C 线刷脚本与实战增强的 **0.1s 高频 U-Boot 捕获脚本**（`flash-watch-macos.sh`）。
  - **参考来源**：`flash` 脚本参考自 [`idootop/open-xiaoai`](https://github.com/idootop/open-xiaoai) 与 [`stevenjoezhang/xiaoai-agent`](https://github.com/stevenjoezhang/xiaoai-agent)（基于 `@khadas/utils`）。仓库默认不直接提交厂商二进制 `macos/update`，运行 `./fetch-flash-bin.sh` 可自动拉取并校验 SHA256。
- `oh2p/install-client.sh`：一键下载指定版本的 [`cxjava/open-xiaoai`](https://github.com/cxjava/open-xiaoai)（MIT）ARMv7 客户端并部署至音箱 `/data/open-xiaoai/`，写入带 `-capture-backend=usock` 规范的 `server.txt` 与开机自启 `/data/init.sh`。
- `oh2p/templates/`：音箱端 `server.txt` 与 `/data/init.sh` 参考模板。

## 使用顺序

请按以下文档循序渐进操作：
1. `docs/guides/00-prerequisites.md`
2. `docs/guides/01-flash-speaker.md`
3. `docs/guides/04-setup-speaker-client.md`
