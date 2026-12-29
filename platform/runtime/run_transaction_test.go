package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func applyTransactionWrites(t *testing.T, runPath string, writes []runTransactionWrite, count int) {
	t.Helper()
	for index := 0; index < count; index++ {
		_, target, err := normalizeRunFilePath(runPath, writes[index].Path)
		if err != nil {
			t.Fatal(err)
		}
		if err := contracts.WriteFileAtomic(target, writes[index].Data, writes[index].Mode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunTransactionRollsBackApplyingWrites(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	transaction, writes, err := beginRunTransaction(run.Path, []runFileChange{
		{Path: "result.json", Data: []byte("{\"status\":\"PASS\"}\n"), Mode: 0o644},
		{Path: "card.md", Data: []byte("pass\n"), Mode: 0o644},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyTransactionWrites(t, run.Path, writes, 1)
	if err := recoverRunTransactionLocked(run.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(run.Path, "result.json")); !os.IsNotExist(err) {
		t.Fatalf("回滚后不应保留新结果：%v", err)
	}
	if _, err := os.Stat(runTransactionPath(run.Path)); !os.IsNotExist(err) {
		t.Fatalf("回滚后事务日志仍存在：%v", err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("回滚后完整性校验失败：%v", err)
	}
	if transaction.SchemaVersion != runTransactionSchemaVersion {
		t.Fatalf("事务版本错误：%+v", transaction)
	}
}

func TestRunTransactionRollsForwardCommittedManifest(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	transaction, writes, err := beginRunTransaction(run.Path, []runFileChange{
		{Path: "result.json", Data: []byte("{\"status\":\"PASS\"}\n"), Mode: 0o644},
		{Path: "card.md", Data: []byte("pass\n"), Mode: 0o644},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyTransactionWrites(t, run.Path, writes, len(writes))
	transaction.State = "committed"
	if err := writeRunTransactionJournal(run.Path, transaction); err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(runTransactionPath(run.Path)); !os.IsNotExist(err) {
		t.Fatalf("已提交事务日志未清理：%v", err)
	}
	body, err := os.ReadFile(filepath.Join(run.Path, "result.json"))
	if err != nil || string(body) != "{\"status\":\"PASS\"}\n" {
		t.Fatalf("已提交结果未前滚：%q，错误=%v", body, err)
	}
}

func TestRunTransactionKeepsJournalOnExternalConflict(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	_, writes, err := beginRunTransaction(run.Path, []runFileChange{
		{Path: "result.json", Data: []byte("{\"status\":\"PASS\"}\n"), Mode: 0o644},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyTransactionWrites(t, run.Path, writes, 1)
	if err := os.WriteFile(filepath.Join(run.Path, "result.json"), []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recoverRunTransactionLocked(run.Path); err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatalf("外部修改应阻止自动恢复：%v", err)
	}
	if _, err := os.Stat(runTransactionPath(run.Path)); err != nil {
		t.Fatalf("冲突时必须保留事务日志：%v", err)
	}
}

func TestFinishWithFilesCommitsEvidenceAndResultTogether(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "knowledge", map[string]any{"knowledge_action": "apply"})
	if err != nil {
		t.Fatal(err)
	}
	evidence := []byte("{\"status\":\"PASS\",\"applied\":[\"knowledge/a.md\"]}\n")
	finished, err := run.FinishWithFiles(map[string]any{
		"status": "PASS", "knowledge_action": "apply",
		"evidence_refs": []string{"evidence/apply-result.json"},
	}, "", []RunFile{{
		Path: "evidence/apply-result.json", Data: evidence,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(finished, "status") != "PASS" {
		t.Fatalf("运行结果错误：%v", finished)
	}
	body, err := os.ReadFile(filepath.Join(run.Path, "evidence", "apply-result.json"))
	if err != nil || string(body) != string(evidence) {
		t.Fatalf("附加证据未提交：%q，错误=%v", body, err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
}

func TestSaveFeedbackCommitsTraceAndFeedbackTogether(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveFeedback(repo, run.RunID, "确认", "PASS", "rule_error", nil); err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	trace, err := os.ReadFile(filepath.Join(run.Path, "trace.jsonl"))
	if err != nil || !strings.Contains(string(trace), `"step":"feedback"`) {
		t.Fatalf("反馈 Trace 未提交：%s，错误=%v", trace, err)
	}
	if _, err := os.Stat(filepath.Join(run.Path, "feedback.json")); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyCleansOrphanRunBackups(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(run.Path, runBackupPrefix+"orphan")
	if err := os.WriteFile(orphan, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("遗留备份未被清理：%v", err)
	}
}

func TestSetBaselineCommitsInputAndTraceTogether(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.SetBaseline("main"); err != nil {
		t.Fatal(err)
	}
	input, err := run.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "baseline") != "main" {
		t.Fatalf("基线未写入输入：%v", input)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	trace, err := os.ReadFile(filepath.Join(run.Path, "trace.jsonl"))
	if err != nil || !strings.Contains(string(trace), `"step":"set_baseline"`) {
		t.Fatalf("基线事务缺少 Trace：%s，错误=%v", trace, err)
	}
	if err := run.SetBaseline("other"); err == nil {
		t.Fatal("已固化基线不应被覆盖")
	}
}

func TestTraceAdoptsChangedEvidenceAndRollbackPreservesIt(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	evidence := filepath.Join(run.Evidence, "analysis-submitted.json")
	if err := os.WriteFile(evidence, []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("submit", "ok", TraceOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidence, []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("second_submit", "ok", TraceOptions{}); err != nil {
		t.Fatalf("已登记证据在运行内更新后应能重新提交：%v", err)
	}

	_, writes, err := beginRunTransaction(run.Path, []runFileChange{
		{Path: "result.json", Data: []byte("{\"status\":\"PASS\"}\n"), Mode: 0o644},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyTransactionWrites(t, run.Path, writes, 1)
	if err := recoverRunTransactionLocked(run.Path); err != nil {
		t.Fatalf("回滚应保留事务开始前的证据更新：%v", err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(evidence)
	if err != nil || string(body) != "second\n" {
		t.Fatalf("回滚改变了可变证据：%q，错误=%v", body, err)
	}
}

func TestRunTransactionRejectsMutableEvidenceChangedAfterCrash(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	evidence := filepath.Join(run.Evidence, "analysis-submitted.json")
	if err := os.WriteFile(evidence, []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("submit", "ok", TraceOptions{}); err != nil {
		t.Fatal(err)
	}
	_, writes, err := beginRunTransaction(run.Path, []runFileChange{
		{Path: "result.json", Data: []byte("{\"status\":\"PASS\"}\n"), Mode: 0o644},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyTransactionWrites(t, run.Path, writes, 1)
	if err := os.WriteFile(evidence, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recoverRunTransactionLocked(run.Path); err == nil ||
		!strings.Contains(err.Error(), "可变文件被外部修改") {
		t.Fatalf("恢复不应接受崩溃后的外部证据修改：%v", err)
	}
	if _, err := os.Stat(runTransactionPath(run.Path)); err != nil {
		t.Fatalf("可变文件冲突时必须保留事务日志：%v", err)
	}
}

func TestRunFileStateUsesOpenedDirectoryRoot(t *testing.T) {
	parent := t.TempDir()
	runPath := filepath.Join(parent, "run")
	if err := os.Mkdir(runPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runPath, "result.json"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	moved := filepath.Join(parent, "moved")
	if err := os.Rename(runPath, moved); err != nil {
		t.Skipf("当前环境不能重命名已打开目录：%v", err)
	}
	if err := os.Mkdir(runPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runPath, "result.json"), []byte("replacement\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	content, err := readRunFileAtRoot(root, "result.json", maxRunMetadataBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !content.state.exists || string(content.data) != "original\n" {
		t.Fatalf("读取不应跟随被替换的目录路径：%q", content.data)
	}
	state, err := inspectRunFileAtRoot(root, "result.json")
	if err != nil {
		t.Fatal(err)
	}
	if !state.exists || state.digest != contracts.SHA256Bytes([]byte("original\n")) {
		t.Fatalf("摘要读取不应跟随被替换的目录路径：%+v", state)
	}
}

func TestRunFileStateAtRootRejectsEscapesAndDirectories(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(run.Path), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := contracts.OpenDirectoryRoot(run.Path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := inspectRunFileAtRoot(root, "../outside.txt"); err == nil {
		t.Fatal("目录根读取必须拒绝越界路径")
	}
	if _, err := inspectRunFileAtRoot(root, "evidence"); err == nil {
		t.Fatal("目录根读取必须拒绝目录")
	}
}

func TestRunTransactionJournalRejectsOversizedContent(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(
		runTransactionPath(run.Path),
		os.O_CREATE|os.O_WRONLY|os.O_TRUNC,
		0o600,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxRunMetadataBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := recoverRunTransactionLocked(run.Path); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大事务日志必须拒绝整文件读取：%v", err)
	}
	if _, err := os.Stat(runTransactionPath(run.Path)); err != nil {
		t.Fatalf("拒绝事务日志后不应删除原文件：%v", err)
	}
}

func TestRunTransactionInspectsAndBacksUpFilesWithoutLoadingContent(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	patchPath := filepath.Join(run.Path, "patch.diff")
	file, err := os.Create(patchPath)
	if err != nil {
		t.Fatal(err)
	}
	size := maxRunMetadataBytes + 1
	if err := file.Truncate(size); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	root, err := contracts.OpenDirectoryRoot(run.Path, false)
	if err != nil {
		t.Fatal(err)
	}
	state, err := inspectRunFileAtRoot(root, "patch.diff")
	_ = root.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !state.exists || state.digest == "" {
		t.Fatalf("摘要读取必须支持大于元数据上限的运行文件：%+v", state)
	}

	transaction, _, err := beginRunTransaction(run.Path, []runFileChange{{
		Path: "patch.diff", Data: []byte("replacement\n"), Mode: 0o644,
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range transaction.Entries {
		if entry.Path != "patch.diff" {
			continue
		}
		backup, err := os.Stat(filepath.Join(run.Path, entry.Backup))
		if err != nil {
			t.Fatal(err)
		}
		if backup.Size() != size {
			t.Fatalf("事务备份大小不正确：%d，期望 %d", backup.Size(), size)
		}
		return
	}
	t.Fatal("运行事务没有登记 patch.diff 备份")
}

func TestRunTransactionRejectsFileTooLargeToRestore(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	patchPath := filepath.Join(run.Path, "patch.diff")
	file, err := os.Create(patchPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxRunRestoreBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := beginRunTransaction(run.Path, []runFileChange{{
		Path: "patch.diff", Data: []byte("replacement\n"), Mode: 0o644,
	}}); err == nil || !strings.Contains(err.Error(), "不能备份") {
		t.Fatalf("超过恢复上限的运行文件必须拒绝备份：%v", err)
	}
	backups, err := filepath.Glob(filepath.Join(run.Path, runBackupPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 0 {
		t.Fatalf("拒绝事务后不应保留备份：%v", backups)
	}
}

func TestMutableEvidenceScanRejectsSymlinkedEvidenceDirectory(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "outside.txt"), []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(run.Evidence); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, run.Evidence); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	root, err := contracts.OpenDirectoryRoot(run.Path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := currentMutableRunDigests(root); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("可变证据扫描必须拒绝符号链接目录：%v", err)
	}
}

func TestHasEvidenceRejectsSymlinkedFile(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(run.Evidence, "original.txt")
	if err := os.WriteFile(original, []byte("evidence\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(run.Evidence, "link.txt")
	if err := os.Symlink("original.txt", link); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if !run.HasEvidence("evidence/original.txt") {
		t.Fatal("普通证据应可引用")
	}
	if run.HasEvidence("evidence/link.txt") {
		t.Fatal("证据引用不能通过符号链接读取")
	}
}
