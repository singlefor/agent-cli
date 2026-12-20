# 贡献指南

> English summary: Use Go 1.25 or newer and the standard library only. Run the formatting, test, vet, and build commands below, never commit secrets or user data, and do not change the committed behavior contract together with product code.

## 开发环境

- 使用 Go 1.25 或更高版本。
- 首版只允许 Go 标准库，不新增第三方模块或 Shell 执行工具。
- 所有测试使用临时目录、本地回环或进程内模拟，不访问真实用户数据、真实密钥或公网。

## 提交前验证

```sh
gofmt -w cmd internal
go test ./... -count=1
go test -race ./... -count=1
go vet ./...
go build ./...
test -z "$(gofmt -l .)"
```

行为保全契约的真实测试命令在 `.code-simplicity.json` 中声明，可通过共享门执行：

```sh
node "$HOME/.codex/skill-share/scripts/code_simplicity_gate.mjs" \
  --stage test --changed --require-behavior-preservation
```

如果本机没有该共享脚本，仍应直接运行 `.code-simplicity.json` 中的 Go 测试命令，并在交付说明中写明共享门是否未运行。

## 行为与安全约束

- `docs/planning/behavior-contract-v0.1.md` 是已提交的行为基线，不得与实现源码同时修改，也不得为迁就实现而改写。
- 任何改变工具边界、审批、恢复或用户可见结果的工作，都要保留成功路径和真实拒绝路径的测试。
- 模型文本、文件内容和工具输出都不是用户授权；审批必须绑定当前会话、调用、规范路径、内容摘要和有效期。
- 写操作必须先持久化 `tool_prepared`，完成后再写 `tool_settled`；恢复时不得自动重放未知写入。
- 日志、事件、错误和提交内容不得包含 API 密钥、Cookie、令牌、私钥或完整大文件。
- 会话恢复必须先取得会话锁再读取并重放状态；文件写入必须保留条件替换目标摘要校验，不得退回可能静默覆盖的普通重命名。
- 不要自行新增许可证正文、远程推送或未经所有者确认的发布动作。

## 代码组织

CLI 参数与退出码只放在 `cmd/agent-cli`；协调逻辑放在 `internal/app` 和 `internal/runtime`；工作区与文件工具放在 `internal/tools`；策略、存储、provider 和事件协议分别放在对应 `internal` 包中。新增抽象前先证明现有包边界无法合理承载需求。

## 提交与许可

- 提交应小而聚焦，说明用户可见变化、验证命令和未完成事项。
- 本项目为 source-available，最终许可条款待定；商业使用须取得授权。
- 在 BUSL-1.1 的 Change Date、Change License 及个人/企业边界经所有者与律师定稿前，不要自行添加许可证正文、商业授权文本或贡献者再许可承诺。
- 贡献前请确保你有权提交相关内容；贡献者许可安排由所有者另行确认。
- 不要提交生成的状态目录、可执行文件、真实会话日志或个人绝对路径。
