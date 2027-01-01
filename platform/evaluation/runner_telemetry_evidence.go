package evaluation

import (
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
}

func (VerifiedRunnerTelemetry) ArtifactName() string {
	return RunnerTelemetryArtifact
}

// ReadVerifiedRunnerTelemetry validates the standard Runner telemetry artifact.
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
	return verified, contracts.Errorf("Runner 遥测证据不存在")
}

func validateRunnerTelemetryBody(body []byte, response AdapterResponse) error {
	if !runnerJSONHasUniqueKeys(body) {
		return contracts.Errorf("Runner 遥测证据包含重复或非法 JSON 字段")
	}
	telemetry, err := contracts.DecodeStrictObject(body)
	if err != nil {
		return contracts.Errorf("Runner 遥测证据不是严格 JSON 对象：%v", err)
	}
	if !runnerTelemetryExactKeys(telemetry, []string{
		"source", "model", "cost", "session_id", "request_id",
		"duration_ms", "usage", "tool_calls", "status",
	}, []string{"adapter", "turns"}) {
		return contracts.Errorf("Runner 遥测证据字段不完整或包含未知字段")
	}
	source := strings.TrimSpace(contracts.String(telemetry, "source"))
	if source != response.Cost.Source || source != TrustedRunnerTelemetrySource ||
		contracts.String(telemetry, "status") != "success" {
		return contracts.Errorf("Runner 遥测证据来源或状态无效")
	}
	if adapter, exists := telemetry["adapter"]; exists {
		if _, ok := adapter.(string); !ok {
			return contracts.Errorf("Runner 遥测证据 adapter 字段无效")
		}
	}
	if duration, ok := runnerTelemetryInt64(telemetry["duration_ms"]); !ok || duration < 0 {
		return contracts.Errorf("Runner 遥测证据耗时无效")
	}
	if rawTurns, exists := telemetry["turns"]; exists {
		if turns, ok := runnerTelemetryInt64(rawTurns); !ok || turns < 0 {
			return contracts.Errorf("Runner 遥测证据轮次无效")
		}
	}
	model, ok := contracts.Object(telemetry["model"])
	if !ok || !runnerTelemetryExactKeys(
		model,
		[]string{"provider", "name", "version", "parameters"},
		nil,
	) {
		return contracts.Errorf("Runner 遥测证据模型对象无效")
	}
	if contracts.String(model, "provider") != response.Model.Provider ||
		contracts.String(model, "name") != response.Model.Name ||
		!runnerTelemetryModelVersionMatches(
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
		if key != "telemetry_source" {
			expectedParameters[key] = value
		}
	}
	if !runnerTelemetryJSONEqual(rawParameters, expectedParameters) {
		return contracts.Errorf("Runner 遥测证据模型参数与标准化响应不一致")
	}
	cost, ok := contracts.Object(telemetry["cost"])
	if !ok || !runnerTelemetryExactKeys(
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
	if !ok || !runnerTelemetryExactKeys(usageObject, []string{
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
	if usage != (RunnerUsage{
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
