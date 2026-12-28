package runtime

import (
	"strings"
	"testing"
)

func environmentValues(environment []string) map[string]string {
	result := make(map[string]string, len(environment))
	for _, item := range environment {
		name, value, found := strings.Cut(item, "=")
		if found {
			result[strings.ToUpper(name)] = value
		}
	}
	return result
}

func TestDiagnosticEnvironmentDropsCredentialsAndKeepsToolPaths(t *testing.T) {
	environment := diagnosticEnvironment([]string{
		"PATH=C:\\tools",
		"HOME=C:\\Users\\alice",
		"NO_COLOR=1",
		"OPENAI_API_KEY=must-not-leak",
		"AWS_SECRET_ACCESS_KEY=must-not-leak",
		"PYTHONPATH=C:\\untrusted-python",
		"PYTHONIOENCODING=cp1252",
		"TAYAMA_TRIGGER_BY=private-user",
	})
	values := environmentValues(environment)
	for _, key := range []string{"PATH", "HOME", "NO_COLOR"} {
		if values[key] == "" {
			t.Fatalf("安全环境变量 %s 未保留：%v", key, values)
		}
	}
	for _, key := range []string{
		"OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY", "PYTHONPATH", "TAYAMA_TRIGGER_BY",
	} {
		if _, exists := values[key]; exists {
			t.Fatalf("敏感环境变量 %s 泄漏到诊断命令：%v", key, values)
		}
	}
	if values["PYTHONIOENCODING"] != "utf-8" || values["PYTHONDONTWRITEBYTECODE"] != "1" {
		t.Fatalf("Python 环境未收敛：%v", values)
	}
}
