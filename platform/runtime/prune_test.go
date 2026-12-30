package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func TestPruneOptionsProtectReferencedRuns(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	recent := now.Add(-time.Hour)
	runIDs := []string{
		"20260101-000000-diagnose-01",
		"20260101-000000-diagnose-02",
		"20260101-000000-diagnose-03",
		"20260101-000000-diagnose-04",
		"20260101-000000-diagnose-05",
		"20260101-000000-diagnose-06",
	}
	for _, id := range runIDs[:5] {
		writePruneRecord(t, repo, id, "diagnose", old, false)
	}
	writePruneRecord(t, repo, runIDs[5], "diagnose", recent, false)
	feedbackPath := filepath.Join(repo, "runs", runIDs[3], "feedback.json")
	if err := contracts.WriteJSON(feedbackPath, map[string]any{"items": []any{}}); err != nil {
		t.Fatal(err)
	}
	cases := filepath.Join(t.TempDir(), "cases")
	history := filepath.Join(t.TempDir(), "history")
	releases := filepath.Join(t.TempDir(), "releases")
	if err := contracts.WriteJSON(filepath.Join(cases, "origin.json"), map[string]any{"run_id": runIDs[0]}); err != nil {
		t.Fatal(err)
	}
	if err := contracts.WriteJSON(filepath.Join(history, "report.json"), map[string]any{
		"source_run_ids": []string{runIDs[1]},
	}); err != nil {
		t.Fatal(err)
	}
	if err := contracts.WriteJSON(filepath.Join(releases, "release.json"), map[string]any{
		"admission_run_id": runIDs[2],
	}); err != nil {
		t.Fatal(err)
	}
	options := PruneOptions{
		Agent: "diagnose", Keep: 10, MaxAge: 24 * time.Hour, DryRun: true,
		ReferenceDirs: []string{cases, history, releases}, Now: now,
	}
	preview, err := PruneRunsWithOptions(repo, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Removed) != 1 || preview.Removed[0] != runIDs[4] {
		t.Fatalf("只应清理未被引用的旧运行：%+v", preview)
	}
	if len(preview.Protected) != 4 {
		t.Fatalf("四个被引用运行都应受保护：%+v", preview.Protected)
	}
	for _, id := range runIDs {
		if _, err := os.Stat(filepath.Join(repo, "runs", id)); err != nil {
			t.Fatalf("预演不应删除 %s：%v", id, err)
		}
	}
	options.DryRun = false
	applied, err := PruneRunsWithOptions(repo, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied.Removed) != 1 || applied.Removed[0] != runIDs[4] {
		t.Fatalf("正式清理结果不正确：%+v", applied)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", runIDs[4])); !os.IsNotExist(err) {
		t.Fatal("正式清理应删除未被引用的旧运行")
	}
}

func TestPruneProtectsWorkflowRunReferences(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	runID := "20260101-000000-diagnose-01"
	writePruneRecord(t, repo, runID, "diagnose", now.Add(-72*time.Hour), false)
	if err := contracts.WriteJSON(
		filepath.Join(repo, "runs", "workflows", "20260101-000000-workflow-01", "state.json"),
		map[string]any{"diagnosis_run_id": runID},
	); err != nil {
		t.Fatal(err)
	}

	result, err := PruneRunsWithOptions(repo, PruneOptions{
		Agent: "diagnose", Keep: 0, MaxAge: 24 * time.Hour, DryRun: false, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 0 || len(result.Protected) != 1 ||
		result.Protected[0].RunID != runID {
		t.Fatalf("工作流引用的运行必须受保护：%+v", result)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", runID)); err != nil {
		t.Fatalf("工作流引用的运行被删除：%v", err)
	}
}

func TestPruneReferenceScanAndDeleteShareMutationLock(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	runID := "20260101-000000-diagnose-01"
	writePruneRecord(t, repo, runID, "diagnose", now.Add(-72*time.Hour), false)
	cases := filepath.Join(t.TempDir(), "cases")

	lock, err := acquireRunReferenceLock()
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, pruneErr := PruneRunsWithOptions(repo, PruneOptions{
			Agent: "diagnose", Keep: 0, MaxAge: 24 * time.Hour, DryRun: false,
			ReferenceDirs: []string{cases}, Now: now,
		})
		result <- pruneErr
	}()
	select {
	case err := <-result:
		_ = lock.Release()
		t.Fatalf("引用锁释放前 prune 不应完成：%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := contracts.WriteJSON(
		filepath.Join(cases, "origin.json"), map[string]any{"run_id": runID},
	); err != nil {
		_ = lock.Release()
		t.Fatal(err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", runID)); err != nil {
		t.Fatalf("锁内新增引用后运行仍被删除：%v", err)
	}
}

func TestSaveFeedbackParticipatesInRunReferenceLock(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireRunReferenceLock()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, saveErr := SaveFeedback(repo, run.RunID, "确认", "PASS", "rule_error", nil)
		done <- saveErr
	}()
	select {
	case err := <-done:
		_ = lock.Release()
		t.Fatalf("引用锁释放前 SaveFeedback 不应完成：%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(run.Path, "feedback.json")); !os.IsNotExist(err) {
		_ = lock.Release()
		t.Fatalf("引用锁释放前不应写入反馈：%v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunReferenceTransactionHoldsLockThroughCreateAndFinish(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	targetID := "20260101-000000-diagnose-01"
	writePruneRecord(t, repo, targetID, "diagnose", now.Add(-72*time.Hour), false)

	entered := make(chan struct{})
	release := make(chan struct{})
	transactionDone := make(chan error, 1)
	go func() {
		_, err := WithRunReferenceTransaction(func(
			transaction *RunReferenceTransaction,
		) (struct{}, error) {
			run, createErr := transaction.CreateRun(repo, "knowledge", map[string]any{
				"knowledge_action": "transaction-test",
			})
			if createErr != nil {
				return struct{}{}, createErr
			}
			if _, finishErr := transaction.FinishWithFiles(
				run, map[string]any{"status": "PASS"}, "", nil,
			); finishErr != nil {
				return struct{}{}, finishErr
			}
			close(entered)
			<-release
			return struct{}{}, nil
		})
		transactionDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("运行引用事务发生锁重入或超时")
	}

	pruneDone := make(chan error, 1)
	go func() {
		_, err := PruneRunsWithOptions(repo, PruneOptions{
			Agent: "diagnose", Keep: 0, DryRun: false, Now: now,
		})
		pruneDone <- err
	}()
	select {
	case err := <-pruneDone:
		close(release)
		t.Fatalf("事务释放引用锁前 prune 不应完成：%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-transactionDone; err != nil {
		t.Fatal(err)
	}
	if err := <-pruneDone; err != nil {
		t.Fatal(err)
	}
}

func TestPruneRunsUsesTotalSize(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	older := "20260101-000000-diagnose-01"
	newer := "20260102-000000-diagnose-01"
	writePruneRecord(t, repo, older, "diagnose", now.Add(-2*time.Hour), false)
	writePruneRecord(t, repo, newer, "diagnose", now.Add(-time.Hour), false)
	newerPath := filepath.Join(repo, "runs", newer)
	newerSize, err := directorySize(newerPath)
	if err != nil {
		t.Fatal(err)
	}
	result, err := PruneRunsWithOptions(repo, PruneOptions{
		Agent: "diagnose", Keep: 10, MaxSizeBytes: newerSize, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 1 || result.Removed[0] != older || result.RemainingBytes > newerSize {
		t.Fatalf("应按总大小清理最旧运行：%+v", result)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", newer)); err != nil {
		t.Fatalf("不应删除最新运行：%v", err)
	}
}

func TestPruneProtectsUnfinishedAndLockedRuns(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)
	activeID := "20260101-000000-diagnose-01"
	lockedID := "20260102-000000-diagnose-01"
	activePath := writePruneRecord(t, repo, activeID, "diagnose", started, false)
	if err := os.Remove(filepath.Join(activePath, "result.json")); err != nil {
		t.Fatal(err)
	}
	lockedPath := writePruneRecord(t, repo, lockedID, "diagnose", started, false)
	lock, err := contracts.AcquireFileLock(runRecordLockPath(lockedPath), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = lock.Release()
	})
	preview, err := PruneRunsWithOptions(repo, PruneOptions{
		Agent: "diagnose", Keep: 0, DryRun: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Removed) != 0 || len(preview.Protected) != 2 {
		t.Fatalf("active and locked runs must be protected: %+v", preview)
	}
	reasons := map[string]string{}
	for _, item := range preview.Protected {
		reasons[item.RunID] = item.Reason
	}
	if !strings.Contains(reasons[activeID], "run_in_progress") ||
		!strings.Contains(reasons[lockedID], "run_locked") {
		t.Fatalf("protection reasons are incomplete: %+v", reasons)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	applied, err := PruneRunsWithOptions(repo, PruneOptions{
		Agent: "diagnose", Keep: 0, DryRun: false, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(applied.Removed) != 1 || applied.Removed[0] != lockedID {
		t.Fatalf("only the finished unlocked run should be removed: %+v", applied)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", activeID)); err != nil {
		t.Fatalf("unfinished run was removed: %v", err)
	}
	if _, err := os.Stat(lockedPath); !os.IsNotExist(err) {
		t.Fatalf("unlocked finished run was not removed: %v", err)
	}
}

func TestPruneKnowledgeRunsProtectsProposalSource(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	started := now.Add(-72 * time.Hour)
	sourceID := "20260101-000000-knowledge-01"
	applyID := "20260101-000001-knowledge-01"
	writePruneRecord(t, repo, sourceID, "knowledge", started, false)
	applyPath := writePruneRecord(t, repo, applyID, "knowledge", started, false)
	if err := contracts.WriteJSON(filepath.Join(applyPath, "result.json"), map[string]any{
		"status": "PASS", "prev_run_id": sourceID,
	}); err != nil {
		t.Fatal(err)
	}
	result, err := PruneRunsWithOptions(repo, PruneOptions{
		Agent: "knowledge", Keep: 0, MaxAge: 24 * time.Hour, DryRun: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 1 || result.Removed[0] != applyID {
		t.Fatalf("知识应用运行应按年龄进入清理：%+v", result)
	}
	if len(result.Protected) != 1 || result.Protected[0].RunID != sourceID {
		t.Fatalf("知识候选来源运行应受引用保护：%+v", result)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", sourceID)); err != nil {
		t.Fatalf("预演不能删除受保护的来源运行：%v", err)
	}
}

func TestPruneProtectsReferenceRunIDArrays(t *testing.T) {
	repo := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	started := now.Add(-72 * time.Hour)
	sourceID := "20260101-000000-knowledge-01"
	reportID := "20260101-000001-knowledge-01"
	writePruneRecord(t, repo, sourceID, "knowledge", started, false)
	reportPath := writePruneRecord(t, repo, reportID, "knowledge", started, false)
	if err := contracts.WriteJSON(filepath.Join(reportPath, "result.json"), map[string]any{
		"status": "PASS", "reference_run_ids": []string{sourceID},
	}); err != nil {
		t.Fatal(err)
	}
	result, err := PruneRunsWithOptions(repo, PruneOptions{
		Agent: "knowledge", Keep: 0, MaxAge: 24 * time.Hour, DryRun: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Removed) != 1 || result.Removed[0] != reportID {
		t.Fatalf("未被其他运行引用的报告应进入清理：%+v", result)
	}
	if len(result.Protected) != 1 || result.Protected[0].RunID != sourceID {
		t.Fatalf("reference_run_ids 指向的运行应受保护：%+v", result)
	}
}

func TestRunFinishProtectsEvidenceIntegrity(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	evidence := filepath.Join(run.Evidence, "output.txt")
	if err := os.MkdirAll(filepath.Dir(evidence), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidence, []byte("complete"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{
		"status": "PASS", "evidence_refs": []string{"evidence/output.txt"},
	}, ""); err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(evidence); err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err == nil || !contracts.IsIntegrityError(err) {
		t.Fatalf("删除证据后应校验失败：%v", err)
	}

	missingRun, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := missingRun.Finish(map[string]any{
		"status": "PASS", "evidence_refs": []string{"evidence/missing.txt"},
	}, ""); err == nil || !contracts.IsIntegrityError(err) {
		t.Fatalf("缺失证据的引用应拒绝写入结果：%v", err)
	}
	if _, err := os.Stat(filepath.Join(missingRun.Path, "result.json")); !os.IsNotExist(err) {
		t.Fatal("完整性失败后不应写入 result.json")
	}
}

func writePruneRecord(t *testing.T, repo, id, agent string, started time.Time, feedback bool) string {
	t.Helper()
	path := filepath.Join(repo, "runs", id)
	if err := contracts.WriteJSON(filepath.Join(path, "input.json"), map[string]any{
		"run_id": id, "agent": agent, "started_at": started.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "evidence"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "evidence", "payload.txt"),
		[]byte(strings.Repeat("x", 128)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := contracts.WriteJSON(filepath.Join(path, "result.json"), map[string]any{"status": "PASS"}); err != nil {
		t.Fatal(err)
	}
	if feedback {
		if err := contracts.WriteJSON(filepath.Join(path, "feedback.json"), map[string]any{"items": []any{}}); err != nil {
			t.Fatal(err)
		}
	}
	return path
}
