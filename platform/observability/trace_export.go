package observability

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	traceExportAdapter    = "otlp-http-json"
	traceExportTimeout    = 10 * time.Second
	maxExportPayloadBytes = 4 << 20
	maxExportResponseSize = 1 << 20
)

type traceExportConfig struct {
	endpoint string
	headers  http.Header
}

type exportSummary struct {
	traceID   string
	spanCount int
}

type exportHTTPError struct {
	status int
}

func (err *exportHTTPError) Error() string {
	return fmt.Sprintf("Trace 导出服务返回 HTTP %d", err.status)
}

// EnableTraceExport registers the optional, best-effort OTLP exporter used by
// the Agent and workflow binaries. It never changes a completed run's status.
func EnableTraceExport() func() {
	return agentruntime.AddRunFinishedHook(exportFinishedRun)
}

func exportFinishedRun(repoRoot, runID string) error {
	config, enabled, configErr := traceExportConfigFromEnvironment()
	if !enabled {
		return nil
	}
	record, err := agentruntime.OpenRun(repoRoot, runID)
	if err != nil {
		return nil
	}
	report := map[string]any{
		"adapter":     traceExportAdapter,
		"exported_at": contracts.NowISO(),
		"status":      "failed",
	}
	if configErr != nil {
		report["error"] = exportErrorText(configErr)
		writeExportReport(record, report)
		return nil
	}
	snapshot, err := record.Snapshot()
	if err != nil {
		report["error"] = exportErrorText(err)
		writeExportReport(record, report)
		return nil
	}
	report["result_sha256"] = snapshot.ResultSHA256
	trace, err := record.TraceRecords()
	if err != nil {
		report["error"] = exportErrorText(err)
		writeExportReport(record, report)
		return nil
	}
	request, summary, err := buildOTLPRequest(repoRoot, snapshot, trace)
	if err != nil {
		report["error"] = exportErrorText(err)
		writeExportReport(record, report)
		return nil
	}
	report["trace_id"] = summary.traceID
	report["span_count"] = summary.spanCount
	body, err := json.Marshal(request)
	if err != nil {
		report["error"] = "无法序列化 Trace 导出请求"
		writeExportReport(record, report)
		return nil
	}
	if len(body) > maxExportPayloadBytes {
		report["error"] = "Trace 导出请求超过 4 MiB 上限"
		writeExportReport(record, report)
		return nil
	}
	statusCode, err := sendOTLPRequest(config, body)
	if statusCode != 0 {
		report["http_status"] = statusCode
	}
	if err != nil {
		report["error"] = exportErrorText(err)
		writeExportReport(record, report)
		return nil
	}
	report["status"] = "ok"
	writeExportReport(record, report)
	return nil
}

func writeExportReport(record *agentruntime.Run, report map[string]any) {
	_ = record.WriteJSONFile("evidence/trace-export.json", report)
}

func exportErrorText(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	return contracts.RedactText(err.Error())
}

func traceExportConfigFromEnvironment() (traceExportConfig, bool, error) {
	endpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"))
	baseEndpoint := false
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
		baseEndpoint = endpoint != ""
	}
	if endpoint == "" {
		return traceExportConfig{}, false, nil
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return traceExportConfig{}, true, contracts.Errorf("OTLP Trace 导出地址必须是有效的 http 或 https 地址，且不能包含用户信息或片段")
	}
	if baseEndpoint {
		parsed.Path = strings.TrimRight(parsed.Path, "/") + "/v1/traces"
		parsed.RawPath = ""
	}
	headers, err := parseOTLPHeaders(firstNonEmpty(
		os.Getenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS"),
		os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"),
	))
	if err != nil {
		return traceExportConfig{}, true, err
	}
	return traceExportConfig{endpoint: parsed.String(), headers: headers}, true, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func parseOTLPHeaders(raw string) (http.Header, error) {
	headers := http.Header{}
	if strings.TrimSpace(raw) == "" {
		return headers, nil
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !ok || !validHeaderName(key) {
			return nil, contracts.Errorf("OTLP Trace 导出请求头格式无效")
		}
		decoded, err := url.PathUnescape(value)
		if err != nil || !validHeaderValue(decoded) {
			return nil, contracts.Errorf("OTLP Trace 导出请求头格式无效")
		}
		headers.Add(key, decoded)
	}
	return headers, nil
}

func validHeaderName(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') {
			continue
		}
		switch character {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func validHeaderValue(value string) bool {
	for _, character := range value {
		if character == '\r' || character == '\n' || character == 0x7f ||
			(character < 0x20 && character != '\t') {
			return false
		}
	}
	return true
}

func sendOTLPRequest(config traceExportConfig, body []byte) (int, error) {
	request, err := http.NewRequest(http.MethodPost, config.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, contracts.Errorf("无法创建 Trace 导出请求")
	}
	for key, values := range config.headers {
		for _, value := range values {
			request.Header.Add(key, value)
		}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "tayama-trace-export/"+contracts.ProtocolVersion)

	client := &http.Client{
		Timeout: traceExportTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxExportResponseSize+1))
	if err != nil {
		return response.StatusCode, contracts.Errorf("读取 OTLP Trace 导出响应失败")
	}
	if len(data) > maxExportResponseSize {
		return response.StatusCode, contracts.Errorf("OTLP Trace 导出响应超过 1 MiB 上限")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return response.StatusCode, &exportHTTPError{status: response.StatusCode}
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return response.StatusCode, nil
	}
	value, err := contracts.DecodeStrictObject(trimmed)
	if err != nil {
		return response.StatusCode, contracts.Errorf("OTLP Trace 导出响应不是有效 JSON 对象")
	}
	if partial, ok := contracts.Object(value["partialSuccess"]); ok && len(partial) > 0 {
		rejected, _ := contracts.Int(partial["rejectedSpans"])
		if rejected > 0 || strings.TrimSpace(contracts.String(partial, "errorMessage")) != "" {
			return response.StatusCode, contracts.Errorf("OTLP 服务报告部分 Trace 导出失败")
		}
	}
	return response.StatusCode, nil
}

type otlpTraceRequest struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpAttribute `json:"attributes"`
}

type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpScope struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type otlpSpan struct {
	TraceID           string          `json:"traceId"`
	SpanID            string          `json:"spanId"`
	ParentSpanID      string          `json:"parentSpanId,omitempty"`
	Name              string          `json:"name"`
	Kind              int             `json:"kind"`
	StartTimeUnixNano string          `json:"startTimeUnixNano"`
	EndTimeUnixNano   string          `json:"endTimeUnixNano"`
	Attributes        []otlpAttribute `json:"attributes,omitempty"`
	Status            otlpStatus      `json:"status"`
}

type otlpStatus struct {
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type otlpAttribute struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue string          `json:"stringValue,omitempty"`
	ArrayValue  *otlpArrayValue `json:"arrayValue,omitempty"`
}

type otlpArrayValue struct {
	Values []otlpAnyValue `json:"values"`
}

type traceLine struct {
	timestamp time.Time
	step      string
	status    string
	tool      string
	inputRef  string
	outputRef string
}

func buildOTLPRequest(repoRoot string, snapshot *agentruntime.RunSnapshot, records []map[string]any) (otlpTraceRequest, exportSummary, error) {
	input := snapshot.Input
	result := snapshot.Result
	runID := contracts.String(input, "run_id")
	agent := contracts.String(input, "agent")
	if runID == "" || agent == "" || contracts.String(result, "run_id") != runID {
		return otlpTraceRequest{}, exportSummary{}, contracts.Errorf("Trace 导出快照身份不完整")
	}
	start, err := parseISOTime(contracts.String(input, "started_at"))
	if err != nil {
		return otlpTraceRequest{}, exportSummary{}, contracts.Errorf("运行开始时间无效")
	}
	end, err := parseISOTime(contracts.String(result, "ended_at"))
	if err != nil {
		return otlpTraceRequest{}, exportSummary{}, contracts.Errorf("运行结束时间无效")
	}
	if end.Before(start) {
		return otlpTraceRequest{}, exportSummary{}, contracts.Errorf("运行结束时间早于开始时间")
	}
	traceLines, err := parseTraceLines(records, start, end)
	if err != nil {
		return otlpTraceRequest{}, exportSummary{}, err
	}
	traceID := digestText(repoRoot, runID)[:32]
	rootSpanID := digestText(traceID, "root")[:16]
	refs := evidenceReferences(result["evidence_refs"], traceLines)
	traceAttributes := buildTraceAttributes(input, result, refs)
	rootAttributes := append(append([]otlpAttribute(nil), traceAttributes...),
		stringAttribute("tayama.span.role", "run"))
	rootAttributes = appendString(rootAttributes, "langfuse.observation.type", "agent")
	rootAttributes = appendString(rootAttributes, "langfuse.observation.level", langfuseLevel(contracts.String(result, "status")))
	rootAttributes = appendString(rootAttributes, "langfuse.observation.metadata.status", contracts.String(result, "status"))
	spans := []otlpSpan{{
		TraceID:           traceID,
		SpanID:            rootSpanID,
		Name:              "tayama." + agent,
		Kind:              1,
		StartTimeUnixNano: unixNano(start),
		EndTimeUnixNano:   unixNano(end),
		Attributes:        rootAttributes,
		Status: otlpStatus{
			Code:    otlpStatusCode(contracts.String(result, "status")),
			Message: safeExportString(contracts.String(result, "status")),
		},
	}}
	for index, line := range traceLines {
		lineEnd := end
		if index+1 < len(traceLines) && traceLines[index+1].timestamp.After(line.timestamp) {
			lineEnd = traceLines[index+1].timestamp
		}
		if lineEnd.Before(line.timestamp) {
			lineEnd = line.timestamp
		}
		attributes := append([]otlpAttribute(nil), traceAttributes...)
		attributes = appendString(attributes, "tayama.step", line.step)
		attributes = appendString(attributes, "tayama.status", line.status)
		attributes = appendString(attributes, "tayama.tool", line.tool)
		attributes = appendString(attributes, "tayama.input.ref", line.inputRef)
		attributes = appendString(attributes, "tayama.output.ref", line.outputRef)
		observationType := "span"
		if line.tool != "" {
			observationType = "tool"
		}
		attributes = appendString(attributes, "langfuse.observation.type", observationType)
		attributes = appendString(attributes, "langfuse.observation.level", langfuseLevel(line.status))
		attributes = appendString(attributes, "langfuse.observation.metadata.step", line.step)
		attributes = appendString(attributes, "langfuse.observation.metadata.status", line.status)
		attributes = appendString(attributes, "langfuse.observation.metadata.tool", line.tool)
		attributes = appendString(attributes, "langfuse.observation.metadata.input_ref", line.inputRef)
		attributes = appendString(attributes, "langfuse.observation.metadata.output_ref", line.outputRef)
		spans = append(spans, otlpSpan{
			TraceID:           traceID,
			SpanID:            digestText(traceID, strconv.Itoa(index), line.step, line.status)[:16],
			ParentSpanID:      rootSpanID,
			Name:              line.step,
			Kind:              1,
			StartTimeUnixNano: unixNano(line.timestamp),
			EndTimeUnixNano:   unixNano(lineEnd),
			Attributes:        attributes,
			Status: otlpStatus{
				Code:    otlpStatusCode(line.status),
				Message: line.status,
			},
		})
	}
	runtimeMetadata, _ := contracts.Object(input["runtime"])
	agentVersion := contracts.String(runtimeMetadata, "agent_version")
	serviceAttributes := []otlpAttribute{}
	serviceAttributes = appendString(serviceAttributes, "service.name", "tayama-"+agent)
	serviceAttributes = appendString(serviceAttributes, "service.version", agentVersion)
	serviceAttributes = appendString(serviceAttributes, "tayama.agent", agent)
	serviceAttributes = appendString(serviceAttributes, "tayama.protocol.version", contracts.ProtocolVersion)
	request := otlpTraceRequest{ResourceSpans: []otlpResourceSpans{{
		Resource: otlpResource{Attributes: serviceAttributes},
		ScopeSpans: []otlpScopeSpans{{
			Scope: otlpScope{Name: "tayama/runtime", Version: contracts.ProtocolVersion},
			Spans: spans,
		}},
	}}}
	return request, exportSummary{traceID: traceID, spanCount: len(spans)}, nil
}

func parseTraceLines(records []map[string]any, runStart, runEnd time.Time) ([]traceLine, error) {
	lines := make([]traceLine, 0, len(records))
	for index, record := range records {
		timestamp, err := parseISOTime(contracts.String(record, "ts"))
		if err != nil {
			return nil, contracts.Errorf("Trace 第 %d 行时间无效", index+1)
		}
		if timestamp.Before(runStart) {
			timestamp = runStart
		}
		if timestamp.After(runEnd) {
			timestamp = runEnd
		}
		step := contracts.String(record, "step")
		status := contracts.String(record, "status")
		if step == "" || status == "" {
			return nil, contracts.Errorf("Trace 第 %d 行缺少步骤或状态", index+1)
		}
		lines = append(lines, traceLine{
			timestamp: timestamp,
			step:      safeExportString(step),
			status:    safeExportString(status),
			tool:      safeExportString(contracts.String(record, "tool")),
			inputRef:  safeExportReference(contracts.String(record, "input_ref")),
			outputRef: safeExportReference(contracts.String(record, "output_ref")),
		})
	}
	return lines, nil
}

func buildTraceAttributes(input, result map[string]any, refs []string) []otlpAttribute {
	attributes := []otlpAttribute{}
	agent := contracts.String(input, "agent")
	status := contracts.String(result, "status")
	workflowID := contracts.String(input, "workflow_id")
	triggerBy := contracts.String(input, "trigger_by")
	attributes = appendString(attributes, "tayama.run.id", contracts.String(input, "run_id"))
	attributes = appendString(attributes, "tayama.agent", agent)
	attributes = appendString(attributes, "tayama.status", status)
	attributes = appendString(attributes, "tayama.application", contracts.String(input, "application"))
	attributes = appendString(attributes, "tayama.requirement.id", contracts.String(input, "requirement_id"))
	attributes = appendString(attributes, "tayama.branch", contracts.String(input, "branch"))
	attributes = appendString(attributes, "tayama.baseline", contracts.String(input, "baseline"))
	attributes = appendString(attributes, "tayama.trigger.kind", contracts.String(input, "trigger"))
	attributes = appendString(attributes, "tayama.trigger.by", triggerBy)
	attributes = appendString(attributes, "tayama.workflow.id", workflowID)
	attributes = appendString(attributes, "tayama.protocol.version", contracts.String(input, "protocol_version"))
	runtimeMetadata, _ := contracts.Object(input["runtime"])
	attributes = appendString(attributes, "tayama.runtime.agent.version", contracts.String(runtimeMetadata, "agent_version"))
	attributes = appendString(attributes, "tayama.runtime.rules.version", contracts.String(runtimeMetadata, "rules_version"))
	attributes = appendString(attributes, "tayama.runtime.skill.hash", contracts.String(runtimeMetadata, "skill_hash"))
	modelMetadata, _ := contracts.Object(result["model"])
	attributes = appendString(attributes, "tayama.model.provider", contracts.String(modelMetadata, "provider"))
	attributes = appendString(attributes, "tayama.model.name", contracts.String(modelMetadata, "name"))
	attributes = appendString(attributes, "tayama.model.version", contracts.String(modelMetadata, "version"))

	traceName := "tayama"
	if agent != "" {
		traceName += "." + agent
	}
	attributes = appendString(attributes, "langfuse.trace.name", traceName)
	attributes = appendString(attributes, "langfuse.user.id", triggerBy)
	attributes = appendString(attributes, "langfuse.session.id", workflowID)
	for _, key := range []string{
		"run.id", "agent", "status", "application", "requirement.id", "branch",
		"baseline", "trigger.kind", "workflow.id", "runtime.agent.version",
		"runtime.rules.version", "runtime.skill.hash", "model.provider", "model.name", "model.version",
	} {
		if value := attributeString(attributes, "tayama."+key); value != "" {
			attributes = appendString(attributes, "langfuse.trace.metadata."+strings.ReplaceAll(key, ".", "_"), value)
		}
	}
	tags := uniqueNonEmpty(safeExportString(agent), safeExportString(status))
	if len(tags) > 0 {
		attributes = append(attributes, otlpAttribute{
			Key:   "langfuse.trace.tags",
			Value: otlpAnyValue{ArrayValue: stringArrayValue(tags)},
		})
	}
	if len(refs) > 0 {
		attributes = append(attributes, otlpAttribute{
			Key:   "tayama.evidence.refs",
			Value: otlpAnyValue{ArrayValue: stringArrayValue(refs)},
		})
		encoded, _ := json.Marshal(refs)
		attributes = appendString(attributes, "langfuse.trace.metadata.evidence_refs", string(encoded))
	}
	return attributes
}

func evidenceReferences(value any, lines []traceLine) []string {
	refs := make([]string, 0)
	for _, ref := range contracts.StringSlice(value) {
		refs = append(refs, safeExportReference(ref))
	}
	for _, line := range lines {
		refs = append(refs, line.inputRef, line.outputRef)
	}
	return uniqueNonEmpty(refs...)
}

func safeExportReference(raw string) string {
	reference := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if reference == "" || len(reference) > 512 || strings.Contains(reference, "://") ||
		strings.HasPrefix(reference, "/") || (len(reference) >= 2 && reference[1] == ':') ||
		reference == ".." || strings.HasPrefix(reference, "../") || strings.Contains(reference, "/../") {
		return ""
	}
	return safeExportString(reference)
}

func safeExportString(value string) string {
	return contracts.RedactText(strings.TrimSpace(value))
}

func uniqueNonEmpty(values ...string) []string {
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func appendString(attributes []otlpAttribute, key, value string) []otlpAttribute {
	value = safeExportString(value)
	if value == "" {
		return attributes
	}
	return append(attributes, stringAttribute(key, value))
}

func stringAttribute(key, value string) otlpAttribute {
	return otlpAttribute{Key: key, Value: otlpAnyValue{StringValue: value}}
}

func stringArrayValue(values []string) *otlpArrayValue {
	result := &otlpArrayValue{Values: make([]otlpAnyValue, 0, len(values))}
	for _, value := range values {
		value = safeExportString(value)
		if value != "" {
			result.Values = append(result.Values, otlpAnyValue{StringValue: value})
		}
	}
	return result
}

func attributeString(attributes []otlpAttribute, key string) string {
	for _, attribute := range attributes {
		if attribute.Key == key {
			return attribute.Value.StringValue
		}
	}
	return ""
}

func parseISOTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
}

func unixNano(value time.Time) string {
	return strconv.FormatInt(value.UnixNano(), 10)
}

func digestText(parts ...string) string {
	digest := sha256.New()
	for _, part := range parts {
		_, _ = digest.Write([]byte(part))
		_, _ = digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func otlpStatusCode(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "pass", "skipped":
		return 1
	case "blocked", "not_run", "partial", "needs_human", "failed", "failure", "error":
		return 2
	default:
		return 0
	}
}

func langfuseLevel(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "blocked", "failed", "failure", "error":
		return "ERROR"
	case "not_run", "partial", "needs_human":
		return "WARNING"
	default:
		return "DEFAULT"
	}
}
