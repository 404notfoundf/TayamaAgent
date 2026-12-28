package workflow

import (
	"strings"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

// EnableAutoAttach registers the process-level hook used by the Agent binaries.
// The returned function removes the hook for tests.
func EnableAutoAttach() func() {
	return agentruntime.AddRunFinishedHook(autoAttachFinishedRun)
}

func autoAttachFinishedRun(repoRoot, runID string) error {
	record, err := agentruntime.OpenRun(repoRoot, runID)
	if err != nil {
		return err
	}
	input, err := record.Input()
	if err != nil {
		return err
	}
	agent := contracts.String(input, "agent")
	if agent != "diagnose" && agent != "gate" {
		return nil
	}
	workflowID := strings.TrimSpace(contracts.String(input, "workflow_id"))
	if workflowID == "" {
		return nil
	}
	if _, err := Attach(repoRoot, workflowID, runID); err != nil {
		return contracts.Errorf(
			"运行 %s 自动关联工作流 %s 失败；可执行 tayama-workflow attach --workflow %s --run-id %s 补关联：%v",
			runID, workflowID, workflowID, runID, err,
		)
	}
	return nil
}
