package evaluation

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	MaxCursorStreamBytes     = 16 << 20
	maxCursorStreamLineBytes = 4 << 20
)

// CursorModel identifies the model selected by the Cursor CLI.
type CursorModel struct {
	Provider   string         `json:"provider"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	Parameters map[string]any `json:"parameters"`
}

// CursorUsage is normalized from the stream-json usage fields.
type CursorUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

// CursorToolCall keeps the Cursor name as an alias for the shared tool shape.
type CursorToolCall = RunnerToolCall

// CursorAdapterResult contains the validated model response and CLI telemetry.
type CursorAdapterResult struct {
	Result      []byte
	Model       CursorModel
	SessionID   string
	RequestID   string
	Turns       int64
	DurationMS  int64
	Usage       CursorUsage
	ToolCalls   []CursorToolCall
	Status      string
	Error       string
	usageFields cursorUsagePresence
}

type cursorUsagePresence struct {
	input      bool
	output     bool
	cacheRead  bool
	cacheWrite bool
	reasoning  bool
	total      bool
}

type cursorUsageSnapshot struct {
	usage  CursorUsage
	fields cursorUsagePresence
}

// CursorTelemetry is the redaction-safe metadata persisted beside the response.
type CursorTelemetry struct {
	Model      CursorModel      `json:"model"`
	SessionID  string           `json:"session_id,omitempty"`
	RequestID  string           `json:"request_id,omitempty"`
	Turns      int64            `json:"turns"`
	DurationMS int64            `json:"duration_ms"`
	Usage      CursorUsage      `json:"usage"`
	ToolCalls  []CursorToolCall `json:"tool_calls"`
	Status     string           `json:"status"`
	Error      string           `json:"error,omitempty"`
	Source     string           `json:"source"`
}

// Telemetry returns the normalized runner metadata without the response body.
func (result CursorAdapterResult) Telemetry() CursorTelemetry {
	return CursorTelemetry{
		Model: result.Model, SessionID: result.SessionID, RequestID: result.RequestID,
		Turns: result.Turns, DurationMS: result.DurationMS, Usage: result.Usage,
		ToolCalls: append([]CursorToolCall{}, result.ToolCalls...),
		Status:    result.Status, Error: result.Error, Source: "cursor-stream-json",
	}
}

// LooksLikeCursorStream distinguishes stream-json output from one response object.
func LooksLikeCursorStream(data []byte) bool {
	if len(data) > MaxCursorStreamBytes {
		return false
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(raw) == 0 {
			continue
		}
		event, err := contracts.DecodeStrictObject(raw)
		return err == nil && cursorString(event, "type") != ""
	}
	return false
}

// ParseCursorStream parses bounded Cursor CLI stream-json output.
func ParseCursorStream(data []byte) (CursorAdapterResult, error) {
	if len(data) > MaxCursorStreamBytes {
		return CursorAdapterResult{}, contracts.Errorf(
			"Cursor stream-json 超过 %d 字节上限", MaxCursorStreamBytes,
		)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if len(bytes.TrimSpace(data)) == 0 {
		return CursorAdapterResult{}, contracts.Errorf("Cursor stream-json 输出为空")
	}

	result := CursorAdapterResult{
		Model: CursorModel{Parameters: map[string]any{}},
		Usage: CursorUsage{},
	}
	resultSeen := false
	lines := bytes.Split(data, []byte{'\n'})
	for index, raw := range lines {
		raw = bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(raw) == 0 {
			continue
		}
		if len(raw) > maxCursorStreamLineBytes {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json 第 %d 行超过 %d 字节上限",
				index+1, maxCursorStreamLineBytes,
			)
		}
		event, err := contracts.DecodeStrictObject(raw)
		if err != nil {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json 第 %d 行无效：%v", index+1, err,
			)
		}
		kind := strings.ToLower(strings.TrimSpace(cursorString(event, "type")))
		if kind == "" {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json 第 %d 行缺少 type", index+1,
			)
		}
		if err := cursorCaptureIdentity(&result, event); err != nil {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json 第 %d 行：%v", index+1, err,
			)
		}
		cursorCaptureTools(&result, event, kind)
		if kind != "result" {
			continue
		}
		if resultSeen {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json 包含多个 result 事件",
			)
		}
		resultSeen = true
		if err := cursorCaptureResult(&result, event); err != nil {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json result 事件无效：%v", err,
			)
		}
	}
	if !resultSeen {
		return CursorAdapterResult{}, contracts.Errorf(
			"Cursor stream-json 缺少 result 事件",
		)
	}
	if strings.TrimSpace(result.Model.Provider) == "" {
		result.Model.Provider = "cursor"
	}
	if result.Model.Parameters == nil {
		result.Model.Parameters = map[string]any{}
	}
	if err := finalizeCursorUsage(&result); err != nil {
		return CursorAdapterResult{}, contracts.Errorf(
			"Cursor stream-json Token 遥测无效：%v", err,
		)
	}
	if strings.EqualFold(result.Status, "success") {
		if len(bytes.TrimSpace(result.Result)) == 0 {
			return CursorAdapterResult{}, contracts.Errorf(
				"Cursor stream-json 成功事件缺少 result",
			)
		}
	} else if result.Error == "" {
		result.Error = "Cursor CLI 返回失败状态 " + result.Status
	}
	return result, nil
}

func cursorCaptureIdentity(result *CursorAdapterResult, event map[string]any) error {
	if session := cursorString(event, "session_id", "sessionId"); session != "" {
		if result.SessionID != "" && result.SessionID != session {
			return contracts.Errorf("session 标识前后不一致")
		}
		result.SessionID = session
	}
	if request := cursorString(event, "request_id", "requestId"); request != "" {
		if result.RequestID != "" && result.RequestID != request {
			return contracts.Errorf("request 标识前后不一致")
		}
		result.RequestID = request
	}
	if duration, ok := cursorInt64(event, "duration_ms", "durationMs"); ok {
		if result.DurationMS != 0 && result.DurationMS != duration {
			return contracts.Errorf("duration_ms 前后不一致")
		}
		result.DurationMS = duration
	}
	if turns, ok := cursorInt64(event, "num_turns", "numTurns", "turn_count", "turnCount"); ok {
		if result.Turns != 0 && result.Turns != turns {
			return contracts.Errorf("turns 前后不一致")
		}
		result.Turns = turns
	}
	if err := cursorCaptureUsage(result, event); err != nil {
		return err
	}
	if model, ok, err := cursorModelFromMap(event); err != nil {
		return err
	} else if ok {
		if err := mergeCursorModel(&result.Model, model); err != nil {
			return err
		}
	}
	if message, ok := cursorMap(event["message"]); ok {
		if model, exists, err := cursorModelFromMap(message); err != nil {
			return err
		} else if exists {
			if err := mergeCursorModel(&result.Model, model); err != nil {
				return err
			}
		}
	}
	return nil
}

func cursorCaptureResult(result *CursorAdapterResult, event map[string]any) error {
	subtype := strings.ToLower(strings.TrimSpace(cursorString(event, "subtype")))
	isError := cursorBool(event, "is_error", "isError") ||
		(subtype != "" && subtype != "success")
	if subtype == "" {
		if isError {
			subtype = "error"
		} else {
			subtype = "success"
		}
	} else if isError && subtype == "success" {
		subtype = "error"
	}
	result.Status = subtype
	if isError {
		result.Error = cursorString(
			event,
			"error", "error_message", "errorMessage", "message",
		)
	}
	raw, exists := valueByNames(event, "result", "response")
	if !exists || raw == nil {
		if isError {
			return nil
		}
		return contracts.Errorf("缺少 result 字段")
	}
	switch value := raw.(type) {
	case string:
		result.Result = bytes.TrimSpace([]byte(value))
	case map[string]any:
		body, err := json.Marshal(value)
		if err != nil {
			return err
		}
		result.Result = body
	default:
		return contracts.Errorf("result 必须是字符串或对象")
	}
	if isError && result.Error == "" && len(result.Result) > 0 {
		result.Error = string(result.Result)
	}
	if model, ok, err := cursorModelFromMap(event); err != nil {
		return err
	} else if ok {
		return mergeCursorModel(&result.Model, model)
	}
	return nil
}

func cursorModelFromMap(values map[string]any) (CursorModel, bool, error) {
	raw, exists := valueByNames(values, "model", "model_id", "modelId")
	if !exists || raw == nil {
		return CursorModel{}, false, nil
	}
	switch value := raw.(type) {
	case string:
		name := strings.TrimSpace(value)
		if name == "" {
			return CursorModel{}, false, nil
		}
		return CursorModel{Name: name, Parameters: map[string]any{}}, true, nil
	case map[string]any:
		model := CursorModel{
			Provider:   cursorString(value, "provider"),
			Name:       cursorString(value, "name", "id", "model", "model_id", "modelId"),
			Version:    cursorString(value, "version", "revision"),
			Parameters: map[string]any{},
		}
		if parameters, ok := cursorMap(value["parameters"]); ok {
			for key, item := range parameters {
				model.Parameters[key] = item
			}
		}
		if model.Name == "" {
			return CursorModel{}, false, nil
		}
		return model, true, nil
	default:
		return CursorModel{}, false, contracts.Errorf("model 字段类型无效")
	}
}

func mergeCursorModel(target *CursorModel, next CursorModel) error {
	if next.Provider != "" {
		if target.Provider != "" && target.Provider != next.Provider {
			return contracts.Errorf(
				"模型提供方前后不一致：%s != %s", target.Provider, next.Provider,
			)
		}
		target.Provider = next.Provider
	}
	if next.Name != "" {
		if target.Name != "" && target.Name != next.Name {
			return contracts.Errorf(
				"模型名称前后不一致：%s != %s", target.Name, next.Name,
			)
		}
		target.Name = next.Name
	}
	if next.Version != "" {
		if target.Version != "" && target.Version != next.Version {
			return contracts.Errorf(
				"模型版本前后不一致：%s != %s", target.Version, next.Version,
			)
		}
		target.Version = next.Version
	}
	if target.Parameters == nil {
		target.Parameters = map[string]any{}
	}
	for key, value := range next.Parameters {
		if existing, present := target.Parameters[key]; present && !reflect.DeepEqual(existing, value) {
			return contracts.Errorf("模型参数前后不一致：%s", key)
		}
		target.Parameters[key] = value
	}
	return nil
}

func cursorCaptureTools(result *CursorAdapterResult, event map[string]any, kind string) {
	if kind == "assistant" {
		if message, ok := cursorMap(event["message"]); ok {
			cursorCaptureContentTools(result, message["content"])
		}
		cursorCaptureContentTools(result, event["content"])
		return
	}
	if kind == "tool_call" || kind == "tool_use" || kind == "tool_result" {
		if nested, ok := cursorMap(event["tool_call"]); ok {
			if cursorAppendNestedTools(result, nested, event) {
				return
			}
			cursorAppendTool(result, nested, event)
			return
		}
		cursorAppendTool(result, event, event)
		return
	}
	if kind == "assistant_message" {
		cursorCaptureContentTools(result, event["content"])
	}
}

func cursorCaptureContentTools(result *CursorAdapterResult, raw any) {
	items, ok := raw.([]any)
	if !ok {
		return
	}
	for _, rawItem := range items {
		item, ok := cursorMap(rawItem)
		if !ok {
			continue
		}
		kind := strings.ToLower(cursorString(item, "type"))
		if kind != "tool_use" && kind != "tool_call" && kind != "toolcall" &&
			kind != "mcp_tool_use" {
			continue
		}
		cursorAppendTool(result, item, nil)
	}
}

func cursorAppendNestedTools(
	result *CursorAdapterResult,
	nested map[string]any,
	event map[string]any,
) bool {
	keys := make([]string, 0, len(nested))
	for key := range nested {
		if cursorNestedToolName(key) != "" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	appended := false
	for _, key := range keys {
		item, ok := cursorMap(nested[key])
		if !ok {
			continue
		}
		name := cursorToolName(item)
		if name == "" {
			name = cursorNestedToolName(key)
		}
		if name == "" {
			continue
		}
		call := cursorToolCall(item, event)
		call.Name = name
		call.Type = key
		cursorMergeTool(result, call)
		appended = true
	}
	return appended
}

func cursorAppendTool(
	result *CursorAdapterResult,
	item map[string]any,
	event map[string]any,
) {
	call := cursorToolCall(item, event)
	if call.Name == "" {
		return
	}
	cursorMergeTool(result, call)
}

func cursorToolCall(item, event map[string]any) CursorToolCall {
	call := CursorToolCall{
		Name:   cursorToolName(item),
		Type:   cursorString(item, "type"),
		ID:     cursorString(item, "id", "tool_use_id", "toolUseId", "call_id", "callId", "toolCallId"),
		Status: cursorString(event, "subtype"),
	}
	if call.ID == "" && event != nil {
		call.ID = cursorString(event, "id", "tool_use_id", "toolUseId", "call_id", "callId", "toolCallId")
	}
	if call.Status == "" {
		call.Status = cursorString(item, "subtype", "status")
	}
	return call
}

func cursorToolName(item map[string]any) string {
	name := cursorString(item, "name", "tool_name", "toolName")
	if name == "" {
		if function, ok := cursorMap(item["function"]); ok {
			name = cursorString(function, "name")
		}
	}
	return name
}

func cursorNestedToolName(key string) string {
	lower := strings.ToLower(strings.TrimSpace(key))
	raw := ""
	for _, suffix := range []string{"toolcall", "tool_call", "tool-call"} {
		if strings.HasSuffix(lower, suffix) {
			raw = strings.Trim(key[:len(key)-len(suffix)], "_- ")
			break
		}
	}
	if raw == "" {
		return ""
	}
	names := map[string]string{
		"shell": "Bash", "read": "Read", "edit": "Edit", "write": "Write",
		"list": "List", "search": "Search", "grep": "Grep", "glob": "Glob",
		"webfetch": "WebFetch",
	}
	if name, ok := names[strings.ToLower(raw)]; ok {
		return name
	}
	return raw
}

func cursorMergeTool(result *CursorAdapterResult, call CursorToolCall) {
	if call.ID != "" {
		for index, existing := range result.ToolCalls {
			if existing.ID == call.ID {
				if existing.Name == "" {
					result.ToolCalls[index].Name = call.Name
				}
				if existing.Type == "" {
					result.ToolCalls[index].Type = call.Type
				}
				if call.Status != "" &&
					!cursorToolStatusTerminal(existing.Status) {
					result.ToolCalls[index].Status = call.Status
				}
				return
			}
		}
	}
	result.ToolCalls = append(result.ToolCalls, call)
}

func cursorToolStatusTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "error", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func cursorCaptureUsage(result *CursorAdapterResult, event map[string]any) error {
	snapshot, found, err := cursorUsage(event)
	if err != nil || !found {
		return err
	}
	return mergeCursorUsageSnapshots(
		&result.Usage, &result.usageFields, snapshot.usage, snapshot.fields,
	)
}

func cursorUsage(event map[string]any) (cursorUsageSnapshot, bool, error) {
	candidates := []string{
		"usage", "token_usage", "tokenUsage", "usage_snapshot", "usageSnapshot",
		"token_usage_snapshot", "tokenUsageSnapshot", "metrics",
	}
	found := false
	snapshot := cursorUsageSnapshot{}
	for _, name := range candidates {
		if raw, exists := valueByNames(event, name); exists {
			merged, err := mergeCursorUsageValue(&snapshot, raw)
			if err != nil {
				return cursorUsageSnapshot{}, false, err
			}
			if merged {
				found = true
			}
		}
	}
	merged, err := mergeCursorUsageMap(&snapshot, event)
	if err != nil {
		return cursorUsageSnapshot{}, false, err
	}
	if merged {
		found = true
	}
	return snapshot, found, nil
}

func mergeCursorUsageValue(target *cursorUsageSnapshot, raw any) (bool, error) {
	values, ok := cursorMap(raw)
	if !ok {
		return false, contracts.Errorf("Token 用量必须是对象")
	}
	return mergeCursorUsageMap(target, values)
}

func mergeCursorUsageMap(
	target *cursorUsageSnapshot,
	values map[string]any,
) (bool, error) {
	found := false
	for _, nested := range []string{"snapshot", "latest", "current", "total", "totals"} {
		if value, exists := valueByNames(values, nested); exists {
			merged, err := mergeCursorUsageValue(target, value)
			if err != nil {
				return false, err
			}
			if merged {
				found = true
			}
		}
	}
	assign := func(
		label string,
		targetValue *int64,
		seen *bool,
		names ...string,
	) error {
		value, present, err := cursorStrictInt64(values, names...)
		if err != nil {
			return contracts.Errorf("Token 用量字段 %s 无效：%v", label, err)
		}
		if !present {
			return nil
		}
		if *seen && *targetValue != value {
			return contracts.Errorf("Token 用量字段 %s 前后不一致", label)
		}
		*targetValue = value
		*seen = true
		found = true
		return nil
	}
	fields := []struct {
		label string
		value *int64
		seen  *bool
		names []string
	}{
		{"input_tokens", &target.usage.InputTokens, &target.fields.input,
			[]string{"input_tokens", "inputTokens", "prompt_tokens", "promptTokens"}},
		{"output_tokens", &target.usage.OutputTokens, &target.fields.output,
			[]string{"output_tokens", "outputTokens", "completion_tokens", "completionTokens"}},
		{"cache_read_tokens", &target.usage.CacheReadTokens, &target.fields.cacheRead,
			[]string{"cache_read_tokens", "cacheReadTokens", "cache_read_input_tokens",
				"cacheReadInputTokens", "cached_tokens", "cachedTokens"}},
		{"cache_write_tokens", &target.usage.CacheWriteTokens, &target.fields.cacheWrite,
			[]string{"cache_write_tokens", "cacheWriteTokens", "cache_write_input_tokens",
				"cacheWriteInputTokens", "cache_creation_input_tokens",
				"cacheCreationInputTokens", "cache_creation_tokens", "cacheCreationTokens"}},
		{"reasoning_tokens", &target.usage.ReasoningTokens, &target.fields.reasoning,
			[]string{"reasoning_tokens", "reasoningTokens"}},
		{"total_tokens", &target.usage.TotalTokens, &target.fields.total,
			[]string{"total_tokens", "totalTokens"}},
	}
	for _, field := range fields {
		if err := assign(
			field.label, field.value, field.seen, field.names...,
		); err != nil {
			return false, err
		}
	}
	return found, nil
}

func mergeCursorUsageSnapshots(
	target *CursorUsage,
	targetFields *cursorUsagePresence,
	incoming CursorUsage,
	incomingFields cursorUsagePresence,
) error {
	merge := func(label string, targetValue *int64, targetSeen *bool,
		value int64, present bool) error {
		if !present {
			return nil
		}
		if *targetSeen && *targetValue != value {
			return contracts.Errorf("Token 用量字段 %s 在多个快照间不一致", label)
		}
		*targetValue = value
		*targetSeen = true
		return nil
	}
	fields := []struct {
		label string
		dst   *int64
		seen  *bool
		value int64
		ok    bool
	}{
		{"input_tokens", &target.InputTokens, &targetFields.input, incoming.InputTokens, incomingFields.input},
		{"output_tokens", &target.OutputTokens, &targetFields.output, incoming.OutputTokens, incomingFields.output},
		{"cache_read_tokens", &target.CacheReadTokens, &targetFields.cacheRead, incoming.CacheReadTokens, incomingFields.cacheRead},
		{"cache_write_tokens", &target.CacheWriteTokens, &targetFields.cacheWrite, incoming.CacheWriteTokens, incomingFields.cacheWrite},
		{"reasoning_tokens", &target.ReasoningTokens, &targetFields.reasoning, incoming.ReasoningTokens, incomingFields.reasoning},
		{"total_tokens", &target.TotalTokens, &targetFields.total, incoming.TotalTokens, incomingFields.total},
	}
	for _, field := range fields {
		if err := merge(field.label, field.dst, field.seen, field.value, field.ok); err != nil {
			return err
		}
	}
	return nil
}

func cursorStrictInt64(values map[string]any, names ...string) (int64, bool, error) {
	seen := map[string]bool{}
	found := false
	value := int64(0)
	for _, name := range names {
		normalized := normalizeCursorName(name)
		keys := make([]string, 0, len(values))
		for key := range values {
			if normalizeCursorName(key) == normalized && !seen[key] {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			seen[key] = true
			parsed, err := cursorStrictInt64Value(values[key])
			if err != nil {
				return 0, true, contracts.Errorf("%s：%v", key, err)
			}
			if found && value != parsed {
				return 0, true, contracts.Errorf("别名字段值不一致")
			}
			value = parsed
			found = true
		}
	}
	return value, found, nil
}

func cursorStrictInt64Value(raw any) (int64, error) {
	switch value := raw.(type) {
	case json.Number:
		if number, err := strconv.ParseInt(value.String(), 10, 64); err == nil {
			if number < 0 {
				return 0, contracts.Errorf("不能为负数")
			}
			return number, nil
		}
		floating, err := strconv.ParseFloat(value.String(), 64)
		if err != nil || floating < 0 || floating >= float64(math.MaxInt64) ||
			floating != math.Trunc(floating) {
			return 0, contracts.Errorf("必须是非负整数")
		}
		return int64(floating), nil
	case float64:
		if value < 0 || value >= float64(math.MaxInt64) || value != math.Trunc(value) {
			return 0, contracts.Errorf("必须是非负整数")
		}
		return int64(value), nil
	case int:
		if value < 0 {
			return 0, contracts.Errorf("不能为负数")
		}
		return int64(value), nil
	case int64:
		if value < 0 {
			return 0, contracts.Errorf("不能为负数")
		}
		return value, nil
	case map[string]any:
		number, present, err := cursorStrictInt64(value, "total", "count", "value")
		if err != nil {
			return 0, err
		}
		if !present {
			return 0, contracts.Errorf("缺少数值字段")
		}
		return number, nil
	default:
		return 0, contracts.Errorf("必须是非负整数")
	}
}

func finalizeCursorUsage(result *CursorAdapterResult) error {
	usage, fields := &result.Usage, &result.usageFields
	sum, overflow := cursorComponentTokenSum(*usage)
	if overflow {
		return contracts.Errorf("分项 Token 合计超过范围")
	}
	if fields.total {
		if usage.TotalTokens < sum {
			return contracts.Errorf(
				"显式 total_tokens=%d 低于分项合计 %d", usage.TotalTokens, sum,
			)
		}
		if fields.input && fields.output && fields.cacheRead && fields.cacheWrite &&
			usage.TotalTokens != sum {
			return contracts.Errorf(
				"显式 total_tokens=%d 与分项合计 %d 不一致", usage.TotalTokens, sum,
			)
		}
	} else {
		usage.TotalTokens = sum
	}
	return ValidateCursorUsage(*usage)
}

func cursorComponentTokenSum(usage CursorUsage) (int64, bool) {
	sum := int64(0)
	for _, value := range []int64{
		usage.InputTokens, usage.OutputTokens,
		usage.CacheReadTokens, usage.CacheWriteTokens,
	} {
		if value < 0 || sum > math.MaxInt64-value {
			return 0, true
		}
		sum += value
	}
	return sum, false
}

// ValidateCursorUsage checks normalized Token telemetry invariants shared by
// adapters, quality validation and knowledge generation.
func ValidateCursorUsage(usage CursorUsage) error {
	if usage.InputTokens < 0 || usage.OutputTokens < 0 ||
		usage.CacheReadTokens < 0 || usage.CacheWriteTokens < 0 ||
		usage.ReasoningTokens < 0 || usage.TotalTokens < 0 {
		return contracts.Errorf("Token 用量不能为负数")
	}
	sum, overflow := cursorComponentTokenSum(usage)
	if overflow {
		return contracts.Errorf("分项 Token 合计超过范围")
	}
	if usage.TotalTokens < sum {
		return contracts.Errorf(
			"显式 total_tokens=%d 低于分项合计 %d", usage.TotalTokens, sum,
		)
	}
	return nil
}

// ValidateRunnerUsage checks provider-neutral Token telemetry invariants.
func ValidateRunnerUsage(usage CursorUsage) error {
	return ValidateCursorUsage(usage)
}

func valueByNames(values map[string]any, names ...string) (any, bool) {
	for _, name := range names {
		if value, exists := values[name]; exists {
			return value, true
		}
	}
	for _, name := range names {
		normalized := normalizeCursorName(name)
		for key, value := range values {
			if normalizeCursorName(key) == normalized {
				return value, true
			}
		}
	}
	return nil, false
}

func cursorString(values map[string]any, names ...string) string {
	for _, name := range names {
		if value, exists := valueByNames(values, name); exists {
			if text, ok := value.(string); ok {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

func cursorBool(values map[string]any, names ...string) bool {
	for _, name := range names {
		if value, exists := valueByNames(values, name); exists {
			if flag, ok := value.(bool); ok {
				return flag
			}
		}
	}
	return false
}

func cursorInt64(values map[string]any, names ...string) (int64, bool) {
	for _, name := range names {
		value, exists := valueByNames(values, name)
		if !exists {
			continue
		}
		switch item := value.(type) {
		case json.Number:
			number, err := strconv.ParseInt(item.String(), 10, 64)
			if err == nil && number >= 0 {
				return number, true
			}
			floating, floatErr := strconv.ParseFloat(item.String(), 64)
			if floatErr == nil && floating >= 0 && floating == float64(int64(floating)) {
				return int64(floating), true
			}
		case float64:
			if item >= 0 && item == float64(int64(item)) {
				return int64(item), true
			}
		case map[string]any:
			if number, ok := cursorInt64(item, "total", "count", "value"); ok {
				return number, true
			}
		}
	}
	return 0, false
}

func cursorMap(raw any) (map[string]any, bool) {
	value, ok := raw.(map[string]any)
	return value, ok
}

func normalizeCursorName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer("_", "", "-", "", " ", "")
	return replacer.Replace(value)
}
