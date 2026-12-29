package knowledge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

type writeBackup struct {
	path    string
	content string
	raw     []byte
	existed bool
	mode    os.FileMode
}

const applyTransactionSchemaVersion = 1
const applyTransactionRelative = "runs/.tayama-knowledge-transaction.json"

func applyTransactionPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(applyTransactionRelative))
}

const (
	RunApplicationApplying  = "applying"
	RunApplicationCommitted = "committed"
)

type applyTransaction struct {
	SchemaVersion int                     `json:"schema_version"`
	State         string                  `json:"state"`
	Root          string                  `json:"root"`
	CreatedAt     string                  `json:"created_at"`
	RunID         string                  `json:"run_id,omitempty"`
	PreviousRunID string                  `json:"previous_run_id,omitempty"`
	Entries       []applyTransactionEntry `json:"entries"`
}

// RunApplication is a committed knowledge write whose runtime result still
// needs to be finalized.
type RunApplication struct {
	RunID         string
	PreviousRunID string
	Applied       []string
	State         string
}

type applyTransactionEntry struct {
	Path         string `json:"path"`
	BeforeSHA256 string `json:"before_sha256,omitempty"`
	AfterSHA256  string `json:"after_sha256"`
	BeforeBase64 string `json:"before_base64,omitempty"`
	Existed      bool   `json:"existed"`
	Mode         uint32 `json:"mode"`
}

func writeApplyTransaction(root string, transaction applyTransaction) error {
	root, err := repositoryRoot(root)
	if err != nil {
		return err
	}
	transaction.Root = root
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return writeApplyTransactionAtRoot(directory, root, transaction)
}

func writeApplyTransactionAtRoot(directory *os.Root, root string, transaction applyTransaction) error {
	body, err := json.MarshalIndent(transaction, "", "  ")
	if err != nil {
		return err
	}
	return contracts.WriteFileAtomicAtRoot(
		directory, applyTransactionRelative, append(body, '\n'), 0o600,
	)
}

func readApplyTransaction(root string) (applyTransaction, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return applyTransaction{}, err
	}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return applyTransaction{}, err
	}
	defer directory.Close()
	return readApplyTransactionAtRoot(directory, root)
}

func readApplyTransactionAtRoot(directory *os.Root, root string) (applyTransaction, error) {
	var transaction applyTransaction
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, applyTransactionRelative, maxApplyTransactionBytes,
	)
	if err != nil {
		return transaction, err
	}
	if truncated {
		return transaction, contracts.Errorf("知识写回事务日志超过大小上限")
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&transaction); err != nil {
		return transaction, contracts.Errorf("知识写回事务日志无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return transaction, contracts.Errorf("知识写回事务日志存在多余内容")
	}
	if transaction.SchemaVersion != applyTransactionSchemaVersion ||
		(transaction.State != RunApplicationApplying && transaction.State != RunApplicationCommitted) ||
		transaction.Root != root || len(transaction.Entries) == 0 {
		return transaction, contracts.Errorf("知识写回事务日志字段无效")
	}
	return transaction, nil
}

func applyLockPath(root string) (string, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return "", err
	}
	cache, err := contracts.CacheRoot()
	if err != nil {
		return "", contracts.Errorf("无法定位知识写回锁目录：%v", err)
	}
	digest := contracts.SHA256Bytes([]byte(root))
	return filepath.Join(cache, "locks", "knowledge", digest[:24]+".lock"), nil
}

func rollbackBackupsAtRoot(root *os.Root, backups []writeBackup, count int) []error {
	errorsList := []error{}
	if count > len(backups) {
		count = len(backups)
	}
	for index := count - 1; index >= 0; index-- {
		item := backups[index]
		if item.existed {
			raw := item.raw
			if raw == nil {
				raw = []byte(item.content)
			}
			if err := contracts.WriteFileAtomicAtRoot(root, item.path, raw, item.mode); err != nil {
				errorsList = append(errorsList, contracts.Errorf("恢复 %s 失败：%v", item.path, err))
			}
			continue
		}
		if err := contracts.RemoveFileAtRoot(root, item.path); err != nil {
			errorsList = append(errorsList, contracts.Errorf("删除新文件 %s 失败：%v", item.path, err))
		}
	}
	return errorsList
}

func transactionEntries(backups []writeBackup, changes []Change) []applyTransactionEntry {
	entries := make([]applyTransactionEntry, len(backups))
	for index, backup := range backups {
		entry := applyTransactionEntry{
			Path: filepath.ToSlash(backup.path), AfterSHA256: changes[index].AfterSHA256,
			Existed: backup.existed, Mode: uint32(backup.mode.Perm()),
		}
		if backup.existed {
			entry.BeforeSHA256 = digestText(backup.content)
			raw := backup.raw
			if raw == nil {
				raw = []byte(backup.content)
			}
			entry.BeforeBase64 = base64.StdEncoding.EncodeToString(raw)
		}
		entries[index] = entry
	}
	return entries
}

type transactionFileState struct {
	exists bool
	digest string
}

func currentTransactionFileStateAtRoot(root *os.Root, relative string) (transactionFileState, error) {
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		root, filepath.FromSlash(relative), maxKnowledgeFileBytes,
	)
	if os.IsNotExist(err) {
		return transactionFileState{}, nil
	}
	if err != nil {
		return transactionFileState{}, err
	}
	if truncated {
		return transactionFileState{}, contracts.Errorf("事务恢复目标超过大小上限：%s", relative)
	}
	return transactionFileState{exists: true, digest: digestText(normalizeNewlines(string(data)))}, nil
}

func rollbackApplyLocked(root string, transaction applyTransaction) error {
	root, err := repositoryRoot(root)
	if err != nil {
		return err
	}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return rollbackApplyAtRoot(directory, transaction)
}

func rollbackApplyAtRoot(root *os.Root, transaction applyTransaction) error {
	type recoveryAction struct {
		path   string
		entry  applyTransactionEntry
		remove bool
	}
	actions := make([]recoveryAction, 0, len(transaction.Entries))
	conflicts := []string{}
	for _, entry := range transaction.Entries {
		target, err := safeTargetAtRoot(root, entry.Path)
		if err != nil {
			return contracts.Errorf("无法恢复知识事务：%v", err)
		}
		state, err := currentTransactionFileStateAtRoot(root, target)
		if err != nil {
			return err
		}
		switch {
		case entry.Existed && !state.exists:
			conflicts = append(conflicts, entry.Path+" 已被删除")
		case entry.Existed && state.digest == entry.BeforeSHA256:
		case entry.Existed && state.digest == entry.AfterSHA256:
			actions = append(actions, recoveryAction{path: target, entry: entry})
		case entry.Existed:
			conflicts = append(conflicts, entry.Path+" 内容已被外部修改")
		case !entry.Existed && !state.exists:
		case !entry.Existed && state.digest == entry.AfterSHA256:
			actions = append(actions, recoveryAction{path: target, entry: entry, remove: true})
		default:
			conflicts = append(conflicts, entry.Path+" 新文件已被外部修改")
		}
	}
	if len(conflicts) > 0 {
		return contracts.Errorf("知识事务恢复存在外部修改：%s；事务日志已保留", strings.Join(conflicts, "、"))
	}
	for index := len(actions) - 1; index >= 0; index-- {
		action := actions[index]
		if action.remove {
			if err := contracts.RemoveFileAtRoot(root, action.path); err != nil {
				return contracts.Errorf("删除事务中新文件失败 %s：%v；事务日志已保留", action.entry.Path, err)
			}
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(action.entry.BeforeBase64)
		if err != nil {
			return contracts.Errorf("事务原文件内容无效 %s：%v", action.entry.Path, err)
		}
		if digestText(normalizeNewlines(string(raw))) != action.entry.BeforeSHA256 {
			return contracts.Errorf("事务原文件摘要无效 %s；事务日志已保留", action.entry.Path)
		}
		if err := contracts.WriteFileAtomicAtRoot(
			root, action.path, raw, os.FileMode(action.entry.Mode),
		); err != nil {
			return contracts.Errorf("恢复事务文件失败 %s：%v；事务日志已保留", action.entry.Path, err)
		}
	}
	return nil
}

func recoverApplyLocked(root string) error {
	root, err := repositoryRoot(root)
	if err != nil {
		return err
	}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return recoverApplyAtRoot(directory, root)
}

func recoverApplyAtRoot(directory *os.Root, root string) error {
	transaction, err := readApplyTransactionAtRoot(directory, root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if transaction.State == RunApplicationCommitted {
		if transaction.RunID != "" {
			return contracts.Errorf("存在等待完成运行记录的知识应用：%s", transaction.RunID)
		}
		if err := contracts.RemoveFileAtRoot(directory, applyTransactionRelative); err != nil {
			return contracts.Errorf("无法清理已提交的知识事务日志：%v", err)
		}
		return nil
	}
	if transaction.RunID != "" {
		return contracts.Errorf("存在等待恢复运行记录的知识应用：%s", transaction.RunID)
	}
	if err := rollbackApplyAtRoot(directory, transaction); err != nil {
		return err
	}
	if err := contracts.RemoveFileAtRoot(directory, applyTransactionRelative); err != nil {
		return contracts.Errorf("无法清理已恢复的知识事务日志：%v", err)
	}
	return nil
}

func LoadResult(path string) (Result, error) {
	data, truncated, err := contracts.ReadRegularFile(path, maxKnowledgeCandidateBytes)
	if err != nil {
		return Result{}, contracts.Errorf("无法读取知识候选：%v", err)
	}
	if truncated {
		return Result{}, contracts.Errorf("知识候选超过 %d 字节大小上限", maxKnowledgeCandidateBytes)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var result Result
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return Result{}, contracts.Errorf("知识候选 JSON 无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Result{}, contracts.Errorf("知识候选 JSON 后存在多余内容")
	}
	return result, nil
}

func LoadProposal(path string) (Proposal, error) {
	data, truncated, err := contracts.ReadRegularFile(path, maxKnowledgeCandidateBytes)
	if err != nil {
		return Proposal{}, contracts.Errorf("无法读取知识候选：%v", err)
	}
	if truncated {
		return Proposal{}, contracts.Errorf("知识候选超过 %d 字节大小上限", maxKnowledgeCandidateBytes)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var proposal Proposal
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proposal); err != nil {
		return Proposal{}, contracts.Errorf("知识候选 JSON 无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Proposal{}, contracts.Errorf("知识候选 JSON 后存在多余内容")
	}
	return proposal, nil
}

func Apply(root string, result Result) (ApplyResult, error) {
	return apply(root, result, "", "")
}

// ApplyWithRun keeps the committed knowledge transaction until its runtime
// result is finalized.
func ApplyWithRun(root string, result Result, runID, previousRunID string) (ApplyResult, error) {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(runID) != runID {
		return ApplyResult{}, contracts.Errorf("知识应用运行 ID 无效")
	}
	if strings.TrimSpace(previousRunID) != previousRunID {
		return ApplyResult{}, contracts.Errorf("知识来源运行 ID 无效")
	}
	return apply(root, result, runID, previousRunID)
}

func apply(root string, result Result, runID, previousRunID string) (ApplyResult, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return ApplyResult{}, err
	}
	lockPath, err := applyLockPath(root)
	if err != nil {
		return ApplyResult{}, err
	}
	lock, err := contracts.AcquireFileLock(lockPath, 10*time.Second)
	if err != nil {
		return ApplyResult{}, contracts.Errorf("无法锁定知识写回：%v", err)
	}
	defer lock.Release()
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return ApplyResult{}, contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	if err := recoverApplyAtRoot(directory, root); err != nil {
		return ApplyResult{}, err
	}
	if result.SchemaVersion != SchemaVersion {
		return ApplyResult{}, contracts.Errorf("不支持的知识候选版本：%d", result.SchemaVersion)
	}
	if result.Action != ActionInit && result.Action != ActionSync && result.Action != ActionDistill {
		return ApplyResult{}, contracts.Errorf("知识候选 action 无效：%s", result.Action)
	}
	if result.Decision != DecisionUpdate {
		return ApplyResult{}, contracts.Errorf("知识候选没有可应用的 update 决定")
	}
	if len(result.Conflicts) > 0 {
		return ApplyResult{}, contracts.Errorf("知识候选仍包含冲突，不能应用")
	}
	if len(result.Changes) == 0 {
		return ApplyResult{}, contracts.Errorf("知识候选没有文件修改")
	}
	allowedDocs := map[string]bool{}
	if result.Action == ActionSync {
		for _, doc := range result.AffectedDocs {
			clean, pathErr := normalizeKnowledgePath(doc, false)
			if pathErr != nil {
				return ApplyResult{}, pathErr
			}
			allowedDocs[clean] = true
		}
	}
	seen := map[string]bool{}
	backups := make([]writeBackup, 0, len(result.Changes))
	var expectedPatch strings.Builder
	for _, change := range result.Changes {
		allowAgents := result.Action != ActionDistill
		clean, pathErr := normalizeKnowledgePath(change.Path, allowAgents)
		if pathErr != nil {
			return ApplyResult{}, pathErr
		}
		if seen[clean] {
			return ApplyResult{}, contracts.Errorf("知识候选重复修改：%s", clean)
		}
		seen[clean] = true
		if result.Action == ActionDistill && strings.ToLower(filepath.Ext(clean)) != ".md" {
			return ApplyResult{}, contracts.Errorf("对话回写只允许应用 Markdown：%s", clean)
		}
		if result.Action == ActionSync && clean != "AGENTS.md" && !allowedDocs[clean] {
			return ApplyResult{}, contracts.Errorf("同步候选超出受影响文档范围：%s", clean)
		}
		content := normalizeNewlines(change.Content)
		if strings.TrimSpace(content) == "" || len(content) > maxKnowledgeFileBytes {
			return ApplyResult{}, contracts.Errorf("候选内容为空或过大：%s", clean)
		}
		if digestText(content) != change.AfterSHA256 {
			return ApplyResult{}, contracts.Errorf("候选内容哈希不一致：%s", clean)
		}
		if contracts.ContainsCredential(content) {
			return ApplyResult{}, contracts.Errorf("候选知识包含疑似凭据：%s", clean)
		}
		target, targetErr := safeTargetAtRoot(directory, clean)
		if targetErr != nil {
			return ApplyResult{}, targetErr
		}
		current := ""
		existed := false
		var raw []byte
		mode := os.FileMode(0o644)
		file, info, statErr := contracts.InspectFileAtRoot(directory, target)
		if statErr == nil {
			if file == nil || !info.Mode().IsRegular() {
				return ApplyResult{}, contracts.Errorf("目标不是普通文件：%s", clean)
			}
			data, readErr := io.ReadAll(io.LimitReader(file, maxKnowledgeFileBytes+1))
			closeErr := file.Close()
			if readErr != nil {
				return ApplyResult{}, contracts.Errorf("无法读取目标文件 %s：%v", clean, readErr)
			}
			if closeErr != nil {
				return ApplyResult{}, contracts.Errorf("无法关闭目标文件 %s：%v", clean, closeErr)
			}
			if len(data) > maxKnowledgeFileBytes {
				return ApplyResult{}, contracts.Errorf("目标文件过大：%s", clean)
			}
			raw = append([]byte(nil), data...)
			current = normalizeNewlines(string(data))
			existed = true
			mode = info.Mode().Perm()
		} else if !os.IsNotExist(statErr) {
			return ApplyResult{}, contracts.Errorf("检查知识文件 %s 失败：%v", clean, statErr)
		}
		if existed && change.BeforeSHA256 == "" {
			return ApplyResult{}, contracts.Errorf("已有文件的候选缺少 before_sha256：%s", clean)
		}
		if existed && digestText(current) != change.BeforeSHA256 {
			return ApplyResult{}, contracts.Errorf("目标文件在候选生成后已经变化：%s", clean)
		}
		if !existed && change.BeforeSHA256 != "" {
			return ApplyResult{}, contracts.Errorf("新文件候选带有 before_sha256：%s", clean)
		}
		backups = append(backups, writeBackup{
			path: clean, content: current, raw: raw, existed: existed, mode: mode,
		})
		item := preparedChange{
			Change: Change{
				Path: clean, Content: content,
				BeforeSHA256: change.BeforeSHA256, AfterSHA256: change.AfterSHA256,
			},
			old: current, existed: existed,
		}
		expectedPatch.WriteString(renderPatch(item))
	}
	if result.ProposedPatch != "" && result.ProposedPatch != expectedPatch.String() {
		return ApplyResult{}, contracts.Errorf("知识候选 proposed_patch 与 changes 不一致")
	}
	transaction := applyTransaction{
		SchemaVersion: applyTransactionSchemaVersion, State: RunApplicationApplying, Root: root,
		CreatedAt: contracts.NowISO(), RunID: runID, PreviousRunID: previousRunID,
		Entries: transactionEntries(backups, result.Changes),
	}
	if err := writeApplyTransactionAtRoot(directory, root, transaction); err != nil {
		return ApplyResult{}, contracts.Errorf("无法写入知识事务日志：%v", err)
	}
	applied := []string{}
	for index, change := range result.Changes {
		backup := backups[index]
		if err := contracts.WriteFileAtomicAtRoot(
			directory, filepath.FromSlash(backup.path),
			[]byte(normalizeNewlines(change.Content)), backup.mode,
		); err != nil {
			rollbackErrors := rollbackBackupsAtRoot(directory, backups, index)
			if len(rollbackErrors) > 0 {
				messages := make([]string, len(rollbackErrors))
				for rollbackIndex, rollbackErr := range rollbackErrors {
					messages[rollbackIndex] = rollbackErr.Error()
				}
				return ApplyResult{}, contracts.Errorf("写入知识文件失败：%v；回滚失败：%s", err, strings.Join(messages, "；"))
			}
			return ApplyResult{}, contracts.Errorf("写入知识文件失败：%v；已回滚 %d 个文件", err, index)
		}
		applied = append(applied, change.Path)
	}
	transaction.State = RunApplicationCommitted
	if err := writeApplyTransactionAtRoot(directory, root, transaction); err != nil {
		if recoveryErr := rollbackApplyAtRoot(directory, transaction); recoveryErr != nil {
			return ApplyResult{}, contracts.Errorf("知识写回提交状态失败：%v；恢复也失败：%v", err, recoveryErr)
		}
		return ApplyResult{}, contracts.Errorf("知识写回提交状态失败：%v；已恢复原文件", err)
	}
	if runID == "" {
		_ = contracts.RemoveFileAtRoot(directory, applyTransactionRelative)
	}
	return ApplyResult{SchemaVersion: SchemaVersion, Status: "PASS", Applied: applied}, nil
}

// RecoverRunApplication repairs an interrupted knowledge transaction and
// finalizes a committed write while holding the repository knowledge lock.
func RecoverRunApplication(root string, complete func(RunApplication) error) error {
	root, err := repositoryRoot(root)
	if err != nil {
		return err
	}
	lockPath, err := applyLockPath(root)
	if err != nil {
		return err
	}
	lock, err := contracts.AcquireFileLock(lockPath, 10*time.Second)
	if err != nil {
		return contracts.Errorf("无法锁定知识写回：%v", err)
	}
	defer lock.Release()
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	transaction, err := readApplyTransactionAtRoot(directory, root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if transaction.RunID != "" && complete == nil {
		return contracts.Errorf("知识应用缺少运行终态恢复回调：%s", transaction.RunID)
	}
	if transaction.State == RunApplicationApplying {
		if err := rollbackApplyAtRoot(directory, transaction); err != nil {
			return err
		}
	}
	if transaction.RunID == "" {
		if err := contracts.RemoveFileAtRoot(directory, applyTransactionRelative); err != nil {
			return contracts.Errorf("无法清理已提交的知识事务日志：%v", err)
		}
		return nil
	}
	var applied []string
	if transaction.State == RunApplicationCommitted {
		applied = make([]string, 0, len(transaction.Entries))
		for _, entry := range transaction.Entries {
			applied = append(applied, entry.Path)
		}
	}
	if complete != nil {
		if err := complete(RunApplication{
			RunID: transaction.RunID, PreviousRunID: transaction.PreviousRunID,
			Applied: applied, State: transaction.State,
		}); err != nil {
			return err
		}
	}
	if err := contracts.RemoveFileAtRoot(directory, applyTransactionRelative); err != nil {
		return contracts.Errorf("无法清理已完成的知识事务日志：%v", err)
	}
	return nil
}

// CompleteRunApplication removes a committed knowledge transaction only when it
// belongs to the supplied run.
func CompleteRunApplication(root, runID string) error {
	root, err := repositoryRoot(root)
	if err != nil {
		return err
	}
	lockPath, err := applyLockPath(root)
	if err != nil {
		return err
	}
	lock, err := contracts.AcquireFileLock(lockPath, 10*time.Second)
	if err != nil {
		return contracts.Errorf("无法锁定知识写回：%v", err)
	}
	defer lock.Release()
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	transaction, err := readApplyTransactionAtRoot(directory, root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if transaction.RunID != runID {
		return nil
	}
	if transaction.State != RunApplicationCommitted {
		return contracts.Errorf("知识应用尚未提交：%s", runID)
	}
	if err := contracts.RemoveFileAtRoot(directory, applyTransactionRelative); err != nil {
		return contracts.Errorf("无法清理已完成的知识事务日志：%v", err)
	}
	return nil
}
