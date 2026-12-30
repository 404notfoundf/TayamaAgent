package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	agentruntime "tayamaagent.local/platform/runtime"
)

func TestObservabilityStatusCommand(t *testing.T) {
	for _, name := range []string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
		"OTEL_EXPORTER_OTLP_HEADERS",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://collector.example/v1/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "Authorization=Bearer%20cli-secret")
	repo := t.TempDir()
	runRecord, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"fixture": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := runRecord.WriteFiles([]agentruntime.RunFile{{
		Path: "evidence/trace-export.json",
		Data: []byte(`{
		  "adapter":"otlp-http-json",
		  "exported_at":"2026-12-30T02:00:00Z",
		  "status":"failed",
		  "error":"Authorization: Bearer report-secret"
		}`),
		Mode: 0o644,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := runRecord.Finish(map[string]any{"status": "PASS"}, "测试结果"); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"observability", "status", "--repo-root", repo, "--limit", "1",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("observability status 失败：%d %s", code, stderr.String())
	}
	var report map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	summary, _ := report["summary"].(map[string]any)
	if report["status"] != "PARTIAL" || summary["failed"] != float64(1) {
		t.Fatalf("状态输出不正确：%s", stdout.String())
	}
	for _, forbidden := range []string{"cli-secret", "report-secret", "Authorization"} {
		if strings.Contains(stdout.String(), forbidden) {
			t.Fatalf("CLI 输出泄露配置或请求头内容 %q：%s", forbidden, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"observability", "status", "--repo-root", repo, "--limit", "0",
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("非法 limit 必须返回 2：%d %s", code, stderr.String())
	}
}
