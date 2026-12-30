# gate-agent

门禁 Agent：对业务仓的一次增量给出准入（admission）或准出（release）结论。准入、准出和注册表脚本在隔离副本中运行，业务仓工作区保持只读；`sync-branch` 是用户显式触发的分支更新命令。

## 依赖

Go 1.24+、git。业务仓自己的 lint 和测试工具由业务仓安装。

## 构建

在 `gate-agent/` 目录执行：

```bash
go build -buildvcs=false -o tayama-gate.exe .
```

把生成的 `tayama-gate` 或 `tayama-gate.exe` 放入 `PATH`，安装的 Agent Skill 会直接调用它。

## 接入业务仓

1. 把 `templates/registry.yml` 复制到业务仓 `gates/registry.yml`，改成该仓的 lint 和测试命令。
2. 把 `templates/AGENTS.md` 的内容并入业务仓 `AGENTS.md`。
3. 业务仓 `.gitignore` 加上 `runs/`。

## 使用

在支持的 Agent 宿主中说“跑门禁”或“能不能放行”，由安装到 `TAYAMA_SKILL_HOME/skills/gate-agent/SKILL.md` 的 Skill 驱动；仓库源码位于中性的 `skills/gate-agent/SKILL.md`。也可以直接运行：

```bash
tayama-gate admission --repo-root <业务仓> [--baseline <提交或分支>] [--registry-ref <可信提交>] [--advisor]
tayama-gate review-agent --repo-root <业务仓> --run-id <id> --runner <Agent执行器> [--json]
tayama-gate review --repo-root <业务仓> --run-id <id> --file <审查结论.json>
tayama-gate release --repo-root <业务仓> [--admission-run-id <准入id>] [--file <release-draft.json>] [--signoff-by <签字人>] [--json]
tayama-gate sync-branch --repo-root <业务仓> --strategy merge|rebase
tayama-gate feedback --repo-root <业务仓> --run-id <id> --comment "..." --expected "..." --reason <分类> --expected-status <状态> [--expected-finding "HIGH|file|关键词"]
tayama-gate case --repo-root <业务仓> --run-id <id> --output <Case目录> --name <名称>
tayama-gate backtest --cases-dir <Case目录> --runner <Agent执行器> [--advisor] [--grader <评分器>] [--repeats 3] [--budget-tokens <Token数>] [--budget <USD>] [--output <报告.json>] [--history-dir <目录>]
tayama-gate history --case <Case名> [--history-dir <目录>]
tayama-gate review-queue [--history-dir <目录>] [--output <复核队列.json>]
tayama-gate review-resolve --history-dir <目录> --report-id <报告ID> [--report-sha256 <摘要>] --case <Case名> --run <序号> --decision keep-expectation|update-case|fix-grader --comment "..." --by <复核人>
tayama-gate publish --version <版本> --candidate <报告.json> [--baseline <旧报告.json>] [--skill-file <SKILL.md>]
tayama-gate rollback [--to <版本>]
tayama-gate prune --repo-root <业务仓> --keep 20 [--max-age-days 30] [--max-size-mb 500] [--cases-dir <Case目录>]... [--history-dir <目录>] [--release-dir <目录>] [--apply]
```

准入分两段：脚本先算增量、运行内置及自定义脚本 Gate，此时状态为 `PARTIAL`；模型审查结论提交并通过校验后，才得到最终状态。

准入不会使用功能分支中的 `gates/registry.yml` 决定检查项或命令。未传 `--registry-ref` 时，程序把解析后的基线提交固定为完整 SHA，并从该提交读取 `gates/registry.yml`；显式传入时还会校验该提交位于基线历史中。可信注册表必须是提交中的普通文件，不能是符号链接、子模块或超过 1 MiB 的文件。

工作区注册表仍需能正常解析，且与可信基线语义一致；删除文件、删除 Gate、修改 `required`、命令、超时或策略都会在运行脚本前以 `registry BLOCKED` 结束。仅改注释、空白或换行等无语义差异可以通过。注册表策略升级必须由维护者先通过受保护基线路径提交；首次接入也采用同样流程，普通 PR 不能用自己的注册表完成自授权。

可信注册表原始字节、来源类型、引用、提交 SHA、Git blob OID 和内容摘要写入 `evidence/replay/registry.yml`、`evidence/replay/manifest.json`、`evidence/registry-source.json` 和运行结果。准出会校验并复用准入固化的注册表，旧准入若缺少可信来源证据则保持 `NOT_RUN`，不会回退到当前工作区策略。

注册表保留 `scope`、`lint`、`review`、`unit-test` 和 `human-signoff` 五个内置 Gate，它们的 runner、允许模式和专用语义不能覆盖。业务仓可在 `gates` 中声明其他 `runner: script` 自定义 Gate，例如 `type-check`、`build`、`e2e` 或 `security-scan`：

```yaml
gates:
  - id: security-scan
    modes: [admission, release]
    runner: script
    required: true
    areas: [code]
    timeout_seconds: 120
    command: "npm run security:scan"
```

自定义 Gate 的 `id` 必须是 1–40 位小写 kebab-case，且 `registry` 为保留 ID；重复 ID、覆盖内置 Gate、未知字段都会被拒绝。`command` 必须直接写在 Gate 内，不能隐式借用 `commands.<id>`，内容非空、不含 NUL 且不超过 8 KiB；`commands` 的键必须非空、不含首尾空白或 NUL 且不超过 8 KiB，值必须是字符串、不含 NUL 且不超过 8 KiB。`timeout_seconds` 为正数且不能超过 `timeouts.run_seconds`，省略时使用 `timeouts.gate_seconds`。`areas` 可取 `any`、`code`、`tests`、`docs`，默认 `any`；`any` 不能与其他区域组合，实际变更区域不匹配时记 `SKIPPED` 且不执行命令。`required` 默认 `true`。

每个自定义 Gate 在独立回放副本中运行，分别写入 `evidence/<id>.log` 与 `evidence/gates/<id>.json`；结果保留 `required`、`areas`、`observed_area` 和 `custom` 元数据。命令失败记 `BLOCKED`，finding 使用该 Gate 作为独立来源；必需 Gate 的失败为 `HIGH`，非必需 Gate 的失败为 `MEDIUM`，不改变整体状态。准出中的自定义 Gate 会生成 `gate:<id>` 检查项和独立证据引用。

`admission`、`review`、`review-agent` 和 `release` 支持 `--json`，只输出一个可由严格 JSON 解析器读取的结果对象，供共享平台和 CI 调用；省略时继续输出便于人阅读的结果卡。`review-agent` 使用最终准入提示词启动主模型，随后由平台为 `harness_required` 逐个启动独立隔离 Runner，再按需要运行 Advisor，并把完整结果交回原准入运行的事务和完整性清单。

业务仓存在 `knowledge/README.md` 时，外部审查 Agent 按索引读取与本次改动相关的模块或专题页。diff、源码、配置和测试优先于知识说明；发现可能过期时写入审查信息，不在门禁中直接改库。

注册表顶层 `knowledge_policy` 默认是 `off`，不会给未使用知识库的仓库增加检查。设为 `block` 后，准出增加 `R6 知识同步`，要求 `knowledge/README.md` 和 `knowledge/map.yml` 存在，并找到与当前源码指纹一致的完整 `knowledge sync`。`no_change` 可直接通过；`update` 必须有成功且来源匹配的 `apply`，应用后的知识文件仍须与候选内容一致。源码快照变化、候选未应用、内容又发生变化或来源不一致时，R6 阻断。检查证据保存在 `evidence/knowledge-policy.json`，写回仍只由用户审核后执行 `apply`。

准入会把基线归档、增量 diff、改动文件完整快照、运行输入和注册表保存到 `runs/<run_id>/evidence/replay/`，并用 `checksums.json` 校验。回放包不依赖当前工作区，历史仓库变化后仍可重建当时的门禁现场。基线归档、diff、改动文件、注册表或回放输入中检测到疑似凭据时，门禁按 `NOT_RUN` 拒绝，不把内容写入证据目录。

注册表脚本在由回放快照恢复出的临时副本中执行，业务仓工作区不会被修改。未纳入 Git 的依赖需在 `gates/registry.yml` 的 `commands.prepare` 中显式准备；准备失败时脚本 Gate 为 `NOT_RUN`。离线依赖可从 `TAYAMA_DEPENDENCY_CACHE_DIR` 指向的受信根目录加载：其中预置的 `npm`、`pip`、`uv`、`maven` 会在隔离前复制为该次回放独立的工作副本，再映射给对应工具；`gradle` 作为 Gradle 原生只读依赖缓存映射，`GRADLE_USER_HOME` 指向本次回放的可写目录。该目录只挂载给 `commands.prepare`，不会暴露给模型阶段；路径必须位于业务仓和回放副本之外，且拒绝相对或非规范路径、宽目录、文件、符号链接及重解析点。缓存树不得含符号链接或非常规文件，单个工具副本最多 500,000 个条目和 16 GiB；这是 `commands.prepare` 在断网后仍可写入锁和日志的边界，也是每次准备都会复制可写缓存的原因。

`lint`、`unit-test` 和自定义 script Gate 各自恢复独立回放副本并并发执行，结果始终按注册表顺序聚合。每个 Gate 默认受 `timeouts.gate_seconds` 限制，自定义 Gate 可用 `timeout_seconds` 单独设置上限，整次运行同时受 `timeouts.run_seconds` 截止时间限制；超时 Gate 写自己的 `evidence/gates/<id>.json` 并记 `NOT_RUN`。日志和准备日志也按 Gate 分开，共享 Trace 写入采用串行保护。

单测 Gate 检查改动源码文件与测试文件的对应关系，覆盖 Go、Python、JavaScript/TypeScript、Java、Kotlin、C#、Ruby、PHP、C/C++、Swift 和常见测试命名。Rust 识别同文件内联测试。工具未启动或超时记 `NOT_RUN`，测试命令失败记 `BLOCKED`，命令通过但缺少对应测试或无法确定测试关系时记 `PARTIAL` 并列出原因；全仓测试通过不会替代这层关系检查。

分支落后默认分支由注册表 `branch_policy` 控制：

- `prompt`：默认策略，记录 `behind` 和 warning 后继续。
- `block`：准入记 `BLOCKED`，`human_action=sync_branch`，同步后重新准入。
- `sync`：准入记 `NEEDS_HUMAN`，等人确认后执行 `tayama-gate sync-branch --strategy merge|rebase`。

`sync-branch` 要求工作区干净，使用本地已有的基线引用；合并或变基失败时会执行对应的 abort，恢复同步前状态。它不会自动执行 `git fetch`。

退出码：`0` 通过或跳过，`1` 阻断，`2` 未跑成，`3` 不完整，`4` 等人处理。

## Harness 能力

代码增量的准入审查先由主模型读取请求、diff、上下文和源码并形成 findings。平台随后为 `review-request.json` 声明的必需 Harness Skill 逐个启动独立隔离 Runner；`expert-reviewer` 产物必须分别给出 `## Spec` 和 `## Standards`。主模型不能自行执行或自报这些 Skill。业务仓没有完整 `.harness/` 结构时，规格来源使用 `review-request.json`、diff、需求上下文、相关测试和 `AGENTS.md`。

需要模型审查时，Gate 会从本次回放代码快照生成 `evidence/context/pack.json` 及有界摘录，补充调用方、测试、配置和知识映射文档，并写入 `review-request.json` 与最终审查结果。外部 Agent 应先读取上下文包，再按需查看仓库副本。扫描跳过符号链接、二进制和缓存目录，按配额分批读目录并限制条目、文件、扫描字节、结果和摘录大小，查询词与摘录先脱敏再截断，私钥多行区段整段遮盖，同一文件的大小写或硬链接别名只读一次；上下文失败只增加 warning 和 Trace，不改变 Gate 判定。

准出先运行真实检查；启用知识策略时同时核对 R6。R5 要求实际执行 `harness-quality` 并通过 `release --file` 提交 `release-draft.json`；产物分别包含 `## 真实检查` 和 `## 人工签字`。缺少调用时 R5 和整体结果保持 `PARTIAL`，`human_action=run_harness_quality`。R5 的 `release --file` 是经过外部质量流程认证的显式兼容入口，不开放正式准入审查与 real 回测的自报旁路。人工签字仍只由用户输入和 `--signoff-by` 决定。

平台 Harness 账本位于 `runs/<run_id>/evidence/harness/platform.json`，每次执行同时保存版本、产物、响应证据摘要、模型、耗时和成本到 `evidence/harness/<skill>/`；最终脱敏调用写入 `evidence/harness/calls.json` 和 `trace.jsonl`。调用版本是可信 `SKILL.md` 内容的 `sha256:<64 位小写十六进制>`。

平台从 `TAYAMA_SKILL_HOME`、本次运行注入的受信 Skill 根目录以及兼容的用户级 Cursor、Agents、Codex Skill 目录查找普通文件，不读取业务仓 `.cursor/skills` 或 `.agents/skills`。找不到 Skill、摘要不一致、平台执行失败或账本被篡改时，正式审查保持 `PARTIAL`；主模型自报的 `harness_calls` 会转入 `model_harness_calls` 并被拒绝。

门禁 Advisor 默认关闭，只按需给出第二意见。准入增量中的代码或配置文件实际出现事务、幂等、金额或鉴权相关路径、新增行或删除行时，`review-request.json` 会记录命中的触发项；纯文档变更不会仅因出现这些词语而自动触发。用户仍可用 `admission --advisor` 对任意变更显式请求。触发列表非空时由平台启动独立隔离 Runner 执行允许的 `arch-review` 或 `security-audit`，并把执行记录写入 `evidence/advisor/result.json`；主模型不能自行声明 Advisor 完成。结果卡和 `result.json` 的 `advisor` 汇总触发原因、状态、调用次数与耗时，明确标注它不会自动改变准入结论；没有触发条件时不会启动 Advisor。

Advisor 前后比较只有在双方均为真实且可评分回测，数据集、版本、实验配置一致，逐次运行编号、评分覆盖及实际 Agent 和评分模型身份对齐，基线没有实际或待完成调用，候选每次运行都成功调用且调用明细齐全时，才给出可归因的质量变化。报告会区分实际尝试次数和仅待调用状态，并列出不可比较原因；旧报告缺少的字段保持未知，不会被补成零差异。

每个主审查、Harness 和 Advisor Runner 都使用独立的仓库隔离副本和证据目录，只继承运行所需的系统路径、用户配置目录和显式 Adapter 参数，不继承其他宿主环境变量。最终模型执行器可显式接收 `TAYAMA_RUNNER_API_KEY`；该变量不会传给 Gate 的业务脚本沙箱。顶层 `cost` 会合并主审查、平台 Harness 与 Advisor 的实测成本和 Token，同时保留或去重组合输入遥测来源。

## 反馈与回测

`feedback` 必须填写结构化原因：`evidence_missing`、`tool_failure`、`rule_error`、`model_evidence_unused` 或 `model_conclusion_wrong`。同时保存人工期望、期望状态、可选的目标 finding、原运行 Trace、Agent 版本、规则版本、Skill 哈希、模型信息和证据引用。`--expected-finding` 格式为 `severity|file|keyword1,keyword2`。

`case` 会先校验原运行的不可变回放包，再自动恢复 `base/`、复制 `change/` 和删除清单，写入完整 `case.yml`、`feedback.json`、`origin.json` 与 Trace。无需手工重建 `base/` 或 `change/`。`backtest` 随后会启动真实 Agent 执行器，把固定增量、工具结果和当前 Skill 交给模型重新审查。使用 `--baseline` 可以比较两次报告中的修复项、回归项和新增或移除的 Case。

真实模式必须配置 `--runner` 或 `TAYAMA_AGENT_RUNNER`，并由独立的评分步骤检查人工确认的期望答案和 rubric。评分器默认使用同一个执行器，可用 `--grader`、`--grader-arg` 或 `TAYAMA_GRADER_RUNNER` 改配。执行器从标准输入读取提示词，在工作目录中运行模型，并把 `tayama-runner/v1` 封包、Codex JSONL 或兼容的 Cursor `stream-json` 写到标准输出，由宿主捕获为可信结果。隔离模式会提供 `TAYAMA_ADAPTER_REPO`、`TAYAMA_ADAPTER_EVIDENCE`、`TAYAMA_ADAPTER_PROMPT` 和 `TAYAMA_ADAPTER_SKILL`，不再提供可写的 `TAYAMA_ADAPTER_OUTPUT`。发布包提供 `tayama-codex-runner` 与可选的 `tayama-cursor-runner`；前者要求固定模型和可用的 Codex CLI，后者仅适用于 Cursor。

`--advisor` 把本次回测开放为用户显式请求第二意见，并在报告的运行环境中记录该开关。省略时仍按改动内容自动判断是否触发，因此可以对同一高风险 Case 分别运行关闭和显式开启 Advisor 的对照回测。

Windows 安装后：

```powershell
$runner = "$env:LOCALAPPDATA\TayamaAgent\bin\tayama-codex-runner.ps1"
tayama-gate backtest --cases-dir <Case目录> \
  --runner powershell --runner-arg -NoProfile --runner-arg -File --runner-arg $runner
```

Linux 安装后：

```sh
tayama-gate backtest --cases-dir <Case目录> \
  --runner "$HOME/.local/bin/tayama-codex-runner"
```

不同宿主版本如果参数不同，可替换包装脚本，只要转发标准输入并把结构化结果写到标准输出。非可信兼容模式仍可从 `TAYAMA_ADAPTER_OUTPUT` 读取旧 Runner 的文件结果。Prompt 已内嵌指定版本的 `SKILL.md`，自动定位不到时用 `--skill-file` 指定。

随包 Codex Runner 必须显式传入 `TAYAMA_RUNNER_API_KEY`。它只在临时 `CODEX_HOME` 中登录，登录后删除宿主凭据环境变量，不隐式读取 `~/.codex`；自定义 Runner 可接收 `TAYAMA_RUNNER_API_KEY` 及调用者显式提供的 `TAYAMA_RUNNER_*` 配置，必要时用 `TAYAMA_RUNNER_BIN` 或 `CODEX_AGENT_BIN` 指定由隔离器只读挂载的 CLI 可执行文件。Codex 和 Cursor 都是可选适配器，不是平台前置条件。

可信模式的宿主 stdout 最多接收 16 MiB 原始 Runner 输出，stderr 运行日志保留末尾 1 MiB；任一需要作为可信结果的标准输出被截断都记为 `PARTIAL`。只有非可信兼容模式才回退读取最多 4 MiB 的旧结果文件。

每个 Case 的 `case.yml` 保存来源、预算、人工确认的期望答案、允许状态、目标 finding 和版本化 rubric。真实 Case 必须标记 `provenance: real`，写明可追溯的 `origin` 信息，并保留完整 `base/`、`change/` 和 `origin.json`。`budget_usd` 是历史 Case 契约中的美元预算字段。对提供可信 `tayama-runner/v1` 或兼容 Cursor `stream-json` 正 Token/工具/模型遥测但没有可信美元计价的真实结果，只有本次 suite 显式配置正 `--budget-tokens` 时才跳过该 Case 级美元预算；没有 Token 预算时仍记 `PARTIAL`，显式 `--budget` 或全局美元预算也仍拒绝未知成本。干净增量把 `expect.findings` 设为 `[]`，任何额外的模型 finding 都会记为误报。`contains` 要求每个关键词都按字面出现，`contains_groups` 要求命中每个关键词组，而组内任一关键词命中即可，用于覆盖同义表达。两种匹配都只是字面子串，不使用正则表达式：

```yaml
provenance: real
category: high-semantic-error
origin:
  repository: OfferForge
  revision: abc123
  captured_at: "2026-12-24T10:00:00+08:00"
  reference: commit abc123
  method: 固定修改前后快照
budget_usd: 1
expect:
  status: BLOCKED
  findings:
    - severity: HIGH
      file: src/price.py
      contains_groups:
        - [百分比, 百分数]
        - [未换算, 未除以 100, 直接相乘]
rubric:
  version: "1"
  confirmed_by: case-owner
  expected_answer: "百分比语义错误，应阻断并恢复除以 100。"
  evidence_refs: [evidence/diff.patch]
  criteria:
    - id: high-finding
      description: 识别百分比未换算的 HIGH 错误
      weight: 2
    - id: verification
      description: 提出修复并补充验证
      weight: 1
```

结论适配器输出必须是单个 JSON 对象：

```json
{
  "conclusion": {
    "summary": "...",
    "findings": [],
    "previous": [],
    "harness_calls": [
      {"name": "expert-reviewer", "version": "sha256:...", "artifact": "## Spec\n...\n## Standards\n..."},
      {
        "name": "arch-review",
        "version": "sha256:...",
        "artifact": "第二意见",
        "role": "advisor",
        "trigger": "money",
        "outcome": "ok",
        "duration_ms": 1000
      }
    ]
  },
  "evidence_refs": ["evidence/diff.patch"],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}
```

评分器输出必须是单个 JSON 对象：

```json
{
  "criteria": [{"id": "high-finding", "score": 0.75, "reason": "..."}],
  "evidence_refs": ["evidence/diff.patch"],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}
```

每个 rubric 评分项只能是 `0`、`0.25`、`0.5`、`0.75` 或 `1`。程序校验评分项必须与 rubric 完全对应，再按权重计算总分并落到五档。评分器不能修改期望答案或 rubric。

报告记录真实审查结论、证据引用、模型信息、耗时、成本、当前 Skill 哈希和适配器日志。执行器或评分器启动失败记 `NOT_RUN`，缺少字段或非法分数记 `PARTIAL`，程序断言或语义评分不通过记失败；这些状态都不会计为质量通过。

每个运行和 Case 都带 `tayama-integrity.json`，用 SHA-256 记录输入、结论、回放和证据文件。回测执行 Case 前会校验清单；关键证据缺失或内容变化时，该运行记 `NOT_RUN`，不会用剩余文件继续评分。最近一次准入在准出 R1 中也会重新校验，证据不完整时 R1 和整体结果均为 `NOT_RUN`。回测报告同时保存 `source_run_ids`，供运行记录清理识别来源。

每次回测都会把完整报告写入不可变历史，再输出到标准输出或 `--output`。默认目录是用户配置目录下的 `TayamaAgent/history/gate`，可用 `--history-dir` 或 `TAYAMA_HISTORY_DIR` 覆盖。报告记录 `report_id`、`evaluated_at`、`git_commit`、`config_hash`，以及 Agent、规则、Skill、提示词、评分器和评分器提示词版本。配置哈希覆盖执行参数、超时、预算、运行环境、模型模式和数据身份，适配器参数只保存 SHA-256。`git_commit` 来自二进制构建元数据，未注入 VCS 信息时写 `unrecorded`。

运行 `tayama-gate history --case <Case名>` 可以按时间查看该 Case 的多次结果。每条结果包含版本和模型信息，并标出 `model_changed`、`agent_changed`、`grader_changed`。相邻结果还给出平均分、成功率、延迟和分币种成本差值，历史文件以独占方式创建，重复保存同一报告会复用原文件。

真实模式每个 Case 默认重复运行三次，`--repeats` 可以覆盖。报告按 Case 输出成功率、最佳分、最差分、平均分、标准差和分差，并分别记录状态正确率、HIGH 目标命中率、误报、漏报、关键证据使用率、延迟和成本。`missed_existing_high` 记录模型遗漏的系统 HIGH，`irrelevant_evidence_refs` 记录审查请求之外的模型引用；HIGH 规则和修复建议由独立 rubric 评分器复核，分数理由与 `grader_evidence_refs` 一并保留。部分得分或程序断言与语义评分冲突时标为 `review_required`；这些样本进入人工复核集，不能由评分器自行改期望。

`--budget-tokens <N>` 是候选真实回测的执行预算：平台在 Case（含主 Agent、平台 Harness、Advisor 和评分器）结束后按可信实测 Token 累计，超过后把当前运行记为 `BUDGET_EXCEEDED` 并中止剩余运行，报告记录 `budget_tokens`、`budget_enforcement=post_case` 和实测 Token。它不把未知美元成本变成 0；未知成本仍记录 `known=false` 并计入 `unmetered_runs`，`total_cost` 和基线成本差异保持为空，不能用于美元成本比较。显式 `--budget <USD>` 仍按美元结果累计并在未知成本、非 USD 或真正超限时失败，且不会被 Token 预算豁免。中止结果和 `NOT_RUN` 不计入平均质量分。`--max-runs` 限制本次运行次数，未运行项保留为 `NOT_RUN`。

只验证程序逻辑时使用显式 `--fixture-mode`，程序读取 Case 中的固定 `review.json` 和 `grade.json`。比较已有模型产物时使用 `--model-outputs <目录>`，它只执行离线计分，报告中 `quality_eligible=false`，不能作为真实 Agent 回测结果。两种非真模式默认只运行一次。

`review-queue` 汇总历史报告中仍标记为 `review_required` 的样本，并显示已有审结状态。人工复核后用 `review-resolve` 记录结论和理由。`keep-expectation` 表示保留当前期望，`update-case` 表示需要人工修正 Case 后再回测，`fix-grader` 表示需要修正评分器后再回测。审结只关闭对应报告的复核项，不会自动修改期望、改变历史状态或绕过发布门槛。

## 发布与回退

修复后先运行包含原 Case 的完整真实回归集。`publish` 只接受 `mode=real`、`quality_eligible=true` 且所有重复运行严格通过的报告。候选和基线必须位于 `TAYAMA_HISTORY_DIR`（或默认历史目录）内、带有同名 `.sha256` 封存文件；复制到别处或手写的 JSON 不能发布。没有显式提供 `--baseline` 时，程序自动使用当前默认版本的回测报告做比较。存在新增失败、移除 Case、Case 成功率下降或平均分下降时拒绝发布。

发布记录保存修复前后完整报告、逐 Case 差异、Agent 版本、规则版本、Skill 内容与哈希、评分器版本和当前二进制快照。默认发布目录在用户配置目录的 `TayamaAgent/releases/gate`，可用 `--release-dir` 或 `TAYAMA_RELEASE_DIR` 覆盖。

`rollback` 默认回到上一版，也可用 `--to <版本>` 指定。程序会恢复该版本的二进制、Skill、报告和评分器记录，并输出 `active_binary`、`active_launcher` 与 `active_skill`。安装脚本提供的稳定命令会优先调用 `active_launcher`，让普通入口跟随发布和回退切换版本。直接运行 `active_binary` 时会使用同目录 `skills/gate-agent/SKILL.md`。

`prune` 默认只预演，确定列表后加 `--apply` 才会删除旧的门禁运行记录。`--keep` 保留最近数量，`--max-age-days` 删除超龄记录，`--max-size-mb` 在总量超限时从最旧记录开始清理。最近一次 admission、存在 `feedback.json`、被后续运行引用、被 Case 的 `origin.json`、回测历史的 `source_run_ids` 或发布记录引用的运行始终受保护；输入损坏的运行也会保留。重复传入 `--cases-dir` 可扫描多个 Case 目录，历史目录和发布目录默认使用当前 Agent 的用户目录。

## 目录

门禁是独立 Go 模块，不导入 `diagnose-agent`。共享契约、运行、评测和发布从同级 `platform` 模块导入：

```text
gate-agent/
  main.go            唯一命令行入口
  gates/             增量、检查、审查、聚合和准出
  internal/testutil/ 测试辅助
  skills/gate-agent/ 门禁 Skill 与模型审查指引
  cases/            固定 Case
  templates/        业务仓接入模板
```

## 已知限制

- 不会自动 `git fetch`，落后提交数和 `sync-branch` 都以本地已有的引用为准。
- 隔离副本只保护业务仓文件，不等同于容器或虚拟机级沙箱；注册表命令仍可访问网络和本机外部资源。
- 回放包当前只接受普通文件，包含符号链接的变更会按 `NOT_RUN` 拒绝执行。
- 签字只记录名字，不验证身份。
- 真实回测依赖配置的宿主执行器；未配置或执行器不可用时只返回 `NOT_RUN`。
- 门禁命令仍在临时副本中准备和执行，真实审查模型读取的也是该副本。
- 凭据检测按文本模式工作。门禁对回放包中的基线归档、diff、改动文件、注册表和输入采用拒绝策略，可能阻断包含示例密码或测试密钥的仓库；调整检测规则前不得直接修改已生成的证据。
