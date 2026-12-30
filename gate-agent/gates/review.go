package gate

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	"tayamaagent.local/platform/harness"
	agentruntime "tayamaagent.local/platform/runtime"
)

var reviewTextFields = []string{
	"severity", "file", "summary", "evidence", "before", "after", "suggestion", "verify", "scope",
}

var reviewHunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

type reviewPatchHunk struct {
	OldStart int
	OldCount int
	NewStart int
	NewCount int
	Rows     []reviewPatchRow
}

type reviewPatchRow struct {
	Kind byte
	Text string
}

func PendingReview(
	record *agentruntime.Run,
	scope map[string]any,
	toolFindings, previous []map[string]any,
	contextRefs, contextWarnings []string,
) (map[string]any, error) {
	evidenceRefs := []string{"evidence/review-request.json", "evidence/diff.patch"}
	for _, item := range toolFindings {
		for _, value := range strings.Split(contracts.String(item, "evidence"), "；") {
			ref := strings.TrimSpace(value)
			if strings.HasPrefix(ref, "evidence/") && !containString(evidenceRefs, ref) {
				evidenceRefs = append(evidenceRefs, ref)
			}
		}
	}
	contextPack := ""
	for _, ref := range contextRefs {
		if !strings.HasPrefix(ref, "evidence/context/") {
			continue
		}
		if ref == contextPackRef {
			contextPack = ref
		}
		if !containString(evidenceRefs, ref) {
			evidenceRefs = append(evidenceRefs, ref)
		}
	}
	required := []string{}
	if contracts.String(scope, "kind") == "code" {
		required = []string{"expert-reviewer"}
	}
	input, _ := record.Input()
	patchData, truncated, err := contracts.ReadRegularFile(
		filepath.Join(record.Evidence, "diff.patch"), agentruntime.MaxGitOutputBytes,
	)
	if err != nil {
		return nil, contracts.Errorf("无法读取增量补丁：%v", err)
	}
	if truncated {
		return nil, contracts.Errorf("增量补丁超过 %d 字节大小上限", agentruntime.MaxGitOutputBytes)
	}
	advisorPolicy := gateAdvisorPolicy(
		scope, string(patchData), contracts.Bool(input, "advisor_requested"))
	request := map[string]any{
		"diff": "evidence/diff.patch", "files": scope["files"],
		"changed_lines": scope["changed_lines"], "tool_findings": toolFindings, "previous_high": previous,
		"evidence_refs": evidenceRefs, "kind": scope["kind"], "harness_required": required,
		"advisor": harness.SummarizeAdvisor(advisorPolicy, nil), "warnings": contextWarnings,
	}
	if contextPack != "" {
		request["context"] = contextPack
	}
	if err := record.WriteJSONFile("evidence/review-request.json", request); err != nil {
		return nil, err
	}
	resultRefs := []string{"evidence/review-request.json"}
	resultRefs = append(resultRefs, contextRefs...)
	result := map[string]any{
		"gate_id": "review", "status": "PARTIAL", "reason": "等待模型审查并提交结论",
		"findings": []any{}, "warnings": contextWarnings, "evidence_refs": resultRefs,
	}
	if err := record.WriteJSONFile("evidence/gates/review.json", result); err != nil {
		return nil, err
	}
	if err := record.Trace("gate:review", "PARTIAL", agentruntime.TraceOptions{
		Tool: "model", InputRef: "evidence/review-request.json",
		OutputRef: "evidence/gates/review.json", Detail: "等待模型审查",
	}); err != nil {
		return nil, err
	}
	return result, nil
}

func squash(text string) string {
	var body strings.Builder
	for _, character := range text {
		if !unicode.IsSpace(character) {
			body.WriteRune(character)
		}
	}
	return body.String()
}

func reviewPath(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Trim(value, `"`)
	if index := strings.IndexByte(value, '\t'); index >= 0 {
		value = value[:index]
	}
	value = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(value)), "./")
	if value == "." {
		return ""
	}
	return value
}

func parseReviewPatch(patch string) map[string][]reviewPatchHunk {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	result := map[string][]reviewPatchHunk{}
	current := ""
	for index := 0; index < len(lines); index++ {
		line := lines[index]
		if strings.HasPrefix(line, "+++ ") {
			name := strings.TrimSpace(line[4:])
			if name == "/dev/null" {
				current = ""
			} else {
				name = strings.TrimPrefix(name, "b/")
				current = reviewPath(name)
			}
			continue
		}
		match := reviewHunkHeader.FindStringSubmatch(line)
		if len(match) == 0 {
			continue
		}
		oldStart, _ := strconv.Atoi(match[1])
		newStart, _ := strconv.Atoi(match[3])
		oldCount, newCount := 1, 1
		if match[2] != "" {
			oldCount, _ = strconv.Atoi(match[2])
		}
		if match[4] != "" {
			newCount, _ = strconv.Atoi(match[4])
		}
		hunk := reviewPatchHunk{
			OldStart: oldStart, OldCount: oldCount, NewStart: newStart, NewCount: newCount,
		}
		for row := 0; row < oldCount+newCount && index+1 < len(lines); row++ {
			index++
			text := lines[index]
			kind := byte(' ')
			content := text
			if len(text) > 0 && (text[0] == ' ' || text[0] == '+' || text[0] == '-') {
				kind = text[0]
				content = text[1:]
			}
			hunk.Rows = append(hunk.Rows, reviewPatchRow{Kind: kind, Text: content})
		}
		if current != "" {
			result[current] = append(result[current], hunk)
		}
	}
	return result
}

func hunksAtLine(hunks []reviewPatchHunk, line int) []reviewPatchHunk {
	result := []reviewPatchHunk{}
	for _, hunk := range hunks {
		end := hunk.NewStart + hunk.NewCount - 1
		if hunk.NewCount == 0 {
			end = hunk.NewStart
		}
		if hunk.NewStart <= line && line <= end {
			result = append(result, hunk)
		}
	}
	return result
}

func sourceSnippet(lines []string, line int, snippet string) bool {
	if line < 1 || line > len(lines) || strings.TrimSpace(snippet) == "" {
		return false
	}
	count := strings.Count(strings.ReplaceAll(snippet, "\r\n", "\n"), "\n") + 1
	if line+count-1 > len(lines) {
		return false
	}
	body := strings.Join(lines[line-1:line-1+count], "\n")
	return strings.Contains(squash(body), squash(snippet))
}

func removedSnippet(hunks []reviewPatchHunk, snippet string) bool {
	target := squash(snippet)
	for _, hunk := range hunks {
		for _, row := range hunk.Rows {
			if row.Kind == '-' && strings.Contains(squash(row.Text), target) {
				return true
			}
		}
	}
	return false
}

func reviewCheck(repo string, item any, scope map[string]any, patch string) ([]string, []string, map[string]any) {
	finding, ok := item.(map[string]any)
	if !ok {
		return []string{"finding 必须是对象"}, nil, nil
	}
	errorsList := []string{}
	for _, name := range reviewTextFields {
		if text, ok := finding[name].(string); !ok || strings.TrimSpace(text) == "" {
			errorsList = append(errorsList, "缺少 "+name)
		}
	}
	line, ok := strictInteger(finding["line"])
	if !ok || line < 1 {
		errorsList = append(errorsList, "line 必须是正整数")
	}
	if len(errorsList) > 0 {
		return errorsList, nil, finding
	}
	severity := contracts.String(finding, "severity")
	if severity != "HIGH" && severity != "MEDIUM" && severity != "LOW" {
		errorsList = append(errorsList, "severity 不正确："+severity)
	}
	scopeName := contracts.String(finding, "scope")
	if scopeName != "incremental" && scopeName != "historical" {
		errorsList = append(errorsList, "scope 不正确："+scopeName)
	}
	name := contracts.String(finding, "file")
	candidate := name
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(repo, filepath.FromSlash(name))
	}
	root, _ := filepath.Abs(repo)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return append(errorsList, "file 不在业务仓内"), nil, finding
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return append(errorsList, "file 不在业务仓内"), nil, finding
	}
	name = filepath.ToSlash(relative)
	finding["file"] = name
	data, truncated, err := contracts.ReadRegularFile(absolute, maxSourceFileBytes)
	if err != nil {
		return append(errorsList, "file 无法读取"), nil, finding
	}
	if truncated {
		return append(errorsList, fmt.Sprintf("file 超过 %d 字节大小上限", maxSourceFileBytes)), nil, finding
	}
	text := strings.ReplaceAll(strings.ToValidUTF8(string(data), "\uFFFD"), "\r\n", "\n")
	scopeFiles := contracts.StringSlice(scope["files"])
	if scopeName == "incremental" {
		found := false
		for _, file := range scopeFiles {
			if file == name {
				found = true
			}
		}
		if !found {
			errorsList = append(errorsList, fmt.Sprintf("%s 不在本次增量内，不能标为 incremental", name))
		}
	}
	before := contracts.String(finding, "before")
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	if text == "" {
		lines = nil
	}
	if text != "" && line > len(lines) {
		errorsList = append(errorsList, "行号 "+strconv.Itoa(line)+" 超出文件长度")
	}
	hunks := hunksAtLine(parseReviewPatch(patch)[name], line)
	if !sourceSnippet(lines, line, before) && !removedSnippet(hunks, before) {
		errorsList = append(errorsList, "before 片段与文件行号或同一文件 diff hunk 不一致")
	}
	after := contracts.String(finding, "after")
	if squash(before) == squash(after) {
		errorsList = append(errorsList, "after 必须给出与 before 不同的修改内容")
	}
	if len(errorsList) > 0 {
		return errorsList, nil, finding
	}
	changed := inRanges(scope["changed_lines"], name, line)
	warnings := []string{}
	if scopeName == "historical" && changed {
		finding["scope"] = "incremental"
		warnings = append(warnings, fmt.Sprintf("%s:%d 是本次改动行，已从 historical 改为 incremental", name, line))
	} else if scopeName == "incremental" && !changed {
		errorsList = append(errorsList, fmt.Sprintf("%s:%d 不在本次改动行内，不能标为 incremental", name, line))
	}
	if contracts.String(finding, "scope") == "incremental" && len(hunks) == 0 {
		errorsList = append(errorsList, fmt.Sprintf("%s:%d 没有对应的 diff hunk", name, line))
	}
	return errorsList, warnings, finding
}

func strictInteger(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		return int(number), number == float64(int(number))
	case json.Number:
		parsed, err := strconv.Atoi(string(number))
		return parsed, err == nil
	default:
		return 0, false
	}
}

func containString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func containSource(item map[string]any, target string) bool {
	for _, source := range contracts.StringSlice(item["sources"]) {
		if source == target {
			return true
		}
	}
	return false
}

func sameReviewLocation(left, right map[string]any) bool {
	return reviewPath(contracts.String(left, "file")) == reviewPath(contracts.String(right, "file")) &&
		contracts.IntValue(left["line"]) == contracts.IntValue(right["line"])
}

func AcceptReview(repo string, record *agentruntime.RunUpdate, scope map[string]any, submitted map[string]any, previous []map[string]any) (map[string]any, error) {
	return acceptReview(repo, record, scope, submitted, previous, true)
}

func acceptReview(
	repo string,
	record *agentruntime.RunUpdate,
	scope map[string]any,
	submitted map[string]any,
	previous []map[string]any,
	requirePlatformHarness bool,
) (map[string]any, error) {
	errorsList := []string{}
	warnings := []string{}
	accepted := []map[string]any{}
	request, err := contracts.ReadObject(filepath.Join(record.Evidence, "review-request.json"))
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, contracts.StringSlice(request["warnings"])...)
	patchData, truncated, err := contracts.ReadRegularFile(
		filepath.Join(record.Evidence, "diff.patch"), agentruntime.MaxGitOutputBytes,
	)
	if err != nil {
		return nil, contracts.Errorf("无法读取增量补丁：%v", err)
	}
	if truncated {
		return nil, contracts.Errorf("增量补丁超过 %d 字节大小上限", agentruntime.MaxGitOutputBytes)
	}
	patch := string(patchData)
	input, _ := record.Input()
	advisorPolicy := gateAdvisorPolicy(
		scope, patch, contracts.Bool(input, "advisor_requested"))
	policy := harness.Policy{
		Agent: "gate", InputRef: "evidence/review-submitted.json",
		Allowed: []string{"expert-reviewer"}, Required: contracts.StringSlice(request["harness_required"]),
		Sections: map[string][]string{"expert-reviewer": {"## Spec", "## Standards"}},
		Advisor:  advisorPolicy,
	}
	var harnessCalls []map[string]any
	var harnessProblems []string
	if requirePlatformHarness {
		harnessCalls, harnessProblems, err = harness.Record(record, policy, submitted)
	} else {
		harnessCalls, harnessProblems, err = harness.RecordRecorded(record, policy, submitted)
	}
	if err != nil {
		return nil, err
	}
	errorsList = append(errorsList, harnessProblems...)
	advisor := harness.SummarizeAdvisor(advisorPolicy, harnessCalls)
	findingsRaw, ok := submitted["findings"].([]any)
	if !ok {
		findingsRaw = []any{}
		if _, present := submitted["findings"]; present {
			errorsList = append(errorsList, "缺少 findings 列表；没有问题时提交空列表")
		} else {
			errorsList = append(errorsList, "缺少 findings 列表；没有问题时提交空列表")
		}
	}
	if strings.TrimSpace(contracts.String(submitted, "summary")) == "" {
		errorsList = append(errorsList, "缺少 summary：说明审查了什么")
	}
	for index, item := range findingsRaw {
		bad, notes, finding := reviewCheck(repo, item, scope, patch)
		for _, text := range bad {
			errorsList = append(errorsList, fmt.Sprintf("第 %d 条：%s", index+1, text))
		}
		warnings = append(warnings, notes...)
		if len(bad) == 0 && finding != nil {
			finding["id"] = "review-" + strconv.Itoa(index+1)
			finding["sources"] = []string{"review"}
			if _, exists := finding["root_cause"]; !exists {
				finding["root_cause"] = contracts.String(finding, "summary")
			}
			accepted = append(accepted, finding)
		}
	}

	missedHigh := []string{}
	for index, existing := range contracts.Objects(request["tool_findings"]) {
		if !IsOpenHigh(existing) || contracts.IntValue(existing["line"]) < 1 {
			continue
		}
		covered := false
		for _, item := range accepted {
			if sameReviewLocation(item, existing) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		id := contracts.String(existing, "id")
		if id == "" {
			id = "tool-high-" + strconv.Itoa(index+1)
		}
		missedHigh = append(missedHigh, id)
		warnings = append(warnings, fmt.Sprintf(
			"模型遗漏了系统已有的 HIGH %s（%s:%d）", id,
			contracts.String(existing, "file"), contracts.IntValue(existing["line"])))
	}

	verdicts := map[string]map[string]any{}
	verdictOrder := []string{}
	for _, verdict := range contracts.Objects(submitted["previous"]) {
		id := contracts.String(verdict, "id")
		if _, exists := verdicts[id]; !exists {
			verdictOrder = append(verdictOrder, id)
		}
		verdicts[id] = verdict
	}
	verdictList := make([]map[string]any, 0, len(verdictOrder))
	for _, id := range verdictOrder {
		verdictList = append(verdictList, verdicts[id])
	}
	continued := map[string]bool{}
	for _, item := range accepted {
		if id := contracts.String(item, "prev_id"); id != "" {
			continued[id] = true
		}
	}
	for _, old := range previous {
		if !containSource(old, "review") {
			continue
		}
		id := contracts.String(old, "id")
		verdict := verdicts[id]
		if verdict == nil {
			verdict = map[string]any{}
		}
		status := contracts.String(verdict, "status")
		evidence := contracts.String(verdict, "evidence")
		if (status != "closed" && status != "remaining") || evidence == "" {
			errorsList = append(errorsList, "上次的 "+id+" 缺少结论（status 和 evidence）")
		} else if status == "remaining" && !continued[id] {
			errorsList = append(errorsList, "上次的 "+id+" 仍存在，但 findings 中没有 prev_id="+id+" 的条目")
		} else if status == "closed" && continued[id] {
			errorsList = append(errorsList, "上次的 "+id+" 同时被标为已关闭和仍存在")
		}
	}
	blocked := false
	for _, item := range accepted {
		if contracts.String(item, "severity") == "HIGH" && contracts.String(item, "scope") == "incremental" {
			blocked = true
		}
	}
	status := "PASS"
	if len(errorsList) > 0 {
		status = "PARTIAL"
	} else if blocked {
		status = "BLOCKED"
	}
	var reason any
	if len(errorsList) > 0 {
		reason = strings.Join(errorsList, "；")
	}
	evidenceRefs := []string{"evidence/review-request.json", "evidence/review-submitted.json"}
	if record.HasEvidence(harness.PlatformHarnessRecordPath) &&
		!containString(evidenceRefs, harness.PlatformHarnessRecordPath) {
		evidenceRefs = append(evidenceRefs, harness.PlatformHarnessRecordPath)
	}
	if len(harnessCalls) > 0 {
		evidenceRefs = append(evidenceRefs, "evidence/harness/calls.json")
		for _, call := range harnessCalls {
			if ref := contracts.String(call, "artifact_ref"); ref != "" {
				evidenceRefs = append(evidenceRefs, ref)
			}
			if ref := contracts.String(call, "response_ref"); ref != "" &&
				!containString(evidenceRefs, ref) {
				evidenceRefs = append(evidenceRefs, ref)
			}
		}
	}
	if contracts.String(advisor, "status") != "not_triggered" &&
		record.HasEvidence("evidence/advisor/result.json") &&
		!containString(evidenceRefs, "evidence/advisor/result.json") {
		evidenceRefs = append(evidenceRefs, "evidence/advisor/result.json")
	}
	for _, ref := range []string{
		"evidence/advisor/" + evaluation.RunnerTelemetryArtifact,
		"evidence/advisor/cursor-telemetry.json",
	} {
		if record.HasEvidence(ref) && !containString(evidenceRefs, ref) {
			evidenceRefs = append(evidenceRefs, ref)
		}
	}
	for _, ref := range contracts.StringSlice(request["evidence_refs"]) {
		if strings.HasPrefix(ref, "evidence/context/") && !containString(evidenceRefs, ref) {
			evidenceRefs = append(evidenceRefs, ref)
		}
	}
	result := map[string]any{
		"gate_id": "review", "status": status, "reason": reason,
		"summary": submitted["summary"], "findings": accepted, "warnings": warnings,
		"previous":      verdictList,
		"evidence_refs": evidenceRefs, "harness_calls": harnessCalls, "advisor": advisor,
		"quality": map[string]any{
			"missed_existing_high":     missedHigh,
			"semantic_review_required": true,
			"semantic_review_reasons": []string{
				"模型对 HIGH 规则、修复建议和未覆盖风险的判断需要按 rubric 独立评分",
			},
		},
	}
	if err := record.WriteJSONFile("evidence/gates/review.json", result); err != nil {
		return nil, err
	}
	detail := stringValue(reason)
	if detail == "" {
		detail = strconv.Itoa(len(accepted)) + " 条 finding"
	}
	if err := record.Trace("gate:review", status, agentruntime.TraceOptions{
		Tool: "model", InputRef: "evidence/review-submitted.json",
		OutputRef: "evidence/gates/review.json", Detail: detail,
	}); err != nil {
		return nil, err
	}
	return result, nil
}
