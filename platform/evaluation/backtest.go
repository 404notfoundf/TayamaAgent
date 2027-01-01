package evaluation

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const BacktestScorerVersion = "3"

type BacktestCaseResult struct {
	Name               string                 `json:"name"`
	Run                int                    `json:"run"`
	CaseBudgetUSD      *float64               `json:"case_budget_usd,omitempty"`
	Passed             bool                   `json:"passed"`
	Outcome            string                 `json:"outcome,omitempty"`
	Mode               string                 `json:"mode,omitempty"`
	Adapter            string                 `json:"adapter,omitempty"`
	GraderAdapter      string                 `json:"grader_adapter,omitempty"`
	ExpectedStatus     string                 `json:"expected_status,omitempty"`
	ActualStatus       string                 `json:"actual_status,omitempty"`
	StatusCorrect      bool                   `json:"status_correct"`
	TargetApplicable   bool                   `json:"target_applicable"`
	TargetHit          bool                   `json:"target_hit"`
	TargetExpected     int                    `json:"target_expected"`
	TargetMatched      int                    `json:"target_matched"`
	FalsePositives     int                    `json:"false_positives"`
	FalseNegatives     int                    `json:"false_negatives"`
	EvidenceExpected   int                    `json:"evidence_expected"`
	EvidenceUsed       int                    `json:"evidence_used"`
	Missing            []string               `json:"missing,omitempty"`
	EvidenceRefs       []string               `json:"evidence_refs,omitempty"`
	GraderEvidenceRefs []string               `json:"grader_evidence_refs,omitempty"`
	IrrelevantRefs     []string               `json:"irrelevant_evidence_refs,omitempty"`
	MissedExistingHigh []string               `json:"missed_existing_high,omitempty"`
	SemanticReview     bool                   `json:"semantic_review_required"`
	SemanticReasons    []string               `json:"semantic_review_reasons,omitempty"`
	Score              *BacktestScore         `json:"score,omitempty"`
	ReviewRequired     bool                   `json:"review_required"`
	ReviewReasons      []string               `json:"review_reasons,omitempty"`
	Model              *AdapterModel          `json:"model,omitempty"`
	GraderModel        *AdapterModel          `json:"grader_model,omitempty"`
	AgentDurationMS    int64                  `json:"agent_duration_ms,omitempty"`
	AdvisorDurationMS  int64                  `json:"advisor_duration_ms,omitempty"`
	GraderDurationMS   int64                  `json:"grader_duration_ms,omitempty"`
	DurationMS         int64                  `json:"duration_ms,omitempty"`
	Cost               *AdapterCost           `json:"cost,omitempty"`
	Advisor            *BacktestAdvisorResult `json:"advisor,omitempty"`
	Error              string                 `json:"error,omitempty"`
}

type BacktestCompare struct {
	Baseline       string                  `json:"baseline"`
	Fixed          []string                `json:"fixed"`
	Regressed      []string                `json:"regressed"`
	Added          []string                `json:"added"`
	Removed        []string                `json:"removed"`
	ScoreChanges   []BacktestScoreChange   `json:"score_changes"`
	AdvisorChanges []BacktestAdvisorChange `json:"advisor_changes,omitempty"`
}

type BacktestScoreChange struct {
	Name                      string             `json:"name"`
	BaselineRuns              int                `json:"baseline_runs"`
	CurrentRuns               int                `json:"current_runs"`
	BaselineScoredRuns        int                `json:"baseline_scored_runs"`
	CurrentScoredRuns         int                `json:"current_scored_runs"`
	BaselineScore             float64            `json:"baseline_score"`
	CurrentScore              float64            `json:"current_score"`
	Delta                     float64            `json:"delta"`
	BaselineScoreStdDev       float64            `json:"baseline_score_stddev"`
	CurrentScoreStdDev        float64            `json:"current_score_stddev"`
	ScoreStdDevDelta          float64            `json:"score_stddev_delta"`
	BaselineSuccessRate       float64            `json:"baseline_success_rate"`
	CurrentSuccessRate        float64            `json:"current_success_rate"`
	BaselineStatusCorrectRate float64            `json:"baseline_status_correct_rate"`
	CurrentStatusCorrectRate  float64            `json:"current_status_correct_rate"`
	StatusCorrectRateDelta    float64            `json:"status_correct_rate_delta"`
	BaselineFalsePositives    float64            `json:"baseline_false_positives"`
	CurrentFalsePositives     float64            `json:"current_false_positives"`
	FalsePositivesDelta       float64            `json:"false_positives_delta"`
	BaselineFalseNegatives    float64            `json:"baseline_false_negatives"`
	CurrentFalseNegatives     float64            `json:"current_false_negatives"`
	FalseNegativesDelta       float64            `json:"false_negatives_delta"`
	BaselineEvidenceUseRate   float64            `json:"baseline_evidence_use_rate"`
	CurrentEvidenceUseRate    float64            `json:"current_evidence_use_rate"`
	EvidenceUseRateDelta      float64            `json:"evidence_use_rate_delta"`
	BaselineReviewRequired    int                `json:"baseline_review_required"`
	CurrentReviewRequired     int                `json:"current_review_required"`
	ReviewRequiredDelta       int                `json:"review_required_delta"`
	BaselineAverageDurationMS float64            `json:"baseline_average_duration_ms"`
	CurrentAverageDurationMS  float64            `json:"current_average_duration_ms"`
	DurationDeltaMS           float64            `json:"duration_delta_ms"`
	BaselineAverageCost       map[string]float64 `json:"baseline_average_cost"`
	CurrentAverageCost        map[string]float64 `json:"current_average_cost"`
	CostChanges               map[string]float64 `json:"cost_changes"`
}

type BacktestCaseSummary struct {
	Name                  string                  `json:"name"`
	Runs                  int                     `json:"runs"`
	ScoredRuns            int                     `json:"scored_runs"`
	Successes             int                     `json:"successes"`
	SuccessRate           float64                 `json:"success_rate"`
	BestScore             float64                 `json:"best_score"`
	WorstScore            float64                 `json:"worst_score"`
	MeanScore             float64                 `json:"mean_score"`
	ScoreStdDev           float64                 `json:"score_stddev"`
	ScoreRange            float64                 `json:"score_range"`
	StatusCorrectRate     float64                 `json:"status_correct_rate"`
	TargetHitRate         float64                 `json:"target_hit_rate"`
	FalsePositives        int                     `json:"false_positives"`
	FalseNegatives        int                     `json:"false_negatives"`
	AverageFalsePositives float64                 `json:"average_false_positives"`
	AverageFalseNegatives float64                 `json:"average_false_negatives"`
	EvidenceUseRate       float64                 `json:"evidence_use_rate"`
	TotalDurationMS       int64                   `json:"total_duration_ms"`
	AverageDurationMS     float64                 `json:"average_duration_ms"`
	TotalCost             map[string]float64      `json:"total_cost"`
	TotalTokens           int64                   `json:"total_tokens"`
	UnmeteredRuns         int                     `json:"unmetered_runs"`
	ReviewRequired        int                     `json:"review_required"`
	Advisor               *BacktestAdvisorSummary `json:"advisor,omitempty"`
}

type BacktestReport struct {
	ReportID          string                  `json:"report_id,omitempty"`
	EvaluatedAt       string                  `json:"evaluated_at,omitempty"`
	Agent             string                  `json:"agent"`
	Mode              string                  `json:"mode"`
	QualityEligible   bool                    `json:"quality_eligible"`
	ModelOutputs      string                  `json:"model_outputs,omitempty"`
	Adapter           string                  `json:"adapter,omitempty"`
	DatasetHash       string                  `json:"dataset_hash"`
	SourceRunIDs      []string                `json:"source_run_ids,omitempty"`
	ScorerVersion     string                  `json:"scorer_version"`
	GitCommit         string                  `json:"git_commit"`
	ConfigHash        string                  `json:"config_hash"`
	Versions          BacktestVersions        `json:"versions"`
	Budget            *float64                `json:"budget"`
	BudgetCurrency    string                  `json:"budget_currency"`
	BudgetTokens      int64                   `json:"budget_tokens,omitempty"`
	BudgetEnforcement string                  `json:"budget_enforcement,omitempty"`
	MaxRuns           int                     `json:"max_runs"`
	RunsPerCase       int                     `json:"runs_per_case"`
	Environment       map[string]any          `json:"environment"`
	Runtime           map[string]any          `json:"runtime"`
	TotalCases        int                     `json:"total_cases"`
	ScoredRuns        int                     `json:"scored_runs"`
	MeanScore         float64                 `json:"mean_score"`
	BestScore         float64                 `json:"best_score"`
	WorstScore        float64                 `json:"worst_score"`
	ReviewRequired    int                     `json:"review_required"`
	Passed            int                     `json:"passed"`
	Failed            int                     `json:"failed"`
	NotRun            int                     `json:"not_run"`
	Partial           int                     `json:"partial"`
	BudgetExceeded    int                     `json:"budget_exceeded"`
	Total             int                     `json:"total"`
	TotalDurationMS   int64                   `json:"total_duration_ms"`
	TotalCost         map[string]float64      `json:"total_cost"`
	TotalTokens       int64                   `json:"total_tokens"`
	UnmeteredRuns     int                     `json:"unmetered_runs"`
	Advisor           *BacktestAdvisorSummary `json:"advisor,omitempty"`
	Aborted           bool                    `json:"aborted"`
	AbortReason       string                  `json:"abort_reason,omitempty"`
	Cases             []BacktestCaseResult    `json:"cases"`
	CaseSummaries     []BacktestCaseSummary   `json:"case_summaries"`
	Compare           *BacktestCompare        `json:"compare,omitempty"`
}

type BacktestOptions struct {
	CasesDir         string
	Baseline         string
	ModelOutputs     string
	FixtureMode      bool
	AdvisorRequested bool
	Runner           string
	RunnerArgs       []string
	SkillFile        string
	TimeoutSeconds   float64
	Budget           *float64
	BudgetTokens     int64
	MaxRuns          int
	Repeats          int
	Grader           string
	GraderArgs       []string
}

func RecordBacktestCase(report *BacktestReport, item BacktestCaseResult) {
	report.Total++
	if report.TotalCost == nil {
		report.TotalCost = map[string]float64{}
	}
	outcome := item.Outcome
	if outcome == "" {
		if item.Passed {
			outcome = "PASS"
		} else {
			outcome = "FAILED"
		}
	}
	switch outcome {
	case "PASS":
		report.Passed++
	case "NOT_RUN":
		report.NotRun++
	case "PARTIAL":
		report.Partial++
	case "BUDGET_EXCEEDED":
		report.BudgetExceeded++
	default:
		report.Failed++
	}
	report.TotalDurationMS += item.DurationMS
	if item.Cost != nil {
		currency := item.Cost.Currency
		if currency == "" {
			currency = "UNKNOWN"
		}
		if item.Cost.CostKnown() {
			report.TotalCost[currency] += item.Cost.Amount
		} else {
			report.UnmeteredRuns++
		}
		if item.Cost.Usage != nil {
			report.TotalTokens += item.Cost.Usage.TotalTokens
		}
	}
	if item.ReviewRequired {
		report.ReviewRequired++
	}
	report.Cases = append(report.Cases, item)
}

func FinalizeBacktestReport(report *BacktestReport) {
	report.CaseSummaries = []BacktestCaseSummary{}
	report.TotalCases = len(report.CaseSummaries)
	report.ScoredRuns = 0
	report.MeanScore = 0
	report.BestScore = 0
	report.WorstScore = 0
	report.ReviewRequired = 0
	report.TotalTokens = 0
	report.UnmeteredRuns = 0
	report.Advisor = nil

	order := []string{}
	cases := map[string][]BacktestCaseResult{}
	for _, item := range report.Cases {
		if _, exists := cases[item.Name]; !exists {
			order = append(order, item.Name)
		}
		cases[item.Name] = append(cases[item.Name], item)
	}
	sort.Strings(order)
	allScores := []float64{}
	for _, name := range order {
		items := cases[name]
		summary := BacktestCaseSummary{
			Name: name, Runs: len(items), TotalCost: map[string]float64{},
			BestScore: 0, WorstScore: 0,
		}
		scores := []float64{}
		statusCorrect, targetApplicable, targetHit := 0, 0, 0
		evidenceMatched, evidenceExpected := 0, 0
		for _, item := range items {
			if item.Passed {
				summary.Successes++
			}
			summary.TotalDurationMS += item.DurationMS
			if item.Cost != nil {
				currency := item.Cost.Currency
				if currency == "" {
					currency = "UNKNOWN"
				}
				if item.Cost.CostKnown() {
					summary.TotalCost[currency] += item.Cost.Amount
				} else {
					summary.UnmeteredRuns++
				}
				if item.Cost.Usage != nil {
					summary.TotalTokens += item.Cost.Usage.TotalTokens
				}
			}
			if item.ReviewRequired {
				summary.ReviewRequired++
			}
			if item.Score == nil {
				continue
			}
			score := item.Score.Level
			scores = append(scores, score)
			allScores = append(allScores, score)
			summary.ScoredRuns++
			summary.FalsePositives += item.FalsePositives
			summary.FalseNegatives += item.FalseNegatives
			if item.StatusCorrect {
				statusCorrect++
			}
			if item.TargetApplicable {
				targetApplicable++
				if item.TargetHit {
					targetHit++
				}
			}
			evidenceMatched += item.EvidenceUsed
			evidenceExpected += item.EvidenceExpected
		}
		if summary.Runs > 0 {
			summary.SuccessRate = float64(summary.Successes) / float64(summary.Runs)
			summary.AverageDurationMS = float64(summary.TotalDurationMS) / float64(summary.Runs)
		}
		if len(scores) > 0 {
			summary.BestScore, summary.WorstScore = scores[0], scores[0]
			total := 0.0
			for _, score := range scores {
				if score > summary.BestScore {
					summary.BestScore = score
				}
				if score < summary.WorstScore {
					summary.WorstScore = score
				}
				total += score
			}
			summary.MeanScore = total / float64(len(scores))
			summary.ScoreRange = summary.BestScore - summary.WorstScore
			variance := 0.0
			for _, score := range scores {
				delta := score - summary.MeanScore
				variance += delta * delta
			}
			summary.ScoreStdDev = math.Sqrt(variance / float64(len(scores)))
			summary.StatusCorrectRate = float64(statusCorrect) / float64(len(scores))
			if targetApplicable > 0 {
				summary.TargetHitRate = float64(targetHit) / float64(targetApplicable)
			}
			summary.AverageFalsePositives = float64(summary.FalsePositives) / float64(len(scores))
			summary.AverageFalseNegatives = float64(summary.FalseNegatives) / float64(len(scores))
			if evidenceExpected > 0 {
				summary.EvidenceUseRate = float64(evidenceMatched) / float64(evidenceExpected)
			}
		}
		summary.Advisor = summarizeBacktestAdvisors(items)
		report.ReviewRequired += summary.ReviewRequired
		report.TotalTokens += summary.TotalTokens
		report.UnmeteredRuns += summary.UnmeteredRuns
		report.CaseSummaries = append(report.CaseSummaries, summary)
	}
	report.TotalCases = len(report.CaseSummaries)
	report.Advisor = summarizeBacktestAdvisors(report.Cases)
	report.ScoredRuns = len(allScores)
	if len(allScores) > 0 {
		report.BestScore, report.WorstScore = allScores[0], allScores[0]
		total := 0.0
		for _, score := range allScores {
			if score > report.BestScore {
				report.BestScore = score
			}
			if score < report.WorstScore {
				report.WorstScore = score
			}
			total += score
		}
		report.MeanScore = total / float64(len(allScores))
	}
}

func hashField(digest interface{ Write([]byte) (int, error) }, value []byte) {
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = digest.Write(length[:])
	_, _ = digest.Write(value)
}

// FindIrrelevantEvidenceRefs keeps model-cited refs that are outside the
// evidence explicitly attached to this run. Line suffixes do not change
// whether the underlying evidence file is relevant.
func FindIrrelevantEvidenceRefs(refs, relevant []string) []string {
	allowed := map[string]bool{}
	for _, ref := range relevant {
		allowed[evidenceRefKey(ref)] = true
	}
	seen := map[string]bool{}
	result := []string{}
	for _, ref := range refs {
		key := evidenceRefKey(ref)
		if key == "" || allowed[key] || seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, strings.TrimSpace(ref))
	}
	return result
}

func evidenceRefKey(ref string) string {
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

// DatasetHash hashes Case names, file modes and contents in a stable order.
func DatasetHash(root string) (string, error) {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return "", contracts.Errorf("无法计算数据集哈希：%v", err)
	}
	defer directory.Close()
	names := []string{}
	err = fs.WalkDir(directory.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == "." {
			return nil
		}
		if entry.IsDir() && filepath.ToSlash(path) == caseWorkDirName {
			return filepath.SkipDir
		}
		if !entry.IsDir() {
			names = append(names, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		return "", contracts.Errorf("无法计算数据集哈希：%v", err)
	}
	sort.Strings(names)
	digest := sha256.New()
	for _, name := range names {
		native := filepath.FromSlash(name)
		info, err := directory.Lstat(native)
		if err != nil {
			return "", contracts.Errorf("无法计算数据集哈希：%v", err)
		}
		hashField(digest, []byte(name))
		hashField(digest, []byte(info.Mode().String()))
		var body []byte
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(filepath.Join(root, native))
			if err != nil {
				return "", contracts.Errorf("无法计算数据集哈希：%v", err)
			}
			body = []byte(target)
		} else {
			if !info.Mode().IsRegular() {
				return "", contracts.Errorf("无法计算数据集哈希：不是普通文件 %s", name)
			}
			var truncated bool
			body, truncated, err = contracts.ReadRegularFileAtRoot(
				directory, native, MaxBacktestAssetBytes,
			)
			if err != nil {
				return "", contracts.Errorf("无法计算数据集哈希：%v", err)
			}
			if truncated {
				return "", contracts.Errorf("无法计算数据集哈希：文件超过大小上限 %s", name)
			}
		}
		hashField(digest, body)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func CaseSourceRunIDs(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return []string{}
	}
	found := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if entry.Name() == caseWorkDirName {
			continue
		}
		origin, err := contracts.ReadObject(filepath.Join(root, entry.Name(), "origin.json"))
		if err != nil {
			continue
		}
		if runID := strings.TrimSpace(contracts.String(origin, "run_id")); runID != "" {
			found[runID] = true
		}
	}
	result := make([]string, 0, len(found))
	for runID := range found {
		result = append(result, runID)
	}
	sort.Strings(result)
	return result
}

func BacktestEnvironment() map[string]any {
	return map[string]any{
		"os": runtime.GOOS, "arch": runtime.GOARCH,
		"go_version": runtime.Version(),
	}
}

func AttachBacktestBaseline(report *BacktestReport, baselinePath string) error {
	absolute, err := filepath.Abs(baselinePath)
	if err != nil {
		return contracts.Errorf("无法定位基线回测报告：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(absolute), false)
	if err != nil {
		return contracts.Errorf("无法打开基线回测报告目录：%v", err)
	}
	defer directory.Close()
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, filepath.Base(absolute), MaxBacktestReportBytes,
	)
	if err != nil {
		return contracts.Errorf("无法读取基线回测报告：%v", err)
	}
	if truncated {
		return contracts.Errorf(
			"基线回测报告超过大小上限 %d 字节", MaxBacktestReportBytes,
		)
	}
	var baseline BacktestReport
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if err := json.Unmarshal(data, &baseline); err != nil {
		return contracts.Errorf("无法解析基线回测报告：%v", err)
	}
	previous := backtestCaseSummaries(&baseline)
	current := backtestCaseSummaries(report)
	result := &BacktestCompare{
		Baseline: baselinePath, Fixed: []string{}, Regressed: []string{}, Added: []string{}, Removed: []string{},
		ScoreChanges: []BacktestScoreChange{}, AdvisorChanges: []BacktestAdvisorChange{},
	}
	for name, item := range current {
		was, exists := previous[name]
		var scoreChange *BacktestScoreChange
		switch {
		case !exists:
			result.Added = append(result.Added, name)
		case was.SuccessRate < 1 && item.SuccessRate == 1:
			result.Fixed = append(result.Fixed, name)
		case was.SuccessRate == 1 && item.SuccessRate < 1:
			result.Regressed = append(result.Regressed, name)
		}
		if exists && was.ScoredRuns > 0 && item.ScoredRuns > 0 {
			change := backtestScoreChange(name, was, item)
			result.ScoreChanges = append(result.ScoreChanges, change)
			scoreChange = &change
		}
		if exists && (was.Advisor != nil || item.Advisor != nil) {
			issues := advisorComparisonIssues(
				baseline, *report, name, was.Advisor, item.Advisor, was.ScoredRuns > 0 && item.ScoredRuns > 0,
			)
			delta := BacktestAdvisorDelta{}
			if was.Advisor != nil && item.Advisor != nil {
				delta = backtestAdvisorDelta(*was.Advisor, *item.Advisor)
			}
			change := BacktestAdvisorChange{
				Name: name, Baseline: was.Advisor, Current: item.Advisor,
				Delta: delta, Comparable: len(issues) == 0, Issues: issues,
			}
			if change.Comparable {
				change.QualityChange = scoreChange
			}
			result.AdvisorChanges = append(result.AdvisorChanges, change)
		}
	}
	for name := range previous {
		if _, exists := current[name]; !exists {
			result.Removed = append(result.Removed, name)
		}
	}
	sort.Strings(result.Fixed)
	sort.Strings(result.Regressed)
	sort.Strings(result.Added)
	sort.Strings(result.Removed)
	sort.Slice(result.ScoreChanges, func(i, j int) bool {
		return result.ScoreChanges[i].Name < result.ScoreChanges[j].Name
	})
	sort.Slice(result.AdvisorChanges, func(i, j int) bool {
		return result.AdvisorChanges[i].Name < result.AdvisorChanges[j].Name
	})
	report.Compare = result
	return nil
}

func backtestScoreChange(name string, baseline, current BacktestCaseSummary) BacktestScoreChange {
	change := BacktestScoreChange{
		Name:                      name,
		BaselineRuns:              baseline.Runs,
		CurrentRuns:               current.Runs,
		BaselineScoredRuns:        baseline.ScoredRuns,
		CurrentScoredRuns:         current.ScoredRuns,
		BaselineScore:             baseline.MeanScore,
		CurrentScore:              current.MeanScore,
		Delta:                     current.MeanScore - baseline.MeanScore,
		BaselineScoreStdDev:       baseline.ScoreStdDev,
		CurrentScoreStdDev:        current.ScoreStdDev,
		ScoreStdDevDelta:          current.ScoreStdDev - baseline.ScoreStdDev,
		BaselineSuccessRate:       baseline.SuccessRate,
		CurrentSuccessRate:        current.SuccessRate,
		BaselineStatusCorrectRate: baseline.StatusCorrectRate,
		CurrentStatusCorrectRate:  current.StatusCorrectRate,
		StatusCorrectRateDelta:    current.StatusCorrectRate - baseline.StatusCorrectRate,
		BaselineFalsePositives:    baseline.AverageFalsePositives,
		CurrentFalsePositives:     current.AverageFalsePositives,
		FalsePositivesDelta:       current.AverageFalsePositives - baseline.AverageFalsePositives,
		BaselineFalseNegatives:    baseline.AverageFalseNegatives,
		CurrentFalseNegatives:     current.AverageFalseNegatives,
		FalseNegativesDelta:       current.AverageFalseNegatives - baseline.AverageFalseNegatives,
		BaselineEvidenceUseRate:   baseline.EvidenceUseRate,
		CurrentEvidenceUseRate:    current.EvidenceUseRate,
		EvidenceUseRateDelta:      current.EvidenceUseRate - baseline.EvidenceUseRate,
		BaselineReviewRequired:    baseline.ReviewRequired,
		CurrentReviewRequired:     current.ReviewRequired,
		ReviewRequiredDelta:       current.ReviewRequired - baseline.ReviewRequired,
		BaselineAverageDurationMS: baseline.AverageDurationMS,
		CurrentAverageDurationMS:  current.AverageDurationMS,
		DurationDeltaMS:           current.AverageDurationMS - baseline.AverageDurationMS,
		BaselineAverageCost:       averageCaseCost(baseline),
		CurrentAverageCost:        averageCaseCost(current),
		CostChanges:               costDifference(averageCaseCost(current), averageCaseCost(baseline)),
	}
	if baseline.UnmeteredRuns > 0 || current.UnmeteredRuns > 0 {
		change.BaselineAverageCost = map[string]float64{}
		change.CurrentAverageCost = map[string]float64{}
		change.CostChanges = map[string]float64{}
	}
	return change
}

func averageCaseCost(summary BacktestCaseSummary) map[string]float64 {
	result := map[string]float64{}
	if summary.Runs <= 0 {
		return result
	}
	for currency, amount := range summary.TotalCost {
		result[currency] = amount / float64(summary.Runs)
	}
	return result
}

func costDifference(current, baseline map[string]float64) map[string]float64 {
	result := map[string]float64{}
	for currency, amount := range current {
		result[currency] = amount - baseline[currency]
	}
	for currency, amount := range baseline {
		if _, exists := result[currency]; !exists {
			result[currency] = -amount
		}
	}
	return result
}

func backtestCaseSummaries(report *BacktestReport) map[string]BacktestCaseSummary {
	caseItems := map[string][]BacktestCaseResult{}
	for _, item := range report.Cases {
		caseItems[item.Name] = append(caseItems[item.Name], item)
	}
	if len(report.CaseSummaries) > 0 {
		result := map[string]BacktestCaseSummary{}
		for _, item := range report.CaseSummaries {
			item.Advisor = normalizeBacktestAdvisorSummary(item.Advisor)
			if item.Advisor == nil {
				item.Advisor = summarizeBacktestAdvisors(caseItems[item.Name])
			}
			result[item.Name] = item
		}
		return result
	}
	result := map[string]BacktestCaseSummary{}
	for _, item := range report.Cases {
		summary := result[item.Name]
		if summary.TotalCost == nil {
			summary.TotalCost = map[string]float64{}
		}
		summary.Name = item.Name
		summary.Runs++
		summary.TotalDurationMS += item.DurationMS
		if item.Cost != nil {
			currency := item.Cost.Currency
			if currency == "" {
				currency = "UNKNOWN"
			}
			if item.Cost.CostKnown() {
				summary.TotalCost[currency] += item.Cost.Amount
			} else {
				summary.UnmeteredRuns++
			}
			if item.Cost.Usage != nil {
				summary.TotalTokens += item.Cost.Usage.TotalTokens
			}
		}
		if item.Passed {
			summary.Successes++
		}
		if item.Score != nil {
			summary.ScoredRuns++
			summary.MeanScore += item.Score.Level
		}
		result[item.Name] = summary
	}
	for name, summary := range result {
		if summary.Runs > 0 {
			summary.SuccessRate = float64(summary.Successes) / float64(summary.Runs)
			summary.AverageDurationMS = float64(summary.TotalDurationMS) / float64(summary.Runs)
		}
		if summary.ScoredRuns > 0 {
			summary.MeanScore /= float64(summary.ScoredRuns)
		}
		summary.Advisor = summarizeBacktestAdvisors(caseItems[name])
		result[name] = summary
	}
	return result
}
