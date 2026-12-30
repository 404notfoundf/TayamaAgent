package diagnose

import (
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

// AnalyzeAgent completes an existing collected diagnosis run through the real
// Runner, platform-owned Harness executions and an independent Advisor when
// triggered. Formal submission only accepts the resulting platform ledger.
func AnalyzeAgent(
	repoRoot, runID, runner string,
	args []string,
	skillFile string,
	timeout float64,
) (map[string]any, evaluation.AdapterExecution, error) {
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	repo := root
	if top, ok, err := agentruntime.Toplevel(root); err != nil {
		return nil, evaluation.AdapterExecution{}, err
	} else if ok {
		repo = top
	}
	record, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	if err := record.VerifyIntegrity(); err != nil {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("诊断证据完整性校验失败：%v", err)
	}
	current, err := record.Result()
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	action := contracts.String(current, "human_action")
	if action != "submit_analysis" && action != "complete_analysis" {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("%s 不在等待复核的状态", runID)
	}
	if strings.TrimSpace(runner) == "" {
		return nil, evaluation.AdapterExecution{
			Outcome: evaluation.AdapterOutcomeNotRun, Reason: "未配置真实 Agent 执行器",
		}, nil
	}
	if timeout <= 0 {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("Agent 诊断超时时间必须大于 0")
	}
	resolvedSkill, err := evaluation.ResolveSkillFile(skillFile, "diagnose-agent")
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	input, err := record.Input()
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	symptom := contracts.String(input, "symptom")

	execution, err := runDiagnosisAdapter(
		repo, record, runner, args, resolvedSkill, nil, timeout,
	)
	if err != nil {
		return nil, execution, err
	}
	if execution.Outcome != evaluation.AdapterOutcomePass {
		if traceErr := record.Trace(
			"model_adapter", execution.Outcome,
			agentruntime.TraceOptions{
				Tool:      evaluation.RunnerName(runner),
				OutputRef: evaluation.AdapterArtifactRef("runner.log"),
				Detail:    execution.Reason,
			},
		); traceErr != nil {
			return nil, execution, traceErr
		}
		return nil, execution, nil
	}

	analysis := execution.Response.Conclusion
	advisorCalls := stripDiagnosisAdvisorCalls(analysis["harness_calls"])
	advisorCall, advisorExecution, err := runDiagnosisAdvisor(
		repo, record, runner, args, timeout, symptom,
		copyDiagnosisPrimary(analysis),
	)
	if err != nil {
		return nil, execution, contracts.Errorf("独立 Advisor 执行失败：%v", err)
	}
	if advisorCall != nil {
		advisorCalls = append(advisorCalls, advisorCall)
		execution.DurationMS += advisorExecution.DurationMS
		if advisorExecution.Response.Cost.Currency != "" ||
			advisorExecution.Response.Cost.Amount != 0 ||
			advisorExecution.Response.Cost.Source != "" ||
			advisorExecution.Response.Cost.Usage != nil {
			combined, combineErr := evaluation.CombineAdapterCosts(
				execution.Response.Cost, advisorExecution.Response.Cost,
			)
			if combineErr != nil {
				return nil, execution, combineErr
			}
			execution.Response.Cost = combined
		}
	}
	analysis["harness_calls"] = advisorCalls
	analysis["model"] = evaluation.AdapterModelMap(execution.Response.Model)
	analysis["cost"] = evaluation.AdapterCostMap(execution.Response.Cost)
	result, err := Submit(runID, analysis, "", repo)
	return result, execution, err
}
