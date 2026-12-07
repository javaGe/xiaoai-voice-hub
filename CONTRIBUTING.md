# 参与贡献（Contributing Guide）

感谢你关注 **XiaoAI Voice Hub**！无论是新增音箱机型适配、扩展技能（智能家居 / AgentOps）、优化语音延迟还是改进文档，我们都非常欢迎。

---

## 1. 开发前必读

在修改核心代码前，请先阅读以下三份文档以了解架构契约与真机踩坑总结：
1. [AGENTS.md](AGENTS.md) — 硬件与协议不可破坏的不变量（`AudioPacer` 1.0x 节流、8KB 分片、25s Ping、唤醒打断去重、`OnTurnAborted` 释放麦克风等）。
2. [docs/architecture.md](docs/architecture.md) — 系统分层、双模式路由与技能总线设计。
3. [docs/protocol.md](docs/protocol.md) — 与 `open-xiaoai` 音箱客户端的 WebSocket 线协议规范。

---

## 2. 本地测试与校验

提交 PR 前，请至少完成以下检查：

```bash
# 1. Go 单元测试与竞态检测
go test -race ./...
go vet ./...

# 2. 跨架构静态编译检查
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/voice-hub
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./cmd/voice-hub

# 3. 硬件补丁脚本单测（如改动 hardware/oh2p/client-patch）
node --test hardware/oh2p/client-patch/test/ssh-password.test.mjs

# 4. SenseVoice Sidecar 语法检查（如改动 deploy/sensevoice）
python3 -m py_compile deploy/sensevoice/server.py

# 5. 必须通过：安全与脱敏门禁
./scripts/sanitize-check.sh
```

---

## 3. 安全与脱敏红线（强制）

- 严禁在任何代码、配置文件、测试用例、日志截图或文档中包含真实 API Key、Basic Auth 密码、小米账号凭证、个人公网域名、内网/VPN IP 或本地绝对路径。
- 若新增了新的配置或密钥字段，请同步：
  1. 在 `configs/config.example.yaml` 中使用 `${ENV_VAR}` 占位符；
  2. 在 `configs/env.example` 中添加脱敏示例；
  3. 如有新增本地敏感文件名，请补充至 `.gitignore` 与 `scripts/sanitize-check.sh`。

---

## 4. 提交流程

1. Fork 本仓库并基于 `main` 创建功能分支（如 `feat/smarthome-ha`、`fix/pacer-jitter`）。
2. 保持提交原子化，遵循 [Conventional Commits](https://www.conventionalcommits.org/)（如 `feat:`、`fix:`、`docs:`、`chore:`）。
3. 发起 Pull Request，按模板填写改动说明、验证方式与是否涉及硬件不变量。
