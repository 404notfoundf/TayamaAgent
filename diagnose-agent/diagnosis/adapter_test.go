package diagnose

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/diagnose-agent/internal/testutil"
	"tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
)

func adapterCase(t *testing.T) (string, string) {
	t.Helper()
	installTestHarnessSkills(t, "diagnosing-bugs", "performance-toolkit", "research")
	_, file, _, _ := runtime.Caller(0)
	module := filepath.Join(filepath.Dir(file), "..")
	source := filepath.Join(module, "cases", "percent-assertion")
	root := filepath.Join(t.TempDir(), "cases")
	if err := copyCaseDir(source, filepath.Join(root, "percent-assertion")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "percent-assertion", "analysis.json")); err != nil {
		t.Fatal(err)
	}
	if err := contracts.WriteIntegrityManifest(filepath.Join(root, "percent-assertion")); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(module, ".cursor", "skills", "diagnose-agent", "SKILL.md")
}

func adapterRunner(t *testing.T, response map[string]any, promptNeedle string) (string, []string) {
	t.Helper()
	return adapterRunnerWithGrade(t, response, diagnosisGraderResponse(), promptNeedle)
}

func adapterRunnerWithGrade(t *testing.T, response, grade map[string]any, promptNeedle string) (string, []string) {
	t.Helper()
	responseBody, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	gradeBody, err := json.Marshal(grade)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable, []string{
		"-test.run=^TestDiagnosisAdapterHelper$", "--",
		base64.StdEncoding.EncodeToString(responseBody),
		base64.StdEncoding.EncodeToString(gradeBody),
		promptNeedle,
	}
}

func failingAdapterRunner(t *testing.T) (string, []string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable, []string{
		"-test.run=^TestDiagnosisAdapterHelper$", "--", "fail",
	}
}

func TestDiagnosisAdapterHelper(t *testing.T) {
	marker := -1
	for index, argument := range os.Args {
		if argument == "--" {
			marker = index
			break
		}
	}
	if marker < 0 || marker+1 >= len(os.Args) {
		return
	}
	arguments := os.Args[marker+1:]
	if arguments[0] == "fail" {
		os.Exit(7)
	}
	if len(arguments) < 3 {
		os.Exit(2)
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(2)
	}
	response, err := base64.StdEncoding.DecodeString(arguments[0])
	if err != nil {
		os.Exit(2)
	}
	grade, err := base64.StdEncoding.DecodeString(arguments[1])
	if err != nil {
		os.Exit(2)
	}
	output := response
	if strings.Contains(string(prompt), "诊断结论质量评分器") {
		output = grade
	} else if !strings.Contains(string(prompt), arguments[2]) {
		os.Exit(3)
	}
	if err := os.WriteFile(os.Getenv("TAYAMA_ADAPTER_OUTPUT"), output, 0o644); err != nil {
		os.Exit(2)
	}
	for _, argument := range arguments[3:] {
		if argument == "extra-evidence" {
			path := filepath.Join(os.Getenv("TAYAMA_ADAPTER_EVIDENCE"), "unrelated.txt")
			if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
				os.Exit(2)
			}
		}
	}
}

func diagnosisAdapterResponse(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"conclusion": map[string]any{
			"root_cause": map[string]any{
				"summary":    "discount 没有除以 100",
				"confidence": "confirmed",
				"evidence_refs": []any{
					"evidence/command.log", "evidence/source/tests/test_price.py.txt",
				},
			},
			"candidates": []any{map[string]any{
				"id": "C1", "verdict": "confirmed", "reason": "断言显示结果相差 100 倍",
			}},
			"suggestion": map[string]any{
				"summary":        "计算时除以 100",
				"verify_command": "python -m unittest discover -s tests",
			},
			"uncovered_risks": []any{},
			"harness_calls": []any{map[string]any{
				"name":     "diagnosing-bugs",
				"version":  testHarnessVersion(t, "diagnosing-bugs"),
				"artifact": "先稳定复现失败，再用断言和源码证据定位根因，修复后复发同一命令。",
			}},
		},
		"evidence_refs": []any{"evidence/command.log", "evidence/source/tests/test_price.py.txt"},
		"model": map[string]any{
			"provider": "test", "name": "diagnose-adapter", "version": "1",
			"parameters": map[string]any{"temperature": 0},
		},
		"cost": map[string]any{"amount": 0.25, "currency": "USD"},
	}
}

func diagnosisGraderResponse() map[string]any {
	return map[string]any{
		"criteria": []any{
			map[string]any{"id": "root-cause", "score": 1, "reason": "根因正确"},
			map[string]any{"id": "verification", "score": 1, "reason": "验证步骤正确"},
		},
		"evidence_refs": []any{
			"evidence/command.log", "evidence/source/tests/test_price.py.txt",
		},
		"model": map[string]any{
			"provider": "test", "name": "diagnose-grader", "version": "1",
			"parameters": map[string]any{"temperature": 0},
		},
		"cost": map[string]any{"amount": 0.25, "currency": "USD"},
	}
}

func TestRealDiagnosisBacktest(t *testing.T) {
	cases, skill := adapterCase(t)
	skillBody, err := os.ReadFile(skill)
	if err != nil {
		t.Fatal(err)
	}
	skillCopy := filepath.Join(t.TempDir(), "SKILL.md")
	testutil.Write(t, filepath.Dir(skillCopy), filepath.Base(skillCopy), string(skillBody))
	runner, args := adapterRunner(t, diagnosisAdapterResponse(t), "诊断 Agent")
	options := evaluation.BacktestOptions{
		CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skillCopy, TimeoutSeconds: 30,
	}
	report, err := BacktestWithOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	firstHash, _ := report.Runtime["skill_hash"].(string)
	if report.Mode != "real" || !report.QualityEligible || report.Passed != 3 ||
		report.RunsPerCase != 3 || report.ScoredRuns != 3 || report.MeanScore != 1 ||
		len(report.Cases) != 3 || len(report.CaseSummaries) != 1 ||
		report.CaseSummaries[0].BestScore != 1 || report.CaseSummaries[0].WorstScore != 1 ||
		report.CaseSummaries[0].ScoreStdDev != 0 || report.Cases[0].Score == nil ||
		report.Cases[0].GraderModel == nil ||
		report.Cases[0].GraderModel.Name != "diagnose-grader" ||
		report.Cases[0].Model == nil ||
		report.Cases[0].Model.Name != "diagnose-adapter" ||
		!report.Cases[0].SemanticReview || len(report.Cases[0].GraderEvidenceRefs) == 0 ||
		report.Cases[0].DurationMS < 0 || report.TotalCost["USD"] != 1.5 || len(firstHash) != 64 {
		t.Fatalf("真实适配器回测结果不正确：%+v", report)
	}
	if !strings.HasPrefix(report.ConfigHash, "sha256:") ||
		report.Versions.SkillVersion != "sha256:"+firstHash ||
		report.Versions.PromptVersion == "" || report.Versions.GraderPromptVersion == "" ||
		report.Versions.GraderVersion != "scorer:3" || report.GitCommit == "" ||
		report.Environment["timeout_seconds"] != float64(30) {
		t.Fatalf("真实回测缺少版本与配置身份：%+v", report)
	}
	testutil.Write(t, filepath.Dir(skillCopy), filepath.Base(skillCopy), string(skillBody)+"\n<!-- changed -->\n")
	second, err := BacktestWithOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	secondHash, _ := second.Runtime["skill_hash"].(string)
	if second.Passed != 3 || secondHash == firstHash {
		t.Fatalf("Skill 变化后应重新执行并记录新哈希：%s %s %+v", firstHash, secondHash, second)
	}
}

func TestBacktestMarksMissingCaseEvidenceNotRun(t *testing.T) {
	cases, _ := adapterCase(t)
	if err := os.Remove(filepath.Join(cases, "percent-assertion", "grade.json")); err != nil {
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

func TestRealDiagnosisBacktestFailures(t *testing.T) {
	t.Run("missing runner is not run", func(t *testing.T) {
		cases, skill := adapterCase(t)
		report, err := BacktestWithOptions(evaluation.BacktestOptions{CasesDir: cases, SkillFile: skill})
		if err != nil {
			t.Fatal(err)
		}
		if report.NotRun != 3 || report.Passed != 0 {
			t.Fatalf("未配置执行器应为 NOT_RUN：%+v", report)
		}
	})

	t.Run("runner failure is not run", func(t *testing.T) {
		cases, skill := adapterCase(t)
		runner, args := failingAdapterRunner(t)
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args,
			SkillFile: skill, TimeoutSeconds: 30,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.NotRun != 3 || report.Passed != 0 {
			t.Fatalf("执行器失败应为 NOT_RUN：%+v", report)
		}
	})

	t.Run("missing fields are partial", func(t *testing.T) {
		cases, skill := adapterCase(t)
		response := diagnosisAdapterResponse(t)
		delete(response, "model")
		runner, args := adapterRunner(t, response, "诊断 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill, TimeoutSeconds: 30,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.Partial != 3 || report.Passed != 0 {
			t.Fatalf("缺少模型契约应为 PARTIAL：%+v", report)
		}
	})

	t.Run("budget overrun is explicit", func(t *testing.T) {
		cases, skill := adapterCase(t)
		runner, args := adapterRunner(t, diagnosisAdapterResponse(t), "诊断 Agent")
		budget := 0.20
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Budget: &budget,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.BudgetExceeded != 1 || report.NotRun != 2 || report.ScoredRuns != 0 ||
			report.Passed != 0 || !report.Aborted {
			t.Fatalf("超预算应明确中止：%+v", report)
		}
	})

	t.Run("case budget overrun aborts the dataset", func(t *testing.T) {
		cases, skill := adapterCase(t)
		caseFile := filepath.Join(cases, "percent-assertion", "case.yml")
		body, err := os.ReadFile(caseFile)
		if err != nil {
			t.Fatal(err)
		}
		body = []byte(strings.Replace(string(body), "budget_usd: 1", "budget_usd: 0.20", 1))
		if err := os.WriteFile(caseFile, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := contracts.WriteIntegrityManifest(filepath.Join(cases, "percent-assertion")); err != nil {
			t.Fatal(err)
		}
		runner, args := adapterRunner(t, diagnosisAdapterResponse(t), "诊断 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill, TimeoutSeconds: 30,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.BudgetExceeded != 1 || report.NotRun != 2 || !report.Aborted {
			t.Fatalf("Case 预算超限应中止剩余运行：%+v", report)
		}
	})

	t.Run("invalid grader score is partial", func(t *testing.T) {
		cases, skill := adapterCase(t)
		grade := diagnosisGraderResponse()
		grade["criteria"].([]any)[0].(map[string]any)["score"] = 0.3
		runner, args := adapterRunnerWithGrade(
			t, diagnosisAdapterResponse(t), grade, "诊断 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.Partial != 1 || report.ScoredRuns != 0 || report.Passed != 0 {
			t.Fatalf("五档之外评分应记 PARTIAL：%+v", report)
		}
	})

	t.Run("status correctness is separate from semantic score", func(t *testing.T) {
		cases, skill := adapterCase(t)
		caseFile := filepath.Join(cases, "percent-assertion", "case.yml")
		body, err := os.ReadFile(caseFile)
		if err != nil {
			t.Fatal(err)
		}
		body = []byte(strings.Replace(string(body), "status: PASS", "status: PARTIAL", 1))
		if err := os.WriteFile(caseFile, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := contracts.WriteIntegrityManifest(filepath.Join(cases, "percent-assertion")); err != nil {
			t.Fatal(err)
		}
		runner, args := adapterRunner(t, diagnosisAdapterResponse(t), "诊断 Agent")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.ScoredRuns != 1 || report.Passed != 0 || report.Failed != 1 ||
			report.MeanScore != 1 || report.Cases[0].StatusCorrect ||
			report.CaseSummaries[0].StatusCorrectRate != 0 {
			t.Fatalf("状态正确性应与语义分单独记录：%+v", report)
		}
	})

	t.Run("unrelated evidence is recorded", func(t *testing.T) {
		cases, skill := adapterCase(t)
		response := diagnosisAdapterResponse(t)
		response["evidence_refs"] = []any{
			"evidence/command.log", "evidence/source/tests/test_price.py.txt",
			"evidence/unrelated.txt",
		}
		runner, args := adapterRunner(t, response, "诊断 Agent")
		args = append(args, "extra-evidence")
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Runner: runner, RunnerArgs: args, SkillFile: skill,
			TimeoutSeconds: 30, Repeats: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		item := report.Cases[0]
		if len(item.IrrelevantRefs) != 1 || item.IrrelevantRefs[0] != "evidence/unrelated.txt" ||
			item.Passed || !item.ReviewRequired || !item.SemanticReview {
			t.Fatalf("无关证据应进入评测：%+v", item)
		}
	})
}

func TestModelOutputsAreOfflineOnly(t *testing.T) {
	cases, _ := adapterCase(t)
	outputs := filepath.Join(t.TempDir(), "outputs")
	response := diagnosisAdapterResponse(t)
	testutil.Write(t, outputs, "percent-assertion/analysis.json", mustJSON(t, response["conclusion"]))
	testutil.Write(t, outputs, "percent-assertion/grade.json", mustJSON(t, diagnosisGraderResponse()))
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

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
