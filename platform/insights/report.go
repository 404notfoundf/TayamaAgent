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

const (
	maxTrendCases       = 20
	DefaultMaxArchives  = 200
	MaxArchiveScanLimit = 1000
)

type TrendRequest struct {
	Agent string
	Case  string
}

type ReportOptions struct {
	Trends      []TrendRequest
	HistoryDir  string
	MaxArchives int
}

type archivedSession struct {
	runID   string
	session Session
}

type archivedSessionVersion struct {
	source  string
	id      string
	digests map[string]bool
	runIDs  []string
}

type archiveScan struct {
	archives                []archivedSession
	issues                  []map[string]any
	availableKnowledgeRuns  int
	scannedKnowledgeRuns    int
	truncated               bool
	uniqueSessions          int
	multipleVersionSessions int
	sessionsWithSignals     int
}

type modelAggregate struct {
	Provider     string
	Name         string
	Version      string
	SessionCount int
}

type metricsAggregate struct {
	sessionsWithMetrics int
	models              map[string]*modelAggregate
	usage               SessionUsage
	toolCalls           int
	toolNames           map[string]int
	turns               int64
	durationMS          int64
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
	maxArchives := options.MaxArchives
	if maxArchives == 0 {
		maxArchives = DefaultMaxArchives
	}
	if maxArchives < 1 || maxArchives > MaxArchiveScanLimit {
		return nil, contracts.Errorf("--max-archives 必须在 1 到 %d 之间", MaxArchiveScanLimit)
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
	return agentruntime.WithRunReferenceTransaction(func(
		transaction *agentruntime.RunReferenceTransaction,
	) (map[string]any, error) {
		scan, err := loadArchivedSessions(root, maxArchives)
		if err != nil {
			return nil, err
		}
		archives := scan.archives
		issues := scan.issues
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
					"session_source": archive.session.Source,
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
				if archive.session.Metrics != nil {
					metrics := archive.session.Metrics
					finding["session_model"] = metrics.Model
					finding["session_token_usage"] = metrics.Usage
					finding["session_turns"] = metrics.Turns
					finding["session_duration_ms"] = metrics.DurationMS
					finding["session_tool_calls"] = metrics.ToolCalls
				}
				findings = append(findings, finding)
			}
		}
		metricsSummary := summarizeSessionMetrics(archives)
		sessionsWithMetrics := contracts.IntValue(metricsSummary["sessions_with_metrics"])
		status := "PASS"
		if len(issues) > 0 {
			status = "PARTIAL"
		}
		suffReasonSet := map[string]bool{}
		if len(archives) == 0 {
			suffReasonSet["no_archives"] = true
		} else if len(findings) == 0 {
			suffReasonSet["no_signals"] = true
		}
		if scan.truncated {
			suffReasonSet["scan_truncated"] = true
		}
		suffReasons := make([]string, 0, len(suffReasonSet))
		for _, reason := range []string{"no_archives", "no_signals", "scan_truncated"} {
			if suffReasonSet[reason] {
				suffReasons = append(suffReasons, reason)
			}
		}
		suffStatus := "usable"
		if len(suffReasons) > 0 {
			suffStatus = "insufficient"
		}
		evidence := map[string]any{
			"schema_version":    SchemaVersion,
			"generated_at":      contracts.NowISO(),
			"status":            status,
			"truncated":         scan.truncated,
			"archive_count":     len(archives),
			"signal_counts":     counts,
			"session_metrics":   metricsSummary,
			"findings":          findings,
			"score_histories":   scoreHistories,
			"issues":            issues,
			"reference_run_ids": referenceRunIDs,
			"coverage": map[string]any{
				"archive_scan_limit":        maxArchives,
				"available_knowledge_runs":  scan.availableKnowledgeRuns,
				"scanned_knowledge_runs":    scan.scannedKnowledgeRuns,
				"archive_count":             len(archives),
				"unique_session_count":      scan.uniqueSessions,
				"multiple_version_sessions": scan.multipleVersionSessions,
				"sessions_with_signals":     scan.sessionsWithSignals,
				"sessions_with_metrics":     sessionsWithMetrics,
			},
			"data_sufficiency": map[string]any{
				"status":  suffStatus,
				"reasons": suffReasons,
			},
		}
		evidenceBody, err := contracts.MarshalRedactedJSON(evidence)
		if err != nil {
			return nil, contracts.Errorf("无法编码洞察报告：%v", err)
		}
		run, err := transaction.CreateRun(root, "knowledge", map[string]any{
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
		card := reportCard(run.RunID, len(archives), len(findings), len(issues), scan.truncated, suffStatus, suffReasons)
		return transaction.FinishWithFiles(run, result, card, []agentruntime.RunFile{{
			Path: "evidence/report.json", Data: evidenceBody, Mode: 0o644,
		}})
	})
}

func summarizeSessionMetrics(archives []archivedSession) map[string]any {
	aggregate := metricsAggregate{
		models:    map[string]*modelAggregate{},
		toolNames: map[string]int{},
	}
	for _, archive := range archives {
		metrics := archive.session.Metrics
		if metrics == nil {
			continue
		}
		aggregate.sessionsWithMetrics++
		key := metrics.Model.Provider + "\x00" + metrics.Model.Name + "\x00" + metrics.Model.Version
		model := aggregate.models[key]
		if model == nil {
			model = &modelAggregate{
				Provider: metrics.Model.Provider,
				Name:     metrics.Model.Name,
				Version:  metrics.Model.Version,
			}
			aggregate.models[key] = model
		}
		model.SessionCount++
		aggregate.usage.InputTokens += metrics.Usage.InputTokens
		aggregate.usage.OutputTokens += metrics.Usage.OutputTokens
		aggregate.usage.CacheReadTokens += metrics.Usage.CacheReadTokens
		aggregate.usage.CacheWriteTokens += metrics.Usage.CacheWriteTokens
		aggregate.usage.ReasoningTokens += metrics.Usage.ReasoningTokens
		aggregate.usage.TotalTokens += metrics.Usage.TotalTokens
		aggregate.toolCalls += metrics.ToolCalls
		aggregate.turns += metrics.Turns
		aggregate.durationMS += metrics.DurationMS
		for _, name := range metrics.ToolNames {
			aggregate.toolNames[name]++
		}
	}
	keys := make([]string, 0, len(aggregate.models))
	for key := range aggregate.models {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	models := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		model := aggregate.models[key]
		models = append(models, map[string]any{
			"provider":      model.Provider,
			"name":          model.Name,
			"version":       model.Version,
			"session_count": model.SessionCount,
		})
	}
	return map[string]any{
		"sessions_with_metrics":    aggregate.sessionsWithMetrics,
		"sessions_without_metrics": len(archives) - aggregate.sessionsWithMetrics,
		"models":                   models,
		"token_usage":              aggregate.usage,
		"tool_calls":               aggregate.toolCalls,
		"tool_names":               aggregate.toolNames,
		"turns":                    aggregate.turns,
		"duration_ms":              aggregate.durationMS,
	}
}

func loadArchivedSessions(root string, maxArchives int) (archiveScan, error) {
	names, err := knowledgeRunIDs(root)
	if err != nil {
		return archiveScan{}, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	result := archiveScan{availableKnowledgeRuns: len(names)}
	archives := []archivedSession{}
	issues := []map[string]any{}
	seenSessions := map[string]bool{}
	reportedSourceRuns := map[string]bool{}
	versions := map[string]*archivedSessionVersion{}
	sessionsWithSignals := map[string]bool{}
	nextName := 0
	for index, runID := range names {
		if result.scannedKnowledgeRuns >= maxArchives {
			result.truncated = true
			break
		}
		result.scannedKnowledgeRuns++
		nextName = index + 1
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
		identity := sessionIdentity(session.Source, session.SessionID)
		duplicateKey := identity + "\x00" + digest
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
		version := versions[identity]
		if version == nil {
			version = &archivedSessionVersion{
				source: session.Source, id: session.SessionID, digests: map[string]bool{},
			}
			versions[identity] = version
		}
		version.digests[digest] = true
		version.runIDs = append(version.runIDs, runID)
		if len(session.Signals) > 0 {
			sessionsWithSignals[identity] = true
		}
	}
	if nextName < len(names) {
		result.truncated = true
	}
	if result.truncated {
		issues = append(issues, scanIssue(
			"archive_scan_truncated",
			contracts.Errorf("已达到归档扫描边界，尚有更早知识运行未读取"),
		))
	}
	identities := make([]string, 0, len(versions))
	for identity := range versions {
		identities = append(identities, identity)
	}
	sort.Strings(identities)
	for _, identity := range identities {
		version := versions[identity]
		if len(version.digests) < 2 {
			continue
		}
		result.multipleVersionSessions++
		issues = append(issues, map[string]any{
			"code":           "multiple_session_versions",
			"message":        "同一会话来源和编号存在多个内容版本，信号按版本分别统计",
			"session_source": version.source,
			"session_id":     version.id,
			"version_count":  len(version.digests),
			"run_ids":        version.runIDs,
		})
	}
	result.archives = archives
	result.issues = append(result.issues, issues...)
	result.uniqueSessions = len(versions)
	result.sessionsWithSignals = len(sessionsWithSignals)
	return result, nil
}

func sessionIdentity(source, id string) string {
	return source + "\x00" + id
}

func scanIssue(code string, err error) map[string]any {
	return map[string]any{
		"code": code, "message": contracts.RedactText(err.Error()),
	}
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

func reportCard(runID string, archives, findings, issues int, truncated bool,
	sufficiency string, reasons []string) string {
	status := "PASS"
	if issues > 0 {
		status = "PARTIAL"
	}
	truncatedText := "否"
	if truncated {
		truncatedText = "是"
	}
	reasonText := "无"
	if len(reasons) > 0 {
		reasonText = strings.Join(reasons, "、")
	}
	return "状态：" + status + "\n\n" +
		"会话洞察报告：" + runID + "\n" +
		"有效归档：" + strconv.Itoa(archives) + "\n" +
		"洞察信号：" + strconv.Itoa(findings) + "\n" +
		"扫描截断：" + truncatedText + "\n" +
		"数据充分性：" + sufficiency + "（" + reasonText + "）\n" +
		"数据问题：" + strconv.Itoa(issues) + "\n\n" +
		"报告只列出人工确认的会话信号和已有不可变回测历史，供后续审核知识缺口或规则改进。它不会修改知识库、规则、提示词或期望答案。"
}
