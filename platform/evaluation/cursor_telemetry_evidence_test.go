package evaluation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validatedCursorTelemetryFixture(t *testing.T) (string, AdapterResponse, []byte) {
	t.Helper()
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"session-evidence","model":"Composer 2.5 Fast"}`,
		`{"type":"tool_call","subtype":"started","call_id":"tool-1","tool_call":{"readToolCall":{"args":{"path":"secret.txt"}}}}`,
		`{"type":"result","subtype":"success","is_error":false,"duration_ms":75,"session_id":"session-evidence","request_id":"request-evidence","result":"{\"conclusion\":{\"status\":\"PASS\"}}","usage":{"inputTokens":12,"outputTokens":3,"cacheReadTokens":2,"cacheWriteTokens":0}}`,
	}, "\n") + "\n"
	parsed, err := ParseCursorStream([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	response := AdapterResponse{
		Conclusion:   map[string]any{"status": "PASS"},
		EvidenceRefs: []string{"evidence/a"},
		Model: AdapterModel{
			Provider: "self", Name: "self", Version: "self",
			Parameters: map[string]any{"telemetry_source": CursorTelemetrySource},
		},
		Cost: AdapterCost{Amount: 0, Currency: "USD", Source: CursorTelemetrySource},
	}
	response, problem := applyCursorTelemetry(response, parsed)
	if problem != "" {
		t.Fatal(problem)
	}
	body, err := marshalCursorTelemetry(parsed)
	if err != nil {
		t.Fatal(err)
	}
	evidenceRoot := t.TempDir()
	adapterDir := filepath.Join(evidenceRoot, "adapter")
	if err := os.MkdirAll(adapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(adapterDir, "cursor-telemetry.json"), body, 0o644,
	); err != nil {
		t.Fatal(err)
	}
	return evidenceRoot, response, body
}

func TestReadVerifiedCursorTelemetryMatchesNormalizedResponse(t *testing.T) {
	root, response, body := validatedCursorTelemetryFixture(t)
	verified, err := ReadVerifiedCursorTelemetry(root, response)
	if err != nil {
		t.Fatal(err)
	}
	if string(verified.Body) != string(body) ||
		len(verified.SHA256) != 64 {
		t.Fatalf("校验后的遥测证据不完整：%+v", verified)
	}
}

func TestReadVerifiedCursorTelemetryRejectsTampering(t *testing.T) {
	t.Run("session identity mismatch", func(t *testing.T) {
		root, response, body := validatedCursorTelemetryFixture(t)
		body = []byte(strings.Replace(
			string(body), `"session-evidence"`, `"session-other"`, 1,
		))
		if err := os.WriteFile(
			filepath.Join(root, "adapter", "cursor-telemetry.json"), body, 0o644,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadVerifiedCursorTelemetry(root, response); err == nil ||
			!strings.Contains(err.Error(), "会话身份") {
			t.Fatalf("会话身份不一致未被拒绝：%v", err)
		}
	})

	t.Run("usage mismatch", func(t *testing.T) {
		root, response, body := validatedCursorTelemetryFixture(t)
		body = []byte(strings.Replace(
			string(body), `"total_tokens": 17`, `"total_tokens": 18`, 1,
		))
		if err := os.WriteFile(
			filepath.Join(root, "adapter", "cursor-telemetry.json"), body, 0o644,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadVerifiedCursorTelemetry(root, response); err == nil ||
			!strings.Contains(err.Error(), "Token 用量") {
			t.Fatalf("Token 用量不一致未被拒绝：%v", err)
		}
	})

	t.Run("response is untrusted", func(t *testing.T) {
		root, response, _ := validatedCursorTelemetryFixture(t)
		response.Cost.Source = RunnerResponseSource
		if _, err := ReadVerifiedCursorTelemetry(root, response); err == nil ||
			!strings.Contains(err.Error(), "缺少受信 Runner 遥测") {
			t.Fatalf("普通 Runner 响应未被拒绝：%v", err)
		}
	})

	t.Run("unknown field", func(t *testing.T) {
		root, response, body := validatedCursorTelemetryFixture(t)
		body = []byte(strings.Replace(
			string(body), `"cost_known": false`, `"cost_known": false, "injected": true`, 1,
		))
		if err := os.WriteFile(
			filepath.Join(root, "adapter", "cursor-telemetry.json"), body, 0o644,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadVerifiedCursorTelemetry(root, response); err == nil ||
			!strings.Contains(err.Error(), "未知字段") {
			t.Fatalf("未知遥测字段未被拒绝：%v", err)
		}
	})
}

func TestReadVerifiedCursorTelemetryRejectsSymlink(t *testing.T) {
	requireEvaluationSymlinkSupport(t)
	root, response, body := validatedCursorTelemetryFixture(t)
	target := filepath.Join(t.TempDir(), "cursor-telemetry.json")
	if err := os.WriteFile(target, body, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "adapter", "cursor-telemetry.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedCursorTelemetry(root, response); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("遥测证据符号链接未被拒绝：%v", err)
	}
}

func TestReadVerifiedRunnerTelemetryFallsBackToLegacyCursorArtifact(t *testing.T) {
	root, response, _ := validatedCursorTelemetryFixture(t)
	verified, err := ReadVerifiedRunnerTelemetry(root, response)
	if err != nil {
		t.Fatal(err)
	}
	if !verified.Legacy || verified.ArtifactName() != "cursor-telemetry.json" ||
		verified.Source != CursorTelemetrySource {
		t.Fatalf("通用读取器没有兼容旧 Cursor 遥测：%+v", verified)
	}
}
