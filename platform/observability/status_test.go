package observability

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	agentruntime "tayamaagent.local/platform/runtime"
)

func statusRun(t *testing.T, repo string, report []byte) *agentruntime.Run {
	t.Helper()
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"fixture": true})
	if err != nil {
		t.Fatal(err)
	}
	if report != nil {
		if err := run.WriteFiles([]agentruntime.RunFile{{
			Path: "evidence/trace-export.json", Data: report, Mode: 0o644,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run.Finish(map[string]any{"status": "PASS"}, "测试结果"); err != nil {
		t.Fatal(err)
	}
	return run
}

func runStatusByID(report StatusReport) map[string]RunExportStatus {
	result := map[string]RunExportStatus{}
	for _, run := range report.Runs {
		result[run.RunID] = run
	}
	return result
}

func TestStatusReportsRecentExportStatesWithoutSecrets(t *testing.T) {
	clearTraceExportEnvironment(t)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://collector.example/v1/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "Authorization=Bearer%20collector-secret")
	repo := t.TempDir()
	okRun := statusRun(t, repo, []byte(`{
	  "adapter":"otlp-http-json",
	  "exported_at":"2026-12-30T02:00:00Z",
	  "status":"ok",
	  "trace_id":"0123456789abcdef0123456789abcdef",
	  "span_count":4,
	  "http_status":200
	}`))
	failedRun := statusRun(t, repo, []byte(`{
	  "adapter":"otlp-http-json",
	  "exported_at":"2026-12-30T02:01:00Z",
	  "status":"failed",
	  "http_status":503,
	  "error":"Authorization: Bearer super-secret-token"
	}`))
	invalidRun := statusRun(t, repo, []byte(`{"broken"`))
	missingRun := statusRun(t, repo, nil)

	report, err := Status(repo, 20)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "PARTIAL" || report.Configuration.Status != "enabled" ||
		!report.Configuration.Enabled || report.Summary.OK != 1 ||
		report.Summary.Failed != 1 || report.Summary.Invalid != 1 ||
		report.Summary.Missing != 1 || report.Summary.NotConfigured != 0 {
		t.Fatalf("状态汇总不正确：%+v", report)
	}
	if len(report.Runs) != 4 || report.Runs[0].RunID != missingRun.RunID {
		t.Fatalf("最近运行没有按新到旧排列：%+v", report.Runs)
	}
	runs := runStatusByID(report)
	if runs[okRun.RunID].Status != "ok" || runs[okRun.RunID].TraceID != "0123456789abcdef0123456789abcdef" ||
		runs[failedRun.RunID].Status != "failed" || runs[invalidRun.RunID].Status != "invalid" ||
		runs[missingRun.RunID].Status != "missing" {
		t.Fatalf("单次运行状态不正确：%+v", runs)
	}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"collector-secret", "super-secret-token", "Authorization"} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("状态输出泄露了配置或请求头内容 %q：%s", forbidden, body)
		}
	}
}

func TestStatusDisabledDoesNotClassifyMissingAsFailure(t *testing.T) {
	clearTraceExportEnvironment(t)
	repo := t.TempDir()
	failedRun := statusRun(t, repo, []byte(`{
	  "adapter":"otlp-http-json",
	  "exported_at":"2026-12-30T02:01:00Z",
	  "status":"failed",
	  "error":"collector unavailable"
	}`))
	missingRun := statusRun(t, repo, nil)

	report, err := Status(repo, 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.Configuration.Status != "disabled" || report.Configuration.Enabled {
		t.Fatalf("未配置状态不正确：%+v", report.Configuration)
	}
	runs := runStatusByID(report)
	if runs[failedRun.RunID].Status != "failed" ||
		runs[missingRun.RunID].Status != "not_configured" {
		t.Fatalf("历史失败或无配置混用：%+v", runs)
	}
	if report.Summary.Failed != 1 || report.Summary.NotConfigured != 1 ||
		report.Summary.Missing != 0 {
		t.Fatalf("未配置不应计作历史失败：%+v", report.Summary)
	}
}

func TestStatusInvalidConfigurationDoesNotEchoEndpoint(t *testing.T) {
	clearTraceExportEnvironment(t)
	t.Setenv(
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"https://user:endpoint-secret@collector.example/v1/traces",
	)
	report, err := Status(t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "PARTIAL" || report.Configuration.Status != "invalid" ||
		report.Configuration.Enabled || strings.Contains(string(body), "endpoint-secret") {
		t.Fatalf("无效配置状态不正确或泄露了端点凭据：%s", body)
	}
}

func TestStatusBoundsRunsAndRejectsInvalidLimit(t *testing.T) {
	clearTraceExportEnvironment(t)
	repo := t.TempDir()
	statusRun(t, repo, nil)
	statusRun(t, repo, nil)
	latest := statusRun(t, repo, nil)

	report, err := Status(repo, 2)
	if err != nil {
		t.Fatal(err)
	}
	if report.AvailableRunCount != 3 || report.ExaminedRunCount != 2 ||
		!report.Truncated || len(report.Runs) != 2 || report.Runs[0].RunID != latest.RunID {
		t.Fatalf("状态查询没有严格按上限截断：%+v", report)
	}
	for _, limit := range []int{0, MaxStatusLimit + 1} {
		if _, err := Status(repo, limit); err == nil {
			t.Fatalf("limit=%d 应被拒绝", limit)
		}
	}
}

func TestStatusRejectsInvalidReports(t *testing.T) {
	clearTraceExportEnvironment(t)
	for _, testCase := range []struct {
		name   string
		report []byte
		want   string
	}{
		{
			name:   "oversized",
			report: bytes.Repeat([]byte("x"), int(maxStatusReportBytes)+1),
			want:   "64 KiB",
		},
		{
			name: "incomplete success",
			report: []byte(`{
			  "adapter":"otlp-http-json",
			  "exported_at":"2026-12-30T02:00:00Z",
			  "status":"ok"
			}`),
			want: "缺少必要字段",
		},
		{
			name: "string integers",
			report: []byte(`{
			  "adapter":"otlp-http-json",
			  "exported_at":"2026-12-30T02:00:00Z",
			  "status":"ok",
			  "trace_id":"0123456789abcdef0123456789abcdef",
			  "span_count":"4",
			  "http_status":"200"
			}`),
			want: "Span 数无效",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			repo := t.TempDir()
			run := statusRun(t, repo, testCase.report)
			report, err := Status(repo, 5)
			if err != nil {
				t.Fatal(err)
			}
			runs := runStatusByID(report)
			if runs[run.RunID].Status != "invalid" ||
				!strings.Contains(runs[run.RunID].Error, testCase.want) {
				t.Fatalf("无效导出报告没有被拒绝：%+v", runs[run.RunID])
			}
		})
	}
}
