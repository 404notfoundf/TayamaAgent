package evaluation

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	claudeStreamProtocol      = "claude-code-stream-json"
	claudeRunnerMetadataEvent = "tayama_runner"
)

func looksLikeClaudeStream(data []byte) bool {
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		event, err := contracts.DecodeStrictObject(raw)
		return err == nil && contracts.String(event, "type") == claudeRunnerMetadataEvent &&
			contracts.String(event, "protocol") == claudeStreamProtocol
	}
	return false
}

func parseClaudeStream(data []byte, grader bool) (*trustedRunnerEnvelope, string) {
	if len(data) > MaxRunnerStreamBytes {
		return nil, "Claude Runner 输出超过大小上限"
	}
	lines := bytes.Split(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), []byte{'\n'})
	var (
		model                 AdapterModel
		metadataSeen          bool
		sessionID, resultText string
		usage                 RunnerUsage
		resultEventSeen       bool
		actualModelName       string
		toolCalls             []RunnerToolCall
		turns                 int64
		costUSD               float64
	)
	for index, raw := range lines {
		raw = bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(raw) == 0 {
			continue
		}
		if resultEventSeen {
			return nil, "Claude Runner result 事件必须是流中的最后一个事件"
		}
		if len(raw) > maxCodexStreamLineBytes {
			return nil, "Claude Runner 第 " + strconv.Itoa(index+1) + " 行超过大小上限"
		}
		if !runnerJSONHasUniqueKeys(raw) {
			return nil, "Claude Runner 第 " + strconv.Itoa(index+1) + " 行包含重复或非法 JSON 字段"
		}
		event, err := contracts.DecodeStrictObject(raw)
		if err != nil {
			return nil, "Claude Runner 第 " + strconv.Itoa(index+1) + " 行不是严格 JSON 对象"
		}
		kind := strings.TrimSpace(contracts.String(event, "type"))
		if kind == claudeRunnerMetadataEvent {
			if metadataSeen || index != firstNonEmptyLine(lines) ||
				!runnerTelemetryExactKeys(event, []string{"type", "protocol", "model"}, nil) ||
				contracts.String(event, "protocol") != claudeStreamProtocol {
				return nil, "Claude Runner metadata 必须只出现一次且位于首行"
			}
			parsed, problem := parseCodexModel(event["model"])
			if problem != "" {
				return nil, strings.ReplaceAll(problem, "Codex", "Claude")
			}
			model, metadataSeen = parsed, true
			continue
		}
		if !metadataSeen {
			return nil, "Claude Runner 缺少受信 metadata 首行"
		}
		switch kind {
		case "system":
			if contracts.String(event, "subtype") == "init" {
				value := strings.TrimSpace(contracts.String(event, "session_id"))
				if value == "" || (sessionID != "" && sessionID != value) {
					return nil, "Claude Runner session_id 无效或前后不一致"
				}
				sessionID = value
			}
		case "assistant":
			message, ok := contracts.Object(event["message"])
			if !ok {
				return nil, "Claude Runner assistant 缺少 message 对象"
			}
			if actualModel := strings.TrimSpace(contracts.String(message, "model")); actualModel != "" {
				if actualModelName != "" && actualModelName != actualModel {
					return nil, "Claude Runner 实际模型身份前后不一致"
				}
				actualModelName = actualModel
				model.Name = actualModel
			}
			content, ok := message["content"].([]any)
			if !ok {
				return nil, "Claude Runner assistant content 必须是数组"
			}
			for _, rawItem := range content {
				item, ok := contracts.Object(rawItem)
				if !ok {
					return nil, "Claude Runner content 项无效"
				}
				switch contracts.String(item, "type") {
				case "tool_use":
					name := strings.TrimSpace(contracts.String(item, "name"))
					if name == "" {
						return nil, "Claude Runner tool_use 缺少 name"
					}
					toolCalls = append(toolCalls, RunnerToolCall{Name: name, Type: "tool_use", ID: strings.TrimSpace(contracts.String(item, "id"))})
				}
			}
		case "result":
			resultEventSeen = true
			if contracts.String(event, "subtype") != "success" || event["is_error"] == true {
				return nil, "Claude Runner 执行失败"
			}
			resultText, _ = event["result"].(string)
			if rawSession := strings.TrimSpace(contracts.String(event, "session_id")); rawSession != "" {
				if sessionID != "" && sessionID != rawSession {
					return nil, "Claude Runner session_id 前后不一致"
				}
				sessionID = rawSession
			}
			if value, ok := runnerTelemetryInt64(event["num_turns"]); ok && value >= 0 {
				turns = value
			} else {
				return nil, "Claude Runner num_turns 无效"
			}
			usageObject, ok := contracts.Object(event["usage"])
			if !ok {
				return nil, "Claude Runner result 缺少 usage 对象"
			}
			input, ok1 := runnerTelemetryInt64(usageObject["input_tokens"])
			output, ok2 := runnerTelemetryInt64(usageObject["output_tokens"])
			cacheRead, ok3 := optionalClaudeTokens(usageObject, "cache_read_input_tokens")
			cacheWrite, ok4 := optionalClaudeTokens(usageObject, "cache_creation_input_tokens")
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return nil, "Claude Runner Token 用量无效"
			}
			usage = RunnerUsage{InputTokens: input, OutputTokens: output, CacheReadTokens: cacheRead, CacheWriteTokens: cacheWrite, TotalTokens: input + cacheRead + cacheWrite + output}
			if err := ValidateRunnerUsage(usage); err != nil {
				return nil, "Claude Runner Token 用量无效：" + err.Error()
			}
			if value, ok := event["total_cost_usd"].(json.Number); ok {
				parsed, parseErr := value.Float64()
				if parseErr != nil || parsed < 0 {
					return nil, "Claude Runner total_cost_usd 无效"
				}
				costUSD = parsed
			} else if value, ok := event["total_cost_usd"].(float64); ok && value >= 0 {
				costUSD = value
			} else {
				return nil, "Claude Runner 缺少 total_cost_usd"
			}
		}
	}
	if !metadataSeen || sessionID == "" || strings.TrimSpace(resultText) == "" {
		return nil, "Claude Runner 缺少 metadata、session 或最终结果"
	}
	if usage.TotalTokens <= 0 {
		return nil, "Claude Runner Token 用量必须大于 0"
	}
	payload, problem := codexPayload(resultText, grader)
	if problem != "" {
		return nil, strings.ReplaceAll(problem, "Codex", "Claude")
	}
	requestID := "claude-run:" + sessionID
	envelope := trustedRunnerEnvelope{Protocol: TrustedRunnerProtocol, Status: "success", Payload: payload, Telemetry: RunnerTelemetry{
		Source: TrustedRunnerTelemetrySource, Adapter: claudeStreamProtocol, Model: model,
		Cost:      AdapterCost{Amount: costUSD, Currency: "USD", Known: costUSD > 0, Source: TrustedRunnerTelemetrySource},
		SessionID: sessionID, RequestID: requestID, Turns: turns, Usage: &AdapterUsage{
			InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, CacheReadTokens: usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens, TotalTokens: usage.TotalTokens, SessionID: sessionID, RequestID: requestID,
			ToolCalls: len(toolCalls), ToolNames: claudeToolNames(toolCalls),
		}, ToolCalls: toolCalls, Status: "success",
	}}
	return &envelope, ""
}

func optionalClaudeTokens(values map[string]any, key string) (int64, bool) {
	value, exists := values[key]
	if !exists {
		return 0, true
	}
	parsed, ok := runnerTelemetryInt64(value)
	return parsed, ok && parsed >= 0
}

func claudeToolNames(calls []RunnerToolCall) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(calls))
	for _, call := range calls {
		if !seen[call.Name] {
			seen[call.Name] = true
			result = append(result, call.Name)
		}
	}
	return result
}
