package evaluation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunBacktestSuiteOwnsReportingAndBudgetAbort(t *testing.T) {
	t.Setenv("TAYAMA_AGENT_RUNNER", "")
	t.Setenv("TAYAMA_GRADER_RUNNER", "")
	root := t.TempDir()
	for _, name := range []string{"case-a", "case-b"} {
		directory := filepath.Join(root, name)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "case.yml"), []byte("expect:\n  status: PASS\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	budget := 1.0
	calls := 0
	report, err := RunBacktestSuite(BacktestOptions{
		CasesDir: root,
		Repeats:  1,
		Budget:   &budget,
	}, BacktestSuite{
		Agent: "sample",
		RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
			calls++
			if execution.Run != 1 || execution.Mode != "real" {
				t.Fatalf("共享编排传入的执行上下文不正确：%+v", execution)
			}
			return BacktestCaseResult{
				Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
				Outcome: AdapterOutcomePass,
				Cost:    &AdapterCost{Amount: 0.75, Currency: "USD"},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || report.Total != 2 || report.BudgetExceeded != 1 ||
		!report.Aborted || report.TotalCost["USD"] != 1.5 ||
		report.BudgetEnforcement != budgetEnforcementPostCase {
		t.Fatalf("共享回测未正确执行预算中止：%+v", report)
	}
}

func TestRunBacktestSuitePreservesNotRunWithoutBudgetMisclassification(t *testing.T) {
	tests := []struct {
		name        string
		budget      *float64
		budgetToken int64
		caseBudget  bool
	}{
		{name: "global USD budget", budget: floatPointer(1.0)},
		{name: "global Token budget", budgetToken: 100},
		{name: "case USD budget", caseBudget: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range []string{"case-a", "case-b"} {
				directory := filepath.Join(root, name)
				if err := os.MkdirAll(directory, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(
					filepath.Join(directory, "case.yml"),
					[]byte("expect:\n  status: PASS\n"), 0o644,
				); err != nil {
					t.Fatal(err)
				}
			}
			caseBudget := 1.0
			calls := 0
			report, err := RunBacktestSuite(BacktestOptions{
				CasesDir: root, Repeats: 1,
				Budget: test.budget, BudgetTokens: test.budgetToken,
			}, BacktestSuite{
				Agent: "sample",
				RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
					calls++
					result := BacktestCaseResult{
						Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
					}
					if test.caseBudget {
						amount := caseBudget
						result.CaseBudgetUSD = &amount
					}
					if execution.Name == "case-a" {
						result.Outcome = AdapterOutcomeNotRun
						result.Error = "未配置 Runner"
						result.ReviewReasons = []string{"保留原始诊断"}
						return result
					}
					result.Outcome = AdapterOutcomePass
					result.Cost = &AdapterCost{
						Amount: 0.5, Currency: "USD", Known: true,
						Usage: &AdapterUsage{InputTokens: 50, TotalTokens: 50},
					}
					return result
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 2 || report.Total != 2 || report.NotRun != 1 ||
				report.Passed != 1 || report.Partial != 0 ||
				report.BudgetExceeded != 0 || report.Aborted {
				t.Fatalf("NOT_RUN 被预算检查误判或中止了后续 Case：%+v", report)
			}
			first := report.Cases[0]
			if first.Outcome != AdapterOutcomeNotRun ||
				first.Error != "未配置 Runner" ||
				len(first.ReviewReasons) != 1 ||
				first.ReviewReasons[0] != "保留原始诊断" {
				t.Fatalf("NOT_RUN 的原始结果和错误未保留：%+v", first)
			}
			if report.Cases[1].Outcome != AdapterOutcomePass {
				t.Fatalf("后续独立 Case 没有继续执行：%+v", report.Cases[1])
			}
		})
	}
}

func TestRunBacktestSuiteEnforcesMeasuredTokenBudget(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"case-a", "case-b"} {
		directory := filepath.Join(root, name)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "case.yml"), []byte("expect:\n  status: PASS\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	report, err := RunBacktestSuite(BacktestOptions{
		CasesDir: root, Repeats: 1, BudgetTokens: 150,
	}, BacktestSuite{
		Agent: "sample",
		RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
			calls++
			return BacktestCaseResult{
				Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
				Outcome: AdapterOutcomePass,
				Cost: &AdapterCost{
					Currency: "USD", Source: "cursor-cli-stream-json",
					Usage: &AdapterUsage{InputTokens: 80, TotalTokens: 100},
				},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || report.Total != 2 || report.BudgetExceeded != 1 ||
		!report.Aborted || report.TotalTokens != 200 || report.UnmeteredRuns != 2 ||
		report.Cases[1].Outcome != "BUDGET_EXCEEDED" ||
		report.BudgetEnforcement != budgetEnforcementPostCase {
		t.Fatalf("共享回测未按实测 Token 预算中止：%+v", report)
	}
}

func floatPointer(value float64) *float64 {
	return &value
}

func TestRunBacktestSuiteAbortsWhenTokenTelemetryIsMissing(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"case-a", "case-b"} {
		directory := filepath.Join(root, name)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "case.yml"), []byte("expect:\n  status: PASS\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	report, err := RunBacktestSuite(BacktestOptions{
		CasesDir: root, Repeats: 1, BudgetTokens: 150,
	}, BacktestSuite{
		Agent: "sample",
		RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
			calls++
			return BacktestCaseResult{
				Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
				Outcome: AdapterOutcomePass,
				Cost:    &AdapterCost{Currency: "USD", Known: true, Source: "test"},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || report.Total != 2 || report.Partial != 1 || report.NotRun != 1 ||
		!report.Aborted || !strings.Contains(report.AbortReason, "Token 遥测缺失") ||
		report.Cases[1].Outcome != AdapterOutcomeNotRun ||
		!strings.Contains(report.Cases[1].Error, "Token 遥测缺失") {
		t.Fatalf("Token 遥测缺失后必须中止剩余 Case：%+v", report)
	}
}

func TestRunBacktestSuiteAbortsWhenUSDBudgetCannotBeVerified(t *testing.T) {
	tests := []struct {
		name     string
		cost     *AdapterCost
		wantText string
	}{
		{
			name:     "missing cost",
			wantText: "模型成本缺失",
		},
		{
			name: "unknown cost",
			cost: &AdapterCost{
				Amount: 0, Currency: "USD", Known: false, Source: "cursor-cli-stream-json",
				Usage: &AdapterUsage{InputTokens: 20, TotalTokens: 20},
			},
			wantText: "模型成本未计量",
		},
		{
			name:     "non-USD cost",
			cost:     &AdapterCost{Amount: 1, Currency: "CNY", Known: true, Source: "test"},
			wantText: "预算只支持 USD",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range []string{"case-a", "case-b"} {
				directory := filepath.Join(root, name)
				if err := os.MkdirAll(directory, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(directory, "case.yml"), []byte("expect:\n  status: PASS\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			budget := 1.0
			calls := 0
			report, err := RunBacktestSuite(BacktestOptions{
				CasesDir: root, Repeats: 1, Budget: &budget,
			}, BacktestSuite{
				Agent: "sample",
				RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
					calls++
					return BacktestCaseResult{
						Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
						Outcome: AdapterOutcomePass, Cost: test.cost,
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || report.Total != 2 || report.Partial != 1 || report.NotRun != 1 ||
				!report.Aborted || !strings.Contains(report.AbortReason, test.wantText) ||
				report.Cases[1].Outcome != AdapterOutcomeNotRun ||
				!strings.Contains(report.Cases[1].Error, test.wantText) {
				t.Fatalf("无法验证 USD 预算后必须中止剩余 Case：%+v", report)
			}
		})
	}
}

func TestRunBacktestSuiteAbortsWhenCaseUSDBudgetCannotBeVerified(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"case-a", "case-b"} {
		directory := filepath.Join(root, name)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(directory, "case.yml"),
			[]byte("expect:\n  status: PASS\n"), 0o644,
		); err != nil {
			t.Fatal(err)
		}
	}
	budget := 1.0
	calls := 0
	report, err := RunBacktestSuite(BacktestOptions{
		CasesDir: root, Repeats: 1,
	}, BacktestSuite{
		Agent: "sample",
		RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
			calls++
			return BacktestCaseResult{
				Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
				Outcome: AdapterOutcomePartial,
				Error:   "Case 模型成本未计量，无法验证美元预算",
				Cost: &AdapterCost{
					Amount: 0, Currency: "USD", Known: false,
					Source: CursorTelemetrySource,
					Usage:  &AdapterUsage{InputTokens: 20, TotalTokens: 20},
				},
				CaseBudgetUSD: &budget,
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || report.Total != 2 || report.Partial != 1 || report.NotRun != 1 ||
		!report.Aborted || !strings.Contains(report.AbortReason, "无法验证美元预算") ||
		report.Cases[1].Outcome != AdapterOutcomeNotRun {
		t.Fatalf("Case 美元预算无法验证后必须中止剩余运行：%+v", report)
	}
}

func TestRunBacktestSuiteLegacyCaseUSDBudgetRequiresTrustedCursorTokenBudget(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"case-a", "case-b"} {
		directory := filepath.Join(root, name)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(directory, "case.yml"),
			[]byte("expect:\n  status: PASS\n"), 0o644,
		); err != nil {
			t.Fatal(err)
		}
	}
	caseBudget := 1.0
	runSuite := func(t *testing.T, options BacktestOptions, cost *AdapterCost) (BacktestReport, int) {
		t.Helper()
		options.CasesDir = root
		options.Repeats = 1
		calls := 0
		report, err := RunBacktestSuite(options, BacktestSuite{
			Agent: "sample",
			RunCase: func(execution BacktestCaseExecution) BacktestCaseResult {
				calls++
				if execution.BudgetUSD != options.Budget ||
					execution.BudgetTokens != options.BudgetTokens {
					t.Fatalf("Case 执行上下文缺少 suite 预算：%+v", execution)
				}
				return BacktestCaseResult{
					Name: execution.Name, Run: execution.Run, Mode: execution.Mode,
					Outcome: AdapterOutcomePass, Cost: cost,
					CaseBudgetUSD: &caseBudget,
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return report, calls
	}

	t.Run("trusted Cursor usage with positive Token budget", func(t *testing.T) {
		report, calls := runSuite(
			t, BacktestOptions{BudgetTokens: 1000}, trustedCursorUnknownCost(),
		)
		if calls != 2 || report.Passed != 2 || report.Partial != 0 ||
			report.NotRun != 0 || report.BudgetExceeded != 0 || report.Aborted ||
			report.BudgetTokens != 1000 ||
			report.BudgetEnforcement != budgetEnforcementPostCase ||
			report.TotalTokens != 200 || report.UnmeteredRuns != 2 ||
			len(report.TotalCost) != 0 || len(report.Cases[0].Cost.Usage.ToolNames) != 1 {
			t.Fatalf("可信 Cursor Token 预算未正确豁免 Case 美元预算：%+v", report)
		}
	})

	t.Run("missing Token budget still rejects", func(t *testing.T) {
		report, calls := runSuite(t, BacktestOptions{}, trustedCursorUnknownCost())
		if calls != 1 || report.Total != 2 || report.Partial != 1 ||
			report.NotRun != 1 || !report.Aborted ||
			!strings.Contains(report.AbortReason, "无法验证美元预算") {
			t.Fatalf("没有 Token 预算时必须拒绝未知美元成本：%+v", report)
		}
	})

	t.Run("explicit USD budget still rejects", func(t *testing.T) {
		usdBudget := 1.0
		report, calls := runSuite(
			t, BacktestOptions{Budget: &usdBudget, BudgetTokens: 1000},
			trustedCursorUnknownCost(),
		)
		if calls != 1 || report.Total != 2 || report.Partial != 1 ||
			report.NotRun != 1 || !report.Aborted ||
			!strings.Contains(report.AbortReason, "无法验证美元预算") {
			t.Fatalf("显式 USD 预算不得豁免未知美元成本：%+v", report)
		}
	})

	t.Run("invalid Cursor usage still rejects", func(t *testing.T) {
		cost := trustedCursorUnknownCost()
		cost.Usage.TotalTokens = 0
		report, calls := runSuite(t, BacktestOptions{BudgetTokens: 1000}, cost)
		if calls != 1 || report.Total != 2 || report.Partial != 1 ||
			report.NotRun != 1 || !report.Aborted ||
			!strings.Contains(report.AbortReason, "无法验证美元预算") {
			t.Fatalf("无效 Token 遥测不得获得预算豁免：%+v", report)
		}
	})
}

func trustedCursorUnknownCost() *AdapterCost {
	return &AdapterCost{
		Amount: 0, Currency: "USD", Known: false,
		Source: CursorTelemetrySource,
		Usage: &AdapterUsage{
			InputTokens: 80, OutputTokens: 20, TotalTokens: 100,
			SessionID: "cursor-session", RequestID: "cursor-request",
			ToolCalls: 1, ToolNames: []string{"shell"},
		},
	}
}

func TestPrepareBacktestRuntimeRecordsRequestedModels(t *testing.T) {
	root := t.TempDir()
	cursorHome := filepath.Join(root, "cursor-home")
	skillDirectory := filepath.Join(cursorHome, "skills", "gate-agent")
	if err := os.MkdirAll(skillDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(skillDirectory, "SKILL.md"), []byte("# trusted skill\n"), 0o644,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CURSOR_HOME", cursorHome)
	t.Setenv(agentModelEnvironment, " DeepSeek V3.2 ")
	t.Setenv(advisorModelEnvironment, "deepseek-advisor")

	settings := backtestSettings{mode: "real", runner: "runner"}
	_, skillErr, runtimeMetadata, err := prepareBacktestRuntime(
		BacktestOptions{}, BacktestSuite{SkillName: "gate-agent"}, settings,
	)
	if err != nil || skillErr != nil {
		t.Fatalf("准备真实回测运行身份失败：err=%v skill=%v", err, skillErr)
	}
	for key, want := range map[string]string{
		"requested_model":                "DeepSeek V3.2",
		"requested_model_sha256":         ContentVersion("DeepSeek V3.2"),
		"requested_advisor_model":        "deepseek-advisor",
		"requested_advisor_model_sha256": ContentVersion("deepseek-advisor"),
	} {
		if got, _ := runtimeMetadata[key].(string); got != want {
			t.Fatalf("回测运行身份 %s=%q，期望 %q", key, got, want)
		}
	}

	reportFor := func(runtime map[string]any) BacktestReport {
		report := BacktestReport{
			Agent: "gate", Mode: "real", DatasetHash: "dataset",
			ScorerVersion: BacktestScorerVersion, Runtime: runtime,
			Environment: BacktestEnvironment(),
		}
		AttachBacktestVersions(
			&report, "adapter prompt", "grader prompt",
			[]string{"--runner-arg"}, []string{"--grader-arg"},
		)
		return report
	}
	first := reportFor(runtimeMetadata)
	t.Setenv(agentModelEnvironment, "other-model")
	_, _, changedRuntime, err := prepareBacktestRuntime(
		BacktestOptions{}, BacktestSuite{SkillName: "gate-agent"}, settings,
	)
	if err != nil {
		t.Fatal(err)
	}
	second := reportFor(changedRuntime)
	if first.ConfigHash == second.ConfigHash {
		t.Fatalf("请求模型变化后回测配置哈希未变化：%s", first.ConfigHash)
	}
}

func TestRunBacktestSuiteRejectsSymlinkedCaseDefinition(t *testing.T) {
	requireEvaluationSymlinkSupport(t)
	root := t.TempDir()
	directory := filepath.Join(root, "case-a")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "case.yml")
	if err := os.WriteFile(outside, []byte("expect:\n  status: PASS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, "case.yml")); err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err := RunBacktestSuite(BacktestOptions{CasesDir: root, Repeats: 1}, BacktestSuite{
		Agent: "sample",
		RunCase: func(BacktestCaseExecution) BacktestCaseResult {
			calls++
			return BacktestCaseResult{}
		},
	})
	if err == nil || !strings.Contains(err.Error(), "没有 case.yml") || calls != 0 {
		t.Fatalf("符号链接 Case 定义未被拒绝：err=%v calls=%d", err, calls)
	}
}
