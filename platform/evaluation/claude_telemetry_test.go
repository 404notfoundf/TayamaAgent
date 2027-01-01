package evaluation

import "testing"

func TestParseClaudeStreamExtractsResultAndTelemetry(t *testing.T) {
	stream := "{\"type\":\"tayama_runner\",\"protocol\":\"claude-code-stream-json\",\"model\":{\"provider\":\"anthropic\",\"name\":\"claude-sonnet-4-6\",\"version\":\"2.1.357\",\"parameters\":{}}}\n" +
		"{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"session-claude-1\"}\n" +
		"{\"type\":\"assistant\",\"message\":{\"model\":\"claude-sonnet-4-6-20250929\",\"content\":[{\"type\":\"tool_use\",\"id\":\"tool-1\",\"name\":\"Read\"}]}}\n" +
		"{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"session_id\":\"session-claude-1\",\"num_turns\":2,\"result\":\"{\\\"conclusion\\\":{\\\"status\\\":\\\"PASS\\\"},\\\"evidence_refs\\\":[\\\"evidence/diff.patch\\\"]}\",\"total_cost_usd\":0.012,\"usage\":{\"input_tokens\":10,\"output_tokens\":5,\"cache_read_input_tokens\":4,\"cache_creation_input_tokens\":2}}\n"
	envelope, problem := parseClaudeStream([]byte(stream), false)
	if problem != "" {
		t.Fatal(problem)
	}
	if envelope.Telemetry.Adapter != claudeStreamProtocol || envelope.Telemetry.Model.Name != "claude-sonnet-4-6-20250929" ||
		envelope.Telemetry.SessionID != "session-claude-1" ||
		envelope.Telemetry.Turns != 2 || envelope.Telemetry.Usage.InputTokens != 10 ||
		envelope.Telemetry.Usage.CacheReadTokens != 4 || envelope.Telemetry.Usage.CacheWriteTokens != 2 ||
		envelope.Telemetry.Usage.TotalTokens != 21 || envelope.Telemetry.Cost.Amount != 0.012 ||
		len(envelope.Telemetry.ToolCalls) != 1 || envelope.Telemetry.ToolCalls[0].Name != "Read" {
		t.Fatalf("unexpected Claude telemetry: %+v", envelope.Telemetry)
	}
	if _, problem := parseClaudeStream([]byte(stream+`{"type":"system"}`), false); problem == "" {
		t.Fatal("Claude events after the terminal result must be rejected")
	}
}

func TestParseClaudeStreamRejectsInvalidResults(t *testing.T) {
	metadata := "{\"type\":\"tayama_runner\",\"protocol\":\"claude-code-stream-json\",\"model\":{\"provider\":\"anthropic\",\"name\":\"claude-sonnet-4-6\",\"version\":\"2.1.357\",\"parameters\":{}}}"
	streams := []string{
		metadata,
		metadata + "\n{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"s\"}\n{\"type\":\"result\",\"subtype\":\"error\",\"is_error\":true}",
		metadata + "\n{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"s\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"session_id\":\"s\",\"num_turns\":1,\"result\":\"{}\",\"total_cost_usd\":0,\"usage\":{\"input_tokens\":-1,\"output_tokens\":0}}",
	}
	for _, stream := range streams {
		if _, problem := parseClaudeStream([]byte(stream), false); problem == "" {
			t.Fatalf("expected Claude stream rejection for %q", stream)
		}
	}
}
