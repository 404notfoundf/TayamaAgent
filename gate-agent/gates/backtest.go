package gate

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

type gateCaseConfig struct {
	evaluation.BacktestCaseMetadata `yaml:",inline"`
	Source                          string `yaml:"source"`
	Expect                          struct {
		Status   string                `yaml:"status"`
		Findings []gateExpectedFinding `yaml:"findings"`
	} `yaml:"expect"`
	Rubric evaluation.BacktestRubric `yaml:"rubric"`
}

type gateExpectedFinding struct {
	Severity       string     `yaml:"severity"`
	File           string     `yaml:"file"`
	Contains       []string   `yaml:"contains"`
	ContainsGroups [][]string `yaml:"contains_groups"`
}

var caseNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

var gateCaseCategories = map[string]bool{
	"clean-increment":        true,
	"high-semantic-error":    true,
	"tool-failure":           true,
	"historical-issue":       true,
	"model-false-positive":   true,
	"evidence_missing":       true,
	"tool_failure":           true,
	"rule_error":             true,
	"model_evidence_unused":  true,
	"model_conclusion_wrong": true,
}

func Backtest(casesDir, baseline, modelOutputs string) (evaluation.BacktestReport, error) {
	return BacktestWithOptions(evaluation.BacktestOptions{
		CasesDir: casesDir, Baseline: baseline, ModelOutputs: modelOutputs,
	})
}

func BacktestFixture(casesDir, baseline string) (evaluation.BacktestReport, error) {
	return BacktestWithOptions(evaluation.BacktestOptions{
		CasesDir: casesDir, Baseline: baseline, FixtureMode: true,
	})
}

func BacktestWithOptions(options evaluation.BacktestOptions) (evaluation.BacktestReport, error) {
	return evaluation.RunBacktestSuite(options, evaluation.BacktestSuite{
		Agent:         "gate",
		SkillName:     "gate-agent",
		AdapterPrompt: gateAdapterPrompt("", ""),
		GraderPrompt:  gateGraderPrompt(evaluation.BacktestRubric{}, nil),
		RunCase: func(execution evaluation.BacktestCaseExecution) evaluation.BacktestCaseResult {
			return runBacktestCase(
				execution.Name, execution.Run, execution.Directory, execution.Mode,
				execution.ModelOutputs, execution.Runner, execution.RunnerArgs,
				execution.SkillFile, execution.SkillErr, execution.Grader,
				execution.GraderArgs, execution.TimeoutSeconds, options.AdvisorRequested,
				execution.BudgetUSD, execution.BudgetTokens,
			)
		},
	})
}

func appendReason(current, next string) string {
	if current == "" {
		return next
	}
	return current + "；" + next
}

func runBacktestCase(name string, runNumber int, directory, mode, modelOutputs, runner string,
	runnerArgs []string, skillFile string, skillErr error, grader string, graderArgs []string,
	timeout float64, advisorRequested bool, suiteBudgetUSD *float64,
	suiteBudgetTokens int64) evaluation.BacktestCaseResult {
	result := evaluation.BacktestCaseResult{
		Name: name, Run: runNumber, Mode: mode, Adapter: evaluation.RunnerName(runner),
		GraderAdapter: evaluation.RunnerName(grader),
	}
	fail := func(outcome, message string) evaluation.BacktestCaseResult {
		result.Passed = false
		result.Outcome, result.Error = outcome, message
		return result
	}
	if err := contracts.VerifyIntegrityManifest(directory); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, "Case 完整性校验失败："+err.Error())
	}
	caseRoot, err := contracts.OpenDirectoryRoot(directory, false)
	if err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, "Case 目录无效："+err.Error())
	}
	defer caseRoot.Close()
	data, err := evaluation.ReadBacktestMetadataAtRoot(caseRoot, "case.yml")
	if err != nil {
		return fail(evaluation.AdapterOutcomePartial, err.Error())
	}
	var config gateCaseConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fail(evaluation.AdapterOutcomePartial, err.Error())
	}
	if err := evaluation.ValidateBacktestCaseMetadata(config.BacktestCaseMetadata, gateCaseCategories); err != nil {
		return fail(evaluation.AdapterOutcomePartial, err.Error())
	}
	if config.Provenance == evaluation.CaseProvenanceReal {
		origin, readErr := evaluation.ReadBacktestMetadataAtRoot(caseRoot, "origin.json")
		if readErr != nil {
			return fail(evaluation.AdapterOutcomePartial, "真实 Case 缺少有效的 origin.json："+readErr.Error())
		}
		if _, decodeErr := contracts.DecodeStrictObject(origin); decodeErr != nil {
			return fail(evaluation.AdapterOutcomePartial, "真实 Case 缺少有效的 origin.json："+decodeErr.Error())
		}
	}
	result.ExpectedStatus = config.Expect.Status
	if config.Expect.Status == "" || config.Expect.Status == "TODO" ||
		!contracts.ValidRunStatus(config.Expect.Status) {
		return fail(evaluation.AdapterOutcomePartial, "期望状态无效或尚未补全")
	}
	for _, expected := range config.Expect.Findings {
		if err := validateGateExpectedFinding(expected); err != nil {
			return fail(evaluation.AdapterOutcomePartial, err.Error())
		}
	}
	if err := evaluation.ValidateBacktestRubric(config.Rubric); err != nil {
		return fail(evaluation.AdapterOutcomePartial, err.Error())
	}
	tempLease, err := agentruntime.CreateCacheDirectory("backtest-case", "gate-")
	if err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	defer tempLease.Close()
	repo := filepath.Join(tempLease.Path, "repo")
	if err := copyCaseDir(filepath.Join(directory, "base"), repo); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	registry := filepath.Join(repo, "gates", "registry.yml")
	body, truncated, err := contracts.ReadRegularFile(registry, maxRegistryBytes)
	if err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	if truncated {
		return fail(
			evaluation.AdapterOutcomeNotRun,
			fmt.Sprintf("注册表超过 %d 字节大小上限", maxRegistryBytes),
		)
	}
	body = []byte(strings.ReplaceAll(string(body), "{python}", pythonPath()))
	if err := os.WriteFile(registry, body, 0o644); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	if err := initCaseRepo(repo); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	if err := copyCaseDir(filepath.Join(directory, "change"), repo); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	if err := applyCaseChanges(repo, caseRoot); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	first, err := admission(repo, "", "", "", advisorRequested, false)
	if err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	record, openErr := agentruntime.OpenRun(repo, contracts.String(first, "run_id"))
	if openErr != nil {
		return fail(evaluation.AdapterOutcomeNotRun, openErr.Error())
	}
	requestPath := filepath.Join(record.Evidence, "review-request.json")
	_, requestErr := os.Stat(requestPath)
	if requestErr != nil && !os.IsNotExist(requestErr) {
		return fail(evaluation.AdapterOutcomeNotRun, "无法检查待提交审查："+requestErr.Error())
	}
	pendingReview := requestErr == nil
	request := map[string]any{}
	if pendingReview {
		request, err = contracts.ReadObject(requestPath)
		if err != nil {
			return fail(evaluation.AdapterOutcomeNotRun, err.Error())
		}
	}
	final := first
	if pendingReview {
		var review map[string]any
		if mode == "real" {
			execution, adapterErr := runGateAdapter(repo, record, runner, runnerArgs, skillFile, skillErr, timeout)
			if adapterErr != nil {
				if traceErr := record.Trace("model_adapter", evaluation.AdapterOutcomeNotRun, agentruntime.TraceOptions{
					Tool: runner, Detail: adapterErr.Error(),
				}); traceErr != nil {
					return fail(evaluation.AdapterOutcomeNotRun, traceErr.Error())
				}
				return fail(evaluation.AdapterOutcomeNotRun, adapterErr.Error())
			}
			result.Outcome = execution.Outcome
			result.Adapter = evaluation.RunnerName(runner)
			result.EvidenceRefs = execution.Response.EvidenceRefs
			result.AgentDurationMS = execution.DurationMS
			result.DurationMS = execution.DurationMS
			if execution.Response.Model.Provider != "" || execution.Response.Model.Name != "" ||
				execution.Response.Model.Version != "" {
				model := execution.Response.Model
				result.Model = &model
			}
			if execution.Response.Cost.Currency != "" || execution.Response.Cost.Amount != 0 {
				cost := execution.Response.Cost
				result.Cost = &cost
			}
			outputRef := ""
			if evaluation.AdapterOutputExists(record.Evidence) {
				outputRef = evaluation.AdapterArtifactRef("response.json")
			}
			if execution.Outcome != evaluation.AdapterOutcomePass {
				if traceErr := record.Trace("model_adapter", execution.Outcome, agentruntime.TraceOptions{
					Tool: runner, InputRef: evaluation.AdapterArtifactRef("prompt.md"),
					OutputRef: outputRef, Detail: execution.Reason,
				}); traceErr != nil {
					return fail(evaluation.AdapterOutcomeNotRun, traceErr.Error())
				}
			}
			if execution.Outcome != evaluation.AdapterOutcomePass {
				return fail(execution.Outcome, execution.Reason)
			}
			for _, ref := range execution.Response.EvidenceRefs {
				if !record.HasEvidence(ref) {
					return fail(evaluation.AdapterOutcomeNotRun, "适配器引用了不存在的证据："+ref)
				}
			}
			review = execution.Response.Conclusion
			review["model"] = evaluation.AdapterModelMap(execution.Response.Model)
			review["cost"] = evaluation.AdapterCostMap(execution.Response.Cost)
		} else {
			if mode == "offline" {
				review, err = readBacktestObject(filepath.Join(modelOutputs, name), "review.json")
			} else {
				review, err = evaluation.ReadBacktestObjectAtRoot(caseRoot, "review.json")
			}
			if err != nil {
				return fail(evaluation.AdapterOutcomePartial, err.Error())
			}
		}
		advisorCalls := stripAdvisorHarnessCalls(review["harness_calls"])
		if mode == "real" {
			advisorCall, advisorExecution, advisorErr := runGateAdvisor(
				repo, record, runner, runnerArgs, timeout,
				gateAdvisorPolicyFromRequest(request), copyAdvisorPrimary(review),
			)
			if advisorErr != nil {
				return fail(evaluation.AdapterOutcomeNotRun, "独立 Advisor 执行失败："+advisorErr.Error())
			}
			if advisorCall != nil {
				advisorCalls = append(advisorCalls, advisorCall)
				result.AdvisorDurationMS = advisorExecution.DurationMS
			}
			if advisorExecution.Response.Cost.Currency != "" ||
				advisorExecution.Response.Cost.Amount != 0 ||
				advisorExecution.Response.Cost.Source != "" ||
				advisorExecution.Response.Cost.Usage != nil {
				if result.Cost == nil {
					cost := advisorExecution.Response.Cost
					result.Cost = &cost
				} else {
					combined, combineErr := evaluation.CombineAdapterCosts(
						*result.Cost, advisorExecution.Response.Cost,
					)
					if combineErr != nil {
						return fail(evaluation.AdapterOutcomePartial, combineErr.Error())
					}
					result.Cost = &combined
				}
			}
			if result.Cost != nil {
				review["cost"] = evaluation.AdapterCostMap(*result.Cost)
			}
		}
		review["harness_calls"] = advisorCalls
		if mode == "real" {
			final, err = SubmitReview(contracts.String(first, "run_id"), review, repo)
		} else {
			final, err = submitReview(
				contracts.String(first, "run_id"), review, repo, false,
			)
		}
		if err != nil {
			if contracts.IsIntegrityError(err) {
				return fail(evaluation.AdapterOutcomeNotRun, err.Error())
			}
			return fail(evaluation.AdapterOutcomePartial, err.Error())
		}
	}
	result.Advisor = evaluation.ParseBacktestAdvisorResult(
		final["advisor"], final["harness_calls"],
	)
	if result.Outcome == evaluation.AdapterOutcomePass &&
		contracts.String(final, "status") == "PARTIAL" {
		result.Outcome = evaluation.AdapterOutcomePartial
	}
	result.ActualStatus = contracts.String(final, "status")
	result.StatusCorrect = result.ActualStatus == config.Expect.Status
	if !result.StatusCorrect {
		result.Missing = append(result.Missing, "状态="+result.ActualStatus)
	}
	quality, _ := contracts.Object(final["review_quality"])
	result.MissedExistingHigh = append(
		result.MissedExistingHigh, contracts.StringSlice(quality["missed_existing_high"])...)
	result.SemanticReview = contracts.Bool(quality, "semantic_review_required")
	result.SemanticReasons = append(
		result.SemanticReasons, contracts.StringSlice(quality["semantic_review_reasons"])...)
	if len(result.MissedExistingHigh) > 0 {
		result.ReviewRequired = true
		result.ReviewReasons = append(result.ReviewReasons,
			"模型遗漏了系统已有的 HIGH")
		result.Missing = append(result.Missing,
			fmt.Sprintf("遗漏已有 HIGH=%d", len(result.MissedExistingHigh)))
	}
	if pendingReview {
		result.IrrelevantRefs = evaluation.FindIrrelevantEvidenceRefs(
			result.EvidenceRefs, contracts.StringSlice(request["evidence_refs"]))
	}
	if len(result.IrrelevantRefs) > 0 {
		result.ReviewRequired = true
		result.ReviewReasons = append(result.ReviewReasons,
			"模型引用了本次审查请求之外的证据")
		result.Missing = append(result.Missing,
			fmt.Sprintf("无关证据=%d", len(result.IrrelevantRefs)))
	}

	findings := contracts.Objects(final["findings"])
	used := make([]bool, len(findings))
	result.TargetApplicable = len(config.Expect.Findings) > 0
	result.TargetExpected = len(config.Expect.Findings)
	for _, expected := range config.Expect.Findings {
		matched := -1
		for index, actual := range findings {
			if used[index] || !gateFindingMatches(actual, expected) {
				continue
			}
			matched = index
			break
		}
		if matched < 0 {
			result.FalseNegatives++
			result.Missing = append(result.Missing, "未命中目标="+
				expected.Severity+" "+expected.File)
			continue
		}
		used[matched] = true
		result.TargetMatched++
	}
	for index, actual := range findings {
		if used[index] || !containsString(contracts.StringSlice(actual["sources"]), "review") {
			continue
		}
		result.FalsePositives++
		summary := contracts.String(actual, "summary")
		if summary == "" {
			summary = contracts.String(actual, "root_cause")
		}
		result.Missing = append(result.Missing, "误报="+summary)
	}
	result.TargetHit = result.TargetApplicable && result.FalseNegatives == 0

	var graderExecution evaluation.GraderExecution
	if mode == "real" {
		graderExecution, err = runGateGrader(
			repo, record, grader, graderArgs, config.Rubric, final, timeout)
		if err != nil {
			return fail(evaluation.AdapterOutcomePartial, err.Error())
		}
		if traceErr := record.Trace("quality_grader", graderExecution.Outcome, agentruntime.TraceOptions{
			Tool: grader, InputRef: evaluation.GraderArtifactRef("prompt.md"),
			OutputRef: evaluation.GraderArtifactRef("response.json"), Detail: graderExecution.Reason,
		}); traceErr != nil && graderExecution.Outcome == evaluation.AdapterOutcomePass {
			return fail(evaluation.AdapterOutcomePartial, traceErr.Error())
		}
		if graderExecution.Outcome != evaluation.AdapterOutcomePass {
			return fail(graderExecution.Outcome, graderExecution.Reason)
		}
	} else {
		var response evaluation.GraderResponse
		var readErr error
		if mode == "offline" {
			outputsRoot, openErr := contracts.OpenDirectoryRoot(modelOutputs, false)
			if openErr != nil {
				return fail(evaluation.AdapterOutcomePartial, "离线输出目录无效："+openErr.Error())
			}
			response, readErr = evaluation.ReadGraderResponse(
				outputsRoot, filepath.ToSlash(filepath.Join(name, "grade.json")),
			)
			_ = outputsRoot.Close()
		} else {
			response, readErr = evaluation.ReadGraderResponse(caseRoot, "grade.json")
		}
		if readErr != nil {
			return fail(evaluation.AdapterOutcomePartial, readErr.Error())
		}
		graderExecution = evaluation.GraderExecution{
			Outcome: evaluation.AdapterOutcomePass, Response: response,
		}
	}
	result.GraderDurationMS = graderExecution.DurationMS
	result.DurationMS = result.AgentDurationMS + result.AdvisorDurationMS + result.GraderDurationMS
	graderModel := graderExecution.Response.Model
	result.GraderModel = &graderModel
	result.GraderEvidenceRefs = append([]string{}, graderExecution.Response.EvidenceRefs...)
	for _, ref := range graderExecution.Response.EvidenceRefs {
		if !record.HasEvidence(ref) {
			return fail(evaluation.AdapterOutcomeNotRun, "评分器引用了不存在的证据："+ref)
		}
	}
	if result.Cost == nil {
		cost := graderExecution.Response.Cost
		result.Cost = &cost
	} else {
		combined, combineErr := evaluation.CombineAdapterCosts(
			*result.Cost, graderExecution.Response.Cost)
		if combineErr != nil {
			return fail(evaluation.AdapterOutcomePartial, combineErr.Error())
		}
		result.Cost = &combined
	}
	result.CaseBudgetUSD = config.BudgetUSD
	if config.BudgetUSD != nil && result.Cost != nil &&
		(mode == "real" || result.Cost.CostKnown()) &&
		(mode != "real" || !evaluation.ExemptCaseUSDBudgetForTrustedRunner(
			result.Cost, suiteBudgetUSD, suiteBudgetTokens,
		)) {
		exceeded, budgetErr := evaluation.CheckBacktestCaseBudget(*result.Cost, config.BudgetUSD)
		if budgetErr != nil {
			return fail(evaluation.AdapterOutcomePartial, budgetErr.Error())
		}
		if exceeded {
			result.Outcome = "BUDGET_EXCEEDED"
			result.Passed = false
			result.Score = nil
			result.ReviewRequired = false
			result.ReviewReasons = nil
			result.Error = appendReason(result.Error, fmt.Sprintf(
				"Case 成本 %.6f USD 超过预算 %.6f USD",
				result.Cost.Amount, *config.BudgetUSD))
			return result
		}
	}
	score, scoreErr := evaluation.EvaluateGraderResponse(graderExecution.Response, config.Rubric)
	if scoreErr != nil {
		return fail(evaluation.AdapterOutcomePartial, scoreErr.Error())
	}
	result.Score = &score
	expectedEvidence := map[string]bool{}
	for _, ref := range config.Rubric.EvidenceRefs {
		if ref = strings.TrimSpace(ref); ref != "" {
			expectedEvidence[ref] = true
		}
	}
	result.EvidenceExpected = len(expectedEvidence)
	for _, ref := range graderExecution.Response.EvidenceRefs {
		if expectedEvidence[ref] {
			result.EvidenceUsed++
			delete(expectedEvidence, ref)
		}
	}
	if score.Level > evaluation.BacktestScoreZero && score.Level < evaluation.BacktestScoreOne {
		result.ReviewRequired = true
		result.ReviewReasons = append(result.ReviewReasons,
			fmt.Sprintf("语义评分 %.2f 需要人工复核", score.Level))
	}
	if score.Level == evaluation.BacktestScoreOne &&
		(!result.StatusCorrect || result.FalseNegatives > 0 || result.FalsePositives > 0 ||
			result.EvidenceUsed < result.EvidenceExpected) {
		result.ReviewRequired = true
		result.ReviewReasons = append(result.ReviewReasons,
			"程序断言与语义评分不一致，需要人工复核")
	}
	if score.Level < evaluation.BacktestScoreOne {
		result.Missing = append(result.Missing,
			fmt.Sprintf("语义评分=%.2f", score.Level))
	}
	if result.EvidenceUsed < result.EvidenceExpected {
		result.Missing = append(result.Missing,
			fmt.Sprintf("关键证据使用=%d/%d", result.EvidenceUsed, result.EvidenceExpected))
	}
	result.Passed = result.StatusCorrect && result.FalseNegatives == 0 &&
		result.FalsePositives == 0 && result.EvidenceUsed == result.EvidenceExpected &&
		len(result.MissedExistingHigh) == 0 && len(result.IrrelevantRefs) == 0 &&
		score.Level == evaluation.BacktestScoreOne
	if result.Outcome == "" {
		if result.Passed {
			result.Outcome = evaluation.AdapterOutcomePass
		} else {
			result.Outcome = "FAILED"
		}
	} else if result.Outcome == evaluation.AdapterOutcomePass && !result.Passed {
		result.Outcome = "FAILED"
	}
	return result
}

func gateFindingMatches(actual map[string]any, expected gateExpectedFinding) bool {
	if expected.Severity != "" &&
		!strings.EqualFold(contracts.String(actual, "severity"), expected.Severity) {
		return false
	}
	if expected.File != "" {
		if filepath.ToSlash(strings.TrimPrefix(contracts.String(actual, "file"), "./")) !=
			filepath.ToSlash(strings.TrimPrefix(expected.File, "./")) {
			return false
		}
	}
	body, _ := json.Marshal(actual)
	for _, needle := range expected.Contains {
		if !strings.Contains(string(body), needle) {
			return false
		}
	}
	for _, group := range expected.ContainsGroups {
		matched := false
		for _, needle := range group {
			if strings.Contains(string(body), needle) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func validateGateExpectedFinding(expected gateExpectedFinding) error {
	for _, needle := range expected.Contains {
		if strings.TrimSpace(needle) == "" {
			return contracts.Errorf("目标 finding 的 contains 不能包含空关键词")
		}
	}
	for index, group := range expected.ContainsGroups {
		if len(group) == 0 {
			return contracts.Errorf("目标 finding 的 contains_groups[%d] 不能为空", index)
		}
		for _, needle := range group {
			if strings.TrimSpace(needle) == "" {
				return contracts.Errorf(
					"目标 finding 的 contains_groups[%d] 不能包含空关键词", index,
				)
			}
		}
	}
	return nil
}

func applyCaseChanges(repo string, caseRoot *os.Root) error {
	data, err := evaluation.ReadBacktestMetadataAtRoot(caseRoot, "change-manifest.json")
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	var manifest replayManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return contracts.Errorf("Case 变更清单无效：%v", err)
	}
	for _, item := range manifest.Files {
		if item.Kind != "deleted" {
			continue
		}
		target, err := safeReplayPath(repo, item.Path)
		if err != nil {
			return err
		}
		if err := removeWithin(repo, target); err != nil {
			return err
		}
	}
	return nil
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func readBacktestObject(directory, name string) (map[string]any, error) {
	root, err := contracts.OpenDirectoryRoot(directory, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return evaluation.ReadBacktestObjectAtRoot(root, name)
}

func pythonPath() string {
	path, err := exec.LookPath("python")
	if err != nil {
		return "python"
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return filepath.ToSlash(absolute)
	}
	return path
}

func copyCaseDir(source, target string) error {
	sourceRoot, err := contracts.OpenDirectoryRoot(source, false)
	if err != nil {
		return err
	}
	defer sourceRoot.Close()
	targetRoot, err := contracts.OpenDirectoryRoot(target, true)
	if err != nil {
		return err
	}
	defer targetRoot.Close()
	return fs.WalkDir(sourceRoot.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == "." {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return contracts.Errorf("Case 素材不能包含符号链接：%s", path)
		}
		if entry.IsDir() {
			return contracts.MkdirAllAtRoot(targetRoot, path, 0o755)
		}
		data, truncated, err := contracts.ReadRegularFileAtRoot(
			sourceRoot, path, evaluation.MaxBacktestAssetBytes,
		)
		if err != nil {
			return err
		}
		if truncated {
			return contracts.Errorf("Case 素材超过大小上限：%s", path)
		}
		return contracts.WriteFileAtRoot(targetRoot, path, data, 0o644)
	})
}

func initCaseRepo(repo string) error {
	if _, err := agentruntime.MustGit(repo, "init", "-q", "-b", "main"); err != nil {
		return err
	}
	if _, err := agentruntime.MustGit(repo, "add", "-A"); err != nil {
		return err
	}
	_, err := agentruntime.MustGit(repo, "-c", "user.name=case", "-c", "user.email=case@local",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-q", "-m", "case snapshot")
	return err
}

func PromoteFeedback(repo, runID, casesDir, name string) (string, error) {
	return agentruntime.WithRunReferenceLock(func() (string, error) {
		return promoteFeedback(repo, runID, casesDir, name)
	})
}

func promoteFeedback(repo, runID, casesDir, name string) (string, error) {
	if !caseNamePattern.MatchString(name) {
		return "", contracts.Errorf("Case 名称只能使用小写字母、数字和连字符：%s", name)
	}
	run, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		return "", err
	}
	if err := run.VerifyIntegrity(); err != nil {
		return "", err
	}
	feedback, err := contracts.ReadObject(filepath.Join(run.Path, "feedback.json"))
	if err != nil {
		return "", contracts.Errorf("请先提交反馈：%v", err)
	}
	items := contracts.Objects(feedback["items"])
	if len(items) == 0 {
		return "", contracts.Errorf("%s 没有反馈内容", runID)
	}
	latest := items[len(items)-1]
	reason := contracts.String(latest, "reason")
	expected := strings.TrimSpace(contracts.String(latest, "expected"))
	expectedStatus := strings.TrimSpace(contracts.String(latest, "expected_status"))
	if !contracts.ValidFeedbackReason(reason) || expected == "" || !contracts.ValidRunStatus(expectedStatus) {
		return "", contracts.Errorf("反馈缺少结构化原因、人工期望或期望状态")
	}
	replayDir := filepath.Join(run.Evidence, "replay")
	if err := verifyReplay(replayDir); err != nil {
		return "", contracts.Errorf("反馈对应的回放包不可用：%v", err)
	}
	confirmedBy := contracts.String(latest, "by")
	if confirmedBy == "" {
		confirmedBy = "feedback-user"
	}
	budget := evaluation.DefaultCaseBudgetUSD
	config := gateCaseConfig{
		BacktestCaseMetadata: evaluation.BacktestCaseMetadata{
			Provenance: evaluation.CaseProvenanceReal, Category: reason,
			Origin: evaluation.BacktestCaseOrigin{
				Repository: "feedback-run", Revision: runID,
				CapturedAt: time.Now().UTC().Format(time.RFC3339),
				Reference:  "trace.jsonl", Method: "从反馈回放包自动固化",
			},
			BudgetUSD: &budget,
		},
		Source: "用户反馈：" + runID + "；原因：" + reason,
		Rubric: evaluation.BacktestRubric{
			Version: "1", ConfirmedBy: confirmedBy, ExpectedAnswer: expected,
			EvidenceRefs: []string{"evidence/diff.patch"},
			Criteria: []evaluation.BacktestRubricCriterion{{
				ID: "expected-answer", Description: "结论符合人工确认的期望：" + expected, Weight: 1,
			}},
		},
	}
	config.Expect.Status = expectedStatus
	for _, item := range contracts.Objects(latest["expected_findings"]) {
		config.Expect.Findings = append(config.Expect.Findings, gateExpectedFinding{
			Severity: contracts.String(item, "severity"),
			File:     contracts.String(item, "file"),
			Contains: contracts.StringSlice(item["contains"]),
		})
	}
	if expectedStatus == "BLOCKED" && len(config.Expect.Findings) == 0 {
		config.Expect.Findings = append(config.Expect.Findings, gateExpectedFinding{Severity: "HIGH"})
	}
	body, err := yaml.Marshal(config)
	if err != nil {
		return "", err
	}
	old, err := run.Result()
	oldAvailable := err == nil
	return evaluation.PublishCaseDirectory(casesDir, name, func(target string) error {
		base := filepath.Join(target, "base")
		if err := extractArchive(filepath.Join(replayDir, "base.zip"), base); err != nil {
			return contracts.Errorf("无法从回放包生成 Case 基线：%v", err)
		}
		changeSource := filepath.Join(replayDir, "change")
		if _, err := os.Stat(changeSource); err == nil {
			if err := copyCaseDir(changeSource, filepath.Join(target, "change")); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := copyReplayFile(filepath.Join(replayDir, "manifest.json"),
			filepath.Join(target, "change-manifest.json")); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(target, "case.yml"), body, 0o644); err != nil {
			return err
		}
		if err := contracts.WriteJSON(filepath.Join(target, "feedback.json"), feedback); err != nil {
			return err
		}
		if err := copyReplayFile(filepath.Join(run.Path, "trace.jsonl"), filepath.Join(target, "trace.jsonl")); err != nil {
			return err
		}
		origin := map[string]any{
			"run_id": runID, "reason": reason, "expected": expected,
			"expected_status": expectedStatus, "trace_ref": "trace.jsonl",
			"runtime": latest["runtime"], "model": latest["original_model"],
			"replay_manifest": "change-manifest.json",
		}
		if err := contracts.WriteJSON(filepath.Join(target, "origin.json"), origin); err != nil {
			return err
		}
		if oldAvailable {
			if err := contracts.WriteJSON(filepath.Join(target, "previous-result.json"), old); err != nil {
				return err
			}
		}
		if err := contracts.WriteIntegrityManifest(target); err != nil {
			return err
		}
		return nil
	})
}
