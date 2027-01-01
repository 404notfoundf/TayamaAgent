package evaluation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/harness"
	agentruntime "tayamaagent.local/platform/runtime"
)

type IndependentAdvisorRequest struct {
	Agent          string
	SkillName      string
	Trigger        string
	RepoDir        string
	Run            *agentruntime.Run
	Runner         string
	Args           []string
	TimeoutSeconds float64
	Prompt         func(skill, version, skillPath string) (string, error)
}

type IndependentAdvisorResult struct {
	Call      map[string]any
	Execution AdapterExecution
	Ledger    harness.AdvisorExecutionRecord
}

// RunAdvisorAdapter starts a separate isolated Runner invocation and writes its
// artifacts under evidence/advisor so it cannot overwrite the primary review.
func RunAdvisorAdapter(request AdapterRequest) AdapterExecution {
	return runAgentAdapterAt(request, "advisor")
}

func RunIndependentAdvisor(
	request IndependentAdvisorRequest,
) (IndependentAdvisorResult, error) {
	skillPath, err := harness.SkillPath(request.SkillName)
	if err != nil {
		return IndependentAdvisorResult{}, err
	}
	skillData, truncated, err := contracts.ReadRegularFile(skillPath, 4<<20)
	if err != nil {
		return IndependentAdvisorResult{}, err
	}
	if truncated {
		return IndependentAdvisorResult{}, contracts.Errorf("Advisor Skill 超过大小上限")
	}
	digest := sha256.Sum256(skillData)
	version := "sha256:" + hex.EncodeToString(digest[:])
	prompt, err := request.Prompt(string(skillData), version, skillPath)
	if err != nil {
		return IndependentAdvisorResult{}, err
	}
	execution := RunAdvisorAdapter(AdapterRequest{
		Agent: request.Agent, CaseName: request.Run.RunID, Runner: request.Runner,
		Args: request.Args, RepoDir: request.RepoDir, RunDir: request.Run.Path,
		EvidenceDir: request.Run.Evidence, SkillFile: skillPath, Prompt: prompt,
		TimeoutSeconds: request.TimeoutSeconds, Isolated: true,
		TrustedSkillSources:     map[string]string{request.SkillName: skillPath},
		RequireTrustedTelemetry: true,
	})
	ledger := harness.AdvisorExecutionRecord{
		PlatformGenerated: true, Role: "advisor", Name: request.SkillName, Version: version,
		Trigger: request.Trigger, DurationMS: execution.DurationMS,
		Adapter: RunnerName(request.Runner),
	}
	artifact := ""
	if execution.Response.Model.Provider != "" || execution.Response.Model.Name != "" ||
		execution.Response.Model.Version != "" {
		ledger.Model = AdapterModelMap(execution.Response.Model)
	}
	if execution.Response.Cost.Currency != "" || execution.Response.Cost.Amount != 0 ||
		execution.Response.Cost.Source != "" || execution.Response.Cost.Usage != nil {
		ledger.Cost = AdapterCostMap(execution.Response.Cost)
	}
	if execution.Outcome == AdapterOutcomePass {
		for _, ref := range execution.Response.EvidenceRefs {
			if !request.Run.HasEvidence(ref) {
				execution.Outcome = AdapterOutcomePartial
				execution.Reason = "Advisor 引用了不存在的证据：" + ref
				break
			}
		}
	}
	if execution.Outcome == AdapterOutcomePass {
		artifact, err = advisorArtifact(execution.Response.Conclusion)
		if err != nil {
			execution.Outcome = AdapterOutcomePartial
			execution.Reason = err.Error()
		}
	}
	if execution.Outcome == AdapterOutcomePass {
		responsePath := filepath.Join(request.Run.Evidence, "advisor", "response.json")
		responseDigest, hashErr := contracts.FileSHA256(responsePath)
		if hashErr != nil {
			return IndependentAdvisorResult{}, contracts.Errorf(
				"无法校验 Advisor 响应：%v", hashErr,
			)
		}
		ledger.Outcome = "ok"
		ledger.ResponseRef = AdvisorArtifactRef("response.json")
		ledger.ResponseSHA256 = responseDigest
	} else {
		ledger.Outcome = "failed"
		if strings.Contains(strings.ToLower(execution.Reason), "timeout") ||
			strings.Contains(execution.Reason, "超时") {
			ledger.Outcome = "timeout"
		}
		ledger.ErrorText = strings.TrimSpace(execution.Reason)
		if ledger.ErrorText == "" {
			ledger.ErrorText = "Advisor 执行失败"
		}
		ledger.ErrorText = contracts.RedactText(ledger.ErrorText)
		if request.Run.HasEvidence(AdvisorArtifactRef("runner.log")) {
			ledger.ResponseRef = AdvisorArtifactRef("runner.log")
			if digest, hashErr := contracts.FileSHA256(
				filepath.Join(request.Run.Evidence, "advisor", "runner.log"),
			); hashErr == nil {
				ledger.ResponseSHA256 = digest
			} else {
				ledger.ResponseRef = ""
			}
		}
	}
	outputRef := AdvisorArtifactRef("runner.log")
	if ledger.Outcome == "ok" {
		outputRef = AdvisorArtifactRef("response.json")
	}
	// Trace first so the run transaction registers the Runner's direct prompt,
	// response and log files before the strict ledger update.
	if err := request.Run.Trace("advisor_adapter", ledger.Outcome, agentruntime.TraceOptions{
		Tool: ledger.Adapter, InputRef: AdvisorArtifactRef("prompt.md"),
		OutputRef: outputRef, Detail: ledger.ErrorText,
	}); err != nil {
		return IndependentAdvisorResult{}, err
	}
	if err := harness.SavePlatformAdvisor(request.Run, ledger); err != nil {
		return IndependentAdvisorResult{}, err
	}
	return IndependentAdvisorResult{
		Call: ledger.Call(artifact), Execution: execution, Ledger: ledger,
	}, nil
}

func advisorArtifact(conclusion map[string]any) (string, error) {
	summary := strings.TrimSpace(contracts.String(conclusion, "summary"))
	if summary != "" {
		if assessment := strings.TrimSpace(contracts.String(conclusion, "assessment")); assessment != "" {
			summary = assessment + ": " + summary
		}
		if len([]byte(summary)) <= harness.MaxArtifactBytes {
			return contracts.RedactText(summary), nil
		}
	}
	body, err := contracts.MarshalRedactedJSON(conclusion)
	if err != nil {
		return "", err
	}
	if len(body) > harness.MaxArtifactBytes {
		return "", contracts.Errorf("Advisor 产物超过 %d 字节", harness.MaxArtifactBytes)
	}
	var compact any
	if err := json.Unmarshal(body, &compact); err != nil {
		return "", err
	}
	normalized, err := json.Marshal(compact)
	if err != nil {
		return "", err
	}
	return string(normalized), nil
}
