package evaluation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	ReviewDecisionSchemaVersion = 1
	maxReviewDecisionsBytes     = 16 << 20
)

var reviewDecisions = map[string]bool{
	"keep-expectation": true,
	"update-case":      true,
	"fix-grader":       true,
}

type BacktestReviewItem struct {
	ReportID       string         `json:"report_id"`
	ReportFile     string         `json:"report_file"`
	ReportPath     string         `json:"report_path"`
	ReportSHA256   string         `json:"report_sha256"`
	EvaluatedAt    string         `json:"evaluated_at,omitempty"`
	Case           string         `json:"case"`
	Run            int            `json:"run"`
	Outcome        string         `json:"outcome,omitempty"`
	ExpectedStatus string         `json:"expected_status,omitempty"`
	ActualStatus   string         `json:"actual_status,omitempty"`
	Passed         bool           `json:"passed"`
	Score          *BacktestScore `json:"score,omitempty"`
	ReviewReasons  []string       `json:"review_reasons,omitempty"`
	Resolved       bool           `json:"resolved"`
	Decision       string         `json:"decision,omitempty"`
	Reviewer       string         `json:"reviewer,omitempty"`
	ReviewComment  string         `json:"review_comment,omitempty"`
	ReviewedAt     string         `json:"reviewed_at,omitempty"`
}

type BacktestReviewQueue struct {
	SchemaVersion int                  `json:"schema_version"`
	Agent         string               `json:"agent"`
	HistoryRoot   string               `json:"history_root"`
	Pending       int                  `json:"pending"`
	Resolved      int                  `json:"resolved"`
	Items         []BacktestReviewItem `json:"items"`
	Issues        []CaseHistoryIssue   `json:"issues,omitempty"`
}

type BacktestReviewDecision struct {
	SchemaVersion int    `json:"schema_version"`
	ReportID      string `json:"report_id"`
	ReportSHA256  string `json:"report_sha256"`
	Agent         string `json:"agent"`
	Case          string `json:"case"`
	Run           int    `json:"run"`
	Decision      string `json:"decision"`
	Comment       string `json:"comment"`
	Reviewer      string `json:"reviewer"`
	RecordedAt    string `json:"recorded_at"`
}

type BacktestReviewResolveRequest struct {
	ReportID     string
	ReportSHA256 string
	Case         string
	Run          int
	Decision     string
	Comment      string
	Reviewer     string
}

type backtestReviewDecisionsFile struct {
	SchemaVersion int                      `json:"schema_version"`
	Items         []BacktestReviewDecision `json:"items"`
}

type reviewDecisionKey struct {
	ReportID     string
	ReportSHA256 string
	Agent        string
	Case         string
	Run          int
}

type scannedReviewReport struct {
	report    BacktestReport
	file      string
	path      string
	sha256    string
	evaluated string
}

func reviewDecisionKeyFor(decision BacktestReviewDecision) reviewDecisionKey {
	return reviewDecisionKey{
		ReportID: decision.ReportID, ReportSHA256: decision.ReportSHA256,
		Agent: decision.Agent, Case: decision.Case, Run: decision.Run,
	}
}

func validateReviewAgent(agent string) error {
	if agent != "diagnose" && agent != "gate" {
		return contracts.Errorf("回测复核的 Agent 必须是 diagnose 或 gate")
	}
	return nil
}

func reviewReportReferences(decisions []BacktestReviewDecision) map[reviewDecisionKey]BacktestReviewDecision {
	result := make(map[reviewDecisionKey]BacktestReviewDecision, len(decisions))
	for _, decision := range decisions {
		result[reviewDecisionKeyFor(decision)] = decision
	}
	return result
}

func loadReviewReportsLocked(
	directory *os.Root,
	root string,
	agent string,
) ([]scannedReviewReport, []CaseHistoryIssue) {
	entries, err := fs.ReadDir(directory.FS(), ".")
	if err != nil {
		return nil, []CaseHistoryIssue{{File: ".", Reason: "无法读取回测历史：" + err.Error()}}
	}
	reports := []scannedReviewReport{}
	issues := []CaseHistoryIssue{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		name := entry.Name()
		sealName := name + ".sha256"
		digest := ""
		if _, err := directory.Lstat(sealName); err == nil {
			verified, verifyErr := verifySavedBacktestReport(directory, name)
			if verifyErr != nil {
				issues = append(issues, CaseHistoryIssue{File: name, Reason: verifyErr.Error()})
				continue
			}
			digest = verified
		} else if !errors.Is(err, os.ErrNotExist) {
			issues = append(issues, CaseHistoryIssue{
				File: name, Reason: "无法检查回测封存标记：" + err.Error(),
			})
			continue
		}
		body, truncated, readErr := contracts.ReadRegularFileAtRoot(
			directory, name, maxHistoryReportBytes,
		)
		if readErr != nil {
			issues = append(issues, CaseHistoryIssue{File: name, Reason: readErr.Error()})
			continue
		}
		if truncated {
			issues = append(issues, CaseHistoryIssue{
				File: name, Reason: "回测历史文件超过大小上限",
			})
			continue
		}
		report, decodeErr := decodeHistoryReport(body, name)
		if decodeErr != nil {
			issues = append(issues, CaseHistoryIssue{File: name, Reason: decodeErr.Error()})
			continue
		}
		if report.Agent != agent {
			continue
		}
		if digest == "" {
			digest = contracts.SHA256Bytes(body)
		}
		reportID := report.ReportID
		if reportID == "" {
			reportID = strings.TrimSuffix(name, filepath.Ext(name))
			report.ReportID = reportID
		}
		reports = append(reports, scannedReviewReport{
			report: report, file: name, path: filepath.Join(root, name),
			sha256: digest, evaluated: report.EvaluatedAt,
		})
	}
	return reports, issues
}

func loadReviewDecisionsLocked(directory *os.Root) ([]BacktestReviewDecision, error) {
	body, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, filepath.Join("reviews", "decisions.json"), maxReviewDecisionsBytes,
	)
	if errors.Is(err, os.ErrNotExist) {
		return []BacktestReviewDecision{}, nil
	}
	if err != nil {
		return nil, contracts.Errorf("无法读取回测复核记录：%v", err)
	}
	if truncated {
		return nil, contracts.Errorf("回测复核记录超过大小上限")
	}
	var document backtestReviewDecisionsFile
	if err := json.Unmarshal(bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf}), &document); err != nil {
		return nil, contracts.Errorf("回测复核记录无效：%v", err)
	}
	if document.SchemaVersion != ReviewDecisionSchemaVersion {
		return nil, contracts.Errorf("不支持的回测复核记录版本：%d", document.SchemaVersion)
	}
	return document.Items, nil
}

func saveReviewDecisionsLocked(
	directory *os.Root,
	decisions []BacktestReviewDecision,
) error {
	document := backtestReviewDecisionsFile{
		SchemaVersion: ReviewDecisionSchemaVersion,
		Items:         decisions,
	}
	body, err := contracts.MarshalRedactedJSON(document)
	if err != nil {
		return contracts.Errorf("无法编码回测复核记录：%v", err)
	}
	if err := contracts.WriteFileAtomicAtRoot(
		directory, filepath.Join("reviews", "decisions.json"), body, 0o644,
	); err != nil {
		return contracts.Errorf("无法写入回测复核记录：%v", err)
	}
	return nil
}

func LoadBacktestReviewQueue(root, agent string) (BacktestReviewQueue, error) {
	queue := BacktestReviewQueue{
		SchemaVersion: ReviewDecisionSchemaVersion,
		Agent:         agent,
		Items:         []BacktestReviewItem{},
	}
	if err := validateReviewAgent(agent); err != nil {
		return queue, err
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return queue, contracts.Errorf("回测历史目录无效：%v", err)
	}
	queue.HistoryRoot = absolute
	directory, err := contracts.OpenDirectoryRoot(absolute, false)
	if errors.Is(err, os.ErrNotExist) {
		return queue, nil
	}
	if err != nil {
		return queue, contracts.Errorf("回测历史目录无效：%v", err)
	}
	defer directory.Close()
	lock, err := lockHistoryDirectory(absolute)
	if err != nil {
		return queue, err
	}
	defer lock.Release()

	reports, issues := loadReviewReportsLocked(directory, absolute, agent)
	queue.Issues = append(queue.Issues, issues...)
	decisions := []BacktestReviewDecision{}
	if loaded, decisionErr := loadReviewDecisionsLocked(directory); decisionErr != nil {
		queue.Issues = append(queue.Issues, CaseHistoryIssue{
			File:   filepath.ToSlash(filepath.Join("reviews", "decisions.json")),
			Reason: decisionErr.Error(),
		})
	} else {
		decisions = loaded
	}
	resolved := reviewReportReferences(decisions)
	for _, scanned := range reports {
		for _, item := range scanned.report.Cases {
			if !item.ReviewRequired {
				continue
			}
			review := BacktestReviewItem{
				ReportID: scanned.report.ReportID, ReportFile: scanned.file,
				ReportPath: scanned.path, ReportSHA256: scanned.sha256,
				EvaluatedAt: scanned.report.EvaluatedAt, Case: item.Name, Run: item.Run,
				Outcome: item.Outcome, ExpectedStatus: item.ExpectedStatus,
				ActualStatus: item.ActualStatus, Passed: item.Passed, Score: item.Score,
				ReviewReasons: append([]string(nil), item.ReviewReasons...),
			}
			if review.ReportID == "" {
				review.ReportID = strings.TrimSuffix(scanned.file, filepath.Ext(scanned.file))
			}
			key := reviewDecisionKey{
				ReportID: review.ReportID, ReportSHA256: review.ReportSHA256,
				Agent: agent, Case: review.Case, Run: review.Run,
			}
			if decision, exists := resolved[key]; exists {
				review.Resolved = true
				review.Decision = decision.Decision
				review.Reviewer = decision.Reviewer
				review.ReviewComment = decision.Comment
				review.ReviewedAt = decision.RecordedAt
			}
			queue.Items = append(queue.Items, review)
		}
	}
	sort.Slice(queue.Items, func(i, j int) bool {
		left, right := queue.Items[i], queue.Items[j]
		if left.EvaluatedAt != right.EvaluatedAt {
			return left.EvaluatedAt < right.EvaluatedAt
		}
		if left.ReportID != right.ReportID {
			return left.ReportID < right.ReportID
		}
		if left.Case != right.Case {
			return left.Case < right.Case
		}
		return left.Run < right.Run
	})
	for _, item := range queue.Items {
		if item.Resolved {
			queue.Resolved++
		} else {
			queue.Pending++
		}
	}
	return queue, nil
}

func ResolveBacktestReview(
	root, agent string,
	request BacktestReviewResolveRequest,
) (BacktestReviewDecision, error) {
	decision := BacktestReviewDecision{}
	if err := validateReviewAgent(agent); err != nil {
		return decision, err
	}
	request.ReportID = strings.TrimSpace(request.ReportID)
	request.ReportSHA256 = strings.TrimSpace(request.ReportSHA256)
	request.Case = strings.TrimSpace(request.Case)
	request.Decision = strings.TrimSpace(request.Decision)
	request.Comment = strings.TrimSpace(request.Comment)
	request.Reviewer = strings.TrimSpace(request.Reviewer)
	if request.ReportID == "" || request.Case == "" || request.Run <= 0 {
		return decision, contracts.Errorf("缺少 report_id、case 或有效的 run")
	}
	if !reviewDecisions[request.Decision] {
		return decision, contracts.Errorf("复核结论必须是 keep-expectation、update-case 或 fix-grader")
	}
	if request.Comment == "" {
		return decision, contracts.Errorf("复核说明不能为空")
	}
	if request.Reviewer == "" {
		return decision, contracts.Errorf("复核人不能为空")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return decision, contracts.Errorf("回测历史目录无效：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(absolute, false)
	if err != nil {
		return decision, contracts.Errorf("回测历史目录无效：%v", err)
	}
	defer directory.Close()
	lock, err := lockHistoryDirectory(absolute)
	if err != nil {
		return decision, err
	}
	defer lock.Release()

	reports, issues := loadReviewReportsLocked(directory, absolute, agent)
	if len(issues) > 0 {
		first := issues[0]
		return decision, contracts.Errorf("历史报告 %s 无法用于复核：%s", first.File, first.Reason)
	}
	candidates := []*scannedReviewReport{}
	for index := range reports {
		if reports[index].report.ReportID != request.ReportID {
			continue
		}
		if request.ReportSHA256 != "" && reports[index].sha256 != request.ReportSHA256 {
			continue
		}
		candidates = append(candidates, &reports[index])
	}
	if len(candidates) == 0 {
		return decision, contracts.Errorf("找不到回测报告：%s", request.ReportID)
	}
	selected := (*scannedReviewReport)(nil)
	if len(candidates) == 1 {
		selected = candidates[0]
	} else {
		for _, candidate := range candidates {
			for _, item := range candidate.report.Cases {
				if item.Name == request.Case && item.Run == request.Run && item.ReviewRequired {
					if selected != nil {
						return decision, contracts.Errorf(
							"报告编号 %s 对应多份内容，请同时提供 --report-sha256",
							request.ReportID,
						)
					}
					selected = candidate
					break
				}
			}
		}
		if selected == nil {
			return decision, contracts.Errorf("找不到匹配的回测报告内容：%s", request.ReportID)
		}
	}
	found := false
	for _, item := range selected.report.Cases {
		if item.Name == request.Case && item.Run == request.Run && item.ReviewRequired {
			found = true
			break
		}
	}
	if !found {
		return decision, contracts.Errorf(
			"报告 %s 中不存在需要人工复核的 %s 第 %d 次运行",
			request.ReportID, request.Case, request.Run,
		)
	}
	decisions, err := loadReviewDecisionsLocked(directory)
	if err != nil {
		return decision, err
	}
	decision = BacktestReviewDecision{
		SchemaVersion: ReviewDecisionSchemaVersion,
		ReportID:      request.ReportID, ReportSHA256: selected.sha256, Agent: agent,
		Case: request.Case, Run: request.Run, Decision: request.Decision,
		Comment: request.Comment, Reviewer: request.Reviewer,
		RecordedAt: contracts.NowISO(),
	}
	key := reviewDecisionKeyFor(decision)
	for _, existing := range decisions {
		if reviewDecisionKeyFor(existing) == key {
			return BacktestReviewDecision{}, contracts.Errorf(
				"报告 %s 的 %s 第 %d 次运行已经完成人工复核",
				request.ReportID, request.Case, request.Run,
			)
		}
	}
	decisions = append(decisions, decision)
	if err := saveReviewDecisionsLocked(directory, decisions); err != nil {
		return BacktestReviewDecision{}, err
	}
	return decision, nil
}
