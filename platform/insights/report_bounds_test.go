package insights

import (
	"testing"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func reportTestSession(id, text string, signals []Signal) Session {
	return Session{
		SchemaVersion: SchemaVersion,
		Source:        "chat-export",
		SessionID:     id,
		Messages: []Message{
			{ID: "m1", Role: "user", Text: text},
		},
		Signals: signals,
	}
}

func TestReportBoundsNewestArchivesAndReportsCoverage(t *testing.T) {
	repo := t.TempDir()
	signal := []Signal{{Kind: "supplement_knowledge", MessageID: "m1"}}
	if _, err := Archive(repo, reportTestSession("older", "补充旧规则", signal), true); err != nil {
		t.Fatal(err)
	}
	newer, err := Archive(repo, reportTestSession("newer", "补充新规则", signal), true)
	if err != nil {
		t.Fatal(err)
	}

	result, err := Report(repo, ReportOptions{MaxArchives: 1})
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "PARTIAL" ||
		!contracts.Bool(result, "truncated") ||
		contracts.IntValue(result["archive_count"]) != 1 {
		t.Fatalf("扫描上限没有形成显式截断：%+v", result)
	}
	references := contracts.StringSlice(result["reference_run_ids"])
	if len(references) != 1 || references[0] != contracts.String(newer, "run_id") {
		t.Fatalf("没有优先扫描最新归档：%v", references)
	}
	coverage, ok := contracts.Object(result["coverage"])
	if !ok || contracts.IntValue(coverage["archive_scan_limit"]) != 1 ||
		contracts.IntValue(coverage["available_knowledge_runs"]) != 2 ||
		contracts.IntValue(coverage["scanned_knowledge_runs"]) != 1 ||
		contracts.IntValue(coverage["unique_session_count"]) != 1 ||
		contracts.IntValue(coverage["sessions_with_signals"]) != 1 {
		t.Fatalf("扫描覆盖量不正确：%+v", result["coverage"])
	}
	sufficiency, ok := contracts.Object(result["data_sufficiency"])
	reasons := contracts.StringSlice(sufficiency["reasons"])
	if !ok || contracts.String(sufficiency, "status") != "insufficient" ||
		len(reasons) != 1 || reasons[0] != "scan_truncated" {
		t.Fatalf("截断报告的数据充分性不正确：%+v", result["data_sufficiency"])
	}
	if !hasIssueCode(contracts.Objects(result["issues"]), "archive_scan_truncated") {
		t.Fatalf("缺少扫描截断问题：%+v", result["issues"])
	}
}

func TestReportScanLimitCountsKnowledgeRuns(t *testing.T) {
	repo := t.TempDir()
	signal := []Signal{{Kind: "supplement_knowledge", MessageID: "m1"}}
	if _, err := Archive(repo, reportTestSession("older", "补充旧规则", signal), true); err != nil {
		t.Fatal(err)
	}
	newer, err := agentruntime.CreateRun(repo, "knowledge", map[string]any{
		"knowledge_action": "unrelated",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newer.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}

	result, err := Report(repo, ReportOptions{MaxArchives: 1})
	if err != nil {
		t.Fatal(err)
	}
	coverage, ok := contracts.Object(result["coverage"])
	if !ok || !contracts.Bool(result, "truncated") ||
		contracts.IntValue(result["archive_count"]) != 0 ||
		contracts.IntValue(coverage["available_knowledge_runs"]) != 2 ||
		contracts.IntValue(coverage["scanned_knowledge_runs"]) != 1 ||
		contracts.IntValue(coverage["archive_scan_limit"]) != 1 {
		t.Fatalf("扫描上限没有约束实际知识运行读取量：%+v", result)
	}
}

func TestReportFlagsMultipleSessionVersions(t *testing.T) {
	repo := t.TempDir()
	signal := []Signal{{Kind: "supplement_knowledge", MessageID: "m1"}}
	if _, err := Archive(repo, reportTestSession("same-session", "补充第一版规则", signal), true); err != nil {
		t.Fatal(err)
	}
	if _, err := Archive(repo, reportTestSession("same-session", "补充第二版规则", signal), true); err != nil {
		t.Fatal(err)
	}

	result, err := Report(repo, ReportOptions{MaxArchives: 10})
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "PARTIAL" ||
		contracts.IntValue(result["archive_count"]) != 2 {
		t.Fatalf("多版本会话没有保留为可审计问题：%+v", result)
	}
	coverage, ok := contracts.Object(result["coverage"])
	if !ok || contracts.IntValue(coverage["unique_session_count"]) != 1 ||
		contracts.IntValue(coverage["multiple_version_sessions"]) != 1 ||
		contracts.IntValue(coverage["sessions_with_signals"]) != 1 {
		t.Fatalf("多版本会话覆盖量不正确：%+v", result["coverage"])
	}
	if !hasIssueCode(contracts.Objects(result["issues"]), "multiple_session_versions") {
		t.Fatalf("缺少多版本会话问题：%+v", result["issues"])
	}
	sufficiency, _ := contracts.Object(result["data_sufficiency"])
	if contracts.String(sufficiency, "status") != "usable" {
		t.Fatalf("存在有效信号时应标记数据可用：%+v", sufficiency)
	}
}

func TestReportExplainsInsufficientData(t *testing.T) {
	t.Run("no archives", func(t *testing.T) {
		result, err := Report(t.TempDir(), ReportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(result, "status") != "PASS" {
			t.Fatalf("空数据不应改变既有顶层状态：%+v", result)
		}
		sufficiency, _ := contracts.Object(result["data_sufficiency"])
		if contracts.String(sufficiency, "status") != "insufficient" ||
			len(contracts.StringSlice(sufficiency["reasons"])) != 1 ||
			contracts.StringSlice(sufficiency["reasons"])[0] != "no_archives" {
			t.Fatalf("缺少无归档原因：%+v", sufficiency)
		}
	})

	t.Run("no signals", func(t *testing.T) {
		repo := t.TempDir()
		if _, err := Archive(repo, reportTestSession("no-signal", "本轮没有人工信号", nil), true); err != nil {
			t.Fatal(err)
		}
		result, err := Report(repo, ReportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(result, "status") != "PASS" {
			t.Fatalf("无信号不应改变既有顶层状态：%+v", result)
		}
		sufficiency, _ := contracts.Object(result["data_sufficiency"])
		reasons := contracts.StringSlice(sufficiency["reasons"])
		if contracts.String(sufficiency, "status") != "insufficient" ||
			len(reasons) != 1 || reasons[0] != "no_signals" {
			t.Fatalf("缺少无信号原因：%+v", sufficiency)
		}
	})
}

func TestReportRejectsInvalidArchiveLimit(t *testing.T) {
	for _, limit := range []int{-1, MaxArchiveScanLimit + 1} {
		if _, err := Report(t.TempDir(), ReportOptions{MaxArchives: limit}); err == nil {
			t.Fatalf("max archives=%d 应被拒绝", limit)
		}
	}
}

func hasIssueCode(issues []map[string]any, code string) bool {
	for _, issue := range issues {
		if contracts.String(issue, "code") == code {
			return true
		}
	}
	return false
}
