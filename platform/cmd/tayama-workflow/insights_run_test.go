package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func TestInsightsArchiveRequiresConsentBeforeReadingSession(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"insights", "archive",
		"--repo-root", repo,
		"--session", filepath.Join(repo, "missing-session.json"),
	}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "--consent") {
		t.Fatalf("缺少同意时应先拒绝读取：%d %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "runs")); !os.IsNotExist(err) {
		t.Fatalf("缺少同意时不应创建运行记录：%v", err)
	}
}

func TestInsightsArchiveThenReport(t *testing.T) {
	repo := t.TempDir()
	sessionPath := filepath.Join(t.TempDir(), "session.json")
	session := `{
	  "schema_version": 1,
	  "source": "chat-export",
	  "session_id": "session-001",
	  "messages": [
	    {"id": "m1", "role": "user", "text": "补充规则：token=abcdefghijklmnop"},
	    {"id": "m2", "role": "assistant", "text": "已记录"}
	  ],
	  "signals": [
	    {"kind": "supplement_knowledge", "message_id": "m1", "note": "补充团队规则"}
	  ]
	}`
	if err := os.WriteFile(sessionPath, []byte(session), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"insights", "archive",
		"--repo-root", repo,
		"--session", sessionPath,
		"--consent",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("会话归档失败：%d %s", code, stderr.String())
	}
	var archived map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &archived); err != nil {
		t.Fatal(err)
	}
	if contracts.String(archived, "status") != "PASS" ||
		contracts.String(archived, "insights_action") != "archive" ||
		!contracts.Bool(archived, "consent") ||
		contracts.String(archived, "run_id") == "" {
		t.Fatalf("会话归档输出不正确：%v", archived)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"insights", "report", "--repo-root", repo}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("会话洞察失败：%d %s", code, stderr.String())
	}
	var report map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if contracts.String(report, "status") != "PASS" ||
		contracts.String(report, "insights_action") != "report" ||
		contracts.IntValue(report["archive_count"]) != 1 {
		t.Fatalf("会话洞察输出不正确：%v", report)
	}
}

func TestInsightsReportRejectsMalformedCaseBeforeCreatingRun(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"insights", "report",
		"--repo-root", repo,
		"--case", "diagnose:",
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("无效 Case 必须返回 2：%d %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "runs")); !os.IsNotExist(err) {
		t.Fatalf("无效参数不应创建报告运行：%v", err)
	}
}

func TestInsightsReportRejectsInvalidArchiveLimitBeforeCreatingRun(t *testing.T) {
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"insights", "report",
		"--repo-root", repo,
		"--max-archives", "0",
	}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "--max-archives") {
		t.Fatalf("无效归档上限必须返回 2：%d %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "runs")); !os.IsNotExist(err) {
		t.Fatalf("无效归档上限不应创建报告运行：%v", err)
	}
}
