package evaluation

import (
	"strings"
	"testing"
)

func TestParseCodexStreamExtractsTrustedTelemetryAndResult(t *testing.T) {
	envelope, problem := parseCodexStream(codexAdapterTestStream(false), false)
	if problem != "" {
		t.Fatal(problem)
	}
	if envelope.Protocol != TrustedRunnerProtocol ||
		envelope.Telemetry.Source != TrustedRunnerTelemetrySource ||
		envelope.Telemetry.Adapter != codexStreamProtocol ||
		envelope.Telemetry.Model.Provider != "codex" ||
		envelope.Telemetry.Model.Name != "deepseek-current" ||
		envelope.Telemetry.Model.Version != "codex-cli_0.180.0" ||
		envelope.Telemetry.SessionID != "codex-session" ||
		envelope.Telemetry.RequestID != "codex-exec:codex-session" ||
		envelope.Telemetry.Usage == nil ||
		envelope.Telemetry.Usage.InputTokens != 50 ||
		envelope.Telemetry.Usage.CacheReadTokens != 40 ||
		envelope.Telemetry.Usage.CacheWriteTokens != 10 ||
		envelope.Telemetry.Usage.OutputTokens != 20 ||
		envelope.Telemetry.Usage.ReasoningTokens != 5 ||
		envelope.Telemetry.Usage.TotalTokens != 120 ||
		len(envelope.Telemetry.ToolCalls) != 1 ||
		envelope.Telemetry.ToolCalls[0].Name != "exec_command" ||
		!reflectStringsEqual(envelope.Telemetry.Usage.ToolNames, []string{"exec_command"}) {
		t.Fatalf("Codex CLI 事件没有转换为通用 Runner 遥测：%+v", envelope)
	}
	if envelope.Payload["conclusion"] == nil ||
		envelope.Payload["model"] != nil ||
		envelope.Payload["cost"] != nil {
		t.Fatalf("Codex 最终响应未严格提取或保留了自报遥测：%+v", envelope.Payload)
	}
}

func TestParseCodexStreamRejectsIncompleteOrInvalidArtifacts(t *testing.T) {
	valid := string(codexAdapterTestStream(false))
	lines := strings.Split(strings.TrimSpace(valid), "\n")
	final := lines[4]
	usage := lines[5]
	tests := []struct {
		name    string
		stream  string
		problem string
	}{
		{
			name:    "missing metadata",
			stream:  strings.Join(lines[1:], "\n"),
			problem: "metadata",
		},
		{
			name: "metadata has unknown field",
			stream: strings.Replace(
				lines[0], `"parameters":{}}`, `"parameters":{}},"extra":true`, 1,
			) + "\n" + strings.Join(lines[1:], "\n"),
			problem: "未知字段",
		},
		{
			name: "missing thread",
			stream: strings.Join(
				[]string{lines[0], lines[2], final, usage}, "\n",
			),
			problem: "thread.started",
		},
		{
			name: "missing final message",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2], lines[3], usage}, "\n",
			),
			problem: "agent_message",
		},
		{
			name: "missing usage",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2], lines[3], final}, "\n",
			),
			problem: "turn.completed",
		},
		{
			name: "fractional usage",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2], final,
					strings.Replace(lines[5], `"output_tokens":20`, `"output_tokens":20.5`, 1)},
				"\n",
			),
			problem: "output_tokens",
		},
		{
			name: "cached input larger than input",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2], final,
					strings.Replace(lines[5], `"cached_input_tokens":40`, `"cached_input_tokens":140`, 1)},
				"\n",
			),
			problem: "cached_input_tokens",
		},
		{
			name: "cache accounting exceeds input",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2], final,
					strings.Replace(lines[5], `"cache_write_input_tokens":10`, `"cache_write_input_tokens":70`, 1)},
				"\n",
			),
			problem: "cache_write_input_tokens",
		},
		{
			name: "fractional cache write",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2], final,
					strings.Replace(lines[5], `"cache_write_input_tokens":10`, `"cache_write_input_tokens":10.5`, 1)},
				"\n",
			),
			problem: "cache_write_input_tokens",
		},
		{
			name: "turn failed",
			stream: strings.Join(
				[]string{lines[0], lines[1], `{"type":"turn.failed","message":"budget exhausted"}`},
				"\n",
			),
			problem: "budget exhausted",
		},
		{
			name: "nested turn error",
			stream: strings.Join(
				[]string{lines[0], lines[1],
					`{"type":"turn.failed","error":{"message":"nested provider failure"}}`},
				"\n",
			),
			problem: "nested provider failure",
		},
		{
			name: "malformed final JSON",
			stream: strings.Join(
				[]string{lines[0], lines[1], lines[2],
					`{"type":"item.completed","item":{"type":"agent_message","text":"not-json"}}`,
					usage},
				"\n",
			),
			problem: "严格 JSON",
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if _, problem := parseCodexStream(
				[]byte(testCase.stream+"\n"), false,
			); !strings.Contains(problem, testCase.problem) {
				t.Fatalf("非法 Codex 输出未被拒绝：problem=%q", problem)
			}
		})
	}
}
