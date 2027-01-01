# 安装与发布

发布包包含两个独立 Agent 二进制、共享平台的编排命令和两份 Agent Skill：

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

默认把二进制安装到 `%LOCALAPPDATA%\TayamaAgent\bin\runtime`，在安装目录生成 `tayama-diagnose.cmd`、`tayama-gate.cmd` 和 `tayama-workflow.cmd` 启动器，把 Skill 安装到 `%LOCALAPPDATA%\TayamaAgent\skills`。设置 `TAYAMA_SKILL_HOME` 或第二个安装参数可覆盖 Skill 目录。

同时安装 `tayama-codex-runner.ps1` 和 `tayama-claude-runner.ps1`。这些脚本都是可选的外部模型适配器；不运行真实模型时，安装和使用 TayamaAgent 不要求预先安装对应 CLI。

## Linux

解压后运行：

```sh
./install.sh
```

默认把二进制安装到 `~/.local/bin/runtime`，在 `~/.local/bin` 生成 `tayama-diagnose`、`tayama-gate` 和 `tayama-workflow` 启动器，把 Skill 安装到 `${XDG_DATA_HOME:-~/.local/share}/tayama/skills`。覆盖默认位置时传入两个目录：

```sh
./install.sh ~/bin /data/tayama/skills
```

安装内容同时包含 `tayama-codex-runner` 和 `tayama-claude-runner`，按实际模型宿主选择其一即可，也可以接入自定义 Runner。平台核心只依赖 `tayama-runner/v1`，不依赖任一厂商 CLI。

安装脚本不会修改 `PATH`。如果终端提示找不到命令，把实际安装目录加入 `PATH`。

## 可选模型 Runner

`tayama-codex-runner` 和 `tayama-codex-runner.ps1` 支持两种显式认证方式。设置 `TAYAMA_RUNNER_API_KEY` 时，它们会用 API Key 建立临时 `CODEX_HOME` 登录态。设置 `TAYAMA_RUNNER_AUTH_FILE` 时，它们会把指定的 Codex `auth.json` 复制到临时 `CODEX_HOME`，这样可以使用现有 ChatGPT 登录态，且不会把宿主 `~/.codex` 目录交给模型。两种方式都会在退出时删除临时目录。调用前还需用 `TAYAMA_AGENT_MODEL`（独立 Advisor 为 `TAYAMA_ADVISOR_MODEL`）固定模型；Codex CLI 从 `PATH` 查找，也可用 `CODEX_AGENT_BIN` 或 `TAYAMA_RUNNER_BIN` 指定路径。

`tayama-claude-runner` 和 `tayama-claude-runner.ps1` 使用临时 `CLAUDE_CONFIG_DIR`，支持显式 `TAYAMA_RUNNER_AUTH_FILE` 登录凭据文件或 `TAYAMA_RUNNER_API_KEY` Anthropic API Key。运行结束时临时配置目录会删除。Claude Code CLI 通过 `PATH` 查找，也可用 `CLAUDE_AGENT_BIN` 或 `TAYAMA_RUNNER_BIN` 指定路径。

自定义 Runner 通过 `TAYAMA_RUNNER_API_KEY` 以及调用者显式提供的 `TAYAMA_RUNNER_*` 变量接收凭据和配置，不会继承其他宿主凭据。若自定义包装脚本需要启动 CLI，可用 `TAYAMA_RUNNER_BIN`、`CODEX_AGENT_BIN` 或 `CLAUDE_AGENT_BIN` 指定可执行文件路径；隔离执行器会把该路径所在目录作为只读根挂载，并由选中的 Runner 在本次进程中调用。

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

`init`、`sync` 和 `distill` 只生成候选。`distill` 未传 `--proposal` 时，会通过安装包内或显式 `--runner` 指定的受信 Runner 隔离生成候选；可用重复的 `--runner-arg`、`--skill-file`、`--trusted-skill` 和 `--timeout-seconds` 配置本次执行。设置 `TAYAMA_AGENT_MODEL` 可固定 Runner 使用的模型。运行输入只记录 Runner 文件名、参数数量与摘要、Skill 路径与哈希以及请求模型，不记录原始参数值；结果中的 `generation` 记录从 `tayama-runner/v1` 提取的真实模型、Token、工具、耗时和成本已知状态。生成期间会话变化、Runner 失败或候选与证据/模型状态不一致时不会形成可应用写回。

每次知识操作都会在 `runs/<run_id>/` 写入标准输入、结果、证据、结果卡、Trace 和完整性清单，标准候选位于该运行的 `evidence/proposal.json`。检查 `proposed_patch`、证据和冲突后，用户再执行 `apply`。知识运行可按统一规则预演和清理：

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

## 会话归档与对话洞察

会话归档默认关闭，程序不会自动扫描或采集本机 CLI 会话。归档前先准备结构化 JSON，并由人工标注需要洞察的信号：

```json
{
  "schema_version": 1,
  "source": "chat-export",
  "session_id": "session-001",
  "messages": [
    {
      "id": "m1",
      "role": "user",
      "text": "补充规则：发布前必须检查兼容性",
      "run_id": "20261228-100000-diagnose-01"
    },
    {"id": "m2", "role": "assistant", "text": "已记录"}
  ],
  "signals": [
    {
      "kind": "supplement_knowledge",
      "message_id": "m1",
      "note": "补充团队发布规则"
    }
  ]
}
```

只有显式传入 `--consent` 才会读取并归档。程序只接受上面的严格 JSON 结构：

```sh
tayama-workflow insights archive --repo-root . \
  --session session.json --consent

tayama-workflow insights report --repo-root . \
  [--history-dir <回测历史目录>] \
  [--max-archives 200] \
  [--case diagnose:<Case>] \
  [--case gate:<Case>]
```

可用信号只有 `supplement_knowledge`、`redo_requested` 和 `result_confirmed`，并且只能指向 `user` 消息。程序不会通过关键词猜测信号。只提取用户/助手文本，不保存工具参数和 diff，会话文件上限为 8 MiB，每条消息和信号都有限量；消息带 `run_id` 时，归档会校验来源运行存在且完整性通过。归档证据先脱敏再写入一次 `knowledge` 运行的 `evidence/session.json`。

洞察报告只汇总有同意记录的归档，以及通过 `--case` 指定的现有不可变回测历史。`--max-archives` 默认检查 200 个，最大 1000 个，按最新知识运行优先；报告会标出是否截断、覆盖量、唯一会话、有信号会话和多版本会话，并给出 `data_sufficiency`。每次报告创建新的 `knowledge` 运行并保存 `evidence/report.json`，每条发现都回指归档运行中的消息和可选来源运行。报告不会修改知识库、规则、提示词或期望答案。归档和报告沿用知识运行保留策略，默认只预演：

```sh
tayama-workflow knowledge prune --repo-root . --keep 20
tayama-workflow knowledge prune --repo-root . --keep 20 --apply
```

## 回测复核

两个 Agent 提供相同的复核入口：

```sh
tayama-diagnose review-queue
tayama-diagnose review-resolve --report-id <报告ID> [--report-sha256 <摘要>] --case <Case名> --run <序号> --decision keep-expectation|update-case|fix-grader --comment "..." --by <复核人>
```

`tayama-gate` 使用相同参数。待复核列表读取默认历史目录，也可用 `--history-dir` 覆盖。审结记录保存在该历史目录的 `reviews/decisions.json`，不会修改原始回测报告或 Case。

## Trace 导出

Trace 导出默认关闭。诊断、门禁和 `tayama-workflow knowledge` 共用标准 OTLP/HTTP JSON 适配器，设置端点后会在运行完成后把已脱敏摘要发送到兼容 OpenTelemetry 的平台。例如接入 Langfuse OTLP：

```sh
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://cloud.langfuse.com/api/public/otel/v1/traces \
OTEL_EXPORTER_OTLP_TRACES_HEADERS='Authorization=Bearer <langfuse-secret-key>,langfuse-project-id=<project-id>,x-langfuse-ingestion-version=4' \
tayama-gate admission --repo-root . --baseline main
```

`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` 是精确的 traces 地址。也可以设置通用的 `OTEL_EXPORTER_OTLP_ENDPOINT`，适配器会追加 `/v1/traces`。请求头优先读取 signal-specific 变量，否则读取通用变量。多个请求头用逗号分隔，值中的逗号、空格等字符可以使用百分号编码。键只在环境变量中读取，不能写入 URL 用户信息。

默认只导出应用、需求、分支、触发人、工作流、Agent/规则/Skill/模型版本等白名单元数据，以及 Trace 步骤状态、工具名和相对证据引用。仓库根路径、Trace `detail`、源码文件、日志正文、模型输入和模型参数不会导出。导出结果写入运行目录的 `evidence/trace-export.json`，包含原结果摘要、Trace ID、Span 数量和 HTTP 状态。

导出使用 10 秒超时、4 MiB 请求上限和 1 MiB 响应上限。远端超时、返回非 2xx、响应损坏或 OTLP `partialSuccess` 有拒绝项时只记录导出失败。`result.json`、事实 Trace、运行退出码和本地完整性清单中的原有证据内容保持不变，本地 `runs/` 仍是事实来源。删除相关 `OTEL_*` 环境变量即可关闭导出。

可以只读查看当前配置和最近运行的导出状态：

```sh
tayama-workflow observability status --repo-root . --limit 50
```

`--limit` 可设为 1 到 500，默认 50。输出分别统计 `ok`、`failed`、`missing`、`not_configured` 和 `invalid`；未配置端点时，无导出报告的运行记为 `not_configured`。命令不会显示 endpoint、请求头或导出报告中的原始错误文本，报告损坏、字段缺失或超过 64 KiB 会记为 `invalid`。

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

## 缓存清理

回测历史锁、知识写回锁、Windows ACL 锁、沙箱工具副本、隔离命令临时目录、Gate 回放工作区和回测 Case 工作目录保存在 `TAYAMA_CACHE_DIR` 指定的统一目录下。路径必须是绝对路径，适合放到空间充足的非系统盘；未设置时使用操作系统用户缓存目录下的 `TayamaAgent/`。Windows 用户级设置示例：

```powershell
[Environment]::SetEnvironmentVariable(
  "TAYAMA_CACHE_DIR",
  "D:\TayamaAgent\cache",
  "User"
)
```

设置后需要重新启动终端和 TayamaAgent 进程。Linux 可以在服务或 shell 环境中设置 `TAYAMA_CACHE_DIR=/data/tayama/cache`。

工具副本在命令期间持有共享租约，清理器取得独占锁且确认没有命令使用后才会删除；多个并行门禁命令仍可共享同一份工具。临时工作区同样持有所属命令的生命周期锁。回测历史锁在进程首次使用时回收超过 24 小时且未持有的旧锁，工具缓存按 30 天保留期自动清理旧副本和中断暂存目录。

共享编排命令提供默认预演的即时清理入口：

```sh
tayama-workflow cache clean
tayama-workflow cache clean --max-age-days 7 --apply
tayama-workflow cache clean --max-age-days 0 --apply
```

前两次分别表示预览和清理 7 天前未使用的缓存。最后一条清理当前所有空闲锁、沙箱工具副本和临时工作区，仍会保留被命令租约保护的条目，以及用于跨进程协调的 `run-references.lock` 和 `.tayama-locks.lock`。输出的 `candidates` 是符合清理条件的数量，`protected` 是当前不能删除的数量，`selected_bytes` 是预演或实际清理选中的工具副本与工作区大小。
