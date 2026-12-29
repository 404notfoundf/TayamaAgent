package workflow

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

type testWorkflow struct {
	repo string
	id   string
}

func startWorkflow(t *testing.T) testWorkflow {
	t.Helper()
	repo := t.TempDir()
	view, err := Start(repo, "修复订单金额", "issue-42")
	if err != nil {
		t.Fatal(err)
	}
	return testWorkflow{repo: repo, id: view.WorkflowID}
}

func (fixture testWorkflow) finish(t *testing.T, step, outcome string) View {
	t.Helper()
	name := "artifacts/" + step + "-" + outcome + ".txt"
	path := filepath.Join(fixture.repo, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(step+" "+outcome), 0o644); err != nil {
		t.Fatal(err)
	}
	view, err := Finish(fixture.repo, fixture.id, step, outcome, name, "")
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func (fixture testWorkflow) run(t *testing.T, agent string, payload, result map[string]any) *agentruntime.Run {
	t.Helper()
	t.Setenv("TAYAMA_WORKFLOW_ID", fixture.id)
	run, err := agentruntime.CreateRun(fixture.repo, agent, payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(result, ""); err != nil {
		t.Fatal(err)
	}
	return run
}

func (fixture testWorkflow) update(t *testing.T, runID string, result map[string]any) {
	t.Helper()
	run, err := agentruntime.OpenRun(fixture.repo, runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(result, ""); err != nil {
		t.Fatal(err)
	}
}

func (fixture testWorkflow) attach(t *testing.T, runID string) View {
	t.Helper()
	view, err := Attach(fixture.repo, fixture.id, runID)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func releaseResult(admissionRunID, status, signer string) map[string]any {
	r4 := "NEEDS_HUMAN"
	if signer != "" {
		r4 = "PASS"
	}
	return map[string]any{
		"status": status, "admission_run_id": admissionRunID,
		"human_signoff": signer != "", "signoff_by": signer,
		"checks": []any{map[string]any{"id": "R4", "status": r4}},
	}
}

func TestHappyPathAndResume(t *testing.T) {
	fixture := startWorkflow(t)
	view := fixture.finish(t, "coding", "success")
	if view.Stage != StageAdmission {
		t.Fatalf("编码成功后应进入准入：%s", view.Stage)
	}
	admission := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{"status": "PASS"})
	view = fixture.attach(t, admission.RunID)
	if view.Stage != StageRelease || view.AdmissionRunID != admission.RunID {
		t.Fatalf("准入通过后状态错误：%+v", view.State)
	}
	unsigned := fixture.run(t, "gate", map[string]any{"mode": "release"},
		releaseResult(admission.RunID, "NEEDS_HUMAN", ""))
	view = fixture.attach(t, unsigned.RunID)
	if view.Stage != StageSignoff || view.NextAction.Kind != "signoff" {
		t.Fatalf("缺少签字应进入人工签字：%+v", view)
	}
	view, err := Signoff(fixture.repo, fixture.id, "alice", "确认准出")
	if err != nil {
		t.Fatal(err)
	}
	if view.Stage != StageRelease || view.SignoffBy != "alice" {
		t.Fatalf("签字后应等待带签字的准出：%+v", view.State)
	}
	signed := fixture.run(t, "gate", map[string]any{"mode": "release"},
		releaseResult(admission.RunID, "PASS", "alice"))
	view = fixture.attach(t, signed.RunID)
	if view.Stage != StageCompleted || view.Status != WorkflowCompleted || view.NextAction.Kind != "complete" {
		t.Fatalf("签字准出后应完成：%+v", view)
	}
	resumed, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(view, resumed) {
		t.Fatalf("新会话恢复结果不一致：\n%+v\n%+v", view, resumed)
	}
	for _, step := range resumed.Steps {
		if step.Output == "" {
			t.Fatalf("步骤缺少输出引用：%+v", step)
		}
		if stepAgent(step.Step) != "" && step.RunID == "" {
			t.Fatalf("Agent 步骤缺少 run_id：%+v", step)
		}
	}
}

func TestDecodeStrictRejectsOversizedInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxWorkflowJSONBytes+1); err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := decodeStrict(path, &state); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限工作流状态应被拒绝：%v", err)
	}
}

func TestDiagnosisRetryAndPatchRejection(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "failed")
	diagnosis := fixture.run(t, "diagnose", map[string]any{"symptom": "金额错误"},
		map[string]any{"status": "PARTIAL", "human_action": "complete_analysis"})
	view := fixture.attach(t, diagnosis.RunID)
	if view.Stage != StageDiagnosis || view.NextAction.Kind != "diagnose" {
		t.Fatalf("部分诊断应停留诊断阶段：%+v", view)
	}
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "NEEDS_HUMAN", "human_action": "confirm_patch"})
	view = fixture.attach(t, diagnosis.RunID)
	if view.Stage != StagePatchConfirm || view.DiagnosisRunID != diagnosis.RunID {
		t.Fatalf("待确认 patch 应进入确认阶段：%+v", view.State)
	}
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "NEEDS_HUMAN", "human_action": "rejected"})
	view = fixture.attach(t, diagnosis.RunID)
	if view.Stage != StageFix {
		t.Fatalf("拒绝 patch 后应进入修复：%s", view.Stage)
	}
	view = fixture.finish(t, "fix", "success")
	if view.Stage != StageAdmission {
		t.Fatalf("没有失败准入记录时修复后应进入准入：%s", view.Stage)
	}
	seenDiagnosis := false
	for _, step := range view.Steps {
		if step.Step == "diagnosis" && step.RunID == diagnosis.RunID {
			seenDiagnosis = true
		}
	}
	if !seenDiagnosis {
		t.Fatal("步骤记录中没有绑定诊断 run_id")
	}
}

func TestPatchRerunControlsWorkflowTransition(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "failed")
	diagnosis := fixture.run(t, "diagnose", map[string]any{"symptom": "金额错误"},
		map[string]any{"status": "NOT_RUN", "human_action": "provide_input"})
	view := fixture.attach(t, diagnosis.RunID)
	if view.Stage != StageDiagnosis {
		t.Fatalf("NOT_RUN 诊断不能推进：%s", view.Stage)
	}
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "NEEDS_HUMAN", "human_action": "confirm_patch"})
	fixture.attach(t, diagnosis.RunID)
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "NEEDS_HUMAN", "human_action": "rerun_pending"})
	view = fixture.attach(t, diagnosis.RunID)
	if view.Stage != StagePatchConfirm {
		t.Fatalf("原始命令复验完成前应停留在 patch 阶段：%s", view.Stage)
	}
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "PARTIAL", "human_action": "complete_analysis"})
	view = fixture.attach(t, diagnosis.RunID)
	if view.Stage != StageDiagnosis {
		t.Fatalf("复验仍失败时应返回诊断：%s", view.Stage)
	}
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "NEEDS_HUMAN", "human_action": "confirm_patch"})
	fixture.attach(t, diagnosis.RunID)
	fixture.update(t, diagnosis.RunID, map[string]any{"status": "PASS"})
	view = fixture.attach(t, diagnosis.RunID)
	if view.Stage != StageAdmission {
		t.Fatalf("原始命令复验通过后应进入准入：%s", view.Stage)
	}
}

func TestAdmissionRetryAndIdempotency(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	admission := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{"status": "NOT_RUN"})
	view := fixture.attach(t, admission.RunID)
	if view.Stage != StageAdmission {
		t.Fatalf("NOT_RUN 准入不能推进：%s", view.Stage)
	}
	steps := len(view.Steps)
	view = fixture.attach(t, admission.RunID)
	if len(view.Steps) != steps {
		t.Fatal("相同结果重复 attach 不应追加步骤")
	}
	fixture.update(t, admission.RunID, map[string]any{"status": "PASS"})
	view = fixture.attach(t, admission.RunID)
	if view.Stage != StageRelease || len(view.Steps) != steps+1 {
		t.Fatalf("同一准入 run 更新后应重新处理：%+v", view)
	}
}

func TestBlockedAdmissionRerunTracksPreviousRun(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	first := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{"status": "BLOCKED"})
	view := fixture.attach(t, first.RunID)
	if view.Stage != StageFix || view.PreviousAdmissionRunID != first.RunID {
		t.Fatalf("阻断后应保留失败的准入记录：%+v", view.State)
	}
	fixture.finish(t, "fix", "success")

	before, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(fixture.repo, fixture.id, first.RunID); err == nil {
		t.Fatal("复跑阶段不能再次关联上一失败 run")
	}
	after, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("拒绝复跑旧 run 不应修改状态")
	}

	wrong := fixture.run(t, "gate", map[string]any{"mode": "admission", "prev_run_id": "20260101-000000-gate-01"},
		map[string]any{"status": "PASS"})
	before, err = Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(fixture.repo, fixture.id, wrong.RunID); err == nil {
		t.Fatal("错误的 prev_run_id 应被拒绝")
	}
	after, err = Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("拒绝 attach 不应修改工作流状态")
	}

	second := fixture.run(t, "gate", map[string]any{"mode": "admission", "prev_run_id": first.RunID},
		map[string]any{"status": "BLOCKED"})
	view = fixture.attach(t, second.RunID)
	if view.Stage != StageFix || view.PreviousAdmissionRunID != second.RunID {
		t.Fatalf("再次阻断应更新失败准入 run：%+v", view.State)
	}
	fixture.finish(t, "fix", "success")
	third := fixture.run(t, "gate", map[string]any{"mode": "admission", "prev_run_id": second.RunID},
		map[string]any{"status": "PASS"})
	view = fixture.attach(t, third.RunID)
	if view.Stage != StageRelease || view.AdmissionRunID != third.RunID || view.PreviousAdmissionRunID != "" {
		t.Fatalf("有效复跑通过后状态错误：%+v", view.State)
	}
}

func TestAttachRejectsForeignWrongAgentAndWrongMode(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	before, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	foreignFixture := fixture
	foreignFixture.id = "00000000-000000-workflow-99"
	foreign := foreignFixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{"status": "PASS"})
	if _, err := Attach(fixture.repo, before.WorkflowID, foreign.RunID); err == nil {
		t.Fatal("错误 workflow_id 的 run 应被拒绝")
	}
	wrongAgent := fixture.run(t, "diagnose", map[string]any{"symptom": "x"}, map[string]any{"status": "PASS"})
	if _, err := Attach(fixture.repo, fixture.id, wrongAgent.RunID); err == nil {
		t.Fatal("错误 Agent 应被拒绝")
	}
	wrongMode := fixture.run(t, "gate", map[string]any{"mode": "release"}, map[string]any{"status": "PASS"})
	if _, err := Attach(fixture.repo, fixture.id, wrongMode.RunID); err == nil {
		t.Fatal("错误 mode 应被拒绝")
	}
	after, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("非法 attach 修改了工作流状态")
	}
}

func TestReleaseBlockedReturnsToFixAndRerun(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	admission := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{"status": "PASS"})
	fixture.attach(t, admission.RunID)
	release := fixture.run(t, "gate", map[string]any{"mode": "release"},
		map[string]any{"status": "BLOCKED", "admission_run_id": admission.RunID})
	view := fixture.attach(t, release.RunID)
	if view.Stage != StageFix || view.PreviousAdmissionRunID != admission.RunID {
		t.Fatalf("准出阻断后应进入修复并保留准入 run：%+v", view.State)
	}
	view = fixture.finish(t, "fix", "success")
	if view.Stage != StageRerun || view.NextAction.RunID != admission.RunID {
		t.Fatalf("修复后应回到复跑：%+v", view)
	}
}

func TestSyncBranchAdmissionWaitsAtAdmission(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	admission := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{
		"status": "BLOCKED", "human_action": "sync_branch",
	})
	view := fixture.attach(t, admission.RunID)
	if view.Stage != StageAdmission || view.NextAction.Kind != "sync-branch" {
		t.Fatalf("分支等待同步时不应进入修复：%+v", view)
	}
}

func TestReleasePassWithoutRecordedSignoffDoesNotComplete(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	admission := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{"status": "PASS"})
	fixture.attach(t, admission.RunID)
	unsigned := fixture.run(t, "gate", map[string]any{"mode": "release"},
		releaseResult(admission.RunID, "PASS", ""))
	view := fixture.attach(t, unsigned.RunID)
	if view.Stage != StageSignoff || view.Status == WorkflowCompleted {
		t.Fatalf("PASS 缺少签字时不能完成：%+v", view.State)
	}
	if _, err := Signoff(fixture.repo, fixture.id, "bob", ""); err != nil {
		t.Fatal(err)
	}
	noR4 := releaseResult(admission.RunID, "PASS", "bob")
	noR4["checks"] = []any{}
	incomplete := fixture.run(t, "gate", map[string]any{"mode": "release"}, noR4)
	view = fixture.attach(t, incomplete.RunID)
	if view.Stage != StageRelease || view.Status == WorkflowCompleted {
		t.Fatalf("缺少 R4 通过证据时不能完成：%+v", view.State)
	}
}

func TestFinishRejectsMissingAndEscapingOutput(t *testing.T) {
	fixture := startWorkflow(t)
	if _, err := Finish(fixture.repo, fixture.id, "coding", "success", "../outside.txt", ""); err == nil {
		t.Fatal("越界输出应被拒绝")
	}
	if _, err := Finish(fixture.repo, fixture.id, "coding", "success", "artifacts/missing.txt", ""); err == nil {
		t.Fatal("不存在的输出应被拒绝")
	}
	view, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Stage != StageCoding || len(view.Steps) != 0 {
		t.Fatal("拒绝 finish 不应修改状态")
	}
	fixture.finish(t, "coding", "success")
	if err := os.Remove(filepath.Join(fixture.repo, "artifacts", "coding-success.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(fixture.repo, fixture.id); err == nil {
		t.Fatal("输出文件丢失后恢复应失败")
	}
}

func TestWorkflowFreezesAllStepOutputs(t *testing.T) {
	t.Run("coding output", func(t *testing.T) {
		fixture := startWorkflow(t)
		view := fixture.finish(t, "coding", "success")
		step := view.Steps[0]
		if step.ResultSHA256 == "" {
			t.Fatal("coding 步骤缺少结果摘要")
		}
		if err := os.WriteFile(filepath.Join(fixture.repo, filepath.FromSlash(step.Output)),
			[]byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(fixture.repo, fixture.id); err == nil {
			t.Fatal("coding 输出被改动后工作流恢复必须失败")
		}
	})

	t.Run("signoff output", func(t *testing.T) {
		fixture := startWorkflow(t)
		fixture.finish(t, "coding", "success")
		admission := fixture.run(t, "gate", map[string]any{"mode": "admission"},
			map[string]any{"status": "PASS"})
		fixture.attach(t, admission.RunID)
		release := fixture.run(t, "gate", map[string]any{"mode": "release"},
			releaseResult(admission.RunID, "NEEDS_HUMAN", ""))
		fixture.attach(t, release.RunID)
		view, err := Signoff(fixture.repo, fixture.id, "alice", "确认准出")
		if err != nil {
			t.Fatal(err)
		}
		step := view.Steps[len(view.Steps)-1]
		if step.Step != "signoff" || step.ResultSHA256 == "" {
			t.Fatalf("签字步骤缺少结果摘要：%+v", step)
		}
		if err := os.WriteFile(filepath.Join(fixture.repo, filepath.FromSlash(step.Output)),
			[]byte(`{"changed":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(fixture.repo, fixture.id); err == nil {
			t.Fatal("签字记录被改动后工作流恢复必须失败")
		}
	})
}

func TestLegacyWorkflowDigestMigration(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	dir, err := workflowDir(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	var legacy State
	if err := decodeStrict(filepath.Join(dir, "state.json"), &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.Steps[0].ResultSHA256 = ""
	if err := writeJSONAtomic(filepath.Join(dir, "state.json"), legacy); err != nil {
		t.Fatal(err)
	}
	view, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	step := view.Steps[0]
	digest, err := contracts.FileSHA256(filepath.Join(fixture.repo, filepath.FromSlash(step.Output)))
	if err != nil {
		t.Fatal(err)
	}
	if step.ResultSHA256 != digest {
		t.Fatalf("旧状态未补齐结果摘要：%q != %q", step.ResultSHA256, digest)
	}
}

func TestMissingWorkflowOperationsDoNotCreateDirectory(t *testing.T) {
	repo := t.TempDir()
	const workflowID = "00000000-000000-workflow-99"
	operations := []struct {
		name string
		run  func() error
	}{
		{name: "open", run: func() error {
			_, err := Open(repo, workflowID)
			return err
		}},
		{name: "finish", run: func() error {
			_, err := Finish(repo, workflowID, "coding", "success", "", "")
			return err
		}},
		{name: "attach", run: func() error {
			_, err := Attach(repo, workflowID, "run-id")
			return err
		}},
		{name: "signoff", run: func() error {
			_, err := Signoff(repo, workflowID, "reviewer", "")
			return err
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			if err := operation.run(); err == nil {
				t.Fatal("不存在的工作流必须返回错误")
			}
		})
	}
	dir, err := workflowDir(repo, workflowID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("不存在的工作流操作不应创建目录：%v", err)
	}
}

func TestAttachRejectsTamperedRunEvidenceAndChangedResult(t *testing.T) {
	t.Run("evidence changed before attach", func(t *testing.T) {
		fixture := startWorkflow(t)
		fixture.finish(t, "coding", "success")
		t.Setenv("TAYAMA_WORKFLOW_ID", fixture.id)
		run, err := agentruntime.CreateRun(fixture.repo, "gate", map[string]any{"mode": "admission"})
		if err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(run.Evidence, "log.txt")
		if err := os.WriteFile(logPath, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := run.Finish(map[string]any{
			"status": "PASS", "evidence_refs": []string{"evidence/log.txt"},
		}, ""); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logPath, []byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Attach(fixture.repo, fixture.id, run.RunID); err == nil {
			t.Fatal("证据被篡改的运行不能关联到工作流")
		}
	})

	t.Run("result changed after attach", func(t *testing.T) {
		fixture := startWorkflow(t)
		fixture.finish(t, "coding", "success")
		run := fixture.run(t, "gate", map[string]any{"mode": "admission"},
			map[string]any{"status": "PASS"})
		fixture.attach(t, run.RunID)
		resultPath := filepath.Join(run.Path, "result.json")
		data, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(string(data), `"PASS"`, `"BLOCKED"`, 1)
		if err := os.WriteFile(resultPath, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(fixture.repo, fixture.id); err == nil {
			t.Fatal("已关联结果被改动后工作流恢复必须失败")
		}
	})
}

func TestAttachWaitsForRunLifecycleUpdate(t *testing.T) {
	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	run := fixture.run(t, "gate", map[string]any{"mode": "admission"},
		map[string]any{"status": "NOT_RUN"})
	record, err := agentruntime.OpenRun(fixture.repo, run.RunID)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	updated := make(chan error, 1)
	go func() {
		updated <- record.Update(func(update *agentruntime.RunUpdate) error {
			close(entered)
			<-release
			_, finishErr := update.Finish(map[string]any{"status": "PASS"}, "")
			return finishErr
		})
	}()
	<-entered

	type attachResult struct {
		view View
		err  error
	}
	attached := make(chan attachResult, 1)
	go func() {
		view, attachErr := Attach(fixture.repo, fixture.id, run.RunID)
		attached <- attachResult{view: view, err: attachErr}
	}()
	select {
	case result := <-attached:
		close(release)
		<-updated
		t.Fatalf("attach 未等待运行生命周期锁：%+v err=%v", result.view, result.err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	result := <-attached
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.view.Stage != StageRelease || result.view.AdmissionRunID != run.RunID {
		t.Fatalf("attach 未使用更新后的结果：%+v", result.view.State)
	}
	last := result.view.Steps[len(result.view.Steps)-1]
	body, err := os.ReadFile(filepath.Join(run.Path, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if last.Status != "PASS" || last.ResultSHA256 != contracts.SHA256Bytes(body) {
		t.Fatalf("工作流状态与运行结果摘要不一致：step=%+v", last)
	}
}

func TestWorkflowConcurrentMutationsAreSerialized(t *testing.T) {
	t.Run("finish", func(t *testing.T) {
		fixture := startWorkflow(t)
		artifact := filepath.Join(fixture.repo, "artifacts", "coding-success.txt")
		if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(artifact, []byte("done"), 0o644); err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 2)
		var wait sync.WaitGroup
		for range 2 {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, err := Finish(fixture.repo, fixture.id, "coding", "success",
					"artifacts/coding-success.txt", "")
				errs <- err
			}()
		}
		wait.Wait()
		close(errs)
		assertOneConcurrentSuccess(t, errs)
		view, err := Open(fixture.repo, fixture.id)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Steps) != 1 {
			t.Fatalf("并发 finish 重复写入步骤：%+v", view.Steps)
		}
	})

	t.Run("attach", func(t *testing.T) {
		fixture := startWorkflow(t)
		fixture.finish(t, "coding", "success")
		run := fixture.run(t, "gate", map[string]any{"mode": "admission"},
			map[string]any{"status": "PASS"})
		errs := make(chan error, 2)
		var wait sync.WaitGroup
		for range 2 {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, err := Attach(fixture.repo, fixture.id, run.RunID)
				errs <- err
			}()
		}
		wait.Wait()
		close(errs)
		assertOneConcurrentSuccess(t, errs)
		view, err := Open(fixture.repo, fixture.id)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Steps) != 2 || view.AdmissionRunID != run.RunID {
			t.Fatalf("并发 attach 状态不一致：%+v", view)
		}
	})

	t.Run("signoff", func(t *testing.T) {
		fixture := startWorkflow(t)
		fixture.finish(t, "coding", "success")
		admission := fixture.run(t, "gate", map[string]any{"mode": "admission"},
			map[string]any{"status": "PASS"})
		fixture.attach(t, admission.RunID)
		release := fixture.run(t, "gate", map[string]any{"mode": "release"},
			releaseResult(admission.RunID, "NEEDS_HUMAN", ""))
		fixture.attach(t, release.RunID)
		errs := make(chan error, 8)
		var wait sync.WaitGroup
		for index := 0; index < 8; index++ {
			wait.Add(1)
			go func(index int) {
				defer wait.Done()
				_, err := Signoff(fixture.repo, fixture.id, "signer-"+string(rune('a'+index)), "")
				errs <- err
			}(index)
		}
		wait.Wait()
		close(errs)
		assertOneConcurrentSuccess(t, errs)
		view, err := Open(fixture.repo, fixture.id)
		if err != nil {
			t.Fatal(err)
		}
		if view.Stage != StageRelease || view.SignoffBy == "" {
			t.Fatalf("并发签字状态不一致：%+v", view)
		}
		matches, err := filepath.Glob(filepath.Join(fixture.repo, "runs", "workflows", fixture.id, "signoffs", "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 1 {
			t.Fatalf("并发签字生成了多个签字记录：%v", matches)
		}
	})
}

func assertOneConcurrentSuccess(t *testing.T, errs <-chan error) {
	t.Helper()
	successes := 0
	for err := range errs {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("并发操作应恰好成功一次，实际成功 %d 次", successes)
	}
}
