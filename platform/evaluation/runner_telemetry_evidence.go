package evaluation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"tayamaagent.local/platform/contracts"
)

// VerifiedRunnerTelemetry is a bounded metadata file checked against the
// normalized adapter response.
type VerifiedRunnerTelemetry struct {
	Body   []byte
	SHA256 string
	Source string
	Legacy bool
}

func (verified VerifiedRunnerTelemetry) ArtifactName() string {
	if verified.Legacy {
		return "cursor-telemetry.json"
	}
	return RunnerTelemetryArtifact
}

// ReadVerifiedRunnerTelemetry prefers runner-telemetry.json and falls back to
// the historical Cursor filename for runs created before the neutral protocol.
func ReadVerifiedRunnerTelemetry(
	evidenceRoot string,
	response AdapterResponse,
) (VerifiedRunnerTelemetry, error) {
	return readVerifiedRunnerTelemetryAt(evidenceRoot, "adapter", response)
}

func readVerifiedRunnerTelemetryAt(
	evidenceRoot, artifactDirectory string,
	response AdapterResponse,
) (VerifiedRunnerTelemetry, error) {
	var verified VerifiedRunnerTelemetry
	body, truncated, err := contracts.ReadRegularFileWithin(
		evidenceRoot,
		filepath.Join(artifactDirectory, RunnerTelemetryArtifact),
		MaxRunnerTelemetryBytes,
	)
	if err == nil {
		if truncated || len(body) == 0 {
			return verified, contracts.Errorf("Runner 遥测证据为空或超过大小上限")
		}
		if problem := trustedAdapterTelemetryProblem(response.Model, response.Cost); problem != "" {
			return verified, contracts.Errorf("%s", problem)
		}
		if err := validateRunnerTelemetryBody(body, response); err != nil {
			return verified, err
		}
		verified.Body = append([]byte(nil), body...)
		verified.SHA256 = contracts.SHA256Bytes(body)
		verified.Source = response.Cost.Source
		return verified, nil
	}
	if !os.IsNotExist(err) {
		return verified, contracts.Errorf("无法读取 Runner 遥测证据：%v", err)
	}
	legacy, legacyErr := readVerifiedCursorTelemetryAt(
		evidenceRoot, artifactDirectory, response,
	)
	if legacyErr != nil {
		return verified, legacyErr
	}
	verified.Body = legacy.Body
	verified.SHA256 = legacy.SHA256
	verified.Source = CursorTelemetrySource
	verified.Legacy = true
	return verified, nil
}

func validateRunnerTelemetryBody(body []byte, response AdapterResponse) error {
	if !runnerJSONHasUniqueKeys(body) {
		return contracts.Errorf("Runner 遥测证据包含重复或非法 JSON 字段")
	}
	telemetry, err := contracts.DecodeStrictObject(body)
	if err != nil {
		return contracts.Errorf("Runner 遥测证据不是严格 JSON 对象：%v", err)
	}
	if !cursorTelemetryExactKeys(telemetry, []string{
		"source", "model", "cost", "session_id", "request_id",
		"duration_ms", "usage", "tool_calls", "status",
	}, []string{"adapter", "turns"}) {
		return contracts.Errorf("Runner 遥测证据字段不完整或包含未知字段")
	}
	source := strings.TrimSpace(contracts.String(telemetry, "source"))
	if source != response.Cost.Source ||
		(source != TrustedRunnerTelemetrySource && source != CursorTelemetrySource) ||
		contracts.String(telemetry, "status") != "success" {
		return contracts.Errorf("Runner 遥测证据来源或状态无效")
	}
	if adapter, exists := telemetry["adapter"]; exists {
		if _, ok := adapter.(string); !ok {
			return contracts.Errorf("Runner 遥测证据 adapter 字段无效")
		}
	}
	if duration, ok := cursorTelemetryInt64(telemetry["duration_ms"]); !ok || duration < 0 {
		return contracts.Errorf("Runner 遥测证据耗时无效")
	}
	if rawTurns, exists := telemetry["turns"]; exists {
		if turns, ok := cursorTelemetryInt64(rawTurns); !ok || turns < 0 {
			return contracts.Errorf("Runner 遥测证据轮次无效")
		}
	}
	model, ok := contracts.Object(telemetry["model"])
	if !ok || !cursorTelemetryExactKeys(
		model,
		[]string{"provider", "name", "version", "parameters"},
		nil,
	) {
		return contracts.Errorf("Runner 遥测证据模型对象无效")
	}
	if contracts.String(model, "provider") != response.Model.Provider ||
		contracts.String(model, "name") != response.Model.Name ||
		!cursorTelemetryModelVersionMatches(
			contracts.String(model, "version"), response.Model.Version,
		) {
		return contracts.Errorf("Runner 遥测证据模型身份与标准化响应不一致")
	}
	rawParameters, ok := contracts.Object(model["parameters"])
	if !ok {
		return contracts.Errorf("Runner 遥测证据模型参数无效")
	}
	expectedParameters := map[string]any{}
	for key, value := range response.Model.Parameters {
		if normalizeCursorName(key) != normalizeCursorName("telemetry_source") {
			expectedParameters[key] = value
		}
	}
	if !runnerTelemetryJSONEqual(rawParameters, expectedParameters) {
		return contracts.Errorf("Runner 遥测证据模型参数与标准化响应不一致")
	}
	cost, ok := contracts.Object(telemetry["cost"])
	if !ok || !cursorTelemetryExactKeys(
		cost,
		[]string{"amount", "currency", "known"},
		nil,
	) {
		return contracts.Errorf("Runner 遥测证据成本对象无效")
	}
	amount, amountOK := contracts.Float(cost["amount"])
	known, knownOK := cost["known"].(bool)
	currency := strings.ToUpper(strings.TrimSpace(contracts.String(cost, "currency")))
	if !amountOK || amount < 0 || !knownOK ||
		amount != response.Cost.Amount || known != response.Cost.CostKnown() ||
		currency != strings.ToUpper(response.Cost.Currency) {
		return contracts.Errorf("Runner 遥测证据成本与标准化响应不一致")
	}
	usageObject, ok := contracts.Object(telemetry["usage"])
	if !ok || !cursorTelemetryExactKeys(usageObject, []string{
		"input_tokens", "output_tokens", "cache_read_tokens",
		"cache_write_tokens", "reasoning_tokens", "total_tokens",
	}, nil) {
		return contracts.Errorf("Runner 遥测证据 Token usage 对象无效")
	}
	expectedUsage := response.Cost.Usage
	if expectedUsage == nil {
		return contracts.Errorf("标准化响应缺少 Runner Token 用量")
	}
	usage, problem := parseRunnerTokenUsage(usageObject)
	if problem != "" {
		return contracts.Errorf("%s", problem)
	}
	if usage != (CursorUsage{
		InputTokens: expectedUsage.InputTokens, OutputTokens: expectedUsage.OutputTokens,
		CacheReadTokens:  expectedUsage.CacheReadTokens,
		CacheWriteTokens: expectedUsage.CacheWriteTokens,
		ReasoningTokens:  expectedUsage.ReasoningTokens,
		TotalTokens:      expectedUsage.TotalTokens,
	}) {
		return contracts.Errorf("Runner 遥测证据 Token 用量与标准化响应不一致")
	}
	if contracts.String(telemetry, "session_id") != expectedUsage.SessionID ||
		contracts.String(telemetry, "request_id") != expectedUsage.RequestID {
		return contracts.Errorf("Runner 遥测证据会话身份与标准化响应不一致")
	}
	toolCalls, problem := parseRunnerToolCalls(telemetry["tool_calls"])
	if problem != "" {
		return contracts.Errorf("%s", problem)
	}
	toolNames := make([]string, 0, len(toolCalls))
	seen := map[string]bool{}
	for _, call := range toolCalls {
		if !seen[call.Name] {
			seen[call.Name] = true
			toolNames = append(toolNames, call.Name)
		}
	}
	if len(toolCalls) != expectedUsage.ToolCalls ||
		!reflect.DeepEqual(toolNames, expectedUsage.ToolNames) {
		return contracts.Errorf("Runner 遥测证据工具调用与标准化响应不一致")
	}
	return nil
}

func runnerTelemetryJSONEqual(left, right any) bool {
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
