package evaluation

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const maxIsolatedAdapterStageBytes int64 = 512 << 20
const maxRunnerAuthFileBytes int64 = 4 << 20

type isolatedAdapterStage struct {
	lease       *agentruntime.CacheDirectoryLease
	root        string
	repoDir     string
	evidenceDir string
	promptPath  string
	outputPath  string
	skillPath   string
	skillHome   string
	authFile    string
}

func copyRunnerAuthFile(source, destination string) error {
	if err := agentruntime.RejectSymlinkPath(source); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > maxRunnerAuthFileBytes {
		return contracts.Errorf("凭据必须是 1 至 4 MiB 的普通文件")
	}
	body, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.WriteFile(destination, body, 0o600); err != nil {
		return err
	}
	return nil
}

func (stage *isolatedAdapterStage) close() {
	if stage != nil && stage.lease != nil {
		_ = stage.lease.Close()
		stage.lease = nil
	}
}

func prepareIsolatedAdapterStage(request AdapterRequest) (*isolatedAdapterStage, error) {
	lease, err := agentruntime.CreateCacheDirectory("agent-sandbox", "run-")
	if err != nil {
		return nil, err
	}
	stage := &isolatedAdapterStage{lease: lease, root: lease.Path}
	cleanup := true
	defer func() {
		if cleanup {
			stage.close()
		}
	}()
	stage.repoDir = filepath.Join(stage.root, "repo")
	stage.evidenceDir = filepath.Join(stage.root, "run", "evidence")
	stage.skillHome = filepath.Join(stage.root, "skills")
	for _, directory := range []string{
		stage.repoDir, stage.evidenceDir, stage.skillHome,
		filepath.Join(stage.root, "home"),
		filepath.Join(stage.root, "config"),
		filepath.Join(stage.root, "cache"),
		filepath.Join(stage.root, "tmp"),
	} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return nil, contracts.Errorf("无法创建模型隔离目录：%v", err)
		}
	}
	if err := copyAdapterTree(request.RepoDir, stage.repoDir, map[string]bool{
		".git": true, ".cursor": true, ".agents": true, ".codex": true, ".claude": true,
	}); err != nil {
		return nil, contracts.Errorf("无法复制待审查仓库：%v", err)
	}
	if source := strings.TrimSpace(os.Getenv("TAYAMA_RUNNER_AUTH_FILE")); source != "" {
		stage.authFile = filepath.Join(stage.root, "runner-auth.json")
		if err := copyRunnerAuthFile(source, stage.authFile); err != nil {
			return nil, contracts.Errorf("无法暂存隔离 Runner 凭据：%v", err)
		}
	}
	if err := copyAdapterTree(request.EvidenceDir, stage.evidenceDir, map[string]bool{
		"adapter": true,
	}); err != nil {
		return nil, contracts.Errorf("无法复制待审查证据：%v", err)
	}
	adapterDir := filepath.Join(stage.evidenceDir, "adapter")
	if err := os.MkdirAll(adapterDir, 0o700); err != nil {
		return nil, contracts.Errorf("无法创建隔离适配器目录：%v", err)
	}
	stage.promptPath = filepath.Join(adapterDir, "prompt.md")
	stage.outputPath = filepath.Join(adapterDir, "response.json")
	if err := os.WriteFile(
		stage.promptPath, []byte(contracts.RedactText(request.Prompt)), 0o600,
	); err != nil {
		return nil, contracts.Errorf("无法写入隔离提示词：%v", err)
	}
	if strings.TrimSpace(request.SkillFile) != "" {
		trustedSkillDir := filepath.Join(stage.root, "trusted-skill")
		stage.skillPath = filepath.Join(trustedSkillDir, filepath.Base(request.SkillFile))
		if err := copyAdapterTree(
			filepath.Dir(request.SkillFile), trustedSkillDir, nil,
		); err != nil {
			return nil, contracts.Errorf("无法复制受信 Agent Skill：%v", err)
		}
	}
	if err := stageTrustedAdapterSkills(
		stage.skillHome, request.TrustedSkills, request.TrustedSkillSources,
	); err != nil {
		return nil, err
	}
	cleanup = false
	return stage, nil
}

func runIsolatedAdapterProcess(
	request AdapterRequest,
	destination *adapterWorkspace,
) adapterProcessExecution {
	started := time.Now()
	if strings.TrimSpace(request.Runner) == "" {
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: "未配置真实 Agent 执行器",
		}
	}
	if request.TimeoutSeconds <= 0 {
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: "适配器超时时间必须大于 0",
		}
	}
	stage, err := prepareIsolatedAdapterStage(request)
	if err != nil {
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: err.Error(),
			DurationMS: time.Since(started).Milliseconds(),
		}
	}
	defer stage.close()

	runnerBinary := adapterRunnerBinaryFor(request)
	executionProgram := request.Runner
	if direct := adapterDirectRunnerBinaryForRequest(request); direct != "" &&
		strings.TrimSpace(os.Getenv("TAYAMA_RUNNER_BIN")) == "" {
		executionProgram = direct
	}
	program, args, err := stageAdapterRunner(executionProgram, request.Args, stage.root)
	if err != nil {
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: err.Error(),
			DurationMS: time.Since(started).Milliseconds(),
		}
	}
	readRoots := []string{}
	if runnerBinary != "" {
		readRoots = append(readRoots, adapterReadRoot(runnerBinary))
	}
	environment := adapterIsolationEnvironment(request, stage)
	result := agentruntime.RunIsolatedProcess(agentruntime.IsolatedProcessOptions{
		Program: program, Args: args, Dir: stage.root, Cwd: stage.repoDir,
		Env: environment, TimeoutSeconds: request.TimeoutSeconds,
		Network: true, ReadRoots: readRoots,
		CaptureStdoutLimitBytes: MaxRunnerStreamBytes,
	})
	duration := time.Since(started).Milliseconds()
	logErr := writeAdapterLog(
		destination.root, destination.logRel, nil, []byte(result.Output),
	)
	logError := ""
	if logErr != nil {
		logError = "无法保存适配器运行日志：" + logErr.Error()
	}
	if result.TimedOut {
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: withAdapterLogError(result.NotStarted, logError),
			DurationMS: duration,
		}
	}
	if result.NotStarted != "" || result.ExitCode == nil || *result.ExitCode != 0 {
		reason := "Agent 执行器失败"
		if result.NotStarted != "" {
			reason += "：" + result.NotStarted
		} else {
			reason += "，退出码 " + strconv.Itoa(*result.ExitCode)
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: withAdapterLogError(reason, logError),
			DurationMS: duration,
		}
	}
	if request.RequireTrustedTelemetry {
		if result.StdoutTruncated || len(result.Stdout) > MaxRunnerStreamBytes {
			reason := "隔离 Runner 的可信标准输出超过大小上限"
			return adapterProcessExecution{
				Outcome: AdapterOutcomePartial,
				Reason:  withAdapterLogError(reason, logError), DurationMS: duration,
			}
		}
		if len(bytes.TrimSpace(result.Stdout)) == 0 {
			reason := "隔离 Runner 未通过宿主标准输出返回可信 stream-json"
			return adapterProcessExecution{
				Outcome: AdapterOutcomePartial,
				Reason:  withAdapterLogError(reason, logError), DurationMS: duration,
			}
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomePass, Data: append([]byte(nil), result.Stdout...),
			LogError: logError, DurationMS: duration,
		}
	}
	data, truncated, readErr := readIsolatedAdapterOutput(
		stage.root, "run/evidence/adapter/response.json",
	)
	if readErr == nil {
		if truncated {
			reason := "隔离适配器结果文件超过大小上限"
			return adapterProcessExecution{
				Outcome: AdapterOutcomePartial,
				Reason:  withAdapterLogError(reason, logError), DurationMS: duration,
			}
		}
		return adapterProcessExecution{
			Outcome: AdapterOutcomePass, Data: data, LogError: logError, DurationMS: duration,
		}
	}
	if !errors.Is(readErr, os.ErrNotExist) {
		reason := "无法读取隔离适配器结果：" + readErr.Error()
		return adapterProcessExecution{
			Outcome: AdapterOutcomeNotRun, Reason: withAdapterLogError(reason, logError),
			DurationMS: duration,
		}
	}
	if result.StdoutTruncated {
		reason := "隔离 Runner 的标准输出超过大小上限"
		return adapterProcessExecution{
			Outcome: AdapterOutcomePartial,
			Reason:  withAdapterLogError(reason, logError), DurationMS: duration,
		}
	}
	if len(bytes.TrimSpace(result.Stdout)) > 0 {
		return adapterProcessExecution{
			Outcome: AdapterOutcomePass, Data: append([]byte(nil), result.Stdout...),
			LogError: logError, DurationMS: duration,
		}
	}
	reason := "无法读取隔离适配器结果：" + readErr.Error()
	return adapterProcessExecution{
		Outcome: AdapterOutcomeNotRun, Reason: withAdapterLogError(reason, logError),
		DurationMS: duration,
	}
}

func withAdapterLogError(reason, logError string) string {
	if logError == "" {
		return reason
	}
	return reason + "；" + logError
}

func readIsolatedAdapterOutput(root, relative string) ([]byte, bool, error) {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return nil, false, err
	}
	defer directory.Close()
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, relative, int64(MaxRunnerStreamBytes)+1,
	)
	if err != nil {
		return nil, false, err
	}
	if truncated || len(data) > MaxRunnerStreamBytes {
		return nil, true, nil
	}
	return data, false, nil
}

func stageAdapterRunner(program string, args []string, root string) (string, []string, error) {
	staged := filepath.Join(root, "runner")
	if err := os.MkdirAll(staged, 0o700); err != nil {
		return "", nil, contracts.Errorf("无法创建 Runner 暂存目录：%v", err)
	}
	if stagedProgram, changed, err := stageAdapterScript(program, staged, "program"); err != nil {
		return "", nil, err
	} else if changed {
		program = stagedProgram
	}
	result := make([]string, 0, len(args))
	for index, argument := range args {
		stagedArgument, changed, err := stageAdapterScript(
			argument, staged, "arg-"+strconv.Itoa(index)+"-",
		)
		if err != nil {
			return "", nil, err
		}
		if changed {
			argument = stagedArgument
		}
		result = append(result, argument)
	}
	program, result, invocationErr := isolatedScriptCommand(program, result)
	if invocationErr != nil {
		return "", nil, invocationErr
	}
	return program, result, nil
}

func isolatedScriptCommand(program string, args []string) (string, []string, error) {
	extension := strings.ToLower(filepath.Ext(program))
	switch extension {
	case ".cmd", ".bat":
		return "", nil, contracts.Errorf("隔离 Runner 不接受需要 shell 解释的 %s 文件", extension)
	case ".ps1":
		interpreter, err := firstAdapterExecutable("pwsh", "powershell.exe")
		if err != nil {
			return "", nil, contracts.Errorf("找不到 PowerShell 解释器：%v", err)
		}
		return interpreter,
			append([]string{"-NoProfile", "-NonInteractive", "-File", program}, args...), nil
	case ".py":
		if goruntime.GOOS != "windows" {
			return program, args, nil
		}
		interpreter, err := firstAdapterExecutable("python.exe", "python")
		if err != nil {
			return "", nil, contracts.Errorf("找不到 Python 解释器：%v", err)
		}
		return interpreter, append([]string{program}, args...), nil
	case ".js", ".mjs", ".cjs":
		if goruntime.GOOS != "windows" {
			return program, args, nil
		}
		interpreter, err := firstAdapterExecutable("node.exe", "node")
		if err != nil {
			return "", nil, contracts.Errorf("找不到 Node 解释器：%v", err)
		}
		return interpreter, append([]string{program}, args...), nil
	default:
		return program, args, nil
	}
}

func firstAdapterExecutable(names ...string) (string, error) {
	var lastErr error
	for _, name := range names {
		resolved, err := exec.LookPath(name)
		if err == nil {
			return resolved, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("没有候选解释器")
	}
	return "", lastErr
}

func stageAdapterScript(value, directory, prefix string) (string, bool, error) {
	if !adapterScriptName(value) {
		return value, false, nil
	}
	path := value
	if !filepath.IsAbs(path) {
		if resolved, err := exec.LookPath(path); err == nil {
			path = resolved
		} else {
			return value, false, nil
		}
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return value, false, nil
	}
	target := filepath.Join(directory, prefix+filepath.Base(path))
	if err := copyAdapterFile(path, target, nil); err != nil {
		return "", false, contracts.Errorf("无法暂存 Runner 脚本：%v", err)
	}
	return target, true, nil
}

func adapterScriptName(value string) bool {
	switch strings.ToLower(filepath.Ext(value)) {
	case ".sh", ".ps1", ".py", ".js", ".mjs", ".cjs", ".cmd", ".bat":
		return true
	default:
		return false
	}
}

func adapterRunnerBinaryFor(request AdapterRequest) string {
	return adapterRunnerBinaryForRequestWithLookup(request, exec.LookPath)
}

func adapterRunnerBinaryForRequestWithLookup(
	request AdapterRequest,
	lookup func(string) (string, error),
) string {
	if explicit := strings.TrimSpace(os.Getenv("TAYAMA_RUNNER_BIN")); explicit != "" {
		return resolveAdapterRunnerBinary(explicit, lookup)
	}
	if direct := adapterDirectRunnerBinaryForRequestWithLookup(request, lookup); direct != "" {
		return direct
	}
	family := adapterRequestRunnerFamily(request)
	explicitNames := []string{"CODEX_AGENT_BIN", "CLAUDE_AGENT_BIN"}
	discoveryNames := []string{"codex", "claude"}
	switch family {
	case "codex":
		explicitNames = []string{"CODEX_AGENT_BIN"}
		discoveryNames = []string{"codex", "agent"}
	case "claude":
		explicitNames = []string{"CLAUDE_AGENT_BIN"}
		discoveryNames = []string{"claude"}
	}
	for _, name := range explicitNames {
		if explicit := strings.TrimSpace(os.Getenv(name)); explicit != "" {
			return resolveAdapterRunnerBinary(explicit, lookup)
		}
	}
	for _, name := range discoveryNames {
		if resolved, err := lookup(name); err == nil {
			if absolute, err := filepath.Abs(resolved); err == nil {
				return absolute
			}
			return resolved
		}
	}
	return ""
}

func adapterDirectRunnerBinaryForRequest(request AdapterRequest) string {
	return adapterDirectRunnerBinaryForRequestWithLookup(request, exec.LookPath)
}

func adapterDirectRunnerBinaryForRequestWithLookup(
	request AdapterRequest,
	lookup func(string) (string, error),
) string {
	runner := strings.TrimSpace(request.Runner)
	if runner == "" || adapterScriptName(runner) {
		return ""
	}
	base := strings.ToLower(filepath.Base(runner))
	if adapterRunnerInterpreter(base) {
		return ""
	}
	candidate := runner
	if !filepath.IsAbs(candidate) &&
		!strings.ContainsRune(candidate, filepath.Separator) {
		resolved, err := lookup(candidate)
		if err != nil {
			return ""
		}
		candidate = resolved
	}
	info, err := os.Stat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return ""
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return ""
	}
	return absolute
}

func resolveAdapterRunnerBinary(
	explicit string,
	lookup func(string) (string, error),
) string {
	if !filepath.IsAbs(explicit) &&
		!strings.ContainsRune(explicit, filepath.Separator) {
		if resolved, err := lookup(explicit); err == nil {
			explicit = resolved
		}
	}
	if absolute, err := filepath.Abs(explicit); err == nil {
		return absolute
	}
	return explicit
}

func adapterReadRoot(executable string) string {
	resolved := executable
	if value, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = value
	}
	root := filepath.Dir(resolved)
	for directory := root; directory != filepath.Dir(directory); directory = filepath.Dir(directory) {
		switch strings.ToLower(filepath.Base(directory)) {
		case "bin", "sbin", "shims":
			return filepath.Dir(directory)
		}
	}
	return root
}

func adapterIsolationEnvironment(request AdapterRequest, stage *isolatedAdapterStage) []string {
	return adapterIsolationEnvironmentWithRunner(
		request, stage, adapterRunnerBinaryFor(request),
	)
}

func adapterIsolationEnvironmentWithRunner(
	request AdapterRequest,
	stage *isolatedAdapterStage,
	runnerBinary string,
) []string {
	output := stage.outputPath
	if request.RequireTrustedTelemetry {
		output = ""
	}
	includeCodex := adapterRequestUsesCodexRunner(request) ||
		strings.Contains(strings.ToLower(filepath.Base(runnerBinary)), "codex") ||
		adapterRunnerMatchesBinary(
			runnerBinary, strings.TrimSpace(os.Getenv("CODEX_AGENT_BIN")),
		)
	includeClaude := adapterRequestUsesClaudeRunner(request) ||
		strings.Contains(strings.ToLower(filepath.Base(runnerBinary)), "claude") ||
		adapterRunnerMatchesBinary(runnerBinary, strings.TrimSpace(os.Getenv("CLAUDE_AGENT_BIN")))
	environment := adapterEnvironment(
		includeCodex, includeClaude,
		map[string]string{
			"AGENT": request.Agent, "CASE": request.CaseName, "REPO": stage.repoDir,
			"EVIDENCE": stage.evidenceDir, "PROMPT": stage.promptPath,
			"OUTPUT": output, "SKILL": stage.skillPath,
		},
	)
	values := map[string]string{
		"HOME":                    filepath.Join(stage.root, "home"),
		"USERPROFILE":             filepath.Join(stage.root, "home"),
		"LOCALAPPDATA":            filepath.Join(stage.root, "home"),
		"APPDATA":                 filepath.Join(stage.root, "config"),
		"TEMP":                    filepath.Join(stage.root, "tmp"),
		"TMP":                     filepath.Join(stage.root, "tmp"),
		"TMPDIR":                  filepath.Join(stage.root, "tmp"),
		"XDG_CONFIG_HOME":         filepath.Join(stage.root, "config"),
		"XDG_CACHE_HOME":          filepath.Join(stage.root, "cache"),
		"XDG_DATA_HOME":           filepath.Join(stage.root, "home"),
		"TAYAMA_RUNNER_BIN":       runnerBinary,
		contracts.SkillHomeEnv:    stage.skillHome,
		"TAYAMA_ADAPTER_SKILLS":   stage.skillHome,
		"TAYAMA_ADAPTER_PROTOCOL": TrustedRunnerProtocol,
		"TAYAMA_ADAPTER_REPO":     stage.repoDir,
		"TAYAMA_ADAPTER_EVIDENCE": stage.evidenceDir,
		"TAYAMA_ADAPTER_PROMPT":   stage.promptPath,
		"TAYAMA_ADAPTER_SKILL":    stage.skillPath,
	}
	if includeCodex {
		values["CODEX_AGENT_BIN"] = runnerBinary
	}
	if includeClaude {
		values["CLAUDE_AGENT_BIN"] = runnerBinary
	}
	if stage.authFile != "" {
		values["TAYAMA_RUNNER_AUTH_FILE"] = stage.authFile
	}
	if name, model := adapterRequestedModelSetting(request); model != "" {
		values[name] = model
	}
	if !request.RequireTrustedTelemetry {
		values["TAYAMA_ADAPTER_OUTPUT"] = stage.outputPath
	}
	for name, value := range values {
		environment = setAdapterEnvironment(environment, name, value)
	}
	return environment
}

func setAdapterEnvironment(environment []string, name, value string) []string {
	result := environment[:0]
	for _, item := range environment {
		existing, _, found := strings.Cut(item, "=")
		if found && strings.EqualFold(existing, name) {
			continue
		}
		result = append(result, item)
	}
	if value != "" {
		result = append(result, name+"="+value)
	}
	return result
}

func stageTrustedAdapterSkills(
	skillHome string,
	names []string,
	sources map[string]string,
) error {
	if len(names) == 0 && len(sources) == 0 {
		return nil
	}
	staged := map[string]bool{}
	explicitNames := make([]string, 0, len(sources))
	for name := range sources {
		explicitNames = append(explicitNames, name)
	}
	sort.Strings(explicitNames)
	for _, name := range explicitNames {
		sourcePath := sources[name]
		if err := stageTrustedAdapterSkillSource(skillHome, name, sourcePath); err != nil {
			return err
		}
		staged[name] = true
	}

	for _, rawName := range names {
		name := strings.TrimSpace(rawName)
		if err := validateTrustedAdapterSkillName(name); err != nil {
			return err
		}
		if staged[name] {
			continue
		}
		sourcePath, err := resolveTrustedAdapterSkillPath(name)
		if err != nil {
			return err
		}
		if err := stageTrustedAdapterSkillSource(skillHome, name, sourcePath); err != nil {
			return err
		}
		staged[name] = true
	}
	return nil
}

func validateTrustedAdapterSkillName(name string) error {
	if !platformHarnessNamePattern.MatchString(name) {
		return contracts.Errorf("受信 Skill 名称无效：%q", name)
	}
	return nil
}

func resolveTrustedAdapterSkillPath(name string) (string, error) {
	candidates := trustedAdapterSkillCandidates(name)
	if len(candidates) == 0 {
		return "", contracts.Errorf("无法定位受信 Skill %s 的查找根目录", name)
	}
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", contracts.Errorf("无法读取受信 Skill %s：%v", name, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", contracts.Errorf("受信 Skill %s 的 SKILL.md 必须是普通文件且不能是符号链接", name)
		}
		if err := validateTrustedAdapterSkillSource(candidate.path, candidate.root); err != nil {
			return "", contracts.Errorf("受信 Skill %s 路径无效：%v", name, err)
		}
		absolute, err := filepath.Abs(candidate.path)
		if err != nil {
			return "", contracts.Errorf("无法解析受信 Skill %s 路径：%v", name, err)
		}
		return absolute, nil
	}
	return "", contracts.Errorf("找不到受信 Skill %s 的普通文件 SKILL.md", name)
}

type trustedAdapterSkillCandidate struct {
	path string
	root string
}

func trustedAdapterSkillCandidates(name string) []trustedAdapterSkillCandidate {
	candidates := []trustedAdapterSkillCandidate{}
	seen := map[string]bool{}
	add := func(root string) {
		candidate := filepath.Join(root, "skills", name, "SKILL.md")
		key := filepath.Clean(candidate)
		if goruntime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if !seen[key] {
			seen[key] = true
			candidates = append(candidates, trustedAdapterSkillCandidate{
				path: candidate, root: filepath.Clean(root),
			})
		}
	}
	if skillHome := strings.TrimSpace(os.Getenv("TAYAMA_SKILL_HOME")); skillHome != "" {
		add(skillHome)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".codex"))
		add(filepath.Join(home, ".agents"))
		add(filepath.Join(home, ".agents", "skills", "harness-core"))
	}
	return candidates
}

func stageTrustedAdapterSkillSource(skillHome, name, sourcePath string) error {
	if err := validateTrustedAdapterSkillName(name); err != nil {
		return err
	}
	if strings.TrimSpace(sourcePath) == "" {
		return contracts.Errorf("受信 Skill %s 缺少 SourcePath", name)
	}
	absolute, err := filepath.Abs(sourcePath)
	if err != nil {
		return contracts.Errorf("受信 Skill %s 的 SourcePath 无效：%v", name, err)
	}
	if filepath.Base(absolute) != "SKILL.md" {
		return contracts.Errorf("受信 Skill %s 的 SourcePath 必须是 SKILL.md：%s", name, sourcePath)
	}
	sourceInfo, err := os.Lstat(absolute)
	if err != nil || sourceInfo.Mode()&os.ModeSymlink != 0 || !sourceInfo.Mode().IsRegular() {
		return contracts.Errorf("受信 Skill %s 的 SourcePath 必须是普通文件 SKILL.md 且不能是符号链接", name)
	}
	sourceDirectory := filepath.Dir(absolute)
	trustedRoot := filepath.Dir(sourceDirectory)
	if err := validateTrustedAdapterSkillSource(absolute, trustedRoot); err != nil {
		return contracts.Errorf("受信 Skill %s 的 SourcePath 路径无效：%v", name, err)
	}
	target := filepath.Join(skillHome, "skills", name)
	if _, err := os.Lstat(target); err == nil {
		return contracts.Errorf("受信 Skill %s 的暂存目标已存在：%s", name, target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return contracts.Errorf("无法检查受信 Skill %s 的暂存目标：%v", name, err)
	}
	if err := copyAdapterTree(sourceDirectory, target, nil); err != nil {
		return contracts.Errorf("无法复制受信 Skill %s：%v", name, err)
	}
	return nil
}

func validateTrustedAdapterSkillSource(sourcePath, trustedRoot string) error {
	absolute, err := filepath.Abs(sourcePath)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(trustedRoot)
	if err != nil {
		return err
	}
	if err := agentruntime.RejectSymlinkPath(root); err != nil {
		return contracts.Errorf("受信根路径包含符号链接或重解析点：%v", err)
	}
	if err := agentruntime.RejectSymlinkPath(absolute); err != nil {
		return contracts.Errorf("SourcePath 的祖先或文件是符号链接/重解析点：%v", err)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return contracts.Errorf("无法解析受信根路径：%v", err)
	}
	realSource, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return contracts.Errorf("无法解析 SourcePath：%v", err)
	}
	relative, err := filepath.Rel(realRoot, realSource)
	if err != nil || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return contracts.Errorf("SourcePath 真实路径越出受信根目录")
	}
	info, err := os.Lstat(realSource)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return contracts.Errorf("真实 SourcePath 必须是普通文件：%s", realSource)
	}
	return nil
}

func copyAdapterTree(source, target string, skip map[string]bool) error {
	sourceRoot, err := contracts.OpenDirectoryRoot(source, false)
	if err != nil {
		return err
	}
	defer sourceRoot.Close()
	targetRoot, err := contracts.OpenDirectoryRoot(target, true)
	if err != nil {
		return err
	}
	defer targetRoot.Close()
	var total int64
	return fs.WalkDir(sourceRoot.FS(), ".", func(relative string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if relative == "." {
			return nil
		}
		segments := strings.Split(filepath.ToSlash(relative), "/")
		first := segments[0]
		base := filepath.Base(relative)
		isRepoInstruction := strings.EqualFold(base, "AGENTS.md") ||
			strings.EqualFold(base, ".cursorrules")
		isControlDirectory := false
		for _, segment := range segments {
			switch strings.ToLower(segment) {
			case ".git", ".cursor", ".agents", ".codex", ".claude":
				isControlDirectory = true
			}
		}
		if skip != nil && (skip[first] || isRepoInstruction || isControlDirectory) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return contracts.Errorf("暂存目录不能包含符号链接：%s", relative)
		}
		if entry.IsDir() {
			return contracts.MkdirAllAtRoot(targetRoot, filepath.FromSlash(relative), 0o755)
		}
		if !entry.Type().IsRegular() {
			return contracts.Errorf("暂存目录包含不支持的文件：%s", relative)
		}
		input, info, err := openAdapterSourceFile(sourceRoot, filepath.FromSlash(relative))
		if err != nil {
			return err
		}
		defer input.Close()
		total += info.Size()
		if total > maxIsolatedAdapterStageBytes {
			return contracts.Errorf("模型输入超过 %d 字节暂存上限", maxIsolatedAdapterStageBytes)
		}
		output, err := contracts.OpenRegularFileAtRoot(
			targetRoot, filepath.FromSlash(relative),
			os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm(),
		)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(output, input)
		closeErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func openAdapterSourceFile(root *os.Root, relative string) (*os.File, os.FileInfo, error) {
	info, err := root.Lstat(relative)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, nil, contracts.Errorf("暂存源不是普通文件：%s", relative)
	}
	input, err := root.Open(relative)
	if err != nil {
		return nil, nil, err
	}
	opened, err := input.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = input.Close()
		if err == nil {
			err = contracts.Errorf("暂存源在读取期间发生变化：%s", relative)
		}
		return nil, nil, err
	}
	return input, opened, nil
}

func copyAdapterFile(source, target string, mode *os.FileMode) error {
	before, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return errors.New("源文件不是普通文件")
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, info) {
		return errors.New("源文件在读取期间发生变化")
	}
	parent, err := contracts.OpenDirectoryRoot(filepath.Dir(target), true)
	if err != nil {
		return err
	}
	defer parent.Close()
	permissions := info.Mode().Perm()
	if mode != nil {
		permissions = *mode
	}
	output, err := contracts.OpenRegularFileAtRoot(
		parent, filepath.Base(target), os.O_CREATE|os.O_EXCL|os.O_WRONLY, permissions,
	)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
