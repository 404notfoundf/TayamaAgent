package insights

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

const cursorSessionFixture = `{"type":"system","subtype":"init","session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7","model":"Composer 2.5 Fast","permissionMode":"default"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"补充规则：token=abcdefghijklmnop"}]},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}
{"type":"tool_call","subtype":"started","call_id":"tool-1","tool_call":{"editToolCall":{"args":{"path":"/workspace/hi.txt","streamContent":"tool-secret"}}},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}
{"type":"tool_call","subtype":"completed","call_id":"tool-1","tool_call":{"editToolCall":{"result":{"diffString":"diff-secret"}}},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"已确认并记录。"}]},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}
{"type":"result","subtype":"success","duration_ms":2641,"is_error":false,"result":"已确认并记录。","session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7","request_id":"request-001","usage":{"inputTokens":11111,"outputTokens":158,"cacheReadTokens":14272,"cacheWriteTokens":0}}
`

func TestParseCursorSessionImportsStrictRedactedTelemetry(t *testing.T) {
	session, err := ParseCursorSession([]byte(cursorSessionFixture))
	if err != nil {
		t.Fatal(err)
	}
	if session.SchemaVersion != SchemaVersion ||
		session.Source != "cursor" ||
		session.SessionID != "4da6bbd8-3342-48ac-8b8e-136cceaa72e7" ||
		len(session.Messages) != 2 ||
		len(session.Signals) != 0 ||
		session.Metrics == nil {
		t.Fatalf("导入会话结构不正确：%+v", session)
	}
	if session.Messages[0].Role != "user" ||
		strings.Contains(session.Messages[0].Text, "abcdefghijklmnop") ||
		!strings.Contains(session.Messages[0].Text, "[REDACTED]") ||
		session.Messages[1].Role != "assistant" ||
		session.Messages[1].Text != "已确认并记录。" {
		t.Fatalf("导入消息未正确脱敏：%+v", session.Messages)
	}
	metrics := session.Metrics
	if metrics.Model.Provider != "cursor" ||
		metrics.Model.Name != "Composer 2.5 Fast" ||
		metrics.Model.Version != "unreported" ||
		metrics.Usage.InputTokens != 11111 ||
		metrics.Usage.OutputTokens != 158 ||
		metrics.Usage.CacheReadTokens != 14272 ||
		metrics.Usage.TotalTokens != 25541 ||
		metrics.Turns != 1 ||
		metrics.DurationMS != 2641 ||
		metrics.ToolCalls != 1 ||
		len(metrics.ToolNames) != 1 ||
		metrics.ToolNames[0] != "Edit" ||
		metrics.RequestID != "request-001" ||
		metrics.Source != "cursor-cli-stream-json" {
		t.Fatalf("Cursor 遥测统计不正确：%+v", metrics)
	}
	body, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"abcdefghijklmnop", "tool-secret", "diff-secret"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("导入会话泄露了 %q：%s", secret, body)
		}
	}
}

func TestParseCursorSessionRejectsMissingOrInvalidTelemetry(t *testing.T) {
	tests := []struct {
		name   string
		stream string
		needle string
	}{
		{
			name:   "missing model",
			stream: `{"type":"result","subtype":"success","duration_ms":2,"result":"x","session_id":"s1","usage":{"inputTokens":1}}`,
			needle: "真实模型",
		},
		{
			name:   "missing usage",
			stream: `{"type":"system","session_id":"s1","model":"m1"}` + "\n" + `{"type":"result","subtype":"success","duration_ms":2,"result":"x","session_id":"s1"}`,
			needle: "Token usage",
		},
		{
			name:   "empty usage",
			stream: `{"type":"system","session_id":"s1","model":"m1"}` + "\n" + `{"type":"result","subtype":"success","duration_ms":2,"result":"x","session_id":"s1","usage":{}}`,
			needle: "Token usage",
		},
		{
			name:   "missing duration",
			stream: `{"type":"system","session_id":"s1","model":"m1"}` + "\n" + `{"type":"result","subtype":"success","result":"x","session_id":"s1","usage":{"inputTokens":1}}`,
			needle: "duration_ms",
		},
		{
			name:   "failed result",
			stream: `{"type":"result","subtype":"error","is_error":true,"error":"failed","duration_ms":2,"session_id":"s1","model":"m1","usage":{"inputTokens":1}}`,
			needle: "未成功",
		},
		{
			name:   "inconsistent total",
			stream: `{"type":"system","session_id":"s1","model":"m1"}` + "\n" + `{"type":"result","subtype":"success","duration_ms":2,"result":"x","session_id":"s1","usage":{"inputTokens":1,"totalTokens":99}}`,
			needle: "总量",
		},
		{
			name:   "malformed line",
			stream: "{\"type\":\"system\"}\nnot-json\n{\"type\":\"result\"}",
			needle: "无效",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseCursorSession([]byte(test.stream))
			if err == nil || !strings.Contains(err.Error(), test.needle) {
				t.Fatalf("应拒绝无效 Cursor 会话并包含 %q：%v", test.needle, err)
			}
		})
	}
	if _, err := ParseCursorSession(make([]byte, maxSessionFileBytes+1)); err == nil ||
		!strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("超限 Cursor 会话应被拒绝：%v", err)
	}
}

func TestLoadSessionAutoDetectsCursorAndNativeFormats(t *testing.T) {
	root := t.TempDir()
	cursorPath := filepath.Join(root, "cursor.jsonl")
	if err := os.WriteFile(cursorPath, []byte(cursorSessionFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	nativeBody, err := json.Marshal(exampleSession(""))
	if err != nil {
		t.Fatal(err)
	}
	nativePath := filepath.Join(root, "session.json")
	if err := os.WriteFile(nativePath, nativeBody, 0o644); err != nil {
		t.Fatal(err)
	}

	cursor, err := LoadSession(cursorPath)
	if err != nil || cursor.Metrics == nil || cursor.Metrics.Model.Name != "Composer 2.5 Fast" {
		t.Fatalf("自动识别 Cursor 会话失败：%+v %v", cursor, err)
	}
	native, err := LoadSession(nativePath)
	if err != nil || native.SessionID != "session-001" {
		t.Fatalf("自动识别原生会话失败：%+v %v", native, err)
	}
	if _, err := LoadSessionWithFormat(cursorPath, SessionFormatSession); err == nil {
		t.Fatal("显式原生格式不得接受 Cursor 流")
	}
	if _, err := LoadSessionWithFormat(nativePath, SessionFormatCursor); err == nil {
		t.Fatal("显式 Cursor 格式不得接受原生归档")
	}
}

func TestParseCursorSessionAcceptsNestedUsageSnapshot(t *testing.T) {
	stream := `{"type":"system","subtype":"init","session_id":"nested-session","model":{"provider":"cursor","name":"Composer 2.5 Fast","version":"2026.08"}}
{"type":"user","message":{"content":[{"type":"text","text":"用户补充规则"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"已记录。"}]}}
{"type":"result","subtype":"success","durationMs":88,"result":"已记录。","usageSnapshot":{"snapshot":{"prompt_tokens":12,"completion_tokens":3,"cache_read_input_tokens":5,"total_tokens":20}}}
`
	session, err := ParseCursorSession([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if session.Metrics == nil || session.Metrics.DurationMS != 88 ||
		session.Metrics.Usage.InputTokens != 12 ||
		session.Metrics.Usage.OutputTokens != 3 ||
		session.Metrics.Usage.CacheReadTokens != 5 ||
		session.Metrics.Usage.TotalTokens != 20 ||
		session.Metrics.Model.Name != "Composer 2.5 Fast" ||
		session.Metrics.Model.Version != "2026.08" {
		t.Fatalf("嵌套 usage snapshot 未正确导入：%+v", session.Metrics)
	}
}

func TestArchiveCursorSessionStoresAndReportsRealMetrics(t *testing.T) {
	repo := t.TempDir()
	session, err := ParseCursorSession([]byte(cursorSessionFixture))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Archive(repo, session, false); err == nil {
		t.Fatal("未显式同意时必须拒绝归档")
	}
	archived, err := Archive(repo, session, true)
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := contracts.Object(archived["session_metrics"])
	if !ok ||
		contracts.IntValue(stored["turns"]) != 1 ||
		contracts.IntValue(stored["tool_calls"]) != 1 ||
		contracts.IntValue(stored["duration_ms"]) != 2641 {
		t.Fatalf("归档缺少真实会话遥测：%+v", archived["session_metrics"])
	}
	report, err := Report(repo, ReportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	summary, ok := contracts.Object(report["session_metrics"])
	if !ok ||
		contracts.IntValue(summary["sessions_with_metrics"]) != 1 ||
		contracts.IntValue(summary["tool_calls"]) != 1 ||
		contracts.IntValue(summary["turns"]) != 1 ||
		contracts.IntValue(summary["duration_ms"]) != 2641 {
		t.Fatalf("洞察报告遥测汇总不正确：%+v", report["session_metrics"])
	}
	usage, ok := contracts.Object(summary["token_usage"])
	if !ok || contracts.IntValue(usage["total_tokens"]) != 25541 {
		t.Fatalf("洞察报告 Token 汇总不正确：%+v", summary["token_usage"])
	}
	models := contracts.Objects(summary["models"])
	if len(models) != 1 ||
		contracts.String(models[0], "name") != "Composer 2.5 Fast" ||
		contracts.IntValue(models[0]["session_count"]) != 1 {
		t.Fatalf("洞察报告模型汇总不正确：%+v", models)
	}
}
