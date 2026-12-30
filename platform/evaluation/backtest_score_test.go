package evaluation

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func testRubric() BacktestRubric {
	return BacktestRubric{
		Version: "1", ConfirmedBy: "maintainer", ExpectedAnswer: "expected",
		EvidenceRefs: []string{"evidence/command.log"},
		Criteria: []BacktestRubricCriterion{
			{ID: "root-cause", Description: "root cause", Weight: 2},
			{ID: "verification", Description: "verification", Weight: 1},
		},
	}
}

func TestEvaluateGraderResponseUsesFiveLevels(t *testing.T) {
	response := GraderResponse{
		Criteria: []GraderCriterionResult{
			{ID: "root-cause", Score: 0.5, Reason: "部分命中"},
			{ID: "verification", Score: 1, Reason: "完整命中"},
		},
		EvidenceRefs: []string{"evidence/command.log"},
		Model: AdapterModel{
			Provider: "test", Name: "grader", Version: "1", Parameters: map[string]any{},
		},
		Cost: AdapterCost{Currency: "USD"},
	}
	score, err := EvaluateGraderResponse(response, testRubric())
	if err != nil {
		t.Fatal(err)
	}
	if score.Level != 0.75 || len(score.Criteria) != 2 || score.Reason == "" ||
		len(score.EvidenceRefs) != 1 {
		t.Fatalf("五档评分不正确：%+v", score)
	}
	for _, value := range []float64{0, 0.25, 0.5, 0.75, 1} {
		if !ValidBacktestScore(value) {
			t.Fatalf("合法五档分数被拒绝：%v", value)
		}
	}
	if ValidBacktestScore(0.3) {
		t.Fatal("允许了五档之外的分数")
	}
}

func TestEvaluateGraderResponseRejectsInvalidContract(t *testing.T) {
	response := GraderResponse{
		Criteria: []GraderCriterionResult{
			{ID: "root-cause", Score: 0.3, Reason: "非法分数"},
			{ID: "verification", Score: 1, Reason: "完整命中"},
		},
		EvidenceRefs: []string{"evidence/command.log"},
	}
	if _, err := EvaluateGraderResponse(response, testRubric()); err == nil {
		t.Fatal("五档之外的分数必须拒绝")
	}
	response.Criteria[0].Score = 1
	response.Criteria = response.Criteria[:1]
	if _, err := EvaluateGraderResponse(response, testRubric()); err == nil {
		t.Fatal("缺少评分项必须拒绝")
	}
}

func TestCombineAdapterCostsPreservesTelemetrySources(t *testing.T) {
	first := AdapterCost{
		Amount: 0.25, Currency: "usd", Known: true, Source: "cursor-cli-stream-json",
	}
	second := AdapterCost{
		Amount: 0.10, Currency: "USD", Known: true, Source: "cursor-cli-stream-json",
	}
	combined, err := CombineAdapterCosts(first, second)
	if err != nil {
		t.Fatal(err)
	}
	if combined.Amount != 0.35 || combined.Currency != "USD" ||
		combined.Source != "cursor-cli-stream-json" {
		t.Fatalf("相同遥测来源合并后必须保留：%+v", combined)
	}

	second.Source = "runner-response"
	combined, err = CombineAdapterCosts(first, second)
	if err != nil {
		t.Fatal(err)
	}
	if combined.Source != "cursor-cli-stream-json+runner-response" {
		t.Fatalf("不同遥测来源必须组合：%+v", combined)
	}

	second.Source = ""
	combined, err = CombineAdapterCosts(first, second)
	if err != nil {
		t.Fatal(err)
	}
	if combined.Source != "cursor-cli-stream-json" {
		t.Fatalf("缺失来源不能覆盖已有遥测来源：%+v", combined)
	}
}

func TestFinalizeBacktestStabilityAndBudgetExclusion(t *testing.T) {
	report := BacktestReport{}
	for index, score := range []float64{0, 0.5, 1} {
		RecordBacktestCase(&report, BacktestCaseResult{
			Name: "case", Run: index + 1, Passed: score == 1,
			Score: &BacktestScore{Level: score}, StatusCorrect: true,
			EvidenceExpected: 1, EvidenceUsed: 1,
		})
	}
	RecordBacktestCase(&report, BacktestCaseResult{
		Name: "case", Run: 4, Outcome: "BUDGET_EXCEEDED",
	})
	FinalizeBacktestReport(&report)
	if len(report.CaseSummaries) != 1 || report.ScoredRuns != 3 {
		t.Fatalf("预算中止应排除在平均分外：%+v", report)
	}
	summary := report.CaseSummaries[0]
	if summary.Runs != 4 || summary.ScoredRuns != 3 || summary.SuccessRate != 0.25 ||
		summary.MeanScore != 0.5 || summary.BestScore != 1 || summary.WorstScore != 0 ||
		summary.ScoreRange != 1 || math.Abs(summary.ScoreStdDev-0.408248290463863) > 1e-12 {
		t.Fatalf("稳定性统计不正确：%+v", summary)
	}
}

func TestBacktestComparisonIncludesScoreDelta(t *testing.T) {
	baseline := BacktestReport{
		CaseSummaries: []BacktestCaseSummary{
			{
				Name: "case", Runs: 3, ScoredRuns: 3, Successes: 1, SuccessRate: 1.0 / 3.0,
				MeanScore: 0.5, AverageDurationMS: 100, TotalCost: map[string]float64{"USD": 3},
			},
		},
	}
	current := BacktestReport{
		CaseSummaries: []BacktestCaseSummary{
			{
				Name: "case", Runs: 3, ScoredRuns: 3, Successes: 3, SuccessRate: 1,
				MeanScore: 0.75, AverageDurationMS: 80, TotalCost: map[string]float64{"USD": 1.5},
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
	if len(current.Compare.Fixed) != 1 || len(current.Compare.ScoreChanges) != 1 ||
		current.Compare.ScoreChanges[0].Delta != 0.25 ||
		current.Compare.ScoreChanges[0].DurationDeltaMS != -20 ||
		current.Compare.ScoreChanges[0].CostChanges["USD"] != -0.5 {
		t.Fatalf("评分前后差异不正确：%+v", current.Compare)
	}
}

func TestBacktestComparisonOmitsUnmeteredCostDelta(t *testing.T) {
	baseline := BacktestReport{
		UnmeteredRuns: 1,
		CaseSummaries: []BacktestCaseSummary{
			{
				Name: "case", Runs: 1, ScoredRuns: 1, Successes: 1, SuccessRate: 1,
				MeanScore: 1, TotalCost: map[string]float64{"USD": 1},
				UnmeteredRuns: 1,
			},
		},
	}
	current := BacktestReport{
		UnmeteredRuns: 1,
		CaseSummaries: []BacktestCaseSummary{
			{
				Name: "case", Runs: 1, ScoredRuns: 1, Successes: 1, SuccessRate: 1,
				MeanScore: 1, UnmeteredRuns: 1,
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
	change := current.Compare.ScoreChanges[0]
	if len(change.BaselineAverageCost) != 0 || len(change.CurrentAverageCost) != 0 ||
		len(change.CostChanges) != 0 {
		t.Fatalf("成本未计量时不得输出美元成本差异：%+v", change)
	}
}

func TestAttachBacktestBaselineRejectsSymlink(t *testing.T) {
	requireEvaluationSymlinkSupport(t)
	baseline := BacktestReport{}
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked-baseline.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := AttachBacktestBaseline(&BacktestReport{}, link); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("回测基线必须拒绝符号链接：%v", err)
	}
}

func TestFindIrrelevantEvidenceRefsUsesAttachedEvidence(t *testing.T) {
	got := FindIrrelevantEvidenceRefs(
		[]string{"evidence/log-1.txt#L4", "evidence/diff.patch", "evidence/replay/base.zip", "evidence/diff.patch"},
		[]string{"evidence/log-1.txt", "evidence/diff.patch"},
	)
	if len(got) != 1 || got[0] != "evidence/replay/base.zip" {
		t.Fatalf("无关证据识别不正确：%v", got)
	}
	if got := FindIrrelevantEvidenceRefs(nil, []string{"evidence/diff.patch"}); len(got) != 0 {
		t.Fatalf("没有模型引用时不应产生无关证据：%v", got)
	}
}
