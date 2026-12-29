package harness

import (
	"strings"

	contracts "tayamaagent.local/platform/contracts"
)

// AdvisorPolicy controls the optional second-opinion Harness calls for one run.
type AdvisorPolicy struct {
	Allowed  []string
	Triggers []string
}

type advisorCallMetadata struct {
	trigger    string
	outcome    string
	durationMS int
	errorText  string
}

func parseAdvisorCall(
	label string,
	object map[string]any,
	policy AdvisorPolicy,
	problems []string,
) (advisorCallMetadata, []string) {
	metadata := advisorCallMetadata{
		trigger:    strings.TrimSpace(contracts.String(object, "trigger")),
		outcome:    strings.TrimSpace(contracts.String(object, "outcome")),
		errorText:  strings.TrimSpace(contracts.String(object, "error")),
		durationMS: -1,
	}
	if metadata.trigger == "" {
		problems = append(problems, label+" Advisor 调用缺少 trigger")
	} else if !stringSet(policy.Triggers)[metadata.trigger] {
		problems = append(problems, label+" Advisor trigger 未命中选择："+metadata.trigger)
	}
	if metadata.outcome != "ok" && metadata.outcome != "timeout" && metadata.outcome != "failed" {
		problems = append(problems, label+" Advisor outcome 只能是 ok、timeout 或 failed")
	}
	rawDuration, present := object["duration_ms"]
	if !present {
		problems = append(problems, label+" Advisor 调用缺少 duration_ms")
	} else if _, text := rawDuration.(string); !text {
		if duration, ok := contracts.Int(rawDuration); ok && duration >= 0 {
			metadata.durationMS = duration
		} else {
			problems = append(problems, label+" Advisor duration_ms 必须是非负整数")
		}
	} else {
		problems = append(problems, label+" Advisor duration_ms 必须是非负整数")
	}
	if metadata.outcome != "ok" && metadata.errorText == "" {
		problems = append(problems, label+" Advisor 超时或失败时必须填写 error")
	}
	return metadata, problems
}

// SummarizeAdvisor makes trigger, outcome, duration and non-authoritative effect visible.
func SummarizeAdvisor(policy AdvisorPolicy, calls []map[string]any) map[string]any {
	status := "not_triggered"
	if len(policy.Triggers) > 0 {
		status = "pending"
	}
	duration := 0
	count := 0
	errorStatus := ""
	for _, call := range calls {
		if contracts.String(call, "role") != "advisor" {
			continue
		}
		count++
		duration += contracts.IntValue(call["duration_ms"])
		switch contracts.String(call, "outcome") {
		case "ok":
			status = "completed"
		case "timeout":
			if errorStatus != "failed" {
				errorStatus = "timeout"
			}
		case "failed":
			errorStatus = "failed"
		}
	}
	if errorStatus != "" {
		status = errorStatus
	}
	allowed := append([]string{}, policy.Allowed...)
	triggers := append([]string{}, policy.Triggers...)
	if allowed == nil {
		allowed = []string{}
	}
	if triggers == nil {
		triggers = []string{}
	}
	return map[string]any{
		"status": status, "allowed": allowed, "triggers": triggers,
		"calls": count, "duration_ms": duration,
		"influence": "recorded_only_does_not_change_verdict",
	}
}
