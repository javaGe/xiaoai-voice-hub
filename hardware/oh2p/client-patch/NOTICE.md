# Attribution & License Notice

本目录（`hardware/oh2p/client-patch/`）的固件解包、补丁与打包脚本内嵌自以下开源项目，特此致谢并明确来源：

1. **直接上游**：[`stevenjoezhang/xiaoai-agent`](https://github.com/stevenjoezhang/xiaoai-agent)（`deploy/client-patch` 目录）
   - 协议：`GNU Lesser General Public License v3.0 (LGPL-3.0)`（完整协议见本目录 `LICENSE`）
   - 贡献内容：针对 Xiaomi 智能音箱 Pro（`OH2P` / 固件 `1.62.2`）验证过的补丁集、macOS 兼容修复（OpenSSL 8 字符 salt、`stat -f %z`、`mksquashfs -p` 补回 `/dev/console`、支持 `MI_TOKEN` `passToken` 登录绕过风控）。
2. **原始上游**：[`idootop/open-xiaoai`](https://github.com/idootop/open-xiaoai)（by Del Wang，MIT License）
   - 贡献内容：原始小爱固件解包/补丁工作流与核心补丁思路。

## 重要提醒
- 本目录仅保留构建脚本、补丁文件与单元测试，**严禁**将真实 `.env`、`.mi.json`、`assets/*.squashfs` 原厂固件包或 `node_modules/` 提交至仓库。
- 使用前请复制 `.env.example` 为 `.env` 并填写个人参数，制作完成并刷机验证成功后务必删除 `.env`、`.mi.json` 与 `temp/`。
