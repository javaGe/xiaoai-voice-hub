## 改动摘要
简述本次 PR 解决的问题或新增的能力。

## 关联 Issue
Closes #

## 变更类型
- [ ] Bug 修复
- [ ] 新功能 / 新技能 / 新适配器
- [ ] 文档 / 架构图 / 部署模板完善
- [ ] 重构 / 测试补充

## 提交前自查清单
- [ ] 已运行 `go test -race ./...` 且全部通过（如改动 Go 代码）
- [ ] 已运行 `./scripts/sanitize-check.sh` 且通过（**无任何真实密钥、域名、个人路径或内网 IP**）
- [ ] 未破坏 `AGENTS.md` 中的硬件与协议不变量（1.0x `AudioPacer`、8KB 分片、25s Ping、打断去重与异常释放麦克风）
- [ ] 相关文档与配置模板（`configs/config.example.yaml` / `configs/env.example`）已同步更新
