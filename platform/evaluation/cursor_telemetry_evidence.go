package evaluation

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const MaxCursorTelemetryBytes int64 = 4 << 20

// VerifiedCursorTelemetry is the bounded metadata file whose contents were
// checked against the normalized adapter response.
type VerifiedCursorTelemetry struct {
	Body   []byte
	SHA256 string
}

// ReadVerifiedCursorTelemetry reads cursor-telemetry.json under evidenceRoot
// and verifies that every field represented in response matches the persisted
// Cursor CLI stream-json metadata.
func ReadVerifiedCursorTelemetry(
	evidenceRoot string,
	response AdapterResponse,
) (VerifiedCursorTelemetry, error) {
	return readVerifiedCursorTelemetryAt(evidenceRoot, "adapter", response)
}

func readVerifiedCursorTelemetryAt(
	evidenceRoot, artifactDirectory string,
	response AdapterResponse,
) (VerifiedCursorTelemetry, error) {
	var verified VerifiedCursorTelemetry
	body, truncated, err := contracts.ReadRegularFileWithin(
		evidenceRoot,
		filepath.Join(artifactDirectory, "cursor-telemetry.json"),
		MaxCursorTelemetryBytes,
	)
	if err != nil {
		return verified, contracts.Errorf("无法读取 Cursor 遥测证据：%v", err)
	}
	if truncated || len(body) == 0 {
		return verified, contracts.Errorf("Cursor 遥测证据为空或超过大小上限")
	}
	if problem := trustedAdapterTelemetryProblem(response.Model, response.Cost); problem != "" {
		return verified, contracts.Errorf("%s", problem)
	}
	if err := validateCursorTelemetryBody(body, response); err != nil {
		return verified, err
	}
	verified.Body = append([]byte(nil), body...)
	verified.SHA256 = contracts.SHA256Bytes(body)
	return verified, nil
}

func validateCursorTelemetryBody(body []byte, response AdapterResponse) error {
	if !runnerJSONHasUniqueKeys(body) {
		return contracts.Errorf("Cursor 遥测证据包含重复或非法 JSON 字段")
	}
	telemetry, err := contracts.DecodeStrictObject(body)
	if err != nil {
		return contracts.Errorf("Cursor 遥测证据不是严格 JSON 对象：%v", err)
	}
	if !cursorTelemetryExactKeys(telemetry, []string{
		"source", "model", "session_id", "request_id", "duration_ms",
		"usage", "tool_calls", "status", "cost_known",
	}, []string{"turns", "error"}) {
		return contracts.Errorf("Cursor 遥测证据字段不完整或包含未知字段")
	}
	if contracts.String(telemetry, "source") != CursorTelemetrySource ||
		contracts.String(telemetry, "status") != "success" {
		return contracts.Errorf("Cursor 遥测证据来源或状态无效")
	}
	if costKnown, ok := telemetry["cost_known"].(bool); !ok || costKnown {
		return contracts.Errorf("Cursor 遥测证据不能把未知美元成本声明为已知")
	}
	if rawError, exists := telemetry["error"]; exists {
		if text, ok := rawError.(string); !ok || text != "" {
			return contracts.Errorf("成功 Cursor 遥测证据不能包含错误信息")
		}
	}
	if rawTurns, exists := telemetry["turns"]; exists {
		if turns, ok := cursorTelemetryInt64(rawTurns); !ok || turns < 0 {
			return contracts.Errorf("Cursor 遥测证据轮次无效")
		}
	}
	if duration, ok := cursorTelemetryInt64(telemetry["duration_ms"]); !ok || duration < 0 {
		return contracts.Errorf("Cursor 遥测证据耗时无效")
	}

	model, ok := contracts.Object(telemetry["model"])
	if !ok || !cursorTelemetryExactKeys(
		model,
		[]string{"provider", "name", "version", "parameters"},
		nil,
	) {
		return contracts.Errorf("Cursor 遥测证据模型对象无效")
	}
	expectedModel := response.Model
	if contracts.String(model, "provider") != expectedModel.Provider ||
		contracts.String(model, "name") != expectedModel.Name ||
		!cursorTelemetryModelVersionMatches(
			contracts.String(model, "version"), expectedModel.Version,
		) {
		return contracts.Errorf("Cursor 遥测证据模型身份与标准化响应不一致")
	}
	rawParameters, ok := contracts.Object(model["parameters"])
	if !ok {
		return contracts.Errorf("Cursor 遥测证据模型参数无效")
	}
	expectedParameters := map[string]any{}
	for key, value := range expectedModel.Parameters {
		if normalizeCursorName(key) != normalizeCursorName("telemetry_source") {
			expectedParameters[key] = value
		}
	}
	if !cursorTelemetryJSONEqual(rawParameters, expectedParameters) {
		return contracts.Errorf("Cursor 遥测证据模型参数与标准化响应不一致")
	}

	usageObject, ok := contracts.Object(telemetry["usage"])
	if !ok || !cursorTelemetryExactKeys(usageObject, []string{
		"input_tokens", "output_tokens", "cache_read_tokens",
		"cache_write_tokens", "reasoning_tokens", "total_tokens",
	}, nil) {
		return contracts.Errorf("Cursor 遥测证据 Token usage 对象无效")
	}
	expectedUsage := response.Cost.Usage
	if expectedUsage == nil {
		return contracts.Errorf("标准化响应缺少 Cursor Token 用量")
	}
	usage, err := parsePersistedCursorUsage(usageObject)
	if err != nil {
		return err
	}
	if usage != (CursorUsage{
		InputTokens:      expectedUsage.InputTokens,
		OutputTokens:     expectedUsage.OutputTokens,
		CacheReadTokens:  expectedUsage.CacheReadTokens,
		CacheWriteTokens: expectedUsage.CacheWriteTokens,
		ReasoningTokens:  expectedUsage.ReasoningTokens,
		TotalTokens:      expectedUsage.TotalTokens,
	}) {
		return contracts.Errorf("Cursor 遥测证据 Token 用量与标准化响应不一致")
	}
	if contracts.String(telemetry, "session_id") != expectedUsage.SessionID ||
		contracts.String(telemetry, "request_id") != expectedUsage.RequestID {
		return contracts.Errorf("Cursor 遥测证据会话身份与标准化响应不一致")
	}
	toolCalls, ok := telemetry["tool_calls"].([]any)
	if !ok || len(toolCalls) != expectedUsage.ToolCalls {
		return contracts.Errorf("Cursor 遥测证据工具调用数量与标准化响应不一致")
	}
	toolNames, err := validatePersistedCursorToolCalls(toolCalls)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(toolNames, expectedUsage.ToolNames) {
		return contracts.Errorf("Cursor 遥测证据工具名称与标准化响应不一致")
	}
	return nil
}

func parsePersistedCursorUsage(values map[string]any) (CursorUsage, error) {
	fields := []struct {
		name string
		dst  *int64
	}{
		{"input_tokens", new(int64)},
		{"output_tokens", new(int64)},
		{"cache_read_tokens", new(int64)},
		{"cache_write_tokens", new(int64)},
		{"reasoning_tokens", new(int64)},
		{"total_tokens", new(int64)},
	}
	for _, field := range fields {
		value, ok := cursorTelemetryInt64(values[field.name])
		if !ok || value < 0 {
			return CursorUsage{}, contracts.Errorf(
				"Cursor 遥测证据 %s 无效", field.name,
			)
		}
		*field.dst = value
	}
	usage := CursorUsage{
		InputTokens:      *fields[0].dst,
		OutputTokens:     *fields[1].dst,
		CacheReadTokens:  *fields[2].dst,
		CacheWriteTokens: *fields[3].dst,
		ReasoningTokens:  *fields[4].dst,
		TotalTokens:      *fields[5].dst,
	}
	if err := ValidateCursorUsage(usage); err != nil {
		return CursorUsage{}, contracts.Errorf("Cursor 遥测证据 Token 用量无效：%v", err)
	}
	if usage.TotalTokens <= 0 || usage.InputTokens+usage.OutputTokens <= 0 {
		return CursorUsage{}, contracts.Errorf("Cursor 遥测证据 Token 用量必须大于 0")
	}
	return usage, nil
}

func validatePersistedCursorToolCalls(raw []any) ([]string, error) {
	names := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for index, item := range raw {
		call, ok := contracts.Object(item)
		if !ok || !cursorTelemetryExactKeys(
			call,
			[]string{"name"},
			[]string{"type", "id", "status"},
		) {
			return nil, contracts.Errorf("Cursor 遥测证据第 %d 个工具调用无效", index+1)
		}
		name, ok := call["name"].(string)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, contracts.Errorf("Cursor 遥测证据第 %d 个工具名无效", index+1)
		}
		for _, optional := range []string{"type", "id", "status"} {
			if value, exists := call[optional]; exists {
				if _, ok := value.(string); !ok {
					return nil, contracts.Errorf(
						"Cursor 遥测证据第 %d 个工具字段无效", index+1,
					)
				}
			}
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names, nil
}

func cursorTelemetryExactKeys(
	object map[string]any,
	required []string,
	optional []string,
) bool {
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, key := range required {
		if _, exists := object[key]; !exists {
			return false
		}
		allowed[key] = true
	}
	for _, key := range optional {
		allowed[key] = true
	}
	if len(object) > len(allowed) {
		return false
	}
	for key := range object {
		if !allowed[key] {
			return false
		}
	}
	return true
}

func cursorTelemetryInt64(raw any) (int64, bool) {
	switch value := raw.(type) {
	case json.Number:
		number, err := strconv.ParseInt(value.String(), 10, 64)
		return number, err == nil
	case int:
		return int64(value), true
	case int64:
		return value, true
	case float64:
		if value < 0 || value >= float64(1<<63) || value != float64(int64(value)) {
			return 0, false
		}
		return int64(value), true
	default:
		return 0, false
	}
}

func cursorTelemetryModelVersionMatches(raw, normalized string) bool {
	return raw == normalized || (raw == "" && normalized == "unreported")
}

func cursorTelemetryJSONEqual(left, right any) bool {
	leftBody, leftErr := json.Marshal(left)
	rightBody, rightErr := json.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	var normalizedLeft, normalizedRight any
	leftDecoder := json.NewDecoder(strings.NewReader(string(leftBody)))
	leftDecoder.UseNumber()
	rightDecoder := json.NewDecoder(strings.NewReader(string(rightBody)))
	rightDecoder.UseNumber()
	if leftDecoder.Decode(&normalizedLeft) != nil ||
		rightDecoder.Decode(&normalizedRight) != nil {
		return false
	}
	return reflect.DeepEqual(normalizedLeft, normalizedRight)
}
