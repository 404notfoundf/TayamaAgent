package insights

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
)

const (
	SessionFormatAuto    = "auto"
	SessionFormatSession = "session"
	SessionFormatCursor  = "cursor"
)

// LoadSessionWithFormat reads one explicit session file. Auto accepts either
// the native session schema or Cursor stream-json output.
func LoadSessionWithFormat(path, format string) (Session, error) {
	normalized := strings.ToLower(strings.TrimSpace(format))
	switch normalized {
	case "", SessionFormatAuto, SessionFormatSession, SessionFormatCursor:
	default:
		return Session{}, contracts.Errorf("不支持的会话输入格式：%s", format)
	}
	data, err := readSessionFile(path)
	if err != nil {
		return Session{}, err
	}
	switch normalized {
	case "", SessionFormatAuto:
		if LooksLikeCursorSession(data) {
			return ParseCursorSession(data)
		}
		return decodeSession(data)
	case SessionFormatSession:
		return decodeSession(data)
	case SessionFormatCursor:
		return ParseCursorSession(data)
	}
	return Session{}, contracts.Errorf("不支持的会话输入格式：%s", format)
}

// LooksLikeCursorSession distinguishes Cursor NDJSON from the native session
// schema without accepting arbitrary JSON.
func LooksLikeCursorSession(data []byte) bool {
	if len(data) > maxSessionFileBytes {
		return false
	}
	if evaluation.LooksLikeCursorStream(data) {
		return true
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		line := bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(line) == 0 {
			continue
		}
		if !bytes.HasPrefix(line, []byte("{")) {
			return false
		}
		rest := bytes.TrimSpace(line[1:])
		return bytes.HasPrefix(rest, []byte(`"type"`))
	}
	return false
}

// ParseCursorSession converts bounded Cursor stream-json into the redacted,
// signal-free insight session schema. Signals remain an explicit human input.
func ParseCursorSession(data []byte) (Session, error) {
	if len(data) > maxSessionFileBytes {
		return Session{}, contracts.Errorf("Cursor 会话文件超过 8 MiB 上限")
	}
	parsed, err := evaluation.ParseCursorStream(data)
	if err != nil {
		return Session{}, contracts.Errorf("Cursor 会话流无效：%v", err)
	}
	if !strings.EqualFold(parsed.Status, "success") || parsed.Error != "" {
		reason := parsed.Error
		if reason == "" {
			reason = parsed.Status
		}
		return Session{}, contracts.Errorf("Cursor 会话未成功完成：%s", reason)
	}
	conversation, err := scanCursorConversation(data)
	if err != nil {
		return Session{}, err
	}
	if strings.TrimSpace(parsed.SessionID) == "" {
		return Session{}, contracts.Errorf("Cursor 会话缺少 session_id")
	}
	if strings.TrimSpace(parsed.Model.Name) == "" {
		return Session{}, contracts.Errorf("Cursor 会话缺少真实模型名称")
	}
	if !conversation.usageReported {
		return Session{}, contracts.Errorf("Cursor 会话缺少真实 Token usage")
	}
	if !conversation.durationReported {
		return Session{}, contracts.Errorf("Cursor 会话缺少真实 duration_ms")
	}
	if len(conversation.messages) == 0 || len(conversation.messages) > maxMessages {
		return Session{}, contracts.Errorf(
			"Cursor 会话消息数量必须在 1 到 %d 之间", maxMessages,
		)
	}
	modelProvider := strings.TrimSpace(parsed.Model.Provider)
	if modelProvider == "" {
		modelProvider = "cursor"
	}
	modelVersion := strings.TrimSpace(parsed.Model.Version)
	if modelVersion == "" {
		modelVersion = "unreported"
	}
	parameters, err := redactedCursorParameters(parsed.Model.Parameters)
	if err != nil {
		return Session{}, err
	}
	turns := parsed.Turns
	if turns == 0 {
		turns = conversation.assistantMessages
	}
	session := Session{
		SchemaVersion: SchemaVersion,
		Source:        "cursor",
		SessionID:     contracts.RedactText(parsed.SessionID),
		Messages:      conversation.messages,
		Signals:       []Signal{},
		Metrics: &SessionMetrics{
			Model: SessionModel{
				Provider:   contracts.RedactText(modelProvider),
				Name:       contracts.RedactText(parsed.Model.Name),
				Version:    contracts.RedactText(modelVersion),
				Parameters: parameters,
			},
			Usage: SessionUsage{
				InputTokens:      parsed.Usage.InputTokens,
				OutputTokens:     parsed.Usage.OutputTokens,
				CacheReadTokens:  parsed.Usage.CacheReadTokens,
				CacheWriteTokens: parsed.Usage.CacheWriteTokens,
				ReasoningTokens:  parsed.Usage.ReasoningTokens,
				TotalTokens:      parsed.Usage.TotalTokens,
			},
			Turns:      turns,
			DurationMS: parsed.DurationMS,
			ToolCalls:  len(parsed.ToolCalls),
			ToolNames:  cursorToolNames(parsed.ToolCalls),
			RequestID:  contracts.RedactText(parsed.RequestID),
			Source:     "cursor-cli-stream-json",
		},
	}
	if err := validateSession(&session); err != nil {
		return Session{}, err
	}
	return session, nil
}

type cursorConversation struct {
	messages          []Message
	assistantMessages int64
	usageReported     bool
	durationReported  bool
}

func scanCursorConversation(data []byte) (cursorConversation, error) {
	result := cursorConversation{}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	resultText := ""
	for index, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSpace(bytes.TrimSuffix(raw, []byte{'\r'}))
		if len(raw) == 0 {
			continue
		}
		event, err := contracts.DecodeStrictObject(raw)
		if err != nil {
			return cursorConversation{}, contracts.Errorf(
				"Cursor 会话第 %d 行无效：%v", index+1, err,
			)
		}
		kind, _ := event["type"].(string)
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "user":
			text := cursorMessageText(event)
			if text != "" {
				if err := appendCursorMessage(&result, "user", text); err != nil {
					return cursorConversation{}, err
				}
			}
		case "assistant":
			text := cursorMessageText(event)
			if text != "" {
				if err := appendCursorMessage(&result, "assistant", text); err != nil {
					return cursorConversation{}, err
				}
				result.assistantMessages++
			}
		case "result":
			resultText = cursorResultText(event["result"])
			result.usageReported = cursorUsageReported(event)
			result.durationReported = cursorDurationPresent(event)
		}
	}
	if resultText != "" && result.assistantMessages == 0 {
		if err := appendCursorMessage(&result, "assistant", resultText); err != nil {
			return cursorConversation{}, err
		}
		result.assistantMessages = 1
	}
	if result.assistantMessages == 0 {
		return cursorConversation{}, contracts.Errorf("Cursor 会话缺少助手消息")
	}
	return result, nil
}

func appendCursorMessage(result *cursorConversation, role, text string) error {
	text = strings.TrimSpace(contracts.RedactText(text))
	if text == "" {
		return nil
	}
	if len(result.messages) >= maxMessages {
		return contracts.Errorf("Cursor 会话消息数量超过 %d 条上限", maxMessages)
	}
	id := "m" + strconv.Itoa(len(result.messages)+1)
	result.messages = append(result.messages, Message{ID: id, Role: role, Text: text})
	return nil
}

func cursorMessageText(event map[string]any) string {
	message, ok := event["message"].(map[string]any)
	if !ok {
		message = event
	}
	switch content := message["content"].(type) {
	case string:
		return strings.TrimSpace(content)
	case []any:
		parts := []string{}
		for _, rawItem := range content {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			kind, _ := item["type"].(string)
			if strings.ToLower(strings.TrimSpace(kind)) != "text" {
				continue
			}
			if text, ok := item["text"].(string); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, strings.TrimSpace(text))
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func cursorResultText(raw any) string {
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case map[string]any, []any:
		body, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return string(body)
	default:
		return ""
	}
}

func cursorDurationPresent(event map[string]any) bool {
	for _, name := range []string{"duration_ms", "durationMs"} {
		if raw, exists := event[name]; exists {
			if number, ok := raw.(json.Number); ok {
				value, err := number.Int64()
				if err == nil {
					return value >= 0
				}
				floating, floatErr := number.Float64()
				return floatErr == nil && floating >= 0 &&
					floating == float64(int64(floating))
			}
		}
	}
	return false
}

func cursorUsagePresent(raw any) bool {
	usage, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	tokenFields := map[string]bool{
		"inputtokens": true, "input_tokens": true, "prompttokens": true,
		"prompt_tokens": true, "outputtokens": true, "output_tokens": true,
		"completiontokens": true, "completion_tokens": true, "cachereadtokens": true,
		"cache_read_tokens": true, "cache_read_input_tokens": true,
		"cachereadinputtokens": true, "cachedtokens": true, "cachewritetokens": true,
		"cache_write_tokens": true, "cache_write_input_tokens": true,
		"cachewriteinputtokens": true, "cachecreationinputtokens": true,
		"cache_creation_input_tokens": true, "cachecreationtokens": true,
		"cache_creation_tokens": true, "reasoningtokens": true,
		"reasoning_tokens": true, "totaltokens": true, "total_tokens": true,
	}
	for key, value := range usage {
		if tokenFields[normalizeCursorMetricName(key)] {
			if _, ok := value.(json.Number); ok {
				return true
			}
		}
		if nested, ok := value.(map[string]any); ok && cursorUsagePresent(nested) {
			return true
		}
	}
	return false
}

func cursorUsageReported(event map[string]any) bool {
	for _, name := range []string{
		"usage", "token_usage", "tokenUsage", "usage_snapshot", "usageSnapshot",
		"token_usage_snapshot", "tokenUsageSnapshot", "metrics",
	} {
		if raw, exists := event[name]; exists && cursorUsagePresent(raw) {
			return true
		}
	}
	return false
}

func normalizeCursorMetricName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer("_", "", "-", "", " ", "")
	return replacer.Replace(value)
}

func cursorToolNames(calls []evaluation.CursorToolCall) []string {
	seen := map[string]bool{}
	names := []string{}
	for _, call := range calls {
		name := strings.TrimSpace(contracts.RedactText(call.Name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func redactedCursorParameters(raw map[string]any) (map[string]any, error) {
	if raw == nil {
		return map[string]any{}, nil
	}
	safe, err := contracts.RedactedJSONValue(raw)
	if err != nil {
		return nil, contracts.Errorf("无法脱敏 Cursor 模型参数：%v", err)
	}
	parameters, ok := safe.(map[string]any)
	if !ok {
		return nil, contracts.Errorf("Cursor 模型参数必须是对象")
	}
	return parameters, nil
}
