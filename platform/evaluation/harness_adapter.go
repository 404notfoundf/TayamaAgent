package evaluation

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/harness"
	agentruntime "tayamaagent.local/platform/runtime"
)

const maxPlatformHarnessPromptBytes int64 = 4 << 20

var platformHarnessNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type PlatformHarnessRequest struct {
	Agent          string
	RepoDir        string
	Run            *agentruntime.Run
	Runner         string
	Args           []string
	TimeoutSeconds float64
	Skills         []string
	Prompt         func(skillName, skill, version, skillPath string) (string, error)
}

type PlatformHarnessResult struct {
	Calls      []map[string]any
	Executions []AdapterExecution
	Ledger     harness.PlatformHarnessLedger
}

// ApplyPlatformHarnessExecution replaces model-reported Harness calls with the
// host-owned calls and folds their measured duration and cost into the primary
// execution.
func ApplyPlatformHarnessExecution(
	execution AdapterExecution,
	result PlatformHarnessResult,
) (AdapterExecution, error) {
	if execution.Response.Conclusion == nil {
		execution.Response.Conclusion = map[string]any{}
	}
	if reported := harnessCallList(execution.Response.Conclusion["harness_calls"]); len(reported) > 0 {
		execution.Response.Conclusion["model_harness_calls"] = reported
	}
	execution.Response.Conclusion["harness_calls"] = result.Calls
	for _, item := range result.Executions {
		execution.DurationMS += item.DurationMS
		if !adapterCostPresent(item.Response.Cost) {
			continue
		}
		combined, err := CombineAdapterCosts(
			execution.Response.Cost, item.Response.Cost,
		)
		if err != nil {
			return execution, contracts.Errorf("无法合并平台 Harness 成本：%v", err)
		}
		execution.Response.Cost = combined
	}
	return execution, nil
}

func harnessCallList(value any) []any {
	switch typed := value.(type) {
	case []any:
		return append([]any(nil), typed...)
	case []map[string]any:
		result := make([]any, len(typed))
		for index := range typed {
			result[index] = typed[index]
		}
		return result
	default:
		return nil
	}
}

func adapterCostPresent(cost AdapterCost) bool {
	return cost.Currency != "" || cost.Amount != 0 ||
		cost.Source != "" || cost.Usage != nil
}

// RunPlatformHarnessSkills executes each required Skill in a fresh isolated
// Runner invocation. Only platform ledgers can authorize the resulting calls.
func RunPlatformHarnessSkills(
	request PlatformHarnessRequest,
) (PlatformHarnessResult, error) {
	if request.Run == nil {
		return PlatformHarnessResult{}, contracts.Errorf("平台 Harness 执行缺少运行记录")
	}
	names := uniqueHarnessNames(request.Skills)
	if len(names) == 0 {
		return PlatformHarnessResult{
			Calls: []map[string]any{},
			Ledger: harness.PlatformHarnessLedger{
				SchemaVersion: 1, Calls: []harness.PlatformHarnessExecutionRecord{},
			},
		}, nil
	}
	skipEvidence := map[string]bool{
		"adapter": true, "advisor": true, "grader": true, "harness": true,
	}
	for _, name := range names {
		directory, err := harnessAdapterDirectory(name)
		if err == nil {
			skipEvidence[directory] = true
		}
	}
	ledger := harness.PlatformHarnessLedger{
		SchemaVersion: 1,
		Calls:         make([]harness.PlatformHarnessExecutionRecord, 0, len(names)),
	}
	executions := make([]AdapterExecution, 0, len(names))
	files := []agentruntime.RunFile{}
	promptRefs := make([]string, 0, len(names))

	for _, name := range names {
		record := harness.PlatformHarnessExecutionRecord{
			PlatformGenerated: true, Role: "primary", Name: name,
			Adapter: RunnerName(request.Runner),
		}
		promptRef := ""
		skillPath, skillPathErr := harness.SkillPath(name)
		if skillPathErr != nil {
			record.Outcome = "failed"
			record.ErrorText = skillPathErr.Error()
			ledger.Calls = append(ledger.Calls, record)
			executions = append(executions, AdapterExecution{
				Outcome: AdapterOutcomeNotRun, Reason: skillPathErr.Error(),
			})
			promptRefs = append(promptRefs, promptRef)
			continue
		}
		skillData, truncated, readErr := contracts.ReadRegularFile(
			skillPath, maxPlatformHarnessPromptBytes,
		)
		if readErr != nil || truncated {
			reason := "无法读取可信 Harness Skill"
			if readErr != nil {
				reason += "：" + readErr.Error()
			} else {
				reason += "：超过大小上限"
			}
			record.Outcome = "failed"
			record.ErrorText = reason
			ledger.Calls = append(ledger.Calls, record)
			executions = append(executions, AdapterExecution{
				Outcome: AdapterOutcomeNotRun, Reason: reason,
			})
			promptRefs = append(promptRefs, promptRef)
			continue
		}
		digest := sha256.Sum256(skillData)
		record.Version = "sha256:" + hex.EncodeToString(digest[:])
		prompt, promptErr := request.Prompt(name, string(skillData), record.Version, skillPath)
		if promptErr != nil {
			record.Outcome = "failed"
			record.ErrorText = promptErr.Error()
			ledger.Calls = append(ledger.Calls, record)
			executions = append(executions, AdapterExecution{
				Outcome: AdapterOutcomeNotRun, Reason: promptErr.Error(),
			})
			promptRefs = append(promptRefs, promptRef)
			continue
		}
		directory, directoryErr := harnessAdapterDirectory(name)
		if directoryErr != nil {
			record.Outcome = "failed"
			record.ErrorText = directoryErr.Error()
			ledger.Calls = append(ledger.Calls, record)
			executions = append(executions, AdapterExecution{
				Outcome: AdapterOutcomeNotRun, Reason: directoryErr.Error(),
			})
			promptRefs = append(promptRefs, promptRef)
			continue
		}

		lease, leaseErr := agentruntime.CreateCacheDirectory("platform-harness", "skill-")
		if leaseErr != nil {
			record.Outcome = "failed"
			record.ErrorText = leaseErr.Error()
			ledger.Calls = append(ledger.Calls, record)
			executions = append(executions, AdapterExecution{
				Outcome: AdapterOutcomeNotRun, Reason: leaseErr.Error(),
			})
			promptRefs = append(promptRefs, promptRef)
			continue
		}
		stagingRoot := lease.Path
		stagingEvidence := filepath.Join(stagingRoot, "evidence")
		stageErr := os.MkdirAll(stagingEvidence, 0o700)
		if stageErr == nil {
			stageErr = copyAdapterTree(request.Run.Evidence, stagingEvidence, skipEvidence)
		}
		var execution AdapterExecution
		if stageErr == nil {
			execution = runAgentAdapterAt(AdapterRequest{
				Agent: request.Agent + "-harness", CaseName: request.Run.RunID,
				Runner: request.Runner, Args: request.Args, RepoDir: request.RepoDir,
				RunDir: stagingRoot, EvidenceDir: stagingEvidence,
				SkillFile: skillPath, Prompt: prompt,
				TimeoutSeconds: request.TimeoutSeconds, Isolated: true,
				TrustedSkillSources:     map[string]string{name: skillPath},
				RequireTrustedTelemetry: true,
			}, directory)
		} else {
			execution = AdapterExecution{
				Outcome: AdapterOutcomeNotRun,
				Reason:  "无法准备平台 Harness 隔离证据：" + stageErr.Error(),
			}
		}
		collected, collectErr := collectPlatformHarnessFiles(
			stagingRoot, directory, name,
		)
		if hasPlatformHarnessFile(collected, HarnessArtifactRef(name, "prompt.md")) {
			promptRef = HarnessArtifactRef(name, "prompt.md")
		}
		_ = lease.Close()
		if collectErr != nil {
			execution.Outcome = AdapterOutcomeNotRun
			execution.Reason = appendHarnessReason(execution.Reason, collectErr.Error())
		} else {
			files = append(files, collected...)
		}

		record.DurationMS = execution.DurationMS
		record.Outcome = platformHarnessOutcome(execution)
		if record.Outcome != "failed" && record.Outcome != "timeout" {
			if execution.Outcome != AdapterOutcomePass {
				record.Outcome = "failed"
			}
		}
		if execution.Response.Model.Provider != "" || execution.Response.Model.Name != "" ||
			execution.Response.Model.Version != "" {
			record.Model = AdapterModelMap(execution.Response.Model)
		}
		if execution.Response.Cost.Currency != "" || execution.Response.Cost.Amount != 0 ||
			execution.Response.Cost.Source != "" || execution.Response.Cost.Usage != nil {
			record.Cost = AdapterCostMap(execution.Response.Cost)
		}
		if record.Outcome == "ok" {
			var artifactErr error
			record.Artifact, artifactErr = platformHarnessArtifact(execution.Response.Conclusion)
			if artifactErr != nil {
				record.Outcome = "failed"
				record.ErrorText = artifactErr.Error()
			} else {
				for _, ref := range execution.Response.EvidenceRefs {
					if !request.Run.HasEvidence(ref) {
						record.Outcome = "failed"
						record.ErrorText = "平台 Harness 引用了不存在的证据：" + ref
						record.Artifact = ""
						break
					}
				}
			}
			if record.Outcome == "ok" {
				record.ResponseRef = HarnessArtifactRef(name, "response.json")
			}
		}
		if record.Outcome != "ok" {
			if strings.TrimSpace(record.ErrorText) == "" {
				record.ErrorText = execution.Reason
			}
			if strings.TrimSpace(record.ErrorText) == "" {
				record.ErrorText = "平台 Harness Skill 执行失败"
			}
			if request.Run.HasEvidence(HarnessArtifactRef(name, "response.json")) ||
				hasPlatformHarnessFile(collected, HarnessArtifactRef(name, "response.json")) {
				record.ResponseRef = HarnessArtifactRef(name, "response.json")
			} else if hasPlatformHarnessFile(collected, HarnessArtifactRef(name, "runner.log")) {
				record.ResponseRef = HarnessArtifactRef(name, "runner.log")
			}
		}
		ledger.Calls = append(ledger.Calls, record)
		executions = append(executions, execution)
		promptRefs = append(promptRefs, promptRef)
	}

	if len(files) > 0 {
		if err := request.Run.WriteFiles(files); err != nil {
			return PlatformHarnessResult{}, contracts.Errorf(
				"无法保存平台 Harness 执行证据：%v", err,
			)
		}
	}
	for index := range ledger.Calls {
		record := &ledger.Calls[index]
		if record.ResponseRef != "" {
			path := filepath.Join(
				filepath.Dir(request.Run.EvidencePath()),
				filepath.FromSlash(record.ResponseRef),
			)
			digest, err := contracts.FileSHA256(path)
			if err != nil {
				record.ResponseRef = ""
				if record.Outcome == "ok" {
					record.Outcome = "failed"
					record.ErrorText = appendHarnessReason(
						record.ErrorText, "无法校验平台 Harness 响应："+err.Error(),
					)
					record.Artifact = ""
				}
			} else {
				record.ResponseSHA256 = digest
			}
		}
	}
	if err := harness.SavePlatformHarness(request.Run, &ledger); err != nil {
		return PlatformHarnessResult{}, err
	}
	calls := make([]map[string]any, 0, len(ledger.Calls))
	for index, record := range ledger.Calls {
		outputRef := record.ResponseRef
		if outputRef == "" {
			outputRef = promptRefs[index]
		}
		if err := request.Run.Trace("harness_adapter", record.Outcome, agentruntime.TraceOptions{
			Tool: record.Adapter, InputRef: promptRefs[index],
			OutputRef: outputRef, Detail: record.ErrorText,
		}); err != nil {
			return PlatformHarnessResult{}, err
		}
		calls = append(calls, record.Call())
	}
	return PlatformHarnessResult{
		Calls: calls, Executions: executions, Ledger: ledger,
	}, nil
}

func uniqueHarnessNames(names []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name != "" && !seen[name] {
			seen[name] = true
			result = append(result, name)
		}
	}
	return result
}

func harnessAdapterDirectory(name string) (string, error) {
	if !platformHarnessNamePattern.MatchString(name) {
		return "", contracts.Errorf("平台 Harness Skill 名称无效：%s", name)
	}
	return "harness-" + name, nil
}

func HarnessArtifactRef(name, file string) string {
	return "evidence/harness-" + name + "/" + file
}

func platformHarnessOutcome(execution AdapterExecution) string {
	if execution.Outcome == AdapterOutcomePass {
		return "ok"
	}
	reason := strings.ToLower(execution.Reason)
	if strings.Contains(reason, "timeout") || strings.Contains(reason, "超时") {
		return "timeout"
	}
	return "failed"
}

func platformHarnessArtifact(conclusion map[string]any) (string, error) {
	artifact := contracts.String(conclusion, "artifact")
	if strings.TrimSpace(artifact) == "" {
		artifact = contracts.String(conclusion, "summary")
	}
	artifact = contracts.RedactText(artifact)
	if strings.TrimSpace(artifact) == "" {
		return "", contracts.Errorf("平台 Harness 响应缺少 artifact 或 summary")
	}
	if len([]byte(artifact)) > harness.MaxArtifactBytes {
		return "", contracts.Errorf("平台 Harness 产物超过 %d 字节", harness.MaxArtifactBytes)
	}
	return artifact, nil
}

func collectPlatformHarnessFiles(
	stagingRoot, directory, skillName string,
) ([]agentruntime.RunFile, error) {
	base := filepath.Join(stagingRoot, "evidence", directory)
	limits := []struct {
		name  string
		limit int64
	}{
		{"prompt.md", maxPlatformHarnessPromptBytes},
		{"runner.log", 2 << 20},
		{"response.json", maxAdapterResultBytes},
		{RunnerTelemetryArtifact, maxAdapterResultBytes},
		{"cursor-telemetry.json", maxAdapterResultBytes},
	}
	files := []agentruntime.RunFile{}
	for _, item := range limits {
		path := filepath.Join(base, item.name)
		data, truncated, err := contracts.ReadRegularFile(path, item.limit)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, contracts.Errorf(
				"无法读取平台 Harness %s/%s：%v", skillName, item.name, err,
			)
		}
		if truncated {
			return nil, contracts.Errorf(
				"平台 Harness %s/%s 超过大小上限", skillName, item.name,
			)
		}
		files = append(files, agentruntime.RunFile{
			Path: HarnessArtifactRef(skillName, item.name),
			Data: data, Mode: 0o644,
		})
	}
	return files, nil
}

func hasPlatformHarnessFile(files []agentruntime.RunFile, ref string) bool {
	for _, file := range files {
		if file.Path == ref {
			return true
		}
	}
	return false
}

func appendHarnessReason(current, next string) string {
	next = strings.TrimSpace(next)
	if current == "" {
		return next
	}
	if next == "" {
		return current
	}
	return current + "；" + next
}
