package runtime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"tayamaagent.local/platform/contracts"
)

const (
	runTransactionSchemaVersion       = 1
	runTransactionFileName            = ".tayama-run-transaction.json"
	runBackupPrefix                   = ".tayama-run-backup-"
	maxRunMetadataBytes         int64 = 4 << 20
	maxRunRestoreBytes          int64 = 64 << 20
)

type runTransaction struct {
	SchemaVersion int                   `json:"schema_version"`
	State         string                `json:"state"`
	Root          string                `json:"root"`
	MutableFiles  map[string]string     `json:"mutable_files"`
	Entries       []runTransactionEntry `json:"entries"`
}

type runTransactionEntry struct {
	Path         string `json:"path"`
	Existed      bool   `json:"existed"`
	BeforeSHA256 string `json:"before_sha256,omitempty"`
	AfterSHA256  string `json:"after_sha256"`
	Backup       string `json:"backup,omitempty"`
	Mode         uint32 `json:"mode"`
}

// RunFile is an additional run file committed together with a completed result.
type RunFile struct {
	Path string
	Data []byte
	Mode os.FileMode
}

type runFileChange struct {
	Path string
	Data []byte
	Mode os.FileMode
}

type runTransactionWrite struct {
	Path string
	Data []byte
	Mode os.FileMode
}

type runFileState struct {
	exists bool
	size   int64
	mode   os.FileMode
	digest string
}

type runFileContent struct {
	state runFileState
	data  []byte
}

func runTransactionPath(runPath string) string {
	return filepath.Join(runPath, runTransactionFileName)
}

func cleanRunFilePath(raw string) (string, error) {
	text := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	native := filepath.FromSlash(text)
	if text == "" || filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", contracts.Errorf("运行文件路径无效：%s", raw)
	}
	clean := filepath.ToSlash(filepath.Clean(native))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", contracts.Errorf("运行文件路径越界：%s", raw)
	}
	return clean, nil
}

func normalizeRunFilePathAtRoot(root *os.Root, raw string) (string, error) {
	clean, err := cleanRunFilePath(raw)
	if err != nil {
		return "", err
	}
	current := ""
	parts := strings.Split(clean, "/")
	for index, part := range parts {
		current = filepath.Join(current, filepath.FromSlash(part))
		info, err := root.Lstat(current)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return "", contracts.Errorf("无法检查运行文件路径 %s：%v", clean, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", contracts.Errorf("运行文件路径不能包含符号链接：%s", clean)
		}
		if index < len(parts)-1 {
			if !info.IsDir() {
				return "", contracts.Errorf("运行文件上级不是目录：%s", clean)
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return "", contracts.Errorf("运行文件不是普通文件：%s", clean)
		}
	}
	return clean, nil
}

func normalizeRunFilePath(runPath, raw string) (string, string, error) {
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return "", "", contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	clean, err := normalizeRunFilePathAtRoot(root, raw)
	if err != nil {
		return "", "", err
	}
	target := filepath.Join(runPath, filepath.FromSlash(clean))
	if !within(runPath, target) {
		return "", "", contracts.Errorf("运行文件路径越界：%s", raw)
	}
	return clean, target, nil
}

func openRunRegularFileAtRoot(root *os.Root, relative string) (*os.File, os.FileInfo, error) {
	clean, err := cleanRunFilePath(relative)
	if err != nil {
		return nil, nil, err
	}
	file, info, err := contracts.InspectFileAtRoot(root, filepath.FromSlash(clean))
	if err != nil {
		return nil, nil, err
	}
	if file == nil || !info.Mode().IsRegular() {
		return nil, nil, contracts.Errorf("运行文件不是普通文件：%s", clean)
	}
	return file, info, nil
}

func inspectRunFileAtRoot(root *os.Root, relative string) (runFileState, error) {
	file, info, err := openRunRegularFileAtRoot(root, relative)
	if os.IsNotExist(err) {
		return runFileState{}, nil
	}
	if err != nil {
		return runFileState{}, contracts.Errorf("无法检查运行文件 %s：%v", relative, err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return runFileState{}, contracts.Errorf("无法读取运行文件 %s：%v", relative, err)
	}
	return runFileState{
		exists: true, size: info.Size(), mode: info.Mode().Perm(),
		digest: hex.EncodeToString(digest.Sum(nil)),
	}, nil
}

func readRunFileAtRoot(root *os.Root, relative string, maxBytes int64) (runFileContent, error) {
	if maxBytes < 0 {
		return runFileContent{}, contracts.Errorf("运行文件读取上限不能为负数")
	}
	file, info, err := openRunRegularFileAtRoot(root, relative)
	if os.IsNotExist(err) {
		return runFileContent{}, nil
	}
	if err != nil {
		return runFileContent{}, contracts.Errorf("无法读取运行文件 %s：%v", relative, err)
	}
	defer file.Close()
	if info.Size() > maxBytes {
		return runFileContent{}, contracts.Errorf(
			"运行文件 %s 超过大小上限 %d 字节", relative, maxBytes,
		)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return runFileContent{}, contracts.Errorf("无法读取运行文件 %s：%v", relative, err)
	}
	if int64(len(data)) > maxBytes {
		return runFileContent{}, contracts.Errorf(
			"运行文件 %s 超过大小上限 %d 字节", relative, maxBytes,
		)
	}
	return runFileContent{
		state: runFileState{
			exists: true, size: int64(len(data)), mode: info.Mode().Perm(),
			digest: contracts.SHA256Bytes(data),
		},
		data: data,
	}, nil
}

func inspectRunFile(runPath, relative string) (runFileState, error) {
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return runFileState{}, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	return inspectRunFileAtRoot(root, relative)
}

func readRunFile(runPath, relative string, maxBytes int64) (runFileContent, error) {
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return runFileContent{}, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	return readRunFileAtRoot(root, relative, maxBytes)
}

func readRunIntegrityManifest(root *os.Root) (contracts.IntegrityManifest, error) {
	content, err := readRunFileAtRoot(
		root, contracts.IntegrityFileName, maxRunMetadataBytes,
	)
	if err != nil {
		return contracts.IntegrityManifest{}, contracts.Errorf("无法读取运行完整性清单：%v", err)
	}
	if !content.state.exists {
		return contracts.IntegrityManifest{}, contracts.Errorf("无法读取运行完整性清单：%v", os.ErrNotExist)
	}
	var manifest contracts.IntegrityManifest
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(content.data, []byte{0xef, 0xbb, 0xbf})))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return contracts.IntegrityManifest{}, contracts.Errorf("运行完整性清单无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return contracts.IntegrityManifest{}, contracts.Errorf("运行完整性清单存在多余内容")
	}
	return manifest, nil
}

func nextRunIntegrityManifest(root *os.Root, changes []runFileChange) ([]byte, error) {
	manifest, err := readRunIntegrityManifest(root)
	if err != nil {
		return nil, err
	}
	excluded := map[string]bool{contracts.IntegrityFileName: true}
	for _, name := range manifest.Excluded {
		excluded[name] = true
	}
	files := make(map[string]string, len(manifest.Files)+len(changes))
	for name, digest := range manifest.Files {
		files[name] = digest
	}
	for name := range files {
		if mutableRunFile(name) {
			delete(files, name)
		}
	}
	mutable, err := currentMutableRunDigests(root)
	if err != nil {
		return nil, err
	}
	for name, digest := range mutable {
		if !excluded[name] {
			files[name] = digest
		}
	}
	for _, change := range changes {
		if excluded[change.Path] || strings.HasPrefix(filepath.Base(change.Path), ".tayama-") {
			return nil, contracts.Errorf("运行事务不能修改排除路径：%s", change.Path)
		}
		files[change.Path] = contracts.SHA256Bytes(change.Data)
	}
	manifest.CreatedAt = contracts.NowISO()
	manifest.Files = files
	return contracts.MarshalRedactedJSON(manifest)
}

func mutableRunFile(name string) bool {
	return strings.HasPrefix(name, "evidence/") || name == "patch.diff"
}

func currentMutableRunDigests(root *os.Root) (map[string]string, error) {
	result := map[string]string{}
	evidenceInfo, err := root.Lstat("evidence")
	if err == nil {
		if evidenceInfo.Mode()&os.ModeSymlink != 0 {
			return nil, contracts.Errorf("运行证据目录不能是符号链接")
		}
		if !evidenceInfo.IsDir() {
			return nil, contracts.Errorf("运行证据路径不是目录")
		}
		err = fs.WalkDir(root.FS(), "evidence", func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if path == "evidence" {
				if !entry.IsDir() {
					return contracts.Errorf("运行证据路径不是目录")
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			name := filepath.ToSlash(path)
			if strings.HasPrefix(filepath.Base(name), ".tayama-") {
				return nil
			}
			digest, err := contracts.FileSHA256AtRoot(root, filepath.FromSlash(name))
			if err != nil {
				return err
			}
			result[name] = digest
			return nil
		})
		if err != nil {
			return nil, contracts.Errorf("无法扫描可变运行文件：%v", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, contracts.Errorf("无法检查运行证据目录：%v", err)
	}
	patchState, err := inspectRunFileAtRoot(root, "patch.diff")
	if err != nil {
		return nil, err
	}
	if patchState.exists {
		result["patch.diff"] = patchState.digest
	}
	return result, nil
}

func writeRunBackup(root *os.Root, runPath, relative, expectedDigest string) (string, error) {
	source, _, err := openRunRegularFileAtRoot(root, relative)
	if err != nil {
		return "", contracts.Errorf("无法打开运行事务备份来源 %s：%v", relative, err)
	}
	defer source.Close()
	handle, err := os.CreateTemp(runPath, runBackupPrefix+"*")
	if err != nil {
		return "", contracts.Errorf("无法创建运行事务备份：%v", err)
	}
	name := filepath.Base(handle.Name())
	committed := false
	defer func() {
		if !committed {
			_ = handle.Close()
			_ = os.Remove(handle.Name())
		}
	}()
	if err := handle.Chmod(0o600); err != nil {
		return "", err
	}
	digest := sha256.New()
	if _, err := io.Copy(io.MultiWriter(handle, digest), source); err != nil {
		return "", err
	}
	actualDigest := hex.EncodeToString(digest.Sum(nil))
	if actualDigest != expectedDigest {
		return "", contracts.Errorf("运行事务备份来源在复制期间发生变化：%s", relative)
	}
	if err := handle.Sync(); err != nil {
		return "", err
	}
	if err := handle.Close(); err != nil {
		return "", err
	}
	committed = true
	return name, nil
}

func marshalRunTransaction(transaction runTransaction) ([]byte, error) {
	body, err := json.MarshalIndent(transaction, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func writeRunTransactionJournal(runPath string, transaction runTransaction) error {
	body, err := marshalRunTransaction(transaction)
	if err != nil {
		return err
	}
	// shortcut: os.Root 没有 rename，日志的原子替换仍按路径提交，待标准库支持后再收紧。
	if err := contracts.WriteFileAtomic(runTransactionPath(runPath), body, 0o600); err != nil {
		return contracts.Errorf("无法写入运行事务日志：%v", err)
	}
	return nil
}

func readRunTransactionJournal(root *os.Root, runPath string) (runTransaction, error) {
	var transaction runTransaction
	content, err := readRunFileAtRoot(
		root, runTransactionFileName, maxRunMetadataBytes,
	)
	if err != nil {
		return transaction, err
	}
	if !content.state.exists {
		return transaction, os.ErrNotExist
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(content.data, []byte{0xef, 0xbb, 0xbf})))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&transaction); err != nil {
		return transaction, contracts.Errorf("运行事务日志无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return transaction, contracts.Errorf("运行事务日志存在多余内容")
	}
	if transaction.SchemaVersion != runTransactionSchemaVersion ||
		(transaction.State != "applying" && transaction.State != "committed") ||
		transaction.Root != runPath || len(transaction.Entries) == 0 {
		return transaction, contracts.Errorf("运行事务日志字段无效")
	}
	seen := map[string]bool{}
	for index, entry := range transaction.Entries {
		clean, err := normalizeRunFilePathAtRoot(root, entry.Path)
		if err != nil {
			return transaction, err
		}
		if clean != entry.Path || seen[clean] || strings.HasPrefix(filepath.Base(clean), ".tayama-") {
			return transaction, contracts.Errorf("运行事务路径无效：%s", entry.Path)
		}
		seen[clean] = true
		if entry.Mode == 0 || entry.AfterSHA256 == "" || entry.Existed && entry.BeforeSHA256 == "" {
			return transaction, contracts.Errorf("运行事务条目无效：%s", entry.Path)
		}
		if entry.Existed && (entry.Backup == "" ||
			entry.Backup != filepath.Base(entry.Backup) ||
			!strings.HasPrefix(entry.Backup, runBackupPrefix)) {
			return transaction, contracts.Errorf("运行事务备份路径无效：%s", entry.Path)
		}
		if index == len(transaction.Entries)-1 && clean != contracts.IntegrityFileName {
			return transaction, contracts.Errorf("运行事务最后一项必须是完整性清单")
		}
		if clean == "" {
			return transaction, contracts.Errorf("运行事务目标无效：%s", entry.Path)
		}
	}
	if seen[contracts.IntegrityFileName] != true ||
		transaction.Entries[len(transaction.Entries)-1].Path != contracts.IntegrityFileName {
		return transaction, contracts.Errorf("运行事务缺少完整性清单")
	}
	for name, digest := range transaction.MutableFiles {
		clean, err := normalizeRunFilePathAtRoot(root, name)
		if err != nil {
			return transaction, err
		}
		if clean != name || !mutableRunFile(name) || digest == "" {
			return transaction, contracts.Errorf("运行事务可变文件字段无效：%s", name)
		}
	}
	return transaction, nil
}

func cleanupRunBackups(root *os.Root, transaction *runTransaction) error {
	names := map[string]bool{}
	if transaction != nil {
		for _, entry := range transaction.Entries {
			if entry.Backup != "" {
				names[entry.Backup] = true
			}
		}
	} else {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), runBackupPrefix) {
				names[entry.Name()] = true
			}
		}
	}
	for name := range names {
		if name != filepath.Base(name) || !strings.HasPrefix(name, runBackupPrefix) {
			return contracts.Errorf("运行事务备份路径无效：%s", name)
		}
		info, err := root.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return contracts.Errorf("运行事务备份不是普通文件：%s", name)
		}
		if err := root.Remove(name); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func beginRunTransaction(runPath string, changes []runFileChange) (runTransaction, []runTransactionWrite, error) {
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return runTransaction{}, nil, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	transaction := runTransaction{
		SchemaVersion: runTransactionSchemaVersion, State: "applying", Root: runPath,
	}
	writes := make([]runTransactionWrite, 0, len(changes))
	seen := map[string]bool{}
	for _, change := range changes {
		clean, err := normalizeRunFilePathAtRoot(root, change.Path)
		if err != nil {
			return transaction, nil, err
		}
		if clean != change.Path || seen[clean] || strings.HasPrefix(filepath.Base(clean), ".tayama-") ||
			clean == contracts.IntegrityFileName {
			return transaction, nil, contracts.Errorf("运行事务路径无效：%s", change.Path)
		}
		seen[clean] = true
		if change.Mode == 0 {
			change.Mode = 0o644
		}
		writes = append(writes, runTransactionWrite{
			Path: clean, Data: append([]byte(nil), change.Data...), Mode: change.Mode.Perm(),
		})
	}
	mutable, err := currentMutableRunDigests(root)
	if err != nil {
		return transaction, nil, err
	}
	transaction.MutableFiles = mutable
	manifest, err := nextRunIntegrityManifest(root, changes)
	if err != nil {
		return transaction, nil, err
	}
	writes = append(writes, runTransactionWrite{
		Path: contracts.IntegrityFileName, Data: manifest, Mode: 0o644,
	})
	for index, write := range writes {
		state, err := inspectRunFileAtRoot(root, write.Path)
		if err != nil {
			_ = cleanupRunBackups(root, &transaction)
			return transaction, nil, err
		}
		if state.exists && state.size > maxRunRestoreBytes {
			_ = cleanupRunBackups(root, &transaction)
			return transaction, nil, contracts.Errorf(
				"运行事务不能备份超过 %d 字节的文件：%s",
				maxRunRestoreBytes, write.Path,
			)
		}
		mode := write.Mode
		if state.exists && state.mode != 0 {
			mode = state.mode
		}
		entry := runTransactionEntry{
			Path: write.Path, Existed: state.exists, BeforeSHA256: state.digest,
			AfterSHA256: contracts.SHA256Bytes(write.Data), Mode: uint32(mode.Perm()),
		}
		if state.exists {
			backup, err := writeRunBackup(root, runPath, write.Path, state.digest)
			if err != nil {
				_ = cleanupRunBackups(root, &transaction)
				return transaction, nil, err
			}
			entry.Backup = backup
			transaction.Entries = append(transaction.Entries, entry)
		} else {
			transaction.Entries = append(transaction.Entries, entry)
		}
		writes[index].Mode = mode
	}
	if err := writeRunTransactionJournal(runPath, transaction); err != nil {
		_ = cleanupRunBackups(root, &transaction)
		return transaction, nil, err
	}
	return transaction, writes, nil
}

func sameRunFileState(state runFileState, exists bool, digest string) bool {
	if !exists {
		return !state.exists
	}
	return state.exists && state.digest == digest
}

func readRunBackup(root *os.Root, entry runTransactionEntry) ([]byte, error) {
	if err := validateRunBackupEntry(entry); err != nil {
		return nil, err
	}
	content, err := readRunFileAtRoot(root, entry.Backup, maxRunRestoreBytes)
	if err != nil {
		return nil, contracts.Errorf("无法读取运行事务备份 %s：%v", entry.Path, err)
	}
	if !content.state.exists {
		return nil, contracts.Errorf("无法读取运行事务备份 %s：%v", entry.Path, os.ErrNotExist)
	}
	if content.state.digest != entry.BeforeSHA256 {
		return nil, contracts.Errorf("运行事务备份摘要不一致：%s", entry.Path)
	}
	return content.data, nil
}

func inspectRunBackup(root *os.Root, entry runTransactionEntry) (runFileState, error) {
	if err := validateRunBackupEntry(entry); err != nil {
		return runFileState{}, err
	}
	state, err := inspectRunFileAtRoot(root, entry.Backup)
	if err != nil {
		return runFileState{}, contracts.Errorf("无法读取运行事务备份 %s：%v", entry.Path, err)
	}
	if !state.exists {
		return runFileState{}, contracts.Errorf("无法读取运行事务备份 %s：%v", entry.Path, os.ErrNotExist)
	}
	if state.digest != entry.BeforeSHA256 {
		return runFileState{}, contracts.Errorf("运行事务备份摘要不一致：%s", entry.Path)
	}
	if state.size > maxRunRestoreBytes {
		return runFileState{}, contracts.Errorf(
			"运行事务备份 %s 超过恢复大小上限 %d 字节",
			entry.Path, maxRunRestoreBytes,
		)
	}
	return state, nil
}

func validateRunBackupEntry(entry runTransactionEntry) error {
	if entry.Backup == "" || entry.Backup != filepath.Base(entry.Backup) ||
		!strings.HasPrefix(entry.Backup, runBackupPrefix) {
		return contracts.Errorf("运行事务备份路径无效：%s", entry.Path)
	}
	return nil
}

func finishRunTransactionAtRoot(root *os.Root, transaction *runTransaction) error {
	if err := cleanupRunBackups(root, transaction); err != nil {
		return contracts.Errorf("无法清理运行事务备份：%v", err)
	}
	if err := contracts.RemoveFileAtRoot(root, runTransactionFileName); err != nil && !os.IsNotExist(err) {
		return contracts.Errorf("无法清理运行事务日志：%v", err)
	}
	return nil
}

func recoverRunTransactionLocked(runPath string) error {
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	return recoverRunTransactionAtRoot(root, runPath)
}

func recoverRunTransactionAtRoot(root *os.Root, runPath string) error {
	info, err := root.Lstat(runTransactionFileName)
	if os.IsNotExist(err) {
		return cleanupRunBackups(root, nil)
	}
	if err != nil {
		return contracts.Errorf("无法检查运行事务日志：%v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return contracts.Errorf("运行事务日志不是普通文件")
	}
	transaction, err := readRunTransactionJournal(root, runPath)
	if err != nil {
		return err
	}
	type rollbackAction struct {
		entry  runTransactionEntry
		target string
	}
	actions := []rollbackAction{}
	conflicts := []string{}
	for _, entry := range transaction.Entries {
		clean, pathErr := normalizeRunFilePathAtRoot(root, entry.Path)
		if pathErr != nil {
			return pathErr
		}
		target := filepath.Join(runPath, filepath.FromSlash(clean))
		state, stateErr := inspectRunFileAtRoot(root, entry.Path)
		if stateErr != nil {
			return stateErr
		}
		switch transaction.State {
		case "committed":
			if !sameRunFileState(state, true, entry.AfterSHA256) {
				conflicts = append(conflicts, entry.Path+" 与提交内容不一致")
			}
		case "applying":
			if sameRunFileState(state, entry.Existed, entry.BeforeSHA256) {
				continue
			}
			if !sameRunFileState(state, true, entry.AfterSHA256) {
				conflicts = append(conflicts, entry.Path+" 已被外部修改")
				continue
			}
			action := rollbackAction{entry: entry, target: target}
			if entry.Existed {
				if _, err := inspectRunBackup(root, entry); err != nil {
					return err
				}
			}
			actions = append(actions, action)
		}
	}
	if len(conflicts) > 0 {
		return contracts.Errorf("运行事务恢复存在冲突：%s；事务日志已保留",
			strings.Join(conflicts, "、"))
	}
	if transaction.State == "committed" {
		if err := contracts.VerifyIntegrityManifest(runPath); err != nil {
			return contracts.IntegrityErrorf("已提交运行事务的完整性校验失败：%v", err)
		}
		if _, err := traceHead(filepath.Join(runPath, "trace.jsonl")); err != nil {
			return contracts.IntegrityErrorf("已提交运行事务的 Trace 校验失败：%v", err)
		}
		return finishRunTransactionAtRoot(root, &transaction)
	}
	for index := len(actions) - 1; index >= 0; index-- {
		action := actions[index]
		if action.entry.Existed {
			data, err := readRunBackup(root, action.entry)
			if err != nil {
				return contracts.Errorf("恢复运行文件 %s 失败：%v；事务日志已保留",
					action.entry.Path, err)
			}
			if err := contracts.WriteFileAtomic(action.target, data, os.FileMode(action.entry.Mode)); err != nil {
				return contracts.Errorf("恢复运行文件 %s 失败：%v；事务日志已保留",
					action.entry.Path, err)
			}
			continue
		}
		if err := os.Remove(action.target); err != nil && !os.IsNotExist(err) {
			return contracts.Errorf("删除运行事务新文件 %s 失败：%v；事务日志已保留",
				action.entry.Path, err)
		}
	}
	mutable, err := currentMutableRunDigests(root)
	if err != nil {
		return contracts.Errorf("运行事务回滚后的可变文件无效：%v；事务日志已保留", err)
	}
	if transaction.MutableFiles != nil && !maps.Equal(mutable, transaction.MutableFiles) {
		return contracts.Errorf("运行事务回滚后发现可变文件被外部修改；事务日志已保留")
	}
	allowMutable := func(name string) bool {
		return mutableRunFile(name)
	}
	if err := contracts.VerifyIntegrityManifestAllowing(runPath, allowMutable); err != nil {
		return contracts.IntegrityErrorf("运行事务回滚后的完整性校验失败：%v", err)
	}
	if _, err := traceHead(filepath.Join(runPath, "trace.jsonl")); err != nil {
		return contracts.IntegrityErrorf("运行事务回滚后的 Trace 校验失败：%v", err)
	}
	if err := contracts.WriteIntegrityManifest(runPath); err != nil {
		return contracts.Errorf("无法重建回滚后的完整性清单：%v", err)
	}
	if err := contracts.VerifyIntegrityManifest(runPath); err != nil {
		return contracts.IntegrityErrorf("重建后的运行完整性校验失败：%v", err)
	}
	return finishRunTransactionAtRoot(root, &transaction)
}

func commitRunFilesLocked(run *Run, changes []runFileChange) error {
	transaction, writes, err := beginRunTransaction(run.Path, changes)
	if err != nil {
		return err
	}
	for _, write := range writes {
		_, target, pathErr := normalizeRunFilePath(run.Path, write.Path)
		if pathErr != nil {
			recoveryErr := recoverRunTransactionLocked(run.Path)
			if recoveryErr != nil {
				return contracts.Errorf("%v；恢复运行事务失败：%v", pathErr, recoveryErr)
			}
			return pathErr
		}
		if err := contracts.WriteFileAtomic(target, write.Data, write.Mode); err != nil {
			recoveryErr := recoverRunTransactionLocked(run.Path)
			if recoveryErr != nil {
				return contracts.Errorf("写入运行文件 %s 失败：%v；恢复运行事务失败：%v",
					write.Path, err, recoveryErr)
			}
			return contracts.Errorf("写入运行文件 %s 失败：%v；已回滚", write.Path, err)
		}
	}
	transaction.State = "committed"
	if err := writeRunTransactionJournal(run.Path, transaction); err != nil {
		recoveryErr := recoverRunTransactionLocked(run.Path)
		if recoveryErr != nil {
			return contracts.Errorf("提交运行事务失败：%v；恢复运行事务失败：%v", err, recoveryErr)
		}
		return contracts.Errorf("提交运行事务失败：%v；已回滚", err)
	}
	root, err := contracts.OpenDirectoryRoot(run.Path, false)
	if err != nil {
		return contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	return finishRunTransactionAtRoot(root, &transaction)
}

func normalizeRunFiles(files []RunFile) ([]runFileChange, error) {
	return normalizeMutableRunFiles(files, false)
}

func normalizeMutableRunFiles(files []RunFile, allowPatch bool) ([]runFileChange, error) {
	changes := make([]runFileChange, 0, len(files))
	seen := map[string]bool{}
	for _, file := range files {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.ReplaceAll(file.Path, `\`, "/"))))
		allowed := strings.HasPrefix(clean, "evidence/") || allowPatch && clean == "patch.diff"
		if !allowed || seen[clean] {
			return nil, contracts.Errorf("运行文件必须位于 evidence/ 且不能重复：%s", file.Path)
		}
		if strings.HasPrefix(filepath.Base(clean), ".tayama-") {
			return nil, contracts.Errorf("运行附加文件路径无效：%s", file.Path)
		}
		seen[clean] = true
		mode := file.Mode.Perm()
		if mode == 0 {
			mode = 0o644
		}
		data := file.Data
		if utf8.Valid(data) {
			data = []byte(contracts.RedactText(string(data)))
		}
		changes = append(changes, runFileChange{
			Path: clean, Data: append([]byte(nil), data...), Mode: mode,
		})
	}
	return changes, nil
}
