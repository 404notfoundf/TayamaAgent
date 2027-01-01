package evaluation

import "strings"

func unpackTrustedAdapterOutput(data []byte, grader bool) ([]byte, *trustedRunnerEnvelope, string) {
	var envelope *trustedRunnerEnvelope
	if looksLikeClaudeStream(data) {
		parsed, problem := parseClaudeStream(data, grader)
		if problem != "" {
			return nil, nil, problem
		}
		envelope = parsed
	} else if looksLikeCodexStream(data) {
		parsed, problem := parseCodexStream(data, grader)
		if problem != "" {
			return nil, nil, problem
		}
		envelope = parsed
	} else if looksLikeTrustedRunnerEnvelope(data) {
		parsed, problem := decodeTrustedRunnerEnvelope(data)
		if problem != "" {
			return nil, nil, problem
		}
		envelope = &parsed
	} else {
		return data, nil, ""
	}
	response, problem := runnerPayloadResponse(envelope.Payload, envelope.Telemetry, grader)
	if strings.TrimSpace(problem) != "" {
		return nil, nil, problem
	}
	return response, envelope, ""
}
