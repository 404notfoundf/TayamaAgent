package gate

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/gate-agent/internal/testutil"
	"tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
)

func gateAdapterCase(t *testing.T) (string, string) {
	t.Helper()
	installTestHarnessSkills(t, "expert-reviewer", "harness-quality", "arch-review")
	useCaseToolPath(t)
	_, file, _, _ := runtime.Caller(0)
	module := filepath.Join(filepath.Dir(file), "..")
	source := filepath.Join(module, "cases", "percent-semantics")
	root := filepath.Join(t.TempDir(), "cases")
	if err := copyCaseDir(source, filepath.Join(root, "percent-semantics")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "percent-semantics", "review.json")); err != nil {
		t.Fatal(err)
	}
	if err := contracts.WriteIntegrityManifest(filepath.Join(root, "percent-semantics")); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(module, "skills", "gate-agent", "SKILL.md")
}

func gateAdapterRunner(t *testing.T, response map[string]any, promptNeedle string) (string, []string) {
	t.Helper()
	return gateAdapterRunnerWithGrade(t, response, gateGraderResponse(), promptNeedle)
}

func gateAdapterRunnerWithGrade(t *testing.T, response, grade map[string]any, promptNeedle string) (string, []string) {
	t.Helper()
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(body)
	gradeBody, err := json.Marshal(grade)
	if err != nil {
		t.Fatal(err)
	}
	encodedGrade := base64.StdEncoding.EncodeToString(gradeBody)
	tool := installGateTestTool(t)
	return tool, []string{
		"-test.run=^TestGateToolHelper$", "--", "adapter", encoded, encodedGrade, promptNeedle,
	}
}

func gateAdapterResponse() map[string]any {
	return map[string]any{
		"conclusion": map[string]any{
			"summary": "审查了 discount 的百分比语义",
			"findings": []any{map[string]any{
				"severity": "HIGH", "file": "src/price.py", "line": 3,
				"summary": "percent=15 会按 15 倍计算", "root_cause": "百分比未换算",
				"evidence": "函数说明写明 15 表示 15%，计算时没有除以 100；现有单测只覆盖 0",
				"before":   "return amount * percent", "after": "return amount * percent / 100",
				"suggestion": "恢复除以 100", "verify": "补充 percent=15 的单测并复跑门禁",
				"scope": "incremental",
			}},
			"previous":      []any{},
			"harness_calls": []any{},
		},
		"evidence_refs": []any{"evidence/diff.patch"},
		"model": map[string]any{
			"provider": "test", "name": "gate-adapter", "version": "1",
			"parameters": map[string]any{"temperature": 0},
		},
		"cost": map[string]any{
			"amount": 0.25, "currency": "USD", "source": "runner-telemetry",
		},
	}
}

func gateGraderResponse() map[string]any {
	return map[string]any{
		"criteria": []any{
			map[string]any{"id": "high-finding", "score": 1, "reason": "HIGH 语义命中"},
			map[string]any{"id": "verification", "score": 1, "reason": "验证步骤正确"},
		},
		"evidence_refs": []any{"evidence/diff.patch"},
		"model": map[string]any{
			"provider": "test", "name": "gate-grader", "version": "1",
			"parameters": map[string]any{"temperature": 0},
		},
		"cost": map[string]any{"amount": 0.25, "currency": "USD"},
	}
}

func TestRealGateBacktest(t *testing.T) {
	cases, skill := gateAdapterCase(t)
	runner, args := gateAdapterRunner(t, gateAdapterResponse(), "门禁 Agent")
	report, err := BacktestWithOptions(evaluation.BacktestOptions{
		CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
		TimeoutSeconds: 30, BudgetTokens: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Mode != "real" || !report.QualityEligible || report.Passed != 3 ||
		report.RunsPerCase != 3 || report.ScoredRuns != 3 || report.MeanScore != 1 ||
		len(report.Cases) != 3 || len(report.CaseSummaries) != 1 ||
		report.CaseSummaries[0].BestScore != 1 || report.CaseSummaries[0].WorstScore != 1 ||
		report.CaseSummaries[0].ScoreStdDev != 0 || report.Cases[0].Score == nil ||
		report.Cases[0].GraderModel == nil ||
		report.Cases[0].GraderModel.Name != "gate-grader" ||
		report.Cases[0].Model == nil ||
		report.Cases[0].Model.Name != "gate-adapter" ||
		report.Cases[0].Advisor == nil ||
		report.Cases[0].Advisor.Status != "completed" ||
		!report.Cases[0].SemanticReview || len(report.Cases[0].GraderEvidenceRefs) == 0 ||
		len(report.TotalCost) != 0 || report.UnmeteredRuns != 3 ||
		report.TotalTokens != 120 || report.BudgetTokens != 10000 ||
		report.BudgetEnforcement != "post_case" ||
		report.Cases[0].Cost == nil || report.Cases[0].Cost.CostKnown() ||
		report.Cases[0].CaseBudgetUSD == nil {
		t.Fatalf("真实适配器回测结果不正确：cost=%v total=%v advisor=%+v report=%+v",
			report.Cases[0].Cost, report.TotalCost, report.Cases[0].Advisor, report)
	}
	if !strings.HasPrefix(report.ConfigHash, "sha256:") ||
		!strings.HasPrefix(report.Versions.SkillVersion, "sha256:") ||
		report.Versions.PromptVersion == "" || report.Versions.GraderPromptVersion == "" ||
		report.Versions.GraderVersion != "scorer:3" || report.GitCommit == "" ||
		report.Environment["timeout_seconds"] != float64(30) {
		t.Fatalf("真实回测缺少版本与配置身份：%+v", report)
	}
}

func TestBacktestMarksMissingCaseEvidenceNotRun(t *testing.T) {
	cases, _ := gateAdapterCase(t)
	if err := os.Remove(filepath.Join(cases, "percent-semantics", "grade.json")); err != nil {
		t.Fatal(err)
	}
	report, err := BacktestFixture(cases, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 1 || report.NotRun != 1 || report.ScoredRuns != 0 ||
		len(report.Cases) != 1 || !strings.Contains(report.Cases[0].Error, "完整性校验失败") {
		t.Fatalf("证据缺失的 Case 应记 NOT_RUN：%+v", report)
	}
}

func TestRealGateBacktestFailures(t *testing.T) {
	t.Run("missing runner is not run", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		report, err := BacktestWithOptions(evaluation.BacktestOptions{CasesDir: cases, SkillFile: skill})
		if err != nil {
			t.Fatal(err)
		}
		if report.NotRun != 3 || report.Passed != 0 {
			t.Fatalf("未配置执行器应为 NOT_RUN：%+v", report)
		}
	})

	t.Run("missing fields are partial", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		response := gateAdapterResponse()
		delete(response, "cost")
		runner, args := gateAdapterRunner(t, response, "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.Partial != 1 || report.NotRun != 2 || !report.Aborted || report.Passed != 0 {
			t.Fatalf("缺少成本契约应为 PARTIAL：%+v", report)
		}
	})

	t.Run("self-reported required harness is partial", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		response := gateAdapterResponse()
		response["conclusion"].(map[string]any)["harness_calls"] = expertReviewHarness()
		runner, args := gateAdapterRunner(t, response, "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.Partial != 1 || report.Passed != 0 ||
			report.Cases[0].ActualStatus != "PARTIAL" {
			t.Fatalf("主模型自报必需 Harness 必须保持 PARTIAL：%+v", report)
		}
	})

	t.Run("budget overrun is explicit", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		runner, args := gateAdapterRunner(t, gateAdapterResponse(), "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, BudgetTokens: 5,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.BudgetExceeded != 1 || report.NotRun != 2 || report.ScoredRuns != 0 ||
			report.Passed != 0 || !report.Aborted {
			t.Fatalf("超预算应明确中止：%+v", report)
		}
	})

	t.Run("case USD budget without trusted cost aborts the dataset", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		caseFile := filepath.Join(cases, "percent-semantics", "case.yml")
		body, err := os.ReadFile(caseFile)
		if err != nil {
			t.Fatal(err)
		}
		body = []byte(strings.Replace(string(body), "budget_usd: 1", "budget_usd: 0.20", 1))
		if err := os.WriteFile(caseFile, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := contracts.WriteIntegrityManifest(filepath.Join(cases, "percent-semantics")); err != nil {
			t.Fatal(err)
		}
		runner, args := gateAdapterRunner(t, gateAdapterResponse(), "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill, TimeoutSeconds: 30,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.BudgetExceeded != 0 || report.NotRun != 2 || !report.Aborted ||
			!strings.Contains(report.AbortReason, "无法验证美元预算") {
			t.Fatalf("无法验证 Case 美元预算时应中止剩余运行：%+v", report)
		}
	})

	t.Run("explicit USD budget still rejects Runner unknown cost", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		runner, args := gateAdapterRunner(t, gateAdapterResponse(), "门禁 Agent")
		usdBudget := 1.0
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Budget: &usdBudget, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.BudgetExceeded != 0 || report.Partial != 1 || report.NotRun != 2 ||
			!report.Aborted || !strings.Contains(report.AbortReason, "无法验证美元预算") {
			t.Fatalf("显式 USD 预算不得因 Token 预算而豁免未知成本：%+v", report)
		}
	})

	t.Run("invalid grader score is partial", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		grade := gateGraderResponse()
		grade["criteria"].([]any)[0].(map[string]any)["score"] = 0.3
		runner, args := gateAdapterRunnerWithGrade(
			t, gateAdapterResponse(), grade, "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.Partial != 1 || report.ScoredRuns != 0 || report.Passed != 0 {
			t.Fatalf("五档之外评分应记 PARTIAL：%+v", report)
		}
	})

	t.Run("target mismatch records false positive and negative", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		response := gateAdapterResponse()
		finding := response["conclusion"].(map[string]any)["findings"].([]any)[0].(map[string]any)
		finding["root_cause"] = "另一处问题"
		runner, args := gateAdapterRunner(t, response, "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		item := report.Cases[0]
		if item.StatusCorrect != true || item.TargetHit || item.FalseNegatives != 1 ||
			item.FalsePositives != 1 || report.Passed != 0 {
			t.Fatalf("目标命中与误报漏报必须独立记录：%+v", item)
		}
	})

	t.Run("unrelated evidence is recorded", func(t *testing.T) {
		cases, skill := gateAdapterCase(t)
		response := gateAdapterResponse()
		response["evidence_refs"] = []any{
			"evidence/diff.patch", "evidence/replay/base.zip",
		}
		runner, args := gateAdapterRunner(t, response, "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		item := report.Cases[0]
		if len(item.IrrelevantRefs) != 1 || item.IrrelevantRefs[0] != "evidence/replay/base.zip" ||
			item.Passed || !item.ReviewRequired {
			t.Fatalf("无关证据应进入评测并阻断通过：%+v", item)
		}
	})

	t.Run("missing existing high is recorded", func(t *testing.T) {
		installTestHarnessSkills(t, "expert-reviewer", "harness-quality", "arch-review")
		useCaseToolPath(t)
		_, file, _, _ := runtime.Caller(0)
		module := filepath.Join(filepath.Dir(file), "..")
		cases := filepath.Join(t.TempDir(), "cases")
		if err := copyCaseDir(
			filepath.Join(module, "cases", "percent-semantics"),
			filepath.Join(cases, "percent-semantics"),
		); err != nil {
			t.Fatal(err)
		}
		testutil.Write(t, filepath.Join(cases, "percent-semantics", "base", "tests"),
			"test_price.py", `import sys, unittest
sys.path.insert(0, "src")
from price import discount
class T(unittest.TestCase):
    def test_percent(self):
        self.assertEqual(discount(100, 15), 15)
`)
		if err := contracts.WriteIntegrityManifest(filepath.Join(cases, "percent-semantics")); err != nil {
			t.Fatal(err)
		}
		response := gateAdapterResponse()
		response["conclusion"] = map[string]any{
			"summary": "没有报告任何问题", "findings": []any{}, "previous": []any{},
		}
		runner, args := gateAdapterRunner(t, response, "门禁 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args,
			SkillFile:      filepath.Join(module, "skills", "gate-agent", "SKILL.md"),
			TimeoutSeconds: 30, Repeats: 1, BudgetTokens: 10000,
		})
		if err != nil {
			t.Fatal(err)
		}
		item := report.Cases[0]
		if len(item.MissedExistingHigh) == 0 || item.Passed || !item.ReviewRequired {
			t.Fatalf("漏掉已有 HIGH 应进入评测：%+v", item)
		}
	})
}

func TestGateModelOutputsAreOfflineOnly(t *testing.T) {
	cases, _ := gateAdapterCase(t)
	outputs := filepath.Join(t.TempDir(), "outputs")
	response := gateAdapterResponse()
	response["conclusion"].(map[string]any)["harness_calls"] = expertReviewHarness()
	body, err := json.Marshal(response["conclusion"])
	if err != nil {
		t.Fatal(err)
	}
	testutil.Write(t, outputs, "percent-semantics/review.json", string(body))
	gradeBody, err := json.Marshal(gateGraderResponse())
	if err != nil {
		t.Fatal(err)
	}
	testutil.Write(t, outputs, "percent-semantics/grade.json", string(gradeBody))
	report, err := BacktestWithOptions(evaluation.BacktestOptions{
		CasesDir: cases, ModelOutputs: outputs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Mode != "offline" || report.QualityEligible || report.Passed != 1 {
		t.Fatalf("已有模型产物只能离线比较：%+v", report)
	}
}

func TestAgentReviewRunsAdapterAndSubmitsFinalAdmission(t *testing.T) {
	fixture := newGateFixture(t)
	fixture.badChange()
	first := fixture.admission("")
	response := gateAdapterResponse()
	finding := response["conclusion"].(map[string]any)["findings"].([]any)[0].(map[string]any)
	finding["line"] = 2
	runner, args := gateAdapterRunner(t, response, "门禁 Agent 最终准入审查")
	_, file, _, _ := runtime.Caller(0)
	skill := filepath.Join(filepath.Dir(file), "..", "skills", "gate-agent", "SKILL.md")
	result, execution, err := AgentReview(
		fixture.repo, contracts.String(first, "run_id"), runner, args, skill, 30,
	)
	if err != nil {
		t.Fatal(err)
	}
	model, _ := result["model"].(map[string]any)
	if execution.Outcome != evaluation.AdapterOutcomePass ||
		contracts.String(result, "status") != "BLOCKED" ||
		contracts.String(model, "name") != "gate-adapter" {
		t.Fatalf("最终 Agent 审查没有提交到原准入运行：execution=%+v result=%v", execution, result)
	}
	topCost, _ := contracts.Object(result["cost"])
	if amount, ok := contracts.Float(topCost["amount"]); !ok || amount != 0 {
		t.Fatalf("Runner 未提供的美元成本必须保持为 0：%v", result["cost"])
	}
	if contracts.String(topCost, "source") != evaluation.TrustedRunnerTelemetrySource ||
		contracts.Bool(topCost, "known") {
		t.Fatalf("顶层成本必须标记为未知 Runner 遥测：%v", result["cost"])
	}
	if len(contracts.Objects(result["harness_calls"])) != 2 {
		t.Fatalf("最终审查应记录平台主 Harness 与独立 Advisor：%v", result["harness_calls"])
	}
}

func TestRecordedReviewRemainsExplicitCompatibilityPath(t *testing.T) {
	t.Run("strict review requires platform ledger", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		review := cleanReview(nil)
		final, err := SubmitReview(contracts.String(first, "run_id"), review, fixture.repo)
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(final, "status") != "PARTIAL" ||
			!strings.Contains(contracts.String(final, "reason"), "平台 Harness 执行账本") {
			t.Fatalf("正式提交不应接受缺少平台账本的自报 Harness：%v", final)
		}
	})

	t.Run("compatibility path accepts recorded review without ledger", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		review := cleanReview(nil)
		final, err := SubmitReviewRecorded(
			contracts.String(first, "run_id"), review, fixture.repo,
		)
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(final, "status") != "PASS" {
			t.Fatalf("显式兼容入口应接受记录式审查：%v", final)
		}
	})
}
