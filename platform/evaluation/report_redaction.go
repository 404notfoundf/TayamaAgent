package evaluation

import (
	"encoding/json"

	"tayamaagent.local/platform/contracts"
)

// MarshalBacktestReport returns the redacted representation used for report
// files, history records and command output.
func MarshalBacktestReport(report BacktestReport) ([]byte, error) {
	return contracts.MarshalRedactedJSON(report)
}

func redactBacktestReport(report BacktestReport) (BacktestReport, error) {
	body, err := MarshalBacktestReport(report)
	if err != nil {
		return BacktestReport{}, err
	}
	var safe BacktestReport
	if err := json.Unmarshal(body, &safe); err != nil {
		return BacktestReport{}, err
	}
	return safe, nil
}
