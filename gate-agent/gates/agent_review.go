package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

func agentReviewPrompt(skill, runID string) string {
	return fmt.Sprintf(`# 门禁 Agent 最终准入审查

你现在通过外部执行器完成已经创建的准入运行 %s。程序已经完成增量采集、工具检查并写入审查请求。不要调用 admission、review、release 或 backtest，不要修改业务仓。

## Skill

%s

## 固定输入

- run_id：%s
- 证据目录：TAYAMA_ADAPTER_EVIDENCE（该变量已指向运行目录的 evidence 目录；响应中的 evidence_refs 仍使用运行目录相对路径 evidence/<相对路径>）
- 业务仓副本：TAYAMA_ADAPTER_REPO
- 先读取 evidence/review-request.json、evidence/diff.patch、工具结论和相关源码
- 如果 review-request.json 提供 context，先读取 evidence/context/pack.json，再按结果引用加载相关调用方、测试、配置和知识摘录，最后按需查看业务仓副本
- 如果业务仓存在 knowledge/README.md，只按索引加载当前改动相关的说明
- review-request.json 的 harness_required 和 advisor 由平台在主管线结束后启动独立隔离 Runner 执行；你不得自行执行或自报这些 Skill

## 输出

在最终回答中直接返回唯一 JSON，由宿主从可信标准输出捕获。不要添加 Markdown 代码块。结构必须是：

{
  "conclusion": {
    "summary": "...",
    "findings": [],
    "previous": [],
    "harness_calls": []
  },
  "evidence_refs": ["evidence/diff.patch"],
  "model": {"provider": "...", "name": "...", "version": "...", "parameters": {}},
  "cost": {"amount": 0, "currency": "USD"}
}

findings 和 previous 必须使用 Skill 中定义的字段。没有问题也要给出 summary 和空 findings。evidence_refs 必须引用本次运行目录中实际存在的证据。模型信息必须来自实际执行器；成本没有计量时显式填 0，不得猜测。
harness_calls 必须为空数组。平台会独立执行必需 Harness Skill 和已触发的 Advisor；主模型自报任何 Harness 或 Advisor 调用都会被判定为违规并使审查保持 PARTIAL。Advisor 只作为第二意见记录，不能自动把准入升级为 PASS，也不能自行制造 HIGH。
`, runID, skill, runID)
}

func AgentReview(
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
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("准入证据完整性校验失败：%v", err)
	}
	input, err := record.Input()
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	if contracts.String(input, "mode") != "admission" {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("%s 不是准入运行", record.RunID)
	}
	if _, err := os.Stat(filepath.Join(record.Evidence, "review-request.json")); err != nil {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("%s 没有等待提交的审查", record.RunID)
	}
	if err := verifyAdmissionActionsRunRecord(record); err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	if strings.TrimSpace(runner) == "" {
		return nil, evaluation.AdapterExecution{
			Outcome: evaluation.AdapterOutcomeNotRun, Reason: "未配置真实 Agent 执行器",
		}, nil
	}
	if timeout <= 0 {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("Agent 审查超时时间必须大于 0")
	}
	resolvedSkill, err := evaluation.ResolveSkillFile(skillFile, "gate-agent")
	if err != nil {
		return nil, evaluation.AdapterExecution{}, err
	}
	skill, truncated, err := contracts.ReadRegularFile(resolvedSkill, maxGateSkillBytes)
	if err != nil {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("无法读取门禁 Skill：%v", err)
	}
	if truncated {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf(
			"门禁 Skill 超过 %d 字节大小上限", maxGateSkillBytes,
		)
	}
	execution := evaluation.RunAgentAdapter(evaluation.AdapterRequest{
		Agent: "gate", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence, SkillFile: resolvedSkill,
		Prompt: agentReviewPrompt(string(skill), record.RunID), TimeoutSeconds: timeout,
		Isolated: true, RequireTrustedTelemetry: true,
	})
	outputRef := "evidence/adapter/runner.log"
	if execution.Outcome == evaluation.AdapterOutcomePass {
		outputRef = "evidence/adapter/response.json"
	}
	if err := record.Trace("agent:review", execution.Outcome, agentruntime.TraceOptions{
		Tool: evaluation.RunnerName(runner), InputRef: "evidence/review-request.json",
		OutputRef: outputRef, Detail: execution.Reason,
	}); err != nil {
		return nil, execution, err
	}
	if execution.Outcome != evaluation.AdapterOutcomePass {
		return nil, execution, nil
	}
	execution, err = applyGateRequiredHarness(
		execution, repo, record, runner, args, timeout,
	)
	if err != nil {
		return nil, execution, err
	}
	request, err := contracts.ReadObject(filepath.Join(record.Evidence, "review-request.json"))
	if err != nil {
		return nil, execution, err
	}
	submitted := map[string]any{}
	for key, value := range execution.Response.Conclusion {
		submitted[key] = value
	}
	primary := copyAdvisorPrimary(execution.Response.Conclusion)
	calls := stripAdvisorHarnessCalls(execution.Response.Conclusion["harness_calls"])
	advisorCall, advisorExecution, err := runGateAdvisor(
		repo, record, runner, args, timeout,
		gateAdvisorPolicyFromRequest(request), primary,
	)
	if err != nil {
		return nil, execution, err
	}
	if advisorCall != nil {
		calls = append(calls, advisorCall)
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
	submitted["harness_calls"] = calls
	submitted["evidence_refs"] = execution.Response.EvidenceRefs
	submitted["model"] = evaluation.AdapterModelMap(execution.Response.Model)
	submitted["cost"] = evaluation.AdapterCostMap(execution.Response.Cost)
	result, err := SubmitReview(record.RunID, submitted, repo)
	return result, execution, err
}
