package insights

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

func finishedRun(t *testing.T, repo, agent string) *agentruntime.Run {
	t.Helper()
	run, err := agentruntime.CreateRun(repo, agent, map[string]any{"fixture": true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{"status": "PASS"}, "测试运行"); err != nil {
		t.Fatal(err)
	}
	return run
}

func exampleSession(sourceRunID string) Session {
	return Session{
		SchemaVersion: SchemaVersion,
		Source:        "chat-export",
		SessionID:     "session-001",
		StartedAt:     "2026-12-28T10:00:00+08:00",
		EndedAt:       "2026-12-28T10:05:00+08:00",
		Messages: []Message{
			{
				ID: "m1", Role: "user", RunID: sourceRunID,
				Text: "补充规则：token=abcdefghijklmnop",
			},
			{ID: "m2", Role: "assistant", Text: "收到，我已记录。"},
			{ID: "m3", Role: "user", Text: "这个结论不正确，请重做。"},
			{ID: "m4", Role: "user", Text: "修改后结果已确认有效。"},
		},
		Signals: []Signal{
			{Kind: "supplement_knowledge", MessageID: "m1", Note: "补充团队规则"},
			{Kind: "redo_requested", MessageID: "m3"},
			{Kind: "result_confirmed", MessageID: "m4"},
		},
	}
}

func TestArchiveRequiresConsentAndRedactsSession(t *testing.T) {
	repo := t.TempDir()
	source := finishedRun(t, repo, "diagnose")
	session := exampleSession(source.RunID)
	if _, err := Archive(repo, session, false); err == nil {
		t.Fatal("没有显式同意时必须拒绝归档")
	}
	runIDs, err := knowledgeRunIDs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(runIDs) != 0 {
		t.Fatalf("拒绝归档留下了运行记录：%v", runIDs)
	}

	result, err := Archive(repo, session, true)
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "PASS" ||
		!contracts.Bool(result, "consent") ||
		contracts.IntValue(result["message_count"]) != 4 ||
		contracts.String(result, "retention_policy") != "knowledge-prune" {
		t.Fatalf("会话归档结果不正确：%+v", result)
	}
	counts, ok := contracts.Object(result["signal_counts"])
	if !ok || contracts.IntValue(counts["supplement_knowledge"]) != 1 ||
		contracts.IntValue(counts["redo_requested"]) != 1 ||
		contracts.IntValue(counts["result_confirmed"]) != 1 {
		t.Fatalf("会话信号统计不正确：%+v", result["signal_counts"])
	}
	run, err := agentruntime.OpenRun(repo, contracts.String(result, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := contracts.ReadObject(filepath.Join(run.Evidence, "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	messages := contracts.Objects(evidence["messages"])
	if len(messages) != 4 || strings.Contains(contracts.String(messages[0], "text"), "abcdefghijklmnop") {
		t.Fatalf("会话证据没有脱敏：%+v", messages)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("归档完整性校验失败：%v", err)
	}
	references := contracts.StringSlice(result["reference_run_ids"])
	if len(references) != 1 || references[0] != source.RunID {
		t.Fatalf("归档没有保存来源运行引用：%v", references)
	}
}

func TestSessionValidationRejectsAmbiguousSignals(t *testing.T) {
	testCases := []struct {
		name   string
		change func(*Session)
	}{
		{name: "empty messages", change: func(session *Session) {
			session.Messages = nil
		}},
		{name: "duplicate message id", change: func(session *Session) {
			session.Messages[1].ID = "m1"
		}},
		{name: "unknown signal", change: func(session *Session) {
			session.Signals[0].Kind = "guess"
		}},
		{name: "signal on assistant", change: func(session *Session) {
			session.Signals[0].MessageID = "m2"
		}},
		{name: "missing message", change: func(session *Session) {
			session.Signals[0].MessageID = "missing"
		}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			session := exampleSession("")
			testCase.change(&session)
			if err := validateSession(&session); err == nil {
				t.Fatal("无效会话必须被拒绝")
			}
		})
	}
}

func TestReportReusesArchivesAndImmutableHistory(t *testing.T) {
	repo := t.TempDir()
	knowledgePath := filepath.Join(repo, "knowledge", "README.md")
	rulesPath := filepath.Join(repo, "rules", "review.txt")
	if err := os.MkdirAll(filepath.Dir(knowledgePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rulesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(knowledgePath, []byte("original knowledge\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulesPath, []byte("original rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := finishedRun(t, repo, "diagnose")
	session := exampleSession(source.RunID)
	archived, err := Archive(repo, session, true)
	if err != nil {
		t.Fatal(err)
	}
	historyRoot := t.TempDir()
	historyReport := evaluation.BacktestReport{
		EvaluatedAt:   "2026-12-28T10:00:00+08:00",
		Agent:         "diagnose",
		Mode:          "real",
		ScorerVersion: evaluation.BacktestScorerVersion,
		CaseSummaries: []evaluation.BacktestCaseSummary{{
			Name: "case-a", Runs: 1, ScoredRuns: 1, Successes: 1,
			SuccessRate: 1, MeanScore: 1, TotalCost: map[string]float64{},
		}},
	}
	if _, err := evaluation.SaveBacktestReport(historyRoot, &historyReport); err != nil {
		t.Fatal(err)
	}
	reportResult, err := Report(repo, ReportOptions{
		Trends:     []TrendRequest{{Agent: "diagnose", Case: "case-a"}},
		HistoryDir: historyRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(reportResult, "status") != "PASS" {
		t.Fatalf("洞察报告状态不正确：%+v", reportResult)
	}
	reportRun, err := agentruntime.OpenRun(repo, contracts.String(reportResult, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.ReadObject(filepath.Join(reportRun.Evidence, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.IntValue(report["archive_count"]) != 1 ||
		len(contracts.Objects(report["findings"])) != 3 ||
		len(contracts.Objects(report["score_histories"])) != 1 {
		t.Fatalf("洞察报告汇总不正确：%+v", report)
	}
	findings := contracts.Objects(report["findings"])
	for _, finding := range findings {
		if contracts.String(finding, "archive_run_id") != contracts.String(archived, "run_id") ||
			!strings.Contains(contracts.String(finding, "evidence_ref"), "#m") {
			t.Fatalf("洞察信号缺少可回指证据：%+v", finding)
		}
	}
	if contracts.String(findings[0], "source_run_id") != source.RunID {
		t.Fatalf("关联消息没有保留来源运行引用：%+v", findings[0])
	}
	historyItems := contracts.Objects(report["score_histories"])
	history, ok := contracts.Object(historyItems[0]["history"])
	if !ok || contracts.IntValue(history["report_count"]) != 1 {
		t.Fatalf("报告没有复用现有不可变回测历史：%+v", historyItems[0])
	}
	if err := reportRun.VerifyIntegrity(); err != nil {
		t.Fatalf("洞察报告完整性校验失败：%v", err)
	}
	if data, err := os.ReadFile(knowledgePath); err != nil || string(data) != "original knowledge\n" {
		t.Fatalf("洞察命令修改了知识库：%q %v", data, err)
	}
	if data, err := os.ReadFile(rulesPath); err != nil || string(data) != "original rule\n" {
		t.Fatalf("洞察命令修改了规则：%q %v", data, err)
	}
	references := contracts.StringSlice(reportResult["reference_run_ids"])
	if len(references) != 1 || references[0] != contracts.String(archived, "run_id") {
		t.Fatalf("洞察报告没有引用受保护的归档运行：%v", references)
	}
}

func TestReportSkipsDuplicateArchives(t *testing.T) {
	repo := t.TempDir()
	source := finishedRun(t, repo, "diagnose")
	session := exampleSession(source.RunID)
	for range 2 {
		if _, err := Archive(repo, session, true); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Report(repo, ReportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "PARTIAL" {
		t.Fatalf("重复归档应让报告进入 PARTIAL：%+v", result)
	}
	run, err := agentruntime.OpenRun(repo, contracts.String(result, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.ReadObject(filepath.Join(run.Evidence, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.IntValue(report["archive_count"]) != 1 {
		t.Fatalf("重复归档不得重复计数：%+v", report)
	}
	issues := contracts.Objects(report["issues"])
	if len(issues) != 1 || contracts.String(issues[0], "code") != "duplicate_archive" {
		t.Fatalf("重复归档问题没有记录：%+v", issues)
	}
}
