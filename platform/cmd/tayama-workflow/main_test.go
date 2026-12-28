package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/knowledge"
	agentruntime "tayamaagent.local/platform/runtime"
	"tayamaagent.local/platform/workflow"
)

func TestStartStatusAndFinish(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"start", "--repo-root", repo, "--task", "修复金额", "--reference", "issue-7",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("start 失败：%d %s", code, stderr.String())
	}
	var started workflow.View
	if err := json.Unmarshal(stdout.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"status", "--repo-root", repo, "--workflow", started.WorkflowID}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("status 失败：%d %s", code, stderr.String())
	}
	var resumed workflow.View
	if err := json.Unmarshal(stdout.Bytes(), &resumed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(started, resumed) {
		t.Fatal("status 没有恢复启动时的状态")
	}
	output := filepath.Join(repo, "artifact.txt")
	if err := os.WriteFile(output, []byte("done"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"finish", "--repo-root", repo, "--workflow", started.WorkflowID,
		"--step", "coding", "--outcome", "success", "--output", "artifact.txt",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("finish 失败：%d %s", code, stderr.String())
	}
	var finished workflow.View
	if err := json.Unmarshal(stdout.Bytes(), &finished); err != nil {
		t.Fatal(err)
	}
	if finished.Stage != workflow.StageAdmission || len(finished.Steps) != 1 {
		t.Fatalf("finish 后状态错误：%+v", finished)
	}
}

func TestInvalidTransitionExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"finish", "--repo-root", t.TempDir(), "--workflow", "20260101-000000-workflow-01",
		"--step", "coding", "--outcome", "success", "--output", "missing.txt",
	}, &stdout, &stderr)
	if code != 2 || !bytes.Contains(stderr.Bytes(), []byte("错误：")) {
		t.Fatalf("非法命令应返回 2：%d %s", code, stderr.String())
	}
}

func TestKnowledgeCommandsProduceAndApplyProposal(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Demo\n\n示例项目。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "src", "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "core", "main.go"), []byte("package core\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proposal := filepath.Join(t.TempDir(), "proposal.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"knowledge", "init", "--repo-root", repo, "--output", proposal,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("知识初始化失败：%d %s", code, stderr.String())
	}
	loaded, err := knowledge.LoadResult(proposal)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Decision != knowledge.DecisionUpdate || len(loaded.Changes) == 0 {
		t.Fatalf("没有生成候选：%+v", loaded)
	}
	if loaded.RunID == "" {
		t.Fatal("知识候选缺少运行记录引用")
	}
	initRun, err := agentruntime.OpenRun(repo, loaded.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := initRun.VerifyIntegrity(); err != nil {
		t.Fatalf("初始化运行完整性校验失败：%v", err)
	}
	input, err := initRun.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "agent") != "knowledge" ||
		contracts.String(input, "knowledge_action") != knowledge.ActionInit {
		t.Fatalf("初始化运行输入不完整：%v", input)
	}
	if _, err := os.Stat(filepath.Join(initRun.Path, "evidence", "proposal.json")); err != nil {
		t.Fatalf("初始化运行缺少候选证据：%v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"knowledge", "apply", "--repo-root", repo, "--proposal", proposal,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("知识候选应用失败：%d %s", code, stderr.String())
	}
	var applied knowledge.ApplyResult
	if err := json.Unmarshal(stdout.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	if applied.Status != "PASS" || len(applied.Applied) == 0 {
		t.Fatalf("应用结果不正确：%+v", applied)
	}
	if applied.RunID == "" {
		t.Fatal("知识应用结果缺少运行记录引用")
	}
	applyRun, err := agentruntime.OpenRun(repo, applied.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyRun.VerifyIntegrity(); err != nil {
		t.Fatalf("应用运行完整性校验失败：%v", err)
	}
	applyResult, err := applyRun.Result()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(applyResult, "prev_run_id") != loaded.RunID {
		t.Fatalf("应用运行没有引用候选来源：%v", applyResult)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge", "map.yml")); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"knowledge", "prune", "--repo-root", repo, "--keep", "20",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("知识运行预演清理失败：%d %s", code, stderr.String())
	}
	var pruned agentruntime.PruneResult
	if err := json.Unmarshal(stdout.Bytes(), &pruned); err != nil {
		t.Fatal(err)
	}
	if pruned.Agent != "knowledge" || pruned.KeptCount != 2 || len(pruned.Removed) != 0 ||
		len(pruned.Protected) != 1 || pruned.Protected[0].RunID != loaded.RunID {
		t.Fatalf("知识清理没有使用统一引用保护：%+v", pruned)
	}
}

func TestKnowledgeFailureIsRecordedAsNotRun(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"knowledge", "sync", "--repo-root", repo, "--baseline", "main",
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("非 Git 仓库同步应失败：%d %s", code, stderr.String())
	}
	entries, err := os.ReadDir(filepath.Join(repo, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	var knowledgeRun string
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), "-knowledge-") {
			knowledgeRun = entry.Name()
		}
	}
	if knowledgeRun == "" {
		t.Fatalf("失败的知识操作应生成知识运行记录：%v", entries)
	}
	record, err := agentruntime.OpenRun(repo, knowledgeRun)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.VerifyIntegrity(); err != nil {
		t.Fatalf("失败运行完整性校验失败：%v", err)
	}
	result, err := record.Result()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "NOT_RUN" ||
		contracts.String(result, "agent") != "knowledge" ||
		!bytes.Contains(stderr.Bytes(), []byte(knowledgeRun)) {
		t.Fatalf("失败运行记录不完整：%v\n%s", result, stderr.String())
	}
}

func TestKnowledgeApplyRejectsCandidateChangedAfterSourceRun(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proposalPath := filepath.Join(t.TempDir(), "proposal.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{
		"knowledge", "init", "--repo-root", repo, "--output", proposalPath,
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("知识初始化失败：%d %s", code, stderr.String())
	}
	proposal, err := knowledge.LoadResult(proposalPath)
	if err != nil {
		t.Fatal(err)
	}
	proposal.Warnings = append(proposal.Warnings, "来源运行后手工修改")
	if err := contracts.WriteJSON(proposalPath, proposal); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{
		"knowledge", "apply", "--repo-root", repo, "--proposal", proposalPath,
	}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "来源运行不一致") {
		t.Fatalf("篡改后的来源候选必须拒绝：%d %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge")); !os.IsNotExist(err) {
		t.Fatalf("来源不一致时不能应用知识文件：%v", err)
	}
}

func TestKnowledgeCommandRecoversCommittedApplyRun(t *testing.T) {
	repo := t.TempDir()
	runRecord, err := agentruntime.CreateRun(repo, "knowledge", map[string]any{"knowledge_action": "apply"})
	if err != nil {
		t.Fatal(err)
	}
	content := "# Applied\n"
	proposal := knowledge.Result{
		SchemaVersion: knowledge.SchemaVersion,
		Action:        knowledge.ActionInit,
		Decision:      knowledge.DecisionUpdate,
		Changes: []knowledge.Change{{
			Path: "knowledge/applied.md", Content: content,
			AfterSHA256: contracts.SHA256Bytes([]byte(content)),
		}},
	}
	if _, err := knowledge.ApplyWithRun(repo, proposal, runRecord.RunID, ""); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"knowledge", "health", "--repo-root", repo}, &stdout, &stderr); code != 0 {
		t.Fatalf("恢复命令失败：%d %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", ".tayama-knowledge-transaction.json")); !os.IsNotExist(err) {
		t.Fatalf("恢复后知识事务日志未清理：%v", err)
	}
	opened, err := agentruntime.OpenRun(repo, runRecord.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	result, err := opened.Result()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "PASS" ||
		!reflect.DeepEqual(contracts.StringSlice(result["applied"]), []string{"knowledge/applied.md"}) {
		t.Fatalf("恢复后运行终态不正确：%v", result)
	}
}

func TestKnowledgeApplicationFinalizesRolledBackRun(t *testing.T) {
	repo := t.TempDir()
	runRecord, err := agentruntime.CreateRun(repo, "knowledge", map[string]any{"knowledge_action": "apply"})
	if err != nil {
		t.Fatal(err)
	}
	application := knowledge.RunApplication{
		RunID: runRecord.RunID,
		State: knowledge.RunApplicationApplying,
	}
	for attempt := 0; attempt < 2; attempt++ {
		finished, err := finalizeKnowledgeApplicationRun(repo, application)
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(finished, "status") != "NOT_RUN" ||
			contracts.String(finished, "knowledge_action") != "apply" {
			t.Fatalf("回滚运行终态不正确：%v", finished)
		}
	}
	opened, err := agentruntime.OpenRun(repo, runRecord.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	evidence, err := contracts.ReadObject(filepath.Join(runRecord.Path, "evidence", "error.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(evidence, "status") != "NOT_RUN" ||
		strings.TrimSpace(contracts.String(evidence, "error")) == "" {
		t.Fatalf("回滚运行证据不完整：%v", evidence)
	}
	trace, err := os.ReadFile(filepath.Join(runRecord.Path, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(trace), `"step":"write_result"`); count != 1 {
		t.Fatalf("重复恢复产生了 %d 条结果提交 Trace：%s", count, trace)
	}
}

func TestKnowledgeApplyOutputFailureKeepsPassedRun(t *testing.T) {
	repo := t.TempDir()
	content := "# Applied\n"
	proposal := knowledge.Result{
		SchemaVersion: knowledge.SchemaVersion,
		Action:        knowledge.ActionInit,
		Decision:      knowledge.DecisionUpdate,
		Changes: []knowledge.Change{{
			Path: "knowledge/output-failure.md", Content: content,
			AfterSHA256: contracts.SHA256Bytes([]byte(content)),
		}},
	}
	proposalPath := filepath.Join(t.TempDir(), "proposal.json")
	if err := contracts.WriteJSON(proposalPath, proposal); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{
		"knowledge", "apply", "--repo-root", repo, "--proposal", proposalPath, "--output", repo,
	}, &stdout, &stderr); code != 2 {
		t.Fatalf("输出写入目录应失败：%d %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge", "output-failure.md")); err != nil {
		t.Fatalf("可选输出失败不应回滚已完成的知识写回：%v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", ".tayama-knowledge-transaction.json")); !os.IsNotExist(err) {
		t.Fatalf("可选输出失败不应留下已完成知识事务：%v", err)
	}
	entries, err := os.ReadDir(filepath.Join(repo, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	runID := ""
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), "-knowledge-") {
			runID = entry.Name()
		}
	}
	if runID == "" {
		t.Fatal("知识应用没有生成运行记录")
	}
	record, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	result, err := record.Result()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "PASS" {
		t.Fatalf("知识已写入后可选输出失败被错误记录为：%v", result)
	}
}

func TestKnowledgeApplicationFinalizationIsIdempotentConcurrently(t *testing.T) {
	repo := t.TempDir()
	runRecord, err := agentruntime.CreateRun(repo, "knowledge", map[string]any{"knowledge_action": "apply"})
	if err != nil {
		t.Fatal(err)
	}
	content := "# Concurrent applied\n"
	proposal := knowledge.Result{
		SchemaVersion: knowledge.SchemaVersion,
		Action:        knowledge.ActionInit,
		Decision:      knowledge.DecisionUpdate,
		Changes: []knowledge.Change{{
			Path: "knowledge/concurrent.md", Content: content,
			AfterSHA256: contracts.SHA256Bytes([]byte(content)),
		}},
	}
	if _, err := knowledge.ApplyWithRun(repo, proposal, runRecord.RunID, ""); err != nil {
		t.Fatal(err)
	}
	application := knowledge.RunApplication{
		RunID: runRecord.RunID, Applied: []string{"knowledge/concurrent.md"},
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for index := 0; index < 2; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := finalizeKnowledgeApplicationRun(repo, application)
			errs <- err
		}()
	}
	close(start)
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := knowledge.CompleteRunApplication(repo, runRecord.RunID); err != nil {
		t.Fatal(err)
	}
	trace, err := os.ReadFile(filepath.Join(runRecord.Path, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(trace), `"step":"write_result"`); count != 1 {
		t.Fatalf("并发完成产生了 %d 条结果提交 Trace：%s", count, trace)
	}
	if err := runRecord.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
}
