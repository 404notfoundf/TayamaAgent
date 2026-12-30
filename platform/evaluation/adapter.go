package evaluation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	AdapterOutcomePass    = "PASS"
	AdapterOutcomePartial = "PARTIAL"
	AdapterOutcomeNotRun  = "NOT_RUN"
	CursorTelemetrySource = "cursor-cli-stream-json"
	RunnerResponseSource  = "runner-response"
	maxAdapterLogBytes    = 1 << 20
	maxAdapterResultBytes = 4 << 20
)

type AdapterModel struct {
	Provider   string         `json:"provider"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	Parameters map[string]any `json:"parameters"`
}

type AdapterCost struct {
	Amount   float64       `json:"amount"`
	Currency string        `json:"currency"`
	Known    bool          `json:"known"`
	Source   string        `json:"source,omitempty"`
	Usage    *AdapterUsage `json:"usage,omitempty"`
}

// CostKnown treats legacy runner costs without a telemetry source as known.
func (cost AdapterCost) CostKnown() bool {
	return cost.Source == "" || cost.Known
}

type AdapterUsage struct {
	InputTokens      int64    `json:"input_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	CacheWriteTokens int64    `json:"cache_write_tokens"`
	ReasoningTokens  int64    `json:"reasoning_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	SessionID        string   `json:"session_id,omitempty"`
	RequestID        string   `json:"request_id,omitempty"`
	ToolCalls        int      `json:"tool_calls"`
	ToolNames        []string `json:"tool_names,omitempty"`
}

type AdapterResponse struct {
	Conclusion   map[string]any `json:"conclusion"`
	EvidenceRefs []string       `json:"evidence_refs"`
	Model        AdapterModel   `json:"model"`
	Cost         AdapterCost    `json:"cost"`
}

type AdapterRequest struct {
	Agent          string
	CaseName       string
	Runner         string
	Args           []string
	RequestedModel string
	RepoDir        string
	RunDir         string
	EvidenceDir    string
	OutputRunDir   string
	SkillFile      string
	Prompt         string
	TimeoutSeconds float64
	Isolated       bool
	TrustedSkills  []string
	// TrustedSkillSources binds a Skill name to the exact SKILL.md path whose
	// content was already verified and digested by the caller.
	TrustedSkillSources map[string]string
	// RequireTrustedTelemetry rejects self-reported runner JSON and accepts only
	// the platform Runner protocol or a recognized trusted CLI dialect.
	RequireTrustedTelemetry bool
}

type AdapterExecution struct {
	Outcome    string
	Reason     string
	Response   AdapterResponse
	DurationMS int64
}

type adapterProcessExecution struct {
	Outcome    string
	Reason     string
	Data       []byte
	LogError   string
	DurationMS int64
}

type adapterWorkspace struct {
	root        *os.Root
	rootPath    string
	evidenceDir string
	artifactRel string
	promptRel   string
	outputRel   string
	logRel      string
}

func adapterValueEnvironment(name, value string) string {
	return name + "=" + value
}

func adapterEnvironment(includeCursor, includeCodex bool, values map[string]string) []string {
	allowed := map[string]bool{
		"PATH": true, "PATHEXT": true, "SYSTEMROOT": true, "WINDIR": true,
		"COMSPEC": true, "SYSTEMDRIVE": true, "PROGRAMFILES": true,
		"PROGRAMFILES(X86)": true, "LOCALAPPDATA": true, "APPDATA": true,
		"HOME": true, "USERPROFILE": true, "TMP": true, "TEMP": true,
		"TMPDIR": true, "XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true,
		"XDG_DATA_HOME": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
		"NO_COLOR": true, "TERM": true,
		"TAYAMA_AGENT_MODEL": true, "TAYAMA_ADVISOR_MODEL": true,
		"TAYAMA_SKILL_HOME": true,
	}
	if includeCursor {
		allowed["CURSOR_AGENT_BIN"] = true
		allowed["CURSOR_HOME"] = true
		allowed["CURSOR_API_KEY"] = true
	}
	if includeCodex {
		allowed["CODEX_AGENT_BIN"] = true
	}
	result := make([]string, 0, len(allowed)+7)
	seen := map[string]bool{}
	for _, item := range os.Environ() {
		name, value, found := strings.Cut(item, "=")
		canonical := strings.ToUpper(name)
		if found && value != "" && (allowed[canonical] ||
			strings.HasPrefix(canonical, "TAYAMA_RUNNER_")) && !seen[canonical] {
			result = append(result, item)
			seen[canonical] = true
		}
	}
	names := []string{
		"AGENT", "CASE", "REPO", "EVIDENCE", "PROMPT", "OUTPUT", "SKILL",
	}
	for _, name := range names {
		if strings.TrimSpace(values[name]) == "" {
			continue
		}
		result = append(result, adapterValueEnvironment("TAYAMA_ADAPTER_"+name, values[name]))
	}
	return result
}

func adapterRequestUsesCursorRunner(request AdapterRequest) bool {
	if adapterRequestRunnerFamily(request) == "cursor" {
		return true
	}
	return adapterRunnerMatchesBinary(
		request.Runner, strings.TrimSpace(os.Getenv("CURSOR_AGENT_BIN")),
	)
}

func adapterRequestUsesCodexRunner(request AdapterRequest) bool {
	if adapterRequestRunnerFamily(request) == "codex" {
		return true
	}
	return adapterRunnerMatchesBinary(
		request.Runner, strings.TrimSpace(os.Getenv("CODEX_AGENT_BIN")),
	)
}

func adapterRunnerMatchesBinary(runner, configured string) bool {
	runner = strings.TrimSpace(runner)
	configured = strings.TrimSpace(configured)
	if runner == "" || configured == "" {
		return false
	}
	if filepath.IsAbs(runner) {
		runnerAbs, _ := filepath.Abs(runner)
		configuredAbs, _ := filepath.Abs(configured)
		return strings.EqualFold(filepath.Clean(runnerAbs), filepath.Clean(configuredAbs))
	}
	return strings.EqualFold(filepath.Base(runner), filepath.Base(configured))
}

func adapterRequestRunnerFamily(request AdapterRequest) string {
	runner := strings.TrimSpace(request.Runner)
	if runner == "" {
		return ""
	}
	names := []string{strings.ToLower(filepath.Base(runner))}
	if adapterRunnerInterpreter(names[0]) {
		for _, argument := range request.Args {
			argument = strings.TrimSpace(argument)
			if adapterScriptName(argument) {
				names = append(names, strings.ToLower(filepath.Base(argument)))
			}
		}
	}
	for _, name := range names {
		switch {
		case strings.Contains(name, "cursor") || name == "agent":
			return "cursor"
		case strings.Contains(name, "codex"):
			return "codex"
		}
	}
	return ""
}

func adapterRunnerInterpreter(name string) bool {
	name = strings.TrimSuffix(strings.ToLower(filepath.Base(name)), ".exe")
	switch name {
	case "sh", "bash", "dash", "zsh", "pwsh", "powershell",
		"python", "python3", "node", "deno", "bun":
		return true
	default:
		return false
	}
}

func writeAdapterLog(root *os.Root, path string, stdout, stderr []byte) error {
	body := "stdout:\n" + contracts.RedactText(string(stdout)) + "\nstderr:\n" + contracts.RedactText(string(stderr)) + "\n"
	return contracts.WriteFileAtRoot(root, path, []byte(body), 0o644)
}

func decodeAdapterResponse(data []byte) (AdapterResponse, string) {
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	var response AdapterResponse
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return response, "适配器输出不是有效 JSON 对象"
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil {
		return response, "适配器结论不符合字段契约"
	}
	missing := []string{}
	for _, key := range []string{"conclusion", "evidence_refs", "model", "cost"} {
		value, exists := raw[key]
		if !exists || string(value) == "null" {
			missing = append(missing, key)
		}
	}
	if len(response.Conclusion) == 0 {
		missing = append(missing, "conclusion")
	}
	if len(response.EvidenceRefs) == 0 {
		missing = append(missing, "evidence_refs")
	}
	if response.Model.Provider == "" {
		missing = append(missing, "model.provider")
	}
	if response.Model.Name == "" {
		missing = append(missing, "model.name")
	}
	if response.Model.Version == "" {
		missing = append(missing, "model.version")
	}
	if response.Model.Parameters == nil {
		missing = append(missing, "model.parameters")
	}
	if response.Cost.Currency == "" {
		missing = append(missing, "cost.currency")
	}
	if cost, exists := raw["cost"]; exists {
		costFields := map[string]json.RawMessage{}
		if json.Unmarshal(cost, &costFields) == nil {
			if _, exists := costFields["amount"]; !exists {
				missing = append(missing, "cost.amount")
			}
		}
	}
	if response.Cost.Amount < 0 {
		missing = append(missing, "cost.amount")
	}
	if len(missing) > 0 {
		return response, "适配器缺少字段：" + strings.Join(missing, "、")
	}
	normalizeUntrustedRunnerTelemetry(&response.Model, &response.Cost)
	return response, ""
}

func decodeGraderResponse(data []byte) (GraderResponse, string) {
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	var response GraderResponse
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return response, "评分器输出不是有效 JSON 对象"
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil {
		return response, "评分器输出不符合字段契约"
	}
	missing := []string{}
	for _, key := range []string{"criteria", "evidence_refs", "model", "cost"} {
		value, exists := raw[key]
		if !exists || string(value) == "null" {
			missing = append(missing, key)
		}
	}
	if len(response.Criteria) == 0 {
		missing = append(missing, "criteria")
	}
	for index, item := range response.Criteria {
		if strings.TrimSpace(item.ID) == "" {
			missing = append(missing, "criteria["+strconv.Itoa(index)+"].id")
		}
		if !ValidBacktestScore(item.Score) {
			missing = append(missing, "criteria["+strconv.Itoa(index)+"].score")
		}
		if strings.TrimSpace(item.Reason) == "" {
			missing = append(missing, "criteria["+strconv.Itoa(index)+"].reason")
		}
	}
	if len(response.EvidenceRefs) == 0 {
		missing = append(missing, "evidence_refs")
	}
	if response.Model.Provider == "" {
		missing = append(missing, "model.provider")
	}
	if response.Model.Name == "" {
		missing = append(missing, "model.name")
	}
	if response.Model.Version == "" {
		missing = append(missing, "model.version")
	}
	if response.Model.Parameters == nil {
		missing = append(missing, "model.parameters")
	}
	if response.Cost.Currency == "" {
		missing = append(missing, "cost.currency")
	}
	if cost, exists := raw["cost"]; exists {
		costFields := map[string]json.RawMessage{}
		if json.Unmarshal(cost, &costFields) == nil {
			if _, exists := costFields["amount"]; !exists {
				missing = append(missing, "cost.amount")
			}
		}
	}
	if response.Cost.Amount < 0 {
		missing = append(missing, "cost.amount")
	}
	if len(missing) > 0 {
		return response, "评分器缺少字段：" + strings.Join(missing, "、")
	}
	normalizeUntrustedRunnerTelemetry(&response.Model, &response.Cost)
	return response, ""
}

func normalizeUntrustedRunnerTelemetry(model *AdapterModel, cost *AdapterCost) {
	for key := range model.Parameters {
		if normalizeCursorName(key) == normalizeCursorName("telemetry_source") {
			delete(model.Parameters, key)
		}
	}
	cost.Currency = strings.ToUpper(strings.TrimSpace(cost.Currency))
	cost.Known = false
	cost.Source = RunnerResponseSource
	cost.Usage = nil
}

func trustedAdapterTelemetryProblem(model AdapterModel, cost AdapterCost) string {
	source := strings.TrimSpace(cost.Source)
	if source != CursorTelemetrySource && source != TrustedRunnerTelemetrySource {
		return "缺少受信 Runner 遥测"
	}
	if strings.TrimSpace(contracts.String(model.Parameters, "telemetry_source")) != source {
		return "Runner 遥测来源与标准化响应不一致"
	}
	if cost.Usage == nil {
		return "Runner 遥测缺少 Token 用量"
	}
	if strings.TrimSpace(model.Provider) == "" ||
		strings.TrimSpace(model.Name) == "" ||
		strings.TrimSpace(model.Version) == "" {
		return "Runner 遥测缺少实际模型身份"
	}
	if source == CursorTelemetrySource &&
		(cost.Known || cost.Amount != 0 || !strings.EqualFold(cost.Currency, "USD")) {
		return "Cursor stream-json 遥测的成本元数据无效"
	}
	if source == TrustedRunnerTelemetrySource {
		if !strings.EqualFold(cost.Currency, "USD") && cost.Known {
			return "通用 Runner 的已知成本币种无效"
		}
		if !cost.Known && cost.Amount != 0 {
			return "通用 Runner 的未知成本不能带金额"
		}
	}
	if strings.TrimSpace(cost.Usage.SessionID) == "" ||
		strings.TrimSpace(cost.Usage.RequestID) == "" {
		return "Runner 遥测缺少会话或请求身份"
	}
	if err := ValidateRunnerUsage(CursorUsage{
		InputTokens:      cost.Usage.InputTokens,
		OutputTokens:     cost.Usage.OutputTokens,
		CacheReadTokens:  cost.Usage.CacheReadTokens,
		CacheWriteTokens: cost.Usage.CacheWriteTokens,
		ReasoningTokens:  cost.Usage.ReasoningTokens,
		TotalTokens:      cost.Usage.TotalTokens,
	}); err != nil {
		return "Runner Token 遥测无效：" + err.Error()
	}
	if cost.Usage.TotalTokens <= 0 ||
		cost.Usage.InputTokens+cost.Usage.OutputTokens <= 0 {
		return "Runner Token 用量必须大于 0"
	}
	return ""
}

func RunnerName(runner string) string {
	if runner == "" {
		return ""
	}
	if absolute, err := filepath.Abs(runner); err == nil && filepath.IsAbs(runner) {
		return filepath.Base(absolute)
	}
	return filepath.Base(runner)
}

func openAdapterWorkspace(request AdapterRequest, directory, outputName string) (*adapterWorkspace, error) {
	if strings.TrimSpace(request.EvidenceDir) == "" {
		return nil, contracts.Errorf("适配器证据目录为空")
	}
	rootPath := request.RunDir
	artifactEvidenceRel := ""
	if strings.TrimSpace(request.OutputRunDir) != "" {
		rootPath = request.OutputRunDir
		artifactEvidenceRel = "evidence"
	}
	if strings.TrimSpace(rootPath) == "" {
		rootPath = filepath.Dir(filepath.Clean(request.EvidenceDir))
	}
	rootPath, err := filepath.Abs(rootPath)
	if err != nil {
		return nil, contracts.Errorf("适配器运行目录无效：%v", err)
	}
	root, err := contracts.OpenDirectoryRoot(rootPath, false)
	if err != nil {
		return nil, contracts.Errorf("无法打开适配器运行目录：%v", err)
	}
	evidenceAbs, err := filepath.Abs(request.EvidenceDir)
	if err != nil {
		_ = root.Close()
		return nil, contracts.Errorf("适配器证据目录无效：%v", err)
	}
	if artifactEvidenceRel == "" {
		evidenceRel, err := filepath.Rel(rootPath, evidenceAbs)
		if err != nil || !relativeWithin(evidenceRel) {
			_ = root.Close()
			return nil, contracts.Errorf("适配器证据目录越出运行目录：%s", evidenceAbs)
		}
		artifactEvidenceRel = evidenceRel
	}
	artifactRel := filepath.Join(artifactEvidenceRel, directory)
	if err := contracts.MkdirAllAtRoot(root, artifactRel, 0o755); err != nil {
		_ = root.Close()
		return nil, contracts.Errorf("无法创建适配器证据目录：%v", err)
	}
	return &adapterWorkspace{
		root: root, rootPath: rootPath,
		evidenceDir: evidenceAbs,
		artifactRel: artifactRel,
		promptRel:   filepath.Join(artifactRel, "prompt.md"),
		outputRel:   filepath.Join(artifactRel, outputName),
		logRel:      filepath.Join(artifactRel, "runner.log"),
	}, nil
}

func relativeWithin(relative string) bool {
	return relative == "." ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func (workspace *adapterWorkspace) close() {
	if workspace != nil && workspace.root != nil {
		_ = workspace.root.Close()
	}
}

func (workspace *adapterWorkspace) path(relative string) string {
	return filepath.Join(workspace.rootPath, relative)
}

func runAdapterProcess(request AdapterRequest, workspace *adapterWorkspace) adapterProcessExecution {
	started := time.Now()
	if err := contracts.WriteFileAtRoot(
		workspace.root, workspace.promptRel, []byte(contracts.RedactText(request.Prompt)), 0o644,
	); err != nil {
		return adapterProcessExecution{Outcome: AdapterOutcomeNotRun, Reason: "无法保存适配器提示词：" + err.Error()}
	}
	if err := contracts.RemoveFileAtRoot(workspace.root, workspace.outputRel); err != nil {
		return adapterProcessExecution{Outcome: AdapterOutcomeNotRun, Reason: "无法清理旧适配器结果：" + err.Error()}
	}
	if request.Isolated {
		return runIsolatedAdapterProcess(request, workspace)
	}
	if strings.TrimSpace(request.Runner) == "" {
		return adapterProcessExecution{Outcome: AdapterOutcomeNotRun, Reason: "未配置真实 Agent 执行器"}
	}
	if request.TimeoutSeconds <= 0 {
		return adapterProcessExecution{Outcome: AdapterOutcomeNotRun, Reason: "适配器超时时间必须大于 0"}
	}
	executable, err := exec.LookPath(request.Runner)
	if err != nil {
		return adapterProcessExecution{Outcome: AdapterOutcomeNotRun, Reason: "找不到 Agent 执行器：" + request.Runner}
	}
	ctx, cancel := context.WithTimeout(
		context.Background(), time.Duration(request.TimeoutSeconds*float64(time.Second)),
	)
	defer cancel()
	process := agentruntime.CommandContext(ctx, executable, request.Args...)
	process.Dir = request.RepoDir
	process.Stdin = strings.NewReader(request.Prompt)
	process.Env = adapterEnvironment(
		adapterRequestUsesCursorRunner(request),
		adapterRequestUsesCodexRunner(request),
		map[string]string{
			"AGENT": request.Agent, "CASE": request.CaseName, "REPO": request.RepoDir,
			"EVIDENCE": workspace.evidenceDir, "PROMPT": workspace.path(workspace.promptRel),
			"OUTPUT": workspace.path(workspace.outputRel),
			"SKILL":  request.SkillFile,
		},
	)
	process.Env = setAdapterEnvironment(
		process.Env, "TAYAMA_ADAPTER_PROTOCOL", TrustedRunnerProtocol,
	)
	if name, model := adapterRequestedModelSetting(request); model != "" {
		process.Env = setAdapterEnvironment(process.Env, name, model)
	}
	if request.RequireTrustedTelemetry {
		process.Env = setAdapterEnvironment(process.Env, "TAYAMA_ADAPTER_OUTPUT", "")
	}
	stdout := agentruntime.NewTailBuffer(maxAdapterLogBytes)
	stderr := agentruntime.NewTailBuffer(maxAdapterLogBytes)
	var trustedStream *agentruntime.PrefixBuffer
	if request.RequireTrustedTelemetry {
		trustedStream = agentruntime.NewPrefixBuffer(MaxCursorStreamBytes)
		process.Stdout = trustedStream
	} else {
		process.Stdout = stdout
	}
	process.Stderr = stderr
	if err := process.Start(); err != nil {
		reason := "无法启动 Agent 执行器：" + err.Error()
		stdoutLog := []byte(stdout.String())
		if trustedStream != nil {
			stdoutLog = nil
		}
		if logErr := writeAdapterLog(workspace.root, workspace.logRel, stdoutLog, []byte(err.Error())); logErr != nil {
			reason += "；无法保存适配器运行日志：" + logErr.Error()
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: reason, DurationMS: time.Since(started).Milliseconds(),
		}
	}
	waitErr := process.Wait()
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	stdoutLog := []byte(stdout.String())
	if trustedStream != nil {
		stdoutLog = nil
	}
	logErr := writeAdapterLog(workspace.root, workspace.logRel, stdoutLog, []byte(stderr.String()))
	logError := ""
	if logErr != nil {
		logError = "无法保存适配器运行日志：" + logErr.Error()
	}
	duration := time.Since(started).Milliseconds()
	if timedOut {
		reason := "Agent 执行器超时"
		if logError != "" {
			reason += "；" + logError
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: reason, DurationMS: duration,
		}
	}
	if waitErr != nil {
		reason := "Agent 执行器失败"
		var exitError *exec.ExitError
		if errors.As(waitErr, &exitError) {
			reason += "，退出码 " + strconv.Itoa(exitError.ExitCode())
		} else {
			reason += "：" + waitErr.Error()
		}
		if logError != "" {
			reason += "；" + logError
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: reason, DurationMS: duration,
		}
	}
	if trustedStream != nil {
		if trustedStream.Truncated() || len(trustedStream.Bytes()) > MaxCursorStreamBytes {
			reason := "可信适配器标准输出超过大小上限"
			if logError != "" {
				reason += "；" + logError
			}
			return adapterProcessExecution{
				Outcome: AdapterOutcomePartial, Reason: reason, DurationMS: duration,
			}
		}
		data := trustedStream.Bytes()
		if len(bytes.TrimSpace(data)) == 0 {
			reason := "可信适配器标准输出为空"
			if logError != "" {
				reason += "；" + logError
			}
			return adapterProcessExecution{
				Outcome: AdapterOutcomePartial, Reason: reason, DurationMS: duration,
			}
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomePass, Data: data, LogError: logError, DurationMS: duration,
		}
	}
	data, oversized, readErr := readBoundedAdapterResult(workspace, maxAdapterResultBytes)
	if readErr != nil {
		if stdout.Truncated() {
			reason := "适配器标准输出超过大小上限且没有可读结果文件"
			if logError != "" {
				reason += "；" + logError
			}
			return adapterProcessExecution{
				Outcome: AdapterOutcomePartial, Reason: reason, DurationMS: duration,
			}
		}
		data = bytes.TrimSpace([]byte(stdout.String()))
	}
	if oversized {
		reason := "适配器结果文件超过大小上限"
		if logError != "" {
			reason += "；" + logError
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomePartial, Reason: reason, DurationMS: duration,
		}
	}
	return adapterProcessExecution{
		Outcome: AdapterOutcomePass, Data: data, LogError: logError, DurationMS: duration,
	}
}

func readBoundedAdapterResult(workspace *adapterWorkspace, limit int) ([]byte, bool, error) {
	return contracts.ReadRegularFileAtRoot(workspace.root, workspace.outputRel, int64(limit))
}

func persistAdapterResponse(workspace *adapterWorkspace, response any) error {
	body, err := contracts.MarshalRedactedJSON(response)
	if err != nil {
		return err
	}
	return contracts.WriteFileAtRoot(workspace.root, workspace.outputRel, body, 0o644)
}

func RunAgentAdapter(request AdapterRequest) AdapterExecution {
	return runAgentAdapterAt(request, "adapter")
}

func runAgentAdapterAt(request AdapterRequest, artifactDirectory string) AdapterExecution {
	workspace, err := openAdapterWorkspace(request, artifactDirectory, "response.json")
	if err != nil {
		return AdapterExecution{Outcome: AdapterOutcomeNotRun, Reason: err.Error()}
	}
	defer workspace.close()
	process := runAdapterProcess(request, workspace)
	if process.Outcome != AdapterOutcomePass {
		return AdapterExecution{Outcome: process.Outcome, Reason: process.Reason, DurationMS: process.DurationMS}
	}
	data := process.Data
	responseData, cursor, runner, streamProblem := unpackTrustedAdapterOutput(data, false)
	if streamProblem != "" {
		return AdapterExecution{
			Outcome: AdapterOutcomePartial, Reason: streamProblem,
			DurationMS: process.DurationMS,
		}
	}
	if cursor != nil || runner != nil {
		data = responseData
	}
	response, problem := decodeAdapterResponse(data)
	if problem == "" && cursor != nil {
		var telemetryProblem string
		response, telemetryProblem = applyCursorTelemetry(
			response, *cursor,
		)
		if telemetryProblem != "" {
			problem = telemetryProblem
		}
	}
	if problem == "" && runner != nil {
		response = applyTrustedRunnerTelemetry(response, runner.Telemetry)
	}
	if problem == "" && request.RequireTrustedTelemetry {
		problem = trustedAdapterTelemetryProblem(response.Model, response.Cost)
	}
	if problem == "" && request.RequireTrustedTelemetry {
		_, requestedModel := adapterRequestedModelSetting(request)
		problem = requestedAdapterModelProblem(response.Model, requestedModel)
	}
	if problem == "" {
		if writeErr := persistAdapterResponse(workspace, response); writeErr != nil {
			problem = "无法保存适配器结论：" + writeErr.Error()
		}
		if cursor != nil {
			if writeErr := persistCursorTelemetry(workspace, *cursor); writeErr != nil {
				problem = "无法保存 Cursor 遥测：" + writeErr.Error()
			}
		}
		if problem == "" && cursor != nil {
			if writeErr := persistRunnerTelemetry(
				workspace, runnerTelemetryFromCursor(response, *cursor),
			); writeErr != nil {
				problem = "无法保存 Runner 遥测：" + writeErr.Error()
			}
		}
		if problem == "" && runner != nil {
			if writeErr := persistRunnerTelemetry(workspace, runner.Telemetry); writeErr != nil {
				problem = "无法保存 Runner 遥测：" + writeErr.Error()
			}
		}
	}
	if process.LogError != "" {
		if problem != "" {
			problem += "；"
		}
		problem += process.LogError
	}
	if problem != "" {
		return AdapterExecution{
			Outcome: AdapterOutcomePartial, Reason: problem, Response: response,
			DurationMS: process.DurationMS,
		}
	}
	return AdapterExecution{
		Outcome: AdapterOutcomePass, Response: response, DurationMS: process.DurationMS,
	}
}

func RunGraderAdapter(request AdapterRequest) GraderExecution {
	workspace, err := openAdapterWorkspace(request, "grader", "response.json")
	if err != nil {
		return GraderExecution{Outcome: AdapterOutcomeNotRun, Reason: err.Error()}
	}
	defer workspace.close()
	process := runAdapterProcess(request, workspace)
	if process.Outcome != AdapterOutcomePass {
		return GraderExecution{Outcome: process.Outcome, Reason: process.Reason, DurationMS: process.DurationMS}
	}
	data := process.Data
	responseData, cursor, runner, streamProblem := unpackTrustedAdapterOutput(data, true)
	if streamProblem != "" {
		return GraderExecution{
			Outcome: AdapterOutcomePartial, Reason: streamProblem,
			DurationMS: process.DurationMS,
		}
	}
	if cursor != nil || runner != nil {
		data = responseData
	}
	response, problem := decodeGraderResponse(data)
	if problem == "" && cursor != nil {
		var telemetryProblem string
		response, telemetryProblem = applyCursorGraderTelemetry(
			response, *cursor,
		)
		if telemetryProblem != "" {
			problem = telemetryProblem
		}
	}
	if problem == "" && runner != nil {
		response = applyTrustedRunnerGraderTelemetry(response, runner.Telemetry)
	}
	if problem == "" && request.RequireTrustedTelemetry {
		problem = trustedAdapterTelemetryProblem(response.Model, response.Cost)
	}
	if problem == "" && request.RequireTrustedTelemetry {
		_, requestedModel := adapterRequestedModelSetting(request)
		problem = requestedAdapterModelProblem(response.Model, requestedModel)
	}
	if problem == "" {
		if writeErr := persistAdapterResponse(workspace, response); writeErr != nil {
			problem = "无法保存评分器结论：" + writeErr.Error()
		}
		if cursor != nil {
			if writeErr := persistCursorTelemetry(workspace, *cursor); writeErr != nil {
				problem = "无法保存 Cursor 遥测：" + writeErr.Error()
			}
		}
		if problem == "" && cursor != nil {
			if writeErr := persistRunnerTelemetry(
				workspace, runnerTelemetryFromCursor(AdapterResponse{
					Model: response.Model, Cost: response.Cost,
				}, *cursor),
			); writeErr != nil {
				problem = "无法保存 Runner 遥测：" + writeErr.Error()
			}
		}
		if problem == "" && runner != nil {
			if writeErr := persistRunnerTelemetry(workspace, runner.Telemetry); writeErr != nil {
				problem = "无法保存 Runner 遥测：" + writeErr.Error()
			}
		}
	}
	if process.LogError != "" {
		if problem != "" {
			problem += "；"
		}
		problem += process.LogError
	}
	if problem != "" {
		return GraderExecution{
			Outcome: AdapterOutcomePartial, Reason: problem, Response: response,
			DurationMS: process.DurationMS,
		}
	}
	return GraderExecution{
		Outcome: AdapterOutcomePass, Response: response, DurationMS: process.DurationMS,
	}
}

func ReadGraderResponse(root *os.Root, relative string) (GraderResponse, error) {
	data, err := readBacktestFileAtRoot(root, relative, MaxBacktestArtifactBytes)
	if err != nil {
		return GraderResponse{}, contracts.Errorf("无法读取评分器结果：%v", err)
	}
	response, problem := decodeGraderResponse(data)
	if problem != "" {
		return response, contracts.Errorf("%s", problem)
	}
	return response, nil
}

func AdapterModelMap(model AdapterModel) map[string]any {
	parameters := map[string]any{}
	for key, value := range model.Parameters {
		parameters[key] = value
	}
	return map[string]any{
		"provider": model.Provider, "name": model.Name,
		"version": model.Version, "parameters": parameters,
	}
}

func AdapterCostMap(cost AdapterCost) map[string]any {
	result := map[string]any{
		"amount": cost.Amount, "currency": cost.Currency,
		"known": cost.CostKnown(), "source": cost.Source,
	}
	if cost.Usage != nil {
		result["usage"] = cost.Usage
	}
	return result
}

func resolveSkillPath(explicit, agent string) (string, error) {
	if explicit != "" {
		absolute, err := filepath.Abs(explicit)
		if err != nil {
			return "", contracts.Errorf("Skill 路径无效：%v", err)
		}
		info, err := os.Stat(absolute)
		if err != nil {
			return "", contracts.Errorf("找不到 Skill：%s", absolute)
		}
		if filepath.Base(absolute) != "SKILL.md" || !info.Mode().IsRegular() {
			return "", contracts.Errorf("Skill 文件必须是普通文件 SKILL.md：%s", absolute)
		}
		return absolute, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{}
	addRoot := func(root string) {
		candidates = append(candidates,
			filepath.Join(root, "skills", agent, "SKILL.md"),
		)
	}
	for _, configured := range []string{
		strings.TrimSpace(os.Getenv("TAYAMA_ADAPTER_SKILLS")),
		strings.TrimSpace(os.Getenv(contracts.SkillHomeEnv)),
	} {
		if configured != "" {
			addRoot(configured)
		}
	}
	if defaultHome, err := contracts.SkillHome(); err == nil && defaultHome != "" {
		addRoot(defaultHome)
	}
	if home != "" {
		for _, root := range []string{
			strings.TrimSpace(os.Getenv("CURSOR_HOME")),
			filepath.Join(home, ".cursor"),
			filepath.Join(home, ".codex"),
			filepath.Join(home, ".agents"),
		} {
			if root != "" {
				addRoot(root)
			}
		}
	}
	if executable, err := os.Executable(); err == nil {
		for _, root := range []string{
			filepath.Dir(executable),
			filepath.Dir(filepath.Dir(executable)),
		} {
			addRoot(root)
			addRoot(filepath.Join(root, ".cursor"))
		}
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			absolute, _ := filepath.Abs(candidate)
			return absolute, nil
		}
	}
	return "", contracts.Errorf("找不到 %s 的 Skill，请用 --skill-file 指定", agent)
}

func ResolveSkillFile(explicit, agent string) (string, error) {
	return resolveSkillPath(explicit, agent)
}

func AdapterArtifactRef(name string) string {
	return "evidence/adapter/" + name
}

func AdapterOutputExists(evidenceDir string) bool {
	return adapterOutputExists(evidenceDir, "adapter")
}

func AdvisorArtifactRef(name string) string {
	return "evidence/advisor/" + name
}

func AdvisorOutputExists(evidenceDir string) bool {
	return adapterOutputExists(evidenceDir, "advisor")
}

func GraderArtifactRef(name string) string {
	return "evidence/grader/" + name
}

func GraderOutputExists(evidenceDir string) bool {
	return adapterOutputExists(evidenceDir, "grader")
}

func adapterOutputExists(evidenceDir, directory string) bool {
	clean := filepath.Clean(evidenceDir)
	if clean == "." || clean == "" {
		return false
	}
	root := filepath.Dir(clean)
	relative := filepath.Join(filepath.Base(clean), directory, "response.json")
	file, info, err := contracts.InspectFileWithin(root, relative)
	if file != nil {
		_ = file.Close()
	}
	return err == nil && info != nil && info.Mode().IsRegular()
}
