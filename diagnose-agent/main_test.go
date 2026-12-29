package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/diagnose-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestDiagnoseCommandLine(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	testutil.Write(t, repo, "src/price.py", "def discount(amount, percent):\n    return amount * percent\n")
	testutil.Write(t, repo, "tests/test_price.py", `import sys, unittest
sys.path.insert(0, "src")
from price import discount
class T(unittest.TestCase):
    def test_percent(self):
        self.assertEqual(discount(100, 15), 15)
`)
	command := testutil.Python(t) + " -m unittest discover -s tests"
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"collect", "--repo-root", repo, "--symptom", "x", "--command", command, "--confirm-command",
	}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("退出码应为 3：%d\nstdout=%s\nstderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "status=PARTIAL") {
		t.Fatalf("输出缺少状态：%s", stdout.String())
	}
}

func TestBacktestDefaultsToRealAgent(t *testing.T) {
	t.Setenv("TAYAMA_AGENT_RUNNER", "")
	historyDir := t.TempDir()
	t.Setenv("TAYAMA_HISTORY_DIR", historyDir)
	_, file, _, _ := runtime.Caller(0)
	cases := filepath.Join(filepath.Dir(file), "cases")
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"backtest", "--cases-dir", cases, "--max-runs", "1",
	}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("未配置执行器且达到 max-runs 时应返回 1：%d\n%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"mode": "real"`) ||
		!strings.Contains(stdout.String(), `"outcome": "NOT_RUN"`) ||
		!strings.Contains(stdout.String(), `"runs_per_case": 3`) ||
		!strings.Contains(stdout.String(), `"config_hash": "sha256:`) ||
		!strings.Contains(stdout.String(), `"report_id": "bt-`) {
		t.Fatalf("默认回测没有走真实 Agent 模式：%s", stdout.String())
	}
	entries, err := os.ReadDir(historyDir)
	reports := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			reports++
		}
	}
	if err != nil || reports != 1 {
		t.Fatalf("回测没有保存历史报告：%d %v", reports, err)
	}
}

func TestPruneCommandLineProtectsCaseReference(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("TAYAMA_HISTORY_DIR", t.TempDir())
	t.Setenv("TAYAMA_RELEASE_DIR", t.TempDir())
	cases := t.TempDir()
	protected, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "keep"})
	if err != nil {
		t.Fatal(err)
	}
	removable, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "remove"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := protected.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := removable.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := contracts.WriteJSON(filepath.Join(cases, "case", "origin.json"), map[string]any{
		"run_id": protected.RunID,
	}); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"prune", "--repo-root", repo, "--keep", "0", "--max-age-days", "7",
		"--max-size-mb", "1", "--cases-dir", cases, "--apply",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("清理命令失败：%d\n%s", code, stderr.String())
	}
	if _, err := os.Stat(protected.Path); err != nil {
		t.Fatalf("被 Case 引用的运行不应删除：%v", err)
	}
	if _, err := os.Stat(removable.Path); !os.IsNotExist(err) {
		t.Fatal("未引用的运行应被清理")
	}
	if !strings.Contains(stdout.String(), "保护") || !strings.Contains(stdout.String(), protected.RunID) {
		t.Fatalf("清理输出没有说明保护原因：%s", stdout.String())
	}
}

func TestHistoryCommandLine(t *testing.T) {
	historyDir := t.TempDir()
	t.Setenv("TAYAMA_HISTORY_DIR", historyDir)
	report := evaluation.BacktestReport{
		EvaluatedAt: "2026-12-25T01:00:00+08:00", Agent: "diagnose", Mode: "real",
		CaseSummaries: []evaluation.BacktestCaseSummary{{
			Name: "sample", Runs: 1, ScoredRuns: 1, Successes: 1, SuccessRate: 1, MeanScore: 1,
		}},
	}
	if _, err := evaluation.SaveBacktestReport(historyDir, &report); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"history", "--case", "sample"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), `"report_count": 1`) ||
		!strings.Contains(stdout.String(), `"case": "sample"`) {
		t.Fatalf("历史查询失败：%d\n%s\n%s", code, stdout.String(), stderr.String())
	}
}

func TestReviewCommandLine(t *testing.T) {
	historyDir := t.TempDir()
	report := evaluation.BacktestReport{
		EvaluatedAt: "2026-12-27T10:00:00+08:00", Agent: "diagnose", Mode: "real",
		Cases: []evaluation.BacktestCaseResult{{
			Name: "sample", Run: 1, Outcome: "FAILED", ExpectedStatus: "PASS",
			ActualStatus: "PARTIAL", ReviewRequired: true,
			ReviewReasons: []string{"语义评分 0.50 需要人工复核"},
		}},
	}
	if _, err := evaluation.SaveBacktestReport(historyDir, &report); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"review-queue", "--history-dir", historyDir}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("待复核列表命令失败：%d\n%s", code, stderr.String())
	}
	var queue evaluation.BacktestReviewQueue
	if err := json.Unmarshal(stdout.Bytes(), &queue); err != nil {
		t.Fatal(err)
	}
	if queue.Pending != 1 || len(queue.Items) != 1 {
		t.Fatalf("待复核列表不正确：%+v", queue)
	}
	item := queue.Items[0]
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"review-resolve", "--history-dir", historyDir,
		"--report-id", item.ReportID, "--report-sha256", item.ReportSHA256,
		"--case", item.Case, "--run", "1", "--decision", "update-case",
		"--comment", "确认需要修改期望后重新回测", "--by", "alice",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("人工复核审结失败：%d\n%s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"review-queue", "--history-dir", historyDir}, &stdout, &stderr)
	if err := json.Unmarshal(stdout.Bytes(), &queue); code != 0 || err != nil {
		t.Fatalf("复核后队列读取失败：%d %v\n%s", code, err, stderr.String())
	}
	if queue.Pending != 0 || queue.Resolved != 1 || queue.Items[0].Decision != "update-case" {
		t.Fatalf("复核审结没有关闭队列：%+v", queue)
	}
}

func TestFeedbackCommandLine(t *testing.T) {
	repo := t.TempDir()
	record, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"feedback", "--repo-root", repo, "--run-id", record.RunID,
		"--comment", "不准", "--expected", "应精准", "--reason", "model_conclusion_wrong",
		"--expected-status", "PASS",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("反馈失败：%d\n%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "feedback.json") {
		t.Fatalf("未打印反馈路径：%s", stdout.String())
	}
}

func TestWriteBacktestRedactsCredentials(t *testing.T) {
	secret := "plain-secret-value"
	report := evaluation.BacktestReport{
		Agent: "diagnose",
		Cases: []evaluation.BacktestCaseResult{{
			Name: "case", Model: &evaluation.AdapterModel{
				Provider: "test", Name: "model", Version: "1",
				Parameters: map[string]any{"api_key": secret},
			},
		}},
	}
	var stdout bytes.Buffer
	if err := writeBacktest(report, "", &stdout); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), secret) || !strings.Contains(stdout.String(), "[REDACTED]") {
		t.Fatalf("回测标准输出未脱敏：%s", stdout.String())
	}
	path := filepath.Join(t.TempDir(), "report.json")
	if err := writeBacktest(report, path, &stdout); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), secret) || !strings.Contains(string(body), "[REDACTED]") {
		t.Fatalf("回测输出文件未脱敏：%s", body)
	}
}
