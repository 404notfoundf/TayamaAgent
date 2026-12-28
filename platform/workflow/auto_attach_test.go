package workflow

import (
	"testing"

	agentruntime "tayamaagent.local/platform/runtime"
)

func TestEnableAutoAttachAssociatesFinishedRun(t *testing.T) {
	unregister := EnableAutoAttach()
	defer unregister()

	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	admission := fixture.run(t, "gate", map[string]any{"mode": "admission"},
		map[string]any{"status": "PASS"})
	view, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Stage != StageRelease || view.AdmissionRunID != admission.RunID {
		t.Fatalf("运行完成后未自动关联工作流：%+v", view.State)
	}
}

func TestEnableAutoAttachFollowsRunUpdate(t *testing.T) {
	unregister := EnableAutoAttach()
	defer unregister()

	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	run := fixture.run(t, "gate", map[string]any{"mode": "admission"}, map[string]any{
		"status": "PARTIAL", "human_action": "submit_review",
	})
	view, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Stage != StageAdmission || len(view.Steps) != 2 ||
		view.Steps[len(view.Steps)-1].Status != "PARTIAL" {
		t.Fatalf("首次阶段结果未自动关联：%+v", view.State)
	}
	record, err := agentruntime.OpenRun(fixture.repo, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.Update(func(update *agentruntime.RunUpdate) error {
		_, finishErr := update.Finish(map[string]any{"status": "PASS"}, "")
		return finishErr
	}); err != nil {
		t.Fatal(err)
	}
	view, err = Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Stage != StageRelease || view.AdmissionRunID != run.RunID {
		t.Fatalf("运行更新后未自动推进工作流：%+v", view.State)
	}
	last := view.Steps[len(view.Steps)-1]
	if last.RunID != run.RunID || last.Status != "PASS" || last.ResultSHA256 == "" {
		t.Fatalf("自动关联没有使用最新运行结果：%+v", last)
	}
}

func TestInternalRunCanSkipWorkflowBinding(t *testing.T) {
	unregister := EnableAutoAttach()
	defer unregister()

	fixture := startWorkflow(t)
	fixture.finish(t, "coding", "success")
	t.Setenv("TAYAMA_WORKFLOW_ID", fixture.id)
	run, err := agentruntime.CreateRunWithoutWorkflow(
		fixture.repo, "gate", map[string]any{"mode": "admission"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	input, err := run.Input()
	if err != nil {
		t.Fatal(err)
	}
	if input["workflow_id"] != nil {
		t.Fatalf("内部运行不应继承工作流绑定：%+v", input)
	}
	view, err := Open(fixture.repo, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Stage != StageAdmission || len(view.Steps) != 1 {
		t.Fatalf("内部运行不应推进工作流：%+v", view.State)
	}
}
