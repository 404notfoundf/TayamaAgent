package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	qualityDefaultTimeoutSeconds = 600.0
	qualityMaxTimeoutSeconds     = 3600.0
	qualityBindingMaxBytes       = 64 << 10
	qualitySkillMaxBytes         = 4 << 20
	qualityPromptMaxBytes        = 16 << 20
	qualityTelemetryMaxBytes     = 4 << 20
	qualityArtifactMaxBytes      = 64 << 10
	qualityHarnessName           = "harness-quality"
)

var (
	qualityRunIDPattern     = regexp.MustCompile(`^\d{8}-\d{6}-gate-\d{2}$`)
	qualityCommitSHAPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	qualityEvidenceLineRef  = regexp.MustCompile(`^L[1-9][0-9]*(-L[1-9][0-9]*)?$`)
)

type qualityListFlag []string

func (values *qualityListFlag) String() string {
	return strings.Join(*values, ",")
}

func (values *qualityListFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

type qualityBinding struct {
	SchemaVersion         int
	CommitSHA             string
	AdmissionRunID        string
	AdmissionActionsRunID string
	EvidenceRunID         string
	EvidenceRunAttempt    int64
	EvidenceArtifact      string
}

type validatedQualityExecution struct {
	ResponseBody          []byte
	Response              map[string]any
	EvidenceRefs          []string
	HarnessCalls          any
	Model                 map[string]any
	Cost                  map[string]any
	TelemetryBody         []byte
	TelemetryArtifactName string
}

type qualityReleaseDraft struct {
	SchemaVersion         int    `json:"schema_version"`
	CommitSHA             string `json:"commit_sha"`
	AdmissionRunID        string `json:"admission_run_id"`
	AdmissionActionsRunID string `json:"admission_actions_run_id"`
	EvidenceRunID         string `json:"evidence_run_id"`
	EvidenceRunAttempt    int64  `json:"evidence_run_attempt"`
	EvidenceArtifact      string `json:"evidence_artifact"`
	HarnessCalls          any    `json:"harness_calls"`
}

type qualityPlatformEvidence struct {
	SchemaVersion         int            `json:"schema_version"`
	PlatformGenerated     bool           `json:"platform_generated"`
	CommitSHA             string         `json:"commit_sha"`
	AdmissionRunID        string         `json:"admission_run_id"`
	AdmissionActionsRunID string         `json:"admission_actions_run_id"`
	EvidenceRunID         string         `json:"evidence_run_id"`
	EvidenceRunAttempt    int64          `json:"evidence_run_attempt"`
	EvidenceArtifact      string         `json:"evidence_artifact"`
	Outcome               string         `json:"outcome"`
	SkillName             string         `json:"skill_name"`
	SkillVersion          string         `json:"skill_version"`
	Runner                string         `json:"runner"`
	DurationMS            int64          `json:"duration_ms"`
	Model                 map[string]any `json:"model"`
	Cost                  map[string]any `json:"cost"`
	UsageTotalTokens      int64          `json:"usage_total_tokens"`
	ResponseSHA256        string         `json:"response_sha256"`
	RunnerTelemetrySHA256 string         `json:"runner_telemetry_sha256"`
	FinalResultSHA256     string         `json:"final_result_sha256"`
	EvidenceRefs          []string       `json:"evidence_refs"`
}

func runQuality(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("quality", stderr)
	repo := flags.String("repo-root", "", "")
	runDir := flags.String("run-dir", "", "")
	bindingFile := flags.String("binding-file", "", "")
	outputDir := flags.String("output-dir", "", "")
	skillFile := flags.String("skill-file", "", "")
	runner := flags.String("runner", "", "")
	timeoutSeconds := flags.Float64("timeout-seconds", qualityDefaultTimeoutSeconds, "")
	runnerArgs := qualityListFlag{}
	flags.Var(&runnerArgs, "runner-arg", "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || strings.TrimSpace(*repo) == "" ||
		strings.TrimSpace(*runDir) == "" || strings.TrimSpace(*bindingFile) == "" ||
		strings.TrimSpace(*outputDir) == "" || strings.TrimSpace(*skillFile) == "" ||
		strings.TrimSpace(*runner) == "" {
		fmt.Fprintln(
			stderr,
			"缺少 --repo-root、--run-dir、--binding-file、--output-dir、--skill-file 或 --runner，或存在多余参数",
		)
		return 2
	}
	if *timeoutSeconds < 1 || *timeoutSeconds > qualityMaxTimeoutSeconds {
		fmt.Fprintf(
			stderr, "错误：--timeout-seconds 必须在 1 到 %.0f 之间\n",
			qualityMaxTimeoutSeconds,
		)
		return 2
	}

	root, err := agentruntime.BusinessRepoRoot(*repo)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	binding, err := loadQualityBinding(*bindingFile)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	run, snapshot, err := verifyQualityAdmission(root, *runDir, binding)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	skill, skillDigest, err := verifyQualitySkill(root, *skillFile)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	requestedRunner, err := verifyQualityRunner(root, *runner)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	outputPath, outputRoot, err := openQualityOutputDirectory(root, *outputDir)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	defer outputRoot.Close()
	adapterRun, err := agentruntime.CreateCacheDirectory("quality-adapter", "run-")
	if err != nil {
		fmt.Fprintln(stderr, "错误：无法创建隔离质量输出运行目录："+err.Error())
		return 2
	}
	defer adapterRun.Close()

	prompt := qualityPrompt(
		binding, "sha256:"+skillDigest, skill, snapshot.Result,
	)
	if len([]byte(prompt)) > qualityPromptMaxBytes {
		fmt.Fprintf(stderr, "错误：质量报告提示词超过 %d 字节上限\n", qualityPromptMaxBytes)
		return 2
	}
	execution := evaluation.RunAgentAdapter(evaluation.AdapterRequest{
		Agent:          "gate",
		CaseName:       "quality-" + binding.AdmissionRunID,
		Runner:         requestedRunner,
		Args:           append([]string(nil), runnerArgs...),
		RepoDir:        root,
		RunDir:         adapterRun.Path,
		OutputRunDir:   adapterRun.Path,
		EvidenceDir:    run.Evidence,
		SkillFile:      *skillFile,
		Prompt:         prompt,
		TimeoutSeconds: *timeoutSeconds,
		Isolated:       true,
		TrustedSkillSources: map[string]string{
			qualityHarnessName: *skillFile,
		},
		RequireTrustedTelemetry: true,
	})
	if execution.Outcome != evaluation.AdapterOutcomePass {
		reason := strings.TrimSpace(contracts.RedactText(execution.Reason))
		if reason == "" {
			reason = "运行器未返回 PASS"
		}
		fmt.Fprintf(stderr, "错误：隔离质量报告失败（%s）：%s\n", execution.Outcome, reason)
		return 2
	}

	validated, err := validateQualityExecution(
		run.Path, adapterRun.Path, skillDigest, execution,
	)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	responseSHA256 := contracts.SHA256Bytes(validated.ResponseBody)
	telemetrySHA256 := contracts.SHA256Bytes(validated.TelemetryBody)
	draftBody, err := contracts.MarshalRedactedJSON(qualityReleaseDraft{
		SchemaVersion:         1,
		CommitSHA:             binding.CommitSHA,
		AdmissionRunID:        binding.AdmissionRunID,
		AdmissionActionsRunID: binding.AdmissionActionsRunID,
		EvidenceRunID:         binding.EvidenceRunID,
		EvidenceRunAttempt:    binding.EvidenceRunAttempt,
		EvidenceArtifact:      binding.EvidenceArtifact,
		HarnessCalls:          validated.HarnessCalls,
	})
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	usageTotal := int64(0)
	if execution.Response.Cost.Usage != nil {
		usageTotal = execution.Response.Cost.Usage.TotalTokens
	}
	evidenceBody, err := contracts.MarshalRedactedJSON(qualityPlatformEvidence{
		SchemaVersion:         1,
		PlatformGenerated:     true,
		CommitSHA:             binding.CommitSHA,
		AdmissionRunID:        binding.AdmissionRunID,
		AdmissionActionsRunID: binding.AdmissionActionsRunID,
		EvidenceRunID:         binding.EvidenceRunID,
		EvidenceRunAttempt:    binding.EvidenceRunAttempt,
		EvidenceArtifact:      binding.EvidenceArtifact,
		Outcome:               evaluation.AdapterOutcomePass,
		SkillName:             qualityHarnessName,
		SkillVersion:          "sha256:" + skillDigest,
		Runner:                evaluation.RunnerName(requestedRunner),
		DurationMS:            execution.DurationMS,
		Model:                 validated.Model,
		Cost:                  validated.Cost,
		UsageTotalTokens:      usageTotal,
		ResponseSHA256:        responseSHA256,
		RunnerTelemetrySHA256: telemetrySHA256,
		FinalResultSHA256:     snapshot.ResultSHA256,
		EvidenceRefs:          append([]string(nil), validated.EvidenceRefs...),
	})
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}

	files := []struct {
		name string
		body []byte
	}{
		{name: "quality-response.json", body: validated.ResponseBody},
		{name: validated.TelemetryArtifactName, body: validated.TelemetryBody},
		{name: "release-draft.json", body: draftBody},
		{name: "quality-evidence.json", body: evidenceBody},
	}
	for _, file := range files {
		if err := contracts.WriteFileAtRoot(outputRoot, file.name, file.body, 0o644); err != nil {
			fmt.Fprintf(stderr, "错误：无法写入质量证据 %s：%v\n", file.name, err)
			return 2
		}
	}

	summary := map[string]any{
		"status":                   evaluation.AdapterOutcomePass,
		"commit_sha":               binding.CommitSHA,
		"admission_run_id":         binding.AdmissionRunID,
		"admission_actions_run_id": binding.AdmissionActionsRunID,
		"skill_name":               qualityHarnessName,
		"skill_version":            "sha256:" + skillDigest,
		"runner":                   evaluation.RunnerName(requestedRunner),
		"duration_ms":              execution.DurationMS,
		"usage_total_tokens":       usageTotal,
		"release_draft_path":       filepath.Join(outputPath, "release-draft.json"),
		"quality_evidence_path":    filepath.Join(outputPath, "quality-evidence.json"),
		"quality_response_path":    filepath.Join(outputPath, "quality-response.json"),
		"runner_telemetry_path":    filepath.Join(outputPath, validated.TelemetryArtifactName),
	}
	return writeJSONValue(summary, "", stdout, stderr)
}

func loadQualityBinding(path string) (qualityBinding, error) {
	data, truncated, err := contracts.ReadRegularFile(path, qualityBindingMaxBytes)
	if err != nil {
		return qualityBinding{}, contracts.Errorf("无法读取质量绑定文件：%v", err)
	}
	if truncated {
		return qualityBinding{}, contracts.Errorf(
			"质量绑定文件超过 %d 字节上限", qualityBindingMaxBytes,
		)
	}
	object, err := contracts.DecodeStrictObject(data)
	if err != nil {
		return qualityBinding{}, contracts.Errorf("质量绑定文件不是严格 JSON 对象：%v", err)
	}
	expected := []string{
		"commit_sha", "admission_run_id", "admission_actions_run_id", "evidence_run_id",
		"evidence_run_attempt", "evidence_artifact",
	}
	if !qualityExactKeys(object, expected) {
		return qualityBinding{}, contracts.Errorf("质量绑定文件字段必须且只能包含 %s", strings.Join(expected, "、"))
	}
	commitSHA, ok := qualityString(object, "commit_sha")
	if !ok || !qualityCommitSHAPattern.MatchString(commitSHA) {
		return qualityBinding{}, contracts.Errorf("质量绑定 commit_sha 必须是 40 位小写提交哈希")
	}
	admissionRunID, ok := qualityString(object, "admission_run_id")
	if !ok || !qualityRunIDPattern.MatchString(admissionRunID) {
		return qualityBinding{}, contracts.Errorf("质量绑定 admission_run_id 格式无效")
	}
	admissionActionsRunID, ok := qualityString(object, "admission_actions_run_id")
	if !ok || !qualityDecimalID(admissionActionsRunID) {
		return qualityBinding{}, contracts.Errorf("质量绑定 admission_actions_run_id 必须是正整数")
	}
	evidenceRunID, ok := qualityString(object, "evidence_run_id")
	if !ok || !qualityDecimalID(evidenceRunID) {
		return qualityBinding{}, contracts.Errorf("质量绑定 evidence_run_id 必须是正整数")
	}
	evidenceRunAttempt, ok := qualityInt64Value(object["evidence_run_attempt"])
	if !ok || evidenceRunAttempt < 1 {
		return qualityBinding{}, contracts.Errorf("质量绑定 evidence_run_attempt 必须是正整数")
	}
	evidenceArtifact, ok := qualityString(object, "evidence_artifact")
	if !ok || evidenceArtifact == "" ||
		evidenceArtifact != fmt.Sprintf(
			"tayama-review-%s-%d", evidenceRunID, evidenceRunAttempt,
		) {
		return qualityBinding{}, contracts.Errorf("质量绑定 evidence_artifact 与运行编号或尝试次数不一致")
	}
	return qualityBinding{
		SchemaVersion:         1,
		CommitSHA:             commitSHA,
		AdmissionRunID:        admissionRunID,
		AdmissionActionsRunID: admissionActionsRunID,
		EvidenceRunID:         evidenceRunID,
		EvidenceRunAttempt:    evidenceRunAttempt,
		EvidenceArtifact:      evidenceArtifact,
	}, nil
}

func verifyQualityAdmission(
	repoRoot, runDir string, binding qualityBinding,
) (*agentruntime.Run, *agentruntime.RunSnapshot, error) {
	run, err := agentruntime.OpenRun(repoRoot, binding.AdmissionRunID)
	if err != nil {
		return nil, nil, contracts.Errorf("无法打开质量绑定准入运行：%v", err)
	}
	requestedRunDir, err := filepath.Abs(runDir)
	if err != nil {
		return nil, nil, contracts.Errorf("无法定位准入运行目录：%v", err)
	}
	requestedInfo, err := os.Lstat(requestedRunDir)
	if err != nil || requestedInfo.Mode()&os.ModeSymlink != 0 || !requestedInfo.IsDir() {
		return nil, nil, contracts.Errorf("准入运行目录必须是普通目录：%s", runDir)
	}
	runInfo, err := os.Stat(run.Path)
	if err != nil {
		return nil, nil, contracts.Errorf("无法读取准入运行目录：%v", err)
	}
	if !os.SameFile(requestedInfo, runInfo) {
		return nil, nil, contracts.Errorf("run-dir 与绑定的 admission_run_id 不一致")
	}
	snapshot, err := run.Snapshot()
	if err != nil {
		return nil, nil, contracts.Errorf("准入运行完整性校验失败：%v", err)
	}
	if contracts.String(snapshot.Result, "run_id") != binding.AdmissionRunID ||
		contracts.String(snapshot.Result, "mode") != "admission" ||
		contracts.String(snapshot.Result, "status") != "PASS" {
		return nil, nil, contracts.Errorf("绑定的准入运行尚未通过最终审查")
	}
	if contracts.String(snapshot.Result, "admission_actions_run_id") != binding.AdmissionActionsRunID {
		return nil, nil, contracts.Errorf("准入运行的原始 Actions admission run ID 与质量绑定不一致")
	}
	scope, ok := contracts.Object(snapshot.Result["scope"])
	if !ok {
		return nil, nil, contracts.Errorf("准入运行缺少 scope 证据")
	}
	head := strings.TrimSpace(contracts.String(scope, "head"))
	mergeBase := strings.TrimSpace(contracts.String(scope, "merge_base"))
	recordedFingerprint := strings.TrimSpace(contracts.String(scope, "fingerprint"))
	if head != binding.CommitSHA {
		return nil, nil, contracts.Errorf(
			"准入运行提交 %s 与质量绑定提交 %s 不一致", head, binding.CommitSHA,
		)
	}
	if mergeBase == "" || recordedFingerprint == "" {
		return nil, nil, contracts.Errorf("准入运行缺少代码指纹")
	}
	currentHead, err := agentruntime.MustGit(repoRoot, "rev-parse", "HEAD")
	if err != nil {
		return nil, nil, contracts.Errorf("无法读取当前业务仓提交：%v", err)
	}
	if strings.TrimSpace(currentHead) != binding.CommitSHA {
		return nil, nil, contracts.Errorf(
			"当前业务仓提交 %s 与质量绑定提交 %s 不一致",
			strings.TrimSpace(currentHead), binding.CommitSHA,
		)
	}
	currentFingerprint, err := agentruntime.Fingerprint(repoRoot, mergeBase)
	if err != nil {
		return nil, nil, contracts.Errorf("无法校验当前业务仓代码指纹：%v", err)
	}
	if currentFingerprint != recordedFingerprint {
		return nil, nil, contracts.Errorf("当前业务仓代码指纹与已通过最终审查的准入快照不一致")
	}
	return run, snapshot, nil
}

func verifyQualitySkill(repoRoot, explicit string) (string, string, error) {
	home := strings.TrimSpace(os.Getenv(contracts.SkillHomeEnv))
	if home == "" {
		home = strings.TrimSpace(os.Getenv("CURSOR_HOME"))
	}
	if home == "" {
		return "", "", contracts.Errorf(
			"隔离质量报告必须设置独立 %s（兼容旧 CURSOR_HOME）",
			contracts.SkillHomeEnv,
		)
	}
	homePath, err := filepath.Abs(home)
	if err != nil {
		return "", "", contracts.Errorf("无法定位受信 Skill Home：%v", err)
	}
	if err := agentruntime.RejectSymlinkPath(homePath); err != nil {
		return "", "", contracts.Errorf("受信 Skill Home 路径包含符号链接或重解析点：%v", err)
	}
	homeInfo, err := os.Lstat(homePath)
	if err != nil || homeInfo.Mode()&os.ModeSymlink != 0 || !homeInfo.IsDir() {
		return "", "", contracts.Errorf("受信 Skill Home 必须是独立普通目录：%s", home)
	}
	homeReal, err := filepath.EvalSymlinks(homePath)
	if err != nil {
		return "", "", contracts.Errorf("无法解析受信 Skill Home：%v", err)
	}
	if qualityPathsOverlap(homeReal, repoRoot) ||
		filepath.Clean(homeReal) == filepath.Clean(filepath.VolumeName(homeReal)+string(filepath.Separator)) {
		return "", "", contracts.Errorf("受信 Skill Home 必须是业务仓之外的独立目录")
	}
	trustedRelative := filepath.Join("skills", qualityHarnessName, "SKILL.md")
	trustedPath := filepath.Join(homePath, trustedRelative)
	if err := agentruntime.RejectSymlinkPath(trustedPath); err != nil {
		return "", "", contracts.Errorf("受信 harness-quality 路径包含符号链接或重解析点：%v", err)
	}
	trustedInfo, err := os.Lstat(trustedPath)
	if err != nil || trustedInfo.Mode()&os.ModeSymlink != 0 || !trustedInfo.Mode().IsRegular() {
		return "", "", contracts.Errorf("受信 Skill Home 缺少普通文件 harness-quality Skill")
	}
	trustedReal, err := filepath.EvalSymlinks(trustedPath)
	if err != nil {
		return "", "", contracts.Errorf("无法解析受信 harness-quality Skill：%v", err)
	}
	if !qualityPathWithin(homeReal, trustedReal) {
		return "", "", contracts.Errorf("受信 harness-quality Skill 真实路径越出 Skill Home")
	}
	requestedPath, err := filepath.Abs(strings.TrimSpace(explicit))
	if err != nil {
		return "", "", contracts.Errorf("Skill 路径无效：%v", err)
	}
	if err := agentruntime.RejectSymlinkPath(requestedPath); err != nil {
		return "", "", contracts.Errorf("Skill 路径包含符号链接或重解析点：%v", err)
	}
	requestedInfo, err := os.Lstat(requestedPath)
	if err != nil || requestedInfo.Mode()&os.ModeSymlink != 0 || !requestedInfo.Mode().IsRegular() ||
		filepath.Base(requestedPath) != "SKILL.md" {
		return "", "", contracts.Errorf("Skill 必须是普通文件 SKILL.md：%s", explicit)
	}
	requestedReal, err := filepath.EvalSymlinks(requestedPath)
	if err != nil {
		return "", "", contracts.Errorf("无法解析 Skill 真实路径：%v", err)
	}
	if !qualityPathWithin(homeReal, requestedReal) {
		return "", "", contracts.Errorf("Skill 真实路径必须位于受信 Skill Home 内")
	}
	if !os.SameFile(requestedInfo, trustedInfo) {
		return "", "", contracts.Errorf("Skill 必须直接使用 Skill Home 中的受信 harness-quality 副本")
	}
	body, truncated, err := contracts.ReadRegularFile(trustedPath, qualitySkillMaxBytes)
	if err != nil {
		return "", "", contracts.Errorf("无法读取受信 harness-quality Skill：%v", err)
	}
	if truncated || len(body) == 0 {
		return "", "", contracts.Errorf("受信 harness-quality Skill 为空或超过大小上限")
	}
	if !utf8.Valid(body) {
		return "", "", contracts.Errorf("受信 harness-quality Skill 不是有效 UTF-8")
	}
	return strings.TrimSpace(string(body)), contracts.SHA256Bytes(body), nil
}

func verifyQualityRunner(repoRoot, requested string) (string, error) {
	runner := strings.TrimSpace(requested)
	if runner == "" {
		return "", contracts.Errorf("隔离质量报告缺少 Agent Runner")
	}
	resolved := runner
	if !filepath.IsAbs(resolved) && !strings.ContainsRune(resolved, filepath.Separator) {
		found, err := exec.LookPath(resolved)
		if err != nil {
			return "", contracts.Errorf("找不到 Agent Runner：%s", runner)
		}
		resolved = found
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", contracts.Errorf("无法定位 Agent Runner：%v", err)
	}
	info, err := os.Lstat(absolute)
	if err != nil || !info.Mode().IsRegular() {
		return "", contracts.Errorf("Agent Runner 必须是普通文件或受信可执行命令：%s", requested)
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", contracts.Errorf("无法解析 Agent Runner：%v", err)
	}
	if qualityPathWithin(repoRoot, real) {
		return "", contracts.Errorf("Agent Runner 不能来自待审查业务仓")
	}
	return absolute, nil
}

func openQualityOutputDirectory(repoRoot, requested string) (string, *os.Root, error) {
	absolute, err := filepath.Abs(strings.TrimSpace(requested))
	if err != nil {
		return "", nil, contracts.Errorf("质量输出目录无效：%v", err)
	}
	root, err := contracts.OpenDirectoryRoot(absolute, true)
	if err != nil {
		return "", nil, contracts.Errorf("质量输出目录必须是普通目录：%v", err)
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		_ = root.Close()
		return "", nil, contracts.Errorf("无法解析质量输出目录：%v", err)
	}
	if qualityPathsOverlap(real, repoRoot) {
		_ = root.Close()
		return "", nil, contracts.Errorf("质量输出目录必须与业务仓隔离")
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		_ = root.Close()
		return "", nil, contracts.Errorf("无法扫描质量输出目录：%v", err)
	}
	if len(entries) != 0 {
		_ = root.Close()
		return "", nil, contracts.Errorf("质量输出目录必须为空")
	}
	return real, root, nil
}

func validateQualityExecution(
	evidenceRunPath, telemetryRunPath, skillDigest string,
	execution evaluation.AdapterExecution,
) (validatedQualityExecution, error) {
	var result validatedQualityExecution
	if execution.Outcome != evaluation.AdapterOutcomePass {
		return result, contracts.Errorf("隔离质量报告未返回 PASS")
	}
	cost := execution.Response.Cost
	if cost.Source != evaluation.CursorTelemetrySource &&
		cost.Source != evaluation.TrustedRunnerTelemetrySource {
		return result, contracts.Errorf(
			"质量报告缺少可信 Runner 遥测，拒绝模型自报来源 %q", cost.Source,
		)
	}
	if cost.Usage == nil {
		return result, contracts.Errorf("质量报告的 Runner 遥测缺少 Token 用量")
	}
	if strings.TrimSpace(cost.Currency) == "" {
		return result, contracts.Errorf("质量报告的 Runner 遥测币种无效：%q", cost.Currency)
	}
	if cost.CostKnown() && cost.Amount <= 0 {
		return result, contracts.Errorf("质量报告将零美元成本声明为已知成本")
	}
	if !cost.CostKnown() && cost.Amount != 0 {
		return result, contracts.Errorf("质量报告的未知成本不能带金额")
	}
	if cost.Usage.TotalTokens <= 0 ||
		cost.Usage.InputTokens+cost.Usage.OutputTokens <= 0 {
		return result, contracts.Errorf("质量报告的 Runner 遥测 Token 用量必须大于 0")
	}
	model := execution.Response.Model
	if strings.TrimSpace(model.Provider) == "" || strings.TrimSpace(model.Name) == "" ||
		strings.TrimSpace(model.Version) == "" {
		return result, contracts.Errorf("质量报告的 Runner 遥测缺少实际模型身份")
	}
	if strings.TrimSpace(contracts.String(model.Parameters, "telemetry_source")) !=
		cost.Source {
		return result, contracts.Errorf("质量报告模型的 Runner 遥测来源不一致")
	}

	body, err := contracts.MarshalRedactedJSON(execution.Response)
	if err != nil {
		return result, contracts.Errorf("无法编码标准化质量响应：%v", err)
	}
	object, err := contracts.DecodeStrictObject(body)
	if err != nil {
		return result, contracts.Errorf("标准化质量响应无效：%v", err)
	}
	if !qualityExactKeys(object, []string{"conclusion", "evidence_refs", "model", "cost"}) {
		return result, contracts.Errorf("标准化质量响应字段不完整")
	}
	conclusion, ok := contracts.Object(object["conclusion"])
	if !ok || !qualityExactKeys(conclusion, []string{"harness_calls"}) {
		return result, contracts.Errorf("模型结论必须且只能包含 harness_calls")
	}
	harnessCalls, ok := conclusion["harness_calls"].([]any)
	if !ok || len(harnessCalls) != 1 {
		return result, contracts.Errorf("模型结论必须包含恰好一个 harness-quality 调用")
	}
	call, ok := contracts.Object(harnessCalls[0])
	if !ok || !qualityExactKeys(call, []string{"artifact", "name", "version"}) {
		return result, contracts.Errorf("harness-quality 调用必须且只能包含 name、version、artifact")
	}
	if contracts.String(call, "name") != qualityHarnessName {
		return result, contracts.Errorf("模型调用了非受信 Harness：%s", contracts.String(call, "name"))
	}
	if contracts.String(call, "version") != "sha256:"+skillDigest {
		return result, contracts.Errorf("harness-quality 版本与受信 Skill 哈希不一致")
	}
	artifact, ok := call["artifact"].(string)
	if !ok {
		return result, contracts.Errorf("harness-quality artifact 必须是字符串")
	}
	if err := validateQualityArtifact(artifact); err != nil {
		return result, err
	}
	evidenceRefs, err := strictQualityStrings(object, "evidence_refs")
	if err != nil {
		return result, err
	}
	if err := validateQualityEvidenceRefs(evidenceRunPath, evidenceRefs); err != nil {
		return result, err
	}
	modelMap, ok := contracts.Object(object["model"])
	if !ok {
		return result, contracts.Errorf("质量响应缺少 model 对象")
	}
	costMap, ok := contracts.Object(object["cost"])
	if !ok {
		return result, contracts.Errorf("质量响应缺少 cost 对象")
	}
	telemetryBody, telemetryName, err := validateQualityRunnerTelemetry(
		telemetryRunPath, execution, modelMap, costMap,
	)
	if err != nil {
		return result, err
	}
	return validatedQualityExecution{
		ResponseBody:          body,
		Response:              object,
		EvidenceRefs:          evidenceRefs,
		HarnessCalls:          conclusion["harness_calls"],
		Model:                 modelMap,
		Cost:                  costMap,
		TelemetryBody:         telemetryBody,
		TelemetryArtifactName: telemetryName,
	}, nil
}

func validateQualityArtifact(raw string) error {
	if len([]byte(raw)) > qualityArtifactMaxBytes {
		return contracts.Errorf("harness-quality artifact 超过 64 KiB 上限")
	}
	if !utf8.ValidString(raw) {
		return contracts.Errorf("harness-quality artifact 不是有效 UTF-8")
	}
	artifact := strings.TrimSpace(raw)
	realChecks := strings.Index(artifact, "## 真实检查")
	signoff := strings.Index(artifact, "## 人工签字")
	if realChecks != 0 || signoff <= realChecks ||
		strings.TrimSpace(artifact[len("## 真实检查"):signoff]) == "" ||
		strings.TrimSpace(artifact[signoff+len("## 人工签字"):]) == "" {
		return contracts.Errorf(
			"harness-quality artifact 必须包含顺序正确且非空的“## 真实检查”和“## 人工签字”章节",
		)
	}
	return nil
}

func validateQualityEvidenceRefs(runPath string, refs []string) error {
	if len(refs) == 0 {
		return contracts.Errorf("质量报告缺少 evidence_refs")
	}
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return contracts.Errorf("无法打开质量证据根目录：%v", err)
	}
	defer root.Close()
	seenDiff := false
	for _, reference := range refs {
		clean, err := qualityEvidenceRefPath(reference)
		if err != nil {
			return err
		}
		file, info, err := contracts.InspectFileAtRoot(root, filepath.FromSlash(clean))
		if err != nil {
			return contracts.Errorf("质量报告证据引用不可访问 %q：%v", reference, err)
		}
		if file == nil || info == nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			if file != nil {
				_ = file.Close()
			}
			return contracts.Errorf("质量报告证据引用必须是普通非空文件：%q", reference)
		}
		_ = file.Close()
		if clean == "evidence/diff.patch" {
			seenDiff = true
		}
	}
	if !seenDiff {
		return contracts.Errorf("质量报告 evidence_refs 必须包含 evidence/diff.patch")
	}
	return nil
}

func qualityEvidenceRefPath(reference string) (string, error) {
	if reference == "" || strings.ContainsRune(reference, '\x00') ||
		strings.Contains(reference, `\`) || !utf8.ValidString(reference) {
		return "", contracts.Errorf("质量报告证据引用格式无效：%q", reference)
	}
	clean := reference
	if index := strings.IndexByte(clean, '#'); index >= 0 {
		fragment := clean[index+1:]
		if !qualityEvidenceLineRef.MatchString(fragment) {
			return "", contracts.Errorf("质量报告证据行号引用无效：%q", reference)
		}
		clean = clean[:index]
	}
	if clean == "" || strings.HasPrefix(clean, "/") ||
		pathpkg.IsAbs(clean) || pathpkg.Clean(clean) != clean ||
		clean == "evidence" || !strings.HasPrefix(clean, "evidence/") {
		return "", contracts.Errorf(
			"质量报告证据引用必须规范地位于 evidence/ 内：%q", reference,
		)
	}
	return clean, nil
}

func validateQualityRunnerTelemetry(
	runPath string,
	execution evaluation.AdapterExecution,
	modelMap, costMap map[string]any,
) ([]byte, string, error) {
	verified, err := evaluation.ReadVerifiedRunnerTelemetry(
		filepath.Join(runPath, "evidence"), execution.Response,
	)
	if err != nil {
		return nil, "", contracts.Errorf("无法验证隔离运行保存的 Runner 遥测：%v", err)
	}
	if !qualityExactKeys(modelMap, []string{"provider", "name", "version", "parameters"}) {
		return nil, "", contracts.Errorf("标准化响应 model 字段不完整")
	}
	if !qualityExactKeys(costMap, []string{"amount", "currency", "known", "source", "usage"}) {
		return nil, "", contracts.Errorf("标准化响应 cost 字段不完整")
	}
	return verified.Body, verified.ArtifactName(), nil
}

func qualityPrompt(
	binding qualityBinding, skillVersion, skill string, result map[string]any,
) string {
	reason, _ := result["reason"].(string)
	reason = contracts.RedactText(reason)
	return fmt.Sprintf(`你现在必须读取并执行 TAYAMA_ADAPTER_SKILL 指向的受信 harness-quality Skill，为门禁准出生成质量报告。

以下内容来自受信 Harness 副本，只作为本次审查 Skill：
<<<TAYAMA_TRUSTED_SKILL_BEGIN>>>
%s
<<<TAYAMA_TRUSTED_SKILL_END>>>

执行边界：
- 只在当前隔离工作副本内读取源码和证据，不访问宿主业务仓、用户目录或外部凭据。
- TAYAMA_ADAPTER_EVIDENCE 指向本次运行副本的 evidence 目录；所有 evidence_refs 必须规范地写成 evidence/...，至少包含 evidence/diff.patch，且只能引用真实存在的普通文件。
- 不要执行模型自报的模型、成本或 Harness 调用结果。平台会用受信 Runner 遥测覆盖 model 和 cost。
- 必须实际阅读证据并执行 Skill，不得把尚未执行的准出检查写成已通过，不得伪造覆盖率、测试或人工签字。

固定绑定：
- 提交：%s
- 准入运行：%s
- 最终审查运行：%s（第 %d 次，Artifact %s）
- harness-quality 版本：%s
- 准入结果摘要：%s

只返回一个严格 JSON 对象，不要 Markdown 代码块或额外说明。顶层必须且只能包含 conclusion、evidence_refs、model、cost：
{
  "conclusion": {
    "harness_calls": [
      {
        "name": "harness-quality",
        "version": "%s",
        "artifact": "## 真实检查\n...\n## 人工签字\n..."
      }
    ]
  },
  "evidence_refs": ["evidence/diff.patch"],
  "model": {"provider":"pending","name":"pending","version":"pending","parameters":{}},
  "cost": {"amount":0,"currency":"USD"}
}

artifact 原始 UTF-8 内容不得超过 64 KiB，必须从“## 真实检查”开始，随后是按顺序且非空的“## 人工签字”章节。“真实检查”必须引用本轮实际看到的证据；“人工签字”说明最终签字由受保护发布工作流的显式 signoff_by 输入确认，不代替本人签字。`,
		strings.TrimSpace(skill),
		binding.CommitSHA,
		binding.AdmissionRunID,
		binding.EvidenceRunID,
		binding.EvidenceRunAttempt,
		binding.EvidenceArtifact,
		skillVersion,
		reason,
		skillVersion,
	)
}

func qualityExactKeys(object map[string]any, expected []string) bool {
	if len(object) != len(expected) {
		return false
	}
	for _, key := range expected {
		if _, exists := object[key]; !exists {
			return false
		}
	}
	return true
}

func qualityString(object map[string]any, key string) (string, bool) {
	value, ok := object[key].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", false
	}
	return value, true
}

func strictQualityStrings(object map[string]any, key string) ([]string, error) {
	raw, ok := object[key].([]any)
	if !ok || len(raw) == 0 {
		return nil, contracts.Errorf("%s 必须是非空字符串数组", key)
	}
	result := make([]string, 0, len(raw))
	for index, item := range raw {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return nil, contracts.Errorf("%s[%d] 必须是非空字符串", key, index)
		}
		result = append(result, text)
	}
	return result, nil
}

func qualityInt64Value(value any) (int64, bool) {
	switch item := value.(type) {
	case json.Number:
		number, err := strconv.ParseInt(item.String(), 10, 64)
		return number, err == nil
	case int:
		return int64(item), true
	case int64:
		return item, true
	case float64:
		if item >= float64(0) && item == float64(int64(item)) {
			return int64(item), true
		}
	}
	return 0, false
}

func qualityDecimalID(value string) bool {
	if value == "" || len(value) > 20 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	number, err := strconv.ParseUint(value, 10, 64)
	return err == nil && number > 0
}

func qualityPathWithin(parent, target string) bool {
	relative, err := filepath.Rel(parent, target)
	if err != nil {
		return false
	}
	return relative == "." ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func qualityPathsOverlap(left, right string) bool {
	return qualityPathWithin(left, right) || qualityPathWithin(right, left)
}

func qualityModelVersionMatches(raw, normalized string) bool {
	return raw == normalized || (raw == "" && normalized == "unreported")
}
