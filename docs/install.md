# 安装与发布

发布包包含两个独立 Agent 二进制、共享平台的编排命令和两份 Cursor Skill：

```text
tayama-diagnose
tayama-gate
tayama-workflow
skills/
  diagnose-agent/
  gate-agent/
```

Windows 包使用 `.exe` 和 `install.ps1`，Linux 包使用 `install.sh`。

## Windows

解压后运行：

```powershell
.\install.ps1
```

默认把二进制安装到 `%LOCALAPPDATA%\TayamaAgent\bin\runtime`，在安装目录生成 `tayama-diagnose.cmd`、`tayama-gate.cmd` 和 `tayama-workflow.cmd` 启动器，把 Skill 安装到 `%USERPROFILE%\.cursor\skills`。

同时安装 `tayama-cursor-runner.ps1`，供真实 Agent 回测调用当前 Cursor CLI。

## Linux

解压后运行：

```sh
./install.sh
```

默认把二进制安装到 `~/.local/bin/runtime`，在 `~/.local/bin` 生成 `tayama-diagnose`、`tayama-gate` 和 `tayama-workflow` 启动器，把 Skill 安装到 `~/.cursor/skills`。覆盖默认位置时传入两个目录：

```sh
./install.sh ~/bin ~/.cursor/skills
```

安装内容同时包含 `tayama-cursor-runner`，供真实 Agent 回测调用当前 Cursor CLI。

安装脚本不会修改 `PATH`。如果终端提示找不到命令，把实际安装目录加入 `PATH`。

诊断和门禁的稳定启动器会优先运行已经发布的 Agent 版本。`publish` 与 `rollback` 会更新 `active_launcher` 指向的版本，缺少发布记录时回退到安装包自带的二进制。`tayama-workflow` 属于共享 `platform`，直接运行安装包内的版本。

## 程序编排

Agent 数量保持两个。`tayama-workflow` 位于共享 `platform`，负责固定任务状态机和阶段校验：

```sh
tayama-workflow start --repo-root <业务仓> --task "<任务>" --reference "<关联单号>"
tayama-workflow status --repo-root <业务仓> --workflow <workflow_id>
tayama-workflow resume --repo-root <业务仓> --workflow <workflow_id>
```

运行诊断或门禁前设置 `TAYAMA_WORKFLOW_ID=<workflow_id>`。Agent 完成结果或更新同一运行的模型结论后会自动关联工作流并推进阶段。自动关联失败时，可按错误提示执行 `attach --workflow <workflow_id> --run-id <run_id>` 补关联。需要人工签字时，按 `next_action` 执行 `signoff --workflow <workflow_id> --by <签字人>`，再用签字重跑门禁准出。状态与引用保存在 `runs/workflows/<workflow_id>/`，新会话可通过 `resume` 恢复。

CI 可直接调用共享平台的稳定入口：

```sh
tayama-workflow ci --repo-root . --task "<任务>" --reference "<关联单号>" \
  [--baseline main] [--gate-bin <tayama-gate>] [--timeout-seconds 900]
```

该命令开始或恢复工作流、记录编码交接、运行准入脚本并取得 `run_id`，输出和保存 `runs/workflows/<workflow_id>/ci-handoff.json`。`PARTIAL` 表示 `ready_for_agent=true`，交给外部 Agent 继续模型审查，退出码仍为 `0`；`BLOCKED`、`NOT_RUN`、`NEEDS_HUMAN` 分别返回 `1`、`2`、`4`。重复调用时传 `--workflow <workflow_id>`，等待审查的同一次准入会被复用。核心命令不包含托管平台逻辑；GitHub 适配层按下文接入。

Windows 的 `tayama-workflow ci` 默认先使用已经发布且校验通过的 gate 活动二进制，没有发布版本时使用同目录的 `tayama-gate.exe`。`--gate-bin` 或 `TAYAMA_GATE_BIN` 必须指向可直接执行的二进制；不能传 `tayama-gate.cmd`。

GitHub 仓库可以直接使用 `.github/actions/tayama-ci`。Action 会从版本 Release 下载并校验归档，并按 `admission`、`review`、`release` 执行准入、最终 Agent 门禁和受保护准出。四个调用模板位于 `platform/templates/github-actions/`，完整配置、质量报告、提交状态回写、发布审批、Runner 支持、私有发布仓和离线用法见 [GitHub Actions 接入](github-actions.md)。

知识库维护也走共享编排入口，不新增 Agent：

```sh
tayama-workflow knowledge init --repo-root . --output runs/knowledge/init.json
tayama-workflow knowledge sync --repo-root . --baseline main --output runs/knowledge/sync.json
tayama-workflow knowledge distill --repo-root . --session runs/session.md --output runs/knowledge/distill.json
tayama-workflow knowledge health --repo-root . --output runs/knowledge/health.json
tayama-workflow knowledge apply --repo-root . --proposal runs/knowledge/init.json
```

`init`、`sync` 和 `distill` 只生成候选。每次知识操作都会在 `runs/<run_id>/` 写入标准输入、结果、证据、结果卡、Trace 和完整性清单，标准候选位于该运行的 `evidence/proposal.json`。检查 `proposed_patch`、证据和冲突后，用户再执行 `apply`。知识运行可按统一规则预演和清理：

```sh
tayama-workflow knowledge prune --repo-root . --keep 20
tayama-workflow knowledge prune --repo-root . --keep 20 --apply
```

从运行导出的候选可以直接执行 `apply`。若候选被修改，应删除 `run_id` 作为独立候选重新校验；保留原 `run_id` 时，程序会要求它与来源运行中的候选摘要完全一致。

业务仓实际使用 `knowledge/README.md` 与 `knowledge/map.yml` 时，可在 `gates/registry.yml` 显式启用准出知识策略：

```yaml
knowledge_policy: block
```

启用后按 `knowledge sync` → 审核候选 → `knowledge apply` → `tayama-gate release` 执行。准出 R6 会用当前源码指纹匹配完整同步；`no_change` 可直接通过，有候选时必须找到来源、摘要和最终文件内容都一致的 `apply`。源码快照或知识内容发生变化而未重新同步时阻止准出，证据位于 `evidence/knowledge-policy.json`。未设置时默认为 `off`。

## 回测复核

两个 Agent 提供相同的复核入口：

```sh
tayama-diagnose review-queue
tayama-diagnose review-resolve --report-id <报告ID> [--report-sha256 <摘要>] --case <Case名> --run <序号> --decision keep-expectation|update-case|fix-grader --comment "..." --by <复核人>
```

`tayama-gate` 使用相同参数。待复核列表读取默认历史目录，也可用 `--history-dir` 覆盖。审结记录保存在该历史目录的 `reviews/decisions.json`，不会修改原始回测报告或 Case。

## 版本与校验

```sh
tayama-diagnose version
tayama-gate version
tayama-workflow version
```

运行结果会记录发行版本、规则版本和打包时的 Skill SHA-256，便于对比不同版本产生的诊断和门禁结论。

每个发布归档旁边都有同名 `.sha256` 文件。发布前在 TayamaAgent 根目录执行：

```powershell
.\scripts\package.ps1 -Version 0.1.3
```

Linux 使用：

```sh
VERSION=0.1.3 ./scripts/package.sh
```

默认生成 Windows amd64 和 Linux amd64/arm64 发布包。当前 macOS 尚未接入 Gate 隔离执行器，发布脚本会拒绝生成 macOS 包。

TayamaAgent 自身的 PR 检查、真实回测和受保护 GitHub Release 流程见 [仓库 CI 与发布回归](ci.md)。

版本发布使用的回测候选和基线必须位于对应 Agent 的不可变历史目录，并带有报告封存文件。默认目录由用户配置目录决定；如用 `TAYAMA_HISTORY_DIR` 指定目录，回测、历史和发布命令应使用同一路径。激活或回退会重新校验版本完整性，未完成的目录切换会在下一次操作前自动恢复。

门禁脚本命令在隔离环境中运行。Windows 使用每次运行独立的 AppContainer，并通过持久 capability 只读访问工具目录；受保护的系统工具会一次性复制到用户缓存。Linux 需要安装 `bwrap`。条件不满足时 Gate 结果是 `NOT_RUN`，不会退回未隔离执行。
