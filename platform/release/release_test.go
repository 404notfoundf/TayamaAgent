package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
)

func releaseReport(t *testing.T, agent, skillHash string) evaluation.BacktestReport {
	t.Helper()
	model := &evaluation.AdapterModel{
		Provider: "cursor", Name: "release-model", Version: "1",
		Parameters: map[string]any{"mode": "plan"},
	}
	grader := &evaluation.AdapterModel{
		Provider: "cursor", Name: "release-grader", Version: "1",
		Parameters: map[string]any{"mode": "plan"},
	}
	report := evaluation.BacktestReport{
		Agent: agent, Mode: "real", QualityEligible: true,
		DatasetHash: "dataset", ScorerVersion: evaluation.BacktestScorerVersion,
		Runtime: map[string]any{
			"agent_version": "2.0.0", "rules_version": "2026.12",
			"skill_hash": skillHash,
		},
		Total: 3, Passed: 3, ScoredRuns: 3, MeanScore: 1,
		TotalCases: 1,
		CaseSummaries: []evaluation.BacktestCaseSummary{
			{Name: "case-a", Runs: 3, ScoredRuns: 3, Successes: 3, SuccessRate: 1, MeanScore: 1},
		},
		Cases: []evaluation.BacktestCaseResult{
			{Name: "case-a", Run: 1, Passed: true, Score: &evaluation.BacktestScore{Level: 1}},
			{Name: "case-a", Run: 2, Passed: true, Score: &evaluation.BacktestScore{Level: 1}},
			{Name: "case-a", Run: 3, Passed: true, Score: &evaluation.BacktestScore{Level: 1}},
		},
	}
	for index := range report.Cases {
		report.Cases[index].Model = model
		report.Cases[index].GraderModel = grader
	}
	return report
}

func TestPublishReleaseAndRollback(t *testing.T) {
	root := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	t.Setenv("TAYAMA_HISTORY_DIR", history)
	t.Setenv("TAYAMA_RELEASE_DIR", root)
	skill := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(skill, []byte("skill v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := contracts.FileSHA256(skill)
	if err != nil {
		t.Fatal(err)
	}
	report := releaseReport(t, "diagnose", digest)
	candidate, err := evaluation.SaveBacktestReport(history, &report)
	if err != nil {
		t.Fatal(err)
	}
	first, err := PublishRelease(root, "diagnose", "v1", skill, candidate, "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Version != "v1" || first.Artifacts.SkillSHA256 != digest ||
		first.Artifacts.BinarySHA256 == "" || first.PreviousVersion != "" ||
		first.Compare != nil {
		t.Fatalf("首版记录不完整：%+v", first)
	}
	if _, err := os.Stat(filepath.Join(root, "active", "tayama-diagnose-v1"+filepath.Ext(first.Artifacts.Executable))); err != nil {
		t.Fatalf("首版活动二进制不存在：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "active", releaseLauncherName("diagnose"))); err != nil {
		t.Fatalf("首版活动启动器不存在：%v", err)
	}
	current, err := CurrentBinary("diagnose")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filepath.Base(current), "tayama-diagnose-v1") {
		t.Fatalf("当前活动二进制解析错误：%s", current)
	}

	second, err := PublishRelease(root, "diagnose", "v2", skill, candidate, "")
	if err != nil {
		t.Fatal(err)
	}
	if second.PreviousVersion != "v1" || second.Compare == nil ||
		second.BaselineReport != "reports/baseline.json" {
		t.Fatalf("第二版没有比较上一版：%+v", second)
	}
	state, err := RollbackRelease(root, "diagnose", "")
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != "v1" || state.Previous != "v2" ||
		!strings.Contains(state.ActiveBinary, "tayama-diagnose-v1") {
		t.Fatalf("回退状态不正确：%+v", state)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(state.ActiveBinary))); err != nil {
		t.Fatalf("回退后的活动二进制不存在：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(state.ActiveSkill))); err != nil {
		t.Fatalf("回退后的活动 Skill 不存在：%v", err)
	}
	current, err = CurrentBinary("diagnose")
	if err != nil {
		t.Fatal(err)
	}
	if current != filepath.Join(root, filepath.FromSlash(state.ActiveBinary)) {
		t.Fatalf("回退后的活动二进制解析错误：%s", current)
	}
	launcher, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(state.ActiveLauncher)))
	if err != nil {
		t.Fatalf("回退后的活动启动器不存在：%v", err)
	}
	if !strings.Contains(string(launcher), "tayama-diagnose-v1") {
		t.Fatalf("回退后的启动器没有指向 v1：%s", launcher)
	}
}

func TestPublishReleaseRejectsFailuresAndChangedSkill(t *testing.T) {
	root := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	t.Setenv("TAYAMA_HISTORY_DIR", history)
	skill := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(skill, []byte("skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, _ := contracts.FileSHA256(skill)
	report := releaseReport(t, "diagnose", digest)
	report.Passed = 2
	report.Failed = 1
	report.MeanScore = 0.75
	candidate, err := evaluation.SaveBacktestReport(history, &report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishRelease(root, "diagnose", "bad", skill, candidate, ""); err == nil {
		t.Fatal("存在失败运行的回测不能发布")
	}

	report = releaseReport(t, "diagnose", strings.Repeat("0", 64))
	candidate, err = evaluation.SaveBacktestReport(history, &report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishRelease(root, "diagnose", "mismatch", skill, candidate, ""); err == nil {
		t.Fatal("Skill 哈希不一致时不能发布")
	}

	report = releaseReport(t, "diagnose", digest)
	unsealed := filepath.Join(t.TempDir(), "candidate.json")
	if err := contracts.WriteJSON(unsealed, report); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishRelease(root, "diagnose", "outside", skill, unsealed, ""); err == nil {
		t.Fatal("历史目录之外的手写报告不能发布")
	}

	unsealedInside := filepath.Join(history, "manual.json")
	if err := contracts.WriteJSON(unsealedInside, report); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishRelease(root, "diagnose", "unsealed", skill, unsealedInside, ""); err == nil ||
		!strings.Contains(err.Error(), "封存") {
		t.Fatalf("历史目录内没有封存的文件不能发布：%v", err)
	}

	sealed, err := evaluation.SaveBacktestReport(history, &report)
	if err != nil {
		t.Fatal(err)
	}
	outsideCopy := filepath.Join(t.TempDir(), "sealed-copy.json")
	for _, suffix := range []string{"", ".sha256"} {
		data, readErr := os.ReadFile(sealed + suffix)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if writeErr := os.WriteFile(outsideCopy+suffix, data, 0o644); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if _, err := PublishRelease(root, "diagnose", "copied", skill, outsideCopy, ""); err == nil {
		t.Fatal("复制到历史目录之外的封存报告不能发布")
	}
}

func TestPublishReleaseRejectsChangedModels(t *testing.T) {
	root := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	t.Setenv("TAYAMA_HISTORY_DIR", history)
	skill := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(skill, []byte("skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, _ := contracts.FileSHA256(skill)

	baseline := releaseReport(t, "diagnose", digest)
	baselinePath, err := evaluation.SaveBacktestReport(history, &baseline)
	if err != nil {
		t.Fatal(err)
	}
	candidate := releaseReport(t, "diagnose", digest)
	candidate.Cases[0].Model = &evaluation.AdapterModel{
		Provider: "cursor", Name: "changed-model", Version: "2",
		Parameters: map[string]any{"mode": "plan"},
	}
	candidatePath, err := evaluation.SaveBacktestReport(history, &candidate)
	if err != nil {
		t.Fatal(err)
	}

	_, err = PublishRelease(root, "diagnose", "changed-model", skill, candidatePath, baselinePath)
	if err == nil || !strings.Contains(err.Error(), "模型变化阻止发布") {
		t.Fatalf("模型变化时发布应失败，实际：%v", err)
	}
}

func TestStagedReleaseVersionPublishesOnlyCompleteDirectories(t *testing.T) {
	root := t.TempDir()
	if err := publishStagedVersion(root, "v1", func(stage string) error {
		if err := os.MkdirAll(filepath.Join(stage, "reports"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(stage, "reports", "partial.json"), []byte("partial"), 0o644)
	}); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(root, "versions", "v1")
	if _, err := os.Stat(filepath.Join(final, "reports", "partial.json")); err != nil {
		t.Fatalf("complete staged version was not published: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "versions"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "v1" {
		t.Fatalf("staging directories were left behind: %+v", entries)
	}

	if err := publishStagedVersion(root, "v2", func(stage string) error {
		if err := os.WriteFile(filepath.Join(stage, "partial.json"), []byte("partial"), 0o644); err != nil {
			return err
		}
		return os.ErrInvalid
	}); err == nil {
		t.Fatal("failed version build should return the build error")
	}
	if _, err := os.Stat(filepath.Join(root, "versions", "v2")); !os.IsNotExist(err) {
		t.Fatalf("failed version became visible: %v", err)
	}
}

func releaseSwitchFixture(t *testing.T) (string, ReleaseRecord) {
	t.Helper()
	root := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	t.Setenv("TAYAMA_HISTORY_DIR", history)
	skill := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(skill, []byte("skill v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := contracts.FileSHA256(skill)
	if err != nil {
		t.Fatal(err)
	}
	report := releaseReport(t, "diagnose", digest)
	candidate, err := evaluation.SaveBacktestReport(history, &report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishRelease(root, "diagnose", "v1", skill, candidate, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishRelease(root, "diagnose", "v2", skill, candidate, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := RollbackRelease(root, "diagnose", "v1"); err != nil {
		t.Fatal(err)
	}
	record, err := readReleaseRecord(root, "diagnose", "v2")
	if err != nil {
		t.Fatal(err)
	}
	return root, record
}

func TestActivationTransactionRollsBackWhenStateWasNotWritten(t *testing.T) {
	root, record := releaseSwitchFixture(t)
	finalize, err := activateRelease(root, "diagnose", record)
	if err != nil {
		t.Fatal(err)
	}
	_ = finalize
	if err := recoverActivation(root, "diagnose"); err != nil {
		t.Fatal(err)
	}
	state, err := readReleaseState(root, "diagnose")
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(state.ActiveLauncher)))
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != "v1" || !strings.Contains(string(launcher), "tayama-diagnose-v1") {
		t.Fatalf("未提交的发布切换没有回滚到 v1：%+v %s", state, launcher)
	}
	assertNoActivationTransactions(t, root)
}

func TestActivationTransactionCompletesAfterStateWasWritten(t *testing.T) {
	root, record := releaseSwitchFixture(t)
	if _, err := activateRelease(root, "diagnose", record); err != nil {
		t.Fatal(err)
	}
	binaryName := releaseActiveBinaryName("diagnose", "v2", record.Artifacts.Binary)
	next := ReleaseState{
		SchemaVersion: ReleaseSchemaVersion, Agent: "diagnose",
		Current: "v2", Previous: "v1", UpdatedAt: contracts.NowISO(),
		ActiveBinary:   filepath.ToSlash(filepath.Join("active", binaryName)),
		ActiveLauncher: filepath.ToSlash(filepath.Join("active", releaseLauncherName("diagnose"))),
		ActiveSkill:    "active/skills/diagnose-agent/SKILL.md",
	}
	if err := contracts.WriteJSON(filepath.Join(root, "state.json"), next); err != nil {
		t.Fatal(err)
	}
	if err := recoverActivation(root, "diagnose"); err != nil {
		t.Fatal(err)
	}
	launcher, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(next.ActiveLauncher)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(launcher), "tayama-diagnose-v2") {
		t.Fatalf("已提交的发布切换没有保留 v2：%s", launcher)
	}
	assertNoActivationTransactions(t, root)
}

func TestActivationRollbackRestoresPreviousVersion(t *testing.T) {
	root, record := releaseSwitchFixture(t)
	finalize, err := activateRelease(root, "diagnose", record)
	if err != nil {
		t.Fatal(err)
	}
	if err := finalize(false); err != nil {
		t.Fatal(err)
	}
	state, err := readReleaseState(root, "diagnose")
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(state.ActiveLauncher)))
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != "v1" || !strings.Contains(string(launcher), "tayama-diagnose-v1") {
		t.Fatalf("同步回滚没有恢复旧版本：%+v %s", state, launcher)
	}
	assertNoActivationTransactions(t, root)
}

func TestRollbackRejectsChangedVersionArtifacts(t *testing.T) {
	root, _ := releaseSwitchFixture(t)
	skill := filepath.Join(root, "versions", "v2", "artifacts", "SKILL.md")
	if err := os.WriteFile(skill, []byte("changed after publication\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RollbackRelease(root, "diagnose", "v2"); err == nil {
		t.Fatal("被篡改的发布版本不能回退激活")
	}
	state, err := readReleaseState(root, "diagnose")
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(state.ActiveLauncher)))
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != "v1" || !strings.Contains(string(launcher), "tayama-diagnose-v1") {
		t.Fatalf("拒绝回退后活动版本发生变化：%+v %s", state, launcher)
	}
}

func assertNoActivationTransactions(t *testing.T, root string) {
	t.Helper()
	for _, pattern := range []string{".active-transaction.json", ".active-backup-*", ".active-stage-*"} {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Fatalf("发布切换后遗留事务文件 %s：%v", pattern, matches)
		}
	}
}
