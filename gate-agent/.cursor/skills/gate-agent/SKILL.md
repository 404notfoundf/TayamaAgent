---
name: gate-agent
description: Runs admission or release checks on the current business repository and writes a rerunnable gate result. Use when the user asks to run the gate, review the current diff, decide if a change can enter testing, or decide if a task can be released.
---

# 门禁 Agent

准入和准出只读业务仓，`tayama-gate` 是在 `gate-agent/` 构建的 Go 可执行文件，应已加入 `PATH`。下文 `<repo>` 指业务仓根目录。分支同步必须等用户明确确认后执行 `sync-branch`。

## 准入（跑门禁 / 能不能提测）

1. 运行 `tayama-gate admission --repo-root "<repo>"`。复跑时加 `--prev-run-id <上次 run_id>`。
2. 看结果中的 `human_action`：
   - `submit_review`：继续第 3 步。
   - `sync_branch`：当前分支落后；把差异和同步策略告诉用户，等用户明确确认后再执行 `tayama-gate sync-branch --repo-root "<repo>" --strategy merge|rebase`，随后重新准入。不得自行同步或改写分支。
   - `fix_setup_and_rerun`：工具或配置没跑成，把原因告诉用户并停止。
   - 状态为 `SKIPPED`：没有增量，直接告诉用户。
3. 读 `runs/<run_id>/evidence/review-request.json` 和 `diff.patch`，再读相关源码、配置和测试。如果业务仓存在 `knowledge/README.md`，按索引读取与本次改动相关的模块或专题页。源码、diff、配置和测试优先于说明文档；发现知识可能过期时在结论中说明，不要在门禁执行中直接改写知识。若 `harness_required` 包含 `expert-reviewer`，实际加载并执行该 Skill，分别完成 Spec 轴和 Standards 轴检查。业务仓没有 `.harness/changes/` 时，使用本次请求、diff、需求上下文、现有测试和 `AGENTS.md` 作为规格来源，不要复制整套 Harness 目录。
4. 把结论写到 `runs/<run_id>/evidence/review-draft.json`，其中 `harness_calls` 保存实际调用名称、版本和双轴产物，然后运行：
   `tayama-gate review --repo-root "<repo>" --run-id <run_id> --file <结论文件>`
5. 返回 `PARTIAL` 时，按原因补全后重新提交。不得为了通过校验而删掉真实问题。
6. 把 `card.md` 的内容告诉用户。

### 按需 Advisor

读取 `evidence/review-request.json` 中的 `advisor.allowed` 与 `advisor.triggers`。触发列表非空时，实际加载并执行适用且允许的 `arch-review` 或 `security-audit`，并在 `harness_calls` 追加一次独立第二意见。成功调用填写 `role=advisor`、命中的 `trigger`、`version`、`artifact`、`outcome=ok` 和实际 `duration_ms`；超时或失败分别填写 `timeout` 或 `failed`、实际 `duration_ms` 与脱敏后的 `error`。触发列表为空时不得调用 Advisor。Advisor 只影响人工判断，不得据此自动修改本次 findings 或门禁结论。

### HIGH 只用于

- 校验缺失或被绕过
- 边界值、空值处理错误
- 事务、并发、幂等被破坏
- 契约、枚举、单位、百分比与配置或产品语义不一致
- 金额或关键状态计算错误
- 异常被吞掉，错误结果继续向下走
- 关键路径没有可复验结果

风格、命名、注释最高为 `MEDIUM`。本次改动之前就有的问题标 `historical`，不阻断。

### 结论格式

```json
{
  "summary": "审查了哪些文件和行为",
  "findings": [
    {
      "severity": "HIGH",
      "file": "src/price.py",
      "line": 42,
      "summary": "percent=100 按整数 100 参与计算",
      "root_cause": "百分比未换算",
      "evidence": "config.yml 中 percent 的单位是百分比，计算时没有除以 100",
      "before": "return amount * percent",
      "after": "return amount * percent / 100",
      "suggestion": "换算后再计算",
      "verify": "补充 percent=100 的单测并复跑门禁",
      "scope": "incremental",
      "prev_id": null
    }
  ],
  "previous": [
    {"id": "review-1", "status": "closed", "evidence": "src/price.py:42 已除以 100"}
  ],
  "harness_calls": [
    {
      "name": "expert-reviewer",
      "version": "sha256:<实际 SKILL.md 哈希>",
      "artifact": "## Spec\n核对需求、契约和测试期望\n## Standards\n核对实现、边界、错误处理和可复验性"
    }
  ],
  "model": {
    "provider": "实际提供方，未知写 unrecorded",
    "name": "实际模型名称，未知写 unrecorded",
    "version": "实际模型版本，未知写 unrecorded",
    "parameters": {}
  }
}
```

- `before` 必须出现在指定文件行号处，或出现在同一文件的对应 diff hunk；`after` 必须给出不同的修改内容。`incremental` 的文件和行号必须同时落在本次 diff 的改动范围与 hunk 内。
- 没有问题时 `findings` 为空列表，仍要写 `summary`。
- 确认了 `tool_findings` 中的同一问题时，沿用它的 `root_cause`，脚本会合并。
- 不得漏掉 `tool_findings` 中可定位的 HIGH；遗漏项会写入 `review_quality.missed_existing_high` 和回测评测。
- `previous_high` 中来自 review 的每一条都要在 `previous` 里给出 `closed` 或 `remaining`。仍存在的，在 `findings` 中写上对应 `prev_id`。
- 模型信息按实际执行环境填写；无法取得时写 `unrecorded`，不得编造。

`harness_calls` 中的 `version` 填写实际 Harness `SKILL.md` 内容的 SHA-256，格式为 `sha256:<64 位小写十六进制>`。代码审查的 `expert-reviewer` 产物必须分别包含 `## Spec` 和 `## Standards` 标题；缺少任一轴会保持 `PARTIAL`。程序会脱敏后保存产物、引用和哈希，并写入 Trace。

`review-request.json` 的 `harness_required` 为空时可以不调用 Harness Skill；提交空列表 `[]` 或省略该字段都可以。

## 准出（能不能放行）

1. 运行 `tayama-gate release --repo-root "<repo>"`。启用了 `knowledge_policy: block` 时，结果还包含 R6 知识同步检查。
2. 若 R6 不是 `PASS`，读取 `runs/<run_id>/evidence/knowledge-policy.json`，把 `sync_run_id`、`affected_docs` 和阻断原因告诉用户。要求用户审核对应 `knowledge sync` 候选并明确执行 `tayama-workflow knowledge apply`；不得自行应用知识候选。应用后重新运行准出。
3. 若 R5 为 `PARTIAL`，实际加载并执行 `harness-quality`，核对本次命令、检查结果和人工签字状态，把产物写到 `release-draft.json`。产物必须包含 `## 真实检查` 和 `## 人工签字` 两节；它只能说明签字状态，不能替用户签字。
4. 运行 `tayama-gate release --repo-root "<repo>" --file <release-draft.json>`。
5. 状态为 `NEEDS_HUMAN` 时，把结果给用户看，询问是否签字。
6. 只有用户明确同意放行，才能加 `--signoff-by "<用户给出的名字>"` 和同一 `--file` 重跑。不得代签。

## 结果不准与反馈闭环

先按 `trace.jsonl` 和原结果判断错在证据、工具、规则还是模型，再记录人工期望：

`tayama-gate feedback --repo-root "<repo>" --run-id <run_id> --comment "..." --expected "..." --reason <分类> --expected-status <状态> [--expected-finding "HIGH|file|关键词"]`

`--reason` 必须是 `evidence_missing`、`tool_failure`、`rule_error`、`model_evidence_unused` 或 `model_conclusion_wrong`，`--expected-status` 必须是协议状态。反馈会保存人工期望、可选的目标 finding、原 Trace、Agent 版本、规则版本、Skill 哈希、模型信息和原证据引用。

运行下面的命令从原运行的回放包和 Trace 生成完整 Case，不需要手工重建 `base/`、`change/` 或 `case.yml`：

`tayama-gate case --repo-root "<repo>" --run-id <run_id> --output <Case目录> --name <名称>`

检查生成的 `case.yml` 确实反映人工期望，再运行真实 Agent 回测：

`tayama-gate backtest --cases-dir <Case目录> --runner <Agent执行器> --runner-arg <参数> [--grader <评分器>] --output <当前报告.json> [--baseline <旧报告.json>] [--history-dir <目录>]`

回测必须由真实执行器重新运行模型和当前 Skill，再按 Case 中人工确认的期望答案和 rubric 调用评分器，不能提前写 `review.json` 或评分代替。评分器默认复用结论执行器，可用 `--grader` 单独配置。输出契约见 `README.md`。

每个 Case 和运行都带 `tayama-integrity.json`。清单缺失、证据文件丢失或内容变化时，回测项必须保持 `NOT_RUN`；最近一次准入在准出前也会重新校验，失败时 R1 和整体结果均为 `NOT_RUN`。基线归档、diff、改动文件、注册表或输入中检测到疑似凭据时按失败关闭处理，不得绕过检查保存回放包。

每次回测会自动保存不可变历史。用 `tayama-gate history --case <Case名> [--history-dir <目录>]` 按时间查看 `model_changed`、`agent_changed`、`grader_changed`，以及 `trend` 中的分数、成功率、延迟和成本差值。保留报告中的 `report_id`、`evaluated_at`、`git_commit`、`config_hash` 和 `versions`。`git_commit=unrecorded` 表示构建时没有注入 VCS 信息。

真实模式默认每个 Case 重复三次。检查 `case_summaries` 中的成功率、最佳分、最差分、标准差、状态正确率、HIGH 命中率、误报、漏报、证据使用率、延迟和成本，不能只挑一次最高分。逐次结果记录 `missed_existing_high`、`irrelevant_evidence_refs`，并把 HIGH 规则与修复建议交给带 rubric 的独立评分器；评分项、理由和 `grader_evidence_refs` 必须保留。部分得分或程序断言与语义分冲突的运行会标为 `review_required`。预算中止和 `NOT_RUN` 不计入平均质量分。

修复前后报告中的 `fixed`、`regressed`、`added`、`removed` 和 `score_changes` 都要检查。只有显式 `--fixture-mode` 才读取固定 `review.json` 和 `grade.json`；`--model-outputs` 只用于离线比较已有产物。

修复后先运行包含原 Case 的完整真实回归集，确认没有新增失败或质量下降，再发布当前二进制和 Skill：

`tayama-gate publish --version <版本> --candidate <回归报告.json> [--baseline <旧报告.json>] [--skill-file <SKILL.md>]`

`publish` 只接受 `mode=real`、`quality_eligible=true` 且全部重复运行严格通过的报告；有失败、移除 Case、成功率下降或平均分下降时不得发布。未给 `--baseline` 时，它自动与当前默认版本的报告比较。发布记录包含修复前后报告与差异。

需要回退时运行 `tayama-gate rollback [--to <版本>]`。省略 `--to` 会回到上一版；结果中的 `active_binary`、`active_launcher` 和 `active_skill` 指向该版本的活动二进制、稳定启动器和 Skill。

清理运行记录前先不带 `--apply` 预演。需要限制时传入 `--keep`、`--max-age-days`、`--max-size-mb`，并用重复的 `--cases-dir` 补全外部 Case 目录；历史与发布目录按当前配置自动扫描。最近一次准入、带反馈、被 Case、回测历史、发布或后续运行引用的记录必须保持受保护，不能为了达到数量或大小阈值而强删。

## 纪律

- `NOT_RUN`、`PARTIAL`、`SKIPPED` 不得说成通过。
- 单测 Gate 明确报告缺少对应测试或无法确定测试关系时，按 `PARTIAL` 处理；不要用全仓测试已运行来替代相关测试存在性。
- 不得手改 `result.json` 和 `evidence/gates/` 下的文件。
- 注册表脚本只在回放快照的临时副本执行。需要未纳入 Git 的依赖时，在 `gates/registry.yml` 的 `commands.prepare` 中声明，不能依赖业务仓工作区。
- 需要修复时交给编码会话，修完后带 `--prev-run-id` 复跑。
