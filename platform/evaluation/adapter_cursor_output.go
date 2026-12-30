package evaluation

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"

	"tayamaagent.local/platform/contracts"
)

func unpackAdapterOutput(data []byte) ([]byte, *CursorAdapterResult, string) {
	if !looksLikeCursorStream(data) {
		return data, nil, ""
	}
	parsed, err := ParseCursorStream(data)
	if err != nil {
		return nil, nil, err.Error()
	}
	if !strings.EqualFold(parsed.Status, "success") {
		reason := "Cursor CLI 未成功完成"
		if parsed.Error != "" {
			reason += "：" + parsed.Error
		}
		return nil, nil, reason
	}
	return parsed.Result, &parsed, ""
}

func looksLikeCursorStream(data []byte) bool {
	line := bytes.TrimSpace(data)
	if index := bytes.IndexByte(line, '\n'); index >= 0 {
		line = line[:index]
	}
	value := map[string]any{}
	if err := json.Unmarshal(line, &value); err != nil {
		return bytes.Contains(data, []byte(`"type"`))
	}
	kind, ok := value["type"].(string)
	return ok && strings.TrimSpace(kind) != ""
}

func applyCursorTelemetry(
	response AdapterResponse,
	cursor CursorAdapterResult,
) (AdapterResponse, string) {
	if strings.TrimSpace(cursor.Model.Name) == "" {
		return response, "Cursor 遥测缺少实际模型名称"
	}
	version := strings.TrimSpace(cursor.Model.Version)
	if version == "" {
		version = "unreported"
	}
	provider := strings.TrimSpace(cursor.Model.Provider)
	if provider == "" {
		provider = "cursor"
	}
	parameters := map[string]any{}
	for key, value := range cursor.Model.Parameters {
		parameters[key] = value
	}
	parameters["telemetry_source"] = "cursor-cli-stream-json"
	response.Model = AdapterModel{
		Provider: provider, Name: cursor.Model.Name,
		Version: version, Parameters: parameters,
	}
	response.Cost = cursorAdapterCost(cursor)
	return response, ""
}

func applyCursorGraderTelemetry(
	response GraderResponse,
	cursor CursorAdapterResult,
) (GraderResponse, string) {
	if strings.TrimSpace(cursor.Model.Name) == "" {
		return response, "Cursor 遥测缺少实际评分模型名称"
	}
	version := strings.TrimSpace(cursor.Model.Version)
	if version == "" {
		version = "unreported"
	}
	provider := strings.TrimSpace(cursor.Model.Provider)
	if provider == "" {
		provider = "cursor"
	}
	parameters := map[string]any{}
	for key, value := range cursor.Model.Parameters {
		parameters[key] = value
	}
	parameters["telemetry_source"] = "cursor-cli-stream-json"
	response.Model = AdapterModel{
		Provider: provider, Name: cursor.Model.Name,
		Version: version, Parameters: parameters,
	}
	response.Cost = cursorAdapterCost(cursor)
	return response, ""
}

func cursorAdapterCost(cursor CursorAdapterResult) AdapterCost {
	toolNames := make([]string, 0, len(cursor.ToolCalls))
	seen := map[string]bool{}
	for _, call := range cursor.ToolCalls {
		if seen[call.Name] {
			continue
		}
		seen[call.Name] = true
		toolNames = append(toolNames, call.Name)
	}
	return AdapterCost{
		Amount: 0, Currency: "USD", Known: false,
		Source: "cursor-cli-stream-json",
		Usage: &AdapterUsage{
			InputTokens:      cursor.Usage.InputTokens,
			OutputTokens:     cursor.Usage.OutputTokens,
			CacheReadTokens:  cursor.Usage.CacheReadTokens,
			CacheWriteTokens: cursor.Usage.CacheWriteTokens,
			ReasoningTokens:  cursor.Usage.ReasoningTokens,
			TotalTokens:      cursor.Usage.TotalTokens,
			SessionID:        cursor.SessionID, RequestID: cursor.RequestID,
			ToolCalls: len(cursor.ToolCalls), ToolNames: toolNames,
		},
	}
}

func persistCursorTelemetry(
	workspace *adapterWorkspace,
	cursor CursorAdapterResult,
) error {
	body, err := marshalCursorTelemetry(cursor)
	if err != nil {
		return err
	}
	return contracts.WriteFileAtRoot(
		workspace.root,
		filepath.Join(workspace.artifactRel, "cursor-telemetry.json"),
		[]byte(contracts.RedactText(string(body))), 0o644,
	)
}
