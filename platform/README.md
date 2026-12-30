# Tayama Agent 共享平台

`platform` 是诊断和门禁共同依赖的 Go 模块。Agent 数量保持两个，固定任务编排、评测、发布和运行契约由共享平台提供。

```text
platform/
  contracts/   状态、反馈分类、JSON、哈希和共享数据契约
  runtime/     Run、证据、Trace、回放、Git、命令、进程和脱敏
  evaluation/  共享回测编排、Case、真实适配器、五档评分、历史、趋势和报告比较
  insights/    显式同意的会话归档与只读对话洞察报告
  harness/     Harness Skill 校验、版本、产物证据与按需 Advisor 调用元数据
  knowledge/   知识基线、代码同步、对话回写、候选 patch 与健康检查
  observability/
               可选 OTLP Trace 导出、Langfuse 属性映射和只读导出状态
  repocontext/ 有界、脱敏、可回看的仓库上下文检索
  release/     版本快照、发布资格、激活和回退
  workflow/    可恢复的固定任务状态机和输出引用校验
  cmd/tayama-workflow/
               平台编排命令行入口
```

依赖方向固定：

```text
diagnose-agent -> platform
gate-agent     -> platform
tayama-workflow -> platform
```

`platform` 不导入两个 Agent。两个 Agent 也不互相导入。模块依赖由根目录 `go.work` 协调，各 Agent 的 `go.mod` 还可通过本地 `replace` 独立构建。

## 人工复核闭环

回测中标记为 `review_required` 的样本通过 `review-queue` 汇总，展示报告文件、Case、运行序号、原因和当前审结状态。人工确认后使用 `review-resolve` 记录复核人、结论和说明。结论只能是 `keep-expectation`、`update-case` 或 `fix-grader`，只关闭这次报告的复核项，不修改 Case 期望，也不替代修复后的重新回测和版本发布校验。

## 回测执行边界

`evaluation.RunBacktestSuite` 统一决定真实、离线与 fixture 模式，处理默认重复次数、预算中止、Runner 和 Skill 哈希、报告初始化以及基线比较。诊断与门禁模块只提供各自的 Case 配置解析、执行器回调、提示词快照和结论校验。修改回测运行策略时只调整共享平台，Case 领域语义仍留在对应 Agent。

Advisor 比较会核对双方是否均为真实且可评分回测，以及数据集、版本和实验配置是否一致。只有基线没有未完成触发、候选在该 Case 的每一次运行中都成功执行 Advisor，且逐次运行序号、评分覆盖和实际 Agent 与评分模型身份都能对齐时，报告才给出可归因的五档分、成功率、误报漏报、证据使用、复核需求、耗时和成本变化。`attempted_runs` 与 `attempt_rate` 只统计实际调用；没有调用明细、样本集合不同或旧报告缺少字段时保持不可比较，不把缺失数据当成未触发或零差异。

每次回测由一个不可变历史文件保存，并生成同名 `.sha256` 封存标记。历史查询遇到损坏或封存不一致的文件会在 `issues` 中列出并跳过，仍读取其他有效文件和旧版无封存报告。`publish` 只接受当前 Agent 的 `DefaultHistoryRoot` 目录内、可通过封存校验的候选和基线；可用 `TAYAMA_HISTORY_DIR` 统一两者目录，发布时不能只复制一个手写 JSON。

发布版本保存候选与基线报告原件、封存标记、二进制、Skill、`release.json` 和完整性清单。回退前会重新校验版本；活动目录切换使用事务标记，进程在切换与 `state.json` 写入之间退出时，下一次发布或回退会恢复旧活动版本或完成已提交清理。

## 程序编排

`tayama-workflow` 按固定状态机路由编码、诊断、patch 确认、准入、修复、复跑、准出和人工签字。它只校验阶段、`run_id`、结果摘要和输出路径，不执行模型或业务代码。

```sh
tayama-workflow start --task "修复订单金额" --reference "issue-42"
tayama-workflow status --workflow <workflow_id>
tayama-workflow resume --workflow <workflow_id>
tayama-workflow finish --workflow <workflow_id> --step coding --outcome success --output <文件>
tayama-workflow attach --workflow <workflow_id> --run-id <run_id>
tayama-workflow signoff --workflow <workflow_id> --by <签字人>
```

创建诊断或门禁运行前设置 `TAYAMA_WORKFLOW_ID=<workflow_id>`。Agent 会把该值写入 `input.json`，并在结果完成或同一运行更新后、释放运行锁之后自动关联工作流。`attach` 保留为自动关联失败时的恢复入口，并继续只接受同 workflow 的运行。状态保存在业务仓的 `runs/workflows/<workflow_id>/`，中断后在新会话执行 `resume` 即可继续。

本地和托管 CI 使用同一个入口完成准入前半段：

```sh
tayama-workflow ci --repo-root . --task "修复订单金额" --reference "issue-42" \
  [--baseline main] [--registry-ref <可信提交>] \
  [--gate-bin <tayama-gate>] [--timeout-seconds 900]
```

`ci` 自动开始工作流、记录编码交接并调用 `tayama-gate admission`，然后恢复并关联准入运行。`--registry-ref` 会约束准入从指定可信提交读取 `gates/registry.yml`；省略时 Gate 固定使用解析后的基线提交。`PARTIAL` 会以 `ready_for_agent=true` 输出并保存到 `runs/workflows/<workflow_id>/ci-handoff.json`，等待 Agent 完成模型审查；这是退出码 `0` 的可继续状态。`BLOCKED`、`NOT_RUN`、`NEEDS_HUMAN` 分别返回 `1`、`2`、`4`。重复触发时传 `--workflow <workflow_id>`，等待审查的 `PARTIAL` 运行会被复用，不会再次创建准入。

该命令只约定输入、工作流关联、交接文件和退出码，不绑定具体托管平台。Windows 默认使用当前已发布且通过完整性校验的 gate 活动二进制；没有发布版本时使用 `tayama-workflow.exe` 同目录的 `tayama-gate.exe`。显式传入 `.cmd` 或 `.bat` 会被拒绝，避免通过 shell 拼接执行启动器。

GitHub 适配层位于仓库 `.github/actions/tayama-ci`，支持校验和安装版本包、准入交接、最终 Agent 审查以及受保护准出。调用模板在 `templates/github-actions/`，契约见 [GitHub Actions 接入](../docs/github-actions.md)。最终审查通过受保护的 `workflow_run` 执行，并把固定提交状态 `tayama/gate` 回写到 PR head；业务发布由独立的手动审批工作流在 Gate `release` 通过后创建 GitHub Release。

## 知识库迁移

`tayama-workflow knowledge` 提供 `init`、`sync`、`distill`、`apply`、`health` 和 `prune`。它维护业务仓的 `AGENTS.md` 与 `knowledge/`，始终先生成带当前文件哈希的候选和 diff，人明确执行 `apply` 后才写入。每次知识操作都使用统一 `runs/<run_id>/` 生命周期，保存输入、候选或结果证据、结果卡、Trace 和完整性清单。应用运行会引用并保护候选来源运行。代码同步按 `knowledge/map.yml` 定位受影响文档，对话回写校验结论证据、重复和冲突，健康检查覆盖缺失入口、失效链接、重复标题、草案和疑似凭据。完整命令与候选格式见 [knowledge/README.md](knowledge/README.md)。

`apply` 会核对 `proposed_patch` 与 `changes`。候选中带 `run_id` 时，还会校验来源运行完整性并比较规范化候选摘要，手工改动后的复制件会被拒绝；不带 `run_id` 的候选按独立候选校验，不产生来源引用。

代码同步结果记录 `baseline_commit` 与 `code_fingerprint`。指纹覆盖相对基线的源码、配置和普通改动，排除 `AGENTS.md` 与 `knowledge/`，因此审核后的知识写回不会改变源码快照。门禁注册表显式设置 `knowledge_policy: block` 时，准出 R6 按该指纹核对最新完整同步、匹配的 `apply`、来源摘要和当前知识内容；默认 `off`。

## 会话归档与对话洞察

会话归档默认关闭，命令不会扫描或自动采集 Cursor 会话。只有用户提供结构化会话文件和显式 `--consent` 后才写入 `knowledge` 类型运行的 `evidence/session.json`，证据按现有规则脱敏。补充知识、要求重做和确认有效三类信号必须由用户在输入中人工标注，并且只能指向用户消息；程序不会根据关键词猜测意图。消息引用 `run_id` 时还会校验来源运行存在且完整性通过，归档结果会保护这些来源运行。

洞察报告只读已同意归档的会话和现有不可变回测历史，并生成新的 `knowledge` 运行及 `evidence/report.json`。它不会修改知识库、规则、提示词或期望答案。报告和归档统一由 `tayama-workflow knowledge prune` 预演或清理，引用关系会阻止误删。

`insights report --max-archives` 控制实际检查的知识运行数，默认 200，硬上限 1000；读取按知识运行编号从新到旧进行，非归档知识运行同样计入扫描量。报告写明扫描截断、覆盖量、唯一会话、存在信号的会话和多版本会话，并给出 `data_sufficiency`。`usable` 只表示当前样本可用于人工观察，不表示统计充分。归档和报告从校验引用到创建、完成新运行都持有统一运行引用锁，避免来源运行在引用写入前被清理。

## 仓库上下文

`repocontext` 从源码位置、diff、失败文本和知识映射构造确定性的上下文包，查找调用方、相关测试、配置和 `knowledge/map.yml` 映射文档。诊断在原有证据采集后生成，门禁从回放快照生成，并按提示词顺序提供 `evidence/context/pack.json` 与各自摘录。

扫描通过仓库根文件系统进行，拒绝根目录外的路径，跳过符号链接、二进制、特殊文件和常见缓存、依赖及构建目录。目录按批读取并按剩余遍历配额收缩，条目、文件数、单文件大小、总扫描量、查询词、结果数和单摘录均设有上限；查询词和摘录先脱敏再截断，未闭合或未包含边界的私钥区段也会整段遮盖。硬链接或大小写别名只按同一文件身份读取一次，摘录结果分别记录源文件是否截断以及 `excerpt_truncated`。摘录及清单写为本次运行证据并纳入完整性校验，失败只增加 warning 和 Trace，不改变诊断事实或门禁判定。

## 命令隔离

门禁的准备命令和检查命令统一使用 `runtime.RunCommandIsolated`，业务仓只提供隔离副本。Windows 使用每次运行独立的无网络 AppContainer 和 Job Object，内存上限 2 GiB、进程上限 64；Linux 使用 `bwrap --unshare-all`，从空根目录只绑定必需系统目录、工具目录和可写隔离副本。命令输出只保留末尾 4 MiB，超时后终止整个进程组或进程作业。

Windows 每次运行创建独立 AppContainer SID，只向它授予副本和沙箱临时目录的读写权限，结束后撤销。工具目录使用固定 capability 只读授权，首次授权失败时复制到用户缓存，运行间不会共享工作目录权限。Linux 缺少 `bwrap` 时命令记 `NOT_RUN`。macOS 尚未提供受支持的隔离执行器，发布包也不包含 macOS 目标。所有平台都不会退回未隔离执行。

普通命令、真实 Agent 适配器、Git 和回放归档都绑定调用截止时间。超时后先终止整个进程树，遗留子进程占用输出管道时最多再等待 2 秒，随后由 `os/exec` 强制关闭管道，避免上层调用无限阻塞。Git 元数据命令默认限时 60 秒，回放归档默认限时 10 分钟，并继续服从门禁和整次运行的截止时间。

## 缓存与锁回收

回测历史锁、知识写回锁、Windows ACL 锁、沙箱工具副本、隔离命令临时目录、Gate 回放工作区和回测 Case 工作目录位于统一的 `TAYAMA_CACHE_DIR` 下，不属于业务运行证据。该变量必须是绝对路径；未设置时仍使用操作系统用户缓存目录下的 `TayamaAgent/`，大缓存可以显式放到非系统盘。CI 启动的子进程会继续继承该变量。锁和工具维护代码都通过 `contracts.CacheRoot` 取得同一个根目录，不再各自拼接平台临时或缓存路径。

锁集合通过单独的文件锁协调创建和删除，回收前会尝试取得目标锁，因此正在使用的锁不会被删除，也不会在删除与重新创建之间产生两个独立锁文件。运行的全局引用锁 `run-references.lock` 和锁集合协调文件 `.tayama-locks.lock` 是固定锚点，不参与回收。

回测历史会在每个进程首次使用时尽力回收超过 24 小时且未持有的历史目录锁。Windows 工具副本在命令执行期间持有共享使用租约，复制和删除使用独占锁；多个命令可以同时使用同一副本，缓存清理遇到活动租约时会保留。每个进程也会按 30 天保留期清理一次旧的工具副本、中断暂存目录和空闲锁。

需要立即检查或清理时使用共享入口：

```sh
tayama-workflow cache clean
tayama-workflow cache clean --max-age-days 7 --apply
```

默认只预演并报告候选、活动锁保护、最近使用跳过和可回收字节。清理器同时覆盖历史、知识和 ACL 锁、沙箱工具、Gate 回放、Windows 隔离目录及回测 Case 工作区。`--max-age-days 0` 配合 `--apply` 会清理所有当前未使用的目录和锁；持有生命周期的命令工作区及固定协调锁仍会保留。

## 运行记录与完整性

`runtime.Run.Finish` 在写入结果前检查所有证据引用，并为运行目录生成 `tayama-integrity.json`。运行类型包括诊断 `diagnose`、门禁 `gate` 和平台知识操作 `knowledge`。知识操作只使用共享平台身份，不增加第三个 Agent。清单采用 SHA-256，校验缺失、内容变化、非普通文件、符号链接父目录、未登记文件和越界路径；只排除运行锁文件。`trace.jsonl` 每行带前序摘要和内容摘要，后续追加 Trace 或 `feedback.json` 后会重新生成清单。Case 也使用同一清单，回测和门禁准出在读取关键结论前校验，不完整时记 `NOT_RUN`。

共享清理入口是 `PruneRunsWithOptions`。它按 `keep`、`max-age-days`、`max-size-mb` 选择最旧的可删除运行，并扫描运行自身的反馈与前后引用、Case `origin.json`、回测历史和发布记录。受保护或输入损坏的运行不会被删除。默认先预演，只有可见结果确认后才正式清理。

## 可选 Trace 导出

设置标准 OTLP/HTTP 环境变量后，诊断、门禁和工作流二进制会在运行完成后发送一个已脱敏的 Trace 摘要。配置 `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` 时直接使用该地址；配置 `OTEL_EXPORTER_OTLP_ENDPOINT` 时追加 `/v1/traces`。`OTEL_EXPORTER_OTLP_TRACES_HEADERS` 和 `OTEL_EXPORTER_OTLP_HEADERS` 接受逗号分隔、值可百分号编码的请求头。

导出内容只包含运行身份、应用和需求等白名单元数据、步骤状态、工具名及证据引用。仓库根目录、Trace `detail`、源码、日志、模型输入和模型参数不会导出。每次结果写入导出成功或失败状态到 `evidence/trace-export.json`，不修改 `result.json`、事实 Trace 或退出码；导出超时、响应错误和部分拒绝都不会改变诊断、门禁或工作流结论。未设置端点时 exporter 完全不运行。Langfuse 的接入示例见 [安装说明](../docs/install.md#trace-导出)。

需要核对本机配置和最近运行结果时执行：

```sh
tayama-workflow observability status --repo-root . [--limit 50]
```

该命令只读最近 50 个运行，最大 500 个，分别统计 `ok`、`failed`、`missing`、`not_configured` 和 `invalid`。未配置导出时的无报告运行记为 `not_configured`，不会冒充历史失败。结果不输出 endpoint、请求头或导出报告中的原始错误文本；损坏、缺字段或超限报告记 `invalid`。
