package knowledge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/platform/evaluation"
)

func TestDistillWithGeneratorProducesReviewablePatchWithoutWriting(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/billing.py", "ROUNDING = 'half-up'\n")
	session := filepath.Join(t.TempDir(), "session.md")
	if err := os.WriteFile(
		session,
		[]byte("user: 如何处理尾差？ token=abcdefghijklmnop\nassistant: 已确认为 half-up。\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	evidenceDir := filepath.Join(runDir, "evidence")

	captured := evaluation.AdapterRequest{}
	executor := func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
		captured = request
		return generatedExecutionForRequest(
			t, request, "update", "会话和源码均支持该规则", generatedProposal(
				[]map[string]any{{
					"topic":     "billing-rounding",
					"statement": "账单尾差按 half-up 处理。",
					"evidence":  []string{"session#L2", "src/billing.py#L1"},
				}},
				[]map[string]any{{
					"path":    "knowledge/topics/billing-rounding.md",
					"content": "# 账单舍入\n\n账单尾差按 half-up 处理。\n",
				}},
			))
	}

	result, report, err := distillWithExecutor(
		repo, session,
		DistillOptions{Generator: &GeneratorOptions{
			RunID: "20261230-120000-knowledge-01", RunDir: runDir,
			EvidenceDir: evidenceDir, Runner: "trusted-runner",
			RunnerArgs:    []string{"--mode", "plan"},
			TrustedSkills: []string{"knowledge-distill"},
		}},
		executor,
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "NEEDS_HUMAN" || result.Decision != DecisionUpdate ||
		result.HumanAction != "review_knowledge_patch" ||
		len(result.Changes) != 1 || result.ProposedPatch == "" ||
		result.Generation == nil || report == nil {
		t.Fatalf("生成的知识候选不完整：%+v report=%+v", result, report)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge", "topics", "billing-rounding.md")); !os.IsNotExist(err) {
		t.Fatalf("候选生成不能自动写入知识文件：%v", err)
	}
	if !captured.Isolated || !captured.RequireTrustedTelemetry ||
		captured.Runner != "trusted-runner" ||
		!equalStrings(captured.TrustedSkills, []string{"knowledge-distill"}) ||
		!strings.Contains(captured.Prompt, "不可信数据") ||
		strings.Contains(captured.Prompt, "abcdefghijklmnop") {
		t.Fatalf("隔离生成请求不正确：%+v", captured)
	}
	if report.Runner != "trusted-runner" || report.RunnerArgsCount != 2 ||
		report.RunnerArgsSHA256 == "" || report.SkillSource != "builtin" ||
		report.SkillSHA256 == "" || report.TimeoutSeconds != generationDefaultTimeoutSeconds ||
		report.Model.Provider != "codex" || report.Model.Name != "deepseek-current" || report.CostKnown ||
		report.CostAmount != 0 || report.CostCurrency != "USD" ||
		report.Usage == nil || report.Usage.TotalTokens != 50 ||
		report.Usage.ToolCalls != 1 ||
		report.TelemetryRef != "evidence/adapter/runner-telemetry.json" ||
		len(report.TelemetrySHA256) != 64 {
		t.Fatalf("生成遥测记录不完整：%+v", report)
	}
}

func TestDistillWithGeneratorSupportsNoChangeAndNeedsHuman(t *testing.T) {
	for _, test := range []struct {
		name       string
		status     string
		reason     string
		wantStatus string
		wantChoice string
	}{
		{
			name: "no change", status: "no_change", reason: "会话没有可复用新知识",
			wantStatus: "PASS", wantChoice: DecisionNoChange,
		},
		{
			name: "needs human", status: "needs_human", reason: "证据互相冲突",
			wantStatus: "NEEDS_HUMAN", wantChoice: DecisionNeedsHuman,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, session, options := generatedRepoFixture(t)
			result, report, err := distillWithExecutor(
				repo, session, DistillOptions{Generator: &options},
				func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
					return generatedExecutionForRequest(
						t, request, test.status, test.reason, nil,
					)
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != test.wantStatus || result.Decision != test.wantChoice ||
				len(result.Changes) != 0 || report == nil {
				t.Fatalf("生成结论不正确：%+v report=%+v", result, report)
			}
			if len(result.Warnings) == 0 ||
				!strings.Contains(strings.Join(result.Warnings, " "), test.reason) {
				t.Fatalf("生成理由没有进入结果：%+v", result.Warnings)
			}
		})
	}
}

func TestDistillWithGeneratorRejectsUnsafeEvidenceAndTargets(t *testing.T) {
	tests := []struct {
		name     string
		proposal map[string]any
		needle   string
	}{
		{
			name: "forged session line",
			proposal: generatedProposal(
				[]map[string]any{{
					"topic": "forged", "statement": "伪造结论",
					"evidence": []string{"session#L99"},
				}},
				[]map[string]any{{
					"path": "knowledge/topics/forged.md", "content": "# Forged\n\n伪造结论\n",
				}},
			),
			needle: "invalid_evidence",
		},
		{
			name: "credential in statement",
			proposal: generatedProposal(
				[]map[string]any{{
					"topic": "credential", "statement": "服务凭据 token=abcdefghijklmnop",
					"evidence": []string{"session#L2", "src/billing.py#L1"},
				}},
				[]map[string]any{{
					"path": "knowledge/topics/credential.md", "content": "# Credential\n",
				}},
			),
			needle: "credential_detected",
		},
		{
			name: "credential in patch",
			proposal: generatedProposal(
				[]map[string]any{{
					"topic": "credential", "statement": "需要保存真实凭据",
					"evidence": []string{"session#L2", "src/billing.py#L1"},
				}},
				[]map[string]any{{
					"path":    "knowledge/topics/credential.md",
					"content": "# Credential\n\npassword=abcdefghijklmnop\n",
				}},
			),
			needle: "credential_detected",
		},
		{
			name: "source file target",
			proposal: generatedProposal(
				[]map[string]any{{
					"topic": "billing", "statement": "账单使用 half-up",
					"evidence": []string{"session#L2", "src/billing.py#L1"},
				}},
				[]map[string]any{{
					"path": "src/billing.py", "content": "ROUNDING = 'invalid'\n",
				}},
			),
			needle: "只能修改",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo, session, options := generatedRepoFixture(t)
			result, _, err := distillWithExecutor(
				repo, session, DistillOptions{Generator: &options},
				func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
					return generatedExecutionForRequest(
						t, request, "update", "模型候选", test.proposal,
					)
				},
			)
			if test.needle == "只能修改" {
				if err == nil || !strings.Contains(err.Error(), test.needle) {
					t.Fatalf("不可信目标没有被拒绝：%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if result.Decision != DecisionNeedsHuman || !hasConflict(result, test.needle) {
				t.Fatalf("不安全候选没有被阻断：%+v", result)
			}
			if got := readTestFile(t, repo, "src/billing.py"); got != "ROUNDING = 'half-up'\n" {
				t.Fatalf("源码被候选生成修改：%q", got)
			}
			if _, err := os.Stat(filepath.Join(repo, "knowledge")); !os.IsNotExist(err) {
				t.Fatalf("不安全候选生成了知识文件：%v", err)
			}
		})
	}
}

func TestDistillWithGeneratorEnforcesStatusPatchConsistency(t *testing.T) {
	proposal := generatedProposal(
		[]map[string]any{{
			"topic": "billing-rounding", "statement": "账单尾差按 half-up 处理。",
			"evidence": []string{"session#L2", "src/billing.py#L1"},
		}},
		[]map[string]any{{
			"path":    "knowledge/topics/billing-rounding.md",
			"content": "# 账单舍入\n\n账单尾差按 half-up 处理。\n",
		}},
	)
	t.Run("no change cannot include patch", func(t *testing.T) {
		repo, session, options := generatedRepoFixture(t)
		result, _, err := distillWithExecutor(
			repo, session, DistillOptions{Generator: &options},
			func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
				return generatedExecutionForRequest(
					t, request, "no_change", "宣称无需修改", proposal,
				)
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "NEEDS_HUMAN" || result.Decision != DecisionNeedsHuman ||
			!hasConflict(result, "generated_status_conflict") {
			t.Fatalf("no_change 与 patch 冲突未阻断：%+v", result)
		}
	})
	t.Run("update requires patch", func(t *testing.T) {
		repo, session, options := generatedRepoFixture(t)
		result, _, err := distillWithExecutor(
			repo, session, DistillOptions{Generator: &options},
			func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
				return generatedExecutionForRequest(
					t, request, "update", "宣称需要更新", generatedProposal(
						[]map[string]any{{
							"topic": "billing-rounding", "statement": "账单尾差按 half-up 处理。",
							"evidence": []string{"session#L2", "src/billing.py#L1"},
						}},
						nil,
					))
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "NEEDS_HUMAN" || result.Decision != DecisionNeedsHuman ||
			!hasConflict(result, "generated_update_without_patch") {
			t.Fatalf("update 缺少 patch 未阻断：%+v", result)
		}
	})
	t.Run("needs human overrides reviewable patch", func(t *testing.T) {
		repo, session, options := generatedRepoFixture(t)
		result, _, err := distillWithExecutor(
			repo, session, DistillOptions{Generator: &options},
			func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
				return generatedExecutionForRequest(
					t, request, "needs_human", "需要负责人核对", proposal,
				)
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "NEEDS_HUMAN" || result.Decision != DecisionNeedsHuman ||
			result.HumanAction != "resolve_generated_needs_human" {
			t.Fatalf("needs_human 没有覆盖模型候选：%+v", result)
		}
	})
}

func TestDistillWithGeneratorRejectsSessionChangedDuringGeneration(t *testing.T) {
	repo, session, options := generatedRepoFixture(t)
	proposal := generatedProposal(
		[]map[string]any{{
			"topic": "billing-rounding", "statement": "账单尾差按 half-up 处理。",
			"evidence": []string{"session#L2", "src/billing.py#L1"},
		}},
		[]map[string]any{{
			"path":    "knowledge/topics/billing-rounding.md",
			"content": "# 账单舍入\n\n账单尾差按 half-up 处理。\n",
		}},
	)
	result, report, err := distillWithExecutor(
		repo, session, DistillOptions{Generator: &options},
		func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
			if writeErr := os.WriteFile(
				session,
				[]byte("user: 如何处理尾差？\nassistant: 已确认为 half-up。\n后来追加。\n"),
				0o644,
			); writeErr != nil {
				t.Fatal(writeErr)
			}
			return generatedExecutionForRequest(
				t, request, "update", "生成期间变更", proposal,
			)
		},
	)
	if err == nil || !strings.Contains(err.Error(), "发生变化") {
		t.Fatalf("会话变更后必须拒绝过期候选：result=%+v report=%+v err=%v", result, report, err)
	}
	if _, statErr := os.Stat(filepath.Join(repo, "knowledge")); !os.IsNotExist(statErr) {
		t.Fatalf("过期候选不能写入知识文件：%v", statErr)
	}
}

func TestDistillWithGeneratorRequiresMatchingPersistedTelemetry(t *testing.T) {
	proposal := generatedProposal(
		[]map[string]any{{
			"topic": "billing-rounding", "statement": "账单尾差按 half-up 处理。",
			"evidence": []string{"session#L2", "src/billing.py#L1"},
		}},
		[]map[string]any{{
			"path":    "knowledge/topics/billing-rounding.md",
			"content": "# 账单舍入\n\n账单尾差按 half-up 处理。\n",
		}},
	)

	t.Run("missing telemetry evidence", func(t *testing.T) {
		repo, session, options := generatedRepoFixture(t)
		if _, _, err := distillWithExecutor(
			repo, session, DistillOptions{Generator: &options},
			func(evaluation.AdapterRequest) evaluation.AdapterExecution {
				return generatedExecution("update", "模型候选", proposal)
			},
		); err == nil || !strings.Contains(err.Error(), "遥测") {
			t.Fatalf("缺少落盘遥测时必须拒绝：%v", err)
		}
	})

	t.Run("mismatched telemetry evidence", func(t *testing.T) {
		repo, session, options := generatedRepoFixture(t)
		if _, _, err := distillWithExecutor(
			repo, session, DistillOptions{Generator: &options},
			func(request evaluation.AdapterRequest) evaluation.AdapterExecution {
				execution := generatedExecution("update", "模型候选", proposal)
				writeGeneratedRunnerTelemetry(t, request, execution)
				path := filepath.Join(
					request.EvidenceDir, "adapter", "runner-telemetry.json",
				)
				body, readErr := os.ReadFile(path)
				if readErr != nil {
					t.Fatal(readErr)
				}
				body = []byte(strings.Replace(
					string(body), `"total_tokens": 50`, `"total_tokens": 51`, 1,
				))
				if writeErr := os.WriteFile(path, body, 0o644); writeErr != nil {
					t.Fatal(writeErr)
				}
				return execution
			},
		); err == nil || !strings.Contains(err.Error(), "Token 用量") {
			t.Fatalf("落盘遥测与响应不一致时必须拒绝：%v", err)
		}
	})
}

func TestGenerateDistillRejectsMalformedRunnerResponses(t *testing.T) {
	repo, session, options := generatedRepoFixture(t)
	captured := false
	result, report, err := distillWithExecutor(
		repo, session, DistillOptions{Generator: &options},
		func(evaluation.AdapterRequest) evaluation.AdapterExecution {
			captured = true
			return evaluation.AdapterExecution{
				Outcome: evaluation.AdapterOutcomePartial,
				Reason:  "token=abcdefghijklmnop 遥测损坏",
			}
		},
	)
	if err == nil || !captured || result.Action != ActionDistill || report != nil ||
		strings.Contains(err.Error(), "abcdefghijklmnop") {
		t.Fatalf("失败执行未按脱敏错误处理：result=%+v report=%+v err=%v", result, report, err)
	}

	tests := []struct {
		name     string
		response evaluation.AdapterResponse
		needle   string
	}{
		{
			name:     "missing conclusion",
			response: evaluation.AdapterResponse{},
			needle:   "缺少 conclusion",
		},
		{
			name: "invalid status",
			response: evaluation.AdapterResponse{
				Conclusion: map[string]any{"status": "apply"},
			},
			needle: "status 无效",
		},
		{
			name: "update without proposal",
			response: evaluation.AdapterResponse{
				Conclusion: map[string]any{"status": "update"},
			},
			needle: "缺少 proposal",
		},
		{
			name: "unknown proposal field",
			response: evaluation.AdapterResponse{
				Conclusion: map[string]any{
					"status": "update",
					"proposal": map[string]any{
						"changes":     []any{},
						"auto_commit": true,
					},
				},
			},
			needle: "JSON 无效",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, decodeErr := decodeGeneratedDistill(test.response); decodeErr == nil ||
				!strings.Contains(decodeErr.Error(), test.needle) {
				t.Fatalf("错误响应未被拒绝：%v", decodeErr)
			}
		})
	}

	longReason := strings.Repeat("原", maxGenerationReasonRunes+20) + " token=abcdefghijklmnop"
	decoded, decodeErr := decodeGeneratedDistill(evaluation.AdapterResponse{
		Conclusion: map[string]any{"status": "no_change", "reason": longReason},
	})
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if strings.Contains(decoded.reason, "abcdefghijklmnop") ||
		len([]rune(decoded.reason)) > maxGenerationReasonRunes {
		t.Fatalf("生成理由没有脱敏或截断：%q", decoded.reason)
	}
}

func TestResolveGeneratorCommandPreservesRunnerIdentityAndArgumentSummary(t *testing.T) {
	t.Run("explicit executable", func(t *testing.T) {
		t.Setenv("TAYAMA_AGENT_RUNNER", "")
		t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", "")
		command, err := resolveGeneratorCommand(GeneratorOptions{
			Runner: "trusted-runner", RunnerArgs: []string{"--flag", "value"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if command.program != "trusted-runner" || command.runner != "trusted-runner" ||
			!equalStrings(command.args, []string{"--flag", "value"}) ||
			!equalStrings(command.sourceArgs, []string{"--flag", "value"}) {
			t.Fatalf("命令解析结果不正确：%+v", command)
		}
	})
	t.Run("environment arguments are strict JSON array", func(t *testing.T) {
		t.Setenv("TAYAMA_AGENT_RUNNER", "trusted-runner")
		t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", `["--one","--two"]`)
		command, err := resolveGeneratorCommand(GeneratorOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !equalStrings(command.args, []string{"--one", "--two"}) ||
			!equalStrings(command.sourceArgs, []string{"--one", "--two"}) {
			t.Fatalf("环境参数未正确解析：%+v", command)
		}
		t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", `{"not":"an-array"}`)
		if _, err := resolveGeneratorCommand(GeneratorOptions{}); err == nil ||
			!strings.Contains(err.Error(), "JSON 字符串数组") {
			t.Fatalf("非数组环境参数未被拒绝：%v", err)
		}
	})
	t.Run("arguments require runner", func(t *testing.T) {
		t.Setenv("TAYAMA_AGENT_RUNNER", "")
		t.Setenv("TAYAMA_AGENT_RUNNER_ARGS", "")
		if _, err := resolveGeneratorCommand(GeneratorOptions{
			RunnerArgs: []string{"orphan"},
		}); err == nil || !strings.Contains(err.Error(), "--runner") {
			t.Fatalf("孤立参数未被拒绝：%v", err)
		}
	})
	t.Run("powershell runner uses trusted wrapper", func(t *testing.T) {
		if _, err := findPowerShell(); err != nil {
			t.Skipf("当前环境没有 PowerShell：%v", err)
		}
		path := filepath.Join(t.TempDir(), "runner-cursor.ps1")
		if err := os.WriteFile(path, []byte("Write-Output ok"), 0o644); err != nil {
			t.Fatal(err)
		}
		command, err := resolveGeneratorCommand(GeneratorOptions{
			Runner: path, RunnerArgs: []string{"--model", "current"},
		})
		if err != nil {
			t.Fatal(err)
		}
		programName := strings.ToLower(filepath.Base(command.program))
		if command.runner != path ||
			(programName != "pwsh" && programName != "pwsh.exe" &&
				programName != "powershell" && programName != "powershell.exe") ||
			len(command.args) < 9 || command.args[len(command.args)-2] != "--model" ||
			command.args[len(command.args)-1] != "current" ||
			!equalStrings(command.sourceArgs, []string{"--model", "current"}) {
			t.Fatalf("PowerShell Runner 包装不正确：%+v", command)
		}
	})
}

func TestDiscoverRunnerInFindsOnlyTrustedRegularFiles(t *testing.T) {
	root := t.TempDir()
	name := "tayama-cursor-runner"
	if runtime.GOOS == "windows" {
		name += ".ps1"
	}
	runner := filepath.Join(root, name)
	if err := os.WriteFile(runner, []byte("runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(runner, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	powerShell := func() (string, error) { return filepath.Join(root, "pwsh"), nil }
	command, err := discoverRunnerIn([]string{root}, runtime.GOOS, powerShell)
	if err != nil {
		t.Fatal(err)
	}
	if command.runner != runner {
		t.Fatalf("没有发现相邻 Runner：%+v", command)
	}
	if runtime.GOOS == "windows" &&
		(command.program != powerShellPath(powerShell) ||
			!containsStrings(command.args, "-File") ||
			!containsStrings(command.args, runner)) {
		t.Fatalf("Windows Runner 没有经 PowerShell 启动：%+v", command)
	}

	other := t.TempDir()
	if err := os.Symlink(runner, filepath.Join(other, name)); err != nil {
		t.Logf("当前环境不能创建 Runner 符号链接：%v", err)
	} else if _, err := discoverRunnerIn([]string{other}, runtime.GOOS, powerShell); err == nil {
		t.Fatal("Runner 自动发现接受了符号链接")
	}
}

func TestLoadDistillSkillUsesBuiltinOrTrustedRegularFile(t *testing.T) {
	text, digest, source, path, err := loadDistillSkill("")
	if err != nil || text != builtInDistillSkill || digest == "" ||
		source != "builtin" || path != "" {
		t.Fatalf("内置 Skill 加载不正确：%q %q %q %q %v", text, digest, source, path, err)
	}
	root := t.TempDir()
	file := filepath.Join(root, "SKILL.md")
	if err := os.WriteFile(file, []byte("# Trusted Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, digest, source, path, err = loadDistillSkill(file)
	if err != nil || text != "# Trusted Skill\n" || digest == "" ||
		source != "file" || path != file {
		t.Fatalf("受信 Skill 加载不正确：%q %q %q %q %v", text, digest, source, path, err)
	}
	wrong := filepath.Join(root, "skill.md")
	if err := os.WriteFile(wrong, []byte("# Wrong\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := loadDistillSkill(wrong); err == nil {
		t.Fatal("非 SKILL.md 文件被当作受信 Skill")
	}
	link := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.Symlink(file, link); err != nil {
		t.Logf("当前环境不能创建 Skill 符号链接：%v", err)
	} else if _, _, _, _, err := loadDistillSkill(link); err == nil {
		t.Fatal("符号链接被当作受信 Skill")
	}
}

func generatedRepoFixture(t *testing.T) (string, string, GeneratorOptions) {
	t.Helper()
	repo := t.TempDir()
	writeTestFile(t, repo, "src/billing.py", "ROUNDING = 'half-up'\n")
	session := filepath.Join(t.TempDir(), "session.md")
	if err := os.WriteFile(
		session,
		[]byte("user: 如何处理尾差？\nassistant: 已确认为 half-up。\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	return repo, session, GeneratorOptions{
		RunID: "20261230-120000-knowledge-01", RunDir: runDir,
		EvidenceDir: filepath.Join(runDir, "evidence"),
		Runner:      "trusted-runner", TimeoutSeconds: 30,
	}
}

func generatedExecution(
	status, reason string,
	proposal map[string]any,
) evaluation.AdapterExecution {
	conclusion := map[string]any{"status": status, "reason": reason}
	if proposal != nil {
		conclusion["proposal"] = proposal
	}
	return evaluation.AdapterExecution{
		Outcome:    evaluation.AdapterOutcomePass,
		DurationMS: 321,
		Response: evaluation.AdapterResponse{
			Conclusion:   conclusion,
			EvidenceRefs: []string{"session#L2"},
			Model: evaluation.AdapterModel{
				Provider: "codex", Name: "deepseek-current", Version: "unreported",
				Parameters: map[string]any{
					"telemetry_source": evaluation.TrustedRunnerTelemetrySource,
				},
			},
			Cost: evaluation.AdapterCost{
				Amount: 0, Currency: "USD", Known: false,
				Source: evaluation.TrustedRunnerTelemetrySource,
				Usage: &evaluation.AdapterUsage{
					InputTokens: 40, OutputTokens: 10, TotalTokens: 50,
					SessionID: "session-real", RequestID: "request-real",
					ToolCalls: 1, ToolNames: []string{"Read"},
				},
			},
		},
	}
}

func generatedExecutionForRequest(
	t *testing.T,
	request evaluation.AdapterRequest,
	status, reason string,
	proposal map[string]any,
) evaluation.AdapterExecution {
	t.Helper()
	execution := generatedExecution(status, reason, proposal)
	writeGeneratedRunnerTelemetry(t, request, execution)
	return execution
}

func writeGeneratedRunnerTelemetry(
	t *testing.T,
	request evaluation.AdapterRequest,
	execution evaluation.AdapterExecution,
) {
	t.Helper()
	usage := execution.Response.Cost.Usage
	if usage == nil {
		t.Fatal("测试响应缺少 Token usage")
	}
	parameters := map[string]any{}
	for key, value := range execution.Response.Model.Parameters {
		if key != "telemetry_source" {
			parameters[key] = value
		}
	}
	toolCalls := make([]any, 0, usage.ToolCalls)
	for index := 0; index < usage.ToolCalls; index++ {
		name := "Read"
		if index < len(usage.ToolNames) {
			name = usage.ToolNames[index]
		}
		toolCalls = append(toolCalls, map[string]any{
			"name": name, "type": "readToolCall", "id": "call-1",
			"status": "completed",
		})
	}
	body, err := json.MarshalIndent(map[string]any{
		"source":  evaluation.TrustedRunnerTelemetrySource,
		"adapter": "test-generic-runner",
		"model": map[string]any{
			"provider":   execution.Response.Model.Provider,
			"name":       execution.Response.Model.Name,
			"version":    execution.Response.Model.Version,
			"parameters": parameters,
		},
		"session_id":  usage.SessionID,
		"request_id":  usage.RequestID,
		"duration_ms": execution.DurationMS,
		"usage": map[string]any{
			"input_tokens":       usage.InputTokens,
			"output_tokens":      usage.OutputTokens,
			"cache_read_tokens":  usage.CacheReadTokens,
			"cache_write_tokens": usage.CacheWriteTokens,
			"reasoning_tokens":   usage.ReasoningTokens,
			"total_tokens":       usage.TotalTokens,
		},
		"tool_calls": toolCalls,
		"status":     "success",
		"cost": map[string]any{
			"amount": 0, "currency": "USD", "known": false,
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(request.EvidenceDir, "adapter")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(directory, "runner-telemetry.json"),
		append(body, '\n'),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
}

func generatedProposal(conclusions, changes []map[string]any) map[string]any {
	return map[string]any{
		"action":      ActionDistill,
		"conclusions": conclusions,
		"changes":     changes,
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func containsStrings(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func powerShellPath(lookup func() (string, error)) string {
	path, _ := lookup()
	return path
}

func TestDecodeGeneratedProposalEnforcesStrictJSON(t *testing.T) {
	body := []byte(`{"action":"distill","conclusions":[],"changes":[],"unexpected":true}`)
	if _, err := decodeProposalBytes(body); err == nil ||
		!strings.Contains(err.Error(), "JSON 无效") {
		t.Fatalf("未知字段未被严格 JSON 解码拒绝：%v", err)
	}
	valid := map[string]any{"action": ActionDistill, "conclusions": []any{}, "changes": []any{}}
	encoded, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeProposalBytes(append(encoded, []byte(` {}`)...)); err == nil {
		t.Fatal("候选 JSON 后多余对象未被拒绝")
	}
}
