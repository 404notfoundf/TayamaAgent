package evaluation

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	TrustedRunnerProtocol              = "tayama-runner/v1"
	TrustedRunnerTelemetrySource       = TrustedRunnerProtocol
	RunnerTelemetryArtifact            = "runner-telemetry.json"
	MaxRunnerTelemetryBytes      int64 = 4 << 20
)

// RunnerToolCall records tool identity without persisting arguments or output.
type RunnerToolCall struct {
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	ID     string `json:"id,omitempty"`
	Status string `json:"status,omitempty"`
}

// RunnerTelemetry is the provider-neutral metadata stored beside a normalized
// adapter response.
type RunnerTelemetry struct {
	Source     string           `json:"source"`
	Adapter    string           `json:"adapter,omitempty"`
	Model      AdapterModel     `json:"model"`
	Cost       AdapterCost      `json:"cost"`
	SessionID  string           `json:"session_id"`
	RequestID  string           `json:"request_id"`
	DurationMS int64            `json:"duration_ms"`
	Turns      int64            `json:"turns,omitempty"`
	Usage      *AdapterUsage    `json:"usage"`
	ToolCalls  []RunnerToolCall `json:"tool_calls"`
	Status     string           `json:"status"`
}

type trustedRunnerEnvelope struct {
	Protocol  string
	Status    string
	Payload   map[string]any
	Telemetry RunnerTelemetry
}

func looksLikeTrustedRunnerEnvelope(data []byte) bool {
	object, err := contracts.DecodeStrictObject(data)
	if err != nil {
		return false
	}
	_, hasProtocol := object["protocol"]
	_, hasTelemetry := object["telemetry"]
	return hasProtocol || hasTelemetry
}

func decodeTrustedRunnerEnvelope(data []byte) (trustedRunnerEnvelope, string) {
	var envelope trustedRunnerEnvelope
	if !runnerJSONHasUniqueKeys(data) {
		return envelope, "通用 Runner 输出包含重复或非法 JSON 字段"
	}
	root, err := contracts.DecodeStrictObject(data)
	if err != nil {
		return envelope, "通用 Runner 输出不是严格 JSON 对象：" + err.Error()
	}
	if !cursorTelemetryExactKeys(
		root,
		[]string{"protocol", "status", "payload", "telemetry"},
		nil,
	) {
		return envelope, "通用 Runner 封包字段不完整或包含未知字段"
	}
	protocol := strings.TrimSpace(contracts.String(root, "protocol"))
	if protocol != TrustedRunnerProtocol {
		return envelope, "通用 Runner 协议版本无效：" + protocol
	}
	status := strings.TrimSpace(contracts.String(root, "status"))
	if status != "success" {
		return envelope, "通用 Runner 返回失败状态：" + status
	}
	payload, ok := contracts.Object(root["payload"])
	if !ok || len(payload) == 0 {
		return envelope, "通用 Runner payload 必须是非空对象"
	}
	telemetry, problem := parseTrustedRunnerTelemetry(root["telemetry"])
	if problem != "" {
		return envelope, problem
	}
	envelope.Protocol = protocol
	envelope.Status = status
	envelope.Payload = payload
	envelope.Telemetry = telemetry
	return envelope, ""
}

func runnerJSONHasUniqueKeys(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var walk func() bool
	walk = func() bool {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return true
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return false
				}
				key, ok := keyToken.(string)
				if !ok || seen[key] {
					return false
				}
				seen[key] = true
				if !walk() {
					return false
				}
			}
			closing, err := decoder.Token()
			return err == nil && closing == json.Delim('}')
		case '[':
			for decoder.More() {
				if !walk() {
					return false
				}
			}
			closing, err := decoder.Token()
			return err == nil && closing == json.Delim(']')
		default:
			return false
		}
	}
	if !walk() {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func parseTrustedRunnerTelemetry(raw any) (RunnerTelemetry, string) {
	var telemetry RunnerTelemetry
	object, ok := contracts.Object(raw)
	if !ok || !cursorTelemetryExactKeys(object, []string{
		"session_id", "request_id", "duration_ms", "model",
		"usage", "tool_calls", "cost",
	}, []string{"turns", "adapter"}) {
		return telemetry, "通用 Runner telemetry 字段不完整或包含未知字段"
	}
	sessionID := strings.TrimSpace(contracts.String(object, "session_id"))
	requestID := strings.TrimSpace(contracts.String(object, "request_id"))
	if sessionID == "" || requestID == "" {
		return telemetry, "通用 Runner telemetry 缺少会话或请求身份"
	}
	duration, ok := cursorTelemetryInt64(object["duration_ms"])
	if !ok || duration < 0 {
		return telemetry, "通用 Runner telemetry duration_ms 无效"
	}
	turns := int64(0)
	if value, exists := object["turns"]; exists {
		turns, ok = cursorTelemetryInt64(value)
		if !ok || turns < 0 {
			return telemetry, "通用 Runner telemetry turns 无效"
		}
	}
	modelObject, ok := contracts.Object(object["model"])
	if !ok || !cursorTelemetryExactKeys(
		modelObject,
		[]string{"provider", "name", "version", "parameters"},
		nil,
	) {
		return telemetry, "通用 Runner telemetry model 无效"
	}
	parameters, ok := contracts.Object(modelObject["parameters"])
	if !ok {
		return telemetry, "通用 Runner telemetry model.parameters 必须是对象"
	}
	model := AdapterModel{
		Provider:   strings.TrimSpace(contracts.String(modelObject, "provider")),
		Name:       strings.TrimSpace(contracts.String(modelObject, "name")),
		Version:    strings.TrimSpace(contracts.String(modelObject, "version")),
		Parameters: map[string]any{},
	}
	if model.Provider == "" || model.Name == "" || model.Version == "" {
		return telemetry, "通用 Runner telemetry 缺少实际模型身份"
	}
	for key, value := range parameters {
		if normalizeCursorName(key) == normalizeCursorName("telemetry_source") {
			return telemetry, "通用 Runner telemetry model.parameters 不能声明保留字段 telemetry_source"
		}
		model.Parameters[key] = value
	}
	usageObject, ok := contracts.Object(object["usage"])
	if !ok || !cursorTelemetryExactKeys(usageObject, []string{
		"input_tokens", "output_tokens", "cache_read_tokens",
		"cache_write_tokens", "reasoning_tokens", "total_tokens",
	}, nil) {
		return telemetry, "通用 Runner telemetry usage 无效"
	}
	usage, problem := parseRunnerTokenUsage(usageObject)
	if problem != "" {
		return telemetry, problem
	}
	toolCalls, problem := parseRunnerToolCalls(object["tool_calls"])
	if problem != "" {
		return telemetry, problem
	}
	costObject, ok := contracts.Object(object["cost"])
	if !ok || !cursorTelemetryExactKeys(
		costObject,
		[]string{"amount", "currency", "known"},
		nil,
	) {
		return telemetry, "通用 Runner telemetry cost 无效"
	}
	amount, ok := contracts.Float(costObject["amount"])
	known, knownOK := costObject["known"].(bool)
	currency := strings.ToUpper(strings.TrimSpace(contracts.String(costObject, "currency")))
	if !ok || amount < 0 || !knownOK || currency == "" {
		return telemetry, "通用 Runner telemetry cost 字段无效"
	}
	if currency != "USD" {
		return telemetry, "通用 Runner telemetry cost 币种必须是 USD"
	}
	if !known && amount != 0 {
		return telemetry, "通用 Runner 未知美元成本必须填写 amount=0"
	}
	if known && amount == 0 {
		return telemetry, "通用 Runner 已知成本必须大于 0"
	}
	toolNames := make([]string, 0, len(toolCalls))
	seenTools := map[string]bool{}
	for _, call := range toolCalls {
		if !seenTools[call.Name] {
			seenTools[call.Name] = true
			toolNames = append(toolNames, call.Name)
		}
	}
	sort.Strings(toolNames)
	adapter := ""
	if rawAdapter, exists := object["adapter"]; exists {
		text, ok := rawAdapter.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return telemetry, "通用 Runner telemetry adapter 必须是非空字符串"
		}
		adapter = strings.TrimSpace(text)
	}
	telemetry = RunnerTelemetry{
		Source:  TrustedRunnerTelemetrySource,
		Adapter: adapter,
		Model:   model,
		Cost: AdapterCost{
			Amount: amount, Currency: currency, Known: known,
			Source: TrustedRunnerTelemetrySource,
		},
		SessionID: sessionID, RequestID: requestID,
		DurationMS: duration, Turns: turns,
		Usage: &AdapterUsage{
			InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
			CacheReadTokens:  usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			TotalTokens:      usage.TotalTokens,
			SessionID:        sessionID, RequestID: requestID,
			ToolCalls: len(toolCalls), ToolNames: toolNames,
		},
		ToolCalls: toolCalls, Status: "success",
	}
	return telemetry, ""
}

func parseRunnerTokenUsage(values map[string]any) (CursorUsage, string) {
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
			return CursorUsage{}, "通用 Runner telemetry 的 " + field.name + " 无效"
		}
		*field.dst = value
	}
	usage := CursorUsage{
		InputTokens: *fields[0].dst, OutputTokens: *fields[1].dst,
		CacheReadTokens: *fields[2].dst, CacheWriteTokens: *fields[3].dst,
		ReasoningTokens: *fields[4].dst, TotalTokens: *fields[5].dst,
	}
	if err := ValidateRunnerUsage(usage); err != nil {
		return CursorUsage{}, "通用 Runner telemetry Token 用量无效：" + err.Error()
	}
	if usage.TotalTokens <= 0 || usage.InputTokens+usage.OutputTokens <= 0 {
		return CursorUsage{}, "通用 Runner telemetry Token 用量必须大于 0"
	}
	return usage, ""
}

func parseRunnerToolCalls(raw any) ([]RunnerToolCall, string) {
	items, ok := raw.([]any)
	if !ok {
		return nil, "通用 Runner telemetry tool_calls 必须是数组"
	}
	result := make([]RunnerToolCall, 0, len(items))
	for index, item := range items {
		object, ok := contracts.Object(item)
		if !ok || !cursorTelemetryExactKeys(
			object,
			[]string{"name"},
			[]string{"type", "id", "status"},
		) {
			return nil, "通用 Runner telemetry 第 " + strconv.Itoa(index+1) + " 个工具调用无效"
		}
		name := strings.TrimSpace(contracts.String(object, "name"))
		if name == "" {
			return nil, "通用 Runner telemetry 第 " + strconv.Itoa(index+1) + " 个工具名无效"
		}
		call := RunnerToolCall{Name: name}
		for key, destination := range map[string]*string{
			"type": &call.Type, "id": &call.ID, "status": &call.Status,
		} {
			if value, exists := object[key]; exists {
				text, valid := value.(string)
				if !valid {
					return nil, "通用 Runner telemetry 第 " + strconv.Itoa(index+1) + " 个工具字段无效"
				}
				*destination = strings.TrimSpace(text)
			}
		}
		result = append(result, call)
	}
	return result, ""
}

func runnerPayloadResponse(
	payload map[string]any,
	telemetry RunnerTelemetry,
	grader bool,
) ([]byte, string) {
	required := []string{"conclusion", "evidence_refs"}
	if grader {
		required = []string{"criteria", "evidence_refs"}
	}
	if !cursorTelemetryExactKeys(payload, required, nil) {
		message := "主 Agent"
		if grader {
			message = "评分器"
		}
		return nil, "通用 Runner payload 缺少" + message + "必需字段或包含未知字段"
	}
	model := map[string]any{
		"provider":   telemetry.Model.Provider,
		"name":       telemetry.Model.Name,
		"version":    telemetry.Model.Version,
		"parameters": telemetry.Model.Parameters,
	}
	cost := map[string]any{
		"amount":   telemetry.Cost.Amount,
		"currency": telemetry.Cost.Currency,
		"known":    telemetry.Cost.Known,
		"source":   telemetry.Cost.Source,
	}
	body := make(map[string]any, len(payload)+2)
	for key, value := range payload {
		body[key] = value
	}
	body["model"] = model
	body["cost"] = cost
	data, err := json.Marshal(body)
	if err != nil {
		return nil, "无法解码通用 Runner payload：" + err.Error()
	}
	return data, ""
}

func applyTrustedRunnerTelemetry(
	response AdapterResponse,
	telemetry RunnerTelemetry,
) AdapterResponse {
	parameters := make(map[string]any, len(telemetry.Model.Parameters)+1)
	for key, value := range telemetry.Model.Parameters {
		parameters[key] = value
	}
	parameters["telemetry_source"] = TrustedRunnerTelemetrySource
	response.Model = AdapterModel{
		Provider: telemetry.Model.Provider, Name: telemetry.Model.Name,
		Version: telemetry.Model.Version, Parameters: parameters,
	}
	cost := telemetry.Cost
	cost.Source = TrustedRunnerTelemetrySource
	if telemetry.Usage != nil {
		usage := *telemetry.Usage
		cost.Usage = &usage
	}
	response.Cost = cost
	return response
}

func applyTrustedRunnerGraderTelemetry(
	response GraderResponse,
	telemetry RunnerTelemetry,
) GraderResponse {
	normalized := applyTrustedRunnerTelemetry(AdapterResponse{
		Model: response.Model, Cost: response.Cost,
	}, telemetry)
	response.Model = normalized.Model
	response.Cost = normalized.Cost
	return response
}

func runnerTelemetryFromCursor(
	response AdapterResponse,
	cursor CursorAdapterResult,
) RunnerTelemetry {
	toolCalls := make([]RunnerToolCall, 0, len(cursor.ToolCalls))
	for _, call := range cursor.ToolCalls {
		toolCalls = append(toolCalls, RunnerToolCall{
			Name: call.Name, Type: call.Type, ID: call.ID, Status: call.Status,
		})
	}
	cost := response.Cost
	model := response.Model
	model.Parameters = map[string]any{}
	for key, value := range response.Model.Parameters {
		if normalizeCursorName(key) != normalizeCursorName("telemetry_source") {
			model.Parameters[key] = value
		}
	}
	return RunnerTelemetry{
		Source: response.Cost.Source, Adapter: "cursor-cli-stream-json",
		Model: model, Cost: cost,
		SessionID: cursor.SessionID, RequestID: cursor.RequestID,
		DurationMS: cursor.DurationMS, Turns: cursor.Turns,
		Usage: cost.Usage, ToolCalls: toolCalls, Status: cursor.Status,
	}
}

func marshalRunnerTelemetry(telemetry RunnerTelemetry) ([]byte, error) {
	source := strings.TrimSpace(telemetry.Source)
	if source == "" {
		source = TrustedRunnerTelemetrySource
	}
	telemetry.Source = source
	if telemetry.Usage != nil {
		usage := *telemetry.Usage
		telemetry.Usage = &usage
	}
	value := map[string]any{
		"source": source,
		"model": map[string]any{
			"provider": telemetry.Model.Provider, "name": telemetry.Model.Name,
			"version": telemetry.Model.Version, "parameters": telemetry.Model.Parameters,
		},
		"cost": map[string]any{
			"amount": telemetry.Cost.Amount, "currency": telemetry.Cost.Currency,
			"known": telemetry.Cost.CostKnown(),
		},
		"session_id": telemetry.SessionID, "request_id": telemetry.RequestID,
		"duration_ms": telemetry.DurationMS,
		"usage": map[string]any{
			"input_tokens":       telemetry.Usage.InputTokens,
			"output_tokens":      telemetry.Usage.OutputTokens,
			"cache_read_tokens":  telemetry.Usage.CacheReadTokens,
			"cache_write_tokens": telemetry.Usage.CacheWriteTokens,
			"reasoning_tokens":   telemetry.Usage.ReasoningTokens,
			"total_tokens":       telemetry.Usage.TotalTokens,
		},
		"tool_calls": telemetry.ToolCalls,
		"status":     "success",
	}
	if telemetry.Adapter != "" {
		value["adapter"] = telemetry.Adapter
	}
	if telemetry.Turns != 0 {
		value["turns"] = telemetry.Turns
	}
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func persistRunnerTelemetry(
	workspace *adapterWorkspace,
	telemetry RunnerTelemetry,
) error {
	body, err := marshalRunnerTelemetry(telemetry)
	if err != nil {
		return err
	}
	return contracts.WriteFileAtRoot(
		workspace.root,
		filepath.Join(workspace.artifactRel, RunnerTelemetryArtifact),
		[]byte(contracts.RedactText(string(body))),
		0o644,
	)
}
