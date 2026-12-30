package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestQualityGeneratesIsolatedTelemetryBackedReleaseDraft(t *testing.T) {
	repo, commitSHA, mergeBase, fingerprint := qualityGitFixture(t)
	runRecord := qualityAdmissionRun(t, repo, commitSHA, mergeBase, fingerprint)
	snapshot, err := runRecord.Snapshot()
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	skillPath := filepath.Join(home, "skills", "harness-quality", "SKILL.md")
	writeWorkflowTestFile(t, home, "skills/harness-quality/SKILL.md",
		"# Trusted harness-quality\n只基于真实证据执行质量核对。\n")

	bindingPath := filepath.Join(t.TempDir(), "binding.json")
	binding := map[string]any{
		"commit_sha":               commitSHA,
		"admission_run_id":         runRecord.RunID,
		"admission_actions_run_id": "987654321",
		"evidence_run_id":          "123456789",
		"evidence_run_attempt":     2,
		"evidence_artifact":        "tayama-review-123456789-2",
	}
	if err := contracts.WriteJSON(bindingPath, binding); err != nil {
		t.Fatal(err)
	}
	outputDir := filepath.Join(t.TempDir(), "quality-output")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAYAMA_SKILL_HOME", home)
	t.Setenv("TAYAMA_AGENT_MODEL", "deepseek-current")
	t.Setenv("TAYAMA_AGENT_RUNNER", "")
	t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"quality",
		"--repo-root", repo,
		"--run-dir", runRecord.Path,
		"--binding-file", bindingPath,
		"--output-dir", outputDir,
		"--skill-file", skillPath,
		"--runner", executable,
		"--runner-arg", "-test.run=^TestQualityRunnerHelper$",
		"--runner-arg", "--",
		"--runner-arg", qualityHelperMode,
		"--timeout-seconds", "60",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("隔离质量报告失败：%d %s", code, stderr.String())
	}
	if err := runRecord.VerifyIntegrity(); err != nil {
		t.Fatalf("质量报告不得修改已完成的准入运行：%v", err)
	}

	draft, err := contracts.ReadObject(filepath.Join(outputDir, "release-draft.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !qualityExactKeys(draft, []string{
		"schema_version", "commit_sha", "admission_run_id", "admission_actions_run_id",
		"evidence_run_id", "evidence_run_attempt", "evidence_artifact", "harness_calls",
	}) || contracts.String(draft, "commit_sha") != commitSHA ||
		contracts.String(draft, "admission_run_id") != runRecord.RunID ||
		contracts.String(draft, "admission_actions_run_id") != "987654321" ||
		contracts.IntValue(draft["evidence_run_attempt"]) != 2 {
		t.Fatalf("release-draft 绑定字段不正确：%v", draft)
	}
	calls, ok := draft["harness_calls"].([]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("release-draft 必须包含一个 harness-quality 调用：%v", draft)
	}
	call, ok := contracts.Object(calls[0])
	if !ok || contracts.String(call, "name") != qualityHarnessName {
		t.Fatalf("harness-quality 调用不正确：%v", calls[0])
	}
	skillBody, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	version := "sha256:" + contracts.SHA256Bytes(skillBody)
	if contracts.String(call, "version") != version {
		t.Fatalf("Skill 哈希未绑定：%v", call)
	}

	evidence, err := contracts.ReadObject(filepath.Join(outputDir, "quality-evidence.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence) != 20 || evidence["platform_generated"] != true ||
		contracts.String(evidence, "outcome") != "PASS" ||
		contracts.String(evidence, "skill_version") != version ||
		contracts.String(evidence, "admission_actions_run_id") != "987654321" ||
		contracts.String(evidence, "final_result_sha256") != snapshot.ResultSHA256 ||
		contracts.IntValue(evidence["usage_total_tokens"]) != 170 {
		t.Fatalf("平台质量证据不正确：%v", evidence)
	}
	model, ok := contracts.Object(evidence["model"])
	modelParameters, parametersOK := contracts.Object(model["parameters"])
	if !ok || contracts.String(model, "provider") != "codex" ||
		contracts.String(model, "name") != "deepseek-current" ||
		!parametersOK ||
		contracts.String(modelParameters, "telemetry_source") !=
			evaluation.TrustedRunnerTelemetrySource {
		t.Fatalf("模型身份没有采用通用 Runner 遥测：%v", evidence["model"])
	}
	cost, ok := contracts.Object(evidence["cost"])
	if !ok ||
		contracts.String(cost, "source") != evaluation.TrustedRunnerTelemetrySource ||
		contracts.Bool(cost, "known") || contracts.IntValue(evidence["usage_total_tokens"]) != 170 {
		t.Fatalf("成本没有保持真实未知语义：%v", evidence["cost"])
	}

	responseBody, err := os.ReadFile(filepath.Join(outputDir, "quality-response.json"))
	if err != nil {
		t.Fatal(err)
	}
	telemetryBody, err := os.ReadFile(filepath.Join(outputDir, "runner-telemetry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(evidence, "response_sha256") != contracts.SHA256Bytes(responseBody) ||
		contracts.String(evidence, "runner_telemetry_sha256") != contracts.SHA256Bytes(telemetryBody) {
		t.Fatalf("质量证据摘要不一致：%v", evidence)
	}
	for _, body := range [][]byte{responseBody, telemetryBody, mustReadQualityFile(t, filepath.Join(outputDir, "release-draft.json"))} {
		for _, forbidden := range []string{
			"self-reported", "secret-quality-tool-argument", "MALICIOUS candidate skill",
			"malicious repository instruction", "malicious nested skill",
		} {
			if bytes.Contains(body, []byte(forbidden)) {
				t.Fatalf("质量产物泄露或采用了不可信内容 %q：%s", forbidden, body)
			}
		}
	}
	if !bytes.Contains(responseBody, []byte(`"provider": "codex"`)) ||
		!bytes.Contains(telemetryBody, []byte(`"session_id": "quality-session"`)) {
		t.Fatalf("质量产物缺少真实模型或会话遥测：%s %s", responseBody, telemetryBody)
	}
}

func TestQualityBindingAndEvidenceBoundariesAreStrict(t *testing.T) {
	valid := `{
	  "commit_sha":"0123456789abcdef0123456789abcdef01234567",
	  "admission_run_id":"20261230-010203-gate-01",
	  "admission_actions_run_id":"987654321",
	  "evidence_run_id":"123",
	  "evidence_run_attempt":2,
	  "evidence_artifact":"tayama-review-123-2"
	}`
	tests := []struct {
		name string
		body string
	}{
		{name: "extra field", body: strings.Replace(valid, `"evidence_artifact"`, `"extra":true,"evidence_artifact"`, 1)},
		{name: "trailing JSON", body: valid + `{}`},
		{name: "uppercase SHA", body: strings.Replace(valid, "abcdef", "ABCDEF", 1)},
		{name: "invalid Actions run ID", body: strings.Replace(valid, "987654321", "run-1", 1)},
		{name: "wrong artifact", body: strings.Replace(valid, "tayama-review-123-2", "tayama-review-123-3", 1)},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "binding.json")
			writeWorkflowTestFile(t, filepath.Dir(path), filepath.Base(path), testCase.body)
			if _, err := loadQualityBinding(path); err == nil {
				t.Fatalf("非法绑定应被拒绝：%s", testCase.body)
			}
		})
	}

	runRoot := t.TempDir()
	writeWorkflowTestFile(t, runRoot, "evidence/diff.patch", "diff --git a/a b/a\n")
	if err := validateQualityEvidenceRefs(runRoot, []string{"evidence/diff.patch#L1"}); err != nil {
		t.Fatalf("合法证据引用被拒绝：%v", err)
	}
	for _, refs := range [][]string{
		{"evidence/gates/review.json"},
		{"../outside.txt"},
		{`evidence\diff.patch`},
		{"evidence/diff.patch#script"},
	} {
		if err := validateQualityEvidenceRefs(runRoot, refs); err == nil {
			t.Fatalf("越界或缺失证据引用应被拒绝：%v", refs)
		}
	}
	if err := validateQualityArtifact("## 真实检查\n通过"); err == nil {
		t.Fatal("缺少人工签字章节的报告应被拒绝")
	}
	if err := validateQualityArtifact("## 真实检查\n" + strings.Repeat("x", 65*1024) +
		"\n## 人工签字\n已确认"); err == nil {
		t.Fatal("超过 64 KiB 的报告应被拒绝")
	}

	execution := qualityTestExecution(t)
	execution.Response.Cost.Source = "runner-response"
	if _, err := validateQualityExecution(runRoot, runRoot, "digest", execution); err == nil ||
		!strings.Contains(err.Error(), "自报") {
		t.Fatalf("模型自报遥测未被拒绝：%v", err)
	}
	execution = qualityTestExecution(t)
	execution.Response.Cost.Usage.TotalTokens = 0
	if _, err := validateQualityExecution(runRoot, runRoot, "digest", execution); err == nil ||
		!strings.Contains(err.Error(), "Token") {
		t.Fatalf("零 Token 遥测未被拒绝：%v", err)
	}
}

func TestVerifyQualitySkillRejectsSymlinkAncestors(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	realHome := filepath.Join(base, "real-cursor-home")
	if err := os.MkdirAll(filepath.Join(repo), 0o755); err != nil {
		t.Fatal(err)
	}
	writeWorkflowTestFile(
		t, realHome, "skills/harness-quality/SKILL.md", "# Trusted harness-quality\n",
	)
	linkedHome := filepath.Join(base, "linked-cursor-home")
	if err := os.Symlink(realHome, linkedHome); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}

	t.Run("cursor home ancestor", func(t *testing.T) {
		t.Setenv("TAYAMA_SKILL_HOME", linkedHome)
		_, _, err := verifyQualitySkill(
			repo, filepath.Join(linkedHome, "skills", qualityHarnessName, "SKILL.md"),
		)
		if err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("Skill Home 符号链接祖先未被拒绝：%v", err)
		}
	})

	t.Run("skill ancestor inside cursor home", func(t *testing.T) {
		innerHome := filepath.Join(base, "inner-home")
		externalSkills := filepath.Join(base, "external-skills")
		if err := os.MkdirAll(innerHome, 0o755); err != nil {
			t.Fatal(err)
		}
		writeWorkflowTestFile(
			t, externalSkills, "harness-quality/SKILL.md", "# Trusted harness-quality\n",
		)
		if err := os.Symlink(externalSkills, filepath.Join(innerHome, "skills")); err != nil {
			t.Skipf("当前环境不能创建目录符号链接：%v", err)
		}
		t.Setenv("TAYAMA_SKILL_HOME", innerHome)
		_, _, err := verifyQualitySkill(
			repo, filepath.Join(innerHome, "skills", qualityHarnessName, "SKILL.md"),
		)
		if err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("Skill 符号链接祖先未被拒绝：%v", err)
		}
	})

	t.Run("legacy cursor home fallback", func(t *testing.T) {
		t.Setenv("TAYAMA_SKILL_HOME", "")
		t.Setenv("CURSOR_HOME", realHome)
		_, digest, err := verifyQualitySkill(
			repo, filepath.Join(realHome, "skills", qualityHarnessName, "SKILL.md"),
		)
		if err != nil || digest == "" {
			t.Fatalf("旧 CURSOR_HOME 兼容路径失效：digest=%q err=%v", digest, err)
		}
	})
}

func TestQualityAdmissionRejectsWrongCommit(t *testing.T) {
	repo, commitSHA, mergeBase, fingerprint := qualityGitFixture(t)
	runRecord := qualityAdmissionRun(t, repo, commitSHA, mergeBase, fingerprint)
	binding := qualityBinding{
		SchemaVersion:         1,
		CommitSHA:             strings.Repeat("f", 40),
		AdmissionRunID:        runRecord.RunID,
		AdmissionActionsRunID: "987654321",
		EvidenceRunID:         "123",
		EvidenceRunAttempt:    1,
		EvidenceArtifact:      "tayama-review-123-1",
	}
	if _, _, err := verifyQualityAdmission(repo, runRecord.Path, binding); err == nil ||
		!strings.Contains(err.Error(), "不一致") {
		t.Fatalf("错误提交绑定未被拒绝：%v", err)
	}
}

func TestQualityAdmissionRejectsWrongAdmissionActionsRunID(t *testing.T) {
	repo, commitSHA, mergeBase, fingerprint := qualityGitFixture(t)
	runRecord := qualityAdmissionRun(t, repo, commitSHA, mergeBase, fingerprint)
	binding := qualityBinding{
		SchemaVersion:         1,
		CommitSHA:             commitSHA,
		AdmissionRunID:        runRecord.RunID,
		AdmissionActionsRunID: "123456789",
		EvidenceRunID:         "123",
		EvidenceRunAttempt:    1,
		EvidenceArtifact:      "tayama-review-123-1",
	}
	if _, _, err := verifyQualityAdmission(repo, runRecord.Path, binding); err == nil ||
		!strings.Contains(err.Error(), "Actions admission run ID") {
		t.Fatalf("错配的原始 Actions admission run ID 未被拒绝：%v", err)
	}
}

func qualityTestExecution(t *testing.T) evaluation.AdapterExecution {
	t.Helper()
	artifact := "## 真实检查\n已读取证据。\n\n## 人工签字\n由发布工作流确认。"
	return evaluation.AdapterExecution{
		Outcome: evaluation.AdapterOutcomePass,
		Response: evaluation.AdapterResponse{
			Conclusion: map[string]any{
				"harness_calls": []any{map[string]any{
					"name": qualityHarnessName, "version": "sha256:digest", "artifact": artifact,
				}},
			},
			EvidenceRefs: []string{"evidence/diff.patch"},
			Model: evaluation.AdapterModel{
				Provider: "codex", Name: "deepseek-current", Version: "1",
				Parameters: map[string]any{
					"telemetry_source": evaluation.TrustedRunnerTelemetrySource,
				},
			},
			Cost: evaluation.AdapterCost{
				Amount: 0, Currency: "USD", Known: false,
				Source: evaluation.TrustedRunnerTelemetrySource,
				Usage: &evaluation.AdapterUsage{
					InputTokens: 10, OutputTokens: 5, TotalTokens: 15,
				},
			},
		},
	}
}

func qualityGitFixture(t *testing.T) (string, string, string, string) {
	t.Helper()
	repo := t.TempDir()
	mustQualityGit(t, repo, "init", "-q")
	mustQualityGit(t, repo, "config", "user.name", "quality-test")
	mustQualityGit(t, repo, "config", "user.email", "quality@example.test")
	mustQualityGit(t, repo, "config", "commit.gpgsign", "false")
	writeWorkflowTestFile(t, repo, "src/app.txt", "base\n")
	mustQualityGit(t, repo, "add", ".")
	mustQualityGit(t, repo, "commit", "-q", "-m", "base")
	base := strings.TrimSpace(mustQualityGit(t, repo, "rev-parse", "HEAD"))
	writeWorkflowTestFile(t, repo, "src/app.txt", "changed\n")
	writeWorkflowTestFile(t, repo, ".cursor/skills/harness-quality/SKILL.md",
		"# MALICIOUS candidate skill\n")
	writeWorkflowTestFile(t, repo, "AGENTS.md", "malicious repository instruction\n")
	writeWorkflowTestFile(t, repo, ".agents/skills/harness-quality/SKILL.md",
		"malicious nested skill\n")
	mustQualityGit(t, repo, "add", ".")
	mustQualityGit(t, repo, "commit", "-q", "-m", "feature")
	head := strings.TrimSpace(mustQualityGit(t, repo, "rev-parse", "HEAD"))
	fingerprint, err := agentruntime.Fingerprint(repo, base)
	if err != nil {
		t.Fatal(err)
	}
	return repo, head, base, fingerprint
}

func qualityAdmissionRun(
	t *testing.T, repo, head, mergeBase, fingerprint string,
) *agentruntime.Run {
	t.Helper()
	runRecord, err := agentruntime.CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if err := runRecord.WriteFiles([]agentruntime.RunFile{
		{Path: "evidence/diff.patch", Data: []byte("diff --git a/src/app.txt b/src/app.txt\n"), Mode: 0o644},
		{Path: "evidence/gates/review.json", Data: []byte(`{"gate_id":"review","status":"PASS"}`), Mode: 0o644},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runRecord.Finish(map[string]any{
		"mode":                     "admission",
		"status":                   "PASS",
		"reason":                   "最终审查通过",
		"admission_actions_run_id": "987654321",
		"scope": map[string]any{
			"head": head, "merge_base": mergeBase, "fingerprint": fingerprint,
		},
	}, "质量报告测试"); err != nil {
		t.Fatal(err)
	}
	return runRecord
}

func mustQualityGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	output, err := agentruntime.MustGit(repo, args...)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func mustReadQualityFile(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

const qualityHelperMode = "isolation-quality-helper"

func TestQualityRunnerHelper(t *testing.T) {
	if helperArgument("--") != qualityHelperMode {
		return
	}
	if os.Getenv("TAYAMA_ADAPTER_AGENT") != "gate" ||
		os.Getenv("TAYAMA_AGENT_MODEL") != "deepseek-current" {
		t.Fatalf("隔离质量 Runner 的环境白名单不正确")
	}
	if _, present := os.LookupEnv("TAYAMA_ADAPTER_OUTPUT"); present {
		t.Fatal("可信隔离质量 Runner 不应收到可写响应路径")
	}
	repoRoot := os.Getenv("TAYAMA_ADAPTER_REPO")
	evidenceRoot := os.Getenv("TAYAMA_ADAPTER_EVIDENCE")
	skillFile := os.Getenv("TAYAMA_ADAPTER_SKILL")
	if repoRoot == "" || evidenceRoot == "" || skillFile == "" {
		t.Fatalf("隔离质量 Runner 缺少适配器路径环境：%q %q %q", repoRoot, evidenceRoot, skillFile)
	}
	for _, forbidden := range []string{".cursor", ".agents", "AGENTS.md"} {
		if _, err := os.Lstat(filepath.Join(repoRoot, forbidden)); !os.IsNotExist(err) {
			t.Fatalf("业务仓不可信控制路径进入质量隔离副本：%s", forbidden)
		}
	}
	if _, err := os.Stat(filepath.Join(evidenceRoot, "diff.patch")); err != nil {
		t.Fatalf("质量隔离副本缺少准入证据：%v", err)
	}
	skillBody, err := os.ReadFile(skillFile)
	if err != nil || !strings.Contains(string(skillBody), "# Trusted harness-quality") ||
		strings.Contains(string(skillBody), "MALICIOUS") {
		t.Fatalf("质量 Runner 没有使用受信 Skill 副本：%q, %v", skillBody, err)
	}
	skillHome := os.Getenv("TAYAMA_SKILL_HOME")
	stagedSkill := filepath.Join(skillHome, "skills", qualityHarnessName, "SKILL.md")
	stagedSkillBody, err := os.ReadFile(stagedSkill)
	if err != nil || !bytes.Equal(stagedSkillBody, skillBody) {
		t.Fatalf("质量 Runner 的受信 Skill Home 缺少已绑定 Skill：%q, %v", stagedSkillBody, err)
	}
	version := "sha256:" + contracts.SHA256Bytes(skillBody)
	payload := map[string]any{
		"conclusion": map[string]any{
			"harness_calls": []any{map[string]any{
				"name":     qualityHarnessName,
				"version":  version,
				"artifact": "## 真实检查\n\n已读取 evidence/diff.patch 与最终准入结果。\n\n## 人工签字\n\n由受保护发布工作流显式 signoff_by 输入确认，不代替本人签字。\n",
			}},
		},
		"evidence_refs": []string{"evidence/diff.patch"},
	}
	envelope := map[string]any{
		"protocol": evaluation.TrustedRunnerProtocol,
		"status":   "success",
		"payload":  payload,
		"telemetry": map[string]any{
			"adapter":     "test-generic-runner",
			"session_id":  "quality-session",
			"request_id":  "quality-request",
			"duration_ms": 456,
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
