package evaluation

import (
	"math"
	"path/filepath"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func advisorTestResult(status string, triggers []string, calls int, duration int64) *BacktestAdvisorResult {
	return &BacktestAdvisorResult{
		Status: status, Allowed: []string{"arch-review"}, Triggers: triggers,
		Calls: calls, DurationMS: duration,
		Influence: "recorded_only_does_not_change_verdict",
	}
}

func TestParseBacktestAdvisorResultKeepsUnknownAndUntriggeredSeparate(t *testing.T) {
	parsed := ParseBacktestAdvisorResult(map[string]any{
		"status": "not_triggered", "allowed": []any{"arch-review"}, "triggers": []any{},
		"calls": 0, "duration_ms": 0,
		"influence": "recorded_only_does_not_change_verdict",
	})
	if parsed == nil || parsed.Status != "not_triggered" ||
		len(parsed.Allowed) != 1 || len(parsed.Triggers) != 0 ||
		parsed.Calls != 0 || parsed.DurationMS != 0 {
		t.Fatalf("未触发记录未正确解析：%+v", parsed)
	}
	if parsed := ParseBacktestAdvisorResult(nil); parsed != nil {
		t.Fatalf("缺失 Advisor 不能被当作未触发：%+v", parsed)
	}
	if parsed := ParseBacktestAdvisorResult(map[string]any{"status": "unknown"}); parsed != nil {
		t.Fatalf("未知 Advisor 状态不能被统计：%+v", parsed)
	}
}

func TestFinalizeBacktestIncludesAdvisorStatistics(t *testing.T) {
	report := BacktestReport{}
	items := []BacktestCaseResult{
		{
			Name: "case", Run: 1, Outcome: "BUDGET_EXCEEDED",
			Advisor: advisorTestResult("completed", []string{"money", "auth", "money"}, 2, 1000),
		},
		{
			Name: "case", Run: 2,
			Advisor: advisorTestResult("timeout", []string{"money"}, 1, 500),
		},
		{
			Name: "case", Run: 3,
			Advisor: advisorTestResult("failed", []string{"auth"}, 1, 300),
		},
		{
			Name: "case", Run: 4,
			Advisor: advisorTestResult("pending", []string{"money"}, 0, 0),
		},
		{
			Name: "case", Run: 5,
			Advisor: advisorTestResult("not_triggered", []string{}, 0, 0),
		},
		{Name: "case", Run: 6},
	}
	for _, item := range items {
		RecordBacktestCase(&report, item)
	}
	FinalizeBacktestReport(&report)

	if report.ScoredRuns != 0 || len(report.CaseSummaries) != 1 {
		t.Fatalf("无评分运行仍应保留 Advisor 统计：%+v", report)
	}
	summary := report.CaseSummaries[0].Advisor
	if summary == nil || report.Advisor == nil {
		t.Fatalf("Advisor 汇总缺失：%+v", report)
	}
	if summary.ObservedRuns != 5 || summary.TriggeredRuns != 4 ||
		summary.NotTriggeredRuns != 1 || summary.PendingRuns != 1 ||
		summary.CompletedRuns != 1 || summary.TimeoutRuns != 1 ||
		summary.FailedRuns != 1 || summary.Calls != 4 ||
		summary.TotalDurationMS != 1800 {
		t.Fatalf("Advisor 计数不正确：%+v", summary)
	}
	if !advisorTestClose(summary.TriggerRate, 0.8) ||
		!advisorTestClose(summary.PendingRate, 0.25) ||
		!advisorTestClose(summary.CompletedRate, 0.25) ||
		!advisorTestClose(summary.TimeoutRate, 0.25) ||
		!advisorTestClose(summary.FailureRate, 0.25) ||
		!advisorTestClose(summary.AverageTriggeredDurationMS, 450) ||
		!advisorTestClose(summary.AverageCallDurationMS, 450) {
		t.Fatalf("Advisor 比率或耗时不正确：%+v", summary)
	}
	if summary.TriggerCounts["money"] != 3 || summary.TriggerCounts["auth"] != 2 ||
		len(summary.TriggerCounts) != 2 {
		t.Fatalf("Advisor 触发原因计数不正确：%+v", summary.TriggerCounts)
	}
}

func TestBacktestAdvisorStatisticsKeepMissingDataUnknown(t *testing.T) {
	report := BacktestReport{}
	RecordBacktestCase(&report, BacktestCaseResult{Name: "case", Run: 1})
	FinalizeBacktestReport(&report)
	if report.Advisor != nil || report.CaseSummaries[0].Advisor != nil {
		t.Fatalf("缺失数据不应生成未触发统计：%+v", report.Advisor)
	}
	if summary := backtestCaseSummaries(&report)["case"]; summary.Advisor != nil {
		t.Fatalf("旧报告回退不应臆造 Advisor 数据：%+v", summary.Advisor)
	}
}

func TestBacktestComparisonIncludesAdvisorChangesWithoutScores(t *testing.T) {
	baseline := BacktestReport{
		CaseSummaries: []BacktestCaseSummary{{Name: "case", Runs: 2}},
		Cases: []BacktestCaseResult{
			{
				Name: "case", Run: 1,
				Advisor: advisorTestResult("completed", []string{"money"}, 1, 800),
			},
			{
				Name: "case", Run: 2,
				Advisor: advisorTestResult("not_triggered", []string{}, 0, 0),
			},
		},
	}
	current := BacktestReport{
		CaseSummaries: []BacktestCaseSummary{{Name: "case", Runs: 2}},
		Cases: []BacktestCaseResult{
			{
				Name: "case", Run: 1,
				Advisor: advisorTestResult("completed", []string{"money"}, 1, 500),
			},
			{
				Name: "case", Run: 2,
				Advisor: advisorTestResult("completed", []string{"auth"}, 1, 100),
			},
		},
	}
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	if err := AttachBacktestBaseline(&current, path); err != nil {
		t.Fatal(err)
	}
	if len(current.Compare.ScoreChanges) != 0 || len(current.Compare.AdvisorChanges) != 1 {
		t.Fatalf("无评分 Case 仍应比较 Advisor：%+v", current.Compare)
	}
	change := current.Compare.AdvisorChanges[0]
	if change.Name != "case" || change.Delta.TriggeredRunsDelta != 1 ||
		!advisorTestClose(change.Delta.TriggerRateDelta, 0.5) ||
		change.Delta.CompletedRunsDelta != 1 ||
		change.Delta.CallsDelta != 1 ||
		change.Delta.TotalDurationMSDelta != -200 ||
		!advisorTestClose(change.Delta.AverageTriggeredDurationMSDelta, -500) ||
		change.Delta.TriggerCountsDelta["auth"] != 1 {
		t.Fatalf("Advisor 前后差异不正确：%+v", change)
	}
}

func TestBacktestHistoryIncludesAdvisorSnapshotAndTrend(t *testing.T) {
	root := t.TempDir()
	first := makeHistoryReport(
		"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
	first.CaseSummaries[0].Advisor = &BacktestAdvisorSummary{
		ObservedRuns: 2, TriggeredRuns: 1, NotTriggeredRuns: 1, PendingRuns: 1,
		TriggerRate: 0.5, PendingRate: 1,
		TriggerCounts: map[string]int{"money": 1},
	}
	if _, err := SaveBacktestReport(root, &first); err != nil {
		t.Fatal(err)
	}
	second := makeHistoryReport(
		"2026-12-25T01:01:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
	second.CaseSummaries[0].Advisor = &BacktestAdvisorSummary{
		ObservedRuns: 2, TriggeredRuns: 2, CompletedRuns: 2,
		TriggerRate: 1, CompletedRate: 1, Calls: 2, TotalDurationMS: 400,
		AverageTriggeredDurationMS: 200, AverageCallDurationMS: 200,
		TriggerCounts: map[string]int{"money": 2},
	}
	if _, err := SaveBacktestReport(root, &second); err != nil {
		t.Fatal(err)
	}
	history, err := LoadCaseHistory(root, "diagnose", "case-a")
	if err != nil {
		t.Fatal(err)
	}
	if history.ReportCount != 2 || history.Entries[0].Advisor == nil ||
		history.Entries[1].Advisor == nil || history.Entries[1].Trend == nil ||
		history.Entries[1].Trend.Advisor == nil {
		t.Fatalf("历史记录缺少 Advisor 快照或趋势：%+v", history)
	}
	trend := history.Entries[1].Trend.Advisor
	if trend.TriggeredRunsDelta != 1 || trend.CompletedRunsDelta != 2 ||
		trend.PendingRunsDelta != -1 || !advisorTestClose(trend.TriggerRateDelta, 0.5) ||
		!advisorTestClose(trend.CompletedRateDelta, 1) ||
		trend.CallsDelta != 2 || trend.TotalDurationMSDelta != 400 ||
		trend.TriggerCountsDelta["money"] != 1 {
		t.Fatalf("Advisor 历史趋势不正确：%+v", trend)
	}
}

func advisorTestClose(got, want float64) bool {
	return math.Abs(got-want) < 1e-12
}
