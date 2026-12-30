package diagnose

import (
	"encoding/json"
	"fmt"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

const maxDiagnoseSkillBytes int64 = 4 << 20

func diagnosisAdapterPrompt(skill, symptom, runID string) string {
	return fmt.Sprintf(`# 诊断 Agent 回测

你现在通过外部执行器运行诊断 Agent 的真实模型与 Skill。程序已经完成证据采集，不要调用 collect、analyze 或 backtest，不要修改业务仓。

## Skill

%s

## 固定输入

- run_id：%s
- 现象：%s
- 证据目录：TAYAMA_ADAPTER_EVIDENCE/evidence
- 业务仓副本：TAYAMA_ADAPTER_REPO
- 先读取 evidence/candidates.json、evidence/analysis.md 或候选规则证据
- 先读取 evidence/context/pack.json；按结果引用加载相关调用方、测试、配置和知识摘录，再按需查看业务仓
- 如果业务仓存在 knowledge/README.md，按索引只加载当前失败相关的说明；源码、测试和本次证据优先

## 输出

把唯一 JSON 写入 TAYAMA_ADAPTER_OUTPUT。不要添加 Markdown 代码块。结构必须是：

{
  "conclusion": {
    "root_cause": {
      "summary": "...",
      "confidence": "confirmed|likely|unverified",
      "evidence_refs": ["evidence/..."],
      "evidence_conflicts": [{"summary": "...", "evidence_refs": ["evidence/...", "evidence/..."]}]
    },
    "candidates": [{"id": "C1", "verdict": "confirmed|corrected|rejected", "reason": "..."}],
    "suggestion": {"summary": "...", "verify_command": "..."},
    "uncovered_risks": [],
    "harness_calls": [
      {
        "name": "diagnosing-bugs",
        "version": "sha256:<SKILL.md 实际哈希>",
        "artifact": "本次反馈循环与证据"
      },
      {
        "name": "diagnosing-bugs",
        "version": "sha256:<SKILL.md 实际哈希>",
        "artifact": "第二意见及保留原结论的理由",
        "role": "advisor",
        "trigger": "confidence_likely|evidence_conflict",
        "outcome": "ok|timeout|failed",
        "duration_ms": 1000,
        "error": "仅失败或超时填写"
      }
    ]
  },
  "evidence_refs": ["evidence/..."],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}

evidence_refs 必须来自本题运行目录且指向本次诊断实际采集的证据，覆盖所有候选；引用其他运行产物会记入无关证据评测。模型信息必须来自实际执行器；成本没有计量时显式填 0，不得猜测。
执行时必须实际使用运行结果列出的必需 Harness Skill；版本填写对应 SKILL.md 的 sha256，artifact 填写本次 Skill 产出的精简结论。不得伪造未执行的调用。
根因 Advisor 只在 confidence 为 likely，或 evidence_conflicts 列出至少两项相互冲突的真实证据时调用。Advisor 也必须实际执行 diagnosing-bugs，并把第二次调用标为 role=advisor；确认无冲突且达到 confirmed 时省略。超时或失败保留原 confidence，填写 outcome、duration_ms 和 error，不得升级为 confirmed。
`, skill, runID, symptom)
}

func runDiagnosisAdapter(repo string, record *agentruntime.Run, runner string, args []string, skillFile string, skillErr error, timeout float64) (evaluation.AdapterExecution, error) {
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
	skill, truncated, err := contracts.ReadRegularFile(skillFile, maxDiagnoseSkillBytes)
	if err != nil {
		return evaluation.AdapterExecution{}, contracts.Errorf("无法读取诊断 Skill：%v", err)
	}
	if truncated {
		return evaluation.AdapterExecution{}, contracts.Errorf(
			"诊断 Skill 超过 %d 字节上限", maxDiagnoseSkillBytes,
		)
	}
	input, err := record.Input()
	if err != nil {
		return evaluation.AdapterExecution{}, err
	}
	prompt := diagnosisAdapterPrompt(string(skill), contracts.String(input, "symptom"), record.RunID)
	return evaluation.RunAgentAdapter(evaluation.AdapterRequest{
		Agent: "diagnose", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence, SkillFile: skillFile,
		Prompt: prompt, TimeoutSeconds: timeout,
	}), nil
}

func diagnosisGraderPrompt(rubric evaluation.BacktestRubric, conclusion map[string]any, runID string) string {
	answer, _ := json.MarshalIndent(conclusion, "", "  ")
	criteria := strings.Builder{}
	for _, item := range rubric.Criteria {
		fmt.Fprintf(&criteria, "- %s（权重 %g）：%s\n", item.ID, item.Weight, item.Description)
	}
	return fmt.Sprintf(`# 诊断结论质量评分器

你是独立评分器。不要修改人工确认的期望答案和 rubric，不要改写结论，不要运行诊断或修改业务仓。只根据期望答案、rubric 和 Case 证据评分。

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

每个 rubric 评分项必须给 0、0.25、0.5、0.75 或 1，并写明理由。分数只表示该项对期望答案的语义符合程度，不要求措辞一致。重点复核失败信号、源码或配置与根因之间的因果是否完整，即使字段齐全也不能跳过评分。evidence_refs 必须引用运行目录中真实存在的 Case 证据。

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

func runDiagnosisGrader(repo string, record *agentruntime.Run, runner string, args []string,
	rubric evaluation.BacktestRubric, conclusion map[string]any, timeout float64) (evaluation.GraderExecution, error) {
	if strings.TrimSpace(runner) == "" {
		return evaluation.GraderExecution{
			Outcome: evaluation.AdapterOutcomeNotRun, Reason: "未配置语义评分器",
		}, nil
	}
	return evaluation.RunGraderAdapter(evaluation.AdapterRequest{
		Agent: "diagnose-grader", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence,
		Prompt: diagnosisGraderPrompt(rubric, conclusion, record.RunID), TimeoutSeconds: timeout,
	}), nil
}
