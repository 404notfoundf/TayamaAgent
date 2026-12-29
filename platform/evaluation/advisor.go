package evaluation

import (
	"strings"

	"tayamaagent.local/platform/contracts"
)

type BacktestAdvisorResult struct {
	Status     string   `json:"status"`
	Allowed    []string `json:"allowed"`
	Triggers   []string `json:"triggers"`
	Calls      int      `json:"calls"`
	DurationMS int64    `json:"duration_ms"`
	Influence  string   `json:"influence,omitempty"`
}

// BacktestAdvisorSummary counts only runs that recorded Advisor metadata.
// Status rates use triggered runs as the denominator, and triggered duration
// includes pending triggers with zero measured Advisor time.
type BacktestAdvisorSummary struct {
	ObservedRuns               int            `json:"observed_runs"`
	TriggeredRuns              int            `json:"triggered_runs"`
	NotTriggeredRuns           int            `json:"not_triggered_runs"`
	PendingRuns                int            `json:"pending_runs"`
	CompletedRuns              int            `json:"completed_runs"`
	TimeoutRuns                int            `json:"timeout_runs"`
	FailedRuns                 int            `json:"failed_runs"`
	TriggerRate                float64        `json:"trigger_rate"`
	PendingRate                float64        `json:"pending_rate"`
	CompletedRate              float64        `json:"completed_rate"`
	TimeoutRate                float64        `json:"timeout_rate"`
	FailureRate                float64        `json:"failure_rate"`
	Calls                      int            `json:"calls"`
	TotalDurationMS            int64          `json:"total_duration_ms"`
	AverageTriggeredDurationMS float64        `json:"average_triggered_duration_ms"`
	AverageCallDurationMS      float64        `json:"average_call_duration_ms"`
	TriggerCounts              map[string]int `json:"trigger_counts"`
}

type BacktestAdvisorDelta struct {
	ObservedRunsDelta               int            `json:"observed_runs_delta"`
	TriggeredRunsDelta              int            `json:"triggered_runs_delta"`
	NotTriggeredRunsDelta           int            `json:"not_triggered_runs_delta"`
	PendingRunsDelta                int            `json:"pending_runs_delta"`
	CompletedRunsDelta              int            `json:"completed_runs_delta"`
	TimeoutRunsDelta                int            `json:"timeout_runs_delta"`
	FailedRunsDelta                 int            `json:"failed_runs_delta"`
	TriggerRateDelta                float64        `json:"trigger_rate_delta"`
	PendingRateDelta                float64        `json:"pending_rate_delta"`
	CompletedRateDelta              float64        `json:"completed_rate_delta"`
	TimeoutRateDelta                float64        `json:"timeout_rate_delta"`
	FailureRateDelta                float64        `json:"failure_rate_delta"`
	CallsDelta                      int            `json:"calls_delta"`
	TotalDurationMSDelta            int64          `json:"total_duration_ms_delta"`
	AverageTriggeredDurationMSDelta float64        `json:"average_triggered_duration_ms_delta"`
	AverageCallDurationMSDelta      float64        `json:"average_call_duration_ms_delta"`
	TriggerCountsDelta              map[string]int `json:"trigger_counts_delta,omitempty"`
}

type BacktestAdvisorChange struct {
	Name     string                 `json:"name"`
	Baseline BacktestAdvisorSummary `json:"baseline"`
	Current  BacktestAdvisorSummary `json:"current"`
	Delta    BacktestAdvisorDelta   `json:"delta"`
}

func ParseBacktestAdvisorResult(value any) *BacktestAdvisorResult {
	object, ok := contracts.Object(value)
	if !ok {
		return nil
	}
	status := strings.TrimSpace(contracts.String(object, "status"))
	switch status {
	case "not_triggered", "pending", "completed", "timeout", "failed":
	default:
		return nil
	}
	calls, _ := contracts.Int(object["calls"])
	if calls < 0 {
		calls = 0
	}
	duration, _ := contracts.Int(object["duration_ms"])
	if duration < 0 {
		duration = 0
	}
	return &BacktestAdvisorResult{
		Status:     status,
		Allowed:    contracts.StringSlice(object["allowed"]),
		Triggers:   contracts.StringSlice(object["triggers"]),
		Calls:      calls,
		DurationMS: int64(duration),
		Influence:  strings.TrimSpace(contracts.String(object, "influence")),
	}
}

func summarizeBacktestAdvisors(items []BacktestCaseResult) *BacktestAdvisorSummary {
	summary := BacktestAdvisorSummary{TriggerCounts: map[string]int{}}
	for _, item := range items {
		advisor := item.Advisor
		if advisor == nil {
			continue
		}
		summary.ObservedRuns++
		summary.Calls += advisor.Calls
		summary.TotalDurationMS += advisor.DurationMS
		if advisor.Status == "not_triggered" {
			summary.NotTriggeredRuns++
			continue
		}
		summary.TriggeredRuns++
		switch advisor.Status {
		case "pending":
			summary.PendingRuns++
		case "completed":
			summary.CompletedRuns++
		case "timeout":
			summary.TimeoutRuns++
		case "failed":
			summary.FailedRuns++
		}
		seen := map[string]bool{}
		for _, trigger := range advisor.Triggers {
			trigger = strings.TrimSpace(trigger)
			if trigger == "" || seen[trigger] {
				continue
			}
			seen[trigger] = true
			summary.TriggerCounts[trigger]++
		}
	}
	if summary.ObservedRuns == 0 {
		return nil
	}
	summary.TriggerRate = float64(summary.TriggeredRuns) / float64(summary.ObservedRuns)
	if summary.TriggeredRuns > 0 {
		triggered := float64(summary.TriggeredRuns)
		summary.PendingRate = float64(summary.PendingRuns) / triggered
		summary.CompletedRate = float64(summary.CompletedRuns) / triggered
		summary.TimeoutRate = float64(summary.TimeoutRuns) / triggered
		summary.FailureRate = float64(summary.FailedRuns) / triggered
		summary.AverageTriggeredDurationMS = float64(summary.TotalDurationMS) / triggered
	}
	if summary.Calls > 0 {
		summary.AverageCallDurationMS = float64(summary.TotalDurationMS) / float64(summary.Calls)
	}
	return &summary
}

func backtestAdvisorDelta(baseline, current BacktestAdvisorSummary) BacktestAdvisorDelta {
	delta := BacktestAdvisorDelta{
		ObservedRunsDelta:               current.ObservedRuns - baseline.ObservedRuns,
		TriggeredRunsDelta:              current.TriggeredRuns - baseline.TriggeredRuns,
		NotTriggeredRunsDelta:           current.NotTriggeredRuns - baseline.NotTriggeredRuns,
		PendingRunsDelta:                current.PendingRuns - baseline.PendingRuns,
		CompletedRunsDelta:              current.CompletedRuns - baseline.CompletedRuns,
		TimeoutRunsDelta:                current.TimeoutRuns - baseline.TimeoutRuns,
		FailedRunsDelta:                 current.FailedRuns - baseline.FailedRuns,
		TriggerRateDelta:                current.TriggerRate - baseline.TriggerRate,
		PendingRateDelta:                current.PendingRate - baseline.PendingRate,
		CompletedRateDelta:              current.CompletedRate - baseline.CompletedRate,
		TimeoutRateDelta:                current.TimeoutRate - baseline.TimeoutRate,
		FailureRateDelta:                current.FailureRate - baseline.FailureRate,
		CallsDelta:                      current.Calls - baseline.Calls,
		TotalDurationMSDelta:            current.TotalDurationMS - baseline.TotalDurationMS,
		AverageTriggeredDurationMSDelta: current.AverageTriggeredDurationMS - baseline.AverageTriggeredDurationMS,
		AverageCallDurationMSDelta:      current.AverageCallDurationMS - baseline.AverageCallDurationMS,
		TriggerCountsDelta:              map[string]int{},
	}
	for trigger, count := range current.TriggerCounts {
		if change := count - baseline.TriggerCounts[trigger]; change != 0 {
			delta.TriggerCountsDelta[trigger] = change
		}
	}
	for trigger, count := range baseline.TriggerCounts {
		if _, exists := current.TriggerCounts[trigger]; !exists && count != 0 {
			delta.TriggerCountsDelta[trigger] = -count
		}
	}
	if len(delta.TriggerCountsDelta) == 0 {
		delta.TriggerCountsDelta = nil
	}
	return delta
}
