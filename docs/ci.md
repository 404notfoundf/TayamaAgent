# 仓库 CI 与发布回归

`.github/workflows/ci.yml` 是 TayamaAgent 自身的持续检查，`.github/workflows/release.yml` 是正式 GitHub Release 的回归门禁。

## 持续 CI

`pull_request`、推送到 `main` 和发布工作流调用都会运行以下检查。

- 在 Ubuntu 和 Windows 上分别执行 `platform`、`diagnose-agent`、`gate-agent` 的 `go test -count=1 ./...`。
- 执行 GitHub Actions 适配层的 Node 测试。
- 在 Linux 上检查全部发布脚本的 Bash 语法。
- 在 Ubuntu 上构建 Windows amd64、Linux amd64 和 Linux arm64 发布包。
- 在 Windows 上使用 PowerShell 打包脚本构建 Windows amd64 发布包。

普通 CI 不读取 `CURSOR_API_KEY`，也不授予仓库写权限。

## 发布回归门禁

正式发布只从 `main` 手工通过 `TayamaAgent release` 工作流触发，调用者必须填写：

- `version`，例如 `0.1.4`；
- `release_tag`，必须等于 `v` 加版本号；
- `baseline_tag`，必须指向已经存在的 GitHub Release；
- `commit_sha`，必须是触发时 `main` 的完整提交 SHA；
- `budget_usd`，分别限制每个 Agent 的候选和基线真实回测预算。

执行顺序如下：

1. 校验分支、提交、版本和目标标签，并确认目标 Release 尚不存在。
2. 复用仓库 CI。
3. 用携带提交元数据的构建参数生成候选发布包。
4. 对诊断和门禁两个 Agent 分别运行基线与候选真实回测。每组执行默认三次重复，不允许 fixture 模式或离线模型输出。
5. 等待四组回测全部通过，再调用各 Agent 现有的 `publish` 命令。发布规则会检查候选全部通过、平均质量分为 1、编码与 Skill 版本、基线与候选模型一致，以及是否存在新增失败、移除 Case 或质量下降。
6. 只有回归门禁通过后才创建 GitHub Release，并附带三个平台发布包、SHA-256 文件以及基线和候选回测发布记录。

候选回测使用的是候选发布包内的 Linux 二进制。工作流校验报告中的提交、版本、规则版本、Skill 哈希、三轮重复、完整运行和数量，并保留基线与候选报告五档评分及成本记录。回归记录以 `tayama-agent-<version>-release-records.tar.gz` 和同名 `.sha256` 附在 Release 中。

## 凭据和权限

在仓库的 `tayama-agent-release` Environment 中配置 `CURSOR_API_KEY`，并设置人工审批和仅允许 `main` 部署。密钥缺失时真实回测直接失败，不会降级为 fixture 或跳过发布回归。

Cursor CLI 固定在 [install-cursor-cli.sh](../scripts/install-cursor-cli.sh) 中，下载后按仓库内 SHA-256 校验。升级 CLI 需要显式修改版本和摘要并经过一次完整发布回归。
