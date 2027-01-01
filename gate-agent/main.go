package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	gates "tayamaagent.local/gate-agent/gates"
	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	"tayamaagent.local/platform/observability"
	releasepkg "tayamaagent.local/platform/release"
	agentruntime "tayamaagent.local/platform/runtime"
	"tayamaagent.local/platform/workflow"
)

var exitCodes = map[string]int{
	"PASS": 0, "SKIPPED": 0, "BLOCKED": 1, "NOT_RUN": 2, "PARTIAL": 3, "NEEDS_HUMAN": 4,
}

var version = "dev"
var rulesVersion = "1"
var skillHash = "unpackaged"

const maxResultCardBytes int64 = 4 << 20

type listFlag []string

func (values *listFlag) String() string {
	return strings.Join(*values, ",")
}

func (values *listFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func main() {
	observability.EnableTraceExport()
	workflow.EnableAutoAttach()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	contracts.SetRuntimeMetadata(version, rulesVersion, skillHash)
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：tayama-gate <admission|review-agent|review|release|sync-branch|feedback|case|backtest|history|review-queue|review-resolve|publish|rollback|prune> [options]")
		return 2
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Fprintf(stdout, "tayama-gate %s\n", version)
		return 0
	}
	switch args[0] {
	case "admission":
		flags := newFlagSet("admission", stderr)
		repo := flags.String("repo-root", "", "")
		baseline := flags.String("baseline", "", "")
		registryRef := flags.String("registry-ref", "", "")
		previous := flags.String("prev-run-id", "", "")
		advisor := flags.Bool("advisor", false, "")
		jsonOutput := flags.Bool("json", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		result, err := gates.AdmissionWithRegistry(
			*repo, *baseline, *previous, *registryRef, *advisor,
		)
		return outputResult(result, err, stdout, stderr, *jsonOutput)

	case "review-agent":
		flags := newFlagSet("review-agent", stderr)
		repo := flags.String("repo-root", "", "")
		runID := flags.String("run-id", "", "")
		runner := flags.String("runner", "", "")
		runnerArgs := listFlag{}
		flags.Var(&runnerArgs, "runner-arg", "")
		skillFile := flags.String("skill-file", "", "")
		timeout := flags.Float64("timeout", 300, "")
		jsonOutput := flags.Bool("json", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *runID == "" {
			fmt.Fprintln(stderr, "缺少 --run-id")
			return 2
		}
		result, execution, err := gates.AgentReview(
			*repo, *runID, *runner, runnerArgs, *skillFile, *timeout,
		)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		if execution.Outcome != evaluation.AdapterOutcomePass {
			return protocolFailure(fmt.Errorf(
				"Agent 审查未完成（%s）：%s", execution.Outcome, execution.Reason), stderr)
		}
		return outputResult(result, nil, stdout, stderr, *jsonOutput)

	case "review":
		flags := newFlagSet("review", stderr)
		repo := flags.String("repo-root", "", "")
		runID := flags.String("run-id", "", "")
		file := flags.String("file", "", "")
		jsonOutput := flags.Bool("json", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *runID == "" || *file == "" {
			fmt.Fprintln(stderr, "缺少 --run-id 或 --file")
			return 2
		}
		submitted, err := contracts.ReadObject(*file)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		result, err := gates.SubmitReviewRecorded(*runID, submitted, *repo)
		return outputResult(result, err, stdout, stderr, *jsonOutput)

	case "release":
		flags := newFlagSet("release", stderr)
		repo := flags.String("repo-root", "", "")
		signoff := flags.String("signoff-by", "", "")
		file := flags.String("file", "", "")
		admissionRunID := flags.String("admission-run-id", "", "")
		jsonOutput := flags.Bool("json", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *file == "" {
			result, err := gates.ReleaseRun(*repo, *admissionRunID, *signoff)
			return outputResult(result, err, stdout, stderr, *jsonOutput)
		}
		submitted, err := contracts.ReadObject(*file)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		result, err := gates.ReleaseRun(*repo, *admissionRunID, *signoff, submitted)
		return outputResult(result, err, stdout, stderr, *jsonOutput)

	case "sync-branch":
		flags := newFlagSet("sync-branch", stderr)
		repo := flags.String("repo-root", "", "")
		strategy := flags.String("strategy", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *strategy == "" {
			fmt.Fprintln(stderr, "缺少 --strategy")
			return 2
		}
		result, err := gates.SyncBranch(*repo, *strategy)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		writeJSONResult(result, stdout)
		return 0

	case "feedback":
		return runFeedback(args[1:], stdout, stderr)

	case "case":
		flags := newFlagSet("case", stderr)
		repo := flags.String("repo-root", "", "")
		runID := flags.String("run-id", "", "")
		output := flags.String("output", "", "")
		name := flags.String("name", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *runID == "" || *output == "" || *name == "" {
			fmt.Fprintln(stderr, "缺少 --run-id、--output 或 --name")
			return 2
		}
		root, err := agentruntime.BusinessRepoRoot(*repo)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		if top, ok, err := agentruntime.Toplevel(root); err != nil {
			return protocolFailure(err, stderr)
		} else if ok {
			root = top
		}
		target, err := gates.PromoteFeedback(root, *runID, *output, *name)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		fmt.Fprintln(stdout, target)
		fmt.Fprintln(stdout, "完整 Case 已生成，可直接运行 backtest。")
		return 0

	case "backtest":
		flags := newFlagSet("backtest", stderr)
		casesDir := flags.String("cases-dir", "", "")
		baseline := flags.String("baseline", "", "")
		modelOutputs := flags.String("model-outputs", "", "")
		fixtureMode := flags.Bool("fixture-mode", false, "")
		advisor := flags.Bool("advisor", false, "")
		runner := flags.String("runner", "", "")
		runnerArgs := listFlag{}
		flags.Var(&runnerArgs, "runner-arg", "")
		skillFile := flags.String("skill-file", "", "")
		timeout := flags.Float64("timeout", 300, "")
		budget := flags.Float64("budget", -1, "")
		budgetTokens := flags.Int64("budget-tokens", 0, "")
		maxRuns := flags.Int("max-runs", 0, "")
		repeats := flags.Int("repeats", 0, "")
		grader := flags.String("grader", "", "")
		graderArgs := listFlag{}
		flags.Var(&graderArgs, "grader-arg", "")
		output := flags.String("output", "", "")
		historyDir := flags.String("history-dir", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *casesDir == "" {
			fmt.Fprintln(stderr, "缺少 --cases-dir")
			return 2
		}
		var budgetValue *float64
		if *budget >= 0 {
			budgetValue = budget
		} else if *budget != -1 {
			fmt.Fprintln(stderr, "--budget 不能小于 0")
			return 2
		}
		if *budgetTokens < 0 {
			fmt.Fprintln(stderr, "--budget-tokens 不能小于 0")
			return 2
		}
		report, err := gates.BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: *casesDir, Baseline: *baseline, ModelOutputs: *modelOutputs,
			FixtureMode: *fixtureMode, AdvisorRequested: *advisor,
			Runner: *runner, RunnerArgs: runnerArgs,
			SkillFile: *skillFile, TimeoutSeconds: *timeout, Budget: budgetValue,
			BudgetTokens: *budgetTokens, MaxRuns: *maxRuns,
			Repeats: *repeats, Grader: *grader, GraderArgs: graderArgs,
		})
		if err != nil {
			return protocolFailure(err, stderr)
		}
		root := *historyDir
		if root == "" {
			root, err = evaluation.DefaultHistoryRoot("gate")
			if err != nil {
				return protocolFailure(err, stderr)
			}
		}
		if _, err := evaluation.SaveBacktestReport(root, &report); err != nil {
			return protocolFailure(err, stderr)
		}
		if err := writeBacktest(report, *output, stdout); err != nil {
			return protocolFailure(err, stderr)
		}
		return backtestExitCode(report)

	case "history":
		flags := newFlagSet("history", stderr)
		caseName := flags.String("case", "", "")
		historyDir := flags.String("history-dir", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *caseName == "" {
			fmt.Fprintln(stderr, "缺少 --case")
			return 2
		}
		root := *historyDir
		if root == "" {
			var rootErr error
			root, rootErr = evaluation.DefaultHistoryRoot("gate")
			if rootErr != nil {
				return protocolFailure(rootErr, stderr)
			}
		}
		history, err := evaluation.LoadCaseHistory(root, "gate", *caseName)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		writeJSONResult(history, stdout)
		return 0

	case "review-queue":
		return runReviewQueue(args[1:], "gate", stdout, stderr)

	case "review-resolve":
		return runReviewResolve(args[1:], "gate", stdout, stderr)

	case "publish":
		flags := newFlagSet("publish", stderr)
		versionLabel := flags.String("version", "", "")
		candidate := flags.String("candidate", "", "")
		baseline := flags.String("baseline", "", "")
		skillFile := flags.String("skill-file", "", "")
		releaseDir := flags.String("release-dir", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if *versionLabel == "" || *candidate == "" {
			fmt.Fprintln(stderr, "缺少 --version 或 --candidate")
			return 2
		}
		root := *releaseDir
		if root == "" {
			var rootErr error
			root, rootErr = releasepkg.DefaultReleaseRoot("gate")
			if rootErr != nil {
				return protocolFailure(rootErr, stderr)
			}
		}
		record, err := releasepkg.PublishRelease(
			root, "gate", *versionLabel, *skillFile, *candidate, *baseline)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		writeJSONResult(record, stdout)
		return 0

	case "rollback":
		flags := newFlagSet("rollback", stderr)
		target := flags.String("to", "", "")
		releaseDir := flags.String("release-dir", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		root := *releaseDir
		if root == "" {
			var rootErr error
			root, rootErr = releasepkg.DefaultReleaseRoot("gate")
			if rootErr != nil {
				return protocolFailure(rootErr, stderr)
			}
		}
		state, err := releasepkg.RollbackRelease(root, "gate", *target)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		writeJSONResult(state, stdout)
		return 0

	case "prune":
		flags := newFlagSet("prune", stderr)
		repo := flags.String("repo-root", "", "")
		keep := flags.Int("keep", 20, "")
		maxAgeDays := flags.Int("max-age-days", 0, "")
		maxSizeMB := flags.Int64("max-size-mb", 0, "")
		casesDirs := listFlag{}
		flags.Var(&casesDirs, "cases-dir", "")
		historyDir := flags.String("history-dir", "", "")
		releaseDir := flags.String("release-dir", "", "")
		apply := flags.Bool("apply", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		root, err := agentruntime.BusinessRepoRoot(*repo)
		if err != nil {
			return protocolFailure(err, stderr)
		}
		history := strings.TrimSpace(*historyDir)
		if history == "" {
			history, err = evaluation.DefaultHistoryRoot("gate")
			if err != nil {
				return protocolFailure(err, stderr)
			}
		}
		releases := strings.TrimSpace(*releaseDir)
		if releases == "" {
			releases, err = releasepkg.DefaultReleaseRoot("gate")
			if err != nil {
				return protocolFailure(err, stderr)
			}
		}
		references := append([]string{history, releases}, casesDirs...)
		result, err := agentruntime.PruneRunsWithOptions(root, agentruntime.PruneOptions{
			Agent: "gate", Keep: *keep, MaxAge: time.Duration(*maxAgeDays) * 24 * time.Hour,
			MaxSizeBytes: *maxSizeMB * 1024 * 1024, DryRun: !*apply, ReferenceDirs: references,
		})
		if err != nil {
			return protocolFailure(err, stderr)
		}
		mode := "预演"
		if *apply {
			mode = "已清理"
		}
		fmt.Fprintf(stdout, "%s：删除 %d 个运行，保留 %d 个，保护 %d 个，释放 %d 字节，清理后 %d 字节\n",
			mode, len(result.Removed), result.KeptCount, len(result.Protected),
			result.RemovedBytes, result.RemainingBytes)
		for _, name := range result.Removed {
			fmt.Fprintln(stdout, name)
		}
		for _, item := range result.Protected {
			fmt.Fprintf(stdout, "保护 %s：%s\n", item.RunID, item.Reason)
		}
		return 0

	default:
		fmt.Fprintln(stderr, "门禁操作：admission、review-agent、review、release、sync-branch、feedback、case、backtest、history、review-queue、review-resolve、publish、rollback、prune")
		return 2
	}
}

func writeBacktest(report evaluation.BacktestReport, output string, stdout io.Writer) error {
	body, err := evaluation.MarshalBacktestReport(report)
	if err != nil {
		return contracts.Errorf("无法编码回测结果：%v", err)
	}
	if output != "" {
		if err := contracts.WriteFileAtomic(output, body, 0o644); err != nil {
			return contracts.Errorf("无法写入回测结果 %s：%v", output, err)
		}
		return nil
	}
	_, err = stdout.Write(body)
	return err
}

func writeJSONResult(value any, stdout io.Writer) {
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(value)
}

func reviewHistoryRoot(explicit string, agent string) (string, error) {
	if root := strings.TrimSpace(explicit); root != "" {
		return root, nil
	}
	return evaluation.DefaultHistoryRoot(agent)
}

func runReviewQueue(args []string, agent string, stdout, stderr io.Writer) int {
	flags := newFlagSet("review-queue", stderr)
	historyDir := flags.String("history-dir", "", "")
	output := flags.String("output", "", "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return 2
	}
	root, err := reviewHistoryRoot(*historyDir, agent)
	if err != nil {
		return protocolFailure(err, stderr)
	}
	queue, err := evaluation.LoadBacktestReviewQueue(root, agent)
	if err != nil {
		return protocolFailure(err, stderr)
	}
	if *output != "" {
		if err := contracts.WriteJSON(*output, queue); err != nil {
			return protocolFailure(err, stderr)
		}
		return 0
	}
	writeJSONResult(queue, stdout)
	return 0
}

func runReviewResolve(args []string, agent string, stdout, stderr io.Writer) int {
	flags := newFlagSet("review-resolve", stderr)
	historyDir := flags.String("history-dir", "", "")
	reportID := flags.String("report-id", "", "")
	reportSHA256 := flags.String("report-sha256", "", "")
	caseName := flags.String("case", "", "")
	runNumber := flags.Int("run", 0, "")
	decision := flags.String("decision", "", "")
	comment := flags.String("comment", "", "")
	reviewer := flags.String("by", "", "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return 2
	}
	root, err := reviewHistoryRoot(*historyDir, agent)
	if err != nil {
		return protocolFailure(err, stderr)
	}
	record, err := evaluation.ResolveBacktestReview(root, agent, evaluation.BacktestReviewResolveRequest{
		ReportID: *reportID, ReportSHA256: *reportSHA256, Case: *caseName, Run: *runNumber,
		Decision: *decision, Comment: *comment, Reviewer: *reviewer,
	})
	if err != nil {
		return protocolFailure(err, stderr)
	}
	writeJSONResult(record, stdout)
	return 0
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet("tayama-gate "+name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	return flags
}

func runFeedback(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("feedback", stderr)
	repo := flags.String("repo-root", "", "")
	runID := flags.String("run-id", "", "")
	comment := flags.String("comment", "", "")
	expected := flags.String("expected", "", "")
	reason := flags.String("reason", "", "")
	expectedStatus := flags.String("expected-status", "", "")
	expectedFindings := listFlag{}
	flags.Var(&expectedFindings, "expected-finding", "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *runID == "" || *comment == "" || *expected == "" || *reason == "" || *expectedStatus == "" {
		fmt.Fprintln(stderr, "缺少 --run-id、--comment、--expected、--reason 或 --expected-status")
		return 2
	}
	if !contracts.ValidFeedbackReason(*reason) {
		fmt.Fprintln(stderr, "反馈原因必须是 evidence_missing、tool_failure、rule_error、model_evidence_unused 或 model_conclusion_wrong")
		return 2
	}
	if !contracts.ValidRunStatus(*expectedStatus) {
		fmt.Fprintln(stderr, "期望状态不在协议状态列表中")
		return 2
	}
	findingDetails := []map[string]any{}
	for _, spec := range expectedFindings {
		finding, err := gates.ParseExpectedFinding(spec)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 2
		}
		findingDetails = append(findingDetails, finding)
	}
	root, err := agentruntime.BusinessRepoRoot(*repo)
	if err != nil {
		return protocolFailure(err, stderr)
	}
	top, ok, err := agentruntime.Toplevel(root)
	if err != nil {
		return protocolFailure(err, stderr)
	}
	if ok {
		root = top
	}
	path, err := agentruntime.SaveFeedback(root, *runID, *comment, *expected, *reason, map[string]any{
		"expected_status":   *expectedStatus,
		"expected_findings": findingDetails,
	})
	if err != nil {
		return protocolFailure(err, stderr)
	}
	fmt.Fprintln(stdout, path)
	return 0
}

func protocolFailure(err error, stderr io.Writer) int {
	fmt.Fprintln(stderr, "NOT_RUN："+err.Error())
	return 2
}

func outputResult(result map[string]any, err error, stdout, stderr io.Writer, jsonOutput bool) int {
	if err != nil {
		return protocolFailure(err, stderr)
	}
	if jsonOutput {
		writeJSONResult(result, stdout)
	} else {
		runPath, _ := result["run_path"].(string)
		card, truncated, err := contracts.ReadRegularFile(
			filepath.Join(runPath, "card.md"), maxResultCardBytes,
		)
		if err != nil {
			return protocolFailure(fmt.Errorf("无法读取结果卡：%w", err), stderr)
		}
		if truncated {
			return protocolFailure(
				fmt.Errorf("结果卡超过 %d 字节大小上限", maxResultCardBytes), stderr,
			)
		}
		fmt.Fprint(stdout, string(card))
		if !strings.HasSuffix(string(card), "\n") {
			fmt.Fprintln(stdout)
		}
		status := contracts.String(result, "status")
		fmt.Fprintf(stdout, "run_id=%s status=%s\n", contracts.String(result, "run_id"), status)
	}
	status := contracts.String(result, "status")
	code, ok := exitCodes[status]
	if !ok {
		return 2
	}
	return code
}

func backtestExitCode(report evaluation.BacktestReport) int {
	if report.Failed > 0 || report.BudgetExceeded > 0 || report.Aborted {
		return 1
	}
	if report.Partial > 0 {
		return 3
	}
	if report.NotRun > 0 {
		return 2
	}
	return 0
}
