package insights

import (
	"maps"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

const maxTrendCases = 20

type TrendRequest struct {
	Agent string
	Case  string
}

type ReportOptions struct {
	Trends     []TrendRequest
	HistoryDir string
}

type archivedSession struct {
	runID   string
	session Session
}

var signalRecommendations = map[string]string{
	"supplement_knowledge": "review_for_knowledge_update",
	"redo_requested":       "review_rule_or_skill",
	"result_confirmed":     "review_for_effective_example",
}

func Report(repoRoot string, options ReportOptions) (map[string]any, error) {
	if len(options.Trends) > maxTrendCases {
		return nil, contracts.Errorf("最多同时读取 %d 个回测 Case 的历史", maxTrendCases)
	}
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	scoreHistories := []map[string]any{}
	trendSpecs := []string{}
	seenTrends := map[string]bool{}
	for _, request := range options.Trends {
		agent := strings.TrimSpace(request.Agent)
		caseName := strings.TrimSpace(request.Case)
		if (agent != "diagnose" && agent != "gate") || caseName == "" {
			return nil, contracts.Errorf("--case 必须是 diagnose:<Case> 或 gate:<Case>")
		}
		key := agent + "\x00" + caseName
		if seenTrends[key] {
			continue
		}
		seenTrends[key] = true
		historyRoot := strings.TrimSpace(options.HistoryDir)
		if historyRoot == "" {
			historyRoot, err = evaluation.DefaultHistoryRoot(agent)
			if err != nil {
				return nil, err
			}
		}
		history, err := evaluation.LoadCaseHistory(historyRoot, agent, caseName)
		if err != nil {
			return nil, err
		}
		scoreHistories = append(scoreHistories, map[string]any{
			"agent": agent, "case": caseName, "history": history,
		})
		trendSpecs = append(trendSpecs, agent+":"+caseName)
	}
	archives, issues, err := loadArchivedSessions(root)
	if err != nil {
		return nil, err
	}
	counts := signalCounts(Session{})
	findings := []map[string]any{}
	referenceRunIDs := []string{}
	for _, archive := range archives {
		referenceRunIDs = append(referenceRunIDs, archive.runID)
		messages := make(map[string]Message, len(archive.session.Messages))
		for _, message := range archive.session.Messages {
			messages[message.ID] = message
		}
		for _, signal := range archive.session.Signals {
			counts[signal.Kind]++
			message := messages[signal.MessageID]
			finding := map[string]any{
				"kind":           signal.Kind,
				"recommendation": signalRecommendations[signal.Kind],
				"archive_run_id": archive.runID,
				"session_id":     archive.session.SessionID,
				"message_id":     message.ID,
				"evidence_ref":   "runs/" + archive.runID + "/evidence/session.json#" + message.ID,
				"excerpt":        excerpt(message.Text, 240),
			}
			if strings.TrimSpace(signal.Note) != "" {
				finding["note"] = contracts.RedactText(strings.TrimSpace(signal.Note))
			}
			if message.RunID != "" {
				finding["source_run_id"] = message.RunID
				finding["source_run_ref"] = "runs/" + message.RunID
			}
			findings = append(findings, finding)
		}
	}
	status := "PASS"
	if len(issues) > 0 {
		status = "PARTIAL"
	}
	evidence := map[string]any{
		"schema_version":    SchemaVersion,
		"generated_at":      contracts.NowISO(),
		"status":            status,
		"archive_count":     len(archives),
		"signal_counts":     counts,
		"findings":          findings,
		"score_histories":   scoreHistories,
		"issues":            issues,
		"reference_run_ids": referenceRunIDs,
	}
	evidenceBody, err := contracts.MarshalRedactedJSON(evidence)
	if err != nil {
		return nil, contracts.Errorf("无法编码洞察报告：%v", err)
	}
	run, err := agentruntime.CreateRun(root, "knowledge", map[string]any{
		"knowledge_action": "session_insights",
		"insights_action":  ActionReport,
		"trend_cases":      trendSpecs,
	})
	if err != nil {
		return nil, err
	}
	result := maps.Clone(evidence)
	result["evidence_refs"] = []string{"evidence/report.json"}
	result["insights_action"] = ActionReport
	card := reportCard(run.RunID, len(archives), len(findings), len(issues))
	return run.FinishWithFiles(result, card, []agentruntime.RunFile{{
		Path: "evidence/report.json", Data: evidenceBody, Mode: 0o644,
	}})
}

func loadArchivedSessions(root string) ([]archivedSession, []map[string]any, error) {
	names, err := knowledgeRunIDs(root)
	if err != nil {
		return nil, nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	archives := []archivedSession{}
	issues := []map[string]any{}
	seenSessions := map[string]bool{}
	reportedSourceRuns := map[string]bool{}
	for _, runID := range names {
		run, err := agentruntime.OpenRun(root, runID)
		if err != nil {
			if hasSessionEvidence(root, runID) {
				issues = append(issues, reportIssue(runID, "archive_unreadable", err))
			}
			continue
		}
		snapshot, err := run.Snapshot()
		if err != nil {
			if hasSessionEvidence(root, runID) {
				issues = append(issues, reportIssue(runID, "archive_unreadable", err))
			}
			continue
		}
		if contracts.String(snapshot.Input, "knowledge_action") != "session_archive" {
			continue
		}
		if !contracts.Bool(snapshot.Input, "consent") || !contracts.Bool(snapshot.Result, "consent") {
			issues = append(issues, reportIssue(runID, "consent_missing", contracts.Errorf("归档缺少显式同意记录")))
			continue
		}
		session, data, err := readSessionEvidence(run)
		if err != nil {
			issues = append(issues, reportIssue(runID, "session_evidence_invalid", err))
			continue
		}
		digest := contracts.SHA256Bytes(data)
		if contracts.String(snapshot.Result, "session_sha256") != digest {
			issues = append(issues, reportIssue(
				runID, "session_digest_mismatch", contracts.Errorf("会话证据摘要与归档结果不一致"),
			))
			continue
		}
		if contracts.String(snapshot.Result, "session_id") != session.SessionID ||
			contracts.String(snapshot.Input, "session_id") != session.SessionID {
			issues = append(issues, reportIssue(
				runID, "session_identity_mismatch", contracts.Errorf("会话证据身份与运行记录不一致"),
			))
			continue
		}
		duplicateKey := session.SessionID + "\x00" + digest
		if seenSessions[duplicateKey] {
			issues = append(issues, reportIssue(
				runID, "duplicate_archive", contracts.Errorf("重复的会话归档已跳过"),
			))
			continue
		}
		seenSessions[duplicateKey] = true
		for _, message := range session.Messages {
			if message.RunID == "" || reportedSourceRuns[runID+"\x00"+message.RunID] {
				continue
			}
			reportedSourceRuns[runID+"\x00"+message.RunID] = true
			source, openErr := agentruntime.OpenRun(root, message.RunID)
			if openErr == nil {
				openErr = source.VerifyIntegrity()
			}
			if openErr != nil {
				issues = append(issues, reportIssue(
					runID, "source_run_unavailable", contracts.Errorf("会话引用的运行 %s 当前不可用", message.RunID),
				))
			}
		}
		archives = append(archives, archivedSession{runID: runID, session: session})
	}
	return archives, issues, nil
}

func hasSessionEvidence(root, runID string) bool {
	evidence, err := contracts.OpenDirectoryRoot(filepath.Join(root, "runs", runID, "evidence"), false)
	if err != nil {
		return false
	}
	defer evidence.Close()
	info, err := evidence.Lstat("session.json")
	return err == nil && info.Mode().IsRegular()
}

func reportIssue(runID, code string, err error) map[string]any {
	return map[string]any{
		"run_id": runID, "code": code, "message": contracts.RedactText(err.Error()),
	}
}

func excerpt(text string, limit int) string {
	text = contracts.RedactText(strings.TrimSpace(text))
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

func reportCard(runID string, archives, findings, issues int) string {
	status := "PASS"
	if issues > 0 {
		status = "PARTIAL"
	}
	return "状态：" + status + "\n\n" +
		"会话洞察报告：" + runID + "\n" +
		"有效归档：" + strconv.Itoa(archives) + "\n" +
		"洞察信号：" + strconv.Itoa(findings) + "\n" +
		"数据问题：" + strconv.Itoa(issues) + "\n\n" +
		"报告只列出人工确认的会话信号和已有不可变回测历史，供后续审核知识缺口或规则改进。它不会修改知识库、规则、提示词或期望答案。"
}
