# 研发 Agent 设计说明

日期：2026-12-24  
前置文档：[研发 Agent 体系调研](../research/2026-12-24-rd-agent-research.md)  
状态：核心执行器和最小链路已实现。原始调研的完整验收项和未完成项见 [实施清单](2026-12-24-implementation-backlog.md)。

## 1. 已确认决策

| 项 | 决定 |
|---|---|
| 宿主 | 通用 Agent Skill；Codex、Cursor 和其他 Runner 均可作为可选执行器 |
| 第一期核心 Agent | 2 个：诊断、门禁 |
| 知识库 | 第一期不实现完整 `knowledge/`，也不做知识 Agent |
| 业务仓入口 | 只保留一份短 `AGENTS.md`，写清如何触发诊断和门禁 |
| 仓库边界 | 诊断、门禁各为独立 Go 模块和可执行文件；业务事实留在业务仓 |
| 编码 | 继续使用当前 Agent 编码会话，平台不绑定某个供应商 |
| 编排 | 固定流水线，由程序和 Skill 步骤驱动 |
| 门禁基线 | 当前业务仓默认分支 |
| 诊断范围 | 本地失败：失败命令、测试输出、日志、最近 diff |
| 运行记录 | 业务仓本地 `runs/` |
| 实现语言 | Go 1.24+，分别编译为诊断与门禁两个可执行文件，运行时不要求安装 Python 或 JVM |
| 写回策略 | 诊断改代码先出 patch，人确认后执行 |
| 门禁权限 | 只读 |

第一期不做：完整知识库、知识 Agent、Langfuse、CI 自动触发、会话云归档、独立评测 Agent、独立 Advisor Agent、自动发布。

知识库的含义：给 Agent 看的项目说明书，包括模块边界、流程、配置和已确认结论。它有用，但当前样例仓还小，先把诊断和门禁跑稳。

## 2. 目标与非目标

### 2.1 目标

1. 一次本地失败能被诊断 Agent 还原成带证据的根因、建议和复验命令。
2. 一次相对默认分支的增量能被门禁 Agent 给出可复跑结论。
3. 用户反馈“不准”时，能按 `run_id` 回到当时的输入、证据和步骤。
4. 修完 Agent 或规则后，能用固定证据回测，比较前后差异。
5. 每次执行都留下结果卡，人能直接知道下一步做什么。

### 2.2 非目标

1. 替代编码会话写业务代码。
2. 自动合并、自动发布、自动改生产配置。
3. 在没有红绿信号时给出确定性根因。
4. 第一期建设完整知识库或知识回写。
5. 把每个 Gate 做成独立 Agent。

### 2.3 成功标准

- 干净增量跑门禁，得到 `PASS`，结果卡含基线、diff 统计、实际启动的 Gate。
- 含 HIGH 语义错误的增量跑门禁，得到 `BLOCKED`，finding 含文件、行号、修改前后片段。
- 可复现的本地失败，诊断结果能指向原命令复验。
- 工具没跑成时，状态是 `NOT_RUN` 或 `PARTIAL`，不得写成 `PASS` 或 `BLOCKED`。
- 同一 `run_id` 能还原输入、证据、规则候选和最终结论。
- 固定 Case 回测后，能看出上次问题是否消失、是否引入新问题。

## 3. 仓库边界

第一期全部放在 `TayamaAgent/` 下。诊断与门禁是两个独立 Agent 模块，共享能力由单独的 `platform` 模块提供：

```text
TayamaAgent/
  go.work              协调三个本地 Go 模块
  diagnose-agent/       诊断模块、命令行、Skill、Case
  gate-agent/           门禁模块、命令行、Skill、Case、模板
  platform/             共享契约、运行、评测和发布模块
  docs/                 调研、设计；docs/archive/ 存放后置知识 Agent 草稿
```

- 诊断、门禁和平台各自保留 `go.mod`。平台只保留一份源码，两个 Agent 通过模块依赖引用，不再复制协议。
- `platform/contracts` 保存纯契约，`platform/runtime` 保存运行与证据，`platform/evaluation` 保存回测与评分，`platform/release` 保存发布与回退，`platform/workflow` 保存固定状态机并暴露 `tayama-workflow` 命令。
- 不建独立的 `demo-app`。样例业务仓放在各 Agent 的 `cases/`，测试时生成临时 git 仓。

| 位置 | 放什么 | 不放什么 |
|---|---|---|
| `diagnose-agent` | 诊断模块、命令行、Skill 与诊断评测 | 业务知识正文 |
| `gate-agent` | 门禁模块、命令行、Skill、模板与门禁评测 | 业务仓自己的 lint/test 命令 |
| `platform` | 两个 Agent 共用的契约、运行、评测、发布和程序编排能力 | 诊断或门禁领域规则 |
| 业务仓 | 代码、测试、`AGENTS.md`、`gates/registry.yml`、`runs/` | Agent 实现 |

协作方式：

1. 诊断与门禁不互相导入代码，只通过业务仓 `runs/` 和共享协议格式协作。
2. lint、test 命令写在业务仓 `gates/registry.yml`。
3. 换宿主或换业务仓时，结论格式保持不变。
4. 业务仓由 `--repo-root` 或 `AGENT_REPO_ROOT` 指定，默认取当前目录。

## 4. 系统上下文

```text
人
 ├─ 提出任务 / 确认 patch / 签字放行
 │
 ├─ 编码会话
 │    读业务仓 AGENTS.md
 │    改业务代码和测试
 │
 ├─ 诊断 Agent
 │    只在失败时启动
 │    输出根因与建议，不直接改代码
 │
 └─ 门禁 Agent
      admission：审增量
      release：核证据
```

| 生产者 | 产物 | 消费者 |
|---|---|---|
| 编码会话 | 工作区 diff、测试结果 | 诊断、门禁 |
| 诊断 Agent | `runs/<id>/result.json` | 编码会话、门禁准出 |
| 门禁 Agent | `runs/<id>/result.json` | 人、编码会话、准出 |

## 5. 共享运行契约

契约由 `platform/contracts` 保存一份，两个 Agent 引用同一模块。协议版本由 `ProtocolVersion` 常量定义并记入每次运行。读取历史运行时版本不一致，则不使用该记录：准出为 `NOT_RUN`，复跑比较写入 `warnings`。

### 5.1 run_id

格式：`YYYYMMDD-HHMMSS-<agent>-<seq>`  
示例：`20261224-111200-gate-01`

复跑必须生成新 `run_id`，并在输入里写 `prev_run_id`。

### 5.2 目录

每次执行在业务仓创建：

```text
runs/<run_id>/
  input.json
  evidence/
  result.json
  card.md
  trace.jsonl
  patch.diff          # 仅诊断建议时出现
  feedback.json       # 仅用户反馈后出现
```

### 5.3 Trace

`trace.jsonl` 每行一个步骤，至少包含：

```json
{
  "ts": "2026-12-24T11:12:00+08:00",
  "step": "collect_failure",
  "status": "ok",
  "tool": "pytest",
  "input_ref": "input.json",
  "output_ref": "evidence/command.log",
  "detail": "exit=1"
}
```

新写入的行还带 `prev_sha256` 和 `hash`。`prev_sha256` 是此前全部原始字节的 SHA-256，`hash` 覆盖前序摘要和当前行。读取时允许旧 Trace 的未摘要前缀，但摘要链开始后不再接受无摘要行；完成运行后，Trace 也进入完整性清单。

必须能区分四类问题：

1. 证据没采到
2. 工具失败
3. 规则候选偏差
4. 模型没有使用已有证据

规则命中只记为候选，不直接写成最终结论。

### 5.4 公共输入字段

```json
{
  "run_id": "20261224-111200-gate-01",
  "prev_run_id": null,
  "agent": "gate",
  "mode": "admission",
  "repo_root": "D:/path/to/business-repo",
  "trigger": "user",
  "baseline": "main",
  "protocol_version": "0.1.0"
}
```

`agent` 第一期取值：`diagnose` | `gate`。共享平台知识操作使用 `knowledge` 运行类型，不注册为第三个 Agent。

### 5.5 公共结果字段

```json
{
  "run_id": "20261224-111200-gate-01",
  "agent": "gate",
  "status": "PASS",
  "started_at": "2026-12-24T11:12:00+08:00",
  "ended_at": "2026-12-24T11:12:40+08:00",
  "evidence_refs": ["evidence/diff.patch"],
  "warnings": [],
  "human_action": null,
  "protocol_version": "0.1.0"
}
```

### 5.6 状态判定

| 状态 | 含义 |
|---|---|
| `PASS` | 本职工作完成，且达到通过条件 |
| `BLOCKED` | 检查已跑完，并发现必须处理的问题 |
| `SKIPPED` | 本次明确不适用 |
| `NOT_RUN` | 前置失败、超时或工具没跑成，没有形成有效结论 |
| `PARTIAL` | 部分步骤完成，结论不完整 |
| `NEEDS_HUMAN` | 已给出建议或 patch，等待确认 |

判定纪律：

1. 工具没跑成，记 `NOT_RUN`。
2. 检查跑完且规则判定失败，才记 `BLOCKED`。
3. `SKIPPED`、`NOT_RUN`、`PARTIAL` 不得写成 `PASS`。
4. 工具失败不得写成 `BLOCKED`。
5. 先写 `input.json` 和 `evidence/`，再调用模型。
6. 结论必须引用 `evidence_refs`。

优先级：`NOT_RUN` > `PARTIAL` > `BLOCKED` > `NEEDS_HUMAN` > `PASS`。

### 5.7 默认分支解析

按以下顺序取基线，取到即停：

1. 用户显式传入的 `baseline`
2. `git rev-parse --abbrev-ref origin/HEAD` 去掉 `origin/` 前缀
3. 本地存在的 `main`
4. 本地存在的 `master`

四步都失败，门禁记 `NOT_RUN`，原因写“无法解析默认分支”。

### 5.8 反馈

用户认为结果不准时，必须提交：

```json
{
  "run_id": "20261224-111500-diagnose-01",
  "comment": "根因不对，实际是配置没生效",
  "expected": "指出配置文件未加载"
}
```

反馈写入该次运行的 `feedback.json`。处理顺序固定：

1. 用 `run_id` 找回输入和证据
2. 按 Trace 判断错在采集、工具、规则还是模型
3. 修复对应 Skill、规则或采集逻辑
4. 把该现场固化为回测 Case
5. 回测通过后再继续使用新版本

## 6. 编排流水线

固定顺序由共享平台的 `tayama-workflow` 状态机执行。程序只选择下一阶段和校验输入，编码、诊断与门禁由对应会话或 Agent 完成：

```text
1. coding：编码会话读取业务仓 AGENTS.md 后实现，记录成功或失败及输出
2. coding failed → diagnosis：诊断 Agent 采集和分析；NOT_RUN / PARTIAL 停在原阶段
3. diagnosis NEEDS_HUMAN → patch-confirmation：人确认 patch；拒绝进入修复，应用后进入准入
4. admission：门禁 Agent 审核；PASS 进入准出，BLOCKED 保存失败 run 后进入修复；`sync_branch` 等待用户同步并重新准入
5. fix：修复成功后进入 admission；对于失败准入后的修复则进入 rerun
6. rerun：新准入 run 必须携带上一失败 run_id；PASS 进入准出，再次 BLOCKED 回到修复
7. release：缺少签字进入 signoff；阻断进入修复，未运行或部分结果停留重试
8. signoff：记录签字人，再用该签字重跑 release；通过后工作流完成
```

每一步在 `state.json` 中保存 `run_id` 和输出引用，Agent 运行通过 `TAYAMA_WORKFLOW_ID` 绑定到工作流。结果完成或同一运行更新后，Agent 在释放运行锁之后自动关联工作流，`attach` 仅用于自动关联失败后的补关联。状态位于业务仓 `runs/workflows/<workflow_id>/`，开发会话中断后在新会话执行 `tayama-workflow resume --workflow <workflow_id>` 即可恢复。程序不调用模型，也不把路由决策交给 Master Agent。

触发约定：

| 用户说法 | 启动 |
|---|---|
| 诊断这次失败 / 这个命令报错 | 诊断 Agent |
| 跑门禁 / 审这次改动 / 能不能提测 | 门禁 Agent `admission` |
| 能不能放行 / 准出检查 | 门禁 Agent `release` |
| 这个结果不准 | 按 `run_id` 走反馈流程 |

业务仓 `AGENTS.md` 第一期只放：

- 如何触发诊断和门禁
- 两个 Agent 的路径
- 门禁未通过时先修复再复跑
- 写回必须等人确认

## 7. 诊断 Agent

仓库：`diagnose-agent`  
Skill：`diagnose-agent/skills/diagnose-agent/SKILL.md`（中性源码位置；安装后位于 `TAYAMA_SKILL_HOME/skills/diagnose-agent/SKILL.md`）
作用对象：当前业务仓

### 7.1 职责

在已有失败信号上收集证据，给出根因、修改建议和复验命令。没有失败信号时停止。

### 7.2 仓内分层

```text
diagnose-agent/
  main.go                  # tayama-diagnose 命令入口
  diagnosis/
    pipeline.go            # 采集、候选、复核、补丁决定
    collect.go             # 命令输出、日志、源码、diff
    rules.go               # 确定性校验，只产候选
  skills/diagnose-agent/
    SKILL.md
    analysis.md            # 复核指引
  cases/                   # 固定现场
```

门禁是另一个独立模块：`gate-agent/main.go` 提供 `tayama-gate admission / review / release / feedback / case / backtest / prune`，核心在 `gates/`，业务仓接入模板在 `templates/`。共享契约、运行、评测和发布从 `platform/` 导入。

分工固定：脚本采集，规则出候选，模型复核。规则命中不等于最终诊断。

### 7.3 输入

必填：`symptom`，以及 `command` 或 `log_paths` 至少一项。

### 7.4 流程

```text
校验输入
  → 建立反馈循环
  → 采集证据
  → 规则生成候选原因
  → 模型复核
  → 写出 result.json 与 card.md
  → 若有修改建议，写出 patch.diff，状态 NEEDS_HUMAN
```

步骤细则：

1. 优先重跑用户给出的失败命令，保存完整输出。命令无法重跑时，使用日志快照。两者都没有，状态 `NOT_RUN`。
2. 保存命令输出、相关源码片段、最近 diff、配置文件。单文件超过 2000 行时截取失败点前后各 80 行。
3. 规则根据退出码、常见错误、缺失文件、失败断言生成候选。
4. 模型只允许确认、修正或否定候选。新结论必须引用已采集证据。
5. 证据不足时，根因写“待验证”，状态 `PARTIAL`。
6. 需要改仓库时只写 `patch.diff`。确认前工作区保持不变。确认后用原命令复验。

### 7.5 输出

结果至少包含：`feedback_loop`、`candidates`、`root_cause`、`suggestion.verify_command`、`evidence_refs`。

`confidence` 取值：`confirmed` | `likely` | `unverified`。  
`unverified` 时总状态必须是 `PARTIAL`。

### 7.6 结果卡

```text
状态：
现象：
已采集证据：
候选原因：
确认根因：
建议修改：
复验命令：
未覆盖风险：
run_id：
```

### 7.7 权限

| 动作 | 允许 |
|---|---|
| 读业务仓、读日志、重跑用户给出的失败命令 | 是 |
| 运行新的有副作用命令 | 先确认 |
| 直接改业务代码或配置 | 否，只出 patch |
| 在未复现且无日志时下确定根因 | 否 |

### 7.8 验收

1. 给定可复现失败命令，结果含 `reproduced: true`、证据文件和 `verify_command`。
2. 不给命令也不给日志，结果为 `NOT_RUN`。
3. 命令无法复现且日志不足，根因为 `unverified`，状态为 `PARTIAL`。
4. 未确认前，工作区业务文件保持不变。
5. Trace 能看出候选来自哪条规则、模型确认了哪条证据。

## 8. 门禁 Agent

仓库：`gate-agent`  
Skill：`gate-agent/skills/gate-agent/SKILL.md`（中性源码位置；安装后位于 `TAYAMA_SKILL_HOME/skills/gate-agent/SKILL.md`）
注册表：业务仓 `gates/registry.yml`

### 8.1 职责

对一次变更给出准入或准出结论。只读业务仓，不改代码。

### 8.2 模式

| mode | 回答的问题 | 主要证据 |
|---|---|---|
| `admission` | 这次增量有没有必须拦住的风险 | diff、lint、审查、单测 |
| `release` | 这个任务有没有放行证据 | 测试执行记录、未关闭 HIGH、人工确认 |

### 8.3 先定义阻断，再写提示词

HIGH 只用于这些情况：

- 校验缺失或校验被绕过
- 边界值、空值处理错误
- 事务、并发、幂等被破坏
- 契约、枚举、单位、百分比等语义与配置不一致
- 金额或关键状态计算错误
- 异常被吞掉，导致错误结果继续向下走
- 测试失败，或关键路径没有可复验结果

风格、命名、注释问题默认不超过 `MEDIUM`。  
代码能编译、能跑通，但行为与配置或产品语义相反，仍可判 HIGH。

历史问题可以提示，不计入本次 `BLOCKED`。门禁只对本次增量负责。

### 8.4 注册表

业务仓注册表声明本仓命令和本次要跑的 Gate：

```yaml
baseline: default_branch
branch_policy: prompt
timeouts:
  gate_seconds: 300
  run_seconds: 600
commands:
  lint: "python -m ruff check ."
  test: "python -m pytest"
gates:
  - id: scope
    modes: [admission]
    runner: script
    required: true
  - id: lint
    modes: [admission]
    runner: script
    required: true
  - id: review
    modes: [admission]
    runner: skill
    required: true
  - id: unit-test
    modes: [admission, release]
    runner: script
    required: true
  - id: human-signoff
    modes: [release]
    runner: human
    required: true
```

匹配规则：

1. 只启动当前 `mode` 下列出的 Gate。
2. 未列入本次的 Gate 不启动，也不写“未检查”。
3. 准入从解析后的基线提交读取可信注册表；未显式指定时固定该完整提交，显式 `--registry-ref` 必须位于基线历史中。可信注册表缺失、超限、不是普通文件或无法解析时 `NOT_RUN`。
4. 每个 Gate 只写自己的 `evidence/gates/<id>.json`。
5. 文档-only 变更仍跑 `scope` 和 `review`；`lint` 与 `unit-test` 可记该 Gate 自身 `SKIPPED`，并写明原因。
6. 纯测试变更必须跑 `unit-test` 和 `review`。
7. 脚本 Gate 各自恢复隔离副本并发执行，只写自己的结果文件；聚合按注册表顺序进行。
8. 单测 Gate 先检查改动源码与测试文件的对应关系；无法确定对应测试时记 `PARTIAL`。
9. 脚本命令必须通过隔离执行器：Windows 使用每次运行独立的无网络 AppContainer、白名单环境和 Job Object，工具目录通过固定只读 capability 授权。Linux 使用 `bwrap --unshare-all` 和按需只读绑定。macOS 尚未提供受支持的隔离执行器，不生成正式发布包。隔离器不可用时记 `NOT_RUN`，不退回宿主执行。

候选工作区注册表必须能解析且与可信基线语义一致；删除 Gate、修改命令、超时或策略会以内部 `registry` Gate `BLOCKED`，且不会运行业务脚本。仅改注释、空白和换行可以通过。策略升级先由维护者写入受保护基线，首次接入不提供普通 PR 自授权 bootstrap。准入证据保存可信原始字节与提交元数据，准出校验并复用该回放策略。

第一期不做历史风险 Gate 和线上问题知识库 Gate。等业务仓积累缺陷记录后，再按注册表加回。

### 8.5 准入流程

```text
识别仓库、分支、默认基线、触发人
  → 检查分支是否落后默认分支
  → 计算增量 diff
  → 无增量则 SKIPPED
  → 按注册表启动 Gate
  → 各 Gate 在超时内写结果
  → 聚合 findings
  → 有 HIGH 则 BLOCKED，否则 PASS
```

基线处理：

1. 用 `merge-base` 计算分支独有改动。
2. 若当前分支落后默认分支，结果中记录落后提交数，并按 `branch_policy` 处理。
3. `prompt` 写 warning 后继续，`block` 记 `BLOCKED`，`sync` 记 `NEEDS_HUMAN`；后两者给出 `human_action=sync_branch`。
4. 无法计算 merge-base 时，整次 `NOT_RUN`。

增量范围：

- 已提交：`merge-base` 到 `HEAD`
- 未提交：工作区相对 `HEAD` 的 diff
- 两段合并审查，并分别统计

超时：单 Gate 300 秒，整次 600 秒。脚本 Gate 并发执行，每个 Gate 有独立计时，整次 deadline 到期的 Gate 记 `NOT_RUN`。

用户确认同步后运行 `tayama-gate sync-branch --strategy merge|rebase`。命令要求工作区干净，失败时中止合并或变基并恢复同步前状态。

### 8.6 Gate 结果

每个 finding 必须包含：

```json
{
  "id": "review-1",
  "severity": "HIGH",
  "file": "src/price.py",
  "line": 42,
  "summary": "percent=100 按整数 100 参与计算",
  "evidence": "配置语义是百分比，计算未除以 100",
  "before": "return amount * percent",
  "after": "return amount * percent / 100",
  "suggestion": "按百分比换算后再计算",
  "verify": "补充 percent=100 的单测并复跑门禁",
  "scope": "incremental"
}
```

`scope` 取值：`incremental` | `historical`。只有 `incremental` 的 HIGH 进入本次 `BLOCKED`。

Gate `status`：`PASS` | `BLOCKED` | `SKIPPED` | `NOT_RUN` | `PARTIAL`。

lint 或测试命令本身启动失败、超时、找不到命令：该 Gate `NOT_RUN`。  
命令跑完且检查失败：该 Gate `BLOCKED`。

### 8.7 聚合规则

1. 任一 required Gate 为 `NOT_RUN`，总状态 `NOT_RUN`。
2. 任一 required Gate 为 `PARTIAL`，且没有更高优先级失败时，总状态 `PARTIAL`。
3. 全部 required Gate 完成，且存在本次增量 HIGH，总状态 `BLOCKED`。
4. 全部 required Gate 完成，且无本次增量 HIGH，总状态 `PASS`。
5. 同一文件、同一根因、多个 Gate 命中，合并为一条 finding，证据保留多方来源。
6. 总状态为 `PASS` 时，仍输出 MEDIUM / LOW 和 historical 提示。

### 8.8 准出检查项

| 编号 | 检查项 | 通过条件 | 缺失时 |
|---|---|---|---|
| R1 | 最近一次 admission | 状态为 `PASS` | `BLOCKED` |
| R2 | 单测 Gate | 已执行且通过 | 未执行=`NOT_RUN`，失败=`BLOCKED` |
| R3 | 未关闭的本次 HIGH | 数量为 0 | `BLOCKED` |
| R4 | 人工签字 | `human_signoff=true` | `NEEDS_HUMAN` |

准出只核对证据是否存在、是否通过，不做代码语义推理。第一期不做覆盖率平台和协同卡口。

### 8.9 复跑比较

带 `prev_run_id` 复跑时，结果必须增加：

```json
{
  "compare": {
    "prev_run_id": "20261224-111200-gate-01",
    "closed_high": ["review-1"],
    "remaining_high": [],
    "new_high": []
  }
}
```

上次 HIGH 未归零，不得把本次写成“已修复完成”。

### 8.10 结果卡

```text
状态：
原因：
必须处理的 HIGH：
  文件 / 行号 / 修改前 / 修改后 / 验证
关注项：
未执行项：
基线与落后情况：
复跑方式：
与上次比较：
run_id：
```

### 8.11 权限

全程只读。发现需要修改时，`human_action` 为 `fix_and_rerun`。

### 8.12 验收

1. 无增量时，admission 为 `SKIPPED`。
2. 干净增量且测试通过，admission 为 `PASS`。
3. 含 HIGH 语义错误的增量，admission 为 `BLOCKED`，finding 含文件、行号、前后片段。
4. lint 命令找不到或超时，该 Gate 为 `NOT_RUN`，总状态不得为 `PASS` 或 `BLOCKED`。
5. lint 命令跑完并报错，该 Gate 为 `BLOCKED`。
6. 注册表损坏，整次 `NOT_RUN`。
7. 主干已有问题只出现在 historical 提示，不导致本次 `BLOCKED`。
8. 复跑后能看到 `closed_high` / `remaining_high` / `new_high`。
9. release 在缺少人工签字时为 `NEEDS_HUMAN`。

### 8.13 实现时补充的规则

1. **准入分两段。** `tayama-gate admission` 跑完脚本 Gate 后状态为 `PARTIAL`；`tayama-gate review` 校验模型结论后才给最终状态。
2. **审查结论要过校验。** `before` 必须能在文件或 diff 中找到；本次改动行上的问题不能标成 `historical`；上次的审查 HIGH 必须逐条说明已关闭或仍存在。不满足则为 `PARTIAL`。
3. **lint 按改动行区分。** 落在改动行上的报错阻断，其余记为 `historical`。输出解析不出位置时，按本次问题处理。
4. **单测失败一律阻断。** 不区分失败是否在基线上已存在。
5. **工具没装算 `NOT_RUN`。** 例如 `python -m ruff` 报 `No module named ruff`，虽然退出码是 1，也不算检查失败。没有收集到任何测试同样算 `NOT_RUN`。
6. **结论绑定代码内容。** 准入后代码有变化，审查提交会被拒绝，准出 R1 为 `BLOCKED`。只提交、不改内容不受影响。
7. **基线优先用远端跟踪引用。** 默认分支取 `origin/<分支>`，没有时用本地分支；不会自动 `git fetch`。

## 9. 知识库：第一期后置

第一期不建 `knowledge/`，不实现知识 Agent，准出也不检查知识同步。

后续迁移状态：基线、代码同步、对话回写候选、人工确认应用和健康检查已迁入共享 `platform/knowledge`，通过现有 `tayama-workflow knowledge` 使用。知识操作已接入统一运行目录、完整性清单和清理引用保护。`apply` 同时核对候选 patch、内容摘要和带 `run_id` 的来源运行；独立手工候选必须不携带来源 `run_id`。独立知识 Agent 不进入当前路线。准出知识同步策略已实现为可选 R6：注册表设置 `knowledge_policy: block` 后，按 `sync` 记录的源码指纹核对完整同步、匹配的 `apply` 和当前知识内容；默认 `off`，写回仍只由用户审核后执行 `apply`。

保留的最小入口只有业务仓 `AGENTS.md`。它负责路由，不承担模块说明书职责。

后续恢复知识库时，再补这些原文要求：

1. `AGENTS.md` → 模块文档 → 任务说明 → 源码注释，渐进加载。
2. 代码变更时按映射找到可能过期的文档，并附上 diff 证据。
3. 对话提炼和复核使用同一份快照。
4. 写回前只出 patch，人确认后入库。
5. 写回后做重复、冲突、失效链接检查。

在那之前，诊断和门禁直接读取业务代码、测试和本次证据。

## 10. 结果卡与失败处理

两个 Agent 结束时都写 `card.md`，先给总状态，再给证据和下一步。

| 情况 | 处理 |
|---|---|
| 历史运行的协议版本不一致 | 不使用该记录，见 5 节 |
| 默认分支无法解析 | `NOT_RUN` |
| 采集脚本失败 | `NOT_RUN`，保留 stderr |
| 单个 Gate 超时或命令无法启动 | 该 Gate `NOT_RUN` |
| 检查命令跑完并失败 | 该 Gate `BLOCKED` |
| 模型输出缺字段 | `PARTIAL`，要求补全 |
| 用户拒绝 patch | 保持原状态，记录 `human_action: rejected` |
| 复跑时上次证据缺失 | 重新采集，不复用过期结论 |
| 用户反馈不准 | 写入 `feedback.json`，进入回测 Case |

## 11. 评测与回测

第一期用脚本评测，不单独做评测 Agent。语义五档评分可以后做，但固定现场必须先有。

回测执行边界由共享平台收口。`platform/evaluation` 负责模式选择、重复次数、预算中止、Runner 与 Skill 哈希、报告初始化和基线比较。诊断与门禁模块保留各自的 Case 配置、证据准备和结论校验，通过 `BacktestSuite` 回调接入共享编排。回测运行策略只在平台维护一份，Agent 领域语义仍留在各自模块。

每个 Agent 至少 5 个真实 Case，来源必须是真实失败或真实增量。合成样例只用于程序测试，不计入真实 Case 数量。

每个 Case 固定：

- 输入
- 证据快照
- 允许状态
- 期望必须出现的关键结论
- 来源记录与运行预算

回测纪律：

1. 改 Agent 或规则时，固定 Case、证据、模型。
2. 比较的是状态和关键结论，不要求措辞一致。
3. 执行成功只表示跑完，不表示结论正确。
4. 结果波动大的 Case 要重复跑，不取单次最好结果。

持久记录：

- 回测历史报告旁有 `.sha256` 封存标记；历史查询跳过损坏项并返回问题清单。
- 发布候选和基线必须来自对应 Agent 的历史目录并通过封存校验，发布版本保存原件和完整性清单。
- 活动版本切换先构建完整暂存目录，再写事务标记。回退前重新校验版本文件和摘要；中断事务在下次操作前恢复。

程序断言：

- `result.json` 和 `card.md` 存在
- 状态属于允许集合
- `BLOCKED` 的 HIGH 含文件、行号、前后片段
- 工具失败没有被写成 `BLOCKED` 或 `PASS`
- 诊断在确认前没有改仓库
- 复跑结果含与上次的比较

## 12. 实现进度

本节记录最小功能的落地情况，不代表完整验收。真实未完成项和完成判据以 [实施清单](2026-12-24-implementation-backlog.md) 为准。

| 步骤 | 状态 |
|---|---|
| 共享契约：状态、目录、schema | 已完成 |
| Go 核心迁移：诊断与门禁两个独立模块、可执行文件和共享平台模块 | 已完成 |
| 门禁：scope、lint、review、unit-test、聚合、结果卡、复跑比较、准出 | 已完成 |
| 诊断：采集、规则候选、复核、结果卡、补丁确认、复验 | 已完成 |
| 自动测试，覆盖 7.8 和 8.12 的验收项 | 已完成 |
| 每个 Agent 至少 5 个来自真实失败或真实增量的 Case | 已完成：要求的五类场景均有真实 Case，并由覆盖校验与回测执行 |
| 接入真实业务仓试跑 | 已完成：在 OfferForge 克隆上验证诊断、干净准入、HIGH 阻断和准出 |
| 两个 Agent 二进制、两份 Skill 与平台编排命令的打包和安装 | 已完成 |
| 固定任务程序编排、输出引用和新会话恢复 | 已完成：共享 `platform/workflow` 与 `tayama-workflow` |
| 反馈生成 Case 草稿、回测报告和前后差异 | 已完成 |
| 模型输出回测入口 | 已完成：通过 `--model-outputs` 比较外部模型产物 |
| 日志凭据脱敏与运行记录清理 | 已完成：日志写入前脱敏，`prune` 默认预演 |
| 可选集中 Trace 导出 | 已完成：标准 OTLP/HTTP JSON，默认关闭，导出失败不影响本地结论 |
| 知识库 | 共享平台迁移和统一运行生命周期已完成；当前不拆独立知识 Agent |
| 会话归档与对话洞察 | 已完成：显式同意、人工信号、脱敏证据、只读报告、回测趋势和引用保护 |

## 13. 需求追溯

| 设计决定 | 来源 |
|---|---|
| 第一期只做诊断和门禁 | 本次确认：知识库暂缓 |
| 诊断与门禁各为独立 Go 模块，共享能力归入 platform 模块 | 架构收口：保留两个 Agent 边界，共享源码只维护一份 |
| 程序取证、模型复核 | 压测篇 |
| Trace 定位采集 / 工具 / 规则 / 模型 | 压测篇 |
| 固定证据回测 | 压测篇 |
| 先定义 HIGH，再写审查规则 | 评审篇 |
| 工具失败与检查失败分开 | 评审篇 |
| finding 含前后片段和复跑比较 | 评审篇 |
| 只审增量，历史问题不计入本次阻断 | 评审篇 |
| 知识库后置，仅保留 `AGENTS.md` | 本次确认 |
| 默认分支 / Cursor / 本地失败 / 本地 `runs/` | 此前默认值 |

## 14. 下一步

真实业务仓验证记录见 [OfferForge 试跑](../validation/2026-12-24-offerforge.md)。本机已完成 `tayama-workflow ci` 的平台无关入口、可恢复交接和退出码，也已完成可选知识同步准出 R6、标准 OTLP Trace 导出、会话归档与只读洞察、按需 Advisor Harness 契约和 GitHub Actions 复合 Action 适配层。下一阶段在真实 GitHub Runner 验证 Release 下载、Artifact 上传和 `bwrap`，补第二个业务仓的 Linux 执行记录，再设计最终 Agent 审查到 PR 必需检查的受保护回写；Advisor 的真实收益仍需高风险 Case 回测证明，见 [实施清单 P2](2026-12-24-implementation-backlog.md#p2双-agent-架构下的后续能力)。

调研稿与本文有出入时，以本文为准。
