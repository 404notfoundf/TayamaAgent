package evaluation

import (
	"bytes"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	codexStreamProtocol      = "codex-cli-jsonl"
	maxCodexStreamLineBytes  = 4 << 20
	codexRunnerMetadataEvent = "tayama_runner"
)

func looksLikeCodexStream(data []byte) bool {
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(raw) == 0 {
			continue
		}
		event, err := contracts.DecodeStrictObject(raw)
		return err == nil &&
			contracts.String(event, "type") == codexRunnerMetadataEvent &&
			contracts.String(event, "protocol") == codexStreamProtocol
	}
	return false
}

func parseCodexStream(data []byte, grader bool) (*trustedRunnerEnvelope, string) {
	if len(data) > MaxRunnerStreamBytes {
		return nil, "Codex Runner 输出超过大小上限"
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	lines := bytes.Split(data, []byte{'\n'})
	var (
		model        AdapterModel
		metadataSeen bool
		sessionID    string
		resultText   string
		resultSeen   bool
		usage        RunnerUsage
		usageSeen    bool
		turns        int64
		toolCalls    []RunnerToolCall
	)
	for index, raw := range lines {
		raw = bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(raw) == 0 {
			continue
		}
		if len(raw) > maxCodexStreamLineBytes {
			return nil, "Codex Runner 第 " + strconv.Itoa(index+1) + " 行超过大小上限"
		}
		if !runnerJSONHasUniqueKeys(raw) {
			return nil, "Codex Runner 第 " + strconv.Itoa(index+1) + " 行包含重复或非法 JSON 字段"
		}
		event, err := contracts.DecodeStrictObject(raw)
		if err != nil {
			return nil, "Codex Runner 第 " + strconv.Itoa(index+1) + " 行不是严格 JSON 对象：" + err.Error()
		}
		kind := strings.TrimSpace(contracts.String(event, "type"))
		if kind == codexRunnerMetadataEvent {
			if metadataSeen || index != firstNonEmptyLine(lines) {
				return nil, "Codex Runner metadata 必须只出现一次且位于首行"
			}
			if !runnerTelemetryExactKeys(
				event,
				[]string{"type", "protocol", "model"},
				nil,
			) || contracts.String(event, "protocol") != codexStreamProtocol {
				return nil, "Codex Runner metadata 字段不完整或包含未知字段"
			}
			parsedModel, problem := parseCodexModel(event["model"])
			if problem != "" {
				return nil, problem
			}
			model = parsedModel
			metadataSeen = true
			continue
		}
		if !metadataSeen {
			return nil, "Codex Runner 缺少受信 metadata 首行"
		}
		switch kind {
		case "thread.started":
			value := strings.TrimSpace(contracts.String(event, "thread_id"))
			if value == "" {
				return nil, "Codex Runner thread.started 缺少 thread_id"
			}
			if sessionID != "" && sessionID != value {
				return nil, "Codex Runner thread_id 前后不一致"
			}
			sessionID = value
		case "turn.started":
			turns++
		case "item.completed":
			item, ok := contracts.Object(event["item"])
			if !ok {
				return nil, "Codex Runner item.completed 缺少 item 对象"
			}
			itemType := strings.TrimSpace(contracts.String(item, "type"))
			if itemType == "agent_message" {
				text, ok := item["text"].(string)
				if !ok {
					return nil, "Codex Runner agent_message 缺少 text"
				}
				resultText = text
				resultSeen = true
				continue
			}
			if name := codexToolName(itemType); name != "" {
				toolCalls = append(toolCalls, RunnerToolCall{
					Name: name, Type: itemType,
					ID: strings.TrimSpace(contracts.String(item, "id")),
				})
			}
		case "turn.completed":
			if usageSeen {
				return nil, "Codex Runner 包含多个 turn.completed 事件"
			}
			parsedUsage, problem := parseCodexUsage(event["usage"])
			if problem != "" {
				return nil, problem
			}
			usage = parsedUsage
			usageSeen = true
		case "error", "turn.failed":
			message := strings.TrimSpace(contracts.String(event, "message"))
			if message == "" {
				switch nested := event["error"].(type) {
				case map[string]any:
					message = strings.TrimSpace(contracts.String(nested, "message"))
				case string:
					message = strings.TrimSpace(nested)
				}
			}
			if message == "" {
				message = "Codex CLI 返回失败"
			}
			return nil, message
		}
	}
	if !metadataSeen {
		return nil, "Codex Runner 缺少 metadata"
	}
	if sessionID == "" {
		return nil, "Codex Runner 缺少 thread.started 会话身份"
	}
	requestID := "codex-exec:" + sessionID
	if !usageSeen {
		return nil, "Codex Runner 缺少 turn.completed Token 用量"
	}
	if !resultSeen || strings.TrimSpace(resultText) == "" {
		return nil, "Codex Runner 缺少最终 agent_message"
	}
	payload, problem := codexPayload(resultText, grader)
	if problem != "" {
		return nil, problem
	}
	toolNames := make([]string, 0, len(toolCalls))
	seen := map[string]bool{}
	for _, call := range toolCalls {
		if !seen[call.Name] {
			seen[call.Name] = true
			toolNames = append(toolNames, call.Name)
		}
	}
	envelope := trustedRunnerEnvelope{
		Protocol: TrustedRunnerProtocol,
		Status:   "success",
		Payload:  payload,
		Telemetry: RunnerTelemetry{
			Source:  TrustedRunnerTelemetrySource,
			Adapter: codexStreamProtocol,
			Model:   model,
			Cost: AdapterCost{
				Amount: 0, Currency: "USD", Known: false,
				Source: TrustedRunnerTelemetrySource,
			},
			SessionID: sessionID, RequestID: requestID,
			Turns: turns,
			Usage: &AdapterUsage{
				InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
				CacheReadTokens:  usage.CacheReadTokens,
				CacheWriteTokens: usage.CacheWriteTokens,
				ReasoningTokens:  usage.ReasoningTokens,
				TotalTokens:      usage.TotalTokens,
				SessionID:        sessionID, RequestID: requestID,
				ToolCalls: len(toolCalls), ToolNames: toolNames,
			},
			ToolCalls: toolCalls,
			Status:    "success",
		},
	}
	return &envelope, ""
}

func parseCodexModel(raw any) (AdapterModel, string) {
	object, ok := contracts.Object(raw)
	if !ok || !runnerTelemetryExactKeys(
		object,
		[]string{"provider", "name", "version", "parameters"},
		nil,
	) {
		return AdapterModel{}, "Codex Runner metadata.model 无效"
	}
	parameters, ok := contracts.Object(object["parameters"])
	if !ok {
		return AdapterModel{}, "Codex Runner metadata.model.parameters 必须是对象"
	}
	model := AdapterModel{
		Provider:   strings.TrimSpace(contracts.String(object, "provider")),
		Name:       strings.TrimSpace(contracts.String(object, "name")),
		Version:    strings.TrimSpace(contracts.String(object, "version")),
		Parameters: map[string]any{},
	}
	if model.Provider == "" || model.Name == "" || model.Version == "" {
		return AdapterModel{}, "Codex Runner metadata 缺少实际模型身份"
	}
	for key, value := range parameters {
		model.Parameters[key] = value
	}
	return model, ""
}

func parseCodexUsage(raw any) (RunnerUsage, string) {
	object, ok := contracts.Object(raw)
	if !ok {
		return RunnerUsage{}, "Codex Runner turn.completed 缺少 usage 对象"
	}
	input, ok := runnerTelemetryInt64(object["input_tokens"])
	if !ok {
		return RunnerUsage{}, "Codex Runner usage.input_tokens 无效"
	}
	output, ok := runnerTelemetryInt64(object["output_tokens"])
	if !ok {
		return RunnerUsage{}, "Codex Runner usage.output_tokens 无效"
	}
	cached := int64(0)
	if _, exists := object["cached_input_tokens"]; exists {
		cached, ok = runnerTelemetryInt64(object["cached_input_tokens"])
		if !ok {
			return RunnerUsage{}, "Codex Runner usage.cached_input_tokens 无效"
		}
	}
	cacheWrite := int64(0)
	if _, exists := object["cache_write_input_tokens"]; exists {
		cacheWrite, ok = runnerTelemetryInt64(object["cache_write_input_tokens"])
		if !ok {
			return RunnerUsage{}, "Codex Runner usage.cache_write_input_tokens 无效"
		}
	}
	if cached > input {
		return RunnerUsage{}, "Codex Runner usage.cached_input_tokens 超过 usage.input_tokens"
	}
	if cacheWrite > input-cached {
		return RunnerUsage{}, "Codex Runner usage.cache_write_input_tokens 与 cached_input_tokens 合计超过 input_tokens"
	}
	reasoning := int64(0)
	if _, exists := object["reasoning_output_tokens"]; exists {
		reasoning, ok = runnerTelemetryInt64(object["reasoning_output_tokens"])
		if !ok {
			return RunnerUsage{}, "Codex Runner usage.reasoning_output_tokens 无效"
		}
	}
	total := input + output
	if _, exists := object["total_tokens"]; exists {
		total, ok = runnerTelemetryInt64(object["total_tokens"])
		if !ok || total < input+output {
			return RunnerUsage{}, "Codex Runner usage.total_tokens 无效"
		}
	}
	usage := RunnerUsage{
		InputTokens: input - cached - cacheWrite, OutputTokens: output,
		CacheReadTokens: cached, CacheWriteTokens: cacheWrite,
		ReasoningTokens: reasoning, TotalTokens: total,
	}
	if err := ValidateRunnerUsage(usage); err != nil {
		return RunnerUsage{}, "Codex Runner Token 用量无效：" + err.Error()
	}
	if usage.TotalTokens <= 0 || usage.InputTokens+usage.OutputTokens <= 0 {
		return RunnerUsage{}, "Codex Runner Token 用量必须大于 0"
	}
	return usage, ""
}

func codexToolName(itemType string) string {
	switch itemType {
	case "command_execution":
		return "exec_command"
	case "file_change":
		return "apply_patch"
	case "mcp_tool_call":
		return "mcp_tool_call"
	case "web_search":
		return "web_search"
	case "collab_tool_call":
		return "collab_tool_call"
	default:
		return ""
	}
}

func codexPayload(text string, grader bool) (map[string]any, string) {
	object, err := contracts.DecodeStrictObject([]byte(text))
	if err != nil {
		return nil, "Codex Runner 最终 agent_message 不是严格 JSON 对象：" + err.Error()
	}
	required := []string{"conclusion", "evidence_refs"}
	if grader {
		required = []string{"criteria", "evidence_refs"}
	}
	allowed := append(append([]string{}, required...), "model", "cost")
	if !runnerTelemetryExactKeys(object, required, allowed[len(required):]) {
		return nil, "Codex Runner 最终响应字段不完整或包含未知字段"
	}
	payload := map[string]any{
		required[0]:     object[required[0]],
		"evidence_refs": object["evidence_refs"],
	}
	return payload, ""
}

func firstNonEmptyLine(lines [][]byte) int {
	for index, raw := range lines {
		if len(bytes.TrimSpace(raw)) > 0 {
			return index
		}
	}
	return -1
}
