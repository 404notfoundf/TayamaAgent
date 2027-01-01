package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	"tayamaagent.local/platform/harness"
	"tayamaagent.local/platform/repocontext"
	agentruntime "tayamaagent.local/platform/runtime"
)

const docSkip = "仅文档变更，不适用"
const contextPackRef = "evidence/context/pack.json"

type previousInfo struct {
	items  []map[string]any
	loaded bool
}

func start(
	repoRoot, mode, baseline, previous string,
	extra map[string]any,
	bindWorkflow bool,
) (*agentruntime.Run, string, error) {
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, "", err
	}
	repo := root
	top, ok, err := agentruntime.Toplevel(root)
	if err != nil {
		return nil, "", err
	}
	if ok {
		repo = top
	}
	payload := map[string]any{
		"mode": mode, "prev_run_id": nil,
	}
	if baseline != "" {
		payload["baseline"] = baseline
	}
	if previous != "" {
		payload["prev_run_id"] = previous
	}
	for key, value := range extra {
		payload[key] = value
	}
	var record *agentruntime.Run
	if bindWorkflow {
		record, err = agentruntime.CreateRun(repo, "gate", payload)
	} else {
		record, err = agentruntime.CreateRunWithoutWorkflow(repo, "gate", payload)
	}
	return record, repo, err
}

func rerun(repo, action string, args []string) string {
	values := []string{"tayama-gate", action, "--repo-root", quoteCommand(repo)}
	values = append(values, args...)
	return strings.Join(values, " ")
}

func quoteCommand(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
}

func notRun(record *agentruntime.Run, repo, mode, reason string) (map[string]any, error) {
	result := map[string]any{
		"run_id": record.RunID, "mode": mode, "status": "NOT_RUN", "reason": reason,
		"warnings": []string{reason}, "human_action": "fix_setup_and_rerun",
	}
	return record.Finish(result, Card(result, rerun(repo, mode, nil)))
}

func requireGitRepo(repo string) error {
	if _, ok, err := agentruntime.Toplevel(repo); err != nil {
		return err
	} else if !ok {
		return contracts.Errorf("业务仓不是 git 仓库")
	}
	return nil
}

func resolveAdmissionRegistry(
	repo, baseline, registryRef string,
) (string, string, string, registrySnapshot, error) {
	explicitBaseline := strings.TrimSpace(baseline) != ""
	baselineName := strings.TrimSpace(baseline)
	if baselineName == "" {
		resolved, err := agentruntime.ResolveBaseline(repo, "")
		if err != nil {
			return "", "", "", registrySnapshot{}, err
		}
		baselineName = resolved
	}
	load := func(name string, explicit bool) (string, string, registrySnapshot, error) {
		baselineRef, err := agentruntime.BaselineRef(repo, name, explicit)
		if err != nil {
			return "", "", registrySnapshot{}, err
		}
		baselineCommit, err := resolveCommit(repo, baselineRef)
		if err != nil {
			return "", "", registrySnapshot{}, err
		}
		target := strings.TrimSpace(registryRef)
		source := "explicit"
		if target == "" {
			target = baselineCommit
			source = "baseline"
		}
		registryCommit, err := resolveCommit(repo, target)
		if err != nil {
			return "", "", registrySnapshot{}, err
		}
		if err := registryCommitIsAncestor(repo, registryCommit, baselineCommit); err != nil {
			return "", "", registrySnapshot{}, err
		}
		snapshot, err := loadRegistryAtCommit(repo, registryCommit, target, source)
		if err != nil {
			return "", "", registrySnapshot{}, err
		}
		if source == "baseline" {
			snapshot.Ref = baselineRef
		}
		return baselineCommit, baselineRef, snapshot, nil
	}
	baselineCommit, baselineRef, snapshot, err := load(baselineName, explicitBaseline)
	if err != nil {
		return "", "", "", registrySnapshot{}, err
	}
	if !explicitBaseline && snapshot.Config.Baseline != "" &&
		snapshot.Config.Baseline != baselineName {
		baselineName = snapshot.Config.Baseline
		baselineCommit, baselineRef, snapshot, err = load(baselineName, false)
		if err != nil {
			return "", "", "", registrySnapshot{}, err
		}
		if snapshot.Config.Baseline != "" && snapshot.Config.Baseline != baselineName {
			return "", "", "", registrySnapshot{}, contracts.Errorf(
				"可信注册表声明的 baseline 在基线提交间不一致",
			)
		}
	}
	base, err := agentruntime.MustGit(repo, "merge-base", baselineCommit, "HEAD")
	if err != nil {
		return "", "", "", registrySnapshot{}, contracts.Errorf(
			"无法计算与 %s 的 merge-base", baselineRef,
		)
	}
	return baselineName, baselineRef, strings.TrimSpace(base), snapshot, nil
}

func registrySourceValue(snapshot registrySnapshot) map[string]any {
	return map[string]any{
		"source": snapshot.Source, "ref": snapshot.Ref, "commit": snapshot.Commit,
		"blob": snapshot.Blob, "sha256": snapshot.SHA256,
	}
}

func previousHigh(repo, previous string) (previousInfo, []string) {
	if previous == "" {
		return previousInfo{}, nil
	}
	run, err := agentruntime.OpenRun(repo, previous)
	if err != nil {
		return previousInfo{}, []string{"无法与上次比较：" + err.Error()}
	}
	result, err := run.Result()
	if err != nil {
		return previousInfo{}, []string{"无法与上次比较：" + err.Error()}
	}
	if contracts.String(result, "mode") != "admission" {
		return previousInfo{}, []string{"无法与上次比较：" + previous + " 不是 admission 运行"}
	}
	items := []map[string]any{}
	for _, item := range contracts.Objects(result["findings"]) {
		if IsOpenHigh(item) {
			items = append(items, item)
		}
	}
	return previousInfo{items: items, loaded: true}, nil
}

func gateSummary(results []map[string]any) []map[string]any {
	summary := make([]map[string]any, len(results))
	for index, item := range results {
		value := map[string]any{
			"id": contracts.String(item, "gate_id"), "status": contracts.String(item, "status"),
			"reason": item["reason"], "evidence_ref": "evidence/gates/" + contracts.String(item, "gate_id") + ".json",
		}
		for _, key := range []string{"required", "areas", "custom", "observed_area"} {
			if itemValue, exists := item[key]; exists {
				value[key] = itemValue
			}
		}
		summary[index] = value
	}
	return summary
}

func gateAllowsArea(gate GateConfig, observed string) bool {
	if len(gate.Areas) == 0 {
		return true
	}
	for _, area := range gate.Areas {
		if area == "any" || area == observed {
			return true
		}
	}
	return false
}

func scriptGateSkipReason(gate GateConfig, area map[string]any) string {
	observed := contracts.String(area, "kind")
	if gate.ID == "lint" || gate.ID == "unit-test" {
		if observed == "docs" {
			return docSkip
		}
		return ""
	}
	if !gate.Custom || gateAllowsArea(gate, observed) {
		return ""
	}
	if observed == "" {
		observed = "未知"
	}
	return "变更区域 " + observed + " 不在 Gate " + gate.ID + " 的 areas 中"
}

func releaseCheckRequired(item map[string]any) bool {
	if value, ok := item["required"].(bool); ok {
		return value
	}
	return true
}

func validateAdmissionActionsRunID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if len(value) > 20 || value[0] == '0' {
		return "", contracts.Errorf("TAYAMA_ADMISSION_ACTIONS_RUN_ID 必须是正整数 Actions 运行 ID")
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return "", contracts.Errorf("TAYAMA_ADMISSION_ACTIONS_RUN_ID 必须是正整数 Actions 运行 ID")
		}
	}
	return value, nil
}

func currentAdmissionActionsRunID() (string, error) {
	return validateAdmissionActionsRunID(os.Getenv("TAYAMA_ADMISSION_ACTIONS_RUN_ID"))
}

func verifyAdmissionActionsRunRecord(record agentruntime.RunRecord) error {
	expected, err := currentAdmissionActionsRunID()
	if err != nil || expected == "" {
		return err
	}
	result, err := record.Result()
	if err != nil {
		return err
	}
	recorded := strings.TrimSpace(contracts.String(result, "admission_actions_run_id"))
	if recorded != expected {
		return contracts.Errorf(
			"准入结果绑定的原始 Actions admission run ID 不一致：期望 %s，实际 %q",
			expected, recorded,
		)
	}
	return nil
}

func finishAdmission(repo string, record agentruntime.RunRecord, extraWarnings []string) (map[string]any, error) {
	actionsRunID, err := currentAdmissionActionsRunID()
	if err != nil {
		return nil, err
	}
	if actionsRunID == "" {
		if existing, resultErr := record.Result(); resultErr == nil {
			actionsRunID, err = validateAdmissionActionsRunID(
				contracts.String(existing, "admission_actions_run_id"),
			)
			if err != nil {
				return nil, err
			}
		}
	}
	plan, err := contracts.ReadObject(filepath.Join(record.EvidencePath(), "plan.json"))
	if err != nil {
		return nil, err
	}
	selected := contracts.StringSlice(plan["selected"])
	results := make([]map[string]any, 0, len(selected))
	for _, name := range selected {
		item, err := contracts.ReadObject(filepath.Join(record.EvidencePath(), "gates", name+".json"))
		if err != nil {
			return nil, err
		}
		results = append(results, item)
	}
	var area map[string]any
	for _, item := range results {
		if contracts.String(item, "gate_id") == "scope" {
			area = item
			break
		}
	}
	input, err := record.Input()
	if err != nil {
		return nil, err
	}
	previous, notes := previousHigh(repo, contracts.String(input, "prev_run_id"))
	findings := MergeFindings(results)
	warnings := append([]string{}, contracts.StringSlice(plan["warnings"])...)
	warnings = append(warnings, notes...)
	warnings = append(warnings, extraWarnings...)
	for _, result := range results {
		warnings = append(warnings, contracts.StringSlice(result["warnings"])...)
	}
	files := contracts.StringSlice(area["files"])
	branchStop := contracts.IntValue(area["behind"]) > 0 &&
		contracts.String(area, "branch_policy") != "prompt"
	registryBlocked := false
	for _, result := range results {
		if contracts.String(result, "gate_id") == "registry" &&
			contracts.String(result, "status") == "BLOCKED" {
			registryBlocked = true
		}
	}
	status := ""
	reason := any(nil)
	if len(files) == 0 {
		status, reason = "SKIPPED", "相对基线没有增量"
	} else {
		required := map[string]bool{}
		for _, name := range contracts.StringSlice(plan["required"]) {
			required[name] = true
		}
		status = OverallStatus(results, required, findings)
		high := 0
		blockedReasons := []string{}
		for _, item := range findings {
			if IsOpenHigh(item) {
				high++
			}
		}
		for _, item := range results {
			if contracts.String(item, "status") == "BLOCKED" &&
				contracts.String(item, "reason") != "" {
				blockedReasons = append(blockedReasons, contracts.String(item, "reason"))
			}
		}
		missing := contracts.StringSlice(plan["missing"])
		if len(missing) > 0 {
			status = contracts.Worst([]string{status, "PARTIAL"})
		}
		if status == "PASS" {
			reason = "必需 Gate 全部完成，没有本次引入的 HIGH"
		} else if status == "BLOCKED" {
			if high > 0 {
				reason = fmt.Sprintf("本次引入 %d 个 HIGH", high)
			} else if len(blockedReasons) > 0 {
				reason = strings.Join(blockedReasons, "；")
			} else {
				reason = "本次存在阻断 Gate"
			}
		} else {
			unfinished := []string{}
			for _, result := range results {
				gateStatus := contracts.String(result, "status")
				if gateStatus == "NOT_RUN" || gateStatus == "PARTIAL" {
					unfinished = append(unfinished,
						contracts.String(result, "gate_id")+" "+gateStatus+"："+stringValue(result["reason"]))
				}
			}
			for _, name := range missing {
				unfinished = append(unfinished, "注册表缺少本次必须的 "+name)
			}
			reason = strings.Join(unfinished, "；")
		}
	}
	if branchStop && !registryBlocked {
		status = contracts.String(area, "status")
		reason = area["reason"]
	}
	pendingReview := false
	for _, result := range results {
		if contracts.String(result, "gate_id") == "review" && contracts.String(result, "status") == "PARTIAL" {
			pendingReview = true
		}
	}
	var action any
	if branchStop {
		action = "sync_branch"
	} else {
		switch status {
		case "BLOCKED":
			action = "fix_and_rerun"
		case "NOT_RUN":
			action = "fix_setup_and_rerun"
		case "PARTIAL":
			if pendingReview {
				action = "submit_review"
			} else {
				action = "complete_gates"
			}
		}
	}
	scope := map[string]any{}
	for _, key := range []string{
		"baseline", "baseline_ref", "merge_base", "head", "behind", "files", "kind",
		"committed", "uncommitted", "fingerprint", "branch_policy",
	} {
		scope[key] = area[key]
	}
	evidence := []string{"evidence/diff.patch"}
	var registrySource any
	if value, err := contracts.ReadObject(
		filepath.Join(record.EvidencePath(), "registry-source.json"),
	); err == nil {
		registrySource = value
		evidence = append(evidence, "evidence/registry-source.json")
	}
	var reviewQuality any
	var advisor any
	var harnessCalls any = []any{}
	for _, result := range results {
		evidence = append(evidence, contracts.StringSlice(result["evidence_refs"])...)
		if contracts.String(result, "gate_id") == "review" {
			reviewQuality = result["quality"]
			advisor = result["advisor"]
			if value, present := result["harness_calls"]; present {
				harnessCalls = value
			}
		}
	}
	result := map[string]any{
		"run_id": record.Identifier(), "mode": "admission", "status": status, "reason": reason,
		"scope": scope, "gates": gateSummary(results), "findings": findings,
		"warnings": warnings, "human_action": action, "evidence_refs": evidence,
		"compare": nil, "harness_calls": harnessCalls, "advisor": advisor,
	}
	if actionsRunID != "" {
		result["admission_actions_run_id"] = actionsRunID
	}
	if registrySource != nil {
		result["registry"] = registrySource
	}
	if reviewQuality != nil {
		result["review_quality"] = reviewQuality
	}
	if submitted, err := contracts.ReadObject(filepath.Join(record.EvidencePath(), "review-submitted.json")); err == nil {
		result["model"] = contracts.ModelMetadata(submitted["model"])
		if submitted["cost"] != nil {
			result["cost"] = submitted["cost"]
		}
	}
	for _, ref := range []string{
		"evidence/adapter/response.json",
		"evidence/adapter/" + evaluation.RunnerTelemetryArtifact,
		"evidence/adapter/runner-telemetry.json",
		"evidence/advisor/result.json",
		"evidence/advisor/response.json",
		"evidence/advisor/runner.log",
		"evidence/advisor/" + evaluation.RunnerTelemetryArtifact,
		"evidence/advisor/runner-telemetry.json",
	} {
		if record.HasEvidence(ref) && !containString(evidence, ref) {
			evidence = append(evidence, ref)
		}
	}
	result["evidence_refs"] = evidence
	if previous.loaded {
		result["compare"] = CompareRuns(contracts.String(input, "prev_run_id"), previous.items, findings, results)
	}
	return record.Finish(result, Card(result, rerun(repo, "admission", []string{"--prev-run-id", record.Identifier()})))
}

func buildAdmissionContext(
	replayDir string,
	record *agentruntime.Run,
	files []string,
	deadline time.Time,
) ([]string, []string) {
	warnings := []string{}
	fail := func(err error) ([]string, []string) {
		message := "生成门禁仓库上下文失败：" + err.Error()
		warnings = append(warnings, message)
		_ = record.Trace("collect_context", "failed", agentruntime.TraceOptions{
			Tool: "repocontext", Detail: message,
		})
		return []string{}, warnings
	}
	if !time.Now().Before(deadline) {
		return fail(contracts.Errorf("准入运行时限已到"))
	}
	workspace, err := workspaceFromReplay(replayDir)
	if err != nil {
		return fail(err)
	}
	patch, truncated, err := contracts.ReadRegularFile(
		filepath.Join(record.Evidence, "diff.patch"), agentruntime.MaxGitOutputBytes,
	)
	if err != nil {
		if closeErr := workspace.Close(); closeErr != nil {
			err = contracts.Errorf("%v；清理回放快照失败：%v", err, closeErr)
		}
		return fail(err)
	}
	if truncated {
		err = contracts.Errorf(
			"增量补丁超过 %d 字节大小上限", agentruntime.MaxGitOutputBytes,
		)
		if closeErr := workspace.Close(); closeErr != nil {
			err = contracts.Errorf("%v；清理回放快照失败：%v", err, closeErr)
		}
		return fail(err)
	}
	contextDeadline := time.Now().Add(20 * time.Second)
	if contextDeadline.After(deadline) {
		contextDeadline = deadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), contextDeadline)
	manifest, contextErr := repocontext.BuildAndWrite(ctx, workspace.Path, record, repocontext.Options{
		SeedFiles: files,
		Query:     string(patch),
	})
	cancel()
	closeErr := workspace.Close()
	if contextErr != nil {
		if closeErr != nil {
			contextErr = contracts.Errorf("%v；清理回放快照失败：%v", contextErr, closeErr)
		}
		return fail(contextErr)
	}
	refs := manifest.EvidenceRefs
	warnings = append(warnings, manifest.Warnings...)
	if closeErr != nil {
		warnings = append(warnings, "清理门禁上下文回放快照失败："+closeErr.Error())
	}
	status := "ok"
	if len(warnings) > 0 {
		status = "partial"
	}
	_ = record.Trace("collect_context", status, agentruntime.TraceOptions{
		Tool: "repocontext", OutputRef: contextPackRef,
		Detail: fmt.Sprintf("%d 个相关文件", len(manifest.Results)),
	})
	return refs, warnings
}

func Admission(repoRoot, baseline, previous string) (map[string]any, error) {
	return admission(repoRoot, baseline, previous, "", false, true)
}

// AdmissionWithAdvisor records an explicit user request for a second opinion.
func AdmissionWithAdvisor(repoRoot, baseline, previous string, requested bool) (map[string]any, error) {
	return admission(repoRoot, baseline, previous, "", requested, true)
}

// AdmissionWithRegistry binds admission to an explicit trusted registry commit.
func AdmissionWithRegistry(
	repoRoot, baseline, previous, registryRef string,
	advisorRequested bool,
) (map[string]any, error) {
	return admission(repoRoot, baseline, previous, registryRef, advisorRequested, true)
}

func admission(
	repoRoot, baseline, previous, registryRef string,
	advisorRequested, bindWorkflow bool,
) (map[string]any, error) {
	extra := map[string]any{}
	if advisorRequested {
		extra["advisor_requested"] = true
	}
	if strings.TrimSpace(registryRef) != "" {
		extra["registry_ref"] = strings.TrimSpace(registryRef)
	}
	record, repo, err := start(repoRoot, "admission", baseline, previous, extra, bindWorkflow)
	if err != nil {
		return nil, err
	}
	if err := requireGitRepo(repo); err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "admission", err.Error())
	}
	resolvedBaseline, resolvedRef, base, trustedRegistry, err := resolveAdmissionRegistry(
		repo, baseline, registryRef,
	)
	if err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "admission", err.Error())
	}
	config := trustedRegistry.Config
	deadline := time.Now().Add(time.Duration(config.RunSeconds * float64(time.Second)))
	input, err := record.Input()
	if err != nil {
		return nil, err
	}
	if input["baseline"] == nil {
		input["baseline"] = resolvedBaseline
		if err := record.SetBaseline(resolvedBaseline); err != nil {
			return nil, err
		}
	}
	replayDir := filepath.Join(record.Evidence, "replay")
	replayCtx, replayCancel := context.WithDeadline(context.Background(), deadline)
	var area map[string]any
	var registryCandidateErr error
	var registryCandidateMatches bool
	_, err = captureStableWorkspace(repo, base, func(snapshot workspaceSnapshot) error {
		var captureErr error
		area, captureErr = runScopeFromBase(
			repo, record, resolvedBaseline, resolvedRef, base,
			snapshot.fingerprint, snapshot.head, config.BranchPolicy,
		)
		if captureErr != nil {
			return captureErr
		}
		candidate, candidateErr := LoadRegistry(repo)
		if candidateErr != nil {
			registryCandidateErr = candidateErr
		} else {
			registryCandidateMatches = reflect.DeepEqual(config, candidate)
		}
		patch, truncated, captureErr := contracts.ReadRegularFile(
			filepath.Join(record.Evidence, "diff.patch"), agentruntime.MaxGitOutputBytes,
		)
		if captureErr != nil {
			return captureErr
		}
		if truncated {
			return contracts.Errorf("增量补丁超过 %d 字节大小上限", agentruntime.MaxGitOutputBytes)
		}
		return saveReplay(
			replayCtx, repo, replayDir, base, string(patch), input,
			trustedRegistry,
		)
	})
	replayCancel()
	if err != nil {
		_ = record.Trace("replay_bundle", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "admission", "无法保存一致的运行快照："+err.Error())
	}
	if err := record.Trace("gate:scope", contracts.String(area, "status"), agentruntime.TraceOptions{
		Tool: "git", OutputRef: "evidence/gates/scope.json",
		Detail: fmt.Sprintf("%d 个文件", len(contracts.StringSlice(area["files"]))),
	}); err != nil {
		return nil, err
	}
	if err := record.Trace("replay_bundle", "ok", agentruntime.TraceOptions{
		OutputRef: "evidence/replay/manifest.json",
	}); err != nil {
		return nil, err
	}
	registryEvidence := registrySourceValue(trustedRegistry)
	registryEvidence["worktree_valid"] = registryCandidateErr == nil
	registryEvidence["worktree_matches"] = registryCandidateMatches
	if registryCandidateErr != nil {
		registryEvidence["worktree_error"] = registryCandidateErr.Error()
	}
	if err := record.WriteJSONFile("evidence/registry-source.json", registryEvidence); err != nil {
		return nil, err
	}
	if registryCandidateErr != nil || !registryCandidateMatches {
		reason := "候选工作区注册表与可信基线语义不一致；修改门禁策略需先通过受保护基线变更"
		if registryCandidateErr != nil {
			reason = "候选工作区注册表无效：" + registryCandidateErr.Error()
		}
		registryResult := map[string]any{
			"gate_id": "registry", "status": "BLOCKED", "reason": reason,
			"warnings": []string{}, "evidence_refs": []string{
				"evidence/replay/manifest.json", "evidence/registry-source.json",
			},
		}
		if err := record.WriteJSONFile("evidence/gates/registry.json", registryResult); err != nil {
			return nil, err
		}
		plan := map[string]any{
			"selected": []string{"scope", "registry"}, "required": []string{"scope", "registry"},
			"missing": []string{}, "warnings": []string{},
		}
		if err := record.WriteJSONFile("evidence/plan.json", plan); err != nil {
			return nil, err
		}
		_ = record.Trace("gate:registry", "BLOCKED", agentruntime.TraceOptions{
			OutputRef: "evidence/gates/registry.json", Detail: reason,
		})
		return finishAdmission(repo, record, nil)
	}
	configSelected := config.Select("admission")
	if len(contracts.StringSlice(area["files"])) == 0 {
		configSelected = []GateConfig{{ID: "scope", Required: true}}
	}
	selected := []string{}
	required := []string{}
	selectedSet := map[string]bool{}
	for _, item := range configSelected {
		selected = append(selected, item.ID)
		selectedSet[item.ID] = true
		if item.Required {
			required = append(required, item.ID)
		}
	}
	if contracts.IntValue(area["behind"]) > 0 && config.BranchPolicy != "prompt" {
		plan := map[string]any{
			"selected": []string{"scope"}, "required": []string{"scope"},
			"missing": []string{}, "warnings": []string{},
		}
		if err := record.WriteJSONFile("evidence/plan.json", plan); err != nil {
			return nil, err
		}
		return finishAdmission(repo, record, nil)
	}
	missing := []string{}
	requiredByKind := []string{}
	switch contracts.String(area, "kind") {
	case "docs":
		requiredByKind = []string{"review"}
	case "tests":
		requiredByKind = []string{"review", "unit-test"}
	}
	for _, name := range requiredByKind {
		if !selectedSet[name] {
			missing = append(missing, name)
		}
	}
	results := []map[string]any{area}
	jobs := []scriptGateJob{}
	for _, gate := range configSelected {
		if gate.ID == "scope" || gate.Runner != "script" {
			continue
		}
		command := gate.Command
		switch gate.ID {
		case "lint":
			command = config.Commands["lint"]
		case "unit-test":
			command = config.Commands["test"]
		}
		job := scriptGateJob{
			ID: gate.ID, Command: command,
			Prepare: config.Commands["prepare"], Ranges: area["changed_lines"],
			SkipReason:     scriptGateSkipReason(gate, area),
			TimeoutSeconds: gate.TimeoutSeconds, Required: gate.Required,
			Areas: append([]string(nil), gate.Areas...), Custom: gate.Custom,
			ObservedArea: contracts.String(area, "kind"),
			Materialize: func(context.Context) (*agentruntime.CacheDirectoryLease, error) {
				return workspaceFromReplay(replayDir)
			},
		}
		if gate.ID == "unit-test" {
			files := append([]string(nil), contracts.StringSlice(area["files"])...)
			job.Check = func(workspace string) string {
				return relatedTestGap(workspace, files)
			}
		}
		jobs = append(jobs, job)
	}
	gateResults, err := runScriptGateJobs(record, jobs, config.GateSeconds, deadline)
	if err != nil {
		return nil, err
	}
	results = append(results, gateResults...)
	warnings := []string{}
	if selectedSet["review"] {
		contextRefs, contextWarnings := buildAdmissionContext(
			replayDir, record, contracts.StringSlice(area["files"]), deadline,
		)
		previous, _ := previousHigh(repo, previous)
		if _, err := PendingReview(
			record, area, MergeFindings(results), previous.items, contextRefs, contextWarnings,
		); err != nil {
			return nil, err
		}
	}
	plan := map[string]any{
		"selected": selected, "required": required, "missing": missing, "warnings": warnings,
		"area": contracts.String(area, "kind"),
	}
	if err := record.WriteJSONFile("evidence/plan.json", plan); err != nil {
		return nil, err
	}
	return finishAdmission(repo, record, nil)
}

func SubmitReview(runID string, submitted map[string]any, repoRoot string) (map[string]any, error) {
	return submitReview(runID, submitted, repoRoot, true)
}

// SubmitReviewRecorded is the explicit compatibility path for a
// model-produced review file. It accepts recorded Harness calls without a
// platform ledger; formal AgentReview and real backtests continue to require
// the platform execution ledger through SubmitReview.
func SubmitReviewRecorded(runID string, submitted map[string]any, repoRoot string) (map[string]any, error) {
	return submitReview(runID, submitted, repoRoot, false)
}

func submitReview(
	runID string,
	submitted map[string]any,
	repoRoot string,
	requirePlatformHarness bool,
) (map[string]any, error) {
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	repo := root
	top, ok, err := agentruntime.Toplevel(root)
	if err != nil {
		return nil, err
	}
	if ok {
		repo = top
	}
	record, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	err = record.Update(func(update *agentruntime.RunUpdate) error {
		var updateErr error
		result, updateErr = submitReviewUpdate(
			repo, update, submitted, requirePlatformHarness,
		)
		return updateErr
	})
	return result, err
}

func submitReviewUpdate(
	repo string,
	record *agentruntime.RunUpdate,
	submitted map[string]any,
	requirePlatformHarness bool,
) (map[string]any, error) {
	input, err := record.Input()
	if err != nil {
		return nil, err
	}
	if contracts.String(input, "mode") != "admission" {
		return nil, contracts.Errorf("%s 没有等待提交的审查", record.Identifier())
	}
	if _, err := os.Stat(filepath.Join(record.Evidence, "review-request.json")); err != nil {
		return nil, contracts.Errorf("%s 没有等待提交的审查", record.Identifier())
	}
	old, err := record.Result()
	if err != nil {
		return nil, err
	}
	if err := verifyAdmissionActionsRunRecord(record); err != nil {
		return nil, err
	}
	if contracts.String(old, "human_action") != "submit_review" && contracts.String(old, "status") != "NOT_RUN" {
		return nil, contracts.Errorf("%s 的审查已完成；代码有变化请重新运行 admission", record.Identifier())
	}
	area, err := contracts.ReadObject(filepath.Join(record.Evidence, "gates", "scope.json"))
	if err != nil {
		return nil, err
	}
	current, err := agentruntime.Fingerprint(repo, contracts.String(area, "merge_base"))
	if err != nil {
		return nil, err
	}
	if current != contracts.String(area, "fingerprint") {
		return nil, contracts.Errorf("审查期间代码已变化，本次证据过期，请重新运行 admission")
	}
	if err := record.WriteJSONFile("evidence/review-submitted.json", submitted); err != nil {
		return nil, err
	}
	previous, _ := previousHigh(repo, contracts.String(input, "prev_run_id"))
	if _, err := acceptReview(
		repo, record, area, submitted, previous.items, requirePlatformHarness,
	); err != nil {
		return nil, err
	}
	return finishAdmission(repo, record, nil)
}

func latestAdmission(repo string) (*agentruntime.Run, error) {
	entries, err := os.ReadDir(filepath.Join(repo, "runs"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, contracts.Errorf("无法读取运行记录：%v", err)
	}
	names := []string{}
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), "-gate-") {
			names = append(names, entry.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		run, err := agentruntime.OpenRun(repo, name)
		if err != nil {
			return nil, err
		}
		input, err := run.Input()
		if err != nil {
			return nil, err
		}
		if contracts.String(input, "mode") == "admission" {
			return run, nil
		}
	}
	return nil, nil
}

func releaseAdmission(repo, runID string) (*agentruntime.Run, error) {
	if strings.TrimSpace(runID) == "" {
		return latestAdmission(repo)
	}
	run, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		return nil, err
	}
	input, err := run.Input()
	if err != nil {
		return nil, err
	}
	if contracts.String(input, "mode") != "admission" {
		return nil, contracts.Errorf("%s 不是准入运行", runID)
	}
	return run, nil
}

func Release(repoRoot, signoffBy string, submissions ...map[string]any) (map[string]any, error) {
	return ReleaseRun(repoRoot, "", signoffBy, submissions...)
}

func ReleaseRun(
	repoRoot, admissionRunID, signoffBy string,
	submissions ...map[string]any,
) (map[string]any, error) {
	signer := strings.TrimSpace(signoffBy)
	var submitted map[string]any
	if len(submissions) > 0 {
		submitted = submissions[0]
	}
	record, repo, err := start(repoRoot, "release", "", "", map[string]any{
		"human_signoff": signer != "", "signoff_by": signer,
	}, true)
	if err != nil {
		return nil, err
	}
	if err := requireGitRepo(repo); err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "release", err.Error())
	}
	latest, err := releaseAdmission(repo, admissionRunID)
	if err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "release", err.Error())
	}
	var latestIntegrityErr error
	var latestResult map[string]any
	admissionActionsRunID := ""
	if latest != nil {
		latestIntegrityErr = latest.VerifyIntegrity()
		if latestIntegrityErr == nil {
			latestResult, err = latest.Result()
			if err != nil {
				return nil, err
			}
			if err := verifyAdmissionActionsRunRecord(latest); err != nil {
				_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
				return notRun(record, repo, "release", err.Error())
			}
			admissionActionsRunID, err = validateAdmissionActionsRunID(
				contracts.String(latestResult, "admission_actions_run_id"),
			)
			if err != nil {
				_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
				return notRun(record, repo, "release", err.Error())
			}
		}
	}
	var latestRegistryErr error
	var registry registrySnapshot
	var fallbackBase string
	if latest != nil && latestIntegrityErr == nil {
		registry, latestRegistryErr = loadReplayRegistry(
			filepath.Join(latest.Evidence, "replay"),
		)
	}
	if latest == nil || latestIntegrityErr != nil || latestRegistryErr != nil {
		_, _, fallbackBase, registry, err = resolveAdmissionRegistry(repo, "", "")
		if err != nil {
			_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
			return notRun(record, repo, "release", "无法载入可信基线注册表："+err.Error())
		}
	}
	config := registry.Config
	deadline := time.Now().Add(time.Duration(config.RunSeconds * float64(time.Second)))
	registryEvidence := registrySourceValue(registry)
	if err := record.WriteJSONFile("evidence/registry-source.json", registryEvidence); err != nil {
		return nil, err
	}
	var area map[string]any
	if latest != nil && latestIntegrityErr == nil {
		area, _ = latestResult["scope"].(map[string]any)
	}
	base := ""
	if area != nil {
		base = contracts.String(area, "merge_base")
	} else if fallbackBase != "" {
		base = fallbackBase
	} else {
		_, _, base, err = MergeBase(repo, config.Baseline)
		if err != nil {
			_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
			return notRun(record, repo, "release", err.Error())
		}
	}
	initialSnapshot, err := readWorkspaceSnapshot(repo, base)
	if err != nil {
		return nil, err
	}
	current := initialSnapshot.fingerprint
	items := []map[string]any{}
	check := func(id, name, status, detail string) {
		items = append(items, map[string]any{
			"id": id, "name": name, "status": status, "detail": detail,
		})
		_ = record.Trace("check:"+id, status, agentruntime.TraceOptions{Detail: detail})
	}
	if latest == nil {
		check("R1", "最近一次 admission", "BLOCKED", "没有 admission 记录")
	} else if latestIntegrityErr != nil {
		check("R1", "最近一次 admission", "NOT_RUN",
			latest.RunID+" 证据完整性校验失败："+latestIntegrityErr.Error())
	} else if latestRegistryErr != nil {
		check("R1", "最近一次 admission", "NOT_RUN",
			latest.RunID+" 缺少可信注册表证据："+latestRegistryErr.Error())
	} else {
		if contracts.String(latestResult, "status") != "PASS" {
			check("R1", "最近一次 admission", "BLOCKED",
				latest.RunID+" 为 "+contracts.String(latestResult, "status"))
		} else if current != contracts.String(area, "fingerprint") {
			check("R1", "最近一次 admission", "BLOCKED", latest.RunID+" 之后代码有变化，需重新准入")
		} else {
			check("R1", "最近一次 admission", "PASS", latest.RunID)
		}
	}
	selected := config.Select("release")
	materialize := func(ctx context.Context) (*agentruntime.CacheDirectoryLease, error) {
		var workspace *agentruntime.CacheDirectoryLease
		_, err := captureStableWorkspace(repo, base, func(snapshot workspaceSnapshot) error {
			if snapshot != initialSnapshot {
				return contracts.Errorf("工作区在准出检查期间发生变化，请重新运行 admission")
			}
			patch, err := currentPatch(repo, base)
			if err != nil {
				return contracts.Errorf("无法保存当前快照：%v", err)
			}
			input, err := record.Input()
			if err != nil {
				return contracts.Errorf("无法读取运行输入：%v", err)
			}
			workspace, err = workspaceFromRepo(ctx, repo, base, patch, input, registry)
			return err
		})
		return workspace, err
	}
	areaKind := contracts.String(area, "kind")
	includeUnit := false
	customGates := []GateConfig{}
	jobs := []scriptGateJob{}
	for _, selectedGate := range selected {
		gate := selectedGate
		switch {
		case gate.ID == "unit-test":
			includeUnit = true
			skipReason := ""
			if areaKind == "docs" && current == contracts.String(area, "fingerprint") {
				skipReason = docSkip
			}
			files := []string{}
			if area != nil {
				files = append(files, contracts.StringSlice(area["files"])...)
			}
			jobs = append(jobs, scriptGateJob{
				ID: "unit-test", Command: config.Commands["test"],
				Prepare: config.Commands["prepare"], Ranges: map[string]any{},
				SkipReason: skipReason, Required: gate.Required,
				Areas: append([]string(nil), gate.Areas...), ObservedArea: areaKind,
				Materialize: materialize,
				Check: func(workspace string) string {
					return relatedTestGap(workspace, files)
				},
			})
		case gate.Custom && gate.Runner == "script":
			customGates = append(customGates, gate)
			ranges := map[string]any{}
			if value, ok := area["changed_lines"].(map[string]any); ok {
				ranges = value
			}
			jobs = append(jobs, scriptGateJob{
				ID: gate.ID, Command: gate.Command,
				Prepare: config.Commands["prepare"], Ranges: ranges,
				SkipReason:     scriptGateSkipReason(gate, area),
				TimeoutSeconds: gate.TimeoutSeconds, Required: gate.Required,
				Areas: append([]string(nil), gate.Areas...), Custom: true,
				ObservedArea: areaKind, Materialize: materialize,
			})
		}
	}
	gateResults := []map[string]any{}
	if len(jobs) > 0 {
		var err error
		gateResults, err = runScriptGateJobs(record, jobs, config.GateSeconds, deadline)
		if err != nil {
			return nil, err
		}
	}
	results := append([]map[string]any(nil), gateResults...)
	byID := map[string]map[string]any{}
	for _, result := range gateResults {
		byID[contracts.String(result, "gate_id")] = result
	}
	if includeUnit {
		result := byID["unit-test"]
		status := contracts.String(result, "status")
		if status == "SKIPPED" {
			status = "PASS"
		}
		detail := stringValue(result["reason"])
		if detail == "" {
			detail = "通过：" + contracts.String(result, "command")
		}
		check("R2", "单测", status, detail)
	} else {
		check("R2", "单测", "NOT_RUN", "注册表的 release 未包含 unit-test")
	}
	for _, gate := range customGates {
		result := byID[gate.ID]
		status := contracts.String(result, "status")
		if status == "SKIPPED" {
			status = "PASS"
		}
		detail := stringValue(result["reason"])
		if detail == "" {
			detail = "通过：" + contracts.String(result, "command")
		}
		check("gate:"+gate.ID, "自定义 Gate "+gate.ID, status, detail)
		item := items[len(items)-1]
		item["gate_id"], item["required"] = gate.ID, gate.Required
		item["areas"] = append([]string(nil), gate.Areas...)
		item["area"] = areaKind
	}
	if latest != nil {
		high := []string{}
		for _, item := range contracts.Objects(latestResult["findings"]) {
			if IsOpenHigh(item) {
				high = append(high, contracts.String(item, "id"))
			}
		}
		detail := "0 个"
		if len(high) > 0 {
			detail = strings.Join(high, "、")
		}
		status := "PASS"
		if len(high) > 0 {
			status = "BLOCKED"
		}
		check("R3", "未关闭的本次 HIGH", status, detail)
	} else {
		check("R3", "未关闭的本次 HIGH", "BLOCKED", "没有 admission 记录，无法证明为 0")
	}
	if signer != "" {
		check("R4", "人工签字", "PASS", signer)
	} else {
		check("R4", "人工签字", "NEEDS_HUMAN", "尚未签字")
	}
	harnessCalls := []map[string]any{}
	if submitted == nil {
		check("R5", "Harness 质量核对", "PARTIAL",
			"缺少 Harness 调用；请实际执行 harness-quality 并用 --file 提交")
	} else {
		if err := record.WriteJSONFile("evidence/release-submitted.json", submitted); err != nil {
			return nil, err
		}
		calls, problems, err := harness.RecordRecorded(record, harness.Policy{
			Agent: "gate", InputRef: "evidence/release-submitted.json",
			Allowed: []string{"harness-quality"}, Required: []string{"harness-quality"},
			Sections: map[string][]string{"harness-quality": {"## 真实检查", "## 人工签字"}},
		}, submitted)
		if err != nil {
			return nil, err
		}
		if len(problems) > 0 {
			check("R5", "Harness 质量核对", "PARTIAL", strings.Join(problems, "；"))
		} else {
			harnessCalls = calls
			check("R5", "Harness 质量核对", "PASS", "已记录 harness-quality 调用和产物")
		}
	}
	knowledgePolicyEvidence := ""
	if config.KnowledgePolicy == "block" {
		policyResult := evaluateKnowledgePolicy(repo)
		if err := record.WriteJSONFile("evidence/knowledge-policy.json", policyResult); err != nil {
			return nil, err
		}
		knowledgePolicyEvidence = "evidence/knowledge-policy.json"
		check("R6", "知识同步", policyResult.Status, policyResult.Detail)
	}
	statuses := []string{}
	for _, item := range items {
		if !releaseCheckRequired(item) {
			continue
		}
		statuses = append(statuses, contracts.String(item, "status"))
	}
	status := contracts.Worst(statuses)
	afterSnapshot, err := readWorkspaceSnapshot(repo, base)
	if err != nil {
		return nil, err
	}
	if afterSnapshot != initialSnapshot {
		return notRun(record, repo, "release", "准出期间工作区发生变化，请重新运行 admission")
	}
	failed := []string{}
	for _, item := range items {
		if !releaseCheckRequired(item) {
			continue
		}
		if contracts.String(item, "status") == status {
			failed = append(failed, contracts.String(item, "id")+" "+contracts.String(item, "detail"))
		}
	}
	reason := "准出检查全部通过"
	if status != "PASS" {
		reason = strings.Join(failed, "；")
	}
	actionMap := map[string]any{
		"NEEDS_HUMAN": "signoff", "BLOCKED": "fix_and_rerun",
		"NOT_RUN": "fix_setup_and_rerun", "PARTIAL": "run_harness_quality",
	}
	evidence := []string{"evidence/registry-source.json"}
	for _, result := range results {
		evidence = append(evidence, contracts.StringSlice(result["evidence_refs"])...)
	}
	if knowledgePolicyEvidence != "" {
		evidence = append(evidence, knowledgePolicyEvidence)
	}
	if len(harnessCalls) > 0 {
		evidence = append(evidence, "evidence/harness/calls.json")
		for _, call := range harnessCalls {
			evidence = append(evidence, contracts.String(call, "artifact_ref"))
		}
	}
	result := map[string]any{
		"run_id": record.RunID, "mode": "release", "status": status, "reason": reason,
		"checks": items, "gates": gateSummary(results), "findings": MergeFindings(results),
		"warnings": []string{}, "admission_run_id": nil, "human_action": actionMap[status],
		"evidence_refs": evidence, "harness_calls": harnessCalls, "registry": registryEvidence,
	}
	if latest != nil {
		result["admission_run_id"] = latest.RunID
	}
	if admissionActionsRunID != "" {
		result["admission_actions_run_id"] = admissionActionsRunID
	}
	return record.Finish(result, Card(result, rerun(repo, "release", nil)))
}
