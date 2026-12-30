package diagnose

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	"tayamaagent.local/platform/harness"
	"tayamaagent.local/platform/repocontext"
	agentruntime "tayamaagent.local/platform/runtime"
)

var (
	confidenceValues = map[string]bool{"confirmed": true, "likely": true, "unverified": true}
	verdictValues    = map[string]bool{"confirmed": true, "corrected": true, "rejected": true}
	diagnoseHarness  = []string{"diagnosing-bugs", "performance-toolkit", "research"}
)

func harnessRequirements(symptom, command string, texts []string, timedOut bool) []string {
	required := []string{"diagnosing-bugs"}
	haystack := strings.ToLower(strings.Join(append([]string{symptom, command}, texts...), "\n"))
	performance := timedOut
	for _, keyword := range []string{
		"timeout", "timed out", "超时", "oom", "out of memory", "内存不足",
		"cpu", "high latency", "latency", "高延迟", "延迟", "performance", "性能", "slow", "太慢",
	} {
		if strings.Contains(haystack, keyword) {
			performance = true
			break
		}
	}
	if performance {
		required = append(required, "performance-toolkit")
	}
	return required
}

func repoRoot(explicit string) (string, error) {
	root, err := agentruntime.BusinessRepoRoot(explicit)
	if err != nil {
		return "", err
	}
	top, ok, err := agentruntime.Toplevel(root)
	if err != nil {
		return "", err
	}
	if ok {
		return top, nil
	}
	return root, nil
}

func state(repo string) (string, bool) {
	value, err := agentruntime.Fingerprint(repo, "HEAD")
	return value, err == nil
}

func copyMap(source map[string]any) map[string]any {
	result := make(map[string]any, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func object(value any) map[string]any {
	if item, ok := value.(map[string]any); ok {
		return item
	}
	return map[string]any{}
}

func finish(record agentruntime.RunRecord, result map[string]any) (map[string]any, error) {
	base := map[string]any{
		"run_id": record.Identifier(), "symptom": "", "evidence_refs": []any{}, "warnings": []any{},
	}
	input, err := record.Input()
	if err != nil {
		return nil, err
	}
	if _, ok := result["harness"]; !ok {
		result["harness"] = harness.Describe(
			harnessRequirements(contracts.String(input, "symptom"), contracts.String(input, "command"), nil, false),
			[]string{"research"},
		)
	}
	base["symptom"] = input["symptom"]
	for key, value := range result {
		base[key] = value
	}
	return record.Finish(base, card(base))
}

func card(result map[string]any) string {
	var body strings.Builder
	fmt.Fprintf(&body, "# 诊断结果：%s\n\n", contracts.String(result, "status"))
	fmt.Fprintf(&body, "- run_id：`%s`\n", contracts.String(result, "run_id"))
	fmt.Fprintf(&body, "- 现象：%s\n", contracts.String(result, "symptom"))
	loop := object(result["feedback_loop"])
	reproduced := "否"
	if contracts.Bool(loop, "reproduced") {
		reproduced = "是"
	}
	exitCode := compactNone
	if value, ok := loop["exit_code"]; ok && value != nil {
		exitCode = fmt.Sprint(value)
	}
	fmt.Fprintf(&body, "- 已复现：%s（退出码 %s）\n\n", reproduced, exitCode)
	body.WriteString("## 已采集证据\n\n")
	refs := contracts.StringSlice(result["evidence_refs"])
	if len(refs) == 0 {
		body.WriteString("- 无\n")
	}
	for _, ref := range refs {
		fmt.Fprintf(&body, "- `%s`\n", ref)
	}
	body.WriteString("\n## 候选原因\n\n")
	candidates := contracts.Objects(result["candidates"])
	if len(candidates) == 0 {
		body.WriteString("- 无\n")
	}
	for _, item := range candidates {
		reason := contracts.String(item, "reason")
		suffix := ""
		if reason != "" {
			suffix = "（" + reason + "）"
		}
		fmt.Fprintf(&body, "- %s [%s] %s：`%s` → %s%s\n",
			contracts.String(item, "id"), contracts.String(item, "rule"), contracts.String(item, "summary"),
			contracts.String(item, "excerpt"), contracts.String(item, "verdict"), suffix)
	}
	cause := object(result["root_cause"])
	summary := contracts.String(cause, "summary")
	if summary == "" {
		summary = unverifiedMsg
	}
	confidence := contracts.String(cause, "confidence")
	if confidence == "" {
		confidence = "unverified"
	}
	fmt.Fprintf(&body, "\n## 确认根因\n\n%s（%s）\n", summary, confidence)
	suggestion := object(result["suggestion"])
	body.WriteString("\n## 建议修改\n\n")
	if value := contracts.String(suggestion, "summary"); value != "" {
		body.WriteString(value + "\n")
	} else {
		body.WriteString("无\n")
	}
	if patch := contracts.String(result, "patch"); patch != "" {
		fmt.Fprintf(&body, "\n补丁：`%s`，确认后才会应用。\n", patch)
	}
	info := object(result["harness"])
	required := contracts.StringSlice(info["required"])
	optional := contracts.StringSlice(info["optional"])
	body.WriteString("\n## Harness Skill\n\n")
	fmt.Fprintf(&body, "- 必需：%s\n", strings.Join(required, "、"))
	if len(optional) > 0 {
		fmt.Fprintf(&body, "- 按需：%s\n", strings.Join(optional, "、"))
	}
	calls := contracts.Objects(result["harness_calls"])
	if len(calls) == 0 {
		body.WriteString("- 已调用：待模型提交\n")
	} else {
		names := make([]string, 0, len(calls))
		for _, call := range calls {
			names = append(names, contracts.String(call, "name"))
		}
		fmt.Fprintf(&body, "- 已调用：%s\n", strings.Join(names, "、"))
	}
	if advisor := object(result["advisor"]); contracts.String(advisor, "status") != "" {
		fmt.Fprintf(&body, "- Advisor：%s；触发=%s；耗时=%sms；作用=%s\n",
			contracts.String(advisor, "status"),
			strings.Join(contracts.StringSlice(advisor["triggers"]), "、"),
			fmt.Sprint(contracts.IntValue(advisor["duration_ms"])),
			contracts.String(advisor, "influence"))
	}
	verify := contracts.String(suggestion, "verify_command")
	if verify == "" {
		verify = "无"
	}
	fmt.Fprintf(&body, "\n## 复验命令\n\n`%s`\n\n## 未覆盖风险\n\n", verify)
	risks := append(contracts.StringSlice(result["uncovered_risks"]), contracts.StringSlice(result["warnings"])...)
	if len(risks) == 0 {
		body.WriteString("- 无\n")
	}
	for _, risk := range risks {
		fmt.Fprintf(&body, "- %s\n", risk)
	}
	return body.String()
}

func Start(symptom, command string, logs []string, explicitRepo, previous string, timeout float64) (map[string]any, error) {
	return StartWithConfirmation(symptom, command, logs, explicitRepo, previous, timeout, false)
}

// StartWithConfirmation records whether the user explicitly allowed the failure command to run.
func StartWithConfirmation(symptom, command string, logs []string, explicitRepo, previous string, timeout float64, commandConfirmed bool) (map[string]any, error) {
	return startWithConfirmation(symptom, command, logs, explicitRepo, previous, timeout, commandConfirmed, true)
}

func startWithConfirmation(
	symptom, command string,
	logs []string,
	explicitRepo, previous string,
	timeout float64,
	commandConfirmed bool,
	bindWorkflow bool,
) (map[string]any, error) {
	repo, err := repoRoot(explicitRepo)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"mode": nil, "prev_run_id": nil,
		"symptom": symptom, "command": nil, "command_confirmed": commandConfirmed, "log_paths": logs,
	}
	if command != "" {
		payload["command"] = command
		payload["command_timeout"] = timeout
	}
	if previous != "" {
		payload["prev_run_id"] = previous
	}
	var record *agentruntime.Run
	if bindWorkflow {
		record, err = agentruntime.CreateRun(repo, "diagnose", payload)
	} else {
		record, err = agentruntime.CreateRunWithoutWorkflow(repo, "diagnose", payload)
	}
	if err != nil {
		return nil, err
	}
	problem := ""
	if strings.TrimSpace(symptom) == "" {
		problem = "缺少失败现象"
	} else if command == "" && len(logs) == 0 {
		problem = "缺少失败命令和日志"
	}
	if problem != "" {
		_ = record.Trace("validate_input", "NOT_RUN", agentruntime.TraceOptions{Detail: problem})
		return finish(record, map[string]any{
			"status": "NOT_RUN", "reason": problem, "warnings": []string{problem}, "human_action": "provide_input",
		})
	}

	before, beforeOK := state(repo)
	texts := []textEntry{}
	warnings := []string{}
	var done *agentruntime.CommandResult
	if command != "" {
		confirmationStatus := "NOT_RUN"
		confirmationDetail := "用户未确认，不执行诊断命令"
		if commandConfirmed {
			confirmationStatus = "confirmed"
			confirmationDetail = "用户已确认执行诊断命令"
		}
		if err := record.Trace("command_confirmation", confirmationStatus, agentruntime.TraceOptions{
			Tool: "user", Detail: confirmationDetail,
		}); err != nil {
			return nil, err
		}
		if commandConfirmed {
			result, ref, err := rerun(repo, record, command, timeout)
			if err != nil {
				return nil, err
			}
			done = &result
			texts = append(texts, textEntry{Ref: ref, Text: result.Output})
			after, afterOK := state(repo)
			if beforeOK && afterOK && before != after {
				warnings = append(warnings, "重跑命令改动了业务文件，请检查该命令的副作用")
			}
		} else {
			warnings = append(warnings, "失败命令尚未确认，本次未执行")
		}
	}
	logTexts, notes, err := copyLogs(repo, record, logs)
	if err != nil {
		return nil, err
	}
	texts = append(texts, logTexts...)
	warnings = append(warnings, notes...)
	if len(texts) == 0 {
		reason := "日志都读取失败"
		action := "provide_input"
		if command != "" && !commandConfirmed {
			reason = "执行失败命令需要用户确认"
			action = "confirm_command"
		}
		return finish(record, map[string]any{
			"status": "NOT_RUN", "reason": reason, "warnings": warnings, "human_action": action,
		})
	}
	reproduced := false
	if done != nil && !done.TimedOut {
		reproduced = done.ExitCode == nil || *done.ExitCode != 0
	}
	var exitValue any
	if done != nil && done.ExitCode != nil {
		exitValue = *done.ExitCode
	}
	loop := map[string]any{
		"command": nil, "reproduced": reproduced, "exit_code": exitValue,
		"timed_out": done != nil && done.TimedOut, "has_log": len(logTexts) > 0,
		"command_confirmed": commandConfirmed, "command_executed": done != nil,
	}
	if command != "" {
		loop["command"] = command
		loop["command_timeout"] = timeout
	}
	evidence := make([]string, 0, len(texts))
	textBodies := make([]string, 0, len(texts))
	for _, item := range texts {
		evidence = append(evidence, item.Ref)
		textBodies = append(textBodies, item.Text)
	}
	harnessInfo := harness.Describe(
		harnessRequirements(symptom, command, textBodies, done != nil && done.TimedOut),
		[]string{"research"},
	)

	if previous != "" && done != nil && done.ExitCode != nil && *done.ExitCode == 0 {
		old := previousResult(repo, previous, command, &warnings)
		if old != nil {
			return finish(record, map[string]any{
				"status": "PASS", "reason": previous + " 中失败的命令现已通过",
				"feedback_loop": loop, "candidates": []any{}, "root_cause": old["root_cause"],
				"evidence_refs": evidence, "warnings": warnings,
				"suggestion": map[string]any{"summary": "修复已复验", "verify_command": command},
				"harness":    harnessInfo,
			})
		}
	}

	places := locate(repo, texts)
	sources, err := copySources(repo, record, places)
	if err != nil {
		return nil, err
	}
	changed, diffWarnings := recentDiff(repo, record)
	warnings = append(warnings, diffWarnings...)
	for _, item := range sources {
		evidence = append(evidence, item.EvidenceRef)
	}
	for _, name := range configFiles {
		if record.HasEvidence("evidence/config/" + name) {
			evidence = append(evidence, "evidence/config/"+name)
		}
	}
	if record.HasEvidence("evidence/recent.diff") {
		evidence = append(evidence, "evidence/recent.diff")
	}
	contextSeeds := make([]string, 0, len(sources)+len(changed)+len(configFiles))
	for _, item := range sources {
		contextSeeds = append(contextSeeds, item.File)
	}
	contextSeeds = append(contextSeeds, changed...)
	for _, name := range configFiles {
		if record.HasEvidence("evidence/config/" + name) {
			contextSeeds = append(contextSeeds, name)
		}
	}
	contextCtx, contextCancel := context.WithTimeout(context.Background(), 20*time.Second)
	manifest, contextErr := repocontext.BuildAndWrite(contextCtx, repo, record, repocontext.Options{
		SeedFiles: contextSeeds,
		Query:     symptom + "\n" + command + "\n" + strings.Join(textBodies, "\n"),
	})
	contextCancel()
	if contextErr != nil {
		message := "生成仓库上下文失败：" + contextErr.Error()
		warnings = append(warnings, message)
		_ = record.Trace("collect_context", "failed", agentruntime.TraceOptions{
			Tool: "repocontext", Detail: message,
		})
	} else {
		evidence = append(evidence, manifest.EvidenceRefs...)
		warnings = append(warnings, manifest.Warnings...)
		status := "ok"
		if len(manifest.Warnings) > 0 {
			status = "partial"
		}
		_ = record.Trace("collect_context", status, agentruntime.TraceOptions{
			Tool: "repocontext", OutputRef: "evidence/context/pack.json",
			Detail: fmt.Sprintf("%d 个相关文件", len(manifest.Results)),
		})
	}
	if done != nil && !reproduced && !done.TimedOut {
		warnings = append(warnings, "命令已通过，没有复现失败")
	}
	found, err := candidates(record, texts, done != nil && done.TimedOut, sources, changed)
	if err != nil {
		return nil, err
	}
	if err := record.Trace("model_review", "pending", agentruntime.TraceOptions{
		Tool: "model", InputRef: "evidence/candidates.json",
	}); err != nil {
		return nil, err
	}
	return finish(record, map[string]any{
		"status": "PARTIAL", "reason": "证据已采集，等待模型复核", "feedback_loop": loop,
		"candidates": found, "root_cause": map[string]any{
			"summary": unverifiedMsg, "confidence": "unverified", "evidence_refs": []any{},
		},
		"suggestion":      map[string]any{"summary": nil, "verify_command": loop["command"]},
		"uncovered_risks": []any{}, "evidence_refs": evidence, "warnings": warnings,
		"human_action": "submit_analysis", "harness": harnessInfo,
	})
}

func previousResult(repo, previous, command string, warnings *[]string) map[string]any {
	run, err := agentruntime.OpenRun(repo, previous)
	if err != nil {
		*warnings = append(*warnings, "无法与上次比较："+err.Error())
		return nil
	}
	old, err := run.Result()
	if err != nil {
		*warnings = append(*warnings, "无法与上次比较："+err.Error())
		return nil
	}
	loop := object(old["feedback_loop"])
	oldCommand := contracts.String(loop, "command")
	if oldCommand != command || !(contracts.Bool(loop, "reproduced") || contracts.Bool(loop, "timed_out")) {
		*warnings = append(*warnings, previous+" 没有用同一命令复现过失败，本次通过不能证明已修复")
		return nil
	}
	return old
}

type diagnosisEvidenceSupport struct {
	FailureSignal bool
	Location      bool
	Candidate     bool
}

func evidenceBase(ref string) string {
	ref = strings.TrimSpace(ref)
	if index := strings.IndexByte(ref, '#'); index >= 0 {
		ref = ref[:index]
	}
	ref = filepath.ToSlash(filepath.Clean(strings.TrimPrefix(ref, "./")))
	if ref == "." {
		return ""
	}
	return ref
}

func evidenceSet(values []string) map[string]bool {
	result := map[string]bool{}
	for _, value := range values {
		if base := evidenceBase(value); base != "" {
			result[base] = true
		}
	}
	return result
}

func evidenceRefClass(ref string) string {
	base := evidenceBase(ref)
	switch {
	case base == "evidence/command.log", base == "evidence/command.excerpt.log":
		return "failure"
	case strings.HasPrefix(base, "evidence/log-"):
		return "failure"
	case strings.HasPrefix(base, "evidence/source/"):
		return "location"
	case strings.HasPrefix(base, "evidence/config/"):
		return "location"
	default:
		return ""
	}
}

func diagnosisEvidence(refs []string, reviewed []map[string]any) diagnosisEvidenceSupport {
	support := diagnosisEvidenceSupport{}
	cause := map[string]bool{}
	for _, ref := range refs {
		base := evidenceBase(ref)
		cause[base] = true
		switch evidenceRefClass(ref) {
		case "failure":
			support.FailureSignal = true
		case "location":
			support.Location = true
		}
	}
	for _, item := range reviewed {
		verdict := contracts.String(item, "verdict")
		if verdict != "confirmed" && verdict != "corrected" {
			continue
		}
		if cause[evidenceBase(contracts.String(item, "evidence_ref"))] {
			support.Candidate = true
		}
	}
	return support
}

func Submit(runID string, analysis map[string]any, patchPath, explicitRepo string) (map[string]any, error) {
	return submit(runID, analysis, patchPath, explicitRepo, true)
}

// SubmitRecorded keeps the legacy analyze --file path compatible for offline
// fixtures and externally produced analysis files. Formal diagnostics use the
// platform Runner entry and strict Submit so model-reported Harness calls
// cannot masquerade as platform execution.
func SubmitRecorded(runID string, analysis map[string]any, patchPath, explicitRepo string) (map[string]any, error) {
	return submit(runID, analysis, patchPath, explicitRepo, false)
}

func submit(
	runID string,
	analysis map[string]any,
	patchPath, explicitRepo string,
	requirePlatformHarness bool,
) (map[string]any, error) {
	repo, err := repoRoot(explicitRepo)
	if err != nil {
		return nil, err
	}
	record, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	err = record.Update(func(update *agentruntime.RunUpdate) error {
		var updateErr error
		result, updateErr = submitUpdate(
			repo, update, analysis, patchPath, requirePlatformHarness,
		)
		return updateErr
	})
	return result, err
}

func submitUpdate(
	repo string,
	record *agentruntime.RunUpdate,
	analysis map[string]any,
	patchPath string,
	requirePlatformHarness bool,
) (map[string]any, error) {
	old, err := record.Result()
	if err != nil {
		return nil, err
	}
	action := contracts.String(old, "human_action")
	if contracts.String(old, "agent") != "diagnose" || (action != "submit_analysis" && action != "complete_analysis") {
		return nil, contracts.Errorf("%s 不在等待复核的状态", record.Identifier())
	}
	if err := record.WriteJSONFile("evidence/analysis-submitted.json", analysis); err != nil {
		return nil, err
	}
	errorsList := []string{}
	loop := object(old["feedback_loop"])
	oldHarness := object(old["harness"])
	requiredHarness := contracts.StringSlice(oldHarness["required"])
	if len(requiredHarness) == 0 {
		requiredHarness = []string{"diagnosing-bugs"}
		oldHarness = harness.Describe(requiredHarness, []string{"research"})
	}

	section := func(name string) map[string]any {
		value, ok := analysis[name].(map[string]any)
		if !ok {
			errorsList = append(errorsList, "缺少 "+name)
			return map[string]any{}
		}
		return value
	}
	refs := func(value any, owner string) []string {
		items, ok := value.([]any)
		if !ok {
			items = []any{}
		}
		result := []string{}
		for _, ref := range items {
			if record.HasEvidence(ref) {
				if text, ok := ref.(string); ok {
					result = append(result, text)
				}
			} else {
				errorsList = append(errorsList, fmt.Sprintf("%s 引用的证据不存在：%v", owner, ref))
			}
		}
		if len(items) == 0 {
			errorsList = append(errorsList, owner+" 没有引用证据")
		}
		return result
	}

	cause := section("root_cause")
	suggestion := section("suggestion")
	confidence := contracts.String(cause, "confidence")
	if !confidenceValues[confidence] {
		errorsList = append(errorsList, "confidence 不正确："+fmt.Sprint(cause["confidence"]))
		confidence = "unverified"
	}
	if contracts.String(cause, "summary") == "" {
		errorsList = append(errorsList, "缺少 root_cause.summary")
	}
	causeRefs := []string{}
	if confidence != "unverified" {
		causeRefs = refs(cause["evidence_refs"], "root_cause")
	}
	collectedEvidence := evidenceSet(contracts.StringSlice(old["evidence_refs"]))
	for _, ref := range causeRefs {
		if !collectedEvidence[evidenceBase(ref)] {
			errorsList = append(errorsList, "root_cause 引用了不属于本次采集证据的文件："+ref)
		}
	}
	conflicts := []map[string]any{}
	for index, item := range contracts.Objects(cause["evidence_conflicts"]) {
		summary := strings.TrimSpace(contracts.String(item, "summary"))
		if summary == "" {
			errorsList = append(errorsList, fmt.Sprintf("root_cause.evidence_conflicts 第 %d 项缺少 summary", index+1))
		}
		conflictRefs := refs(item["evidence_refs"], "root_cause.evidence_conflicts")
		for _, ref := range conflictRefs {
			if !collectedEvidence[evidenceBase(ref)] {
				errorsList = append(errorsList, "root_cause.evidence_conflicts 引用了不属于本次采集证据的文件："+ref)
			}
		}
		if len(conflictRefs) < 2 {
			errorsList = append(errorsList, fmt.Sprintf(
				"root_cause.evidence_conflicts 第 %d 项至少需要引用两份证据", index+1))
		}
		conflicts = append(conflicts, map[string]any{
			"summary": summary, "evidence_refs": conflictRefs,
		})
	}
	warnings := contracts.StringSlice(old["warnings"])
	signal := contracts.Bool(loop, "reproduced") || contracts.Bool(loop, "timed_out") || contracts.Bool(loop, "has_log")
	if confidence != "unverified" && !signal {
		warnings = append(warnings, "没有复现也没有日志，根因已降为 unverified")
		confidence = "unverified"
	}
	if confidence != "unverified" && !diagnosisEvidence(causeRefs, nil).FailureSignal {
		warnings = append(warnings, "根因没有引用失败日志或失败命令输出，已降为 unverified")
		confidence = "unverified"
	}
	verify := contracts.String(suggestion, "verify_command")
	if verify == "" {
		verify = contracts.String(loop, "command")
	}

	verdicts := map[string]map[string]any{}
	for _, item := range contracts.Objects(analysis["candidates"]) {
		verdicts[contracts.String(item, "id")] = item
	}
	reviewed := []map[string]any{}
	for _, item := range contracts.Objects(old["candidates"]) {
		given := verdicts[contracts.String(item, "id")]
		if given == nil {
			given = map[string]any{}
		}
		verdict := contracts.String(given, "verdict")
		reason := contracts.String(given, "reason")
		if !verdictValues[verdict] || reason == "" {
			errorsList = append(errorsList, fmt.Sprintf("候选 %s 缺少 verdict 或 reason", contracts.String(item, "id")))
		}
		reviewedItem := copyMap(item)
		if verdict == "" {
			verdict = "pending"
		}
		reviewedItem["verdict"] = verdict
		reviewedItem["reason"] = reason
		reviewed = append(reviewed, reviewedItem)
		if err := record.Trace("model_review", verdict, agentruntime.TraceOptions{
			Tool: "model", InputRef: contracts.String(item, "evidence_ref"),
			OutputRef: "evidence/analysis-submitted.json",
			Detail:    fmt.Sprintf("%s %s：%s", contracts.String(item, "id"), contracts.String(item, "rule"), reason),
		}); err != nil {
			return nil, err
		}
	}

	support := diagnosisEvidence(causeRefs, reviewed)
	if confidence == "confirmed" && (!support.Location || !support.Candidate) {
		missing := []string{}
		if !support.Location {
			missing = append(missing, "源码或配置证据")
		}
		if !support.Candidate {
			missing = append(missing, "已确认或修正的规则候选证据")
		}
		warnings = append(warnings, "confirmed 缺少"+strings.Join(missing, "、")+"，已降为 unverified")
		confidence = "unverified"
	}
	if confidence != "unverified" && (contracts.String(suggestion, "summary") == "" || verify == "") {
		errorsList = append(errorsList, "缺少 suggestion.summary 或 verify_command")
	}
	advisorPolicy := diagnosisAdvisorPolicy(confidence, conflicts)
	harnessPolicy := harness.Policy{
		Agent: "diagnose", InputRef: "evidence/analysis-submitted.json",
		Allowed: diagnoseHarness, Required: requiredHarness, Advisor: advisorPolicy,
	}
	var harnessCalls []map[string]any
	var harnessProblems []string
	if requirePlatformHarness {
		harnessCalls, harnessProblems, err = harness.Record(record, harnessPolicy, analysis)
	} else {
		harnessCalls, harnessProblems, err = harness.RecordRecorded(record, harnessPolicy, analysis)
	}
	if err != nil {
		return nil, err
	}
	errorsList = append(errorsList, harnessProblems...)
	advisor := harness.SummarizeAdvisor(advisorPolicy, harnessCalls)

	saved := any(nil)
	if patchPath != "" {
		data, truncated, err := contracts.ReadRegularFile(patchPath, agentruntime.MaxGitOutputBytes)
		if err != nil {
			return nil, contracts.Errorf("无法读取补丁：%v", err)
		}
		if truncated {
			return nil, contracts.Errorf("补丁超过 %d 字节上限", agentruntime.MaxGitOutputBytes)
		}
		data = []byte(contracts.RedactText(strings.ReplaceAll(string(data), "\r\n", "\n")))
		if err := record.WriteFiles([]agentruntime.RunFile{{
			Path: "patch.diff", Data: data, Mode: 0o644,
		}}); err != nil {
			return nil, contracts.Errorf("无法保存补丁：%v", err)
		}
		problem := applyPatch(repo, record, true)
		status := "ok"
		if problem != "" {
			status = "failed"
			errorsList = append(errorsList, "补丁无法应用："+problem)
		} else {
			saved = "patch.diff"
		}
		if err := record.Trace("check_patch", status, agentruntime.TraceOptions{
			Tool: "git apply --check", OutputRef: "patch.diff", Detail: problem,
		}); err != nil {
			return nil, err
		}
	}

	status, humanAction, reason := "", any(nil), ""
	if len(errorsList) > 0 || confidence == "unverified" {
		status, humanAction = "PARTIAL", "complete_analysis"
		reason = strings.Join(errorsList, "；")
		if reason == "" {
			reason = "证据不足，根因待验证"
		}
	} else if saved != nil {
		status, humanAction, reason = "NEEDS_HUMAN", "confirm_patch", "补丁待确认"
	} else {
		status, reason = "PASS", "根因已定位，没有需要应用的补丁"
	}
	rootSummary := contracts.String(cause, "summary")
	if rootSummary == "" {
		rootSummary = unverifiedMsg
	}
	if err := record.Trace("model_conclusion", confidence, agentruntime.TraceOptions{
		Tool: "model", InputRef: "evidence/analysis-submitted.json", OutputRef: "result.json",
		Detail: fmt.Sprintf("%s；失败信号=%t，定位证据=%t，候选支持=%t",
			strings.Join(causeRefs, "、"), support.FailureSignal, support.Location, support.Candidate),
	}); err != nil {
		return nil, err
	}
	uncovered := analysis["uncovered_risks"]
	if uncovered == nil {
		uncovered = []any{}
	}
	evidenceRefs := append([]any{}, old["evidence_refs"].([]any)...)
	if record.HasEvidence(harness.PlatformHarnessRecordPath) &&
		!containsStringRef(evidenceRefs, harness.PlatformHarnessRecordPath) {
		evidenceRefs = append(evidenceRefs, harness.PlatformHarnessRecordPath)
	}
	if len(harnessCalls) > 0 {
		evidenceRefs = append(evidenceRefs, "evidence/harness/calls.json")
		for _, call := range harnessCalls {
			if ref := contracts.String(call, "artifact_ref"); ref != "" {
				evidenceRefs = append(evidenceRefs, ref)
			}
			if ref := contracts.String(call, "response_ref"); ref != "" &&
				!containsStringRef(evidenceRefs, ref) {
				evidenceRefs = append(evidenceRefs, ref)
			}
		}
	}
	if record.HasEvidence("evidence/advisor/result.json") &&
		!containsStringRef(evidenceRefs, "evidence/advisor/result.json") {
		evidenceRefs = append(evidenceRefs, "evidence/advisor/result.json")
	}
	for _, ref := range []string{
		"evidence/advisor/" + evaluation.RunnerTelemetryArtifact,
		"evidence/advisor/cursor-telemetry.json",
		"evidence/adapter/" + evaluation.RunnerTelemetryArtifact,
		"evidence/adapter/cursor-telemetry.json",
	} {
		if record.HasEvidence(ref) && !containsStringRef(evidenceRefs, ref) {
			evidenceRefs = append(evidenceRefs, ref)
		}
	}
	return finish(record, map[string]any{
		"status": status, "reason": reason, "feedback_loop": loop, "candidates": reviewed,
		"model": contracts.ModelMetadata(analysis["model"]), "cost": analysis["cost"],
		"root_cause": map[string]any{
			"summary": rootSummary, "confidence": confidence, "evidence_refs": causeRefs,
			"evidence_conflicts": conflicts,
			"evidence_support": map[string]any{
				"failure_signal": support.FailureSignal, "location": support.Location,
				"candidate": support.Candidate,
			},
		},
		"suggestion": map[string]any{
			"summary": suggestion["summary"], "verify_command": verify,
		},
		"patch": saved, "uncovered_risks": uncovered,
		"evidence_refs": evidenceRefs, "warnings": warnings, "human_action": humanAction,
		"harness": oldHarness, "harness_calls": harnessCalls, "advisor": advisor,
	})
}

func containsStringRef(values []any, target string) bool {
	for _, value := range values {
		if text, ok := value.(string); ok && text == target {
			return true
		}
	}
	return false
}

func applyPatch(repo string, record agentruntime.RunRecord, check bool) string {
	args := []string{"apply", "--whitespace=nowarn"}
	if check {
		args = append(args, "--check")
	}
	args = append(args, filepath.Join(record.RunPath(), "patch.diff"))
	result, err := agentruntime.Git(repo, args...)
	if err != nil {
		return err.Error()
	}
	if result.ExitCode == 0 {
		return ""
	}
	if strings.TrimSpace(result.Stderr) != "" {
		return strings.TrimSpace(result.Stderr)
	}
	return "git apply 失败"
}

func ResolvePatch(runID, decision, explicitRepo string) (map[string]any, error) {
	repo, err := repoRoot(explicitRepo)
	if err != nil {
		return nil, err
	}
	record, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		return nil, err
	}
	if decision == "apply" {
		lock, acquired, lockErr := acquirePatchRerunLock(record)
		if lockErr != nil {
			return nil, contracts.Errorf("无法锁定补丁复验：%v", lockErr)
		}
		if !acquired {
			return nil, contracts.Errorf("%s 的补丁复验正在进行", record.Identifier())
		}
		result, resolveErr := resolvePatchApply(repo, record)
		releaseErr := lock.Release()
		if resolveErr != nil {
			if releaseErr != nil {
				return nil, contracts.Errorf("%v；无法释放补丁复验锁：%v", resolveErr, releaseErr)
			}
			return nil, resolveErr
		}
		if releaseErr != nil {
			return nil, contracts.Errorf("无法释放补丁复验锁：%v", releaseErr)
		}
		return result, nil
	}
	var result map[string]any
	err = record.Update(func(update *agentruntime.RunUpdate) error {
		var updateErr error
		result, updateErr = resolvePatchUpdate(repo, update, decision)
		return updateErr
	})
	return result, err
}

func acquirePatchRerunLock(record *agentruntime.Run) (*contracts.FileLock, bool, error) {
	cache, err := contracts.CacheRoot()
	if err != nil {
		return nil, false, err
	}
	name := contracts.SHA256Bytes([]byte(record.RunPath())) + ".lock"
	return contracts.TryAcquireFileLock(filepath.Join(cache, "locks", "patch-rerun", name))
}

func resolvePatchApply(repo string, record *agentruntime.Run) (map[string]any, error) {
	command := ""
	timeout := 300.0
	err := record.Update(func(update *agentruntime.RunUpdate) error {
		old, err := update.Result()
		if err != nil {
			return err
		}
		action := contracts.String(old, "human_action")
		if action != "confirm_patch" && action != "applied" && action != "rerun_pending" {
			return contracts.Errorf("%s 没有待确认或待复验的补丁", update.Identifier())
		}
		command, timeout, err = patchRerunCommand(old)
		if err != nil {
			return err
		}
		if action == "confirm_patch" {
			if problem := applyPatch(repo, update, false); problem != "" && !patchAlreadyApplied(repo, update) {
				return contracts.Errorf("补丁应用失败，工作区未改动：%s", problem)
			}
		}
		traceAction := "applied"
		if action != "confirm_patch" {
			traceAction = "resume"
		}
		if err := update.Trace("resolve_patch", traceAction, agentruntime.TraceOptions{
			Tool: "user", InputRef: "patch.diff",
		}); err != nil {
			return err
		}
		pending := copyMap(old)
		delete(pending, "ended_at")
		pending["status"] = "NEEDS_HUMAN"
		pending["reason"] = "补丁已应用，等待原命令复验"
		pending["human_action"] = "rerun_pending"
		_, err = finish(update, pending)
		return err
	})
	if err != nil {
		return nil, err
	}
	done, ref, err := rerunCommandEvidence(repo, record, command, timeout, "rerun", "verify_patch")
	if err != nil {
		return nil, err
	}
	return finalizePatchRerun(record, command, done, ref)
}

func patchRerunCommand(result map[string]any) (string, float64, error) {
	loop := object(result["feedback_loop"])
	command := strings.TrimSpace(contracts.String(loop, "command"))
	if command == "" {
		return "", 0, contracts.Errorf("没有可复验的原失败命令")
	}
	if !contracts.Bool(loop, "command_confirmed") {
		return "", 0, contracts.Errorf("原失败命令尚未确认，不能应用补丁")
	}
	timeout := 300.0
	if value, ok := contracts.Float(loop["command_timeout"]); ok && value > 0 {
		timeout = value
	}
	return command, timeout, nil
}

func patchAlreadyApplied(repo string, record agentruntime.RunRecord) bool {
	result, err := agentruntime.Git(
		repo,
		"apply", "--reverse", "--check", "--whitespace=nowarn",
		filepath.Join(record.RunPath(), "patch.diff"),
	)
	return err == nil && result.ExitCode == 0
}

func finalizePatchRerun(
	record *agentruntime.Run,
	command string,
	done agentruntime.CommandResult,
	ref string,
) (map[string]any, error) {
	verification := "passed"
	resultStatus := "PASS"
	humanAction := ""
	reason := "补丁已应用，原失败命令已通过"
	switch {
	case done.NotStarted != "":
		verification = "not_started"
		resultStatus = "BLOCKED"
		reason = "补丁已应用，但原失败命令无法启动：" + done.NotStarted
	case done.TimedOut:
		verification = "timeout"
		resultStatus = "PARTIAL"
		humanAction = "complete_analysis"
		reason = "补丁已应用，但原失败命令复验超时"
	case done.ExitCode == nil || *done.ExitCode != 0:
		verification = "failed"
		resultStatus = "PARTIAL"
		humanAction = "complete_analysis"
		reason = "补丁已应用，但原失败命令仍然失败"
	}
	var result map[string]any
	err := record.Update(func(update *agentruntime.RunUpdate) error {
		old, err := update.Result()
		if err != nil {
			return err
		}
		if contracts.String(old, "human_action") != "rerun_pending" {
			return contracts.Errorf("%s 不在等待补丁复验的状态", update.Identifier())
		}
		current := copyMap(old)
		delete(current, "ended_at")
		current["status"] = resultStatus
		current["reason"] = reason
		if humanAction == "" {
			delete(current, "human_action")
		} else {
			current["human_action"] = humanAction
		}
		evidence := contracts.StringSlice(current["evidence_refs"])
		evidence = appendUnique(evidence, ref)
		if update.HasEvidence("evidence/rerun.excerpt.log") {
			evidence = appendUnique(evidence, "evidence/rerun.excerpt.log")
		}
		current["evidence_refs"] = evidence
		suggestion := copyMap(object(current["suggestion"]))
		suggestion["summary"] = reason
		suggestion["verify_command"] = command
		current["suggestion"] = suggestion
		var exitCode any
		if done.ExitCode != nil {
			exitCode = *done.ExitCode
		}
		current["verification"] = map[string]any{
			"command": command, "status": verification, "exit_code": exitCode,
			"timed_out": done.TimedOut, "not_started": done.NotStarted, "evidence_ref": ref,
		}
		if verification != "passed" {
			warnings := contracts.StringSlice(current["warnings"])
			current["warnings"] = appendUnique(warnings, reason)
		}
		result, err = finish(update, current)
		return err
	})
	return result, err
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func resolvePatchUpdate(repo string, record *agentruntime.RunUpdate, decision string) (map[string]any, error) {
	old, err := record.Result()
	if err != nil {
		return nil, err
	}
	if contracts.String(old, "human_action") != "confirm_patch" {
		return nil, contracts.Errorf("%s 没有待确认的补丁", record.Identifier())
	}
	if decision != "reject" {
		return nil, contracts.Errorf("补丁决定只能是 apply 或 reject")
	}
	if err := record.Trace("resolve_patch", "rejected", agentruntime.TraceOptions{Tool: "user", InputRef: "patch.diff"}); err != nil {
		return nil, err
	}
	result := copyMap(old)
	delete(result, "ended_at")
	result["human_action"] = "rejected"
	return finish(record, result)
}
