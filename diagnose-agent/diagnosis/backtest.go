package diagnose

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

type diagnoseCaseConfig struct {
	evaluation.BacktestCaseMetadata `yaml:",inline"`
	Source                          string   `yaml:"source"`
	Symptom                         string   `yaml:"symptom"`
	Command                         string   `yaml:"command"`
	LogPaths                        []string `yaml:"log_paths"`
	Expect                          struct {
		Rules  []string `yaml:"rules"`
		Status string   `yaml:"status"`
	} `yaml:"expect"`
	Rubric evaluation.BacktestRubric `yaml:"rubric"`
}

var caseNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

var diagnoseCaseCategories = map[string]bool{
	"reproducible-failure":   true,
	"logs-only":              true,
	"command-missing":        true,
	"rule-misjudgment":       true,
	"model-wrong-conclusion": true,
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
		Agent:         "diagnose",
		SkillName:     "diagnose-agent",
		AdapterPrompt: diagnosisAdapterPrompt("", "", ""),
		GraderPrompt:  diagnosisGraderPrompt(evaluation.BacktestRubric{}, nil, ""),
		RunCase: func(execution evaluation.BacktestCaseExecution) evaluation.BacktestCaseResult {
			return runBacktestCase(
				execution.Name, execution.Run, execution.Directory, execution.Mode,
				execution.ModelOutputs, execution.Runner, execution.RunnerArgs,
				execution.SkillFile, execution.SkillErr, execution.Grader,
				execution.GraderArgs, execution.TimeoutSeconds,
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
	timeout float64, suiteBudgetUSD *float64,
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
	var config diagnoseCaseConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fail(evaluation.AdapterOutcomePartial, err.Error())
	}
	if err := evaluation.ValidateBacktestCaseMetadata(config.BacktestCaseMetadata, diagnoseCaseCategories); err != nil {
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
	if err := evaluation.ValidateBacktestRubric(config.Rubric); err != nil {
		return fail(evaluation.AdapterOutcomePartial, err.Error())
	}
	tempLease, err := agentruntime.CreateCacheDirectory("backtest-case", "diagnose-")
	if err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	defer tempLease.Close()
	repo := filepath.Join(tempLease.Path, "repo")
	if err := copyCaseDir(filepath.Join(directory, "repo"), repo); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	if err := initCaseRepo(repo); err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	command := strings.ReplaceAll(config.Command, "{python}", pythonPath())
	run, err := startWithConfirmation(
		config.Symptom, command, config.LogPaths, repo, "", 300, true, false,
	)
	if err != nil {
		return fail(evaluation.AdapterOutcomeNotRun, err.Error())
	}
	record, openErr := agentruntime.OpenRun(repo, contracts.String(run, "run_id"))
	if openErr != nil {
		return fail(evaluation.AdapterOutcomeNotRun, openErr.Error())
	}
	var analysis map[string]any
	if mode == "real" {
		execution, adapterErr := runDiagnosisAdapter(repo, record, runner, runnerArgs, skillFile, skillErr, timeout)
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
		analysis = execution.Response.Conclusion
		analysis["model"] = evaluation.AdapterModelMap(execution.Response.Model)
		analysis["cost"] = evaluation.AdapterCostMap(execution.Response.Cost)
	} else {
		if mode == "offline" {
			analysis, err = readBacktestObject(filepath.Join(modelOutputs, name), "analysis.json")
		} else {
			analysis, err = evaluation.ReadBacktestObjectAtRoot(caseRoot, "analysis.json")
		}
		if err != nil {
			return fail(evaluation.AdapterOutcomePartial, err.Error())
		}
	}
	advisorCalls := stripDiagnosisAdvisorCalls(analysis["harness_calls"])
	if mode == "real" {
		advisorCall, advisorExecution, advisorErr := runDiagnosisAdvisor(
			repo, record, runner, runnerArgs, timeout, config.Symptom,
			copyDiagnosisPrimary(analysis),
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
	}
	if result.Cost != nil {
		analysis["cost"] = evaluation.AdapterCostMap(*result.Cost)
	}
	analysis["harness_calls"] = advisorCalls
	var final map[string]any
	if mode == "real" {
		final, err = Submit(contracts.String(run, "run_id"), analysis, "", repo)
	} else {
		final, err = submit(
			contracts.String(run, "run_id"), analysis, "", repo, false,
		)
	}
	if err != nil {
		if contracts.IsIntegrityError(err) {
			return fail(evaluation.AdapterOutcomeNotRun, err.Error())
		}
		return fail(evaluation.AdapterOutcomePartial, err.Error())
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
	result.SemanticReview = true
	result.SemanticReasons = []string{
		"根因解释、候选取舍和修复建议无法仅靠程序字段验证，需要按 rubric 独立评分",
	}
	relevantEvidence := append([]string{}, contracts.StringSlice(run["evidence_refs"])...)
	relevantEvidence = append(relevantEvidence, "evidence/candidates.json", "evidence/sources.json")
	result.IrrelevantRefs = evaluation.FindIrrelevantEvidenceRefs(result.EvidenceRefs, relevantEvidence)
	if len(result.IrrelevantRefs) > 0 {
		result.ReviewRequired = true
		result.ReviewReasons = append(result.ReviewReasons,
			"模型引用了与本次诊断无关的证据")
		result.Missing = append(result.Missing,
			fmt.Sprintf("无关证据=%d", len(result.IrrelevantRefs)))
	}

	expectedTargets := map[string]bool{}
	for _, rule := range config.Expect.Rules {
		if rule = strings.TrimSpace(rule); rule != "" {
			expectedTargets[rule] = true
		}
	}
	actualTargets := map[string]bool{}
	for _, item := range contracts.Objects(final["candidates"]) {
		verdict := contracts.String(item, "verdict")
		if verdict != "confirmed" && verdict != "corrected" {
			continue
		}
		if rule := strings.TrimSpace(contracts.String(item, "rule")); rule != "" {
			actualTargets[rule] = true
		}
	}
	result.TargetApplicable = len(expectedTargets) > 0
	result.TargetExpected = len(expectedTargets)
	for rule := range expectedTargets {
		if actualTargets[rule] {
			result.TargetMatched++
		} else {
			result.FalseNegatives++
			result.Missing = append(result.Missing, "未确认目标规则="+rule)
		}
	}
	for rule := range actualTargets {
		if !expectedTargets[rule] {
			result.FalsePositives++
			result.Missing = append(result.Missing, "误报规则="+rule)
		}
	}
	result.TargetHit = result.TargetApplicable && result.FalseNegatives == 0

	var graderExecution evaluation.GraderExecution
	if mode == "real" {
		graderExecution, err = runDiagnosisGrader(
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
		len(result.IrrelevantRefs) == 0 && score.Level == evaluation.BacktestScoreOne
	if result.Outcome == "" {
		if result.Passed {
			result.Outcome = evaluation.AdapterOutcomePass
		} else {
			result.Outcome = "FAILED"
		}
	} else if !result.Passed && result.Outcome == evaluation.AdapterOutcomePass {
		result.Outcome = "FAILED"
	}
	return result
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
	input, err := run.Input()
	if err != nil {
		return "", err
	}
	confirmedBy := contracts.String(latest, "by")
	if confirmedBy == "" {
		confirmedBy = "feedback-user"
	}
	old, err := run.Result()
	oldAvailable := err == nil
	return evaluation.PublishCaseDirectory(casesDir, name, func(target string) error {
		recorded := filepath.Join(target, "repo", "recorded")
		if err := copyCaseDir(run.Evidence, recorded); err != nil {
			return err
		}
		logs := []string{}
		if err := filepath.WalkDir(recorded, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return walkErr
			}
			base := entry.Name()
			if base == "command.log" || (strings.HasPrefix(base, "log-") && strings.HasSuffix(base, ".txt")) {
				relative, err := filepath.Rel(filepath.Join(target, "repo"), path)
				if err != nil {
					return err
				}
				logs = append(logs, filepath.ToSlash(relative))
			}
			return nil
		}); err != nil {
			return err
		}
		sort.Strings(logs)
		if len(logs) == 0 {
			note := filepath.Join(recorded, "feedback.txt")
			if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
				return err
			}
			body := fmt.Sprintf("原运行：%s\n反馈原因：%s\n反馈说明：%s\n人工期望：%s\n",
				runID, reason, contracts.String(latest, "comment"), expected)
			if err := os.WriteFile(note, []byte(body), 0o644); err != nil {
				return err
			}
			logs = append(logs, "recorded/feedback.txt")
		}
		budget := evaluation.DefaultCaseBudgetUSD
		config := diagnoseCaseConfig{
			BacktestCaseMetadata: evaluation.BacktestCaseMetadata{
				Provenance: evaluation.CaseProvenanceReal, Category: reason,
				Origin: evaluation.BacktestCaseOrigin{
					Repository: "feedback-run", Revision: runID,
					CapturedAt: time.Now().UTC().Format(time.RFC3339),
					Reference:  "trace.jsonl", Method: "从反馈回放包自动固化",
				},
				BudgetUSD: &budget,
			},
			Source:  "用户反馈：" + runID + "；原因：" + reason,
			Symptom: contracts.String(input, "symptom"), LogPaths: logs,
			Rubric: evaluation.BacktestRubric{
				Version: "1", ConfirmedBy: confirmedBy, ExpectedAnswer: expected,
				EvidenceRefs: []string{"evidence/log-1.txt"},
				Criteria: []evaluation.BacktestRubricCriterion{{
					ID: "expected-answer", Description: "结论符合人工确认的期望：" + expected, Weight: 1,
				}},
			},
		}
		config.Expect.Status = expectedStatus
		config.Expect.Rules = contracts.StringSlice(latest["expected_rules"])
		body, err := yaml.Marshal(config)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(target, "case.yml"), body, 0o644); err != nil {
			return err
		}
		if err := contracts.WriteJSON(filepath.Join(target, "feedback.json"), feedback); err != nil {
			return err
		}
		if err := copyCaseFile(filepath.Join(run.Path, "trace.jsonl"), filepath.Join(target, "trace.jsonl")); err != nil {
			return err
		}
		origin := map[string]any{
			"run_id": runID, "reason": reason, "expected": expected,
			"expected_status": expectedStatus, "trace_ref": "trace.jsonl",
			"runtime": latest["runtime"], "model": latest["original_model"],
		}
		if err := contracts.WriteJSON(filepath.Join(target, "origin.json"), origin); err != nil {
			return err
		}
		if oldAvailable {
			if err := contracts.WriteJSON(filepath.Join(target, "previous-result.json"), old); err != nil {
				return err
			}
		}
		return contracts.WriteIntegrityManifest(target)
	})
}

func copyCaseFile(source, target string) error {
	sourceRoot, err := contracts.OpenDirectoryRoot(filepath.Dir(source), false)
	if err != nil {
		return err
	}
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		sourceRoot, filepath.Base(source), evaluation.MaxBacktestAssetBytes,
	)
	_ = sourceRoot.Close()
	if err != nil {
		return err
	}
	if truncated {
		return contracts.Errorf("Case 文件超过大小上限：%s", filepath.Base(source))
	}
	if contracts.ContainsCredential(string(data)) {
		return contracts.Errorf("拒绝复制包含疑似凭据的 Case 文件：%s", filepath.Base(source))
	}
	targetRoot, err := contracts.OpenDirectoryRoot(filepath.Dir(target), true)
	if err != nil {
		return err
	}
	defer targetRoot.Close()
	return contracts.WriteFileAtRoot(targetRoot, filepath.Base(target), data, 0o644)
}
