package contracts

import (
	"errors"
	"fmt"
	"time"
)

const ProtocolVersion = "0.1.0"

var (
	statuses = map[string]bool{
		"PASS": true, "BLOCKED": true, "SKIPPED": true,
		"NOT_RUN": true, "PARTIAL": true, "NEEDS_HUMAN": true,
	}
	priority        = []string{"NOT_RUN", "PARTIAL", "BLOCKED", "NEEDS_HUMAN", "PASS"}
	feedbackReasons = map[string]bool{
		"evidence_missing":       true,
		"tool_failure":           true,
		"rule_error":             true,
		"model_evidence_unused":  true,
		"model_conclusion_wrong": true,
	}
	runtimeMetadata = map[string]any{
		"agent_version": "dev",
		"rules_version": "1",
		"skill_hash":    "unpackaged",
		"parameters":    map[string]any{},
	}
)

type ProtocolError struct {
	Message string
}

func (err *ProtocolError) Error() string {
	return err.Message
}

func Errorf(format string, args ...any) error {
	return &ProtocolError{Message: fmt.Sprintf(format, args...)}
}

func IsProtocolError(err error) bool {
	var target *ProtocolError
	return errors.As(err, &target)
}

func NowISO() string {
	return time.Now().Format("2006-01-02T15:04:05-07:00")
}

// SetRuntimeMetadata records the binary and packaged Skill that create runs.
func SetRuntimeMetadata(agentVersion, rulesVersion, skillHash string) {
	defaults := map[string]string{
		"agent_version": agentVersion,
		"rules_version": rulesVersion,
		"skill_hash":    skillHash,
	}
	for key, value := range defaults {
		if value != "" {
			runtimeMetadata[key] = value
		}
	}
}

func Worst(values []string) string {
	for _, status := range priority {
		for _, value := range values {
			if value == status {
				return status
			}
		}
	}
	return "PASS"
}

func ValidRunStatus(status string) bool {
	return statuses[status]
}

func ValidFeedbackReason(reason string) bool {
	return feedbackReasons[reason]
}

// RuntimeMetadata returns a copy of the packaged runtime identity.
func RuntimeMetadata() map[string]any {
	result := make(map[string]any, len(runtimeMetadata))
	for key, value := range runtimeMetadata {
		if parameters, ok := value.(map[string]any); ok {
			copied := make(map[string]any, len(parameters))
			for parameter, item := range parameters {
				copied[parameter] = item
			}
			result[key] = copied
			continue
		}
		result[key] = value
	}
	return result
}

// ModelMetadata freezes optional model details submitted with a result.
func ModelMetadata(value any) map[string]any {
	item, _ := value.(map[string]any)
	result := map[string]any{"parameters": map[string]any{}}
	for _, key := range []string{"provider", "name", "version"} {
		text, _ := item[key].(string)
		if text == "" {
			text = "unrecorded"
		}
		result[key] = text
	}
	if parameters, ok := item["parameters"].(map[string]any); ok {
		copied := make(map[string]any, len(parameters))
		for key, value := range parameters {
			copied[key] = value
		}
		result["parameters"] = copied
	}
	return result
}
