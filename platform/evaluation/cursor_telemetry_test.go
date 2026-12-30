package evaluation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCursorStreamExtractsResultAndTelemetry(t *testing.T) {
	modelResponse := `{"conclusion":{"status":"PASS"}}`
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"session-1","model":"gpt-5.3-codex"}`,
		`{"type":"assistant","session_id":"session-1","message":{"model":"gpt-5.3-codex","content":[{"type":"tool_use","id":"call-1","name":"ReadFile"}]}}`,
		`{"type":"tool_call","subtype":"started","call_id":"call-edit","session_id":"session-1","tool_call":{"editToolCall":{"args":{"token":"secret-tool-argument"}}}}`,
		`{"type":"tool_call","subtype":"completed","call_id":"call-edit","session_id":"session-1","tool_call":{"editToolCall":{"result":{"diffString":"secret-diff"}}}}`,
		`{"type":"tool_call","name":"RunCommand","id":"call-2","input":{"token":"secret-tool-argument"}}`,
		`{"type":"result","subtype":"success","is_error":false,"num_turns":2,"duration_ms":1234,"request_id":"request-1","result":` +
			mustJSONQuote(modelResponse) +
			`,"usage":{"inputTokens":120,"outputTokens":30,"cacheReadTokens":80,"cacheWriteTokens":10,"reasoningTokens":7}}`,
	}, "\n") + "\n"

	parsed, err := ParseCursorStream([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if string(parsed.Result) != modelResponse ||
		parsed.Model.Provider != "cursor" ||
		parsed.Model.Name != "gpt-5.3-codex" ||
		parsed.SessionID != "session-1" ||
		parsed.RequestID != "request-1" ||
		parsed.Turns != 2 ||
		parsed.DurationMS != 1234 ||
		parsed.Status != "success" ||
		parsed.Usage.InputTokens != 120 ||
		parsed.Usage.OutputTokens != 30 ||
		parsed.Usage.CacheReadTokens != 80 ||
		parsed.Usage.CacheWriteTokens != 10 ||
		parsed.Usage.ReasoningTokens != 7 ||
		parsed.Usage.TotalTokens != 240 ||
		len(parsed.ToolCalls) != 3 ||
		parsed.ToolCalls[0].Name != "ReadFile" ||
		parsed.ToolCalls[1].Name != "Edit" ||
		parsed.ToolCalls[1].ID != "call-edit" ||
		parsed.ToolCalls[1].Type != "editToolCall" ||
		parsed.ToolCalls[1].Status != "completed" ||
		parsed.ToolCalls[2].Name != "RunCommand" {
		t.Fatalf("unexpected parsed stream: %+v", parsed)
	}
	telemetry, err := json.Marshal(parsed.Telemetry())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(telemetry), "secret-tool-argument") ||
		strings.Contains(string(telemetry), "secret-diff") ||
		strings.Contains(string(telemetry), `"result"`) {
		t.Fatalf("telemetry included response or tool arguments: %s", telemetry)
	}
}

func TestParseCursorStreamMatchesRealCursorToolCallFixture(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","apiKeySource":"login","cwd":"/workspace","session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7","model":"Composer 2.5 Fast","permissionMode":"default"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"secret prompt"}]},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}`,
		`{"type":"tool_call","subtype":"started","call_id":"tool-1","tool_call":{"editToolCall":{"args":{"path":"/workspace/hi.txt","streamContent":"secret content"}}},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}`,
		`{"type":"tool_call","subtype":"completed","call_id":"tool-1","tool_call":{"editToolCall":{"result":{"diffString":"secret diff"}}},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]},"session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7"}`,
		`{"type":"result","subtype":"success","duration_ms":2641,"is_error":false,"result":"{\"conclusion\":{\"status\":\"PASS\"}}","session_id":"4da6bbd8-3342-48ac-8b8e-136cceaa72e7","request_id":"d10cd620-e597-4181-a4af-cd3bdacbdbdb","usage":{"inputTokens":11111,"outputTokens":158,"cacheReadTokens":14272,"cacheWriteTokens":0}}`,
	}, "\n") + "\n"

	parsed, err := ParseCursorStream([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Model.Name != "Composer 2.5 Fast" ||
		parsed.Usage.InputTokens != 11111 ||
		parsed.Usage.OutputTokens != 158 ||
		parsed.Usage.CacheReadTokens != 14272 ||
		parsed.Usage.TotalTokens != 25541 ||
		len(parsed.ToolCalls) != 1 ||
		parsed.ToolCalls[0].Name != "Edit" ||
		parsed.ToolCalls[0].ID != "tool-1" ||
		parsed.ToolCalls[0].Status != "completed" {
		t.Fatalf("real Cursor fixture parsed incorrectly: %+v", parsed)
	}
	body, err := json.Marshal(parsed.Telemetry())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"secret prompt", "secret content", "secret diff"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("telemetry leaked %q: %s", secret, body)
		}
	}
}

func TestParseCursorStreamSupportsSnakeCaseAndSnapshotUsage(t *testing.T) {
	stream := strings.Join([]string{
		"\ufeff" + `{"type":"system","subtype":"init"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_call","id":"tool-1","name":"read_file"},{"type":"text","text":"ignored"}]}}`,
		`{"type":"result","subtype":"success","durationMs":99,"sessionId":"session-2","requestId":"request-2","model":{"model_id":"deepseek-v4.1","provider":"cline-pass"},"result":{"conclusion":{"ok":true}},"usageSnapshot":{"snapshot":{"prompt_tokens":50,"completion_tokens":8,"cache_read_input_tokens":20,"cache_creation_input_tokens":5,"total_tokens":83}}}`,
	}, "\r\n")
	parsed, err := ParseCursorStream([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Model.Name != "deepseek-v4.1" || parsed.Model.Provider != "cline-pass" ||
		parsed.DurationMS != 99 || parsed.SessionID != "session-2" ||
		parsed.RequestID != "request-2" ||
		parsed.Usage.InputTokens != 50 || parsed.Usage.OutputTokens != 8 ||
		parsed.Usage.CacheReadTokens != 20 || parsed.Usage.CacheWriteTokens != 5 ||
		parsed.Usage.TotalTokens != 83 || len(parsed.ToolCalls) != 1 ||
		parsed.ToolCalls[0].ID != "tool-1" ||
		!json.Valid(parsed.Result) {
		t.Fatalf("unexpected snake-case result: %+v result=%s", parsed, parsed.Result)
	}
}

func TestParseCursorStreamReportsFailedResult(t *testing.T) {
	stream := `{"type":"result","subtype":"error_max_budget","is_error":true,"error":"budget exhausted","usage":{"input_tokens":1}}`
	parsed, err := ParseCursorStream([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Status != "error_max_budget" || parsed.Error != "budget exhausted" ||
		parsed.Usage.InputTokens != 1 {
		t.Fatalf("failed result was not preserved: %+v", parsed)
	}
}

func TestParseCursorStreamRejectsInvalidShapes(t *testing.T) {
	tests := []struct {
		name   string
		stream string
		needle string
	}{
		{name: "ordinary JSON response", stream: `{"conclusion":{}}`, needle: "缺少 type"},
		{name: "malformed line", stream: "{\"type\":\"system\"}\nnot-json\n{\"type\":\"result\",\"result\":\"{}\"}", needle: "第 2 行无效"},
		{name: "missing result", stream: `{"type":"system","subtype":"init"}`, needle: "缺少 result 事件"},
		{name: "empty success", stream: `{"type":"result","subtype":"success","result":""}`, needle: "缺少 result"},
		{
			name:   "duplicate result",
			stream: "{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"{}\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"{}\"}",
			needle: "多个 result",
		},
		{
			name:   "conflicting model",
			stream: "{\"type\":\"system\",\"model\":\"model-a\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"model\":\"model-b\",\"result\":\"{}\"}",
			needle: "模型名称前后不一致",
		},
		{
			name:   "oversized line",
			stream: `{"type":"system","detail":"` + strings.Repeat("x", maxCursorStreamLineBytes) + `"}`,
			needle: "超过",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseCursorStream([]byte(test.stream))
			if err == nil || !strings.Contains(err.Error(), test.needle) {
				t.Fatalf("expected error containing %q, got %v", test.needle, err)
			}
		})
	}
}

func TestParseCursorStreamRejectsInvalidTokenTelemetry(t *testing.T) {
	tests := []struct {
		name   string
		stream string
		needle string
	}{
		{
			name:   "negative token count",
			stream: `{"type":"result","subtype":"success","result":"{}","usage":{"inputTokens":-1,"outputTokens":1}}`,
			needle: "不能为负数",
		},
		{
			name:   "fractional token count",
			stream: `{"type":"result","subtype":"success","result":"{}","usage":{"inputTokens":1.5,"outputTokens":1}}`,
			needle: "非负整数",
		},
		{
			name:   "conflicting aliases",
			stream: `{"type":"result","subtype":"success","result":"{}","usage":{"inputTokens":10,"input_tokens":11,"outputTokens":1}}`,
			needle: "别名",
		},
		{
			name: "conflicting snapshots",
			stream: strings.Join([]string{
				`{"type":"system","usage":{"inputTokens":10,"outputTokens":1}}`,
				`{"type":"result","subtype":"success","result":"{}","usage":{"inputTokens":20,"outputTokens":1}}`,
			}, "\n"),
			needle: "多个快照间不一致",
		},
		{
			name:   "explicit total below components",
			stream: `{"type":"result","subtype":"success","result":"{}","usage":{"inputTokens":10,"outputTokens":5,"totalTokens":14}}`,
			needle: "低于分项合计",
		},
		{
			name:   "complete components conflict with explicit total",
			stream: `{"type":"result","subtype":"success","result":"{}","usage":{"inputTokens":10,"outputTokens":5,"cacheReadTokens":2,"cacheWriteTokens":1,"totalTokens":99}}`,
			needle: "与分项合计",
		},
		{
			name:   "usage is not object",
			stream: `{"type":"result","subtype":"success","result":"{}","usage":"invalid"}`,
			needle: "必须是对象",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseCursorStream([]byte(test.stream))
			if err == nil || !strings.Contains(err.Error(), test.needle) {
				t.Fatalf("expected error containing %q, got %v", test.needle, err)
			}
		})
	}
}

func TestParseCursorStreamRejectsOversizedOutput(t *testing.T) {
	_, err := ParseCursorStream(make([]byte, MaxCursorStreamBytes+1))
	if err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("oversized stream was accepted: %v", err)
	}
}

func TestLooksLikeCursorStreamDistinguishesLegacyResponse(t *testing.T) {
	if LooksLikeCursorStream([]byte(`{"conclusion":{"status":"PASS"}}`)) {
		t.Fatal("legacy response was identified as Cursor stream-json")
	}
	if !LooksLikeCursorStream([]byte("\n{\"type\":\"system\",\"subtype\":\"init\"}\n")) {
		t.Fatal("Cursor stream-json was not identified")
	}
}

func TestCursorRunnerScriptsUseStructuredOutputAndTrustedPrompt(t *testing.T) {
	for _, name := range []string{"runner-cursor.sh", "runner-cursor.ps1"} {
		path := filepath.Join("..", "..", "scripts", name)
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		for _, needle := range []string{
			"stream-json", "TAYAMA_ADAPTER_PROMPT", "TAYAMA_AGENT_MODEL", "--model", "--trust",
		} {
			if !strings.Contains(text, needle) {
				t.Errorf("%s does not contain %q", name, needle)
			}
		}
		if strings.Contains(text, "TAYAMA_ADAPTER_OUTPUT") {
			t.Errorf("%s must emit stream-json on stdout instead of writing %s", name, "TAYAMA_ADAPTER_OUTPUT")
		}
	}
}

func TestCursorOutputOverridesSelfReportedAdapterTelemetry(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"session-real","model":"Composer 2.5 Fast"}`,
		`{"type":"tool_call","subtype":"started","call_id":"tool-real","tool_call":{"readToolCall":{"args":{"path":"secret.txt"}}}}`,
		`{"type":"result","subtype":"success","is_error":false,"duration_ms":75,"request_id":"request-real","result":"{\"conclusion\":{\"status\":\"PASS\"}}","usage":{"inputTokens":10,"outputTokens":4,"cacheReadTokens":6,"cacheWriteTokens":0}}`,
	}, "\n") + "\n"

	result, cursor, problem := unpackAdapterOutput([]byte(stream))
	if problem != "" || cursor == nil || string(result) != `{"conclusion":{"status":"PASS"}}` {
		t.Fatalf("stream was not unpacked: result=%s cursor=%+v problem=%s", result, cursor, problem)
	}
	response := AdapterResponse{
		Conclusion: map[string]any{"status": "PASS"},
		Model:      AdapterModel{Provider: "self", Name: "self-reported", Version: "fake"},
		Cost:       AdapterCost{Amount: 0, Currency: "USD", Known: true, Source: "response"},
	}
	response, problem = applyCursorTelemetry(response, *cursor)
	if problem != "" {
		t.Fatal(problem)
	}
	if response.Model.Provider != "cursor" ||
		response.Model.Name != "Composer 2.5 Fast" ||
		response.Cost.Known ||
		response.Cost.Amount != 0 ||
		response.Cost.Usage == nil ||
		response.Cost.Usage.TotalTokens != 20 ||
		response.Cost.Usage.SessionID != "session-real" ||
		response.Cost.Usage.RequestID != "request-real" ||
		response.Cost.Usage.ToolCalls != 1 ||
		len(response.Cost.Usage.ToolNames) != 1 ||
		response.Cost.Usage.ToolNames[0] != "Read" {
		t.Fatalf("Cursor telemetry did not override self-reported values: %+v", response)
	}
}

func TestCursorFailedOutputIsNotAcceptedAsModelResponse(t *testing.T) {
	stream := `{"type":"result","subtype":"error_max_budget","is_error":true,"error":"budget exhausted"}`
	result, cursor, problem := unpackAdapterOutput([]byte(stream))
	if result != nil || cursor != nil || !strings.Contains(problem, "budget exhausted") {
		t.Fatalf("failed stream was accepted: result=%s cursor=%+v problem=%s", result, cursor, problem)
	}
}

func TestPersistCursorTelemetryWritesBoundedMetadataBesideResponse(t *testing.T) {
	runDir := t.TempDir()
	workspace, err := openAdapterWorkspace(AdapterRequest{
		RunDir: runDir, EvidenceDir: filepath.Join(runDir, "evidence"),
	}, "adapter", "response.json")
	if err != nil {
		t.Fatal(err)
	}
	defer workspace.close()
	result := CursorAdapterResult{
		Model:     CursorModel{Provider: "cursor", Name: "Composer 2.5 Fast", Parameters: map[string]any{}},
		SessionID: "session-1", RequestID: "request-1", DurationMS: 75,
		Usage:     CursorUsage{InputTokens: 10, OutputTokens: 4, TotalTokens: 14},
		ToolCalls: []CursorToolCall{{Name: "Edit", ID: "call-1", Status: "completed"}},
		Status:    "success",
	}
	if err := persistCursorTelemetry(workspace, result); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(runDir, "evidence", "adapter", "cursor-telemetry.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Cursor 遥测没有写到响应文件旁：%v", err)
	}
	if !json.Valid(body) ||
		!strings.Contains(string(body), `"name": "Composer 2.5 Fast"`) ||
		!strings.Contains(string(body), `"tool_calls"`) {
		t.Fatalf("Cursor 遥测内容不完整：%s", body)
	}
	if _, err := os.Stat(filepath.Join(runDir, "evidence", "cursor-telemetry.json")); !os.IsNotExist(err) {
		t.Fatalf("Cursor 遥测写到了错误的证据目录：%v", err)
	}
}

func mustJSONQuote(value string) string {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(body)
}
