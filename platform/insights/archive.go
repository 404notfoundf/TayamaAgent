package insights

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	SchemaVersion         = 1
	ActionArchive         = "archive"
	ActionReport          = "report"
	maxSessionFileBytes   = 8 << 20
	maxMessages           = 5000
	maxSignals            = 5000
	maxSessionToolCalls   = 100000
	maxSessionMetricValue = int64(1_000_000_000_000_000)
)

var (
	sessionRunIDPattern   = regexp.MustCompile(`^\d{8}-\d{6}-(diagnose|gate|knowledge)-\d{2}$`)
	knowledgeRunIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-knowledge-\d{2}$`)
	messageIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	allowedRoles          = map[string]bool{
		"user": true, "assistant": true, "system": true, "tool": true,
	}
	allowedSignalKinds = []string{
		"supplement_knowledge",
		"redo_requested",
		"result_confirmed",
	}
)

type Session struct {
	SchemaVersion int             `json:"schema_version"`
	Source        string          `json:"source"`
	SessionID     string          `json:"session_id"`
	StartedAt     string          `json:"started_at,omitempty"`
	EndedAt       string          `json:"ended_at,omitempty"`
	Messages      []Message       `json:"messages"`
	Signals       []Signal        `json:"signals"`
	Metrics       *SessionMetrics `json:"metrics,omitempty"`
}

type SessionMetrics struct {
	Model      SessionModel `json:"model"`
	Usage      SessionUsage `json:"usage"`
	Turns      int64        `json:"turns"`
	DurationMS int64        `json:"duration_ms"`
	ToolCalls  int          `json:"tool_calls"`
	ToolNames  []string     `json:"tool_names,omitempty"`
	RequestID  string       `json:"request_id,omitempty"`
	Source     string       `json:"source,omitempty"`
}

type SessionModel struct {
	Provider   string         `json:"provider"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	Parameters map[string]any `json:"parameters"`
}

type SessionUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type Message struct {
	ID    string `json:"id"`
	Role  string `json:"role"`
	Text  string `json:"text"`
	RunID string `json:"run_id,omitempty"`
}

type Signal struct {
	Kind      string `json:"kind"`
	MessageID string `json:"message_id"`
	Note      string `json:"note,omitempty"`
}

func LoadSession(path string) (Session, error) {
	data, err := readSessionFile(path)
	if err != nil {
		return Session{}, err
	}
	return decodeSession(data)
}

func readSessionFile(path string) ([]byte, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, contracts.Errorf("会话文件路径无效：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(absolute), false)
	if err != nil {
		return nil, contracts.Errorf("无法打开会话目录：%v", err)
	}
	defer directory.Close()
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, filepath.Base(absolute), maxSessionFileBytes,
	)
	if err != nil {
		return nil, contracts.Errorf("无法读取会话文件：%v", err)
	}
	if truncated {
		return nil, contracts.Errorf("会话文件超过 8 MiB 上限")
	}
	return data, nil
}

func decodeSession(data []byte) (Session, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var session Session
	if err := decoder.Decode(&session); err != nil {
		return Session{}, contracts.Errorf("会话归档 JSON 无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Session{}, contracts.Errorf("会话归档 JSON 后存在多余内容")
	}
	if err := validateSession(&session); err != nil {
		return Session{}, err
	}
	return session, nil
}

func validateSession(session *Session) error {
	if session.SchemaVersion != SchemaVersion {
		return contracts.Errorf("不支持的会话归档版本：%d", session.SchemaVersion)
	}
	session.Source = strings.TrimSpace(session.Source)
	session.SessionID = strings.TrimSpace(session.SessionID)
	if !validLabel(session.Source) || !validLabel(session.SessionID) {
		return contracts.Errorf("会话来源或会话编号为空、过长或包含控制字符")
	}
	started, err := parseOptionalTime(session.StartedAt)
	if err != nil {
		return contracts.Errorf("会话开始时间无效")
	}
	ended, err := parseOptionalTime(session.EndedAt)
	if err != nil {
		return contracts.Errorf("会话结束时间无效")
	}
	if !started.IsZero() && !ended.IsZero() && ended.Before(started) {
		return contracts.Errorf("会话结束时间早于开始时间")
	}
	if len(session.Messages) == 0 || len(session.Messages) > maxMessages {
		return contracts.Errorf("会话消息数量必须在 1 到 %d 之间", maxMessages)
	}
	if len(session.Signals) > maxSignals {
		return contracts.Errorf("会话信号数量不能超过 %d", maxSignals)
	}
	if session.Signals == nil {
		session.Signals = []Signal{}
	}
	messages := make(map[string]Message, len(session.Messages))
	for index := range session.Messages {
		message := &session.Messages[index]
		message.ID = strings.TrimSpace(message.ID)
		message.Role = strings.TrimSpace(message.Role)
		message.RunID = strings.TrimSpace(message.RunID)
		if !messageIDPattern.MatchString(message.ID) {
			return contracts.Errorf("第 %d 条消息编号无效", index+1)
		}
		if _, exists := messages[message.ID]; exists {
			return contracts.Errorf("消息编号重复：%s", message.ID)
		}
		if !allowedRoles[message.Role] {
			return contracts.Errorf("第 %d 条消息角色无效", index+1)
		}
		if strings.TrimSpace(message.Text) == "" {
			return contracts.Errorf("第 %d 条消息内容为空", index+1)
		}
		if message.RunID != "" && !sessionRunIDPattern.MatchString(message.RunID) {
			return contracts.Errorf("第 %d 条消息引用的运行编号无效", index+1)
		}
		messages[message.ID] = *message
	}
	allowedSignals := signalKindSet()
	for index := range session.Signals {
		signal := &session.Signals[index]
		signal.Kind = strings.TrimSpace(signal.Kind)
		signal.MessageID = strings.TrimSpace(signal.MessageID)
		if !allowedSignals[signal.Kind] {
			return contracts.Errorf("第 %d 个会话信号类型无效", index+1)
		}
		message, exists := messages[signal.MessageID]
		if !exists {
			return contracts.Errorf("第 %d 个会话信号引用的消息不存在", index+1)
		}
		if message.Role != "user" {
			return contracts.Errorf("第 %d 个会话信号必须指向用户消息", index+1)
		}
	}
	if err := validateSessionMetrics(session.Metrics); err != nil {
		return err
	}
	return nil
}

func validateSessionMetrics(metrics *SessionMetrics) error {
	if metrics == nil {
		return nil
	}
	metrics.Model.Provider = strings.TrimSpace(metrics.Model.Provider)
	metrics.Model.Name = strings.TrimSpace(metrics.Model.Name)
	metrics.Model.Version = strings.TrimSpace(metrics.Model.Version)
	metrics.RequestID = strings.TrimSpace(metrics.RequestID)
	metrics.Source = strings.TrimSpace(metrics.Source)
	if !validLabel(metrics.Model.Provider) ||
		!validLabel(metrics.Model.Name) ||
		!validLabel(metrics.Model.Version) {
		return contracts.Errorf("会话模型提供方、名称或版本无效")
	}
	if metrics.RequestID != "" && !validLabel(metrics.RequestID) {
		return contracts.Errorf("会话请求编号无效")
	}
	if metrics.Source != "" && !validLabel(metrics.Source) {
		return contracts.Errorf("会话遥测来源无效")
	}
	if metrics.Model.Parameters == nil {
		metrics.Model.Parameters = map[string]any{}
	}
	for _, value := range []int64{
		metrics.Usage.InputTokens,
		metrics.Usage.OutputTokens,
		metrics.Usage.CacheReadTokens,
		metrics.Usage.CacheWriteTokens,
		metrics.Usage.ReasoningTokens,
		metrics.Usage.TotalTokens,
		metrics.Turns,
		metrics.DurationMS,
	} {
		if value < 0 || value > maxSessionMetricValue {
			return contracts.Errorf("会话遥测数值超出范围")
		}
	}
	sum := metrics.Usage.InputTokens + metrics.Usage.OutputTokens +
		metrics.Usage.CacheReadTokens + metrics.Usage.CacheWriteTokens
	if metrics.Usage.TotalTokens == 0 {
		metrics.Usage.TotalTokens = sum
	} else if metrics.Usage.TotalTokens != sum {
		return contracts.Errorf("会话 Token 总量与分项不一致")
	}
	if metrics.ToolCalls < 0 || metrics.ToolCalls > maxSessionToolCalls {
		return contracts.Errorf("会话工具调用数量超出范围")
	}
	if len(metrics.ToolNames) > metrics.ToolCalls {
		return contracts.Errorf("会话工具名称数量超过工具调用数量")
	}
	seenTools := map[string]bool{}
	for index := range metrics.ToolNames {
		name := strings.TrimSpace(metrics.ToolNames[index])
		if !validLabel(name) || seenTools[name] {
			return contracts.Errorf("第 %d 个会话工具名称无效或重复", index+1)
		}
		seenTools[name] = true
		metrics.ToolNames[index] = name
	}
	return nil
}

func validLabel(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	return true
}

func parseOptionalTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, value)
}

func signalKindSet() map[string]bool {
	result := make(map[string]bool, len(allowedSignalKinds))
	for _, kind := range allowedSignalKinds {
		result[kind] = true
	}
	return result
}

func Archive(repoRoot string, session Session, consent bool) (map[string]any, error) {
	if !consent {
		return nil, contracts.Errorf("会话归档需要显式 --consent 确认")
	}
	if err := validateSession(&session); err != nil {
		return nil, err
	}
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	body, err := contracts.MarshalRedactedJSON(session)
	if err != nil {
		return nil, contracts.Errorf("无法编码脱敏会话：%v", err)
	}
	counts := signalCounts(session)
	var safeMetrics any
	if session.Metrics != nil {
		safeMetrics, err = contracts.RedactedJSONValue(session.Metrics)
		if err != nil {
			return nil, contracts.Errorf("无法脱敏会话遥测：%v", err)
		}
	}
	return agentruntime.WithRunReferenceTransaction(func(
		transaction *agentruntime.RunReferenceTransaction,
	) (map[string]any, error) {
		referenceRunIDs, err := verifyReferencedRuns(root, session)
		if err != nil {
			return nil, err
		}
		run, err := transaction.CreateRun(root, "knowledge", map[string]any{
			"knowledge_action": "session_archive",
			"insights_action":  ActionArchive,
			"session_id":       session.SessionID,
			"session_source":   session.Source,
			"consent":          true,
			"retention_policy": "knowledge-prune",
		})
		if err != nil {
			return nil, err
		}
		result := map[string]any{
			"status":            "PASS",
			"evidence_refs":     []string{"evidence/session.json"},
			"insights_action":   ActionArchive,
			"session_id":        session.SessionID,
			"session_source":    session.Source,
			"consent":           true,
			"retention_policy":  "knowledge-prune",
			"message_count":     len(session.Messages),
			"signal_counts":     counts,
			"session_sha256":    contracts.SHA256Bytes(body),
			"reference_run_ids": referenceRunIDs,
		}
		if safeMetrics != nil {
			result["session_metrics"] = safeMetrics
		}
		card := archiveCard(run.RunID, session, counts)
		return transaction.FinishWithFiles(run, result, card, []agentruntime.RunFile{{
			Path: "evidence/session.json", Data: body, Mode: 0o644,
		}})
	})
}

func verifyReferencedRuns(root string, session Session) ([]string, error) {
	referenceRunIDs := []string{}
	seen := map[string]bool{}
	for _, message := range session.Messages {
		if message.RunID == "" || seen[message.RunID] {
			continue
		}
		run, err := agentruntime.OpenRun(root, message.RunID)
		if err != nil {
			return nil, contracts.Errorf("会话消息引用的运行不存在或无效：%s", message.RunID)
		}
		if err := run.VerifyIntegrity(); err != nil {
			return nil, contracts.Errorf("会话消息引用的运行完整性校验失败：%s", message.RunID)
		}
		seen[message.RunID] = true
		referenceRunIDs = append(referenceRunIDs, message.RunID)
	}
	return referenceRunIDs, nil
}

func signalCounts(session Session) map[string]int {
	counts := map[string]int{}
	for _, kind := range allowedSignalKinds {
		counts[kind] = 0
	}
	for _, signal := range session.Signals {
		counts[signal.Kind]++
	}
	return counts
}

func archiveCard(runID string, session Session, counts map[string]int) string {
	card := "状态：PASS\n\n" +
		"会话已归档，运行编号：" + runID + "\n" +
		"会话编号：" + session.SessionID + "\n" +
		"消息数：" + strconv.Itoa(len(session.Messages)) + "\n" +
		"补充知识信号：" + strconv.Itoa(counts["supplement_knowledge"]) + "\n" +
		"要求重做信号：" + strconv.Itoa(counts["redo_requested"]) + "\n" +
		"确认有效信号：" + strconv.Itoa(counts["result_confirmed"]) + "\n"
	if session.Metrics != nil {
		metrics := session.Metrics
		card += "模型：" + contracts.RedactText(metrics.Model.Provider) + "/" +
			contracts.RedactText(metrics.Model.Name) + "@" +
			contracts.RedactText(metrics.Model.Version) + "\n" +
			"轮次：" + strconv.FormatInt(metrics.Turns, 10) + "\n" +
			"Token：" + strconv.FormatInt(metrics.Usage.TotalTokens, 10) + "\n" +
			"工具调用：" + strconv.Itoa(metrics.ToolCalls) + "\n" +
			"耗时（毫秒）：" + strconv.FormatInt(metrics.DurationMS, 10) + "\n"
	}
	return card + "\n" +
		"本次已获得显式同意。原始对话按现有凭据规则脱敏后保存；保留与清理由 `tayama-workflow knowledge prune` 管理，默认只预演。"
}

func readSessionEvidence(run *agentruntime.Run) (Session, []byte, error) {
	directory, err := contracts.OpenDirectoryRoot(run.Evidence, false)
	if err != nil {
		return Session{}, nil, err
	}
	defer directory.Close()
	data, truncated, err := contracts.ReadRegularFileAtRoot(directory, "session.json", maxSessionFileBytes)
	if err != nil {
		return Session{}, nil, err
	}
	if truncated {
		return Session{}, nil, contracts.Errorf("会话证据超过 8 MiB 上限")
	}
	session, err := decodeSession(data)
	return session, data, err
}

func knowledgeRunIDs(root string) ([]string, error) {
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
		if entry.IsDir() && knowledgeRunIDPattern.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}
