package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"tayamaagent.local/gate-agent/internal/testutil"
	"tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestGateCommandLine(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, repo, "init", "-q", "-b", "main")
	testutil.Write(t, repo, "src/price.py", "def discount(amount, percent):\n    return 0\n")
	testutil.Write(t, repo, "tests/test_price.py", `import sys, unittest
sys.path.insert(0, "src")
from price import discount
class T(unittest.TestCase):
    def test_zero(self):
        self.assertEqual(discount(100, 0), 0)
`)
	_, file, _, _ := runtime.Caller(0)
	template := filepath.Join(filepath.Dir(file), "templates", "registry.yml")
	data, err := os.ReadFile(template)
	if err != nil {
		t.Fatal(err)
	}
	registry := map[string]any{}
	if err := yaml.Unmarshal(data, &registry); err != nil {
		t.Fatal(err)
	}
	tool := installGateCLITestTool(t)
	registry["commands"] = map[string]any{
		"lint": toolCommand(tool, "lint"),
		"test": toolCommand(tool, "unittest"),
	}
	body, _ := yaml.Marshal(registry)
	testutil.Write(t, repo, "gates/registry.yml", string(body))
	testutil.Git(t, repo, "add", "-A")
	testutil.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "base")
	baseCommit := strings.TrimSpace(testutil.Git(t, repo, "rev-parse", "HEAD"))
	testutil.Git(t, repo, "checkout", "-q", "-b", "feature")
	testutil.Write(t, repo, "src/price.py", "def discount(amount, percent):\n    return 1\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admission", "--repo-root", repo, "--registry-ref", baseCommit, "--advisor",
	}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("退出码应为 3：%d\nstdout=%s\nstderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "status=PARTIAL") {
		t.Fatalf("输出缺少状态：%s", stdout.String())
	}
}

func TestOutputResultJSONAndCardModes(t *testing.T) {
	runPath := t.TempDir()
	testutil.Write(t, runPath, "card.md", "# 门禁结果：PARTIAL\n")
	result := map[string]any{
		"run_id": "run-1", "run_path": runPath, "status": "PARTIAL",
	}
	var stdout, stderr bytes.Buffer
	if code := outputResult(result, nil, &stdout, &stderr, true); code != 3 {
		t.Fatalf("JSON 输出退出码错误：%d %s", code, stderr.String())
	}
	decoded, err := contracts.DecodeStrictObject(stdout.Bytes())
	if err != nil || contracts.String(decoded, "run_id") != "run-1" ||
		contracts.String(decoded, "status") != "PARTIAL" {
		t.Fatalf("JSON 输出无效：%v %s", err, stdout.String())
	}
	stdout.Reset()
	if code := outputResult(result, nil, &stdout, &stderr, false); code != 3 {
		t.Fatalf("结果卡输出退出码错误：%d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "# 门禁结果：PARTIAL") ||
		!strings.Contains(stdout.String(), "run_id=run-1 status=PARTIAL") {
		t.Fatalf("结果卡输出不完整：%s", stdout.String())
	}
}

func installGateCLITestTool(t *testing.T) string {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "gate-cli-test-tool"+filepath.Ext(source))
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	return target
}

func toolCommand(tool string, arguments ...string) string {
	values := []string{`"` + tool + `"`, "-test.run=^TestGateCLIHelper$", "--"}
	values = append(values, arguments...)
	return strings.Join(values, " ")
}

func TestGateCLIHelper(t *testing.T) {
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
	switch os.Args[marker+1] {
	case "lint":
		return
	case "unittest":
		data, _ := os.ReadFile(filepath.Join("src", "price.py"))
		if strings.Contains(string(data), "return 1") {
			fmt.Fprintln(os.Stderr, `File "tests/test_price.py", line 6`)
			os.Exit(1)
		}
	default:
		os.Exit(2)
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
	history, err := os.ReadDir(historyDir)
	reports := 0
	for _, entry := range history {
		if strings.HasSuffix(entry.Name(), ".json") {
			reports++
		}
	}
	if err != nil || reports != 1 {
		t.Fatalf("回测没有保存历史报告：%d %v", reports, err)
	}
}

func TestHistoryCommandLine(t *testing.T) {
	historyDir := t.TempDir()
	t.Setenv("TAYAMA_HISTORY_DIR", historyDir)
	report := evaluation.BacktestReport{
		EvaluatedAt: "2026-12-25T01:00:00+08:00", Agent: "gate", Mode: "real",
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

func TestFeedbackCommandLine(t *testing.T) {
	repo := t.TempDir()
	record, err := agentruntime.CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"feedback", "--repo-root", repo, "--run-id", record.RunID,
		"--comment", "不准", "--expected", "应阻断", "--reason", "model_conclusion_wrong",
		"--expected-status", "BLOCKED", "--expected-finding", "HIGH|src/price.py|百分比",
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
		Agent: "gate",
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
