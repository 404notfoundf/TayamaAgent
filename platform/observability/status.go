package observability

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	DefaultStatusLimit         = 50
	MaxStatusLimit             = 500
	maxStatusReportBytes int64 = 64 << 10
)

var statusRunIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-(diagnose|gate|knowledge)-\d{2}$`)

type StatusReport struct {
	SchemaVersion     int                 `json:"schema_version"`
	GeneratedAt       string              `json:"generated_at"`
	Status            string              `json:"status"`
	Mode              string              `json:"mode"`
	Configuration     StatusConfiguration `json:"configuration"`
	Limit             int                 `json:"limit"`
	AvailableRunCount int                 `json:"available_run_count"`
	ExaminedRunCount  int                 `json:"examined_run_count"`
	Truncated         bool                `json:"truncated"`
	Summary           ExportStatusSummary `json:"summary"`
	Runs              []RunExportStatus   `json:"runs"`
}

type StatusConfiguration struct {
	Status     string `json:"status"`
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	Adapter    string `json:"adapter,omitempty"`
	Error      string `json:"error,omitempty"`
}

type ExportStatusSummary struct {
	OK            int `json:"ok"`
	Failed        int `json:"failed"`
	Missing       int `json:"missing"`
	NotConfigured int `json:"not_configured"`
	Invalid       int `json:"invalid"`
}

type RunExportStatus struct {
	RunID      string `json:"run_id"`
	Status     string `json:"status"`
	ExportedAt string `json:"exported_at,omitempty"`
	TraceID    string `json:"trace_id,omitempty"`
	SpanCount  int    `json:"span_count,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Status reports the current exporter configuration and a bounded view of
// recent run export results. It is read-only and never returns endpoint or
// request-header configuration.
func Status(repoRoot string, limit int) (StatusReport, error) {
	if limit < 1 || limit > MaxStatusLimit {
		return StatusReport{}, contracts.Errorf("--limit 必须在 1 到 %d 之间", MaxStatusLimit)
	}
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return StatusReport{}, err
	}
	configuration := currentStatusConfiguration()
	names, err := statusRunIDs(root)
	if err != nil {
		return StatusReport{}, err
	}
	report := StatusReport{
		SchemaVersion:     1,
		GeneratedAt:       contracts.NowISO(),
		Status:            "PASS",
		Mode:              "read_only",
		Configuration:     configuration,
		Limit:             limit,
		AvailableRunCount: len(names),
		Runs:              []RunExportStatus{},
	}
	if len(names) > limit {
		names = names[:limit]
		report.Truncated = true
	}
	report.ExaminedRunCount = len(names)
	runsRoot, err := contracts.OpenDirectoryRoot(filepath.Join(root, "runs"), false)
	if errors.Is(err, os.ErrNotExist) {
		report.Status = statusFromConfiguration(configuration)
		return report, nil
	}
	if err != nil {
		return StatusReport{}, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer runsRoot.Close()

	for _, runID := range names {
		run := inspectRunExport(runsRoot, runID, configuration)
		report.Runs = append(report.Runs, run)
		switch run.Status {
		case "ok":
			report.Summary.OK++
		case "failed":
			report.Summary.Failed++
		case "missing":
			report.Summary.Missing++
		case "not_configured":
			report.Summary.NotConfigured++
		case "invalid":
			report.Summary.Invalid++
		}
	}
	if configuration.Status == "invalid" || report.Summary.Failed > 0 || report.Summary.Invalid > 0 {
		report.Status = "PARTIAL"
	}
	return report, nil
}

func currentStatusConfiguration() StatusConfiguration {
	_, configured, err := traceExportConfigFromEnvironment()
	if !configured {
		return StatusConfiguration{Status: "disabled", Configured: false, Enabled: false}
	}
	if err != nil {
		return StatusConfiguration{
			Status: "invalid", Configured: true, Enabled: false,
			Error: statusError(err),
		}
	}
	return StatusConfiguration{
		Status: "enabled", Configured: true, Enabled: true, Adapter: traceExportAdapter,
	}
}

func statusFromConfiguration(configuration StatusConfiguration) string {
	if configuration.Status == "invalid" {
		return "PARTIAL"
	}
	return "PASS"
}

func statusRunIDs(root string) ([]string, error) {
	runsRoot, err := contracts.OpenDirectoryRoot(filepath.Join(root, "runs"), false)
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer runsRoot.Close()
	entries, err := fs.ReadDir(runsRoot.FS(), ".")
	if err != nil {
		return nil, contracts.Errorf("无法扫描运行目录：%v", err)
	}
	names := []string{}
	for _, entry := range entries {
		if entry.IsDir() && statusRunIDPattern.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	return names, nil
}

func inspectRunExport(runsRoot *os.Root, runID string, configuration StatusConfiguration) RunExportStatus {
	result := RunExportStatus{RunID: runID}
	relative := filepath.Join(runID, "evidence", "trace-export.json")
	data, truncated, err := contracts.ReadRegularFileAtRoot(runsRoot, relative, maxStatusReportBytes)
	if errors.Is(err, os.ErrNotExist) {
		if configuration.Status == "disabled" {
			result.Status = "not_configured"
		} else {
			result.Status = "missing"
		}
		return result
	}
	if err != nil || truncated {
		result.Status = "invalid"
		if truncated {
			result.Error = "导出报告超过 64 KiB 上限"
		} else {
			result.Error = statusError(err)
		}
		return result
	}
	report, err := contracts.DecodeStrictObject(data)
	if err != nil {
		result.Status = "invalid"
		result.Error = statusError(contracts.Errorf("导出报告 JSON 无效：%v", err))
		return result
	}
	if reports, err := validateExportReport(report); err != nil {
		result.Status = "invalid"
		result.Error = statusError(err)
		return result
	} else {
		result = reports
		result.RunID = runID
	}
	return result
}

func validateExportReport(report map[string]any) (RunExportStatus, error) {
	if contracts.String(report, "adapter") != traceExportAdapter {
		return RunExportStatus{}, contracts.Errorf("导出报告适配器无效")
	}
	status := contracts.String(report, "status")
	if status != "ok" && status != "failed" {
		return RunExportStatus{}, contracts.Errorf("导出报告状态无效")
	}
	exportedAt := contracts.String(report, "exported_at")
	if _, err := parseISOTime(exportedAt); err != nil {
		return RunExportStatus{}, contracts.Errorf("导出报告时间无效")
	}
	result := RunExportStatus{Status: status, ExportedAt: exportedAt}
	hasTraceID := false
	if traceID := contracts.String(report, "trace_id"); traceID != "" {
		if !validTraceID(traceID) {
			return RunExportStatus{}, contracts.Errorf("导出报告 Trace ID 无效")
		}
		result.TraceID = traceID
		hasTraceID = true
	}
	hasSpanCount := false
	if raw, exists := report["span_count"]; exists {
		value, ok := statusJSONInt(raw)
		if !ok || value <= 0 {
			return RunExportStatus{}, contracts.Errorf("导出报告 Span 数无效")
		}
		result.SpanCount = value
		hasSpanCount = true
	}
	hasHTTPStatus := false
	if raw, exists := report["http_status"]; exists {
		value, ok := statusJSONInt(raw)
		if !ok || value < 100 || value > 599 {
			return RunExportStatus{}, contracts.Errorf("导出报告 HTTP 状态无效")
		}
		result.HTTPStatus = value
		hasHTTPStatus = true
	}
	hasError := false
	if raw, exists := report["error"]; exists {
		text, ok := raw.(string)
		if !ok {
			return RunExportStatus{}, contracts.Errorf("导出报告错误字段无效")
		}
		if strings.TrimSpace(text) != "" {
			result.Error = "导出失败，详情保留在本次运行证据中"
			hasError = true
		}
	}
	if status == "ok" {
		if !hasTraceID || !hasSpanCount || result.SpanCount < 1 ||
			!hasHTTPStatus || result.HTTPStatus < 200 || result.HTTPStatus >= 300 ||
			hasError {
			return RunExportStatus{}, contracts.Errorf("成功的导出报告缺少必要字段")
		}
	} else if !hasError {
		return RunExportStatus{}, contracts.Errorf("失败的导出报告缺少错误说明")
	}
	return result, nil
}

func statusJSONInt(value any) (int, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := number.Int64()
	if err != nil || parsed < 0 || parsed > int64(^uint(0)>>1) {
		return 0, false
	}
	return int(parsed), true
}

func validTraceID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func statusError(err error) string {
	if err == nil {
		return ""
	}
	text := contracts.RedactText(strings.TrimSpace(err.Error()))
	runes := []rune(text)
	if len(runes) > 300 {
		text = string(runes[:300]) + "…"
	}
	return text
}
