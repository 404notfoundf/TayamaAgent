# diagnose-agent

诊断 Agent：对业务仓的一次本地失败采集证据，给出根因、补丁建议和复验命令。补丁经人确认后才应用。

## 依赖

Go 1.24+、git。诊断对象中的测试和 lint 工具由业务仓自行提供。

## 构建

在 `diagnose-agent/` 目录执行：

```bash
go build -buildvcs=false -o tayama-diagnose.exe .
```

把生成的 `tayama-diagnose` 或 `tayama-diagnose.exe` 放入 `PATH`，安装的 Agent Skill 会直接调用它。

## 使用

在支持的 Agent 宿主中说“诊断这次失败”，由安装到 `TAYAMA_SKILL_HOME/skills/diagnose-agent/SKILL.md` 的 Skill 驱动；仓库源码位于中性的 `skills/diagnose-agent/SKILL.md`。也可以直接运行：

```bash
tayama-diagnose collect --repo-root <业务仓> --symptom "单测失败" --command "python -m pytest" --confirm-command
tayama-diagnose analyze-agent --repo-root <业务仓> --run-id <id> --runner <Agent执行器> [--runner-arg <参数>]
tayama-diagnose analyze --repo-root <业务仓> --run-id <id> --file <结论.json> [--patch <diff>]
tayama-diagnose patch --repo-root <业务仓> --run-id <id> --decision apply|reject
tayama-diagnose feedback --repo-root <业务仓> --run-id <id> --comment "..." --expected "..." --reason <分类> --expected-status <状态> [--expected-rule <规则>]
tayama-diagnose case --repo-root <业务仓> --run-id <id> --output <Case目录> --name <名称>
tayama-diagnose backtest --cases-dir <Case目录> --runner <Agent执行器> [--grader <评分器>] [--repeats 3] [--budget-tokens <Token数>] [--budget <USD>] [--output <报告.json>] [--history-dir <目录>]
tayama-diagnose history --case <Case名> [--history-dir <目录>]
tayama-diagnose review-queue [--history-dir <目录>] [--output <复核队列.json>]
tayama-diagnose review-resolve --history-dir <目录> --report-id <报告ID> [--report-sha256 <摘要>] --case <Case名> --run <序号> --decision keep-expectation|update-case|fix-grader --comment "..." --by <复核人>
tayama-diagnose publish --version <版本> --candidate <报告.json> [--baseline <旧报告.json>] [--skill-file <SKILL.md>]
tayama-diagnose rollback [--to <版本>]
tayama-diagnose prune --repo-root <业务仓> --keep 20 [--max-age-days 30] [--max-size-mb 500] [--cases-dir <Case目录>]... [--history-dir <目录>] [--release-dir <目录>] [--apply]
```

结果写到业务仓 `runs/<run_id>/`，业务仓应把 `runs/` 加入 `.gitignore`。

业务仓存在 `knowledge/README.md` 时，外部诊断 Agent 按索引加载与失败模块相关的说明。源码、测试和本次采集证据优先；知识可能过期时只记录差异，不在诊断流程中直接改库。知识基线和回写由共享 `tayama-workflow knowledge` 管理。

采集源码、配置、diff 和日志后，诊断会生成 `evidence/context/pack.json` 及有界摘录，补充调用方、相关测试、配置和知识映射文档。外部 Agent 应先读取上下文包，再按需查看仓库中的其他文件。扫描跳过符号链接、二进制文件和缓存目录，按配额分批读目录并限制条目、文件、扫描字节、结果和摘录大小；查询词与摘录先脱敏再截断，私钥多行区段整段遮盖，同一文件的大小写或硬链接别名只读一次。上下文失败只增加 warning 和 Trace，不中断诊断。

`collect --command` 默认不执行命令，只有显式传入 `--confirm-command` 才会重跑。`patch --decision apply` 应用补丁后会用记录中的原失败命令自动复验；通过时进入准入，仍失败或超时则返回诊断，命令无法启动时记为 `BLOCKED`。复验输出单独保存为 `evidence/rerun.log`，不覆盖首次复现证据。日志输入直接读取固定快照，不触发命令。源码摘录、配置复制件、最近 diff 和日志在写入前按常见凭据模式脱敏；环境变量和配置引用不会被当成明文。用户确认、应用和拒绝都会写入 `trace.jsonl`。

运行输入会记录应用、需求、仓库、分支、基线和触发人。可用 `TAYAMA_APPLICATION`、`TAYAMA_REQUIREMENT_ID`、`TAYAMA_BASELINE`、`TAYAMA_TRIGGER_KIND`、`TAYAMA_TRIGGER_BY` 提供应用侧信息；结果会保存二进制版本、规则版本、Skill 哈希和提交的模型信息。回测报告包含 Case 数据集哈希、评分器版本、预算、最大次数与执行环境。

退出码：`0` 通过，`2` 未跑成，`3` 不完整，`4` 等人处理。

## Harness 能力

`analyze-agent` 在当前采集运行上启动真实主诊断 Runner；主模型完成根因和候选判断后，平台为 `diagnosing-bugs` 等必需 Skill 逐个启动独立隔离 Runner。采集结果通过 `harness.required` 声明必需 Skill；超时、CPU、内存、延迟或性能问题会追加 `performance-toolkit`，需要外部事实时使用可选的 `research`。主模型必须提交空的 `harness_calls`，平台执行成功后才生成正式调用；模型自报会转入 `model_harness_calls` 并使结果保持 `PARTIAL`。`analyze --file` 保留为显式 offline/外部产物兼容入口，不能代替平台隔离执行。

版本的当前契约是对应可信 Harness `SKILL.md` 文件内容的 `sha256:<64 位小写十六进制>`，平台执行账本位于 `evidence/harness/platform.json`。程序统一脱敏，保存产物、响应摘要、模型、耗时和成本，并在 `evidence/harness/calls.json` 与 `trace.jsonl` 中记录最终产物引用、内容哈希与版本。

平台从 `TAYAMA_SKILL_HOME`、本次运行注入的受信 Skill 根目录以及兼容的用户级 Cursor、Agents、Codex Skill 目录查找普通文件，不读取业务仓 `.cursor/skills` 或 `.agents/skills`。找不到 Skill、摘要不匹配、平台执行失败或账本被篡改时，正式诊断保持 `PARTIAL`。

根因 Advisor 默认关闭。只有结论为 `likely`，或 `root_cause.evidence_conflicts` 列出至少两份属于本次运行且相互冲突的证据时，平台才启动独立隔离 Runner 再执行一次 `diagnosing-bugs`，并把平台记录写入 `evidence/advisor/result.json`。主模型不能自行声明 Advisor 完成。结果卡和 `result.json` 的 `advisor` 汇总触发原因、状态、调用次数与耗时，明确标注它只影响人工判断，不会自动修改根因结论或把 `likely` 升级为 `confirmed`。未触发时不会承担额外调用。顶层 `cost` 会合并主诊断、平台 Harness 与 Advisor 的实测成本，并保留或去重组合遥测来源。

每个主诊断、Harness 和 Advisor Runner 都使用独立的仓库隔离副本，只继承运行所需的系统路径、用户配置目录和显式 Adapter 参数，不继承其他宿主环境变量。

## 反馈与回测

`feedback` 必须填写结构化原因：`evidence_missing`、`tool_failure`、`rule_error`、`model_evidence_unused` 或 `model_conclusion_wrong`。同时保存人工期望、期望状态、原运行 Trace、Agent 版本、规则版本、Skill 哈希、模型信息和证据引用。

`case` 会直接复制反馈对应的固定证据和 Trace，写入 `feedback.json`、`origin.json` 和带人工期望的完整 `case.yml`。无需再复制证据目录或补写期望。`backtest` 随后会启动真实 Agent 执行器，把固定 Case、采集证据和当前 Skill 交给模型重新得出结论。使用 `--baseline` 可以比较两次报告中的修复项和回归项。

真实模式必须配置 `--runner` 或 `TAYAMA_AGENT_RUNNER`，并由独立的评分步骤检查人工确认的期望答案和 rubric。评分器默认使用同一个执行器，可用 `--grader`、`--grader-arg` 或 `TAYAMA_GRADER_RUNNER` 改配。执行器从标准输入读取提示词，在工作目录中运行模型，并把 `tayama-runner/v1` 封包、Codex JSONL 或兼容的 Cursor `stream-json` 写到标准输出，由宿主捕获为可信结果。隔离模式会提供 `TAYAMA_ADAPTER_REPO`、`TAYAMA_ADAPTER_EVIDENCE`、`TAYAMA_ADAPTER_PROMPT` 和 `TAYAMA_ADAPTER_SKILL`，不再提供可写的 `TAYAMA_ADAPTER_OUTPUT`。发布包提供 `tayama-codex-runner` 与可选的 `tayama-cursor-runner`；前者要求固定模型和可用的 Codex CLI，后者仅适用于 Cursor。

Windows 安装后：

```powershell
$runner = "$env:LOCALAPPDATA\TayamaAgent\bin\tayama-codex-runner.ps1"
tayama-diagnose backtest --cases-dir <Case目录> \
  --runner powershell --runner-arg -NoProfile --runner-arg -File --runner-arg $runner
```

Linux 安装后：

```sh
tayama-diagnose backtest --cases-dir <Case目录> \
  --runner "$HOME/.local/bin/tayama-codex-runner"
```

不同宿主版本如果参数不同，可替换包装脚本，只要转发标准输入并把结构化结果写到标准输出。非可信兼容模式仍可从 `TAYAMA_ADAPTER_OUTPUT` 读取旧 Runner 的文件结果。Prompt 已内嵌指定版本的 `SKILL.md`，自动定位不到时用 `--skill-file` 指定。

随包 Codex Runner 必须显式传入 `TAYAMA_RUNNER_API_KEY`。它只在临时 `CODEX_HOME` 中登录，登录后删除宿主凭据环境变量，不隐式读取 `~/.codex`；自定义 Runner 可接收 `TAYAMA_RUNNER_API_KEY` 及调用者显式提供的 `TAYAMA_RUNNER_*` 配置，必要时用 `TAYAMA_RUNNER_BIN` 或 `CODEX_AGENT_BIN` 指定由隔离器只读挂载的 CLI 可执行文件。Codex 和 Cursor 都是可选适配器，不是平台前置条件。

可信模式的宿主 stdout 最多接收 16 MiB 原始 Runner 输出，stderr 运行日志保留末尾 1 MiB；任一需要作为可信结果的标准输出被截断都记为 `PARTIAL`。只有非可信兼容模式才回退读取最多 4 MiB 的旧结果文件。

每个 Case 的 `case.yml` 保存来源、预算、允许状态、人工确认的期望答案和版本化 rubric。真实 Case 必须标记 `provenance: real`，写明可追溯的 `origin` 信息，并保留对应回放包和 `origin.json`。`budget_usd` 是历史 Case 契约中的美元预算字段。对提供可信 `tayama-runner/v1` 或兼容 Cursor `stream-json` 正 Token/工具/模型遥测但没有可信美元计价的真实结果，只有本次 suite 显式配置正 `--budget-tokens` 时才跳过该 Case 级美元预算；没有 Token 预算时仍记 `PARTIAL`，显式 `--budget` 或全局美元预算也仍拒绝未知成本：

```yaml
provenance: real
category: reproducible-failure
origin:
  repository: OfferForge
  revision: abc123
  captured_at: "2026-12-24T10:00:00+08:00"
  reference: commit abc123
  method: 固定源码和失败命令
budget_usd: 1
command: node tests/regression.mjs
expect:
  status: PASS
rubric:
  version: "1"
  confirmed_by: case-owner
  expected_answer: "根因是折扣计算没有除以 100。"
  evidence_refs: [evidence/command.log]
  criteria:
    - id: root-cause
      description: 指出百分比换算错误是失败根因
      weight: 2
    - id: verification
      description: 提出修复后重跑相关单测
      weight: 1
```

结论适配器输出必须是单个 JSON 对象：

```json
{
  "conclusion": {
    "root_cause": {
      "summary": "...",
      "confidence": "confirmed",
      "evidence_refs": ["evidence/command.log"],
      "evidence_conflicts": []
    },
    "candidates": [{"id": "C1", "verdict": "confirmed", "reason": "..."}],
    "suggestion": {"summary": "...", "verify_command": "..."},
    "uncovered_risks": [],
    "harness_calls": [
      {"name": "diagnosing-bugs", "version": "sha256:...", "artifact": "本次 Skill 产物"}
    ]
  },
  "evidence_refs": ["evidence/command.log"],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}
```

评分器输出必须是单个 JSON 对象：

```json
{
  "criteria": [{"id": "root-cause", "score": 0.75, "reason": "..."}],
  "evidence_refs": ["evidence/command.log"],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}
```

每个 rubric 评分项只能是 `0`、`0.25`、`0.5`、`0.75` 或 `1`。程序校验评分项必须与 rubric 完全对应，再按权重计算总分并落到五档。评分器不能修改期望答案或 rubric。

报告记录真实结论、证据引用、模型信息、耗时、成本、当前 Skill 哈希和适配器日志。执行器或评分器启动失败记 `NOT_RUN`，缺少字段或非法分数记 `PARTIAL`，程序断言或语义评分不通过记失败；这些状态都不会计为质量通过。

每个运行和 Case 都带 `tayama-integrity.json`，用 SHA-256 记录输入、结论、回放和证据文件。回测执行 Case 前会校验清单；关键证据缺失或内容变化时，该运行记 `NOT_RUN`，不会用剩余文件继续评分。运行结束时如果结果引用的证据不存在，也会拒绝写入 `result.json`。回测报告同时保存 `source_run_ids`，供运行记录清理识别来源。

每次回测都会把完整报告写入不可变历史，再输出到标准输出或 `--output`。默认目录是用户配置目录下的 `TayamaAgent/history/diagnose`，可用 `--history-dir` 或 `TAYAMA_HISTORY_DIR` 覆盖。报告记录 `report_id`、`evaluated_at`、`git_commit`、`config_hash`，以及 Agent、规则、Skill、提示词、评分器和评分器提示词版本。配置哈希覆盖执行参数、超时、预算、运行环境、模型模式和数据身份，适配器参数只保存 SHA-256。`git_commit` 来自二进制构建元数据，未注入 VCS 信息时写 `unrecorded`。

比较基线中的 Advisor 数据时，报告会核对双方真实与可评分状态、数据集、版本、实验配置、逐次运行与评分覆盖，以及实际 Agent 和评分模型身份。只有在基线没有实际或待完成的 Advisor 调用、候选每次运行都成功调用且调用明细齐全时，才附上可归因的五档分、稳定性、误报漏报、证据使用、复核需求、耗时和成本差异；否则写明不可比较原因。`attempted_runs` 只统计实际调用尝试，旧报告缺失字段时不会被推定为执行了 Advisor。

运行 `tayama-diagnose history --case <Case名>` 可以按时间查看该 Case 的多次结果。每条结果包含版本和模型信息，并标出 `model_changed`、`agent_changed`、`grader_changed`。相邻结果还给出平均分、成功率、延迟和分币种成本差值，历史文件以独占方式创建，重复保存同一报告会复用原文件。

真实模式每个 Case 默认重复运行三次，`--repeats` 可以覆盖。报告按 Case 输出成功率、最佳分、最差分、平均分、标准差和分差，并分别记录状态正确率、根因命中率、误报、漏报、关键证据使用率、延迟和成本。`irrelevant_evidence_refs` 记录与本次采集证据无关的模型引用；根因和修复建议由独立 rubric 评分器复核，分数理由与 `grader_evidence_refs` 一并保留。部分得分或程序断言与语义评分冲突时标为 `review_required`；这些样本进入人工复核集，不能由评分器自行改期望。

`--budget-tokens <N>` 是候选真实回测的执行预算：平台在 Case（含主 Agent、平台 Harness、Advisor 和评分器）结束后按可信实测 Token 累计，超过后把当前运行记为 `BUDGET_EXCEEDED` 并中止剩余运行，报告记录 `budget_tokens`、`budget_enforcement=post_case` 和实测 Token。它不把未知美元成本变成 0；未知成本仍记录 `known=false` 并计入 `unmetered_runs`，`total_cost` 和基线成本差异保持为空，不能用于美元成本比较。显式 `--budget <USD>` 仍按美元结果累计并在未知成本、非 USD 或真正超限时失败，且不会被 Token 预算豁免。中止结果和 `NOT_RUN` 不计入平均质量分。`--max-runs` 限制本次运行次数，未运行项保留为 `NOT_RUN`。

只验证程序逻辑时使用显式 `--fixture-mode`，程序读取 Case 中的固定 `analysis.json` 和 `grade.json`。比较已有模型产物时使用 `--model-outputs <目录>`，它只执行离线计分，报告中 `quality_eligible=false`，不能作为真实 Agent 回测结果。两种非真模式默认只运行一次。

`review-queue` 汇总历史报告中仍标记为 `review_required` 的样本，并显示已有审结状态。人工复核后用 `review-resolve` 记录结论和理由。`keep-expectation` 表示保留当前期望，`update-case` 表示需要人工修正 Case 后再回测，`fix-grader` 表示需要修正评分器后再回测。审结只关闭对应报告的复核项，不会自动修改期望、改变历史状态或绕过发布门槛。

## 发布与回退

修复后先运行包含原 Case 的完整真实回归集。`publish` 只接受 `mode=real`、`quality_eligible=true` 且所有重复运行严格通过的报告。候选和基线必须位于 `TAYAMA_HISTORY_DIR`（或默认历史目录）内、带有同名 `.sha256` 封存文件；复制到别处或手写的 JSON 不能发布。没有显式提供 `--baseline` 时，程序自动使用当前默认版本的回测报告做比较。存在新增失败、移除 Case、Case 成功率下降或平均分下降时拒绝发布。

发布记录保存修复前后完整报告、逐 Case 差异、Agent 版本、规则版本、Skill 内容与哈希、评分器版本、成本质量和当前二进制快照。默认发布目录在用户配置目录的 `TayamaAgent/releases/diagnose`，可用 `--release-dir` 或 `TAYAMA_RELEASE_DIR` 覆盖。

`rollback` 默认回到上一版，也可用 `--to <版本>` 指定。程序会恢复该版本的二进制、Skill、报告和评分器记录，并输出 `active_binary`、`active_launcher` 与 `active_skill`。安装脚本提供的稳定命令会优先调用 `active_launcher`，让普通入口跟随发布和回退切换版本。直接运行 `active_binary` 时会使用同目录 `skills/diagnose-agent/SKILL.md`。

`prune` 默认只预演，确定列表后加 `--apply` 才会删除旧的诊断运行记录。`--keep` 保留最近数量，`--max-age-days` 删除超龄记录，`--max-size-mb` 在总量超限时从最旧记录开始清理。存在 `feedback.json`、被后续运行引用、被 Case 的 `origin.json`、回测历史的 `source_run_ids` 或发布记录引用的运行始终受保护；输入损坏的运行也会保留。重复传入 `--cases-dir` 可扫描多个 Case 目录，历史目录和发布目录默认使用当前 Agent 的用户目录。

## 目录

诊断是独立 Go 模块，不导入 `gate-agent`。共享契约、运行、评测和发布从同级 `platform` 模块导入：

```text
diagnose-agent/
  main.go            唯一命令行入口
  diagnosis/         采集、规则、复核和补丁流程
  internal/testutil/ 测试辅助
  skills/diagnose-agent/ 诊断 Skill 与模型复核指引
  cases/            固定 Case
```

## 已知限制

- 用户确认后仍会原样重跑命令，程序无法静态判断命令的全部副作用；未确认时不会执行。
- 凭据检测按文本模式工作，源码、配置复制件、diff、日志和常见 token 会脱敏；非常规编码或自定义字段格式仍可能漏检，提交证据前应按业务仓敏感信息规则复核。
- 规则主要覆盖 Python、Node 和 Go 的常见报错。
- 真实回测依赖配置的宿主执行器；未配置或执行器不可用时只返回 `NOT_RUN`。
- 图片、音频等非文本证据能否被模型读取取决于宿主执行器能力。
