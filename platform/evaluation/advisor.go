package evaluation

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const BacktestAdvisorInfluence = "recorded_only_does_not_change_verdict"

type BacktestAdvisorCall struct {
	Role           string        `json:"role"`
	Name           string        `json:"name"`
	Version        string        `json:"version"`
	Trigger        string        `json:"trigger"`
	Outcome        string        `json:"outcome"`
	DurationMS     int64         `json:"duration_ms"`
	Model          *AdapterModel `json:"model,omitempty"`
	Cost           *AdapterCost  `json:"cost,omitempty"`
	ArtifactRef    string        `json:"artifact_ref,omitempty"`
	ArtifactSHA256 string        `json:"artifact_sha256,omitempty"`
	Error          string        `json:"error,omitempty"`
}

type BacktestAdvisorResult struct {
	Status          string                `json:"status"`
	Allowed         []string              `json:"allowed"`
	Triggers        []string              `json:"triggers"`
	Calls           int                   `json:"calls"`
	DurationMS      int64                 `json:"duration_ms"`
	Influence       string                `json:"influence,omitempty"`
	DetailsObserved bool                  `json:"details_observed,omitempty"`
	CallRecords     []BacktestAdvisorCall `json:"call_records,omitempty"`
}

// BacktestAdvisorSummary counts only runs that recorded Advisor metadata.
// Status rates use triggered runs as the denominator, and triggered duration
// includes pending triggers with zero measured Advisor time.
type BacktestAdvisorSummary struct {
	ObservedRuns               int            `json:"observed_runs"`
	TriggeredRuns              int            `json:"triggered_runs"`
	AttemptedRuns              int            `json:"attempted_runs"`
	NotTriggeredRuns           int            `json:"not_triggered_runs"`
	PendingRuns                int            `json:"pending_runs"`
	CompletedRuns              int            `json:"completed_runs"`
	TimeoutRuns                int            `json:"timeout_runs"`
	FailedRuns                 int            `json:"failed_runs"`
	TriggerRate                float64        `json:"trigger_rate"`
	AttemptRate                float64        `json:"attempt_rate"`
	PendingRate                float64        `json:"pending_rate"`
	CompletedRate              float64        `json:"completed_rate"`
	TimeoutRate                float64        `json:"timeout_rate"`
	FailureRate                float64        `json:"failure_rate"`
	Calls                      int            `json:"calls"`
	TotalDurationMS            int64          `json:"total_duration_ms"`
	AverageTriggeredDurationMS float64        `json:"average_triggered_duration_ms"`
	AverageCallDurationMS      float64        `json:"average_call_duration_ms"`
	TriggerCounts              map[string]int `json:"trigger_counts"`
}

type BacktestAdvisorDelta struct {
	ObservedRunsDelta               int            `json:"observed_runs_delta"`
	TriggeredRunsDelta              int            `json:"triggered_runs_delta"`
	AttemptedRunsDelta              int            `json:"attempted_runs_delta"`
	NotTriggeredRunsDelta           int            `json:"not_triggered_runs_delta"`
	PendingRunsDelta                int            `json:"pending_runs_delta"`
	CompletedRunsDelta              int            `json:"completed_runs_delta"`
	TimeoutRunsDelta                int            `json:"timeout_runs_delta"`
	FailedRunsDelta                 int            `json:"failed_runs_delta"`
	TriggerRateDelta                float64        `json:"trigger_rate_delta"`
	AttemptRateDelta                float64        `json:"attempt_rate_delta"`
	PendingRateDelta                float64        `json:"pending_rate_delta"`
	CompletedRateDelta              float64        `json:"completed_rate_delta"`
	TimeoutRateDelta                float64        `json:"timeout_rate_delta"`
	FailureRateDelta                float64        `json:"failure_rate_delta"`
	CallsDelta                      int            `json:"calls_delta"`
	TotalDurationMSDelta            int64          `json:"total_duration_ms_delta"`
	AverageTriggeredDurationMSDelta float64        `json:"average_triggered_duration_ms_delta"`
	AverageCallDurationMSDelta      float64        `json:"average_call_duration_ms_delta"`
	TriggerCountsDelta              map[string]int `json:"trigger_counts_delta,omitempty"`
}

type BacktestAdvisorChange struct {
	Name          string                  `json:"name"`
	Baseline      *BacktestAdvisorSummary `json:"baseline,omitempty"`
	Current       *BacktestAdvisorSummary `json:"current,omitempty"`
	Delta         BacktestAdvisorDelta    `json:"delta"`
	Comparable    bool                    `json:"comparable"`
	Issues        []string                `json:"issues"`
	QualityChange *BacktestScoreChange    `json:"quality_change,omitempty"`
}

// ParseBacktestAdvisorResult strictly parses the summary. When harnessCalls is
// provided, Advisor call records must match the summary exactly.
func ParseBacktestAdvisorResult(value any, harnessCalls ...any) *BacktestAdvisorResult {
	object, ok := contracts.Object(value)
	if !ok {
		return nil
	}
	status, ok := requiredBacktestAdvisorString(object, "status")
	if !ok {
		return nil
	}
	allowed, ok := requiredBacktestAdvisorStrings(object, "allowed")
	if !ok {
		return nil
	}
	triggers, ok := requiredBacktestAdvisorStrings(object, "triggers")
	if !ok {
		return nil
	}
	rawCalls, present := object["calls"]
	calls, ok := backtestAdvisorNonNegativeInt(rawCalls)
	if !present || !ok || calls > math.MaxInt {
		return nil
	}
	rawDuration, present := object["duration_ms"]
	duration, ok := backtestAdvisorNonNegativeInt(rawDuration)
	if !present || !ok {
		return nil
	}
	influence, ok := requiredBacktestAdvisorString(object, "influence")
	if !ok || influence != BacktestAdvisorInfluence {
		return nil
	}
	if !validBacktestAdvisorSummary(status, triggers, calls, duration) {
		return nil
	}
	result := &BacktestAdvisorResult{
		Status: status, Allowed: allowed, Triggers: triggers,
		Calls: int(calls), DurationMS: duration, Influence: influence,
	}
	if len(harnessCalls) > 1 {
		return nil
	}
	if len(harnessCalls) == 1 {
		records, recordsOK := parseBacktestAdvisorCalls(harnessCalls[0], *result)
		if !recordsOK {
			return nil
		}
		result.DetailsObserved = true
		result.CallRecords = records
	}
	return result
}

func requiredBacktestAdvisorString(object map[string]any, key string) (string, bool) {
	value, present := object[key]
	if !present {
		return "", false
	}
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	text = strings.TrimSpace(text)
	return text, text != ""
}

func requiredBacktestAdvisorStrings(object map[string]any, key string) ([]string, bool) {
	value, present := object[key]
	if !present {
		return nil, false
	}
	var items []any
	switch typed := value.(type) {
	case []string:
		result := make([]string, len(typed))
		for index, item := range typed {
			item = strings.TrimSpace(item)
			if item == "" {
				return nil, false
			}
			result[index] = item
		}
		return result, true
	case []any:
		items = typed
	default:
		return nil, false
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return nil, false
		}
		result = append(result, text)
	}
	return result, true
}

func backtestAdvisorNonNegativeInt(value any) (int64, bool) {
	const maxSafeInteger = int64(1 << 53)
	var result int64
	switch typed := value.(type) {
	case int:
		result = int64(typed)
	case int64:
		result = typed
	case float64:
		if typed < 0 || typed > float64(maxSafeInteger) || typed != math.Trunc(typed) {
			return 0, false
		}
		result = int64(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, false
		}
		result = parsed
	default:
		return 0, false
	}
	if result < 0 || result > maxSafeInteger {
		return 0, false
	}
	return result, true
}

func validBacktestAdvisorSummary(status string, triggers []string, calls, duration int64) bool {
	switch status {
	case "not_triggered":
		return len(triggers) == 0 && calls == 0 && duration == 0
	case "pending":
		return len(triggers) > 0 && calls == 0 && duration == 0
	case "completed", "timeout", "failed":
		return len(triggers) > 0 && calls > 0
	default:
		return false
	}
}

func parseBacktestAdvisorCalls(value any, summary BacktestAdvisorResult) ([]BacktestAdvisorCall, bool) {
	var items []any
	switch typed := value.(type) {
	case []any:
		items = typed
	case []map[string]any:
		items = make([]any, len(typed))
		for index := range typed {
			items[index] = typed[index]
		}
	default:
		return nil, false
	}
	allowed := stringSet(summary.Allowed)
	summaryTriggers := stringSet(summary.Triggers)
	records := []BacktestAdvisorCall{}
	totalDuration := int64(0)
	hasCompleted, hasTimeout, hasFailed := false, false, false
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		role := "primary"
		if rawRole, present := object["role"]; present {
			role, ok = rawRole.(string)
			if !ok {
				return nil, false
			}
			role = strings.TrimSpace(role)
		}
		if role != "" && role != "primary" && role != "advisor" {
			return nil, false
		}
		if role != "advisor" {
			continue
		}
		name, ok := requiredBacktestAdvisorString(object, "name")
		if !ok || filepath.Base(name) != name || !allowed[name] {
			return nil, false
		}
		version, ok := requiredBacktestAdvisorString(object, "version")
		if !ok || !validBacktestAdvisorVersion(version) {
			return nil, false
		}
		trigger, ok := requiredBacktestAdvisorString(object, "trigger")
		if !ok || !summaryTriggers[trigger] {
			return nil, false
		}
		outcome, ok := requiredBacktestAdvisorString(object, "outcome")
		if !ok || (outcome != "ok" && outcome != "timeout" && outcome != "failed") {
			return nil, false
		}
		rawDuration, present := object["duration_ms"]
		duration, ok := backtestAdvisorNonNegativeInt(rawDuration)
		if !present || !ok {
			return nil, false
		}
		record := BacktestAdvisorCall{
			Role: role, Name: name, Version: version, Trigger: trigger,
			Outcome: outcome, DurationMS: duration,
		}
		if rawModel, present := object["model"]; present {
			model, modelOK := parseBacktestAdvisorModel(rawModel)
			if !modelOK {
				return nil, false
			}
			record.Model = model
		}
		if rawCost, present := object["cost"]; present {
			cost, costOK := parseBacktestAdvisorCost(rawCost)
			if !costOK {
				return nil, false
			}
			record.Cost = cost
		}
		artifactRef, hasArtifactRef, artifactRefValid := optionalBacktestAdvisorString(object, "artifact_ref")
		artifactSHA, hasArtifactSHA, artifactSHAValid := optionalBacktestAdvisorString(object, "artifact_sha256")
		if !artifactRefValid || !artifactSHAValid {
			return nil, false
		}
		if hasArtifactRef != hasArtifactSHA ||
			hasArtifactRef && (!validBacktestAdvisorArtifactRef(artifactRef) ||
				!validBacktestAdvisorSHA256(artifactSHA)) {
			return nil, false
		}
		record.ArtifactRef, record.ArtifactSHA256 = artifactRef, artifactSHA
		errorText, hasError, errorValid := optionalBacktestAdvisorString(object, "error")
		if !errorValid {
			return nil, false
		}
		if outcome == "ok" && !hasArtifactRef {
			return nil, false
		}
		if outcome != "ok" && !hasError {
			return nil, false
		}
		if hasError {
			record.Error = contracts.RedactText(errorText)
		}
		records = append(records, record)
		totalDuration += duration
		switch outcome {
		case "ok":
			hasCompleted = true
		case "timeout":
			hasTimeout = true
		case "failed":
			hasFailed = true
		}
	}
	if len(records) != summary.Calls || totalDuration != summary.DurationMS {
		return nil, false
	}
	switch summary.Status {
	case "completed":
		if !hasCompleted || hasTimeout || hasFailed {
			return nil, false
		}
	case "timeout":
		if !hasTimeout || hasFailed {
			return nil, false
		}
	case "failed":
		if !hasFailed {
			return nil, false
		}
	}
	return records, true
}

func parseBacktestAdvisorModel(value any) (*AdapterModel, bool) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var model AdapterModel
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&model); err != nil {
		return nil, false
	}
	if strings.TrimSpace(model.Provider) == "" ||
		strings.TrimSpace(model.Name) == "" ||
		strings.TrimSpace(model.Version) == "" {
		return nil, false
	}
	return &model, true
}

func parseBacktestAdvisorCost(value any) (*AdapterCost, bool) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var cost AdapterCost
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cost); err != nil {
		return nil, false
	}
	if strings.TrimSpace(cost.Currency) == "" || cost.Amount < 0 ||
		math.IsNaN(cost.Amount) || math.IsInf(cost.Amount, 0) {
		return nil, false
	}
	if cost.Usage != nil && invalidBacktestAdvisorUsage(*cost.Usage) {
		return nil, false
	}
	cost.Currency = strings.ToUpper(cost.Currency)
	return &cost, true
}

func invalidBacktestAdvisorUsage(usage AdapterUsage) bool {
	return usage.InputTokens < 0 || usage.OutputTokens < 0 ||
		usage.CacheReadTokens < 0 || usage.CacheWriteTokens < 0 ||
		usage.ReasoningTokens < 0 || usage.TotalTokens < 0 ||
		usage.ToolCalls < 0
}

func optionalBacktestAdvisorString(object map[string]any, key string) (string, bool, bool) {
	value, present := object[key]
	if !present {
		return "", false, true
	}
	if value == nil {
		return "", false, false
	}
	text, ok := value.(string)
	if !ok {
		return "", false, false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false, false
	}
	return text, true, true
}

func validBacktestAdvisorVersion(value string) bool {
	return strings.HasPrefix(value, "sha256:") &&
		validBacktestAdvisorSHA256(strings.TrimPrefix(value, "sha256:"))
}

func validBacktestAdvisorSHA256(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validBacktestAdvisorArtifactRef(value string) bool {
	clean := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(value, "\\", "/")))
	return clean != "" && clean != "." && !strings.HasPrefix(clean, "/") &&
		!strings.HasPrefix(clean, "../") && clean != ".." && !strings.Contains(clean, ":")
}

func stringSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

func summarizeBacktestAdvisors(items []BacktestCaseResult) *BacktestAdvisorSummary {
	summary := BacktestAdvisorSummary{TriggerCounts: map[string]int{}}
	for _, item := range items {
		advisor := item.Advisor
		if advisor == nil {
			continue
		}
		summary.ObservedRuns++
		summary.Calls += advisor.Calls
		summary.TotalDurationMS += advisor.DurationMS
		if advisor.Status == "not_triggered" {
			summary.NotTriggeredRuns++
			continue
		}
		summary.TriggeredRuns++
		switch advisor.Status {
		case "pending":
			summary.PendingRuns++
		case "completed":
			summary.CompletedRuns++
			summary.AttemptedRuns++
		case "timeout":
			summary.TimeoutRuns++
			summary.AttemptedRuns++
		case "failed":
			summary.FailedRuns++
			summary.AttemptedRuns++
		}
		seen := map[string]bool{}
		for _, trigger := range advisor.Triggers {
			trigger = strings.TrimSpace(trigger)
			if trigger == "" || seen[trigger] {
				continue
			}
			seen[trigger] = true
			summary.TriggerCounts[trigger]++
		}
	}
	if summary.ObservedRuns == 0 {
		return nil
	}
	summary.TriggerRate = float64(summary.TriggeredRuns) / float64(summary.ObservedRuns)
	summary.AttemptRate = float64(summary.AttemptedRuns) / float64(summary.ObservedRuns)
	if summary.TriggeredRuns > 0 {
		triggered := float64(summary.TriggeredRuns)
		summary.PendingRate = float64(summary.PendingRuns) / triggered
		summary.CompletedRate = float64(summary.CompletedRuns) / triggered
		summary.TimeoutRate = float64(summary.TimeoutRuns) / triggered
		summary.FailureRate = float64(summary.FailedRuns) / triggered
		summary.AverageTriggeredDurationMS = float64(summary.TotalDurationMS) / triggered
	}
	if summary.Calls > 0 {
		summary.AverageCallDurationMS = float64(summary.TotalDurationMS) / float64(summary.Calls)
	}
	return &summary
}

func backtestAdvisorDelta(baseline, current BacktestAdvisorSummary) BacktestAdvisorDelta {
	baselineAttempted := backtestAdvisorAttemptedRuns(baseline)
	currentAttempted := backtestAdvisorAttemptedRuns(current)
	delta := BacktestAdvisorDelta{
		ObservedRunsDelta:     current.ObservedRuns - baseline.ObservedRuns,
		TriggeredRunsDelta:    current.TriggeredRuns - baseline.TriggeredRuns,
		AttemptedRunsDelta:    currentAttempted - baselineAttempted,
		NotTriggeredRunsDelta: current.NotTriggeredRuns - baseline.NotTriggeredRuns,
		PendingRunsDelta:      current.PendingRuns - baseline.PendingRuns,
		CompletedRunsDelta:    current.CompletedRuns - baseline.CompletedRuns,
		TimeoutRunsDelta:      current.TimeoutRuns - baseline.TimeoutRuns,
		FailedRunsDelta:       current.FailedRuns - baseline.FailedRuns,
		TriggerRateDelta:      current.TriggerRate - baseline.TriggerRate,
		AttemptRateDelta: backtestAdvisorAttemptRate(current) -
			backtestAdvisorAttemptRate(baseline),
		PendingRateDelta:                current.PendingRate - baseline.PendingRate,
		CompletedRateDelta:              current.CompletedRate - baseline.CompletedRate,
		TimeoutRateDelta:                current.TimeoutRate - baseline.TimeoutRate,
		FailureRateDelta:                current.FailureRate - baseline.FailureRate,
		CallsDelta:                      current.Calls - baseline.Calls,
		TotalDurationMSDelta:            current.TotalDurationMS - baseline.TotalDurationMS,
		AverageTriggeredDurationMSDelta: current.AverageTriggeredDurationMS - baseline.AverageTriggeredDurationMS,
		AverageCallDurationMSDelta:      current.AverageCallDurationMS - baseline.AverageCallDurationMS,
		TriggerCountsDelta:              map[string]int{},
	}
	for trigger, count := range current.TriggerCounts {
		if change := count - baseline.TriggerCounts[trigger]; change != 0 {
			delta.TriggerCountsDelta[trigger] = change
		}
	}
	for trigger, count := range baseline.TriggerCounts {
		if _, exists := current.TriggerCounts[trigger]; !exists && count != 0 {
			delta.TriggerCountsDelta[trigger] = -count
		}
	}
	if len(delta.TriggerCountsDelta) == 0 {
		delta.TriggerCountsDelta = nil
	}
	return delta
}

func backtestAdvisorAttemptedRuns(summary BacktestAdvisorSummary) int {
	if summary.AttemptedRuns > 0 || summary.ObservedRuns == 0 {
		return summary.AttemptedRuns
	}
	return summary.CompletedRuns + summary.TimeoutRuns + summary.FailedRuns
}

func backtestAdvisorAttemptRate(summary BacktestAdvisorSummary) float64 {
	if summary.ObservedRuns == 0 {
		return 0
	}
	return float64(backtestAdvisorAttemptedRuns(summary)) / float64(summary.ObservedRuns)
}

func normalizeBacktestAdvisorSummary(summary *BacktestAdvisorSummary) *BacktestAdvisorSummary {
	if summary == nil {
		return nil
	}
	normalized := *summary
	if normalized.AttemptedRuns == 0 {
		normalized.AttemptedRuns = normalized.CompletedRuns +
			normalized.TimeoutRuns + normalized.FailedRuns
	}
	if normalized.ObservedRuns > 0 {
		normalized.AttemptRate = float64(normalized.AttemptedRuns) /
			float64(normalized.ObservedRuns)
	}
	return &normalized
}

func advisorComparisonIssues(
	baseline, current BacktestReport,
	caseName string,
	baselineAdvisor, currentAdvisor *BacktestAdvisorSummary,
	hasQuality bool,
) []string {
	issues := []string{}
	if baseline.Mode != "real" || current.Mode != "real" ||
		!baseline.QualityEligible || !current.QualityEligible {
		issues = append(issues, "Advisor 质量比较要求双方均为真实且可评分回测")
	}
	if baseline.DatasetHash == "" || baseline.DatasetHash != current.DatasetHash {
		issues = append(issues, "双方数据集哈希不一致")
	}
	if baseline.Versions != current.Versions {
		issues = append(issues, "双方 Agent、规则、Skill、提示词或评分器版本不一致")
	}
	if advisorExperimentConfigHash(baseline) != advisorExperimentConfigHash(current) {
		issues = append(issues, "忽略 advisor_requested 后，双方实验配置身份仍不一致")
	}
	issues = append(issues, advisorRunAlignmentIssues(baseline, current, caseName)...)
	if baselineAdvisor == nil || currentAdvisor == nil {
		issues = append(issues, "至少一方缺少 Advisor 观测数据")
	}
	if !hasQuality {
		issues = append(issues, "至少一方缺少可用于比较的五档评分结果")
	}
	if baselineAdvisor != nil && currentAdvisor != nil {
		baselineRuns := advisorCaseRunCount(baseline, caseName)
		currentRuns := advisorCaseRunCount(current, caseName)
		if baselineAdvisor.ObservedRuns <= 0 || currentAdvisor.ObservedRuns <= 0 {
			issues = append(issues, "至少一方没有可统计的 Advisor 运行")
		} else if baselineAdvisor.ObservedRuns != baselineRuns ||
			currentAdvisor.ObservedRuns != currentRuns {
			issues = append(issues, "至少一方的 Advisor 观测未覆盖该 Case 的全部运行")
		}
		baselineAttempted := backtestAdvisorAttemptedRuns(*baselineAdvisor)
		currentAttempted := backtestAdvisorAttemptedRuns(*currentAdvisor)
		if baselineAttempted != 0 {
			issues = append(issues, "基线已经实际执行 Advisor，不能作为未执行对照")
		}
		if baselineAdvisor.PendingRuns != 0 {
			issues = append(issues, "基线存在未完成的 Advisor 触发，不能作为干净对照")
		}
		if currentAttempted == 0 {
			issues = append(issues, "候选没有实际执行 Advisor")
		}
		if currentAdvisor.CompletedRuns != currentRuns {
			issues = append(issues, "候选没有在该 Case 的全部运行中成功完成 Advisor")
		}
		if currentAdvisor.CompletedRuns > 0 && !advisorCallDetailsComplete(current, caseName) {
			issues = append(issues, "缺少完整 Advisor 调用明细，无法核对 Skill 版本和产物")
		}
		issues = append(issues, advisorCallAccountingIssues(current, caseName)...)
	}
	return issues
}

func advisorCallAccountingIssues(report BacktestReport, caseName string) []string {
	issues := []string{}
	models := map[string]bool{}
	missingModel := false
	invalidCost := false
	for _, item := range report.Cases {
		if item.Name != caseName || item.Advisor == nil || item.Advisor.Status != "completed" {
			continue
		}
		for _, call := range item.Advisor.CallRecords {
			if call.Outcome != "ok" {
				continue
			}
			if validAdvisorModel(call.Model) {
				models[singleModelIdentity(*call.Model)] = true
			} else {
				missingModel = true
			}
			if !validAdvisorCallCost(call.Cost) {
				invalidCost = true
			}
		}
	}
	if missingModel {
		issues = append(issues, "候选 Advisor 调用缺少实际模型身份")
	}
	if invalidCost {
		issues = append(issues, "候选 Advisor 调用缺少可信成本遥测")
	}
	if len(models) > 1 {
		issues = append(issues, "候选逐次 Advisor 模型身份不一致")
	}
	return issues
}

func validAdvisorCallCost(cost *AdapterCost) bool {
	if cost == nil {
		return false
	}
	return strings.TrimSpace(cost.Currency) != "" &&
		strings.TrimSpace(cost.Source) != "" &&
		cost.Amount >= 0 &&
		(cost.Known || cost.Usage != nil) &&
		(cost.Usage == nil || !invalidBacktestAdvisorUsage(*cost.Usage))
}

func advisorCallDetailsComplete(report BacktestReport, caseName string) bool {
	completed := 0
	for _, item := range report.Cases {
		if item.Name != caseName || item.Advisor == nil || item.Advisor.Status != "completed" {
			continue
		}
		completed++
		if !item.Advisor.DetailsObserved || len(item.Advisor.CallRecords) != item.Advisor.Calls {
			return false
		}
	}
	return completed > 0
}

func advisorCaseRunCount(report BacktestReport, caseName string) int {
	count := 0
	for _, item := range report.Cases {
		if item.Name == caseName {
			count++
		}
	}
	return count
}

type advisorRunIdentity struct {
	scored   bool
	model    string
	grader   string
	modelOK  bool
	graderOK bool
}

func advisorRunAlignmentIssues(baseline, current BacktestReport, caseName string) []string {
	issues := []string{}
	baselineRuns, baselineIssues := advisorRunIdentities(baseline, caseName)
	currentRuns, currentIssues := advisorRunIdentities(current, caseName)
	issues = append(issues, baselineIssues...)
	issues = append(issues, currentIssues...)
	if len(baselineRuns) == 0 || len(currentRuns) == 0 {
		issues = append(issues, "至少一方没有逐次运行样本，无法进行受控比较")
		return issues
	}
	if len(baselineRuns) != len(currentRuns) {
		issues = append(issues, "双方运行数量不一致")
		return issues
	}
	baselineScored, currentScored := 0, 0
	modelMismatch, graderMismatch := false, false
	for run, baselineRun := range baselineRuns {
		currentRun, exists := currentRuns[run]
		if !exists {
			issues = append(issues, "双方运行序号集合不一致")
			return issues
		}
		if baselineRun.scored {
			baselineScored++
		}
		if currentRun.scored {
			currentScored++
		}
		if baselineRun.scored != currentRun.scored {
			issues = append(issues, "双方可评分运行序号不一致")
			return issues
		}
		if baselineRun.modelOK && currentRun.modelOK &&
			baselineRun.model != currentRun.model {
			modelMismatch = true
		}
		if baselineRun.graderOK && currentRun.graderOK &&
			baselineRun.grader != currentRun.grader {
			graderMismatch = true
		}
	}
	if baselineScored == 0 || baselineScored != currentScored {
		issues = append(issues, "双方可评分运行数量不一致")
	}
	if modelMismatch {
		issues = append(issues, "双方逐次实际 Agent 模型身份不一致")
	}
	if graderMismatch {
		issues = append(issues, "双方逐次实际评分模型身份不一致")
	}
	return issues
}

func advisorRunIdentities(report BacktestReport, caseName string) (map[int]advisorRunIdentity, []string) {
	runs := map[int]advisorRunIdentity{}
	issues := []string{}
	missingModel, missingGrader := false, false
	for _, item := range report.Cases {
		if item.Name != caseName {
			continue
		}
		if item.Run <= 0 {
			issues = append(issues, "至少一方存在无效的逐次运行序号")
			continue
		}
		if _, exists := runs[item.Run]; exists {
			issues = append(issues, "至少一方存在重复的逐次运行序号")
			continue
		}
		identity := advisorRunIdentity{scored: item.Score != nil}
		if validAdvisorModel(item.Model) {
			identity.model = singleModelIdentity(*item.Model)
			identity.modelOK = true
		} else {
			missingModel = true
		}
		if validAdvisorModel(item.GraderModel) {
			identity.grader = singleModelIdentity(*item.GraderModel)
			identity.graderOK = true
		} else {
			missingGrader = true
		}
		runs[item.Run] = identity
	}
	if missingModel {
		issues = append(issues, "至少一方存在缺少实际 Agent 模型身份的运行")
	}
	if missingGrader {
		issues = append(issues, "至少一方存在缺少实际评分模型身份的运行")
	}
	return runs, issues
}

func validAdvisorModel(model *AdapterModel) bool {
	return model != nil &&
		strings.TrimSpace(model.Provider) != "" &&
		strings.TrimSpace(model.Name) != "" &&
		strings.TrimSpace(model.Version) != ""
}

func advisorExperimentConfigHash(report BacktestReport) string {
	environment := make(map[string]any, len(report.Environment))
	for key, value := range report.Environment {
		if key != "advisor_requested" {
			environment[key] = value
		}
	}
	report.Environment = environment
	return backtestConfigHash(report)
}
