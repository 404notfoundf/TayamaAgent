package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/knowledge"
	agentruntime "tayamaagent.local/platform/runtime"
)

type knowledgeListFlag []string

const maxKnowledgeSkillSummaryBytes = 4 << 20

func (values *knowledgeListFlag) String() string {
	return strings.Join(*values, ",")
}

func (values *knowledgeListFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func runKnowledge(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：tayama-workflow knowledge <init|sync|distill|apply|health|prune> [options]")
		return 2
	}
	action := args[0]
	flags := newFlagSet("knowledge "+action, stderr)
	repo := flags.String("repo-root", "", "")
	outputFile := flags.String("output", "", "")
	switch action {
	case "init":
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			return 2
		}
		return recordKnowledgeResult(*repo, action, nil, *outputFile, func() (knowledge.Result, error) {
			return knowledge.Init(*repo)
		}, stdout, stderr)
	case "sync":
		baseline := flags.String("baseline", "", "")
		proposalFile := flags.String("proposal", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			return 2
		}
		payload := map[string]any{}
		addKnowledgeValue(payload, "baseline", *baseline)
		addKnowledgeValue(payload, "proposal_path", *proposalFile)
		return recordKnowledgeResult(*repo, action, payload, *outputFile, func() (knowledge.Result, error) {
			proposal, err := loadOptionalProposal(*proposalFile)
			if err != nil {
				return knowledge.Result{}, err
			}
			return knowledge.Sync(*repo, *baseline, proposal)
		}, stdout, stderr)
	case "distill":
		session := flags.String("session", "", "")
		proposalFile := flags.String("proposal", "", "")
		runner := flags.String("runner", "", "")
		skillFile := flags.String("skill-file", "", "")
		timeoutSeconds := flags.Float64("timeout-seconds", 900, "")
		runnerArgs := knowledgeListFlag{}
		trustedSkills := knowledgeListFlag{}
		flags.Var(&runnerArgs, "runner-arg", "")
		flags.Var(&trustedSkills, "trusted-skill", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *session == "" {
			fmt.Fprintln(stderr, "缺少 --session，或存在多余参数")
			return 2
		}
		if len(runnerArgs) > 0 && strings.TrimSpace(*runner) == "" {
			fmt.Fprintln(stderr, "错误：指定 --runner-arg 时必须同时指定 --runner")
			return 2
		}
		if *timeoutSeconds < 1 || *timeoutSeconds > 3600 {
			fmt.Fprintln(stderr, "错误：--timeout-seconds 必须在 1 到 3600 之间")
			return 2
		}
		if strings.TrimSpace(*proposalFile) != "" &&
			(strings.TrimSpace(*runner) != "" || len(runnerArgs) > 0 ||
				strings.TrimSpace(*skillFile) != "" || len(trustedSkills) > 0) {
			fmt.Fprintln(stderr, "错误：--proposal 与 Runner 候选生成参数不能同时使用")
			return 2
		}
		payload := map[string]any{}
		addKnowledgeValue(payload, "session_path", *session)
		addKnowledgeValue(payload, "proposal_path", *proposalFile)
		if strings.TrimSpace(*proposalFile) == "" {
			payload["generator"] = knowledgeGenerationInput(
				*runner, runnerArgs, *skillFile, trustedSkills, *timeoutSeconds,
			)
		}
		return recordKnowledgeDistill(
			*repo, *session, *proposalFile, *outputFile,
			knowledge.GeneratorOptions{
				Runner: *runner, RunnerArgs: append([]string(nil), runnerArgs...),
				SkillFile: *skillFile, TrustedSkills: append([]string(nil), trustedSkills...),
				TimeoutSeconds: *timeoutSeconds,
			},
			payload, stdout, stderr,
		)
	case "health":
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			return 2
		}
		return recordKnowledgeResult(*repo, action, map[string]any{}, *outputFile, func() (knowledge.Result, error) {
			return knowledge.Health(*repo)
		}, stdout, stderr)
	case "apply":
		proposalFile := flags.String("proposal", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *proposalFile == "" {
			fmt.Fprintln(stderr, "缺少 --proposal，或存在多余参数")
			return 2
		}
		return recordKnowledgeApply(*repo, *proposalFile, *outputFile, stdout, stderr)
	case "prune":
		keep := flags.Int("keep", 20, "")
		maxAgeDays := flags.Int("max-age-days", 0, "")
		maxSizeMB := flags.Int64("max-size-mb", 0, "")
		apply := flags.Bool("apply", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			return 2
		}
		if err := recoverPendingKnowledgeApplication(*repo); err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		root, err := agentruntime.BusinessRepoRoot(*repo)
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		result, err := agentruntime.PruneRunsWithOptions(root, agentruntime.PruneOptions{
			Agent: "knowledge", Keep: *keep, MaxAge: time.Duration(*maxAgeDays) * 24 * time.Hour,
			MaxSizeBytes: *maxSizeMB * 1024 * 1024, DryRun: !*apply,
		})
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		return writeJSONValue(result, *outputFile, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "未知知识命令："+action)
		return 2
	}
}

func loadOptionalProposal(path string) (*knowledge.Proposal, error) {
	if path == "" {
		return nil, nil
	}
	proposal, err := knowledge.LoadProposal(path)
	if err != nil {
		return nil, err
	}
	return &proposal, nil
}

func recordKnowledgeDistill(
	repoRoot, sessionPath, proposalFile, outputFile string,
	generator knowledge.GeneratorOptions,
	payload map[string]any,
	stdout, stderr io.Writer,
) int {
	if err := recoverPendingKnowledgeApplication(repoRoot); err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	root, run, err := startKnowledgeRun(repoRoot, knowledge.ActionDistill, payload)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	proposal, err := loadOptionalProposal(proposalFile)
	if err != nil {
		return knowledgeFailure(run, knowledge.ActionDistill, err, stderr)
	}
	options := knowledge.DistillOptions{Proposal: proposal}
	if proposal == nil {
		generator.RunID = run.RunID
		generator.RunDir = run.Path
		generator.EvidenceDir = run.Evidence
		options.Generator = &generator
	}
	result, _, err := knowledge.DistillWithOptions(root, sessionPath, options)
	if err != nil {
		return knowledgeFailure(run, knowledge.ActionDistill, err, stderr)
	}
	result.RunID = run.RunID
	finished, err := finishKnowledgeRun(
		run, knowledge.ActionDistill, "evidence/proposal.json", result,
	)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	if outputFile != "" {
		if err := contracts.WriteRedactedJSON(outputFile, result); err != nil {
			fmt.Fprintf(stderr, "错误：%v（运行记录已保存：%s）\n", err, run.RunID)
			return 2
		}
		return 0
	}
	return writeJSONValue(finished, "", stdout, stderr)
}

func knowledgeGenerationInput(
	runner string,
	runnerArgs []string,
	skillFile string,
	trustedSkills []string,
	timeoutSeconds float64,
) map[string]any {
	runnerName := requestedRunnerName(runner)
	summary := map[string]any{
		"runner":            runnerName,
		"runner_args_count": len(runnerArgs),
		"skill_source":      "builtin",
		"timeout_seconds":   timeoutSeconds,
	}
	effectiveArgs := append([]string(nil), runnerArgs...)
	if len(effectiveArgs) > 0 {
		summary["runner_args_source"] = "cli"
	} else if runnerName != "auto" {
		if raw := strings.TrimSpace(os.Getenv("TAYAMA_AGENT_RUNNER_ARGS")); raw != "" {
			if err := json.Unmarshal([]byte(raw), &effectiveArgs); err == nil {
				summary["runner_args_source"] = "environment"
			}
		}
	}
	if len(effectiveArgs) > 0 {
		summary["runner_args_count"] = len(effectiveArgs)
		summary["runner_args_sha256"] = knowledgeArgumentsDigest(effectiveArgs)
	}
	if len(trustedSkills) > 0 {
		summary["trusted_skills"] = append([]string(nil), trustedSkills...)
	}
	if skill := strings.TrimSpace(skillFile); skill != "" {
		summary["skill_source"] = "file"
		summary["skill_file"] = skill
		if info, err := os.Lstat(skill); err == nil &&
			info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() &&
			filepath.Base(skill) == "SKILL.md" && info.Size() <= maxKnowledgeSkillSummaryBytes {
			if digest, digestErr := contracts.FileSHA256(skill); digestErr == nil {
				summary["skill_sha256"] = digest
			}
		}
	}
	if model := strings.TrimSpace(os.Getenv("TAYAMA_AGENT_MODEL")); model != "" {
		summary["requested_model"] = model
	}
	return summary
}

func requestedRunnerName(explicit string) string {
	runner := strings.TrimSpace(explicit)
	if runner == "" {
		runner = strings.TrimSpace(os.Getenv("TAYAMA_AGENT_RUNNER"))
	}
	if runner == "" {
		return "auto"
	}
	return filepath.Base(filepath.Clean(runner))
}

func knowledgeArgumentsDigest(args []string) string {
	body, err := json.Marshal(args)
	if err != nil {
		return contracts.SHA256Bytes([]byte(strings.Join(args, "\x00")))
	}
	return contracts.SHA256Bytes(body)
}

func recordKnowledgeResult(repoRoot, action string, payload map[string]any, outputFile string,
	execute func() (knowledge.Result, error), stdout, stderr io.Writer) int {
	if err := recoverPendingKnowledgeApplication(repoRoot); err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	_, run, err := startKnowledgeRun(repoRoot, action, payload)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	result, err := execute()
	if err != nil {
		return knowledgeFailure(run, action, err, stderr)
	}
	result.RunID = run.RunID
	evidenceName := "result.json"
	if action == knowledge.ActionInit || action == knowledge.ActionSync || action == knowledge.ActionDistill {
		evidenceName = "proposal.json"
	}
	evidenceRef := "evidence/" + evidenceName
	finished, err := finishKnowledgeRun(run, action, evidenceRef, result)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	if outputFile != "" {
		if err := contracts.WriteRedactedJSON(outputFile, result); err != nil {
			fmt.Fprintf(stderr, "错误：%v（运行记录已保存：%s）\n", err, run.RunID)
			return 2
		}
		return 0
	}
	return writeJSONValue(finished, "", stdout, stderr)
}

func recordKnowledgeApply(repoRoot, proposalFile, outputFile string, stdout, stderr io.Writer) int {
	if err := recoverPendingKnowledgeApplication(repoRoot); err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	payload := map[string]any{}
	payload["proposal_path"] = proposalFile
	if digest, err := contracts.FileSHA256(proposalFile); err == nil {
		payload["proposal_sha256"] = digest
	}
	root, run, err := startKnowledgeRun(repoRoot, "apply", payload)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	proposal, err := knowledge.LoadResult(proposalFile)
	if err != nil {
		return knowledgeFailure(run, "apply", err, stderr)
	}
	sourceRunID, err := verifiedKnowledgeSource(root, proposal)
	if err != nil {
		return knowledgeFailure(run, "apply", err, stderr)
	}
	applied, err := knowledge.ApplyWithRun(root, proposal, run.RunID, sourceRunID)
	if err != nil {
		return knowledgeFailure(run, "apply", err, stderr)
	}
	applied.RunID = run.RunID
	finished, err := finalizeKnowledgeApplicationRun(root, knowledge.RunApplication{
		RunID: run.RunID, PreviousRunID: sourceRunID, Applied: append([]string(nil), applied.Applied...),
		State: knowledge.RunApplicationCommitted,
	})
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v（知识写回已提交，运行记录待恢复：%s）\n", err, run.RunID)
		return 2
	}
	if err := knowledge.CompleteRunApplication(root, run.RunID); err != nil {
		fmt.Fprintf(stderr, "错误：%v（运行记录已完成，知识事务日志待清理：%s）\n", err, run.RunID)
		return 2
	}
	if outputFile != "" {
		if err := contracts.WriteRedactedJSON(outputFile, applied); err != nil {
			fmt.Fprintf(stderr, "错误：%v（知识写回与运行记录已保存：%s）\n", err, run.RunID)
			return 2
		}
		return 0
	}
	return writeJSONValue(finished, "", stdout, stderr)
}

func addKnowledgeValue(payload map[string]any, key, value string) {
	if strings.TrimSpace(value) != "" {
		payload[key] = value
	}
}

func startKnowledgeRun(repoRoot, action string, payload map[string]any) (string, *agentruntime.Run, error) {
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return "", nil, err
	}
	input := map[string]any{"knowledge_action": action}
	for key, value := range payload {
		input[key] = value
	}
	input["knowledge_action"] = action
	run, err := agentruntime.CreateRun(root, "knowledge", input)
	if err != nil {
		return "", nil, err
	}
	return root, run, nil
}

func finishKnowledgeRun(run *agentruntime.Run, action, evidenceRef string,
	value any, extra ...map[string]any) (map[string]any, error) {
	safe, err := contracts.RedactedJSONValue(value)
	if err != nil {
		return nil, err
	}
	evidence, ok := safe.(map[string]any)
	if !ok {
		return nil, contracts.Errorf("知识证据必须是对象")
	}
	result := cloneObject(evidence)
	result["knowledge_action"] = action
	result["evidence_refs"] = []string{evidenceRef}
	for _, values := range extra {
		for key, item := range values {
			result[key] = item
		}
	}
	return finishKnowledgeEvidence(
		run.FinishWithFiles, evidenceRef, evidence, result,
		knowledgeCard(action, run.RunID, value, evidenceRef),
	)
}

func finishKnowledgeEvidence(
	finish func(map[string]any, string, []agentruntime.RunFile) (map[string]any, error),
	evidenceRef string,
	artifact, result map[string]any, card string) (map[string]any, error) {
	body, err := contracts.MarshalRedactedJSON(artifact)
	if err != nil {
		return nil, err
	}
	return finish(result, card, []agentruntime.RunFile{{
		Path: evidenceRef, Data: body, Mode: 0o644,
	}})
}

func finishKnowledgeApplyRun(
	finish func(map[string]any, string, []agentruntime.RunFile) (map[string]any, error),
	evidenceRef string, applied knowledge.ApplyResult, previousRunID string) (map[string]any, error) {
	safe, err := contracts.RedactedJSONValue(applied)
	if err != nil {
		return nil, err
	}
	evidence, ok := safe.(map[string]any)
	if !ok {
		return nil, contracts.Errorf("知识应用证据必须是对象")
	}
	result := cloneObject(evidence)
	result["knowledge_action"] = "apply"
	result["evidence_refs"] = []string{evidenceRef}
	if previousRunID != "" {
		result["prev_run_id"] = previousRunID
	}
	return finishKnowledgeEvidence(
		finish, evidenceRef, evidence, result,
		knowledgeCard("apply", applied.RunID, applied, evidenceRef),
	)
}

func cloneObject(source map[string]any) map[string]any {
	result := make(map[string]any, len(source)+3)
	for key, value := range source {
		result[key] = value
	}
	return result
}

func recoverPendingKnowledgeApplication(repoRoot string) error {
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return err
	}
	return knowledge.RecoverRunApplication(root, func(application knowledge.RunApplication) error {
		_, err := finalizeKnowledgeApplicationRun(root, application)
		return err
	})
}

func finalizeKnowledgeApplicationRun(root string, application knowledge.RunApplication) (map[string]any, error) {
	if application.State != "" &&
		application.State != knowledge.RunApplicationApplying &&
		application.State != knowledge.RunApplicationCommitted {
		return nil, contracts.Errorf("知识应用恢复状态无效：%s", application.State)
	}
	run, err := agentruntime.OpenRun(root, application.RunID)
	if err != nil {
		return nil, err
	}
	var finished map[string]any
	err = run.Update(func(update *agentruntime.RunUpdate) error {
		resultPath := filepath.Join(update.Path, "result.json")
		if _, err := os.Stat(resultPath); err == nil {
			result, err := update.Result()
			if err != nil {
				return err
			}
			if application.State == knowledge.RunApplicationApplying {
				if err := verifyRolledBackKnowledgeApplication(update.Run, result); err != nil {
					return err
				}
			} else {
				if err := verifyCompletedKnowledgeApplication(update.Run, result, application); err != nil {
					return err
				}
			}
			finished = result
			return nil
		} else if !os.IsNotExist(err) {
			return contracts.Errorf("无法检查知识应用运行结果：%v", err)
		}
		if application.State == knowledge.RunApplicationApplying {
			result, err := finishKnowledgeFailure(
				update.FinishWithFiles, update.Run.RunID, "apply",
				"知识写回在提交前中断，相关文件已恢复原状",
			)
			if err != nil {
				return err
			}
			finished = result
			return nil
		}
		applied := knowledge.ApplyResult{
			SchemaVersion: knowledge.SchemaVersion,
			RunID:         application.RunID,
			Status:        "PASS",
			Applied:       append([]string(nil), application.Applied...),
		}
		result, err := finishKnowledgeApplyRun(
			update.FinishWithFiles, "evidence/apply-result.json", applied, application.PreviousRunID,
		)
		if err != nil {
			return err
		}
		finished = result
		return nil
	})
	if err != nil {
		return nil, err
	}
	return finished, nil
}

func verifyRolledBackKnowledgeApplication(run *agentruntime.Run, result map[string]any) error {
	if contracts.String(result, "status") != "NOT_RUN" ||
		contracts.String(result, "knowledge_action") != "apply" {
		return contracts.Errorf("回滚后的知识应用运行终态不一致：%s", run.RunID)
	}
	evidence, err := contracts.ReadObject(filepath.Join(run.Evidence, "error.json"))
	if err != nil {
		return err
	}
	if contracts.String(evidence, "status") != "NOT_RUN" ||
		strings.TrimSpace(contracts.String(evidence, "error")) == "" {
		return contracts.Errorf("回滚后的知识应用证据不一致：%s", run.RunID)
	}
	return nil
}

func verifyCompletedKnowledgeApplication(run *agentruntime.Run, result map[string]any,
	application knowledge.RunApplication) error {
	if contracts.String(result, "status") != "PASS" ||
		contracts.String(result, "knowledge_action") != "apply" ||
		contracts.String(result, "prev_run_id") != application.PreviousRunID ||
		!slices.Equal(contracts.StringSlice(result["applied"]), application.Applied) {
		return contracts.Errorf("知识应用运行终态与已提交写回不一致：%s", application.RunID)
	}
	evidence, err := contracts.ReadObject(filepath.Join(run.Evidence, "apply-result.json"))
	if err != nil {
		return err
	}
	if contracts.String(evidence, "run_id") != application.RunID ||
		contracts.String(evidence, "status") != "PASS" ||
		!slices.Equal(contracts.StringSlice(evidence["applied"]), application.Applied) {
		return contracts.Errorf("知识应用证据与已提交写回不一致：%s", application.RunID)
	}
	return nil
}

func knowledgeFailure(run *agentruntime.Run, action string, operationErr error, stderr io.Writer) int {
	message := contracts.RedactText(operationErr.Error())
	if _, err := finishKnowledgeFailure(run.FinishWithFiles, run.RunID, action, message); err != nil {
		fmt.Fprintf(stderr, "错误：%v（运行记录写入失败：%v）\n", operationErr, err)
		return 2
	}
	fmt.Fprintf(stderr, "错误：%v（运行记录：%s）\n", operationErr, run.RunID)
	return 2
}

func finishKnowledgeFailure(
	finish func(map[string]any, string, []agentruntime.RunFile) (map[string]any, error),
	runID, action, message string) (map[string]any, error) {
	evidenceRef := "evidence/error.json"
	artifact := map[string]any{"status": "NOT_RUN", "error": message}
	result := cloneObject(artifact)
	result["knowledge_action"] = action
	result["evidence_refs"] = []string{evidenceRef}
	return finishKnowledgeEvidence(
		finish, evidenceRef, artifact, result,
		fmt.Sprintf("状态：NOT_RUN\n动作：%s\n错误：%s\nrun_id：%s\n", action, message, runID),
	)
}

func verifiedKnowledgeSource(root string, candidate knowledge.Result) (string, error) {
	runID := strings.TrimSpace(candidate.RunID)
	if runID == "" {
		return "", nil
	}
	run, err := agentruntime.OpenRun(root, runID)
	if err != nil {
		return "", contracts.Errorf("知识候选来源运行不可用：%v", err)
	}
	input, err := run.Input()
	if err != nil || contracts.String(input, "agent") != "knowledge" {
		return "", contracts.Errorf("知识候选来源不是知识操作：%s", runID)
	}
	if err := run.VerifyIntegrity(); err != nil {
		return "", contracts.Errorf("知识候选来源运行完整性校验失败：%v", err)
	}
	source, err := knowledge.LoadResult(filepath.Join(run.Evidence, "proposal.json"))
	if err != nil {
		return "", contracts.Errorf("无法读取知识候选来源：%v", err)
	}
	if source.RunID != runID || knowledge.CandidateDigest(source) != knowledge.CandidateDigest(candidate) {
		return "", contracts.Errorf("知识候选与来源运行不一致：%s", runID)
	}
	return runID, nil
}

func knowledgeCard(action, runID string, value any, evidenceRef string) string {
	switch result := value.(type) {
	case knowledge.Result:
		return fmt.Sprintf("状态：%s\n动作：%s\n决定：%s\n待处理：%s\n修改文件：%d\n冲突：%d\n证据：%s\nrun_id：%s\n",
			result.Status, action, result.Decision, result.HumanAction,
			len(result.Changes), len(result.Conflicts), evidenceRef, runID)
	case knowledge.ApplyResult:
		return fmt.Sprintf("状态：%s\n动作：%s\n已应用：%d\n证据：%s\nrun_id：%s\n",
			result.Status, action, len(result.Applied), evidenceRef, runID)
	default:
		return fmt.Sprintf("状态：PASS\n动作：%s\n证据：%s\nrun_id：%s\n", action, evidenceRef, runID)
	}
}
