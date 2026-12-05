# Attribution Notice

本目录（`hardware/oh2p/flash-tool/`）中的 `flash` 脚本与使用说明参考并整理自：

1. [`idootop/open-xiaoai`](https://github.com/idootop/open-xiaoai)（MIT License，by Del Wang）
2. [`stevenjoezhang/xiaoai-agent`](https://github.com/stevenjoezhang/xiaoai-agent)（`deploy/flash-tool`，LGPL-3.0）
3. 底层 Amlogic USB 刷机工具 `macos/update` 源自 [`@khadas/utils`](https://github.com/khadas/utils/tree/master/aml-flash-tool) 与 `@numbqq` 编译版本。

`flash-watch-macos.sh` 与 `fetch-flash-bin.sh` 为 `xiaoai-voice-hub` 项目结合真机 `OH2P 1.62.2`（Apple Silicon Mac）实测踩坑补充的自动化增强脚本（MIT License）：
- 解决原版 `flash connect` 中 `sleep 1` 错过音箱 <1s U-Boot 握手窗口的问题（改为 0.1s 高频轮询）。
- 按需从上游拉取 `macos/update` 并校验 SHA256，避免在 Git 仓库中直接分发第三方二进制文件。
