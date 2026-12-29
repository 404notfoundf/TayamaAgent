package evaluation

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func makeHistoryReport(evaluated, agentVersion, graderVersion, model, graderModel string) BacktestReport {
	return BacktestReport{
		EvaluatedAt: evaluated, Agent: "diagnose", Mode: "real",
		ScorerVersion: BacktestScorerVersion,
		Versions: BacktestVersions{
			AgentVersion: agentVersion, RulesVersion: "rules-1",
			SkillVersion: "sha256:skill", PromptVersion: "sha256:prompt-" + agentVersion,
			GraderVersion: graderVersion, GraderPromptVersion: "sha256:grader-prompt",
		},
		Environment: map[string]any{"grader": "grader-runner"},
		CaseSummaries: []BacktestCaseSummary{{
			Name: "case-a", Runs: 2, ScoredRuns: 2, Successes: 1, SuccessRate: 0.5,
			MeanScore: 0.5, AverageDurationMS: 100, TotalCost: map[string]float64{"USD": 1.5},
		}},
		Cases: []BacktestCaseResult{{
			Name: "case-a", Run: 1,
			Model:       &AdapterModel{Provider: "p", Name: model, Version: "1", Parameters: map[string]any{}},
			GraderModel: &AdapterModel{Provider: "p", Name: graderModel, Version: "1", Parameters: map[string]any{}},
		}},
	}
}

func TestBacktestHistoryKeepsReportsAndDistinguishesChanges(t *testing.T) {
	root := t.TempDir()
	first := makeHistoryReport(
		"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
	if _, err := SaveBacktestReport(root, &first); err != nil {
		t.Fatal(err)
	}
	second := makeHistoryReport(
		"2026-12-25T01:01:00+08:00", "agent-1", "scorer:3", "model-2", "grader-1")
	second.CaseSummaries[0].MeanScore = 0.75
	second.CaseSummaries[0].SuccessRate = 1
	second.CaseSummaries[0].AverageDurationMS = 80
	second.CaseSummaries[0].TotalCost = map[string]float64{"USD": 0.5}
	secondPath, err := SaveBacktestReport(root, &second)
	if err != nil {
		t.Fatal(err)
	}
	if samePath, err := SaveBacktestReport(root, &second); err != nil || samePath != secondPath {
		t.Fatalf("相同报告应幂等复用历史文件：%s %v", samePath, err)
	}
	third := makeHistoryReport(
		"2026-12-25T01:02:00+08:00", "agent-2", "scorer:4", "model-2", "grader-2")
	if _, err := SaveBacktestReport(root, &third); err != nil {
		t.Fatal(err)
	}

	history, err := LoadCaseHistory(root, "diagnose", "case-a")
	if err != nil {
		t.Fatal(err)
	}
	if history.ReportCount != 3 || len(history.Entries) != 3 {
		t.Fatalf("历史报告数量不正确：%+v", history)
	}
	if history.Entries[0].ReportID == history.Entries[1].ReportID ||
		history.Entries[1].ReportID == history.Entries[2].ReportID {
		t.Fatal("不同结果不能共用 ReportID")
	}
	if !history.Entries[1].ModelChanged || history.Entries[1].AgentChanged ||
		history.Entries[1].GraderChanged ||
		history.Entries[1].Trend.ScoreDelta == nil || *history.Entries[1].Trend.ScoreDelta != 0.25 ||
		history.Entries[1].Trend.DurationDeltaMS != -20 ||
		history.Entries[1].Trend.CostChanges["USD"] != -0.5 {
		t.Fatalf("模型变化或趋势不正确：%+v", history.Entries[1])
	}
	if history.Entries[2].ModelChanged || !history.Entries[2].AgentChanged ||
		!history.Entries[2].GraderChanged {
		t.Fatalf("Agent 与评分器变化未分开：%+v", history.Entries[2])
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	reportCount := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			reportCount++
			if _, err := VerifySavedBacktestReport(filepath.Join(root, entry.Name())); err != nil {
				t.Fatalf("历史报告缺少有效封存：%v", err)
			}
		}
	}
	if reportCount != 3 {
		t.Fatalf("历史报告被覆盖或重复：%d", reportCount)
	}
}

func TestBacktestHistoryReadsLegacyCaseOnlyReport(t *testing.T) {
	root := t.TempDir()
	legacy := BacktestReport{
		Agent: "diagnose", Mode: "real", ScorerVersion: BacktestScorerVersion,
		Runtime: map[string]any{
			"agent_version": "1.0.0", "rules_version": "rules-1",
			"skill_hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		Cases: []BacktestCaseResult{
			{
				Name: "legacy-case", Run: 1, Passed: true, DurationMS: 80,
				Score: &BacktestScore{Level: 0.5},
				Cost:  &AdapterCost{Amount: 0.25, Currency: "USD"},
			},
			{
				Name: "legacy-case", Run: 2, Passed: false, DurationMS: 100,
				Score: &BacktestScore{Level: 1},
				Cost:  &AdapterCost{Amount: 0.75, Currency: "USD"},
			},
		},
	}
	path := filepath.Join(root, "legacy-report.json")
	if err := contracts.WriteJSON(path, legacy); err != nil {
		t.Fatal(err)
	}
	evaluated := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, evaluated, evaluated); err != nil {
		t.Fatal(err)
	}

	history, err := LoadCaseHistory(root, "diagnose", "legacy-case")
	if err != nil {
		t.Fatal(err)
	}
	if history.ReportCount != 1 {
		t.Fatalf("旧报告数量不正确：%+v", history)
	}
	entry := history.Entries[0]
	if entry.ReportID != "legacy-report" || entry.AverageDurationMS != 90 ||
		entry.AverageCost["USD"] != 0.5 || entry.SuccessRate != 0.5 ||
		entry.MeanScore != 0.75 || entry.Versions.AgentVersion != "1.0.0" ||
		entry.Advisor != nil {
		t.Fatalf("旧报告回退统计不正确：%+v", entry)
	}
	parsed, err := time.Parse(time.RFC3339Nano, entry.EvaluatedAt)
	if err != nil || !parsed.Equal(evaluated) {
		t.Fatalf("旧报告应使用文件时间：%q %v", entry.EvaluatedAt, err)
	}
}

func TestBacktestHistoryRedactsCredentials(t *testing.T) {
	root := t.TempDir()
	report := makeHistoryReport(
		"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1",
	)
	secret := "plain-secret-value"
	report.Environment = map[string]any{"api_key": secret}
	report.AbortReason = "password=" + secret
	report.Cases[0].Model.Parameters["api_key"] = secret
	path, err := SaveBacktestReport(root, &report)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if strings.Contains(text, secret) || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("回测历史包含未脱敏凭据：%s", text)
	}
	if _, err := VerifySavedBacktestReport(path); err != nil {
		t.Fatalf("脱敏后的回测报告封存无效：%v", err)
	}
	legacyBody, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	safe, err := decodeHistoryReport(legacyBody, "legacy.json")
	if err != nil {
		t.Fatal(err)
	}
	if value := safe.Cases[0].Model.Parameters["api_key"]; value != "[REDACTED]" {
		t.Fatalf("旧历史报告读取时未脱敏：%v", value)
	}
}

func TestBacktestHistorySkipsDamagedReportsAndKeepsValidEntries(t *testing.T) {
	root := t.TempDir()
	valid := makeHistoryReport(
		"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
	validPath, err := SaveBacktestReport(root, &valid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "broken.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := os.ReadFile(validPath)
	if err != nil {
		t.Fatal(err)
	}
	changed = []byte(strings.Replace(string(changed), "model-1", "model-tampered", 1))
	if err := os.WriteFile(validPath, changed, 0o644); err != nil {
		t.Fatal(err)
	}

	history, err := LoadCaseHistory(root, "diagnose", "case-a")
	if err != nil {
		t.Fatal(err)
	}
	if history.ReportCount != 0 || len(history.Issues) != 2 {
		t.Fatalf("损坏记录应被隔离并列出：%+v", history)
	}
}

func TestBacktestHistoryRecoversOrphanSealOnRetry(t *testing.T) {
	root := t.TempDir()
	report := makeHistoryReport(
		"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
	path, err := SaveBacktestReport(root, &report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	history, err := LoadCaseHistory(root, "diagnose", "case-a")
	if err != nil {
		t.Fatal(err)
	}
	if history.ReportCount != 0 || len(history.Issues) != 0 {
		t.Fatalf("只有封存文件时不应出现半份历史：%+v", history)
	}
	recovered, err := SaveBacktestReport(root, &report)
	if err != nil {
		t.Fatal(err)
	}
	if recovered != path {
		t.Fatalf("孤儿封存恢复应复用原路径：%s != %s", recovered, path)
	}
	if _, err := VerifySavedBacktestReport(recovered); err != nil {
		t.Fatal(err)
	}
}

func TestBacktestHistoryRejectsUnsafeReportID(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	for _, reportID := range []string{
		"../escape", `..\escape`, "nested/report", "nested\\report",
		"bad:report", strings.Repeat("a", 129),
	} {
		report := makeHistoryReport(
			"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
		report.ReportID = reportID
		if _, err := SaveBacktestReport(root, &report); err == nil {
			t.Fatalf("危险报告编号应被拒绝：%q", reportID)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("危险报告编号不应创建历史目录：%v", err)
	}
}

func TestBacktestHistoryRejectsSymlinkedPaths(t *testing.T) {
	requireEvaluationSymlinkSupport(t)

	t.Run("save target", func(t *testing.T) {
		root := t.TempDir()
		outside := filepath.Join(t.TempDir(), "report.json")
		body := []byte("outside-report")
		if err := os.WriteFile(outside, body, 0o644); err != nil {
			t.Fatal(err)
		}
		report := makeHistoryReport(
			"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
		report.ReportID = "bt-safe"
		target := filepath.Join(root, historyTime(report.EvaluatedAt)+"-"+report.ReportID+".json")
		if err := os.Symlink(outside, target); err != nil {
			t.Fatal(err)
		}
		if _, err := SaveBacktestReport(root, &report); err == nil ||
			!strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("历史写入应拒绝目标链接：%v", err)
		}
		actual, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(actual, body) {
			t.Fatalf("历史写入修改了目录外文件：%s", actual)
		}
	})

	t.Run("legacy report", func(t *testing.T) {
		root := t.TempDir()
		outside := filepath.Join(t.TempDir(), "legacy.json")
		legacy := makeHistoryReport(
			"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
		data, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "linked.json")); err != nil {
			t.Fatal(err)
		}
		history, err := LoadCaseHistory(root, "diagnose", "case-a")
		if err != nil {
			t.Fatal(err)
		}
		if history.ReportCount != 0 || len(history.Issues) != 1 ||
			!strings.Contains(history.Issues[0].Reason, "符号链接") {
			t.Fatalf("历史查询读取了链接报告：%+v", history)
		}
	})

	t.Run("seal", func(t *testing.T) {
		root := t.TempDir()
		report := makeHistoryReport(
			"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
		path, err := SaveBacktestReport(root, &report)
		if err != nil {
			t.Fatal(err)
		}
		sealBody, err := os.ReadFile(path + ".sha256")
		if err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "report.sha256")
		if err := os.WriteFile(outside, sealBody, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path + ".sha256"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, path+".sha256"); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifySavedBacktestReport(path); err == nil ||
			!strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("历史封存校验读取了链接：%v", err)
		}
		history, err := LoadCaseHistory(root, "diagnose", "case-a")
		if err != nil {
			t.Fatal(err)
		}
		if history.ReportCount != 0 || len(history.Issues) != 1 {
			t.Fatalf("历史查询接受了链接封存：%+v", history)
		}
	})

	t.Run("root", func(t *testing.T) {
		outside := t.TempDir()
		link := filepath.Join(t.TempDir(), "history")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		report := makeHistoryReport(
			"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
		if _, err := SaveBacktestReport(link, &report); err == nil {
			t.Fatal("历史写入接受了链接根目录")
		}
		if _, err := LoadCaseHistory(link, "diagnose", "case-a"); err == nil {
			t.Fatal("历史查询接受了链接根目录")
		}
		entries, err := os.ReadDir(outside)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("链接历史根目录被写入：%v", entries)
		}
	})
}

func TestBacktestHistoryConcurrentWritersExposeCompletePair(t *testing.T) {
	root := t.TempDir()
	report := makeHistoryReport(
		"2026-12-25T01:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1")
	report.ReportID = "bt-concurrent"

	const writers = 8
	results := make(chan error, writers)
	paths := make(chan string, writers)
	var writeGroup sync.WaitGroup
	for range writers {
		writeGroup.Add(1)
		go func() {
			defer writeGroup.Done()
			copy := report
			path, err := SaveBacktestReport(root, &copy)
			if err != nil {
				results <- err
				return
			}
			paths <- path
		}()
	}

	readerErrors := make(chan error, 4)
	stopReaders := make(chan struct{})
	var readerGroup sync.WaitGroup
	for range 4 {
		readerGroup.Add(1)
		go func() {
			defer readerGroup.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				history, err := LoadCaseHistory(root, "diagnose", "case-a")
				if err != nil {
					readerErrors <- err
					return
				}
				if history.ReportCount > 1 || len(history.Issues) != 0 {
					readerErrors <- errors.New("并发写入时读到了重复或不完整历史")
					return
				}
				entries, err := os.ReadDir(root)
				if err != nil {
					readerErrors <- err
					return
				}
				for _, entry := range entries {
					if strings.HasSuffix(entry.Name(), ".json") {
						if _, err := os.Stat(filepath.Join(root, entry.Name()+".sha256")); err != nil {
							readerErrors <- errors.New("报告正文先于封存文件可见")
							return
						}
					}
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}
	writeGroup.Wait()
	close(stopReaders)
	readerGroup.Wait()
	close(results)
	close(paths)
	for err := range results {
		t.Fatal(err)
	}
	close(readerErrors)
	for err := range readerErrors {
		t.Fatal(err)
	}

	first := ""
	for path := range paths {
		if first == "" {
			first = path
		} else if path != first {
			t.Fatalf("相同报告产生了多个历史路径：%s != %s", path, first)
		}
	}
	if first == "" {
		t.Fatal("并发写入没有返回历史路径")
	}
	if _, err := VerifySavedBacktestReport(first); err != nil {
		t.Fatal(err)
	}
}
