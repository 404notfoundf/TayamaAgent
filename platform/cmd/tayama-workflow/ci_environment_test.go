package main

import (
	"strings"
	"testing"
)

func TestCIEnvironmentKeepsOnlyAllowedRuntimeAndTraceValues(t *testing.T) {
	environment := ciEnvironmentFrom([]string{
		"PATH=C:\\tools",
		"HOME=C:\\Users\\alice",
		"NO_COLOR=1",
		"OPENAI_API_KEY=must-not-leak",
		"GITHUB_TOKEN=must-not-leak",
		"AWS_SECRET_ACCESS_KEY=must-not-leak",
		"PYTHONPATH=C:\\untrusted",
		"TAYAMA_PRIVATE_TOKEN=must-not-leak",
		"TAYAMA_CACHE_DIR=D:\\TayamaAgent\\cache",
		"TAYAMA_ADMISSION_ACTIONS_RUN_ID=123456789",
		"TAYAMA_TRIGGER_BY=alice",
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4317",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://collector:4318/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS=Authorization=Bearer trace-token",
	}, "workflow-1", "main")
	values := map[string]string{}
	for _, item := range environment {
		key, value, found := strings.Cut(item, "=")
		if found {
			values[strings.ToUpper(key)] = value
		}
	}
	for _, key := range []string{"PATH", "HOME", "NO_COLOR"} {
		if values[key] == "" {
			t.Fatalf("安全环境变量 %s 未保留：%v", key, values)
		}
	}
	for _, key := range []string{
		"OPENAI_API_KEY", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY",
		"PYTHONPATH", "TAYAMA_PRIVATE_TOKEN",
	} {
		if _, exists := values[key]; exists {
			t.Fatalf("敏感环境变量 %s 泄漏到 CI 门禁：%v", key, values)
		}
	}
	expected := map[string]string{
		"TAYAMA_ADMISSION_ACTIONS_RUN_ID":    "123456789",
		"TAYAMA_BASELINE":                    "main",
		"TAYAMA_CACHE_DIR":                   "D:\\TayamaAgent\\cache",
		"TAYAMA_TRIGGER_KIND":                "ci",
		"TAYAMA_TRIGGER_BY":                  "alice",
		"TAYAMA_WORKFLOW_ID":                 "workflow-1",
		"OTEL_EXPORTER_OTLP_ENDPOINT":        "http://collector:4317",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://collector:4318/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS":  "Authorization=Bearer trace-token",
	}
	for key, value := range expected {
		if values[key] != value {
			t.Fatalf("CI 环境变量 %s=%q，期望 %q：%v", key, values[key], value, values)
		}
	}
}
