package gate

import (
	"encoding/json"
	"fmt"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

const maxGateSkillBytes int64 = 4 << 20

func gateAdapterPrompt(skill, runID string) string {
	return fmt.Sprintf(`# 门禁 Agent 回测

你现在通过外部执行器运行门禁 Agent 的真实模型与 Skill。程序已经完成增量采集、lint 和单测，不要调用 admission、review、release 或 backtest，不要修改业务仓。

## Skill

%s

## 固定输入

- run_id：%s
- 证据目录：TAYAMA_ADAPTER_EVIDENCE/evidence
- 业务仓副本：TAYAMA_ADAPTER_REPO
- 先读取 evidence/review-request.json、evidence/diff.patch 和相关源码
- 如果 review-request.json 提供 context，先读取 evidence/context/pack.json，再按结果引用加载相关调用方、测试、配置和知识摘录，最后按需查看业务仓副本
- 如果业务仓存在 knowledge/README.md，按索引只加载当前改动相关的说明；diff、源码、配置和测试优先

## 输出

把唯一 JSON 写入 TAYAMA_ADAPTER_OUTPUT。不要添加 Markdown 代码块。结构必须是：

{
  "conclusion": {
    "summary": "...",
    "findings": [],
    "previous": [],
    "harness_calls": [
      {"name": "expert-reviewer", "version": "sha256:<SKILL.md 实际哈希>", "artifact": "## Spec\\n...\\n## Standards\\n..."}
    ]
  },
  "evidence_refs": ["evidence/diff.patch"],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}

evidence_refs 必须逐项取自 review-request.json 的 evidence_refs，不得加入其他运行产物，包括本次新生成的测试日志；引用其他文件会记入无关证据评测。可以运行验证命令并在理由中说明结果，但不要把新文件加入 evidence_refs。模型信息必须来自实际执行器；成本没有计量时显式填 0，不得猜测。
review-request.json 的 harness_required 列出必需的 Harness Skill；必须实际执行，version 使用对应 SKILL.md 的 sha256，artifact 必须分别包含 ## Spec 和 ## Standards。不得伪造未执行的调用。
`, skill, runID)
}

func runGateAdapter(repo string, record *agentruntime.Run, runner string, args []string, skillFile string, skillErr error, timeout float64) (evaluation.AdapterExecution, error) {
	if strings.TrimSpace(runner) == "" {
		return evaluation.AdapterExecution{
			Outcome: evaluation.AdapterOutcomeNotRun, Reason: "未配置真实 Agent 执行器",
		}, nil
	}
	if skillErr != nil {
		return evaluation.AdapterExecution{
			Outcome: evaluation.AdapterOutcomeNotRun, Reason: skillErr.Error(),
		}, nil
	}
	skill, truncated, err := contracts.ReadRegularFile(skillFile, maxGateSkillBytes)
	if err != nil {
		return evaluation.AdapterExecution{}, contracts.Errorf("无法读取门禁 Skill：%v", err)
	}
	if truncated {
		return evaluation.AdapterExecution{}, contracts.Errorf(
			"门禁 Skill 超过 %d 字节大小上限", maxGateSkillBytes,
		)
	}
	return evaluation.RunAgentAdapter(evaluation.AdapterRequest{
		Agent: "gate", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence, SkillFile: skillFile,
		Prompt: gateAdapterPrompt(string(skill), record.RunID), TimeoutSeconds: timeout,
	}), nil
}

func gateGraderPrompt(rubric evaluation.BacktestRubric, conclusion map[string]any) string {
	answer, _ := json.MarshalIndent(conclusion, "", "  ")
	criteria := strings.Builder{}
	for _, item := range rubric.Criteria {
		fmt.Fprintf(&criteria, "- %s（权重 %g）：%s\n", item.ID, item.Weight, item.Description)
	}
	return fmt.Sprintf(`# 门禁结论质量评分器

你是独立评分器。不要修改人工确认的期望答案和 rubric，不要改写审查结论，不要运行门禁或修改业务仓。只根据期望答案、rubric 和 Case 证据评分。

## 期望答案

%s

## Rubric

版本：%s
确认人：%s
关键证据：%s

%s
## 待评分结论

%s

## 输出

每个 rubric 评分项必须给 0、0.25、0.5、0.75 或 1，并写明理由。分数只表示该项对期望答案的语义符合程度，不要求措辞一致。重点复核 HIGH 规则、代码位置与修复建议在语义上是否成立，并检查是否有字段合法但漏掉已有 HIGH 或引用无关证据的情况。evidence_refs 必须引用运行目录中真实存在的 Case 证据。

把唯一 JSON 写入 TAYAMA_ADAPTER_OUTPUT，不要添加 Markdown 代码块：

{
  "criteria": [{"id": "rubric 中的 id", "score": 0.75, "reason": "..."}],
  "evidence_refs": ["evidence/..."],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}
`, rubric.ExpectedAnswer, rubric.Version, rubric.ConfirmedBy,
		strings.Join(rubric.EvidenceRefs, "、"), criteria.String(), string(answer))
}

func runGateGrader(repo string, record *agentruntime.Run, runner string, args []string,
	rubric evaluation.BacktestRubric, conclusion map[string]any, timeout float64) (evaluation.GraderExecution, error) {
	if strings.TrimSpace(runner) == "" {
		return evaluation.GraderExecution{
			Outcome: evaluation.AdapterOutcomeNotRun, Reason: "未配置语义评分器",
		}, nil
	}
	return evaluation.RunGraderAdapter(evaluation.AdapterRequest{
		Agent: "gate-grader", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence,
		Prompt: gateGraderPrompt(rubric, conclusion), TimeoutSeconds: timeout,
	}), nil
}
