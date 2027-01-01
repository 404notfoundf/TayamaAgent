package evaluation

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"tayamaagent.local/platform/contracts"
)

// BacktestCaseExecution contains the shared execution context passed to an agent-owned Case runner.
type BacktestCaseExecution struct {
	Name           string
	Run            int
	Directory      string
	Mode           string
	ModelOutputs   string
	Runner         string
	RunnerArgs     []string
	SkillFile      string
	SkillErr       error
	Grader         string
	GraderArgs     []string
	TimeoutSeconds float64
	BudgetUSD      *float64
	BudgetTokens   int64
}

// BacktestSuite supplies the agent-specific parts of a shared backtest run.
type BacktestSuite struct {
	Agent         string
	SkillName     string
	AdapterPrompt string
	GraderPrompt  string
	RunCase       func(BacktestCaseExecution) BacktestCaseResult
}

const budgetEnforcementPostCase = "post_case"

type backtestSettings struct {
	mode           string
	quality        bool
	repeats        int
	runner         string
	grader         string
	graderArgs     []string
	timeoutSeconds float64
}

// RunBacktestSuite applies the shared run, budget, version and reporting rules around an agent Case runner.
func RunBacktestSuite(options BacktestOptions, suite BacktestSuite) (BacktestReport, error) {
	if strings.TrimSpace(suite.Agent) == "" || suite.RunCase == nil {
		return BacktestReport{}, contracts.Errorf("回测套件缺少 Agent 或 Case 执行器")
	}
	settings, err := normalizeBacktestSettings(options)
	if err != nil {
		return BacktestReport{}, err
	}
	casesRoot, err := contracts.OpenDirectoryRoot(options.CasesDir, false)
	if err != nil {
		return BacktestReport{}, contracts.Errorf("无法读取 Case 目录：%v", err)
	}
	defer casesRoot.Close()
	entries, err := fs.ReadDir(casesRoot.FS(), ".")
	if err != nil {
		return BacktestReport{}, contracts.Errorf("无法读取 Case 目录：%v", err)
	}
	datasetHash, err := DatasetHash(options.CasesDir)
	if err != nil {
		return BacktestReport{}, err
	}
	skillFile, skillErr, runtimeMetadata, err := prepareBacktestRuntime(options, suite, settings)
	if err != nil {
		return BacktestReport{}, err
	}
	report := newBacktestReport(options, suite, settings, datasetHash, runtimeMetadata)
	abortedReason := ""
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if entry.Name() == caseWorkDirName {
			continue
		}
		directory := filepath.Join(options.CasesDir, entry.Name())
		if !caseContainsFile(directory, "case.yml") {
			continue
		}
		for repeat := 1; repeat <= settings.repeats; repeat++ {
			if abortedReason == "" && options.MaxRuns > 0 && report.Total >= options.MaxRuns {
				abortedReason = fmt.Sprintf("达到 max_runs=%d，其余运行未执行", options.MaxRuns)
			}
			if abortedReason != "" {
				report.Aborted = true
				report.AbortReason = abortedReason
				RecordBacktestCase(&report, BacktestCaseResult{
					Name: entry.Name(), Run: repeat, Mode: settings.mode,
					Outcome: AdapterOutcomeNotRun, Error: "未运行：" + abortedReason,
				})
				continue
			}
			item := suite.RunCase(BacktestCaseExecution{
				Name: entry.Name(), Run: repeat, Directory: directory,
				Mode: settings.mode, ModelOutputs: options.ModelOutputs,
				Runner: settings.runner, RunnerArgs: options.RunnerArgs,
				SkillFile: skillFile, SkillErr: skillErr,
				Grader: settings.grader, GraderArgs: settings.graderArgs,
				TimeoutSeconds: settings.timeoutSeconds,
				BudgetUSD:      options.Budget, BudgetTokens: options.BudgetTokens,
			})
			applyBacktestBudget(
				&report, &item, options.Budget, options.BudgetTokens,
				settings.mode, &abortedReason,
			)
			RecordBacktestCase(&report, item)
		}
	}
	if report.Total == 0 {
		return report, contracts.Errorf("Case 目录中没有 case.yml")
	}
	FinalizeBacktestReport(&report)
	if options.Baseline != "" {
		if err := AttachBacktestBaseline(&report, options.Baseline); err != nil {
			return report, err
		}
	}
	return report, nil
}

func caseContainsFile(directory, name string) bool {
	root, err := contracts.OpenDirectoryRoot(directory, false)
	if err != nil {
		return false
	}
	defer root.Close()
	file, info, err := contracts.InspectFileAtRoot(root, name)
	if file != nil {
		_ = file.Close()
	}
	return err == nil && file != nil && info.Mode().IsRegular()
}

func normalizeBacktestSettings(options BacktestOptions) (backtestSettings, error) {
	if options.FixtureMode && options.ModelOutputs != "" {
		return backtestSettings{}, contracts.Errorf("--fixture-mode 与 --model-outputs 不能同时使用")
	}
	if options.MaxRuns < 0 {
		return backtestSettings{}, contracts.Errorf("最大运行次数不能小于 0")
	}
	if options.Repeats < 0 {
		return backtestSettings{}, contracts.Errorf("重复次数不能小于 0")
	}
	if options.Budget != nil && *options.Budget < 0 {
		return backtestSettings{}, contracts.Errorf("预算不能小于 0")
	}
	if options.BudgetTokens < 0 {
		return backtestSettings{}, contracts.Errorf("Token 预算不能小于 0")
	}
	if options.TimeoutSeconds < 0 {
		return backtestSettings{}, contracts.Errorf("适配器超时时间不能小于 0")
	}
	timeout := options.TimeoutSeconds
	if timeout == 0 {
		timeout = 300
	}
	mode, quality := "real", true
	if options.FixtureMode {
		mode, quality = "fixture", false
	}
	if options.ModelOutputs != "" {
		mode, quality = "offline", false
	}
	repeats := options.Repeats
	if repeats == 0 {
		repeats = 1
		if mode == "real" {
			repeats = 3
		}
	}
	runner := strings.TrimSpace(options.Runner)
	if runner == "" {
		runner = strings.TrimSpace(os.Getenv("TAYAMA_AGENT_RUNNER"))
	}
	grader := strings.TrimSpace(options.Grader)
	if grader == "" {
		grader = strings.TrimSpace(os.Getenv("TAYAMA_GRADER_RUNNER"))
	}
	if grader == "" {
		grader = runner
	}
	graderArgs := options.GraderArgs
	if grader == runner && len(graderArgs) == 0 {
		graderArgs = options.RunnerArgs
	}
	return backtestSettings{
		mode: mode, quality: quality, repeats: repeats,
		runner: runner, grader: grader, graderArgs: graderArgs,
		timeoutSeconds: timeout,
	}, nil
}

func prepareBacktestRuntime(options BacktestOptions, suite BacktestSuite,
	settings backtestSettings) (skillFile string, skillErr error, runtimeMetadata map[string]any, setupErr error) {
	skillFile = options.SkillFile
	runtimeMetadata = contracts.RuntimeMetadata()
	if settings.mode != "real" || settings.runner == "" {
		return skillFile, nil, runtimeMetadata, nil
	}
	attachRequestedModels(runtimeMetadata)
	if strings.TrimSpace(suite.SkillName) == "" {
		return "", nil, nil, contracts.Errorf("真实回测缺少 Skill 名称")
	}
	skillFile, skillErr = ResolveSkillFile(skillFile, suite.SkillName)
	if skillErr == nil {
		digest, digestErr := contracts.FileSHA256(skillFile)
		if digestErr != nil {
			skillErr = contracts.Errorf("无法计算 Skill 哈希：%v", digestErr)
		} else {
			runtimeMetadata["skill_hash"] = digest
		}
	}
	return skillFile, skillErr, runtimeMetadata, nil
}

func attachRequestedModels(runtimeMetadata map[string]any) {
	for _, item := range []struct {
		environment string
		key         string
	}{
		{environment: agentModelEnvironment, key: "requested_model"},
		{environment: advisorModelEnvironment, key: "requested_advisor_model"},
	} {
		value := strings.TrimSpace(os.Getenv(item.environment))
		if value == "" {
			continue
		}
		runtimeMetadata[item.key] = value
		runtimeMetadata[item.key+"_sha256"] = ContentVersion(value)
	}
}

func newBacktestReport(options BacktestOptions, suite BacktestSuite, settings backtestSettings,
	datasetHash string, runtimeMetadata map[string]any) BacktestReport {
	report := BacktestReport{
		EvaluatedAt: contracts.NowISO(),
		Agent:       suite.Agent, Mode: settings.mode, QualityEligible: settings.quality,
		ModelOutputs: options.ModelOutputs, Adapter: RunnerName(settings.runner),
		Budget: options.Budget, BudgetCurrency: "USD", BudgetTokens: options.BudgetTokens,
		MaxRuns:     options.MaxRuns,
		RunsPerCase: settings.repeats,
		TotalCost:   map[string]float64{}, Cases: []BacktestCaseResult{},
		DatasetHash: datasetHash, SourceRunIDs: CaseSourceRunIDs(options.CasesDir),
		ScorerVersion: BacktestScorerVersion,
		Environment:   BacktestEnvironment(), Runtime: runtimeMetadata,
	}
	if settings.mode == "real" && (options.Budget != nil || options.BudgetTokens > 0) {
		report.BudgetEnforcement = budgetEnforcementPostCase
	}
	report.Environment["backtest_mode"] = settings.mode
	report.Environment["timeout_seconds"] = settings.timeoutSeconds
	if settings.runner != "" {
		report.Environment["adapter"] = RunnerName(settings.runner)
	}
	if settings.grader != "" {
		report.Environment["grader"] = RunnerName(settings.grader)
	}
	if options.AdvisorRequested {
		report.Environment["advisor_requested"] = true
	}
	AttachBacktestVersions(
		&report, suite.AdapterPrompt, suite.GraderPrompt,
		options.RunnerArgs, settings.graderArgs,
	)
	return report
}

func applyBacktestBudget(
	report *BacktestReport,
	item *BacktestCaseResult,
	budget *float64,
	budgetTokens int64,
	mode string,
	abortedReason *string,
) {
	if item.Outcome == "BUDGET_EXCEEDED" {
		report.Aborted = true
		report.AbortReason = item.Error
		*abortedReason = item.Error
		return
	}
	if item.Outcome == AdapterOutcomeNotRun {
		return
	}
	if mode == "real" && item.CaseBudgetUSD != nil &&
		(item.Cost == nil ||
			(!item.Cost.CostKnown() &&
				!ExemptCaseUSDBudgetForTrustedRunner(item.Cost, budget, budgetTokens))) {
		reason := "Case 模型成本未计量，无法验证美元预算"
		if item.Error != "" && !strings.Contains(item.Error, reason) {
			reason = appendBacktestReason(item.Error, reason)
		}
		item.Outcome = AdapterOutcomePartial
		item.Passed = false
		item.Score = nil
		item.ReviewRequired = true
		if !containsBacktestReason(item.ReviewReasons, reason) {
			item.ReviewReasons = append(item.ReviewReasons, reason)
		}
		item.Error = reason
		*abortedReason = reason
		report.Aborted = true
		report.AbortReason = reason
		return
	}
	if mode != "real" || (budget == nil && budgetTokens <= 0) {
		return
	}
	if budgetTokens > 0 {
		if item.Cost == nil || item.Cost.Usage == nil {
			reason := "模型 Token 遥测缺失，无法验证 Token 预算"
			item.Outcome = AdapterOutcomePartial
			item.Passed = false
			item.Score = nil
			item.ReviewRequired = true
			item.ReviewReasons = append(item.ReviewReasons, reason)
			item.Error = appendBacktestReason(item.Error, reason)
			*abortedReason = item.Error
			report.Aborted = true
			report.AbortReason = item.Error
			return
		}
		totalTokens := report.TotalTokens + item.Cost.Usage.TotalTokens
		if totalTokens > budgetTokens {
			reason := fmt.Sprintf(
				"累计 Token %d 超过预算 %d", totalTokens, budgetTokens,
			)
			item.Outcome = "BUDGET_EXCEEDED"
			item.Passed = false
			item.Score = nil
			item.ReviewRequired = false
			item.ReviewReasons = nil
			item.Error = appendBacktestReason(item.Error, reason)
			*abortedReason = item.Error
			report.Aborted = true
			report.AbortReason = item.Error
			return
		}
	}
	if budget == nil {
		return
	}
	if item.Cost == nil {
		reason := "模型成本缺失，无法验证美元预算"
		item.Outcome = AdapterOutcomePartial
		item.Passed = false
		item.Score = nil
		item.ReviewRequired = true
		item.ReviewReasons = append(item.ReviewReasons, reason)
		item.Error = appendBacktestReason(item.Error, reason)
		*abortedReason = item.Error
		report.Aborted = true
		report.AbortReason = item.Error
		return
	}
	if !item.Cost.CostKnown() {
		reason := "模型成本未计量，无法验证美元预算"
		item.Outcome = AdapterOutcomePartial
		item.Passed = false
		item.Score = nil
		item.ReviewRequired = true
		item.ReviewReasons = append(item.ReviewReasons, reason)
		item.Error = appendBacktestReason(item.Error, reason)
		*abortedReason = item.Error
		report.Aborted = true
		report.AbortReason = item.Error
		return
	}
	if !strings.EqualFold(item.Cost.Currency, "USD") {
		reason := "预算只支持 USD，适配器返回 " + item.Cost.Currency
		item.Outcome = AdapterOutcomePartial
		item.Passed = false
		item.Score = nil
		item.ReviewRequired = false
		item.ReviewReasons = nil
		item.Error = appendBacktestReason(item.Error, reason)
		*abortedReason = item.Error
		report.Aborted = true
		report.AbortReason = item.Error
		return
	}
	total := report.TotalCost["USD"] + item.Cost.Amount
	if total <= *budget {
		return
	}
	item.Outcome = "BUDGET_EXCEEDED"
	item.Passed = false
	item.Score = nil
	item.ReviewRequired = false
	item.ReviewReasons = nil
	item.Error = appendBacktestReason(item.Error, fmt.Sprintf(
		"累计成本 %.6f USD 超过预算 %.6f USD", total, *budget))
	*abortedReason = item.Error
	report.Aborted = true
	report.AbortReason = item.Error
}

func appendBacktestReason(current, next string) string {
	if current == "" {
		return next
	}
	return current + "；" + next
}

func containsBacktestReason(values []string, needle string) bool {
	for _, value := range values {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}
