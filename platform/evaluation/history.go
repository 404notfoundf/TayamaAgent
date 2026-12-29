package evaluation

import (
	"bytes"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	HistorySchemaVersion  = 1
	historyLockTimeout    = 10 * time.Second
	historyLockRetention  = 24 * time.Hour
	maxHistoryReportBytes = MaxBacktestReportBytes
	maxHistorySealBytes   = 64 << 10
)

var historyLockReclaimOnce sync.Once

type CaseHistory struct {
	SchemaVersion int                `json:"schema_version"`
	Agent         string             `json:"agent"`
	Case          string             `json:"case"`
	ReportCount   int                `json:"report_count"`
	Entries       []CaseHistoryEntry `json:"entries"`
	Issues        []CaseHistoryIssue `json:"issues,omitempty"`
}

type CaseHistoryIssue struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

type CaseHistoryEntry struct {
	ReportID          string                  `json:"report_id"`
	EvaluatedAt       string                  `json:"evaluated_at"`
	Mode              string                  `json:"mode"`
	Runs              int                     `json:"runs"`
	ScoredRuns        int                     `json:"scored_runs"`
	Passed            bool                    `json:"passed"`
	SuccessRate       float64                 `json:"success_rate"`
	MeanScore         float64                 `json:"mean_score"`
	AverageDurationMS float64                 `json:"average_duration_ms"`
	AverageCost       map[string]float64      `json:"average_cost"`
	Models            []AdapterModel          `json:"models"`
	GraderModels      []AdapterModel          `json:"grader_models"`
	Versions          BacktestVersions        `json:"versions"`
	ModelChanged      bool                    `json:"model_changed"`
	AgentChanged      bool                    `json:"agent_changed"`
	GraderChanged     bool                    `json:"grader_changed"`
	Advisor           *BacktestAdvisorSummary `json:"advisor,omitempty"`
	Trend             *CaseHistoryTrend       `json:"trend,omitempty"`
}

type CaseHistoryTrend struct {
	ScoreDelta       *float64              `json:"score_delta,omitempty"`
	SuccessRateDelta float64               `json:"success_rate_delta"`
	DurationDeltaMS  float64               `json:"duration_delta_ms"`
	CostChanges      map[string]float64    `json:"cost_changes"`
	Advisor          *BacktestAdvisorDelta `json:"advisor,omitempty"`
}

type historyReport struct {
	report    BacktestReport
	reportID  string
	evaluated string
	summary   BacktestCaseSummary
	models    []AdapterModel
	graders   []AdapterModel
	agentID   BacktestVersions
	graderID  string
}

type reportSeal struct {
	SchemaVersion int    `json:"schema_version"`
	SHA256        string `json:"sha256"`
	ReportID      string `json:"report_id"`
}

func DefaultHistoryRoot(agent string) (string, error) {
	if agent != "diagnose" && agent != "gate" {
		return "", contracts.Errorf("历史目录的 Agent 必须是 diagnose 或 gate")
	}
	if explicit := strings.TrimSpace(os.Getenv("TAYAMA_HISTORY_DIR")); explicit != "" {
		absolute, err := filepath.Abs(explicit)
		if err != nil {
			return "", contracts.Errorf("历史目录无效：%v", err)
		}
		return absolute, nil
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return "", contracts.Errorf("无法定位用户配置目录：%v", err)
	}
	return filepath.Join(config, "TayamaAgent", "history", agent), nil
}

func SaveBacktestReport(root string, report *BacktestReport) (string, error) {
	return agentruntime.WithRunReferenceLock(func() (string, error) {
		return saveBacktestReport(root, report)
	})
}

func saveBacktestReport(root string, report *BacktestReport) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", contracts.Errorf("缺少回测历史目录")
	}
	if report.Agent != "diagnose" && report.Agent != "gate" {
		return "", contracts.Errorf("回测报告的 Agent 必须是 diagnose 或 gate")
	}
	if report.EvaluatedAt == "" {
		report.EvaluatedAt = contracts.NowISO()
	}
	if report.ReportID == "" {
		copy := *report
		copy.ReportID = ""
		body, _ := json.Marshal(copy)
		digest := sha256.Sum256(body)
		report.ReportID = "bt-" + hex.EncodeToString(digest[:])[:20]
	}
	if !validReportID(report.ReportID) {
		return "", contracts.Errorf("回测报告编号无效")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", contracts.Errorf("历史目录无效：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(absolute, true)
	if err != nil {
		return "", contracts.Errorf("无法创建历史目录：%v", err)
	}
	defer directory.Close()
	lock, err := lockHistoryDirectory(absolute)
	if err != nil {
		return "", err
	}
	defer lock.Release()
	if err := cleanupHistoryTemps(directory); err != nil {
		return "", err
	}
	body, err := MarshalBacktestReport(*report)
	if err != nil {
		return "", contracts.Errorf("无法编码回测历史：%v", err)
	}
	seal := reportSeal{
		SchemaVersion: 1, SHA256: contracts.SHA256Bytes(body), ReportID: report.ReportID,
	}
	sealBody, err := encodeHistorySeal(seal)
	if err != nil {
		return "", contracts.Errorf("无法编码回测报告封存标记：%v", err)
	}
	stem := historyTime(report.EvaluatedAt) + "-" + report.ReportID
	for sequence := 0; sequence < 1000; sequence++ {
		name := stem
		if sequence > 0 {
			name += "-" + strconv.Itoa(sequence)
		}
		reportName := name + ".json"
		sealName := reportName + ".sha256"
		path := filepath.Join(absolute, reportName)
		_, statErr := directory.Lstat(reportName)
		if statErr == nil {
			existing, truncated, readErr := contracts.ReadRegularFileAtRoot(
				directory, reportName, maxHistoryReportBytes,
			)
			if readErr != nil || truncated {
				if readErr != nil {
					return "", contracts.Errorf("无法读取已有回测报告：%v", readErr)
				}
				return "", contracts.Errorf("已有回测报告超过大小上限")
			}
			if bytes.Equal(existing, body) {
				exists, matches, err := inspectReportSeal(directory, sealName, seal)
				if err != nil {
					return "", err
				}
				if exists && !matches {
					return "", contracts.Errorf("回测报告封存标记与文件不一致：%s", filepath.Base(path))
				}
				if !exists {
					if err := publishHistorySeal(directory, absolute, sealName, sealBody); err != nil {
						return "", err
					}
				}
				return path, nil
			}
			continue
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
		sealExists, sealMatches, err := inspectReportSeal(directory, sealName, seal)
		if err != nil {
			return "", err
		}
		if sealExists && !sealMatches {
			continue
		}
		if err := publishHistoryReport(directory, absolute, reportName, sealName, body, sealBody, !sealExists); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", contracts.Errorf("同一时间的历史文件过多")
}

func VerifySavedBacktestReport(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", contracts.Errorf("回测历史路径无效：%v", err)
	}
	directoryPath := filepath.Dir(absolute)
	directory, err := contracts.OpenDirectoryRoot(directoryPath, false)
	if err != nil {
		return "", contracts.Errorf("回测历史目录无效：%v", err)
	}
	defer directory.Close()
	lock, err := lockHistoryDirectory(directoryPath)
	if err != nil {
		return "", err
	}
	defer lock.Release()
	return verifySavedBacktestReport(directory, filepath.Base(absolute))
}

func verifySavedBacktestReport(directory *os.Root, reportName string) (string, error) {
	sealName := reportName + ".sha256"
	sealBody, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, sealName, maxHistorySealBytes,
	)
	if err != nil {
		return "", contracts.Errorf("回测报告缺少历史封存标记：%v", err)
	}
	if truncated {
		return "", contracts.Errorf("回测报告历史封存标记超过大小上限")
	}
	var seal reportSeal
	if err := json.Unmarshal(bytes.TrimPrefix(sealBody, []byte{0xef, 0xbb, 0xbf}), &seal); err != nil {
		return "", contracts.Errorf("回测报告历史封存标记无效：%v", err)
	}
	if seal.SchemaVersion != 1 || seal.SHA256 == "" || seal.ReportID == "" {
		return "", contracts.Errorf("回测报告历史封存标记不完整")
	}
	reportBody, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, reportName, maxHistoryReportBytes,
	)
	if err != nil {
		return "", contracts.Errorf("无法校验回测历史文件：%v", err)
	}
	if truncated {
		return "", contracts.Errorf("回测历史文件超过大小上限")
	}
	digest := contracts.SHA256Bytes(reportBody)
	if digest != seal.SHA256 {
		return "", contracts.Errorf("回测历史文件内容与封存摘要不一致")
	}
	report, err := decodeHistoryReport(reportBody, reportName)
	if err != nil {
		return "", err
	}
	if report.ReportID != seal.ReportID {
		return "", contracts.Errorf("回测历史文件与封存报告编号不一致")
	}
	return digest, nil
}

func lockHistoryDirectory(directory string) (*contracts.FileLock, error) {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return nil, contracts.Errorf("回测历史目录无效：%v", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
		absolute = resolved
	}
	key := filepath.Clean(absolute)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	digest := sha256.Sum256([]byte(key))
	lockRoot, err := historyLockRoot()
	if err != nil {
		return nil, err
	}
	lock, err := contracts.AcquireFileLockInDirectory(
		lockRoot,
		hex.EncodeToString(digest[:])+".lock",
		historyLockTimeout,
	)
	if err != nil {
		return nil, contracts.Errorf("无法锁定回测历史目录：%v", err)
	}
	historyLockReclaimOnce.Do(func() {
		_, _ = contracts.ReclaimFileLocks(
			lockRoot,
			time.Now().Add(-historyLockRetention),
			false,
		)
	})
	return lock, nil
}

func ReclaimHistoryLocks(
	modifiedBefore time.Time,
	dryRun bool,
) (contracts.FileLockCleanup, error) {
	root, err := historyLockRoot()
	if err != nil {
		return contracts.FileLockCleanup{}, err
	}
	return contracts.ReclaimFileLocks(root, modifiedBefore, dryRun)
}

func historyLockRoot() (string, error) {
	cache, err := contracts.CacheRoot()
	if err != nil {
		return "", contracts.Errorf("无法定位回测历史锁目录：%v", err)
	}
	return filepath.Join(cache, "locks", "backtest-history"), nil
}

func cleanupHistoryTemps(directory *os.Root) error {
	entries, err := fs.ReadDir(directory.FS(), ".")
	if err != nil {
		return contracts.Errorf("无法检查回测历史临时文件：%v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() ||
			(!strings.HasPrefix(entry.Name(), ".tayama-history-report-") &&
				!strings.HasPrefix(entry.Name(), ".tayama-history-seal-")) {
			continue
		}
		if err := directory.Remove(entry.Name()); err != nil {
			return contracts.Errorf("无法清理回测历史临时文件：%v", err)
		}
	}
	return nil
}

func encodeHistorySeal(seal reportSeal) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(seal); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

func inspectReportSeal(directory *os.Root, name string, expected reportSeal) (bool, bool, error) {
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, name, maxHistorySealBytes,
	)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return true, false, contracts.Errorf("无法读取回测报告封存标记：%v", err)
	}
	if truncated {
		return true, false, nil
	}
	var existing reportSeal
	if json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &existing) != nil {
		return true, false, nil
	}
	matches := existing.SchemaVersion == 1 &&
		existing.SHA256 == expected.SHA256 &&
		existing.ReportID == expected.ReportID
	return true, matches, nil
}

func writeHistoryTemp(directory *os.Root, prefix string, body []byte) (string, error) {
	var file *os.File
	var name string
	for attempt := 0; attempt < 16; attempt++ {
		var suffix [8]byte
		if _, err := cryptorand.Read(suffix[:]); err != nil {
			return "", err
		}
		name = prefix + hex.EncodeToString(suffix[:])
		var err error
		file, err = directory.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		break
	}
	if file == nil {
		return "", contracts.Errorf("无法生成唯一的历史临时文件")
	}
	committed := false
	defer func() {
		if !committed {
			_ = directory.Remove(name)
		}
	}()
	if err := file.Chmod(0o644); err != nil {
		_ = file.Close()
		return "", err
	}
	if _, err := file.Write(body); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	committed = true
	return name, nil
}

func publishHistorySeal(directory *os.Root, rootPath, name string, body []byte) error {
	temp, err := writeHistoryTemp(directory, ".tayama-history-seal-", body)
	if err != nil {
		return contracts.Errorf("无法暂存回测报告封存标记：%v", err)
	}
	defer directory.Remove(temp)
	if err := replaceHistoryFile(directory, rootPath, temp, name); err != nil {
		return contracts.Errorf("无法发布回测报告封存标记：%v", err)
	}
	return nil
}

func publishHistoryReport(directory *os.Root, rootPath, reportName, sealName string,
	body, sealBody []byte, writeSeal bool) error {
	reportTemp, err := writeHistoryTemp(directory, ".tayama-history-report-", body)
	if err != nil {
		return contracts.Errorf("无法暂存回测历史文件：%v", err)
	}
	defer directory.Remove(reportTemp)
	sealTemp := ""
	if writeSeal {
		sealTemp, err = writeHistoryTemp(directory, ".tayama-history-seal-", sealBody)
		if err != nil {
			return contracts.Errorf("无法暂存回测报告封存标记：%v", err)
		}
		defer directory.Remove(sealTemp)
	}

	installedSeal := false
	if writeSeal {
		if err := replaceHistoryFile(directory, rootPath, sealTemp, sealName); err != nil {
			return contracts.Errorf("无法发布回测报告封存标记：%v", err)
		}
		installedSeal = true
	}
	if err := replaceHistoryFile(directory, rootPath, reportTemp, reportName); err != nil {
		if installedSeal {
			_ = directory.Remove(sealName)
		}
		return contracts.Errorf("无法发布回测历史文件：%v", err)
	}
	return nil
}

// shortcut: os.Root has no rename operation, so the immutable root identity is
// rechecked before the path-based commit. Upgrade when Root exposes rename.
func replaceHistoryFile(directory *os.Root, rootPath, source, target string) error {
	before, err := os.Lstat(rootPath)
	if err != nil {
		return err
	}
	opened, err := directory.Stat(".")
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.IsDir() || !os.SameFile(before, opened) {
		return contracts.Errorf("回测历史目录在写入期间发生变化：%s", rootPath)
	}
	return os.Rename(filepath.Join(rootPath, source), filepath.Join(rootPath, target))
}

func LoadCaseHistory(root, agent, caseName string) (CaseHistory, error) {
	result := CaseHistory{
		SchemaVersion: HistorySchemaVersion, Agent: agent, Case: strings.TrimSpace(caseName),
		Entries: []CaseHistoryEntry{},
	}
	if result.Case == "" {
		return result, contracts.Errorf("缺少 history case 名称")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return result, contracts.Errorf("回测历史目录无效：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(absolute, false)
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, contracts.Errorf("回测历史目录无效：%v", err)
	}
	defer directory.Close()
	lock, err := lockHistoryDirectory(absolute)
	if err != nil {
		return result, err
	}
	defer lock.Release()
	entries, err := fs.ReadDir(directory.FS(), ".")
	if err != nil {
		return result, contracts.Errorf("无法读取回测历史：%v", err)
	}
	selected := []historyReport{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		sealName := entry.Name() + ".sha256"
		if _, statErr := directory.Lstat(sealName); statErr == nil {
			if _, verifyErr := verifySavedBacktestReport(directory, entry.Name()); verifyErr != nil {
				result.Issues = append(result.Issues, CaseHistoryIssue{
					File: entry.Name(), Reason: verifyErr.Error(),
				})
				continue
			}
		} else if !os.IsNotExist(statErr) {
			result.Issues = append(result.Issues, CaseHistoryIssue{
				File: entry.Name(), Reason: "无法检查回测封存标记：" + statErr.Error(),
			})
			continue
		}
		report, err := readHistoryReport(directory, entry.Name())
		if err != nil {
			result.Issues = append(result.Issues, CaseHistoryIssue{
				File: entry.Name(), Reason: err.Error(),
			})
			continue
		}
		if report.Agent != agent {
			continue
		}
		summary, exists := backtestCaseSummaries(&report)[result.Case]
		if !exists {
			continue
		}
		info, _ := entry.Info()
		evaluated := report.EvaluatedAt
		if evaluated == "" && info != nil {
			evaluated = info.ModTime().UTC().Format(time.RFC3339Nano)
		}
		reportID := report.ReportID
		if reportID == "" {
			reportID = strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		}
		models, graders := caseModels(report, result.Case)
		versions := historyVersions(report)
		selected = append(selected, historyReport{
			report: report, reportID: reportID, evaluated: evaluated, summary: summary,
			models: models, graders: graders, agentID: versions,
			graderID: graderIdentity(report, graders),
		})
	}
	sort.Slice(selected, func(i, j int) bool {
		left, leftErr := time.Parse(time.RFC3339Nano, selected[i].evaluated)
		right, rightErr := time.Parse(time.RFC3339Nano, selected[j].evaluated)
		if leftErr == nil && rightErr == nil {
			if !left.Equal(right) {
				return left.Before(right)
			}
			return selected[i].reportID < selected[j].reportID
		}
		if leftErr == nil {
			return true
		}
		if rightErr == nil {
			return false
		}
		if selected[i].evaluated != selected[j].evaluated {
			return selected[i].evaluated < selected[j].evaluated
		}
		return selected[i].reportID < selected[j].reportID
	})
	var previous *historyReport
	for _, item := range selected {
		trendScore := item.summary.MeanScore
		historyEntry := CaseHistoryEntry{
			ReportID: item.reportID, EvaluatedAt: item.evaluated, Mode: item.report.Mode,
			Runs: item.summary.Runs, ScoredRuns: item.summary.ScoredRuns,
			Passed:      item.summary.Runs > 0 && item.summary.Successes == item.summary.Runs,
			SuccessRate: item.summary.SuccessRate, MeanScore: trendScore,
			AverageDurationMS: item.summary.AverageDurationMS,
			AverageCost:       averageCaseCost(item.summary),
			Models:            item.models, GraderModels: item.graders,
			Versions: item.agentID, Advisor: item.summary.Advisor,
		}
		if previous != nil {
			historyEntry.AgentChanged = item.agentID.AgentVersion != previous.agentID.AgentVersion ||
				item.agentID.RulesVersion != previous.agentID.RulesVersion ||
				item.agentID.SkillVersion != previous.agentID.SkillVersion ||
				item.agentID.PromptVersion != previous.agentID.PromptVersion
			historyEntry.ModelChanged = modelIdentity(item.models) != modelIdentity(previous.models)
			historyEntry.GraderChanged = item.graderID != previous.graderID
			trend := &CaseHistoryTrend{
				SuccessRateDelta: item.summary.SuccessRate - previous.summary.SuccessRate,
				DurationDeltaMS:  item.summary.AverageDurationMS - previous.summary.AverageDurationMS,
				CostChanges: costDifference(
					averageCaseCost(item.summary), averageCaseCost(previous.summary)),
			}
			if item.summary.ScoredRuns > 0 && previous.summary.ScoredRuns > 0 {
				delta := item.summary.MeanScore - previous.summary.MeanScore
				trend.ScoreDelta = &delta
			}
			if item.summary.Advisor != nil && previous.summary.Advisor != nil {
				delta := backtestAdvisorDelta(
					*previous.summary.Advisor, *item.summary.Advisor,
				)
				trend.Advisor = &delta
			}
			historyEntry.Trend = trend
		}
		result.Entries = append(result.Entries, historyEntry)
		copy := item
		previous = &copy
	}
	result.ReportCount = len(result.Entries)
	return result, nil
}

func readHistoryReport(directory *os.Root, name string) (BacktestReport, error) {
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, name, maxHistoryReportBytes,
	)
	if err != nil {
		return BacktestReport{}, contracts.Errorf("无法读取历史报告：%v", err)
	}
	if truncated {
		return BacktestReport{}, contracts.Errorf("历史报告超过大小上限：%s", name)
	}
	return decodeHistoryReport(data, name)
}

func decodeHistoryReport(data []byte, name string) (BacktestReport, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var report BacktestReport
	if err := json.Unmarshal(data, &report); err != nil {
		return report, contracts.Errorf("历史报告无效 %s：%v", filepath.Base(name), err)
	}
	safe, err := redactBacktestReport(report)
	if err != nil {
		return BacktestReport{}, contracts.Errorf("历史报告脱敏失败 %s：%v", filepath.Base(name), err)
	}
	return safe, nil
}

func historyVersions(report BacktestReport) BacktestVersions {
	versions := report.Versions
	if versions.AgentVersion == "" {
		versions.AgentVersion = runtimeString(report.Runtime, "agent_version")
	}
	if versions.RulesVersion == "" {
		versions.RulesVersion = runtimeString(report.Runtime, "rules_version")
	}
	if versions.SkillVersion == "" {
		versions.SkillVersion = versionValue(runtimeString(report.Runtime, "skill_hash"))
	}
	if versions.GraderVersion == "" {
		versions.GraderVersion = "scorer:" + report.ScorerVersion
	}
	return versions
}

func caseModels(report BacktestReport, caseName string) ([]AdapterModel, []AdapterModel) {
	models := map[string]AdapterModel{}
	graders := map[string]AdapterModel{}
	for _, item := range report.Cases {
		if item.Name != caseName {
			continue
		}
		if item.Model != nil {
			models[singleModelIdentity(*item.Model)] = *item.Model
		}
		if item.GraderModel != nil {
			graders[singleModelIdentity(*item.GraderModel)] = *item.GraderModel
		}
	}
	return sortedModels(models), sortedModels(graders)
}

func sortedModels(items map[string]AdapterModel) []AdapterModel {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]AdapterModel, 0, len(keys))
	for _, key := range keys {
		result = append(result, items[key])
	}
	return result
}

func modelIdentity(models []AdapterModel) string {
	keys := make([]string, len(models))
	for index, model := range models {
		keys[index] = singleModelIdentity(model)
	}
	body, _ := json.Marshal(keys)
	return string(body)
}

func singleModelIdentity(model AdapterModel) string {
	body, _ := json.Marshal(AdapterModelMap(model))
	return string(body)
}

func graderIdentity(report BacktestReport, models []AdapterModel) string {
	grader, _ := report.Environment["grader"].(string)
	body, _ := json.Marshal(map[string]any{
		"version": historyVersions(report).GraderVersion,
		"prompt":  report.Versions.GraderPromptVersion,
		"adapter": grader, "models": modelIdentity(models),
	})
	return string(body)
}

func validReportID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '-' || character == '_' || character == '.' {
			continue
		}
		return false
	}
	return true
}

func historyTime(value string) string {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed.UTC().Format("20060102T150405.000000000Z")
	}
	var body strings.Builder
	for _, character := range value {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '-' || character == '.' {
			body.WriteRune(character)
		} else {
			body.WriteByte('-')
		}
	}
	if body.Len() == 0 {
		return "unknown-time"
	}
	return body.String()
}
