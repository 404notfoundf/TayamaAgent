---
name: diagnose-agent
description: Diagnoses a local failure in the current business repository by collecting evidence first, then producing a root cause, patch suggestion, and verify command. Use when the user asks to diagnose a failure, explain a failing command, or inspect test or log errors.
---

# 诊断 Agent

不直接改业务代码。`tayama-diagnose` 是在 `diagnose-agent/` 构建的 Go 可执行文件，应已加入 `PATH`。下文 `<repo>` 指业务仓根目录。

当平台提示词声明你在隔离 Adapter 中运行，并要求把唯一 JSON 写入 `TAYAMA_ADAPTER_OUTPUT` 时，只按该提示词完成主诊断，不执行本文件下面的 CLI 编排，也不得自行执行、加载或自报 Harness Skill 与 Advisor。

## 步骤

1. 确认失败现象，以及失败命令或日志路径至少一项。都没有就问用户，不要猜。
   程序默认不会执行失败命令。先说明命令是否可能有副作用并询问用户；只有用户明确同意后，才在 `collect` 中加 `--confirm-command`。没有确认时省略该参数，工具会记录拒绝并改用日志快照。
   如果 `<repo>/knowledge/README.md` 存在，先按索引读取与失败模块相关的说明。知识库只是上下文，源码、测试和本次失败证据优先；发现说明过期时记录下来，不要在诊断中直接改写知识。
2. 确认失败命令或日志后运行采集：
   `tayama-diagnose collect --repo-root "<repo>" --symptom "..." --command "..." --confirm-command`
   只有日志时，用 `--log-path <路径>` 代替 `--command`，不要传 `--confirm-command`。
3. 采集结果通过 `harness.required` 声明必需 Skill。主诊断只填写根因、候选和修复建议；正式入口会为每个必需 Skill 启动独立隔离 Runner，出现 `performance-toolkit` 时由该 Runner 核对 CPU、内存、延迟或超时证据。主模型必须提交空的 `harness_calls`，不得自行加载或冒充 Harness 执行。
4. 状态为 `NOT_RUN` 时，把原因告诉用户并停止。
5. 按 本文件同目录的 `analysis.md` 复核 `runs/<run_id>/evidence/`，写出结论文件 `runs/<run_id>/evidence/analysis-draft.json`。
6. 需要改代码时，把 unified diff 写到 `runs/<run_id>/evidence/patch-draft.diff`，不要改工作区。
7. 通过正式入口在现采集运行上执行隔离主诊断、平台 Harness、按需 Advisor 并提交：
   `tayama-diagnose analyze-agent --repo-root "<repo>" --run-id <run_id> --runner <Agent执行器> [--runner-arg <参数>]`
   `analyze --file` 仅保留为显式 offline/外部产物兼容入口；它不会生成平台 Harness 账本，不能作为真实隔离执行证据。
   返回 `PARTIAL` 时按原因补全。证据确实不足就保留 `unverified`。
8. 把 `card.md` 的内容告诉用户。

## 结论格式

```json
{
  "root_cause": {
    "summary": "discount 没有把百分比除以 100",
    "confidence": "confirmed",
    "evidence_refs": ["evidence/command.log", "evidence/source/src/price.py.txt"]
  },
  "candidates": [
    {"id": "C1", "verdict": "confirmed", "reason": "断言显示 1500 != 15"}
  ],
  "suggestion": {
    "summary": "换算后再计算",
    "verify_command": "python -m unittest discover -s tests"
  },
  "harness_calls": [],
  "model": {
    "provider": "实际提供方，未知写 unrecorded",
    "name": "实际模型名称，未知写 unrecorded",
    "version": "实际模型版本，未知写 unrecorded",
    "parameters": {}
  },
  "uncovered_risks": ["其他调用方可能已自行除以 100"]
}
```

`candidates` 必须覆盖每一条候选，`verdict` 取 `confirmed`、`corrected` 或 `rejected`。

主模型提交的 `harness_calls` 必须为空数组。平台从 `TAYAMA_SKILL_HOME` 或受信用户 Skill 目录选择可信 `SKILL.md`，为每个必需 Skill 启动独立隔离 Runner，并把版本、产物、响应摘要、模型、耗时和成本写入 `evidence/harness/platform.json`。模型伪造的调用会转入 `model_harness_calls` 并使结果保持 `PARTIAL`。只有离线兼容入口 `analyze --file` 可以直接记录外部产物，但它不代表平台执行。

`confirmed` 必须同时引用失败日志或命令输出、`source/` 或 `config/` 定位证据，并至少保留一条同证据上的 `confirmed` 或 `corrected` 候选。只有源码位置、只有日志，或没有候选支持时使用 `likely`；程序会拒绝把这类结论保留为 `confirmed`。

## 补丁确认

状态为 `NEEDS_HUMAN` 时，展示 `patch.diff` 并询问用户。

- 用户同意：运行 `tayama-diagnose patch --repo-root "<repo>" --run-id <run_id> --decision apply`，再用原命令复验：
  `tayama-diagnose collect --repo-root "<repo>" --symptom "复验" --command "<原命令>" --confirm-command --prev-run-id <run_id>`
- 用户拒绝：同一命令改用 `--decision reject`。

用户没有明确同意时，不得应用。复验没有 `PASS` 时，不得说已修好。

## 结果不准与反馈闭环

先按 `trace.jsonl` 和原结果判断错在证据、工具、规则还是模型，再记录人工期望：

`tayama-diagnose feedback --repo-root "<repo>" --run-id <run_id> --comment "..." --expected "..." --reason <分类> --expected-status <状态> [--expected-rule <规则>]`

`--reason` 必须是 `evidence_missing`、`tool_failure`、`rule_error`、`model_evidence_unused` 或 `model_conclusion_wrong`，`--expected-status` 必须是协议状态。反馈会保存人工期望、原 Trace、Agent 版本、规则版本、Skill 哈希、模型信息和原证据引用。

运行下面的命令从原运行现场和 Trace 生成完整 Case，不需要手工复制证据或重写 `case.yml`：

`tayama-diagnose case --repo-root "<repo>" --run-id <run_id> --output <Case目录> --name <名称>`

检查生成的 `case.yml` 确实反映人工期望，再运行真实 Agent 回测：

`tayama-diagnose backtest --cases-dir <Case目录> --runner <Agent执行器> --runner-arg <参数> [--grader <评分器>] --output <当前报告.json> [--baseline <旧报告.json>] [--history-dir <目录>]`

回测必须由真实执行器重新运行模型和当前 Skill，再按 Case 中人工确认的期望答案和 rubric 调用评分器，不能提前写 `analysis.json` 或评分代替。评分器默认复用结论执行器，可用 `--grader` 单独配置。输出契约见 `README.md`。

每个 Case 和运行都带 `tayama-integrity.json`。清单缺失、证据文件丢失或内容变化时，回测项必须保持 `NOT_RUN`，不得跳过校验或手工重建清单来掩盖证据缺口。诊断采集的源码、配置、日志和 diff 使用同一套常见凭据脱敏规则；检查证据时仍要确认没有业务特有的敏感字段。

每次回测会自动保存不可变历史。用 `tayama-diagnose history --case <Case名> [--history-dir <目录>]` 按时间查看 `model_changed`、`agent_changed`、`grader_changed`，以及 `trend` 中的分数、成功率、延迟和成本差值。保留报告中的 `report_id`、`evaluated_at`、`git_commit`、`config_hash` 和 `versions`。`git_commit=unrecorded` 表示构建时没有注入 VCS 信息。

真实模式默认每个 Case 重复三次。检查 `case_summaries` 中的成功率、最佳分、最差分、标准差、状态正确率、根因命中率、误报、漏报、证据使用率、延迟和成本，不能只挑一次最高分。逐次结果的 `irrelevant_evidence_refs` 记录本次诊断之外的模型引用；根因与修复建议需要 rubric 评分，评分项、理由和 `grader_evidence_refs` 必须保留。部分得分或程序断言与语义分冲突的运行会标为 `review_required`。预算中止和 `NOT_RUN` 不计入平均质量分。

修复前后报告中的 `fixed`、`regressed`、`added`、`removed` 和 `score_changes` 都要检查。只有显式 `--fixture-mode` 才读取固定 `analysis.json` 和 `grade.json`；`--model-outputs` 只用于离线比较已有产物。

修复后先运行包含原 Case 的完整真实回归集，确认没有新增失败或质量下降，再发布当前二进制和 Skill：

`tayama-diagnose publish --version <版本> --candidate <回归报告.json> [--baseline <旧报告.json>] [--skill-file <SKILL.md>]`

`publish` 只接受 `mode=real`、`quality_eligible=true` 且全部重复运行严格通过的报告；有失败、移除 Case、成功率下降或平均分下降时不得发布。未给 `--baseline` 时，它自动与当前默认版本的报告比较。发布记录包含修复前后报告与差异。

需要回退时运行 `tayama-diagnose rollback [--to <版本>]`。省略 `--to` 会回到上一版；结果中的 `active_binary`、`active_launcher` 和 `active_skill` 指向该版本的活动二进制、稳定启动器和 Skill。

清理运行记录前先不带 `--apply` 预演。需要限制时传入 `--keep`、`--max-age-days`、`--max-size-mb`，并用重复的 `--cases-dir` 补全外部 Case 目录；历史与发布目录按当前配置自动扫描。带反馈、被 Case、回测历史、发布或后续运行引用的记录必须保持受保护，不能为了达到数量或大小阈值而强删。
