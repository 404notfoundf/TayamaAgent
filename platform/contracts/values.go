package contracts

import (
	"encoding/json"
	"strconv"
)

func String(value map[string]any, key string) string {
	text, _ := value[key].(string)
	return text
}

func StringSlice(value any) []string {
	items, ok := value.([]any)
	if !ok {
		if direct, ok := value.([]string); ok {
			return append([]string(nil), direct...)
		}
		return []string{}
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			result = append(result, text)
		}
	}
	return result
}

func Object(value any) (map[string]any, bool) {
	item, ok := value.(map[string]any)
	return item, ok
}

func Objects(value any) []map[string]any {
	items, ok := value.([]any)
	if !ok {
		if direct, ok := value.([]map[string]any); ok {
			return direct
		}
		return nil
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if object, ok := item.(map[string]any); ok {
			result = append(result, object)
		}
	}
	return result
}

func Bool(value map[string]any, key string) bool {
	result, _ := value[key].(bool)
	return result
}

func Int(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		return int(number), number == float64(int(number))
	case json.Number:
		parsed, err := strconv.Atoi(string(number))
		return parsed, err == nil
	case string:
		parsed, err := strconv.Atoi(number)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func IntValue(value any) int {
	result, _ := Int(value)
	return result
}

func Float(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case float64:
		return number, true
	case json.Number:
		parsed, err := strconv.ParseFloat(string(number), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}
