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
- 证据目录：TAYAMA_ADAPTER_EVIDENCE/evidence
- 业务仓副本：TAYAMA_ADAPTER_REPO
- 先读取 evidence/review-request.json、evidence/diff.patch、工具结论和相关源码
- 如果业务仓存在 knowledge/README.md，只按索引加载当前改动相关的说明
- review-request.json 的 harness_required 列出必需 Harness Skill；必须实际执行，version 使用对应 SKILL.md 的 sha256，artifact 必须满足该 Skill 的证据要求

## 输出

把唯一 JSON 写入 TAYAMA_ADAPTER_OUTPUT。不要添加 Markdown 代码块。结构必须是：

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

findings、previous 和 harness_calls 必须使用 Skill 中定义的字段。没有问题也要给出 summary 和空 findings。evidence_refs 必须引用本次运行目录中实际存在的证据。模型信息必须来自实际执行器；成本没有计量时显式填 0，不得猜测。不得伪造未执行的 Harness 调用。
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
	skill, err := os.ReadFile(resolvedSkill)
	if err != nil {
		return nil, evaluation.AdapterExecution{}, contracts.Errorf("无法读取门禁 Skill：%v", err)
	}
	execution := evaluation.RunAgentAdapter(evaluation.AdapterRequest{
		Agent: "gate", CaseName: record.RunID, Runner: runner, Args: args,
		RepoDir: repo, RunDir: record.Path, EvidenceDir: record.Evidence, SkillFile: resolvedSkill,
		Prompt: agentReviewPrompt(string(skill), record.RunID), TimeoutSeconds: timeout,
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
	submitted := map[string]any{}
	for key, value := range execution.Response.Conclusion {
		submitted[key] = value
	}
	submitted["evidence_refs"] = execution.Response.EvidenceRefs
	submitted["model"] = evaluation.AdapterModelMap(execution.Response.Model)
	submitted["cost"] = map[string]any{
		"amount": execution.Response.Cost.Amount, "currency": execution.Response.Cost.Currency,
	}
	result, err := SubmitReview(record.RunID, submitted, repo)
	return result, execution, err
}
