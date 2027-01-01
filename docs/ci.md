# 仓库 CI 与发布回归

`.github/workflows/ci.yml` 是 TayamaAgent 自身的持续检查，`.github/workflows/release.yml` 是正式 GitHub Release 的回归门禁。

## 持续 CI

`pull_request`、推送到 `main` 和发布工作流调用都会运行以下检查。

- 在 Ubuntu 和 Windows 上分别执行 `platform`、`diagnose-agent`、`gate-agent` 的 `go test -count=1 ./...`。
- 执行 GitHub Actions 适配层的 Node 测试。
- 在 Linux 上检查全部发布脚本的 Bash 语法。
- 在 Ubuntu 上构建 Windows amd64、Linux amd64 和 Linux arm64 发布包。
- 在 Windows 上使用 PowerShell 打包脚本构建 Windows amd64 发布包。

普通 CI 不读取模型 Runner 凭据，也不授予仓库写权限。

## 发布回归门禁

正式发布只从 `main` 手工通过 `TayamaAgent release` 工作流触发，调用者必须填写：

- `version`，例如 `0.1.4`；
- `release_tag`，必须等于 `v` 加版本号；
- `baseline_tag`，必须指向已经存在的 GitHub Release；
- `commit_sha`，必须是触发时 `main` 的完整提交 SHA；
- `budget_tokens`，当前候选二进制真实回测的执行预算；平台按主 Agent、平台 Harness、Advisor 和评分器合并后的实测 Token 限制累计用量。该值是正数时，只有通过校验的 `tayama-runner/v1` 正 Token 遥测且美元成本未知的 Case，才允许跳过 `case.yml` 中 legacy `budget_usd` 的 Case 级检查。
- `budget_usd`，供尚不支持 Token 遥测的旧基线二进制做自报成本保护；当前候选流程只传 `budget_tokens`。显式 `--budget` 或全局美元预算对未知成本始终失败，不会被 `budget_tokens` 豁免。
- `agent_runner`，`codex` 或 `claude`，选择随包适配器执行真实回测。
- `advisor_model`，可选，独立 Advisor 使用的固定模型；为空时回退到仓库变量 `TAYAMA_ADVISOR_MODEL`。

发布工作流还要求仓库变量 `TAYAMA_AGENT_MODEL` 固定一个模型。候选与基线回测使用同一个主模型，实际模型和 Token 用量以 Runner 可信遥测为准。非空的 `advisor_model` 或 `TAYAMA_ADVISOR_MODEL` 必须符合固定模型名格式，并通过 Runner 环境交给平台独立 Advisor。

发布回归会按基线源码是否包含 `tayama-runner/v1` 与 `codex-cli-jsonl` 来选择 Codex 适配器。新候选始终运行可信 `runner-codex.sh`；缺少通用协议或 Codex 解析器的旧基线改用 `runner-codex-legacy.sh`，只把最终 JSON 响应和固定模型、零美元占位成本交给旧二进制，不把该兼容输出当作可信候选遥测。

当前 Runner 协议没有可为单次模型调用设置可信硬预算的能力，因此回测报告把限制明确记录为 `budget_enforcement: post_case`。平台在一个 Case（包括主 Agent、平台 Harness、Advisor 和评分器）结束后按实测 Token 中止后续 Case 或重复，并把超限记为 `BUDGET_EXCEEDED`；正在执行的 Case 及其后续模型调用仍可能越过累计阈值。需要在模型供应商或团队账户设置硬消费上限，才能约束单次调用支出。没有正 `budget_tokens`，或显式配置了 `--budget` 时，缺失或未知美元成本仍会使 Case 失败并中止数据集。

执行顺序如下：

1. 校验分支、提交、版本和目标标签，并确认目标 Release 尚不存在。
2. 复用仓库 CI。
3. 用携带提交元数据的构建参数生成候选发布包。
4. 对诊断和门禁两个 Agent 分别运行基线与候选真实回测。每组执行默认三次重复，不允许 fixture 模式或离线模型输出。
5. 等待四组回测全部通过，再调用各 Agent 现有的 `publish` 命令。发布规则会检查候选全部通过、平均质量分为 1、编码与 Skill 版本、基线与候选模型一致，以及是否存在新增失败、移除 Case 或质量下降。
6. 只有回归门禁通过后才创建 GitHub Release，并附带三个平台发布包、SHA-256 文件以及基线和候选回测发布记录。

候选回测使用的是候选发布包内的 Linux 二进制。工作流校验报告中的提交、版本、规则版本、Skill 哈希、三轮重复、完整运行、数量、Token 总量和 `budget_tokens`，并保留基线与候选报告五档评分。`budget_tokens` 是候选执行的实测 Token 预算，不代表美元预算；Runner 没有可信美元计价时，报告仍将成本标为 `known=false`、`total_cost` 保持空、计入 `unmetered_runs`，不用自报的 0 美元冒充真实成本，并且前后差异中的美元成本字段保持为空，不参与成本比较。回归记录以 `tayama-agent-<version>-release-records.tar.gz` 和同名 `.sha256` 附在 Release 中。

## 凭据和权限

在仓库的 `tayama-agent-release` Environment 中配置 `TAYAMA_RUNNER_API_KEY`（旧的 `TAYAMA_RUNNER_API_KEY` 仍兼容），设置允许审批人和仅允许 `main` 部署，并在仓库变量 `TAYAMA_RELEASE_SIGNOFF_USERS` 中列出允许签字账号。发布 Job 会查询当前运行的 GitHub Environment 审批记录，要求 `signoff_by` 与真实审批人一致。密钥或审批记录缺失时真实发布直接失败，不会降级为 fixture 或跳过发布回归。

真实回测和最终发布还需要固定的 Harness 来源变量：`TAYAMA_HARNESS_REPOSITORY`、40 位提交 SHA 的 `TAYAMA_HARNESS_REF`，以及仓库内 Skill 根目录 `TAYAMA_HARNESS_SKILL_ROOT`。工作流检出每个 Skill 的完整目录，校验可信检出根、树内无符号链接或异常文件类型后复制到仓库外的 `TAYAMA_SKILL_HOME`。模型隔离运行器和 Gate 均不会从候选业务仓查找 Harness Skill。

选择 Codex 时，工作流按 `TAYAMA_CODEX_CLI_VERSION` 安装精确版本的 `@openai/codex`，并核对安装后的版本；Runner 支持显式 API Key，或由 `TAYAMA_RUNNER_AUTH_FILE` 指向的 Codex 登录文件，并复制到临时 `CODEX_HOME`。选择 Claude 时，工作流按 `TAYAMA_CLAUDE_CLI_VERSION` 安装精确版本的 Claude Code CLI，Runner 使用 Anthropic API Key 或显式登录文件，配置放在临时 `CLAUDE_CONFIG_DIR`。两种 Runner 都不隐式继承宿主 CLI 配置。任一适配器升级都需要经过完整发布回归。平台核心只依赖 `tayama-runner/v1` 协议；自定义 Runner 通过显式 `TAYAMA_RUNNER_*` 配置，并可用 `TAYAMA_RUNNER_BIN`、`CODEX_AGENT_BIN` 或 `CLAUDE_AGENT_BIN` 指向由隔离器只读挂载的 CLI 可执行文件。
