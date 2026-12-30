package evaluation

import "strings"

func unpackTrustedAdapterOutput(
	data []byte,
	grader bool,
) ([]byte, *CursorAdapterResult, *trustedRunnerEnvelope, string) {
	if looksLikeCodexStream(data) {
		envelope, problem := parseCodexStream(data, grader)
		if problem != "" {
			return nil, nil, nil, problem
		}
		response, problem := runnerPayloadResponse(envelope.Payload, envelope.Telemetry, grader)
		if problem != "" {
			return nil, nil, nil, problem
		}
		return response, nil, envelope, ""
	}
	if looksLikeCursorStream(data) {
		response, cursor, problem := unpackAdapterOutput(data)
		return response, cursor, nil, problem
	}
	if !looksLikeTrustedRunnerEnvelope(data) {
		return data, nil, nil, ""
	}
	envelope, problem := decodeTrustedRunnerEnvelope(data)
	if problem != "" {
		return nil, nil, nil, problem
	}
	response, problem := runnerPayloadResponse(envelope.Payload, envelope.Telemetry, grader)
	if strings.TrimSpace(problem) != "" {
		return nil, nil, nil, problem
	}
	return response, nil, &envelope, ""
}
