package evaluation

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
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

func TestParseBacktestAdvisorResultRequiresStrictValidSummary(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"status": "not_triggered", "allowed": []any{"arch-review"}, "triggers": []any{},
			"calls": 0, "duration_ms": 0, "influence": BacktestAdvisorInfluence,
		}
	}
	tests := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "missing calls", mutate: func(value map[string]any) { delete(value, "calls") }},
		{name: "string calls", mutate: func(value map[string]any) { value["calls"] = "0" }},
		{name: "negative duration", mutate: func(value map[string]any) { value["duration_ms"] = -1 }},
		{name: "fractional duration", mutate: func(value map[string]any) { value["duration_ms"] = 1.5 }},
		{name: "missing influence", mutate: func(value map[string]any) { delete(value, "influence") }},
		{name: "changed influence", mutate: func(value map[string]any) {
			value["influence"] = "changes_verdict"
		}},
		{name: "untriggered with call", mutate: func(value map[string]any) { value["calls"] = 1 }},
		{name: "pending without trigger", mutate: func(value map[string]any) {
			value["status"] = "pending"
			value["calls"] = 0
		}},
		{name: "completed without call", mutate: func(value map[string]any) {
			value["status"] = "completed"
			value["triggers"] = []any{"user_requested"}
			value["calls"] = 0
		}},
		{name: "invalid allowed item", mutate: func(value map[string]any) {
			value["allowed"] = []any{"arch-review", 1}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := valid()
			test.mutate(value)
			if parsed := ParseBacktestAdvisorResult(value); parsed != nil {
				t.Fatalf("异常 Advisor 摘要不能进入统计：%+v", parsed)
			}
		})
	}
}

func TestParseBacktestAdvisorResultValidatesCallDetails(t *testing.T) {
	version := "sha256:" + strings.Repeat("a", 64)
	artifactSHA := strings.Repeat("b", 64)
	summary := map[string]any{
		"status": "completed", "allowed": []any{"arch-review"},
		"triggers": []any{"user_requested"}, "calls": 1, "duration_ms": 420,
		"influence": BacktestAdvisorInfluence,
	}
	harnessCalls := []any{
		map[string]any{
			"name": "expert-reviewer", "version": version,
			"artifact": "primary review",
		},
		map[string]any{
			"name": "arch-review", "version": version, "role": "advisor",
			"trigger": "user_requested", "outcome": "ok", "duration_ms": 420,
			"model": map[string]any{
				"provider": "test", "name": "advisor-model", "version": "1",
				"parameters": map[string]any{},
			},
			"cost": map[string]any{
				"amount": 0.12, "currency": "USD", "known": true,
				"source": "cursor-cli-stream-json",
				"usage": map[string]any{
					"input_tokens": 200, "output_tokens": 50, "total_tokens": 250,
				},
			},
			"artifact_ref":    "evidence/harness/arch-review-2.md",
			"artifact_sha256": artifactSHA,
		},
	}
	parsed := ParseBacktestAdvisorResult(summary, harnessCalls)
	if parsed == nil || !parsed.DetailsObserved || len(parsed.CallRecords) != 1 ||
		parsed.CallRecords[0].Name != "arch-review" ||
		parsed.CallRecords[0].Version != version ||
		parsed.CallRecords[0].ArtifactRef != "evidence/harness/arch-review-2.md" ||
		parsed.CallRecords[0].ArtifactSHA256 != artifactSHA ||
		parsed.CallRecords[0].Model == nil ||
		parsed.CallRecords[0].Model.Name != "advisor-model" ||
		parsed.CallRecords[0].Cost == nil ||
		parsed.CallRecords[0].Cost.Amount != 0.12 ||
		parsed.CallRecords[0].Cost.Usage == nil ||
		parsed.CallRecords[0].Cost.Usage.TotalTokens != 250 {
		t.Fatalf("Advisor 调用明细未完整保留：%+v", parsed)
	}
	if summaryOnly := ParseBacktestAdvisorResult(summary); summaryOnly == nil ||
		summaryOnly.DetailsObserved || len(summaryOnly.CallRecords) != 0 {
		t.Fatalf("旧摘要应可读但不能伪装为已观测调用明细：%+v", summaryOnly)
	}

	invalid := []struct {
		name    string
		passNil bool
		mutate  func([]any, map[string]any) ([]any, map[string]any)
	}{
		{name: "missing list", passNil: true},
		{name: "missing artifact", mutate: func(calls []any, summary map[string]any) ([]any, map[string]any) {
			call := contracts.Objects(calls)[1]
			delete(call, "artifact_ref")
			delete(call, "artifact_sha256")
			return calls, summary
		}},
		{name: "bad version", mutate: func(calls []any, summary map[string]any) ([]any, map[string]any) {
			contracts.Objects(calls)[1]["version"] = "main"
			return calls, summary
		}},
		{name: "duration mismatch", mutate: func(calls []any, summary map[string]any) ([]any, map[string]any) {
			summary["duration_ms"] = 421
			return calls, summary
		}},
		{name: "count mismatch", mutate: func(calls []any, summary map[string]any) ([]any, map[string]any) {
			summary["calls"] = 2
			return calls, summary
		}},
		{name: "invalid model", mutate: func(calls []any, summary map[string]any) ([]any, map[string]any) {
			delete(contracts.Objects(calls)[1]["model"].(map[string]any), "version")
			return calls, summary
		}},
		{name: "invalid cost", mutate: func(calls []any, summary map[string]any) ([]any, map[string]any) {
			contracts.Objects(calls)[1]["cost"].(map[string]any)["amount"] = -1
			return calls, summary
		}},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			callsCopy, summaryCopy := cloneAdvisorTestMaps(harnessCalls, summary)
			callValue := any(callsCopy)
			if test.passNil {
				callValue = nil
			} else if test.mutate != nil {
				callsCopy, summaryCopy = test.mutate(callsCopy, summaryCopy)
				callValue = callsCopy
			}
			if parsed := ParseBacktestAdvisorResult(summaryCopy, callValue); parsed != nil {
				t.Fatalf("异常调用明细不能进入统计：%+v", parsed)
			}
		})
	}
}

func TestParseBacktestAdvisorResultKeepsRedactedFailureDetails(t *testing.T) {
	version := "sha256:" + strings.Repeat("e", 64)
	summary := map[string]any{
		"status": "failed", "allowed": []any{"arch-review"},
		"triggers": []any{"money"}, "calls": 2, "duration_ms": 900,
		"influence": BacktestAdvisorInfluence,
	}
	harnessCalls := []any{
		map[string]any{
			"name": "arch-review", "version": version, "role": "advisor",
			"trigger": "money", "outcome": "timeout", "duration_ms": 300,
			"error": "API_KEY=secret-advisor",
		},
		map[string]any{
			"name": "arch-review", "version": version, "role": "advisor",
			"trigger": "money", "outcome": "failed", "duration_ms": 600,
			"error": "Authorization: Bearer secret-token",
		},
	}
	parsed := ParseBacktestAdvisorResult(summary, harnessCalls)
	if parsed == nil || parsed.Status != "failed" || !parsed.DetailsObserved ||
		len(parsed.CallRecords) != 2 ||
		parsed.CallRecords[0].Outcome != "timeout" ||
		parsed.CallRecords[1].Outcome != "failed" {
		t.Fatalf("失败 Advisor 调用明细未保留：%+v", parsed)
	}
	for _, record := range parsed.CallRecords {
		if record.Error == "" || !strings.Contains(record.Error, "[REDACTED]") ||
			strings.Contains(record.Error, "secret-") {
			t.Fatalf("Advisor 错误信息未脱敏：%+v", record)
		}
	}
}

func cloneAdvisorTestMaps(calls []any, summary map[string]any) ([]any, map[string]any) {
	body, _ := json.Marshal(map[string]any{"calls": calls, "summary": summary})
	var decoded map[string]any
	_ = json.Unmarshal(body, &decoded)
	return decoded["calls"].([]any), decoded["summary"].(map[string]any)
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
	if summary.ObservedRuns != 5 || summary.TriggeredRuns != 4 || summary.AttemptedRuns != 3 ||
		summary.NotTriggeredRuns != 1 || summary.PendingRuns != 1 ||
		summary.CompletedRuns != 1 || summary.TimeoutRuns != 1 ||
		summary.FailedRuns != 1 || summary.Calls != 4 ||
		summary.TotalDurationMS != 1800 {
		t.Fatalf("Advisor 计数不正确：%+v", summary)
	}
	if !advisorTestClose(summary.TriggerRate, 0.8) ||
		!advisorTestClose(summary.AttemptRate, 0.6) ||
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

func TestBacktestAdapterBackfillsLegacyAdvisorAttempts(t *testing.T) {
	report := BacktestReport{
		CaseSummaries: []BacktestCaseSummary{{
			Name: "case", Runs: 1,
			Advisor: &BacktestAdvisorSummary{
				ObservedRuns: 1, TriggeredRuns: 1, CompletedRuns: 1, TriggerRate: 1,
			},
		}},
	}
	normalized := backtestCaseSummaries(&report)["case"].Advisor
	if normalized == nil || normalized.AttemptedRuns != 1 ||
		!advisorTestClose(normalized.AttemptRate, 1) {
		t.Fatalf("旧报告应补齐实际 Advisor 尝试次数：%+v", normalized)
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

func TestBacktestComparisonReportsControlledAdvisorQualityDifference(t *testing.T) {
	baseline := advisorComparisonReport(
		t, false, "deepseek", 0.5,
		advisorNotTriggeredResult(),
		BacktestCaseResult{
			Name: "case", Run: 1, Passed: false,
			StatusCorrect: false, TargetApplicable: true, TargetHit: false,
			FalsePositives: 1, FalseNegatives: 1,
			EvidenceExpected: 2, EvidenceUsed: 1, ReviewRequired: true,
			DurationMS: 500, Cost: &AdapterCost{Amount: 1, Currency: "USD"},
		},
	)
	current := advisorComparisonReport(
		t, true, "deepseek", 1,
		advisorCompletedResult(t),
		BacktestCaseResult{
			Name: "case", Run: 1, Passed: true,
			StatusCorrect: true, TargetApplicable: true, TargetHit: true,
			EvidenceExpected: 2, EvidenceUsed: 2,
			DurationMS: 700, Cost: &AdapterCost{Amount: 2, Currency: "USD"},
		},
	)
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	if err := AttachBacktestBaseline(&current, path); err != nil {
		t.Fatal(err)
	}
	if len(current.Compare.AdvisorChanges) != 1 {
		t.Fatalf("缺少 Advisor 前后比较：%+v", current.Compare)
	}
	change := current.Compare.AdvisorChanges[0]
	if !change.Comparable || len(change.Issues) != 0 ||
		change.Baseline == nil || change.Current == nil ||
		change.QualityChange == nil ||
		change.Delta.AttemptedRunsDelta != 1 ||
		!advisorTestClose(change.Delta.AttemptRateDelta, 1) {
		t.Fatalf("受控 Advisor 比较元数据不正确：%+v", change)
	}
	quality := change.QualityChange
	if !advisorTestClose(quality.Delta, 0.5) ||
		!advisorTestClose(quality.BaselineScoreStdDev, 0) ||
		!advisorTestClose(quality.CurrentScoreStdDev, 0) ||
		!advisorTestClose(quality.StatusCorrectRateDelta, 1) ||
		!advisorTestClose(quality.FalsePositivesDelta, -1) ||
		!advisorTestClose(quality.FalseNegativesDelta, -1) ||
		!advisorTestClose(quality.EvidenceUseRateDelta, 0.5) ||
		quality.ReviewRequiredDelta != -1 ||
		!advisorTestClose(quality.DurationDeltaMS, 200) ||
		!advisorTestClose(quality.CostChanges["USD"], 1) {
		t.Fatalf("Advisor 质量差异不完整：%+v", quality)
	}
}

func TestBacktestAdvisorComparisonRejectsModelChange(t *testing.T) {
	baseline := advisorComparisonReport(
		t, false, "model-a", 1,
		advisorNotTriggeredResult(),
		BacktestCaseResult{
			Name: "case", Run: 1, Passed: true, StatusCorrect: true,
			EvidenceExpected: 1, EvidenceUsed: 1,
		},
	)
	current := advisorComparisonReport(
		t, true, "model-b", 1,
		advisorCompletedResult(t),
		BacktestCaseResult{
			Name: "case", Run: 1, Passed: true, StatusCorrect: true,
			EvidenceExpected: 1, EvidenceUsed: 1,
		},
	)
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	if err := AttachBacktestBaseline(&current, path); err != nil {
		t.Fatal(err)
	}
	change := current.Compare.AdvisorChanges[0]
	if change.Comparable || change.QualityChange != nil ||
		!strings.Contains(strings.Join(change.Issues, "；"), "实际 Agent 模型身份不一致") {
		t.Fatalf("模型变化不能被归因于 Advisor：%+v", change)
	}
}

func TestBacktestAdvisorComparisonRejectsNonControlledRuns(t *testing.T) {
	tests := []struct {
		name     string
		baseline func(*BacktestReport)
		current  func(*BacktestReport)
		want     string
	}{
		{
			name: "baseline already attempted advisor",
			baseline: func(report *BacktestReport) {
				report.Cases[0].Advisor = advisorCompletedResult(t)
				FinalizeBacktestReport(report)
			},
			want: "基线已经实际执行 Advisor",
		},
		{
			name: "baseline pending advisor",
			baseline: func(report *BacktestReport) {
				report.Cases[0].Advisor = &BacktestAdvisorResult{
					Status: "pending", Allowed: []string{"arch-review"},
					Triggers: []string{"user_requested"}, Influence: BacktestAdvisorInfluence,
				}
				FinalizeBacktestReport(report)
			},
			want: "基线存在未完成的 Advisor 触发",
		},
		{
			name: "candidate did not complete every repeat",
			current: func(report *BacktestReport) {
				report.Cases = append(report.Cases, BacktestCaseResult{
					Name: "case", Run: 2, Passed: true, StatusCorrect: true,
					EvidenceExpected: 1, EvidenceUsed: 1,
					Advisor: &BacktestAdvisorResult{
						Status: "pending", Allowed: []string{"arch-review"},
						Triggers: []string{"user_requested"}, Influence: BacktestAdvisorInfluence,
					},
				})
				report.RunsPerCase = 2
				FinalizeBacktestReport(report)
			},
			want: "候选没有在该 Case 的全部运行中成功完成 Advisor",
		},
		{
			name: "missing actual agent model",
			baseline: func(report *BacktestReport) {
				report.Cases[0].Model = nil
			},
			want: "缺少实际 Agent 模型身份",
		},
		{
			name: "missing advisor model",
			current: func(report *BacktestReport) {
				report.Cases[0].Advisor.CallRecords[0].Model = nil
			},
			want: "候选 Advisor 调用缺少实际模型身份",
		},
		{
			name: "missing advisor cost telemetry",
			current: func(report *BacktestReport) {
				report.Cases[0].Advisor.CallRecords[0].Cost.Source = ""
			},
			want: "候选 Advisor 调用缺少可信成本遥测",
		},
		{
			name: "case run count changed",
			current: func(report *BacktestReport) {
				report.Cases = append(report.Cases, BacktestCaseResult{
					Name: "case", Run: 2, Passed: true, StatusCorrect: true,
					EvidenceExpected: 1, EvidenceUsed: 1,
					Model: report.Cases[0].Model, GraderModel: report.Cases[0].GraderModel,
					Score: report.Cases[0].Score, Advisor: advisorCompletedResult(t),
				})
				report.RunsPerCase = 2
				FinalizeBacktestReport(report)
			},
			want: "双方运行数量不一致",
		},
		{
			name: "experiment configuration changed",
			current: func(report *BacktestReport) {
				report.Environment["timeout_seconds"] = float64(600)
				report.ConfigHash = backtestConfigHash(*report)
			},
			want: "实验配置身份仍不一致",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseline := advisorComparisonReport(
				t, false, "deepseek", 1,
				advisorNotTriggeredResult(),
				BacktestCaseResult{
					Name: "case", Run: 1, Passed: true, StatusCorrect: true,
					EvidenceExpected: 1, EvidenceUsed: 1,
				},
			)
			current := advisorComparisonReport(
				t, true, "deepseek", 1,
				advisorCompletedResult(t),
				BacktestCaseResult{
					Name: "case", Run: 1, Passed: true, StatusCorrect: true,
					EvidenceExpected: 1, EvidenceUsed: 1,
				},
			)
			if test.baseline != nil {
				test.baseline(&baseline)
			}
			if test.current != nil {
				test.current(&current)
			}
			path := filepath.Join(t.TempDir(), "baseline.json")
			if err := contracts.WriteJSON(path, baseline); err != nil {
				t.Fatal(err)
			}
			if err := AttachBacktestBaseline(&current, path); err != nil {
				t.Fatal(err)
			}
			change := current.Compare.AdvisorChanges[0]
			if change.Comparable || change.QualityChange != nil ||
				!strings.Contains(strings.Join(change.Issues, "；"), test.want) {
				t.Fatalf("非受控比较不能被归因于 Advisor：%+v", change)
			}
		})
	}
}

func TestBacktestAdvisorComparisonRejectsReorderedRunModels(t *testing.T) {
	build := func(advisorRequested bool, reverse bool, current bool) BacktestReport {
		report := BacktestReport{
			Agent: "gate", Mode: "real", QualityEligible: true,
			DatasetHash: "sha256:dataset", ScorerVersion: BacktestScorerVersion,
			BudgetCurrency: "USD", MaxRuns: 2, RunsPerCase: 2,
			Adapter: "test-runner",
			Runtime: map[string]any{
				"agent_version": "test", "rules_version": "1",
				"skill_hash": strings.Repeat("a", 64),
			},
			Environment: map[string]any{
				"backtest_mode": "real", "timeout_seconds": float64(300),
			},
		}
		if advisorRequested {
			report.Environment["advisor_requested"] = true
		}
		AttachBacktestVersions(&report, "prompt", "grader", nil, nil)
		models := []AdapterModel{
			{Provider: "test", Name: "model-a", Version: "1"},
			{Provider: "test", Name: "model-b", Version: "1"},
		}
		if reverse {
			models[0], models[1] = models[1], models[0]
		}
		for index := range models {
			advisor := advisorNotTriggeredResult()
			if current {
				advisor = advisorCompletedResult(t)
			}
			grader := AdapterModel{Provider: "test", Name: "grader", Version: "1"}
			RecordBacktestCase(&report, BacktestCaseResult{
				Name: "case", Run: index + 1, Passed: true, StatusCorrect: true,
				EvidenceExpected: 1, EvidenceUsed: 1,
				Model: &models[index], GraderModel: &grader,
				Score:   &BacktestScore{Level: 1, Reason: "test"},
				Advisor: advisor,
			})
		}
		FinalizeBacktestReport(&report)
		return report
	}
	baseline := build(false, false, false)
	current := build(true, true, true)
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	if err := AttachBacktestBaseline(&current, path); err != nil {
		t.Fatal(err)
	}
	change := current.Compare.AdvisorChanges[0]
	if change.Comparable || change.QualityChange != nil ||
		!strings.Contains(strings.Join(change.Issues, "；"), "逐次实际 Agent 模型身份不一致") {
		t.Fatalf("运行时模型顺序变化不能被归因于 Advisor：%+v", change)
	}
}

func TestBacktestAdvisorComparisonRejectsInconsistentAdvisorModels(t *testing.T) {
	build := func(advisorRequested bool) BacktestReport {
		report := BacktestReport{
			Agent: "gate", Mode: "real", QualityEligible: true,
			DatasetHash: "sha256:dataset", ScorerVersion: BacktestScorerVersion,
			BudgetCurrency: "USD", MaxRuns: 2, RunsPerCase: 2,
			Adapter: "test-runner",
			Runtime: map[string]any{
				"agent_version": "test", "rules_version": "1",
				"skill_hash": strings.Repeat("a", 64),
			},
			Environment: map[string]any{
				"backtest_mode": "real", "timeout_seconds": float64(300),
			},
		}
		if advisorRequested {
			report.Environment["advisor_requested"] = true
		}
		AttachBacktestVersions(&report, "prompt", "grader", nil, nil)
		model := AdapterModel{Provider: "test", Name: "primary", Version: "1"}
		grader := AdapterModel{Provider: "test", Name: "grader", Version: "1"}
		for run := 1; run <= 2; run++ {
			advisor := advisorNotTriggeredResult()
			if advisorRequested {
				advisor = advisorCompletedResult(t)
				if run == 2 {
					advisor.CallRecords[0].Model.Name = "advisor-model-2"
				}
			}
			RecordBacktestCase(&report, BacktestCaseResult{
				Name: "case", Run: run, Passed: true, StatusCorrect: true,
				EvidenceExpected: 1, EvidenceUsed: 1,
				Model: &model, GraderModel: &grader,
				Score: &BacktestScore{Level: 1, Reason: "test"}, Advisor: advisor,
			})
		}
		FinalizeBacktestReport(&report)
		return report
	}
	baseline := build(false)
	current := build(true)
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	if err := AttachBacktestBaseline(&current, path); err != nil {
		t.Fatal(err)
	}
	change := current.Compare.AdvisorChanges[0]
	if change.Comparable || change.QualityChange != nil ||
		!strings.Contains(strings.Join(change.Issues, "；"), "候选逐次 Advisor 模型身份不一致") {
		t.Fatalf("Advisor 模型变化不能被归因于 Advisor：%+v", change)
	}
}

func advisorComparisonReport(
	t *testing.T,
	advisorRequested bool,
	modelName string,
	score float64,
	advisor *BacktestAdvisorResult,
	item BacktestCaseResult,
) BacktestReport {
	t.Helper()
	report := BacktestReport{
		Agent: "gate", Mode: "real", QualityEligible: true,
		DatasetHash: "sha256:dataset", ScorerVersion: BacktestScorerVersion,
		BudgetCurrency: "USD", MaxRuns: 1, RunsPerCase: 1,
		Adapter: "test-runner",
		Runtime: map[string]any{
			"agent_version": "test", "rules_version": "1",
			"skill_hash": strings.Repeat("a", 64),
		},
		Environment: map[string]any{
			"backtest_mode": "real", "timeout_seconds": float64(300),
		},
	}
	if advisorRequested {
		report.Environment["advisor_requested"] = true
	}
	AttachBacktestVersions(&report, "prompt", "grader", nil, nil)
	model := AdapterModel{
		Provider: "test", Name: modelName, Version: "1",
		Parameters: map[string]any{"temperature": 0},
	}
	grader := AdapterModel{
		Provider: "test", Name: "grader", Version: "1",
		Parameters: map[string]any{"temperature": 0},
	}
	item.Model, item.GraderModel = &model, &grader
	item.Advisor = advisor
	item.Score = &BacktestScore{
		Level: score, Reason: "test",
		EvidenceRefs: []string{"evidence/diff.patch"},
	}
	RecordBacktestCase(&report, item)
	FinalizeBacktestReport(&report)
	return report
}

func advisorNotTriggeredResult() *BacktestAdvisorResult {
	return &BacktestAdvisorResult{
		Status: "not_triggered", Allowed: []string{"arch-review"},
		Triggers: []string{}, Calls: 0, DurationMS: 0,
		Influence: BacktestAdvisorInfluence, DetailsObserved: true,
		CallRecords: []BacktestAdvisorCall{},
	}
}

func advisorCompletedResult(t *testing.T) *BacktestAdvisorResult {
	t.Helper()
	version := "sha256:" + strings.Repeat("c", 64)
	model := &AdapterModel{
		Provider: "test", Name: "advisor-model", Version: "1",
		Parameters: map[string]any{},
	}
	cost := &AdapterCost{
		Amount: 0.12, Currency: "USD", Known: true,
		Source: "cursor-cli-stream-json",
		Usage: &AdapterUsage{
			InputTokens: 200, OutputTokens: 50, TotalTokens: 250,
		},
	}
	return &BacktestAdvisorResult{
		Status: "completed", Allowed: []string{"arch-review"},
		Triggers: []string{"user_requested"}, Calls: 1, DurationMS: 420,
		Influence: BacktestAdvisorInfluence, DetailsObserved: true,
		CallRecords: []BacktestAdvisorCall{{
			Role: "advisor", Name: "arch-review", Version: version,
			Trigger: "user_requested", Outcome: "ok", DurationMS: 420,
			Model: model, Cost: cost,
			ArtifactRef:    "evidence/harness/arch-review-2.md",
			ArtifactSHA256: strings.Repeat("d", 64),
		}},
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
