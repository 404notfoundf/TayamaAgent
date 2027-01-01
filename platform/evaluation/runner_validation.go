package evaluation

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const MaxRunnerStreamBytes = 16 << 20

type RunnerUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

func runnerComponentTokenSum(usage RunnerUsage) (int64, bool) {
	sum := int64(0)
	for _, value := range []int64{usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens} {
		if value < 0 || sum > math.MaxInt64-value {
			return 0, true
		}
		sum += value
	}
	return sum, false
}

func ValidateRunnerUsage(usage RunnerUsage) error {
	if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.CacheReadTokens < 0 ||
		usage.CacheWriteTokens < 0 || usage.ReasoningTokens < 0 || usage.TotalTokens < 0 {
		return contracts.Errorf("Token 用量不能为负数")
	}
	sum, overflow := runnerComponentTokenSum(usage)
	if overflow {
		return contracts.Errorf("分项 Token 合计超过范围")
	}
	if usage.TotalTokens < sum {
		return contracts.Errorf("显式 total_tokens=%d 低于分项合计 %d", usage.TotalTokens, sum)
	}
	return nil
}

func runnerTelemetryExactKeys(object map[string]any, required, optional []string) bool {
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

func runnerTelemetryInt64(raw any) (int64, bool) {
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

func runnerTelemetryModelVersionMatches(raw, normalized string) bool {
	return raw == normalized || (raw == "" && normalized == "unreported")
}

func normalizeRunnerName(value string) string {
	var result strings.Builder
	for _, character := range strings.ToLower(value) {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' {
			result.WriteRune(character)
		}
	}
	return result.String()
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
	if leftDecoder.Decode(&normalizedLeft) != nil || rightDecoder.Decode(&normalizedRight) != nil {
		return false
	}
	return reflect.DeepEqual(normalizedLeft, normalizedRight)
}
