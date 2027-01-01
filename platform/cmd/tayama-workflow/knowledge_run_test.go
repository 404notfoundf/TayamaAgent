package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/knowledge"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestKnowledgeDistillGeneratesCandidateThroughIsolatedRunner(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	writeWorkflowTestFile(t, repo, "src/billing.py", "ROUNDING = 'half-up'\n")
	session := "session.md"
	writeWorkflowTestFile(
		t, repo, session,
		"user: 处理尾差 token=abcdefghijklmnop\nassistant: 使用 half-up。\n",
	)
	output := filepath.Join(t.TempDir(), "distill.json")
	t.Setenv("TAYAMA_AGENT_MODEL", "deepseek-current")
	t.Setenv("TAYAMA_AGENT_RUNNER", "")
	t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"knowledge", "distill",
		"--repo-root", repo,
		"--session", session,
		"--runner", executable,
		"--runner-arg", "-test.run=^TestKnowledgeGenerateRunnerHelper$",
		"--runner-arg", "--",
		"--runner-arg", "update",
		"--timeout-seconds", "30",
		"--output", output,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("知识候选生成失败：%d %s", code, stderr.String())
	}
	result, err := knowledge.LoadResult(output)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "NEEDS_HUMAN" || result.Decision != knowledge.DecisionUpdate ||
		result.HumanAction != "review_knowledge_patch" ||
		len(result.Changes) != 1 || result.ProposedPatch == "" ||
		result.RunID == "" || result.Generation == nil {
		t.Fatalf("自动生成的知识候选不完整：%+v", result)
	}
	generation := result.Generation
	if generation.Runner != filepath.Base(executable) ||
		generation.RunnerArgsCount != 3 || generation.RunnerArgsSHA256 == "" ||
		generation.Model.Name != "deepseek-current" ||
		generation.CostKnown || generation.CostAmount != 0 ||
		generation.Usage == nil || generation.Usage.TotalTokens != 170 ||
		generation.Usage.ToolCalls != 1 ||
		generation.Usage.SessionID != "knowledge-session" ||
		generation.Usage.RequestID != "knowledge-request" ||
		generation.TelemetryRef != "evidence/adapter/runner-telemetry.json" {
		t.Fatalf("真实 Runner 遥测没有进入候选：%+v", generation)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge", "topics", "billing-rounding.md")); !os.IsNotExist(err) {
		t.Fatalf("知识候选生成不能直接写回：%v", err)
	}

	opened, err := agentruntime.OpenRun(repo, result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.VerifyIntegrity(); err != nil {
		t.Fatalf("知识生成运行完整性校验失败：%v", err)
	}
	input, err := opened.Input()
	if err != nil {
		t.Fatal(err)
	}
	summary, ok := contracts.Object(input["generator"])
	if !ok || contracts.String(summary, "runner") != filepath.Base(executable) ||
		contracts.IntValue(summary["runner_args_count"]) != 3 ||
		contracts.String(summary, "runner_args_source") != "cli" ||
		contracts.String(summary, "runner_args_sha256") == "" ||
		contracts.String(summary, "requested_model") != "deepseek-current" ||
		contracts.String(summary, "skill_source") != "builtin" {
		t.Fatalf("运行输入中的生成摘要不正确：%v", summary)
	}
	rawInput, err := os.ReadFile(filepath.Join(opened.Path, "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		executable, "TestKnowledgeGenerateRunnerHelper", `"update"`, "abcdefghijklmnop",
	} {
		if strings.Contains(string(rawInput), forbidden) {
			t.Fatalf("input.json 泄露了 Runner 参数或会话秘密 %q：%s", forbidden, rawInput)
		}
	}
	telemetry, err := os.ReadFile(filepath.Join(opened.Path, generation.TelemetryRef))
	if err != nil {
		t.Fatal(err)
	}
	rawOutput, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(telemetry), "abcdefghijklmnop") ||
		strings.Contains(string(telemetry), "src/billing.py") ||
		strings.Contains(string(rawOutput), "abcdefghijklmnop") {
		t.Fatalf("候选输出或遥测泄露了敏感内容：%s %s", telemetry, rawOutput)
	}
}

func TestKnowledgeDistillRequiresTrustedRunnerWhenGenerating(t *testing.T) {
	repo := t.TempDir()
	writeWorkflowTestFile(t, repo, "session.md", "user: 记录一条规则\nassistant: 已确认\n")
	t.Setenv("TAYAMA_AGENT_RUNNER", "")
	t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", "")
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"knowledge", "distill", "--repo-root", repo, "--session", "session.md",
	}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "Runner") {
		t.Fatalf("缺少受信 Runner 时应失败：%d %s", code, stderr.String())
	}
	entries, err := os.ReadDir(filepath.Join(repo, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if !entry.IsDir() || !strings.Contains(entry.Name(), "-knowledge-") {
			continue
		}
		found = true
		record, err := agentruntime.OpenRun(repo, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := record.VerifyIntegrity(); err != nil {
			t.Fatalf("失败的知识生成运行完整性校验失败：%v", err)
		}
		result, err := record.Result()
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(result, "status") != "NOT_RUN" ||
			contracts.String(result, "knowledge_action") != knowledge.ActionDistill {
			t.Fatalf("失败的知识生成运行终态不正确：%v", result)
		}
	}
	if !found {
		t.Fatalf("失败的候选生成没有留下知识运行记录：%v", entries)
	}
}

func TestKnowledgeDistillRejectsInvalidGenerationFlagsBeforeRun(t *testing.T) {
	tests := [][]string{
		{"knowledge", "distill", "--session", "session.md", "--runner-arg", "orphan"},
		{"knowledge", "distill", "--session", "session.md", "--timeout-seconds", "0"},
		{
			"knowledge", "distill", "--session", "session.md", "--proposal", "proposal.json",
			"--runner", "runner",
		},
	}
	for _, args := range tests {
		repo := t.TempDir()
		var stdout, stderr bytes.Buffer
		command := append([]string{}, args...)
		command = append(command, "--repo-root", repo)
		if code := run(command, &stdout, &stderr); code != 2 {
			t.Fatalf("无效生成参数应返回 2：%v %d %s", command, code, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(repo, "runs")); !os.IsNotExist(err) {
			t.Fatalf("无效生成参数不应创建运行记录：%v", err)
		}
	}
}

func TestKnowledgeGenerateRunnerHelper(t *testing.T) {
	mode := helperArgument("--")
	if mode == "" {
		return
	}
	if os.Getenv("TAYAMA_ADAPTER_AGENT") != "knowledge" ||
		os.Getenv("TAYAMA_AGENT_MODEL") != "deepseek-current" {
		t.Fatalf("Runner 环境或模型白名单不正确")
	}
	if _, present := os.LookupEnv("TAYAMA_ADAPTER_OUTPUT"); present {
		t.Fatal("可信知识 Runner 不应收到可写响应路径")
	}
	payload := map[string]any{
		"conclusion": map[string]any{
			"status": "update",
			"reason": "会话和源码均支持该规则",
			"proposal": map[string]any{
				"action": "distill",
				"conclusions": []any{map[string]any{
					"topic": "billing-rounding", "statement": "账单尾差按 half-up 处理。",
					"evidence": []string{"session#L2", "src/billing.py#L1"},
				}},
				"changes": []any{map[string]any{
					"path":    "knowledge/topics/billing-rounding.md",
					"content": "# 账单舍入\n\n账单尾差按 half-up 处理。\n",
				}},
			},
		},
		"evidence_refs": []string{"session#L2", "src/billing.py#L1"},
	}
	envelope := map[string]any{
		"protocol": "tayama-runner/v1",
		"status":   "success",
		"payload":  payload,
		"telemetry": map[string]any{
			"adapter":     "test-generic-runner",
			"session_id":  "knowledge-session",
			"request_id":  "knowledge-request",
			"duration_ms": 432,
			"turns":       1,
			"model": map[string]any{
				"provider": "codex", "name": "deepseek-current",
				"version": "test-runner-1", "parameters": map[string]any{},
			},
			"usage": map[string]any{
				"input_tokens": 120, "output_tokens": 20,
				"cache_read_tokens": 30, "cache_write_tokens": 0,
				"reasoning_tokens": 0, "total_tokens": 170,
			},
			"tool_calls": []any{
				map[string]any{"name": "read_file", "type": "read", "id": "call-read"},
			},
			"cost": map[string]any{
				"amount": 0, "currency": "USD", "known": false,
			},
		},
	}
	encodedEnvelope, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.Write(append(encodedEnvelope, '\n')); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func helperArgument(marker string) string {
	for index, argument := range os.Args {
		if argument == marker && index+1 < len(os.Args) {
			return os.Args[index+1]
		}
	}
	return ""
}

func mustQuoteJSON(value string) string {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(body)
}

func writeWorkflowTestFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
