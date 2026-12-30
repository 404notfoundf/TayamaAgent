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
	return fmt.Sprintf(`# 诊断 Agent 执行

你现在通过外部执行器运行诊断 Agent 的真实模型与 Skill。程序已经完成证据采集，不要调用 collect、analyze、analyze-agent 或 backtest，不要修改业务仓。

## Skill

%s

## 固定输入

- run_id：%s
- 现象：%s
- 证据目录：TAYAMA_ADAPTER_EVIDENCE（该变量已指向运行目录的 evidence 目录；响应中的 evidence_refs 仍使用运行目录相对路径 evidence/<相对路径>）
- 业务仓副本：TAYAMA_ADAPTER_REPO
- 先读取 evidence/candidates.json、evidence/analysis.md 或候选规则证据
- 先读取 evidence/context/pack.json；按结果引用加载相关调用方、测试、配置和知识摘录，再按需查看业务仓
- 如果业务仓存在 knowledge/README.md，按索引只加载当前失败相关的说明；源码、测试和本次证据优先
- 运行结果列出的必需 Harness Skill 和 Advisor 由平台在主管线结束后启动独立隔离 Runner 执行；你不得自行执行或自报这些 Skill

## 输出

在最终回答中直接返回唯一 JSON，由宿主从可信标准输出捕获。不要添加 Markdown 代码块。结构必须是：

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
    "harness_calls": []
  },
  "evidence_refs": ["evidence/..."],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}

evidence_refs 必须来自本题运行目录且指向本次诊断实际采集的证据，覆盖所有候选；引用其他运行产物会记入无关证据评测。模型信息必须来自实际执行器；成本没有计量时显式填 0，不得猜测。
harness_calls 必须为空数组。平台会独立执行运行结果列出的必需 Harness Skill，并在 confidence 为 likely 或存在至少两项相互冲突证据时独立执行 Advisor；主模型自报任何 Harness 或 Advisor 调用都会被判定为违规并使诊断保持 PARTIAL。Advisor 超时或失败只记录第二意见状态，不能升级原 confidence。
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
	execution := evaluation.RunAgentAdapter(evaluation.AdapterRequest{
		Agent: "diagnose", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence, SkillFile: skillFile,
		Prompt: prompt, TimeoutSeconds: timeout, Isolated: true,
		RequireTrustedTelemetry: true,
	})
	if execution.Outcome != evaluation.AdapterOutcomePass {
		return execution, nil
	}
	outputRef := ""
	if evaluation.AdapterOutputExists(record.Evidence) {
		outputRef = evaluation.AdapterArtifactRef("response.json")
	}
	if err := record.Trace("model_adapter", execution.Outcome, agentruntime.TraceOptions{
		Tool: runner, InputRef: evaluation.AdapterArtifactRef("prompt.md"),
		OutputRef: outputRef, Detail: execution.Reason,
	}); err != nil {
		return execution, err
	}
	return applyDiagnosisRequiredHarness(
		execution, repo, record, runner, args, timeout,
		contracts.String(input, "symptom"),
	)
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

在最终回答中直接返回唯一 JSON，由宿主从可信标准输出捕获，不要添加 Markdown 代码块：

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
		Isolated: true, RequireTrustedTelemetry: true,
	}), nil
}
