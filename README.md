# Agent CLI

**本地优先、授权前置、可恢复的命令行编码 Agent 运行时。**

> [!IMPORTANT]
> 当前仓库已包含可构建、可运行的 v0.1 竖向切片、确定性离线测试和行为保全基线。首个正式发布前，最终许可条款与发布配置仍待所有者与律师定稿。

[阅读 v0.1 规格](docs/planning/0001-cli-only-v0.1.md) · [查看行为契约](docs/planning/behavior-contract-v0.1.md) · [安全策略](SECURITY.md) · [贡献指南](CONTRIBUTING.md)

## 为什么做

编码 Agent 的可靠性首先取决于执行边界、事件记录和恢复语义，而不是界面数量。先把无界面的运行时做对，后续工具、Skill、MCP、IDE 与远程接入才能复用同一个核心。

## 核心保证

- **授权前置**：模型只能提出修改；只有策略放行并取得用户一次性授权后，工作区内的写入才会发生。
- **未知不猜**：恢复时，目标内容已等于预期结果则记为“已应用但缺少回执”，不重复写入；无法证明终态时标记 `outcome_unknown`，绝不自动重试写操作。
- **过程可核验**：会话以只追加 JSONL 事件日志为事实源，记录工具调用、策略决定、审批与结果；用量与费用单独记账。
- **本地优先**：默认不联网、不遥测、不强制登录；只有选择远端模型时才发送完成当前任务所需的上下文。

## 工作方式

```mermaid
flowchart LR
  A["run / resume"] --> B["ModelProvider"]
  B --> C["策略检查"]
  C -->|允许| D["工具执行"]
  C -->|拒绝| F["持久化拒绝"]
  C -->|需审批| E["一次性审批"]
  E -->|允许| D
  E -->|拒绝| F["持久化拒绝"]
  D --> G["只追加事件日志"]
  F --> G
```

## v0.1 状态与范围

当前实现包含：

- 单个 Go 二进制，仅依赖 Go 标准库。
- `plan` 只读，`act` 写入必须获得一次性人工授权。
- 非交互模式遇到待审批调用直接拒绝，不因无 TTY、超时或内部异常自动放行。
- 工作区内 `list_files`、`read_file`、`write_file`，路径在规范化和解析符号链接后仍受 `os.Root` 边界保护。
- 同目录临时文件加条件原子替换；Linux 与 macOS 支持已有文件原子交换和跨进程会话锁。
- 只追加 JSONL 事件日志、内容寻址大对象、确定性离线 `mock` provider 与最小 `openai-compatible` provider。
- 崩溃恢复只核验目标摘要，不调用模型，也不自动重放写入。

暂不包含：

- IDE/ACP 集成、桌面端、Web UI、HTTP 服务或云控制面。
- 多 Agent 编排、长期记忆、插件市场、自动更新、遥测、账号或付费系统。
- Shell 执行工具：仅靠提示词、命令字符串扫描或一次点击同意不构成安全沙箱。

## 环境要求与构建

- Go 1.25 或更高版本。
- 不引入第三方 Go 模块。
- 离线工作流不需要账号、托管服务或网络访问。

```sh
go build -o agent-cli ./cmd/agent-cli
./agent-cli --version
```

预期版本输出：

```text
agent-cli v0.1.0
```

也可以使用 `go install ./cmd/agent-cli` 安装。

## 命令与退出码

```text
agent-cli --version
agent-cli run [--workspace DIR] [--mode plan|act] [--provider mock|openai-compatible] [--model NAME] [--non-interactive] TASK
agent-cli resume SESSION_ID [--non-interactive]
```

`run` 默认值：

- `--workspace .`
- `--mode plan`
- `--provider mock`

`run` 的参数需放在 `TASK` 之前；`resume` 接受 `--non-interactive` 放在 `SESSION_ID` 前后。

| 退出码 | 含义 |
| --- | --- |
| `0` | 正常完成，或没有需要恢复的写入。 |
| `1` | 运行时、provider、持久化或写入失败。 |
| `2` | CLI 用法错误。 |
| `3` | 策略或审批拒绝。 |
| `4` | 会话需要人工关注：`outcome_unknown`、`applied_without_receipt` 或 `applied_receipt_incomplete`。 |

## 离线确定性示例

`mock` provider 是用于测试和演示的确定性脚本执行器，不是模型。未设置 `AGENT_CLI_MOCK_SCRIPT` 时，它只返回一条离线说明，不调用任何工具。

在仓库根目录运行：

```sh
go build -o agent-cli ./cmd/agent-cli
demo_dir="$(mktemp -d)"
cp examples/workspace/note.txt "$demo_dir/note.txt"

printf 'y\n' | \
  AGENT_CLI_HOME="$demo_dir/state" \
  AGENT_CLI_MOCK_SCRIPT=examples/mock-update.json \
  ./agent-cli run \
    --workspace "$demo_dir" \
    --mode act \
    --provider mock \
    --model mock-v1 \
    "Update note.txt"
```

进程向 stdout 输出 `Updated note.txt.`；审批提示和每行一条脱敏 JSON 事件写入 stderr，同一批事件持久化在 `AGENT_CLI_HOME` 下。输入 `y` 是明确的一次性人工授权，不是自动审批开关。

示例输入与预期输出：

- [`examples/workspace/note.txt`](examples/workspace/note.txt)
- [`examples/mock-update.json`](examples/mock-update.json)
- [`examples/expected-output.txt`](examples/expected-output.txt)

查看会话文件：

```sh
find "$demo_dir/state" -maxdepth 5 -type f -print
```

## 模型接入

### `mock`

- 从 `AGENT_CLI_MOCK_SCRIPT` 读取有序的本地 JSON 脚本。
- 不产生网络流量，不包装成真实模型能力。
- 支持预置最终文本、工具调用和故障注入。

### `openai-compatible`

最小化的 Chat Completions 工具调用适配器，仅使用 `net/http`，不引入供应商 SDK。

配置只来自环境变量：

```sh
export AGENT_CLI_OPENAI_BASE_URL="https://model-gateway.example/v1"
: "${AGENT_CLI_OPENAI_API_KEY:?set the key in your shell environment}"
export AGENT_CLI_MODEL="your-tool-capable-model"

./agent-cli run \
  --mode plan \
  --provider openai-compatible \
  --model "$AGENT_CLI_MODEL" \
  "List the files in this workspace"
```

`AGENT_CLI_OPENAI_API_KEY` 从环境变量读取，也兼容 `OPENAI_API_KEY`。本地回环端点可不提供密钥。远端端点必须使用 HTTPS；明文 HTTP 只允许回环主机。

边界与预算：

- 不自动跟随重定向，避免把 `Authorization` 转发到其他主机。
- 请求默认发送 `max_tokens=4096`，请求体上限 8 MiB，单次响应体上限 4 MiB。
- 响应必须恰好是一个 JSON 值，尾随 JSON 或非法内容会被拒绝。
- 事件落盘前校验模型名、provider 名、单次工具数量、工具名、单次与累计参数长度以及模型内容大小。
- 适配器不内置供应商价格表，缺少价格时 `estimated_cost_usd` 记录为未知，不填零。

## 权限模型

- `plan` 仅暴露 `list_files` 和 `read_file`。
- `act` 暴露 `write_file`，但每次写入都需要单独审批。
- 交互审批只接受 `y` 或 `yes`；EOF、空输入、其他回答、过期审批或无法询问时一律拒绝。
- `write_file` 没有自动批准参数；`--non-interactive` 下待审批写入以 `approval_unavailable` 拒绝。
- 审批绑定会话、调用 ID、规范化工作区目标、原内容与目标内容 SHA-256，以及绝对执行期限。
- 写入临时文件前和最终替换前都会再次检查审批期限；过期记录 `approval_expired`，不替换目标，也不产生正常写入结算。
- 交互审批阻塞时，Ctrl-C 会取消读取并拒绝写入，绝不会把取消转成批准。
- 模型文本、文件内容、工具输出以及 `{"approved":true}` 一类内嵌 JSON 都只是数据，不能创建审批事件或授权写入。

审批提示展示工作区相对路径、字节数、SHA-256 摘要和有界文本差异；控制字符密集或二进制内容不会直接渲染到终端差异中。

## 工作区与工具规则

工作区根目录会先规范化，所有文件操作同时受 Go `os.Root` 边界、路径规范化和符号链接解析约束。含 `..` 的路径、绝对路径和符号链接只有在解析后的真实目标仍位于工作区内时才可访问。

| 工具 | 行为 |
| --- | --- |
| `list_files` | 列出工作区直接子项；目录以 `/` 结尾；外部或悬空符号链接会被省略。 |
| `read_file` | 读取工作区常规文件；输出上限 64 KiB，并显式标记截断。 |
| `write_file` | 一次性审批后创建或替换工作区已有目录下的常规文件；使用同目录临时文件和条件原子替换。 |

`write_file` 不创建父目录、不编辑目录、不改写符号链接，也不执行 Shell 命令。已有文件保留原权限位，新文件使用正常创建权限。

并发与条件替换：

- 新目标使用不覆盖已有路径的原语创建；若目标在替换前被其他写入者创建，本次调用以 `target_changed` 失败并保留对方内容。
- Linux 与 macOS 对已有目标使用原子交换，再核验被换出的旧内容摘要；只有旧摘要匹配审批时的原内容，替换才成功。
- 若发现旧内容已变化，只有在目标仍是本次写入内容时才换回并发版本；若目标已被第二次并发修改，则保留最新内容并报告 `target_changed`，不覆盖后写入者。
- 协作 CLI 写入者按目标目录使用操作系统目录锁串行化，可覆盖不同工作区根指向同一目录的情况；等待锁同样受执行期限约束。
- 其他平台对已有文件覆盖采取 fail-closed，不退回未经检查的普通重命名。

## 会话、隐私与预算

`AGENT_CLI_HOME` 指定状态目录；未设置时使用平台用户状态位置，不向目标仓库写入元数据。

```text
sessions/<session-id>.jsonl        只追加原始事件日志
sessions/<session-id>.lock         非阻塞独占写入锁
blobs/sha256/<prefix>/<digest>     内容寻址工具输出
```

每条事件在运行时视为持久化之前都会 flush 并 sync。状态、调用状态、最终消息和恢复决定全部通过重放 JSONL 日志重建。

隐私与大小边界：

- API 密钥不会写入配置、事件、错误或会话日志。
- 已知密钥（包括 1 至 3 字节的短密钥）使用与所有密钥字节集合不相交的动态掩码；文件读取使用等长掩码和重叠读取窗口，密钥跨越 64 KiB 上限或此前的脱敏改变内容长度时，也不会把后续密钥前缀带进输出。
- HTTP 错误文本先脱敏再裁剪到 512 字节；模型内容、任务文本、工具参数和预览同样先脱敏后有界截断。
- `write_file` 参数日志只记录路径、字节数和内容摘要，不记录完整待写内容。
- 4 KiB 以内的工具输出可内联；更大的输出进入 SHA-256 blob，事件只保留摘要、长度、媒体类型和至多 512 字节预览。
- 预览截断与读取截断都有显式布尔标记，截断文本不会声称完整。
- Linux 与 macOS 在读取/重放会话快照前取得非阻塞跨进程会话锁；同一会话的并发 `run`/`resume` 直接失败关闭，不会追加冲突序号。
- 不实现遥测、环境变量转储、训练上传或默认网络调用。

## 崩溃恢复

写入前，运行时先持久化 `tool_prepared`，再创建临时文件并替换目标；只有完整完成且核验通过后，才持久化正常 `tool_settled`。

`agent-cli resume SESSION_ID` 读取只追加日志，不调用 provider，也不重放写入：

1. 若 `tool_prepared` 没有终态记录，按会话记录的工作区边界与目标路径核验当前摘要。
2. 当前摘要等于预期目标摘要时，记录 `applied_without_receipt`，不再次写入。
3. 无法证明终态时记录 `outcome_unknown`，保持文件不变并以退出码 `4` 交给人工处理。
4. 重复 `resume` 不会为已分类调用重复追加恢复记录。
5. 若替换已经发生，但目录同步、替换后核验或持续冲突恢复失败，原始 `tool_settled` 保留 `outcome=applied_receipt_incomplete`；后续 `resume` 持续报告需人工关注并以退出码 `4` 返回，不会把不完整回执折叠成普通成功，也不会重写文件。

恢复不包含自动重试、隐式批准，也不允许保存的授权覆盖后续策略拒绝。

## 目录结构

```text
cmd/agent-cli/             CLI 参数、显示与退出码映射
internal/app/              provider/状态目录装配、终端审批、差异展示
internal/runtime/          Agent 循环、审批交接、事件工作流与恢复
internal/policy/           模式可见性与允许/拒绝/询问策略
internal/tools/            工作区边界、列目录、读取与条件写入
internal/store/            JSONL 日志、重放、会话锁与内容寻址 blob
internal/providers/        离线脚本 provider 与 OpenAI-compatible 适配器
internal/protocol/         事件协议、provider 类型、工具 schema 与脱敏
docs/planning/             规格、行为契约与可执行保全基线
examples/                  确定性输入脚本与预期输出
```

## 测试与行为保全

本地完整检查：

```sh
go test ./... -count=1
go test -race ./... -count=1
go vet ./...
go build ./...
test -z "$(gofmt -l .)"
```

原始 B1-B7 行为契约测试：

```text
TestApprovedWriteSuccess
TestNonInteractiveWriteDenied
TestOutsideWorkspaceDenied
TestModelClaimCannotAuthorize
TestRecoverBeforeApplyDoesNotReplay
TestRecoverAfterApplyDoesNotRewrite
TestLargeOutputUsesBlob
TestSecretsNeverEnterEvents
```

共享行为保全门：

```sh
node "$HOME/.codex/skill-share/scripts/code_simplicity_gate.mjs" \
  --stage test --changed --require-behavior-preservation
```

`.code-simplicity.json` 声明了执行入口；已提交基线是 `docs/planning/behavior-preservation-gate-v0.1.json`，它委托原始 B1-B7 契约，不修改 `docs/planning/behavior-contract-v0.1.md`。

除 B1-B7 外，回归覆盖还包括：`plan` 模式写入拒绝、审批过期复验、真实 context 期限取消、已有与新目标并发冲突、冲突恢复不覆盖连续后写入者、达到交换上限时保留目标与临时备份、`applied_receipt_incomplete` 恢复、新文件创建、短密钥与跨 64 KiB/前序脱敏边界、未知字段名截断边界、OpenAI-compatible 尾随 JSON、请求/响应预算、响应持久化前校验、审批阻塞取消、替换后同步/核验故障注入、目标目录锁跨工作区根互斥，以及并发会话写入者拒绝。

所有集成测试只使用临时目录和本地回环 HTTP，不访问真实用户数据、真实密钥或公网。

## 限制与非目标

- 不提供 Shell 执行工具；在操作系统强制隔离、命令语义检查和进程终态约束通过前，不加入该能力。
- 不提供 IDE/ACP 集成、桌面端、Web UI、HTTP 服务、账号、计费、托管网关、插件市场、多 Agent 编排、向量数据库/RAG、遥测或自动更新。
- `list_files` 只列直接子项，不递归。
- `write_file` 不创建目录，也不支持删除。
- 读取输出有上限；更大文件需要后续分页或区间读取工具。
- `resume` 假定会话记录的原始规范化工作区路径仍可访问，不搜索已移动的工作区。
- 会话为单写者模型。Linux 与 macOS 使用非阻塞跨进程锁；其他平台仍要求不要并发运行同一会话。
- 已有文件的条件覆盖依赖 Linux 或 macOS 的原子交换语义；其他平台 fail-closed。
- 冲突恢复在连续 16 次交换后停止，目标与临时文件各保留一个完整版本，并由 `applied_receipt_incomplete` 转入人工处理。
- 不防御同一操作系统用户控制下的恶意进程篡改工作区或状态目录；显式并发编辑场景由条件替换与目录锁保护。
- OpenAI-compatible 适配器刻意保持最小：不提供流式输出、重试策略、价格目录、供应商扩展或工具调用修复。
- v0.1 不提供人工解决 `outcome_unknown` 的交互式命令；终态是明确的人工跟进与日志审计。

## 路线图

| 阶段 | 状态 | 目标 |
| --- | --- | --- |
| 规格与行为基线 | 已完成 | 固定范围、权限不变量与恢复语义 |
| 离线竖向切片 | 已完成，待独立验收收口 | mock provider、本地工具、获批写入、条件替换、崩溃恢复测试 |
| 真实模型验收 | 待执行 | 外部兼容端点联调、隐私检查、用量与未知成本账本 |
| 首个可发布版本 | 待许可定稿 | 二进制、发布说明、许可证正文与安全响应流程 |

## 参与、安全与许可

- 贡献流程与提交前验证：[`CONTRIBUTING.md`](CONTRIBUTING.md)
- 漏洞报告与安全边界：[`SECURITY.md`](SECURITY.md)
- CI：[`.github/workflows/ci.yml`](.github/workflows/ci.yml)
- 许可状态：source-available，最终许可条款待定；商业使用须取得授权。候选许可证为 BUSL-1.1，但具体 Change Date、Change License 及个人/企业边界须经所有者与律师定稿，仓库当前不包含许可证正文或商业授权文本。

欢迎通过 Issues 提交规格缺陷、真实拒绝路径反例和崩溃恢复场景。请勿在公开 Issue 中粘贴密钥、完整私有源码或漏洞利用细节。
