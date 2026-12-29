package observability

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

type capturedOTLPRequest struct {
	body    []byte
	headers http.Header
}

func clearTraceExportEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
		"OTEL_EXPORTER_OTLP_HEADERS",
	} {
		t.Setenv(name, "")
	}
}

func finishedExportRun(t *testing.T, repo string, result map[string]any) *agentruntime.Run {
	t.Helper()
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{
		"raw_input": "RAW_SOURCE_SECRET",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.WriteJSONFile("evidence/input.json", map[string]any{
		"raw_log": "EVIDENCE_SECRET",
	}); err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("model", "PASS", agentruntime.TraceOptions{
		Tool:      "model",
		InputRef:  "evidence/input.json",
		OutputRef: "result.json",
		Detail:    "TRACE_LOG_SECRET",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(result, "测试结果"); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestExportFinishedRunSendsWhitelistedOTLP(t *testing.T) {
	clearTraceExportEnvironment(t)
	received := make(chan capturedOTLPRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		received <- capturedOTLPRequest{body: body, headers: request.Header.Clone()}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{}`))
	}))
	defer server.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", server.URL+"/custom/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "Authorization=Bearer%20collector-token,x-test=ok")
	t.Setenv("TAYAMA_APPLICATION", "checkout")
	t.Setenv("TAYAMA_REQUIREMENT_ID", "REQ-123")
	t.Setenv("TAYAMA_BASELINE", "main")
	t.Setenv("TAYAMA_TRIGGER_BY", "alice")
	t.Setenv("TAYAMA_WORKFLOW_ID", "workflow-123")
	unregister := EnableTraceExport()
	defer unregister()
	repo := t.TempDir()
	run := finishedExportRun(t, repo, map[string]any{
		"status":        "PASS",
		"evidence_refs": []string{"evidence/input.json"},
		"raw_result":    "RAW_RESULT_SECRET",
		"model": map[string]any{
			"provider": "openai",
			"name":     "test-model",
			"version":  "2026-12",
			"parameters": map[string]any{
				"prompt": "MODEL_PROMPT_SECRET",
			},
		},
	})
	captured := <-received
	if captured.headers.Get("Authorization") != "Bearer collector-token" ||
		captured.headers.Get("x-test") != "ok" ||
		captured.headers.Get("Content-Type") != "application/json" {
		t.Fatalf("OTLP 请求头不正确：%+v", captured.headers)
	}
	var payload otlpTraceRequest
	if err := json.Unmarshal(captured.body, &payload); err != nil {
		t.Fatalf("OTLP 请求不是有效 JSON：%v\n%s", err, captured.body)
	}
	spans := payload.ResourceSpans[0].ScopeSpans[0].Spans
	if len(spans) != 4 {
		t.Fatalf("应导出一个运行根 Span 和三个 Trace Span，实际 %d：%s", len(spans), captured.body)
	}
	body := string(captured.body)
	for _, expected := range []string{
		`"tayama.run.id"`, run.RunID, `"tayama.application"`, `"checkout"`,
		`"tayama.evidence.refs"`, `"evidence/input.json"`, `"create_run"`, `"model"`,
		`"write_result"`, `"langfuse.session.id"`, `"workflow-123"`,
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("OTLP 请求缺少 %q：%s", expected, body)
		}
	}
	for _, forbidden := range []string{
		"RAW_SOURCE_SECRET", "RAW_RESULT_SECRET", "MODEL_PROMPT_SECRET",
		"TRACE_LOG_SECRET", "EVIDENCE_SECRET", "collector-token", "repo_root",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("OTLP 请求泄露了不应导出的内容 %q：%s", forbidden, body)
		}
	}

	after, err := run.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if after.Result["status"] != "PASS" {
		t.Fatal("Trace 导出改变了运行结论")
	}
	traceAfter, err := run.TraceRecords()
	if err != nil {
		t.Fatal(err)
	}
	if len(traceAfter) != 3 {
		t.Fatalf("Trace 导出不应改写事实 Trace，实际 %d 条", len(traceAfter))
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("写入导出状态后完整性校验失败：%v", err)
	}
	report, err := contracts.ReadObject(filepath.Join(run.Path, "evidence", "trace-export.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(report, "status") != "ok" || contracts.IntValue(report["span_count"]) != 4 {
		t.Fatalf("Trace 导出报告不正确：%+v", report)
	}
	if contracts.String(report, "result_sha256") != after.ResultSHA256 {
		t.Fatal("Trace 导出报告没有绑定原始结果摘要")
	}
}

func TestExportFailureDoesNotChangeRun(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "http error", status: http.StatusServiceUnavailable, body: `{"error":"REMOTE_SECRET"}`},
		{name: "partial success", status: http.StatusOK, body: `{"partialSuccess":{"rejectedSpans":"1"}}`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			clearTraceExportEnvironment(t)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(testCase.status)
				_, _ = writer.Write([]byte(testCase.body))
			}))
			defer server.Close()
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", server.URL)
			unregister := EnableTraceExport()
			defer unregister()

			repo := t.TempDir()
			run := finishedExportRun(t, repo, map[string]any{
				"status":        "PASS",
				"evidence_refs": []string{"evidence/input.json"},
			})
			after, err := run.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if after.Result["status"] != "PASS" {
				t.Fatal("导出失败改变了运行结论")
			}
			traceAfter, err := run.TraceRecords()
			if err != nil {
				t.Fatal(err)
			}
			if len(traceAfter) != 3 {
				t.Fatalf("导出失败不应向事实 Trace 追加内容，实际 %d 条", len(traceAfter))
			}
			if err := run.VerifyIntegrity(); err != nil {
				t.Fatalf("导出失败后本地完整性校验失败：%v", err)
			}
			report, err := contracts.ReadObject(filepath.Join(run.Path, "evidence", "trace-export.json"))
			if err != nil {
				t.Fatal(err)
			}
			if contracts.String(report, "status") != "failed" ||
				strings.Contains(contracts.String(report, "error"), "REMOTE_SECRET") {
				t.Fatalf("Trace 导出失败报告不正确：%+v", report)
			}
			if contracts.String(report, "result_sha256") != after.ResultSHA256 {
				t.Fatal("Trace 导出失败报告没有绑定原始结果摘要")
			}
		})
	}
}

func TestTraceExportConfiguration(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		clearTraceExportEnvironment(t)
		_, enabled, err := traceExportConfigFromEnvironment()
		if err != nil || enabled {
			t.Fatalf("未配置时导出应关闭：enabled=%v err=%v", enabled, err)
		}
	})
	t.Run("base endpoint appends signal path", func(t *testing.T) {
		clearTraceExportEnvironment(t)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector.example/base/")
		t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer%20secret,x-tenant=acme")
		config, enabled, err := traceExportConfigFromEnvironment()
		if err != nil || !enabled {
			t.Fatalf("配置加载失败：enabled=%v err=%v", enabled, err)
		}
		if config.endpoint != "https://collector.example/base/v1/traces" {
			t.Fatalf("基础地址路径不正确：%s", config.endpoint)
		}
		if config.headers.Get("Authorization") != "Bearer secret" || config.headers.Get("x-tenant") != "acme" {
			t.Fatalf("请求头解析不正确：%+v", config.headers)
		}
	})
	t.Run("invalid endpoint", func(t *testing.T) {
		clearTraceExportEnvironment(t)
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "file:///private/token")
		_, enabled, err := traceExportConfigFromEnvironment()
		if !enabled || err == nil {
			t.Fatalf("非法协议必须拒绝：enabled=%v err=%v", enabled, err)
		}
	})
}
