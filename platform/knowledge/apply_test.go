package knowledge

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func interruptedTransaction(t *testing.T, root, state string) (string, string) {
	t.Helper()
	existing := filepath.Join(root, "knowledge", "old.md")
	created := filepath.Join(root, "knowledge", "new.md")
	if err := os.MkdirAll(filepath.Dir(existing), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("new-old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("new-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	transaction := applyTransaction{
		SchemaVersion: applyTransactionSchemaVersion, State: state, Root: root,
		CreatedAt: contracts.NowISO(), Entries: []applyTransactionEntry{
			{
				Path: "knowledge/old.md", BeforeSHA256: digestText("old-old\n"),
				AfterSHA256:  digestText("new-old\n"),
				BeforeBase64: base64.StdEncoding.EncodeToString([]byte("old-old\n")),
				Existed:      true, Mode: 0o644,
			},
			{
				Path: "knowledge/new.md", AfterSHA256: digestText("new-file\n"),
				Existed: false, Mode: 0o644,
			},
		},
	}
	if err := writeApplyTransaction(root, transaction); err != nil {
		t.Fatal(err)
	}
	return existing, created
}

func TestRecoverApplyRollsBackIncompleteTransaction(t *testing.T) {
	root := t.TempDir()
	existing, created := interruptedTransaction(t, root, "applying")
	if err := recoverApplyLocked(root); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(existing)
	if err != nil || string(body) != "old-old\n" {
		t.Fatalf("中断事务没有恢复旧文件：%q，错误=%v", body, err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("中断事务没有删除新文件：%v", err)
	}
	if _, err := os.Stat(applyTransactionPath(root)); !os.IsNotExist(err) {
		t.Fatalf("恢复成功后事务日志仍存在：%v", err)
	}
}

func TestRecoverApplyRejectsTamperedBackupContent(t *testing.T) {
	root := t.TempDir()
	interruptedTransaction(t, root, RunApplicationApplying)
	transaction, err := readApplyTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	transaction.Entries[0].BeforeBase64 = base64.StdEncoding.EncodeToString([]byte("tampered\n"))
	if err := writeApplyTransaction(root, transaction); err != nil {
		t.Fatal(err)
	}
	if err := recoverApplyLocked(root); err == nil || !strings.Contains(err.Error(), "摘要") {
		t.Fatalf("恢复必须拒绝与 before_sha256 不一致的备份内容：%v", err)
	}
	if _, err := os.Stat(applyTransactionPath(root)); err != nil {
		t.Fatalf("恢复失败后必须保留事务日志：%v", err)
	}
}

func TestKnowledgeCandidateAndTransactionReadsAreBounded(t *testing.T) {
	root := t.TempDir()
	candidate := filepath.Join(root, "result.json")
	if err := os.WriteFile(candidate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(candidate, maxKnowledgeCandidateBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadResult(candidate); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限知识候选应被拒绝：%v", err)
	}
	if _, err := LoadProposal(candidate); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限知识提案应被拒绝：%v", err)
	}

	transaction := applyTransactionPath(root)
	if err := os.MkdirAll(filepath.Dir(transaction), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transaction, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(transaction, maxApplyTransactionBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readApplyTransaction(root); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限事务日志应被拒绝：%v", err)
	}
}

func TestRecoverRunApplicationFinalizesRollbackAfterCrash(t *testing.T) {
	root := t.TempDir()
	existing, created := interruptedTransaction(t, root, RunApplicationApplying)
	transaction, err := readApplyTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	const runID = "20261227-120000-knowledge-01"
	transaction.RunID = runID
	if err := writeApplyTransaction(root, transaction); err != nil {
		t.Fatal(err)
	}

	if err := RecoverRunApplication(root, func(RunApplication) error {
		return errors.New("runtime unavailable")
	}); err == nil {
		t.Fatal("运行终态写入失败时应返回错误")
	}
	body, err := os.ReadFile(existing)
	if err != nil || string(body) != "old-old\n" {
		t.Fatalf("中断事务没有恢复旧文件：%q，错误=%v", body, err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("中断事务没有删除新文件：%v", err)
	}
	if _, err := os.Stat(applyTransactionPath(root)); err != nil {
		t.Fatalf("运行终态未完成时必须保留事务日志：%v", err)
	}

	called := false
	if err := RecoverRunApplication(root, func(application RunApplication) error {
		called = true
		if application.RunID != runID || application.State != RunApplicationApplying ||
			len(application.Applied) != 0 {
			t.Fatalf("回滚恢复信息不完整：%+v", application)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("回滚恢复没有调用运行终态回调")
	}
	if _, err := os.Stat(applyTransactionPath(root)); !os.IsNotExist(err) {
		t.Fatalf("运行终态完成后事务日志未清理：%v", err)
	}
}

func TestApplyRecoversPendingTransactionBeforeNewWrite(t *testing.T) {
	root := t.TempDir()
	existing, created := interruptedTransaction(t, root, "applying")
	content := "# Next\n"
	result := Result{
		SchemaVersion: SchemaVersion, Action: ActionInit, Decision: DecisionUpdate,
		Changes: []Change{{Path: "knowledge/next.md", Content: content,
			AfterSHA256: digestText(normalizeNewlines(content))}},
	}
	if _, err := Apply(root, result); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(existing)
	if err != nil || string(body) != "old-old\n" {
		t.Fatalf("新 Apply 前没有恢复旧事务：%q，错误=%v", body, err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("新 Apply 前没有删除旧事务新文件：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "knowledge", "next.md")); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverCommittedTransactionOnlyCleansLog(t *testing.T) {
	root := t.TempDir()
	_, created := interruptedTransaction(t, root, "committed")
	if err := recoverApplyLocked(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(created); err != nil {
		t.Fatalf("已提交事务不应回滚文件：%v", err)
	}
	if _, err := os.Stat(applyTransactionPath(root)); !os.IsNotExist(err) {
		t.Fatalf("已提交事务日志未清理：%v", err)
	}
}

func TestApplyWithRunKeepsTransactionUntilRuntimeCompletes(t *testing.T) {
	root := t.TempDir()
	content := "# Applied\n"
	result := Result{
		SchemaVersion: SchemaVersion, Action: ActionInit, Decision: DecisionUpdate,
		Changes: []Change{{
			Path: "knowledge/applied.md", Content: content,
			AfterSHA256: digestText(normalizeNewlines(content)),
		}},
	}
	const runID = "20261227-120000-knowledge-01"
	if _, err := ApplyWithRun(root, result, runID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(applyTransactionPath(root)); err != nil {
		t.Fatalf("运行未完成时必须保留已提交知识事务：%v", err)
	}
	if err := RecoverRunApplication(root, func(RunApplication) error {
		return errors.New("runtime unavailable")
	}); err == nil {
		t.Fatal("运行完成失败时应返回错误")
	}
	if _, err := os.Stat(applyTransactionPath(root)); err != nil {
		t.Fatalf("运行完成失败时必须保留知识事务：%v", err)
	}
	called := false
	if err := RecoverRunApplication(root, func(application RunApplication) error {
		called = true
		if application.RunID != runID ||
			len(application.Applied) != 1 || application.Applied[0] != "knowledge/applied.md" {
			t.Fatalf("恢复的应用信息不完整：%+v", application)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("恢复流程没有调用运行完成回调")
	}
	if _, err := os.Stat(applyTransactionPath(root)); !os.IsNotExist(err) {
		t.Fatalf("运行完成后知识事务日志未清理：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "knowledge", "applied.md")); err != nil {
		t.Fatalf("已提交知识文件不应回滚：%v", err)
	}
	if err := CompleteRunApplication(root, runID); err != nil {
		t.Fatalf("完成清理应可重复调用：%v", err)
	}
}

func TestRecoverApplyKeepsLogOnExternalConflict(t *testing.T) {
	root := t.TempDir()
	existing, _ := interruptedTransaction(t, root, "applying")
	if err := os.WriteFile(existing, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recoverApplyLocked(root); err == nil || !strings.Contains(err.Error(), "外部修改") {
		t.Fatalf("外部修改应阻止自动恢复：%v", err)
	}
	if _, err := os.Stat(applyTransactionPath(root)); err != nil {
		t.Fatalf("冲突时事务日志必须保留：%v", err)
	}
}

func TestApplyWaitsForRepositoryKnowledgeLock(t *testing.T) {
	repo := t.TempDir()
	content := "# New\n"
	proposal := Result{
		SchemaVersion: SchemaVersion, Action: ActionInit, Decision: DecisionUpdate,
		Changes: []Change{{
			Path: "knowledge/new.md", Content: content,
			AfterSHA256: digestText(normalizeNewlines(content)),
		}},
	}
	lockPath, err := applyLockPath(repo)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := contracts.AcquireFileLock(lockPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, applyErr := Apply(repo, proposal)
		done <- applyErr
	}()
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("Apply 未等待已有写回锁：%v", err)
	default:
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if time.Since(started) < 100*time.Millisecond {
		t.Fatal("Apply 没有等待写回锁释放")
	}
}

func TestKnowledgeLockUsesCacheRoot(t *testing.T) {
	cache := t.TempDir()
	t.Setenv(contracts.CacheDirEnv, cache)
	path, err := applyLockPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(cache, "locks", "knowledge") + string(filepath.Separator)
	if !strings.HasPrefix(path, expected) {
		t.Fatalf("知识写回锁未位于统一缓存根目录：%s", path)
	}
}

func TestRollbackBackupsRestoresExistingAndNewFiles(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "existing.md")
	created := filepath.Join(root, "created.md")
	if err := os.WriteFile(existing, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := []writeBackup{
		{path: "existing.md", content: "old\n", existed: true, mode: 0o644},
		{path: "created.md", existed: false, mode: 0o644},
	}
	if err := os.WriteFile(existing, []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		t.Fatal(err)
	}
	errorsList := rollbackBackupsAtRoot(directory, backups, len(backups))
	_ = directory.Close()
	if len(errorsList) != 0 {
		t.Fatalf("回滚失败：%v", errorsList)
	}
	body, err := os.ReadFile(existing)
	if err != nil || string(body) != "old\n" {
		t.Fatalf("已有文件未恢复：%q，错误=%v", body, err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("新文件未删除：%v", err)
	}
}

func TestApplyReportsRollbackFailure(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first.md")
	if err := os.WriteFile(first, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := []writeBackup{{path: ".", existed: true, content: "old\n", mode: 0o644}}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		t.Fatal(err)
	}
	errorsList := rollbackBackupsAtRoot(directory, backups, 1)
	_ = directory.Close()
	if len(errorsList) == 0 ||
		!strings.Contains(errorsList[0].Error(), "恢复") {
		t.Fatalf("回滚失败应保留错误：%v", errorsList)
	}
}
