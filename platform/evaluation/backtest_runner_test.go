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
		!report.Aborted || report.TotalCost["USD"] != 1.5 {
		t.Fatalf("共享回测未正确执行预算中止：%+v", report)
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
