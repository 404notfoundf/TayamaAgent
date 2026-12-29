package diagnose

import (
	"tayamaagent.local/platform/harness"
)

func diagnosisAdvisorPolicy(
	confidence string,
	conflicts []map[string]any,
) harness.AdvisorPolicy {
	triggers := []string{}
	if confidence == "likely" {
		triggers = append(triggers, "confidence_likely")
	}
	if len(conflicts) > 0 {
		triggers = append(triggers, "evidence_conflict")
	}
	return harness.AdvisorPolicy{
		Allowed:  []string{"diagnosing-bugs"},
		Triggers: triggers,
	}
}
