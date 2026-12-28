package release

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

const ReleaseSchemaVersion = 1

var releaseVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type ReleaseArtifacts struct {
	Executable   string `json:"executable"`
	Binary       string `json:"binary"`
	BinarySHA256 string `json:"binary_sha256"`
	Skill        string `json:"skill"`
	SkillSHA256  string `json:"skill_sha256"`
}

type ReleaseRecord struct {
	SchemaVersion         int                         `json:"schema_version"`
	Agent                 string                      `json:"agent"`
	Version               string                      `json:"version"`
	PublishedAt           string                      `json:"published_at"`
	PreviousVersion       string                      `json:"previous_version,omitempty"`
	Runtime               map[string]any              `json:"runtime"`
	ScorerVersion         string                      `json:"scorer_version"`
	DatasetHash           string                      `json:"dataset_hash"`
	Artifacts             ReleaseArtifacts            `json:"artifacts"`
	CandidateReport       string                      `json:"candidate_report"`
	CandidateReportSHA256 string                      `json:"candidate_report_sha256"`
	BaselineReport        string                      `json:"baseline_report,omitempty"`
	BaselineReportSHA256  string                      `json:"baseline_report_sha256,omitempty"`
	Compare               *evaluation.BacktestCompare `json:"compare,omitempty"`
	Total                 int                         `json:"total"`
	Passed                int                         `json:"passed"`
	ScoredRuns            int                         `json:"scored_runs"`
	MeanScore             float64                     `json:"mean_score"`
}

type ReleaseState struct {
	SchemaVersion  int    `json:"schema_version"`
	Agent          string `json:"agent"`
	Current        string `json:"current"`
	Previous       string `json:"previous,omitempty"`
	UpdatedAt      string `json:"updated_at"`
	ActiveBinary   string `json:"active_binary"`
	ActiveLauncher string `json:"active_launcher"`
	ActiveSkill    string `json:"active_skill"`
}

type activeTransaction struct {
	SchemaVersion int    `json:"schema_version"`
	Agent         string `json:"agent"`
	TargetVersion string `json:"target_version"`
	Stage         string `json:"stage"`
	Backup        string `json:"backup,omitempty"`
	HadActive     bool   `json:"had_active"`
}

func DefaultReleaseRoot(agent string) (string, error) {
	if err := validateReleaseAgent(agent); err != nil {
		return "", err
	}
	if explicit := strings.TrimSpace(os.Getenv("TAYAMA_RELEASE_DIR")); explicit != "" {
		absolute, err := filepath.Abs(explicit)
		if err != nil {
			return "", contracts.Errorf("发布目录无效：%v", err)
		}
		return absolute, nil
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return "", contracts.Errorf("无法定位用户配置目录：%v", err)
	}
	return filepath.Join(config, "TayamaAgent", "releases", agent), nil
}

// CurrentBinary returns the digest-verified binary selected by the default
// release state after recovering an interrupted activation.
func CurrentBinary(agent string) (string, error) {
	root, err := DefaultReleaseRoot(agent)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(root); err != nil {
		return "", err
	}
	lock, err := contracts.AcquireFileLock(filepath.Join(root, ".release.lock"), 10*time.Second)
	if err != nil {
		return "", contracts.Errorf("无法锁定发布目录：%v", err)
	}
	defer lock.Release()
	releaseRoot, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return "", contracts.Errorf("无法打开发布目录：%v", err)
	}
	defer releaseRoot.Close()
	if err := recoverActivationAtRoot(releaseRoot, root, agent); err != nil {
		return "", err
	}
	state, err := readReleaseStateAtRoot(releaseRoot, agent)
	if err != nil {
		return "", err
	}
	record, err := readReleaseRecordAtRoot(releaseRoot, root, agent, state.Current)
	if err != nil {
		return "", err
	}
	relative := filepath.ToSlash(filepath.Join(
		"active",
		releaseActiveBinaryName(agent, record.Version, record.Artifacts.Binary),
	))
	if state.ActiveBinary != relative {
		return "", contracts.Errorf("发布状态中的活动二进制与当前版本不一致")
	}
	if err := verifyFileDigestAtRoot(releaseRoot, relative, record.Artifacts.BinarySHA256); err != nil {
		return "", contracts.Errorf("当前活动二进制校验失败：%v", err)
	}
	return filepath.Join(root, filepath.FromSlash(relative)), nil
}

func PublishRelease(root, agent, version, skillFile, candidatePath, baselinePath string) (ReleaseRecord, error) {
	return agentruntime.WithRunReferenceLock(func() (ReleaseRecord, error) {
		return publishRelease(root, agent, version, skillFile, candidatePath, baselinePath)
	})
}

func publishRelease(root, agent, version, skillFile, candidatePath, baselinePath string) (ReleaseRecord, error) {
	var record ReleaseRecord
	if err := validateReleaseArgs(root, agent, version); err != nil {
		return record, err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return record, contracts.Errorf("发布目录无效：%v", err)
	}
	lock, err := contracts.AcquireFileLock(filepath.Join(root, ".release.lock"), 10*time.Second)
	if err != nil {
		return record, contracts.Errorf("无法锁定发布目录：%v", err)
	}
	defer lock.Release()
	releaseRoot, err := contracts.OpenDirectoryRoot(root, true)
	if err != nil {
		return record, contracts.Errorf("无法打开发布目录：%v", err)
	}
	defer releaseRoot.Close()
	if err := recoverActivationAtRoot(releaseRoot, root, agent); err != nil {
		return record, err
	}
	if _, err := releaseRoot.Lstat(filepath.Join("versions", version)); err == nil {
		return record, contracts.Errorf("版本已存在：%s", version)
	} else if !os.IsNotExist(err) {
		return record, err
	}
	candidatePath, err = filepath.Abs(candidatePath)
	if err != nil {
		return record, err
	}
	candidateDigest, err := verifiedHistoryReport(agent, candidatePath)
	if err != nil {
		return record, err
	}
	candidate, err := readBacktestReport(candidatePath)
	if err != nil {
		return record, err
	}
	if err := validateReleaseCandidate(agent, candidate); err != nil {
		return record, err
	}

	state, stateErr := readReleaseStateAtRoot(releaseRoot, agent)
	if stateErr != nil && !os.IsNotExist(stateErr) {
		return record, stateErr
	}
	previous := state.Current
	selectedBaseline := strings.TrimSpace(baselinePath)
	baselineFromPrevious := false
	if selectedBaseline == "" && previous != "" {
		previousRecord, err := readReleaseRecordAtRoot(releaseRoot, root, agent, previous)
		if err != nil {
			return record, err
		}
		selectedBaseline = filepath.Join(root, "versions", previous, previousRecord.CandidateReport)
		baselineFromPrevious = true
	}
	var baseline evaluation.BacktestReport
	hasBaseline := selectedBaseline != ""
	baselineDigest := ""
	if hasBaseline {
		selectedBaseline, err = filepath.Abs(selectedBaseline)
		if err != nil {
			return record, err
		}
		if baselineFromPrevious {
			baselineDigest, err = evaluation.VerifySavedBacktestReport(selectedBaseline)
		} else {
			baselineDigest, err = verifiedHistoryReport(agent, selectedBaseline)
		}
		if err != nil {
			return record, contracts.Errorf("基线回测报告不可信：%v", err)
		}
		baseline, err = readBacktestReport(selectedBaseline)
		if err != nil {
			return record, err
		}
		if baseline.Mode != "real" || !baseline.QualityEligible || baseline.ScoredRuns == 0 {
			return record, contracts.Errorf("基线报告不是真实 Agent 质量回测")
		}
		if err := evaluation.AttachBacktestBaseline(&candidate, selectedBaseline); err != nil {
			return record, err
		}
		if problems := releaseModelRegressions(candidate, baseline); len(problems) > 0 {
			return record, contracts.Errorf("模型变化阻止发布：%s", strings.Join(problems, "；"))
		}
		if problems := releaseRegressions(candidate.Compare); len(problems) > 0 {
			return record, contracts.Errorf("回归阻止发布：%s", strings.Join(problems, "；"))
		}
	}

	skillPath, err := evaluation.ResolveSkillFile(skillFile, agent+"-agent")
	if err != nil {
		return record, err
	}
	reportSkillHash, _ := candidate.Runtime["skill_hash"].(string)
	actualSkillHash, err := contracts.FileSHA256(skillPath)
	if err != nil {
		return record, contracts.Errorf("无法计算 Skill 哈希：%v", err)
	}
	if reportSkillHash == "" || reportSkillHash != actualSkillHash {
		return record, contracts.Errorf("当前 Skill 与回测报告记录的 skill_hash 不一致")
	}
	executable, err := os.Executable()
	if err != nil {
		return record, contracts.Errorf("无法定位当前二进制：%v", err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return record, err
	}
	binaryHash, err := contracts.FileSHA256(executable)
	if err != nil {
		return record, contracts.Errorf("无法计算二进制哈希：%v", err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = contracts.RemoveAllAtRoot(releaseRoot, filepath.Join("versions", version))
			_ = contracts.RemoveFileAtRoot(releaseRoot, filepath.Join("records", version+".json"))
		}
	}()
	binaryName := releaseBinaryName(agent, executable)
	if err := publishStagedVersionAtRoot(releaseRoot, root, version, func(stageRoot string) error {
		if err := os.MkdirAll(filepath.Join(stageRoot, "reports"), 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(stageRoot, "artifacts"), 0o755); err != nil {
			return err
		}
		candidateTarget := filepath.Join(stageRoot, "reports", "candidate.json")
		if err := copyReleaseFile(candidatePath, candidateTarget); err != nil {
			return err
		}
		if err := copyReleaseFile(candidatePath+".sha256", candidateTarget+".sha256"); err != nil {
			return err
		}
		if hasBaseline {
			baselineTarget := filepath.Join(stageRoot, "reports", "baseline.json")
			if err := copyReleaseFile(selectedBaseline, baselineTarget); err != nil {
				return err
			}
			if err := copyReleaseFile(selectedBaseline+".sha256", baselineTarget+".sha256"); err != nil {
				return err
			}
		}
		binaryTarget := filepath.Join(stageRoot, "artifacts", binaryName)
		if err := copyReleaseFile(executable, binaryTarget); err != nil {
			return err
		}
		if err := copyReleaseFile(skillPath, filepath.Join(stageRoot, "artifacts", "SKILL.md")); err != nil {
			return err
		}
		record = ReleaseRecord{
			SchemaVersion: ReleaseSchemaVersion, Agent: agent, Version: version,
			PublishedAt: contracts.NowISO(), PreviousVersion: previous,
			Runtime: copyRuntime(candidate.Runtime), ScorerVersion: candidate.ScorerVersion,
			DatasetHash: candidate.DatasetHash,
			Artifacts: ReleaseArtifacts{
				Executable: executable, Binary: "artifacts/" + binaryName,
				BinarySHA256: binaryHash, Skill: "artifacts/SKILL.md",
				SkillSHA256: actualSkillHash,
			},
			CandidateReport:       "reports/candidate.json",
			CandidateReportSHA256: candidateDigest,
			Compare:               candidate.Compare,
			Total:                 candidate.Total, Passed: candidate.Passed,
			ScoredRuns: candidate.ScoredRuns, MeanScore: candidate.MeanScore,
		}
		if hasBaseline {
			record.BaselineReport = "reports/baseline.json"
			record.BaselineReportSHA256 = baselineDigest
		}
		if err := contracts.WriteJSON(filepath.Join(stageRoot, "release.json"), record); err != nil {
			return err
		}
		if err := contracts.WriteIntegrityManifest(stageRoot); err != nil {
			return err
		}
		return verifyReleaseVersionAt(stageRoot, record)
	}); err != nil {
		return record, err
	}
	if err := writeReleaseJSONAtRoot(releaseRoot, filepath.Join("records", version+".json"), record); err != nil {
		return record, err
	}
	finalize, err := activateReleaseAtRoot(releaseRoot, root, agent, record)
	if err != nil {
		return record, err
	}
	next := ReleaseState{
		SchemaVersion: ReleaseSchemaVersion, Agent: agent, Current: version,
		Previous: previous, UpdatedAt: contracts.NowISO(),
		ActiveBinary: filepath.ToSlash(filepath.Join("active",
			releaseActiveBinaryName(agent, version, binaryName))),
		ActiveLauncher: filepath.ToSlash(filepath.Join("active", releaseLauncherName(agent))),
		ActiveSkill:    filepath.ToSlash(filepath.Join("active", "skills", agent+"-agent", "SKILL.md")),
	}
	if err := writeReleaseJSONAtRoot(releaseRoot, "state.json", next); err != nil {
		if rollbackErr := finalize(false); rollbackErr != nil {
			return record, contracts.Errorf("写入发布状态失败：%v；恢复旧活动版本失败：%v", err, rollbackErr)
		}
		return record, err
	}
	committed = true
	if err := finalize(true); err != nil {
		return record, contracts.Errorf("发布已切换但清理事务失败：%v", err)
	}
	return record, nil
}

func RollbackRelease(root, agent, target string) (ReleaseState, error) {
	var state ReleaseState
	if err := validateReleaseAgent(agent); err != nil {
		return state, err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return state, err
	}
	lock, err := contracts.AcquireFileLock(filepath.Join(root, ".release.lock"), 10*time.Second)
	if err != nil {
		return state, contracts.Errorf("无法锁定发布目录：%v", err)
	}
	defer lock.Release()
	releaseRoot, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return state, contracts.Errorf("无法打开发布目录：%v", err)
	}
	defer releaseRoot.Close()
	if err := recoverActivationAtRoot(releaseRoot, root, agent); err != nil {
		return state, err
	}
	current, err := readReleaseStateAtRoot(releaseRoot, agent)
	if err != nil {
		return state, err
	}
	if strings.TrimSpace(target) == "" {
		target = current.Previous
	}
	if target == "" {
		return state, contracts.Errorf("没有可回退的上一版本")
	}
	if !releaseVersionPattern.MatchString(target) {
		return state, contracts.Errorf("目标版本格式不正确：%s", target)
	}
	record, err := readReleaseRecordAtRoot(releaseRoot, root, agent, target)
	if err != nil {
		return state, err
	}
	finalize, err := activateReleaseAtRoot(releaseRoot, root, agent, record)
	if err != nil {
		return state, err
	}
	state = ReleaseState{
		SchemaVersion: ReleaseSchemaVersion, Agent: agent, Current: target,
		Previous: current.Current, UpdatedAt: contracts.NowISO(),
		ActiveBinary: filepath.ToSlash(filepath.Join("active",
			releaseActiveBinaryName(agent, target, record.Artifacts.Binary))),
		ActiveLauncher: filepath.ToSlash(filepath.Join("active", releaseLauncherName(agent))),
		ActiveSkill:    filepath.ToSlash(filepath.Join("active", "skills", agent+"-agent", "SKILL.md")),
	}
	if err := writeReleaseJSONAtRoot(releaseRoot, "state.json", state); err != nil {
		if rollbackErr := finalize(false); rollbackErr != nil {
			return state, contracts.Errorf("写入回退状态失败：%v；恢复旧活动版本失败：%v", err, rollbackErr)
		}
		return state, err
	}
	if err := finalize(true); err != nil {
		return state, contracts.Errorf("回退已切换但清理事务失败：%v", err)
	}
	return state, nil
}

func validateReleaseArgs(root, agent, version string) error {
	if strings.TrimSpace(root) == "" {
		return contracts.Errorf("缺少发布目录")
	}
	if err := validateReleaseAgent(agent); err != nil {
		return err
	}
	if !releaseVersionPattern.MatchString(version) {
		return contracts.Errorf("版本格式不正确：%s", version)
	}
	return nil
}

func validateReleaseAgent(agent string) error {
	if agent != "diagnose" && agent != "gate" {
		return contracts.Errorf("发布 Agent 必须是 diagnose 或 gate")
	}
	return nil
}

func validateReleaseCandidate(agent string, report evaluation.BacktestReport) error {
	if report.Agent != agent || report.Mode != "real" || !report.QualityEligible {
		return contracts.Errorf("发布候选必须是该 Agent 的真实质量回测")
	}
	if report.Total == 0 || report.Passed != report.Total || report.Failed > 0 ||
		report.NotRun > 0 || report.Partial > 0 || report.BudgetExceeded > 0 || report.Aborted {
		return contracts.Errorf("真实回归仍有失败、未运行或不完整结果")
	}
	if report.ScoredRuns == 0 || report.MeanScore != 1 {
		return contracts.Errorf("真实回归平均分必须为 1")
	}
	for _, key := range []string{"agent_version", "rules_version", "skill_hash"} {
		value, _ := report.Runtime[key].(string)
		if strings.TrimSpace(value) == "" || value == "dev" || value == "unpackaged" {
			return contracts.Errorf("回测报告缺少可发布版本字段：%s", key)
		}
	}
	return nil
}

func verifiedHistoryReport(agent, path string) (string, error) {
	historyRoot, err := evaluation.DefaultHistoryRoot(agent)
	if err != nil {
		return "", err
	}
	within, err := pathWithinDirectory(historyRoot, path)
	if err != nil {
		return "", err
	}
	if !within {
		return "", contracts.Errorf("发布候选和基线必须来自该 Agent 的不可变回测历史目录")
	}
	digest, err := evaluation.VerifySavedBacktestReport(path)
	if err != nil {
		return "", err
	}
	return digest, nil
}

func pathWithinDirectory(directory, path string) (bool, error) {
	root, err := filepath.Abs(directory)
	if err != nil {
		return false, err
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(root); resolveErr == nil {
		root = resolved
	}
	if resolved, resolveErr := filepath.EvalSymlinks(target); resolveErr == nil {
		target = resolved
	}
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return false, err
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)), nil
}

func verifyReleaseVersion(root string, record ReleaseRecord) error {
	versionRoot := filepath.Join(root, "versions", record.Version)
	return verifyReleaseVersionAt(versionRoot, record)
}

func verifyReleaseVersionAt(versionRoot string, record ReleaseRecord) error {
	directory, err := contracts.OpenDirectoryRoot(versionRoot, false)
	if err != nil {
		return contracts.Errorf("发布版本目录无效：%v", err)
	}
	defer directory.Close()
	return verifyReleaseVersionAtRoot(directory, versionRoot, record)
}

func verifyReleaseVersionAtRoot(directory *os.Root, versionRoot string, record ReleaseRecord) error {
	if err := contracts.VerifyIntegrityManifest(versionRoot); err != nil {
		return contracts.Errorf("发布版本完整性校验失败：%v", err)
	}
	embedded, err := readReleaseRecordFileAtRoot(directory, "release.json")
	if err != nil {
		return err
	}
	expected, _ := json.Marshal(record)
	actual, _ := json.Marshal(embedded)
	if !bytes.Equal(expected, actual) {
		return contracts.Errorf("发布记录与受保护版本记录不一致")
	}
	binaryRelative, err := versionArtifactRelative(embedded.Artifacts.Binary)
	if err != nil {
		return err
	}
	if err := verifyFileDigestAtRoot(directory, binaryRelative, embedded.Artifacts.BinarySHA256); err != nil {
		return contracts.Errorf("发布二进制校验失败：%v", err)
	}
	skillRelative, err := versionArtifactRelative(embedded.Artifacts.Skill)
	if err != nil {
		return err
	}
	if err := verifyFileDigestAtRoot(directory, skillRelative, embedded.Artifacts.SkillSHA256); err != nil {
		return contracts.Errorf("发布 Skill 校验失败：%v", err)
	}
	candidateRelative, err := versionArtifactRelative(embedded.CandidateReport)
	if err != nil {
		return err
	}
	candidatePath := filepath.Join(versionRoot, filepath.FromSlash(candidateRelative))
	candidateDigest, err := evaluation.VerifySavedBacktestReport(candidatePath)
	if err != nil || candidateDigest != embedded.CandidateReportSHA256 {
		return contracts.Errorf("发布候选回测报告校验失败")
	}
	if embedded.BaselineReport != "" {
		baselineRelative, pathErr := versionArtifactRelative(embedded.BaselineReport)
		if pathErr != nil {
			return pathErr
		}
		baselinePath := filepath.Join(versionRoot, filepath.FromSlash(baselineRelative))
		baselineDigest, digestErr := evaluation.VerifySavedBacktestReport(baselinePath)
		if digestErr != nil || baselineDigest != embedded.BaselineReportSHA256 {
			return contracts.Errorf("发布基线回测报告校验失败")
		}
	}
	return nil
}

func publishStagedVersion(root, version string, build func(string) error) error {
	directory, err := contracts.OpenDirectoryRoot(root, true)
	if err != nil {
		return err
	}
	defer directory.Close()
	return publishStagedVersionAtRoot(directory, root, version, build)
}

func publishStagedVersionAtRoot(directory *os.Root, root, version string, build func(string) error) error {
	versionsRelative := "versions"
	if err := contracts.MkdirAllAtRoot(directory, versionsRelative, 0o755); err != nil {
		return err
	}
	finalRelative := filepath.Join(versionsRelative, version)
	if _, err := directory.Lstat(finalRelative); err == nil {
		return contracts.Errorf("版本已存在：%s", version)
	} else if !os.IsNotExist(err) {
		return err
	}
	prefix := ".version-" + version + "-stage-"
	entries, err := fs.ReadDir(directory.FS(), versionsRelative)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			if err := contracts.RemoveAllAtRoot(directory, filepath.Join(versionsRelative, entry.Name())); err != nil {
				return contracts.Errorf("无法清理废弃的发布暂存目录：%v", err)
			}
		}
	}
	stageRelative, err := contracts.MkdirTempAtRoot(directory, versionsRelative, prefix)
	if err != nil {
		return err
	}
	stage := filepath.Join(root, stageRelative)
	defer func() {
		if stage != "" {
			_ = contracts.RemoveAllAtRoot(directory, stageRelative)
		}
	}()
	if err := build(stage); err != nil {
		return err
	}
	if err := contracts.ReplaceFileAtRoot(directory, stageRelative, finalRelative); err != nil {
		return contracts.Errorf("无法提交发布版本目录：%v", err)
	}
	stage = ""
	return nil
}

func versionArtifactRelative(relative string) (string, error) {
	native := filepath.FromSlash(relative)
	if native == "" || filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", contracts.Errorf("发布版本文件路径无效：%s", relative)
	}
	clean := filepath.Clean(native)
	if clean == "." || clean == ".." ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) ||
		clean != native {
		return "", contracts.Errorf("发布版本文件越出版本目录：%s", relative)
	}
	return clean, nil
}

func verifyFileDigest(path, expected string) error {
	actual, err := contracts.FileSHA256(path)
	if err != nil {
		return err
	}
	if expected == "" || actual != expected {
		return contracts.Errorf("文件摘要不一致：%s", filepath.Base(path))
	}
	return nil
}

func verifyFileDigestAtRoot(directory *os.Root, relative, expected string) error {
	actual, err := contracts.FileSHA256AtRoot(directory, relative)
	if err != nil {
		return err
	}
	if expected == "" || actual != expected {
		return contracts.Errorf("文件摘要不一致：%s", filepath.Base(relative))
	}
	return nil
}

func releaseRegressions(compare *evaluation.BacktestCompare) []string {
	if compare == nil {
		return nil
	}
	problems := []string{}
	if len(compare.Regressed) > 0 {
		problems = append(problems, "新增失败 Case："+strings.Join(compare.Regressed, "、"))
	}
	if len(compare.Removed) > 0 {
		problems = append(problems, "移除 Case："+strings.Join(compare.Removed, "、"))
	}
	for _, item := range compare.ScoreChanges {
		if item.Delta < 0 || item.CurrentSuccessRate < item.BaselineSuccessRate {
			problems = append(problems, "质量下降："+item.Name)
		}
	}
	return problems
}

func releaseModelRegressions(
	candidate evaluation.BacktestReport,
	baseline evaluation.BacktestReport,
) []string {
	problems := []string{}
	for _, check := range []struct {
		label  string
		grader bool
	}{
		{label: "前置模型"},
		{label: "评分模型", grader: true},
	} {
		candidateModels := releaseModelIdentities(candidate, check.grader)
		baselineModels := releaseModelIdentities(baseline, check.grader)
		if len(candidateModels) == 0 ||
			strings.Join(candidateModels, "\n") != strings.Join(baselineModels, "\n") {
			problems = append(problems, check.label+"与基线不一致或缺失")
		}
	}
	return problems
}

func releaseModelIdentities(report evaluation.BacktestReport, grader bool) []string {
	identities := map[string]bool{}
	for _, item := range report.Cases {
		model := item.Model
		if grader {
			model = item.GraderModel
		}
		if model == nil ||
			strings.TrimSpace(model.Provider) == "" ||
			strings.TrimSpace(model.Name) == "" ||
			strings.TrimSpace(model.Version) == "" {
			continue
		}
		body, err := json.Marshal(struct {
			Provider   string         `json:"provider"`
			Name       string         `json:"name"`
			Version    string         `json:"version"`
			Parameters map[string]any `json:"parameters"`
		}{
			Provider: model.Provider, Name: model.Name, Version: model.Version,
			Parameters: model.Parameters,
		})
		if err == nil {
			identities[string(body)] = true
		}
	}
	result := make([]string, 0, len(identities))
	for identity := range identities {
		result = append(result, identity)
	}
	sort.Strings(result)
	return result
}

func readBacktestReport(path string) (evaluation.BacktestReport, error) {
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(path), false)
	if err != nil {
		return evaluation.BacktestReport{}, contracts.Errorf("无法打开回测报告目录：%v", err)
	}
	defer directory.Close()
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory,
		filepath.Base(path),
		64<<20,
	)
	if err != nil {
		return evaluation.BacktestReport{}, contracts.Errorf("无法读取回测报告：%v", err)
	}
	if truncated {
		return evaluation.BacktestReport{}, contracts.Errorf("回测报告超过大小上限")
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var report evaluation.BacktestReport
	if err := json.Unmarshal(data, &report); err != nil {
		return report, contracts.Errorf("无法解析回测报告：%v", err)
	}
	return report, nil
}

func readReleaseState(root, agent string) (ReleaseState, error) {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return ReleaseState{}, err
	}
	defer directory.Close()
	return readReleaseStateAtRoot(directory, agent)
}

func readReleaseStateAtRoot(directory *os.Root, agent string) (ReleaseState, error) {
	data, truncated, err := contracts.ReadRegularFileAtRoot(directory, "state.json", 4<<20)
	if err != nil {
		return ReleaseState{}, err
	}
	if truncated {
		return ReleaseState{}, contracts.Errorf("发布状态超过大小上限")
	}
	var state ReleaseState
	if err := json.Unmarshal(data, &state); err != nil {
		return state, contracts.Errorf("发布状态无效：%v", err)
	}
	if state.Agent != agent || state.Current == "" {
		return state, contracts.Errorf("发布状态不属于 %s 或缺少当前版本", agent)
	}
	return state, nil
}

func readReleaseRecord(root, agent, version string) (ReleaseRecord, error) {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return ReleaseRecord{}, err
	}
	defer directory.Close()
	return readReleaseRecordAtRoot(directory, root, agent, version)
}

func readReleaseRecordAtRoot(directory *os.Root, root, agent, version string) (ReleaseRecord, error) {
	record, err := readReleaseRecordFileAtRoot(
		directory,
		filepath.Join("versions", version, "release.json"),
	)
	if err != nil {
		return record, contracts.Errorf("找不到受保护的发布记录 %s：%v", version, err)
	}
	if record.Agent != agent || record.Version != version {
		return record, contracts.Errorf("发布记录与目标版本不一致")
	}
	versionDirectory, versionErr := contracts.OpenChildDirectoryAtRoot(
		directory,
		filepath.Join("versions", version),
	)
	if versionErr != nil {
		return record, contracts.Errorf("发布版本目录无效：%v", versionErr)
	}
	verifyErr := verifyReleaseVersionAtRoot(
		versionDirectory,
		filepath.Join(root, "versions", version),
		record,
	)
	_ = versionDirectory.Close()
	if verifyErr != nil {
		return record, verifyErr
	}
	published, publishErr := readReleaseRecordFileAtRoot(
		directory,
		filepath.Join("records", version+".json"),
	)
	if publishErr != nil {
		return record, publishErr
	}
	expected, _ := json.Marshal(record)
	actual, _ := json.Marshal(published)
	if !bytes.Equal(expected, actual) {
		return record, contracts.Errorf("发布目录记录与受保护版本记录不一致")
	}
	return record, nil
}

func readReleaseRecordFile(path string) (ReleaseRecord, error) {
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(path), false)
	if err != nil {
		return ReleaseRecord{}, err
	}
	defer directory.Close()
	return readReleaseRecordFileAtRoot(directory, filepath.Base(path))
}

func readReleaseRecordFileAtRoot(directory *os.Root, relative string) (ReleaseRecord, error) {
	data, truncated, err := contracts.ReadRegularFileAtRoot(directory, relative, 8<<20)
	if err != nil {
		return ReleaseRecord{}, err
	}
	if truncated {
		return ReleaseRecord{}, contracts.Errorf("发布记录超过大小上限")
	}
	var record ReleaseRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return record, contracts.Errorf("发布记录无效：%v", err)
	}
	return record, nil
}

func writeReleaseJSONAtRoot(directory *os.Root, relative string, value any) error {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	if err := contracts.WriteFileAtomicAtRoot(directory, relative, body.Bytes(), 0o644); err != nil {
		return contracts.Errorf("无法写入发布文件 %s：%v", relative, err)
	}
	return nil
}

func activateRelease(root, agent string, record ReleaseRecord) (func(bool) error, error) {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return nil, err
	}
	finish, err := stageActivationAtRoot(directory, root, agent, record)
	_ = directory.Close()
	if err != nil {
		return nil, err
	}
	return func(commit bool) error {
		directory, err := contracts.OpenDirectoryRoot(root, false)
		if err != nil {
			return err
		}
		defer directory.Close()
		return finish(commit, directory)
	}, nil
}

func activateReleaseAtRoot(directory *os.Root, root, agent string, record ReleaseRecord) (func(bool) error, error) {
	finish, err := stageActivationAtRoot(directory, root, agent, record)
	if err != nil {
		return nil, err
	}
	return func(commit bool) error {
		return finish(commit, directory)
	}, nil
}

func stageActivationAtRoot(directory *os.Root, root, agent string, record ReleaseRecord) (func(bool, *os.Root) error, error) {
	versionDirectory, err := contracts.OpenChildDirectoryAtRoot(
		directory,
		filepath.Join("versions", record.Version),
	)
	if err != nil {
		return nil, err
	}
	verifyErr := verifyReleaseVersionAtRoot(
		versionDirectory,
		filepath.Join(root, "versions", record.Version),
		record,
	)
	_ = versionDirectory.Close()
	if verifyErr != nil {
		return nil, verifyErr
	}
	binarySource := filepath.Join(root, "versions", record.Version, record.Artifacts.Binary)
	skillSource := filepath.Join(root, "versions", record.Version, record.Artifacts.Skill)
	binaryName := releaseActiveBinaryName(agent, record.Version, record.Artifacts.Binary)
	stageRelative, err := contracts.MkdirTempAtRoot(directory, ".", ".active-stage-")
	if err != nil {
		return nil, contracts.Errorf("无法创建发布切换目录：%v", err)
	}
	stage := filepath.Join(root, stageRelative)
	defer func() {
		if stage != "" {
			_ = contracts.RemoveAllAtRoot(directory, stageRelative)
		}
	}()
	if err := copyReleaseFile(binarySource, filepath.Join(stage, binaryName)); err != nil {
		return nil, err
	}
	if err := copyReleaseFile(skillSource, filepath.Join(stage, "skills", agent+"-agent", "SKILL.md")); err != nil {
		return nil, err
	}
	if err := writeStableLauncher(stage, agent, binaryName); err != nil {
		return nil, err
	}
	if err := contracts.WriteJSON(filepath.Join(stage, "release.json"), record); err != nil {
		return nil, err
	}
	if err := verifyFileDigest(filepath.Join(stage, binaryName), record.Artifacts.BinarySHA256); err != nil {
		return nil, contracts.Errorf("暂存二进制校验失败：%v", err)
	}
	if err := verifyFileDigest(filepath.Join(stage, "skills", agent+"-agent", "SKILL.md"), record.Artifacts.SkillSHA256); err != nil {
		return nil, contracts.Errorf("暂存 Skill 校验失败：%v", err)
	}

	backup := ""
	hadActive := false
	if _, statErr := directory.Lstat("active"); statErr == nil {
		hadActive = true
		backupRelative, unusedErr := unusedRenamePathAtRoot(directory, ".active-backup-")
		err = unusedErr
		if err != nil {
			return nil, err
		}
		backup = filepath.Join(root, backupRelative)
	} else if !os.IsNotExist(statErr) {
		return nil, contracts.Errorf("无法检查当前活动版本：%v", statErr)
	}
	transaction := activeTransaction{
		SchemaVersion: 1, Agent: agent, TargetVersion: record.Version,
		Stage: filepath.Base(stage), HadActive: hadActive,
	}
	if backup != "" {
		transaction.Backup = filepath.Base(backup)
	}
	if err := writeReleaseJSONAtRoot(directory, ".active-transaction.json", transaction); err != nil {
		return nil, contracts.Errorf("无法写入发布切换事务：%v", err)
	}
	if backup != "" {
		if err := contracts.ReplaceFileAtRoot(directory, "active", filepath.Base(backup)); err != nil {
			_ = contracts.RemoveFileAtRoot(directory, ".active-transaction.json")
			return nil, contracts.Errorf("无法移出当前活动版本：%v", err)
		}
	}
	if err := contracts.ReplaceFileAtRoot(directory, stageRelative, "active"); err != nil {
		if backup != "" {
			if restoreErr := contracts.ReplaceFileAtRoot(directory, filepath.Base(backup), "active"); restoreErr != nil {
				return nil, contracts.Errorf("无法切换活动版本：%v；恢复旧版本失败：%v", err, restoreErr)
			}
		}
		_ = contracts.RemoveFileAtRoot(directory, ".active-transaction.json")
		return nil, contracts.Errorf("无法切换活动版本：%v", err)
	}
	stage = ""
	finalized := false
	return func(commit bool, finalizeRoot *os.Root) error {
		if finalized {
			return nil
		}
		finalized = true
		if commit {
			return completeActivationAtRoot(finalizeRoot, transaction)
		}
		return rollbackActivationAtRoot(finalizeRoot, transaction)
	}, nil
}

func recoverActivation(root, agent string) error {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return recoverActivationAtRoot(directory, root, agent)
}

func recoverActivationAtRoot(directory *os.Root, root, agent string) error {
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory,
		".active-transaction.json",
		1<<20,
	)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return contracts.Errorf("无法读取发布切换事务：%v", err)
	}
	if truncated {
		return contracts.Errorf("发布切换事务超过大小上限")
	}
	var transaction activeTransaction
	if err := json.Unmarshal(data, &transaction); err != nil {
		return contracts.Errorf("发布切换事务无效：%v", err)
	}
	if err := validateActivationTransaction(agent, transaction); err != nil {
		return err
	}
	state, stateErr := readReleaseStateAtRoot(directory, agent)
	if stateErr != nil && !os.IsNotExist(stateErr) {
		return stateErr
	}
	if stateErr == nil && state.Current == transaction.TargetVersion {
		return completeActivationAtRoot(directory, transaction)
	}
	return rollbackActivationAtRoot(directory, transaction)
}

func completeActivation(root string, transaction activeTransaction) error {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return completeActivationAtRoot(directory, transaction)
}

func completeActivationAtRoot(directory *os.Root, transaction activeTransaction) error {
	if err := validateActivationTransaction(transaction.Agent, transaction); err != nil {
		return err
	}
	if transaction.Backup != "" {
		if err := contracts.RemoveAllAtRoot(directory, transaction.Backup); err != nil {
			return contracts.Errorf("无法清理上一活动版本：%v", err)
		}
	}
	if err := contracts.RemoveAllAtRoot(directory, transaction.Stage); err != nil {
		return contracts.Errorf("无法清理发布暂存目录：%v", err)
	}
	if err := contracts.RemoveFileAtRoot(directory, ".active-transaction.json"); err != nil &&
		!os.IsNotExist(err) {
		return contracts.Errorf("无法完成发布切换事务：%v", err)
	}
	return nil
}

func rollbackActivation(root string, transaction activeTransaction) error {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return rollbackActivationAtRoot(directory, transaction)
}

func rollbackActivationAtRoot(directory *os.Root, transaction activeTransaction) error {
	if err := validateActivationTransaction(transaction.Agent, transaction); err != nil {
		return err
	}
	backup := ""
	if transaction.Backup != "" {
		backup = transaction.Backup
	}
	activeExists, err := pathExistsAtRoot(directory, "active")
	if err != nil {
		return err
	}
	backupExists := false
	if backup != "" {
		backupExists, err = pathExistsAtRoot(directory, backup)
		if err != nil {
			return err
		}
	}
	switch {
	case backupExists:
		if activeExists {
			if err := contracts.RemoveAllAtRoot(directory, "active"); err != nil {
				return contracts.Errorf("无法清理未完成的活动版本：%v", err)
			}
		}
		if err := contracts.ReplaceFileAtRoot(directory, backup, "active"); err != nil {
			return contracts.Errorf("无法恢复上一活动版本：%v", err)
		}
	case transaction.HadActive && !activeExists:
		return contracts.Errorf("发布切换事务缺少可恢复的活动版本")
	case !transaction.HadActive && activeExists:
		if err := contracts.RemoveAllAtRoot(directory, "active"); err != nil {
			return contracts.Errorf("无法清理首版活动目录：%v", err)
		}
	}
	if err := contracts.RemoveAllAtRoot(directory, transaction.Stage); err != nil {
		return contracts.Errorf("无法清理发布暂存目录：%v", err)
	}
	if err := contracts.RemoveFileAtRoot(directory, ".active-transaction.json"); err != nil &&
		!os.IsNotExist(err) {
		return contracts.Errorf("无法回滚发布切换事务：%v", err)
	}
	return nil
}

func validateActivationTransaction(agent string, transaction activeTransaction) error {
	if transaction.SchemaVersion != 1 || transaction.Agent != agent ||
		!releaseVersionPattern.MatchString(transaction.TargetVersion) {
		return contracts.Errorf("发布切换事务字段无效")
	}
	if !validActivationDirectory(transaction.Stage, ".active-stage-") ||
		transaction.Backup != "" && !validActivationDirectory(transaction.Backup, ".active-backup-") {
		return contracts.Errorf("发布切换事务目录无效")
	}
	if transaction.HadActive != (transaction.Backup != "") {
		return contracts.Errorf("发布切换事务的活动版本信息不一致")
	}
	return nil
}

func validActivationDirectory(name, prefix string) bool {
	return name != "" && name == filepath.Base(name) &&
		strings.HasPrefix(name, prefix) && len(name) > len(prefix)
}

func pathExistsAtRoot(root *os.Root, relative string) (bool, error) {
	_, err := root.Lstat(relative)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func unusedRenamePathAtRoot(root *os.Root, prefix string) (string, error) {
	name, err := contracts.MkdirTempAtRoot(root, ".", prefix)
	if err != nil {
		return "", err
	}
	if err := root.Remove(name); err != nil {
		return "", err
	}
	return name, nil
}

func writeStableLauncher(active, agent, binaryName string) error {
	target := filepath.Join(active, releaseLauncherName(agent))
	var body string
	if runtime.GOOS == "windows" {
		body = "@echo off\r\n\"%~dp0" + binaryName + "\" %*\r\n"
	} else {
		body = "#!/bin/sh\nexec \"$(dirname \"$0\")/" + binaryName + "\" \"$@\"\n"
	}
	if err := contracts.WriteFileAtomic(target, []byte(body), 0o755); err != nil {
		return contracts.Errorf("无法写入活动启动器：%v", err)
	}
	return nil
}

func copyReleaseFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	directory := filepath.Dir(target)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	output, err := os.CreateTemp(directory, ".release-copy-*")
	if err != nil {
		return err
	}
	temp := output.Name()
	committed := false
	defer func() {
		_ = output.Close()
		if !committed {
			_ = os.Remove(temp)
		}
	}()
	if err := output.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		return err
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	if err := contracts.ReplaceFile(temp, target); err != nil {
		return err
	}
	committed = true
	return nil
}

func releaseBinaryName(agent, source string) string {
	return "tayama-" + agent + filepath.Ext(source)
}

func releaseActiveBinaryName(agent, version, source string) string {
	return "tayama-" + agent + "-" + version + filepath.Ext(source)
}

func releaseLauncherName(agent string) string {
	if runtime.GOOS == "windows" {
		return "tayama-" + agent + ".cmd"
	}
	return "tayama-" + agent
}

func copyRuntime(value map[string]any) map[string]any {
	result := map[string]any{}
	for key, item := range value {
		result[key] = item
	}
	return result
}
