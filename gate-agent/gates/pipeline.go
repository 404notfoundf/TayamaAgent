package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/harness"
	agentruntime "tayamaagent.local/platform/runtime"
)

const docSkip = "仅文档变更，不适用"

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

func preconditions(repo string) (Registry, error) {
	if _, ok, err := agentruntime.Toplevel(repo); err != nil {
		return Registry{}, err
	} else if !ok {
		return Registry{}, contracts.Errorf("业务仓不是 git 仓库")
	}
	return LoadRegistry(repo)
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
		summary[index] = map[string]any{
			"id": contracts.String(item, "gate_id"), "status": contracts.String(item, "status"),
			"reason": item["reason"], "evidence_ref": "evidence/gates/" + contracts.String(item, "gate_id") + ".json",
		}
	}
	return summary
}

func finishAdmission(repo string, record agentruntime.RunRecord, extraWarnings []string) (map[string]any, error) {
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
		for _, item := range findings {
			if IsOpenHigh(item) {
				high++
			}
		}
		missing := contracts.StringSlice(plan["missing"])
		if len(missing) > 0 {
			status = contracts.Worst([]string{status, "PARTIAL"})
		}
		if status == "PASS" {
			reason = "必需 Gate 全部完成，没有本次引入的 HIGH"
		} else if status == "BLOCKED" {
			reason = fmt.Sprintf("本次引入 %d 个 HIGH", high)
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
	if branchStop {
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
	if reviewQuality != nil {
		result["review_quality"] = reviewQuality
	}
	if submitted, err := contracts.ReadObject(filepath.Join(record.EvidencePath(), "review-submitted.json")); err == nil {
		result["model"] = contracts.ModelMetadata(submitted["model"])
	}
	if previous.loaded {
		result["compare"] = CompareRuns(contracts.String(input, "prev_run_id"), previous.items, findings, results)
	}
	return record.Finish(result, Card(result, rerun(repo, "admission", []string{"--prev-run-id", record.Identifier()})))
}

func Admission(repoRoot, baseline, previous string) (map[string]any, error) {
	return admission(repoRoot, baseline, previous, false, true)
}

// AdmissionWithAdvisor records an explicit user request for a second opinion.
func AdmissionWithAdvisor(repoRoot, baseline, previous string, requested bool) (map[string]any, error) {
	return admission(repoRoot, baseline, previous, requested, true)
}

func admission(
	repoRoot, baseline, previous string,
	advisorRequested, bindWorkflow bool,
) (map[string]any, error) {
	extra := map[string]any{}
	if advisorRequested {
		extra["advisor_requested"] = true
	}
	record, repo, err := start(repoRoot, "admission", baseline, previous, extra, bindWorkflow)
	if err != nil {
		return nil, err
	}
	config, err := preconditions(repo)
	if err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "admission", err.Error())
	}
	deadline := time.Now().Add(time.Duration(config.RunSeconds * float64(time.Second)))
	baselineName := firstNonEmpty(baseline, config.Baseline)
	resolvedBaseline, ref, base, err := MergeBase(repo, baselineName)
	if err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "admission", err.Error())
	}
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
	_, err = captureStableWorkspace(repo, base, func(snapshot workspaceSnapshot) error {
		var captureErr error
		area, captureErr = runScopeFromBase(
			repo, record, resolvedBaseline, ref, base,
			snapshot.fingerprint, snapshot.head, config.BranchPolicy,
		)
		if captureErr != nil {
			return captureErr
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
			filepath.Join(repo, "gates", "registry.yml"),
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
	for _, gateID := range []string{"lint", "unit-test"} {
		if !selectedSet[gateID] {
			continue
		}
		skipReason := ""
		if contracts.String(area, "kind") == "docs" {
			skipReason = docSkip
		}
		job := scriptGateJob{
			ID: gateID, Command: config.Commands[commandKey[gateID]],
			Prepare: config.Commands["prepare"], Ranges: area["changed_lines"],
			SkipReason: skipReason,
			Materialize: func(context.Context) (*agentruntime.CacheDirectoryLease, error) {
				return workspaceFromReplay(replayDir)
			},
		}
		if gateID == "unit-test" {
			files := contracts.StringSlice(area["files"])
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
		previous, _ := previousHigh(repo, previous)
		if _, err := PendingReview(record, area, MergeFindings(results), previous.items); err != nil {
			return nil, err
		}
	}
	plan := map[string]any{
		"selected": selected, "required": required, "missing": missing, "warnings": warnings,
	}
	if err := record.WriteJSONFile("evidence/plan.json", plan); err != nil {
		return nil, err
	}
	return finishAdmission(repo, record, nil)
}

func SubmitReview(runID string, submitted map[string]any, repoRoot string) (map[string]any, error) {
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
		result, updateErr = submitReviewUpdate(repo, update, submitted)
		return updateErr
	})
	return result, err
}

func submitReviewUpdate(repo string, record *agentruntime.RunUpdate, submitted map[string]any) (map[string]any, error) {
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
	if _, err := AcceptReview(repo, record, area, submitted, previous.items); err != nil {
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
	config, err := preconditions(repo)
	if err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "release", err.Error())
	}
	deadline := time.Now().Add(time.Duration(config.RunSeconds * float64(time.Second)))
	latest, err := releaseAdmission(repo, admissionRunID)
	if err != nil {
		_ = record.Trace("prepare", "NOT_RUN", agentruntime.TraceOptions{Detail: err.Error()})
		return notRun(record, repo, "release", err.Error())
	}
	var latestIntegrityErr error
	if latest != nil {
		latestIntegrityErr = latest.VerifyIntegrity()
	}
	var area map[string]any
	if latest != nil && latestIntegrityErr == nil {
		result, err := latest.Result()
		if err != nil {
			return nil, err
		}
		area, _ = result["scope"].(map[string]any)
	}
	base := ""
	if area != nil {
		base = contracts.String(area, "merge_base")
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
	} else {
		latestResult, _ := latest.Result()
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
	includeUnit := false
	for _, item := range selected {
		if item.ID == "unit-test" {
			includeUnit = true
		}
	}
	results := []map[string]any{}
	if includeUnit {
		docsOnly := area != nil && contracts.String(area, "kind") == "docs" && current == contracts.String(area, "fingerprint")
		skipReason := ""
		if docsOnly {
			skipReason = docSkip
		}
		files := []string{}
		if area != nil {
			files = contracts.StringSlice(area["files"])
		}
		job := scriptGateJob{
			ID: "unit-test", Command: config.Commands["test"],
			Prepare: config.Commands["prepare"], Ranges: map[string]any{},
			SkipReason: skipReason,
			Materialize: func(ctx context.Context) (*agentruntime.CacheDirectoryLease, error) {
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
					workspace, err = workspaceFromRepo(ctx, repo, base, patch, input)
					return err
				})
				return workspace, err
			},
			Check: func(workspace string) string {
				return relatedTestGap(workspace, files)
			},
		}
		gateResults, err := runScriptGateJobs(record, []scriptGateJob{job}, config.GateSeconds, deadline)
		if err != nil {
			return nil, err
		}
		result := gateResults[0]
		results = append(results, result)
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
	if latest != nil {
		latestResult, _ := latest.Result()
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
		calls, problems, err := harness.Record(record, harness.Policy{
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
	evidence := []string{}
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
		"evidence_refs": evidence, "harness_calls": harnessCalls,
	}
	if latest != nil {
		result["admission_run_id"] = latest.RunID
	}
	return record.Finish(result, Card(result, rerun(repo, "release", nil)))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
