package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/gate-agent/internal/testutil"
	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/knowledge"
	agentruntime "tayamaagent.local/platform/runtime"
)

func knowledgePolicyRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	testutil.Write(t, repo, "src/app.go", "package app\n\nconst Version = 1\n")
	testutil.Write(t, repo, "knowledge/README.md", "# Knowledge\n")
	testutil.Write(t, repo, "knowledge/map.yml", `version: 1
rules:
  - paths: ["src/**"]
    docs: ["knowledge/modules/app.md"]
`)
	testutil.Write(t, repo, "knowledge/modules/app.md", "# App\n\n旧版本说明。\n")
	testutil.InitRepo(t, repo)
	testutil.Git(t, repo, "checkout", "-q", "-b", "feature")
	testutil.Write(t, repo, "src/app.go", "package app\n\nconst Version = 2\n")
	return repo
}

func copyPolicyObject(source map[string]any) map[string]any {
	result := make(map[string]any, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func recordKnowledgeSyncRun(t *testing.T, repo string, candidate knowledge.Result) *agentruntime.Run {
	t.Helper()
	run, err := agentruntime.CreateRun(repo, "knowledge", map[string]any{
		"knowledge_action": knowledge.ActionSync,
	})
	if err != nil {
		t.Fatal(err)
	}
	candidate.RunID = run.RunID
	artifactValue, err := contracts.RedactedJSONValue(candidate)
	if err != nil {
		t.Fatal(err)
	}
	artifact := artifactValue.(map[string]any)
	result := copyPolicyObject(artifact)
	result["knowledge_action"] = knowledge.ActionSync
	result["evidence_refs"] = []any{"evidence/proposal.json"}
	body, err := contracts.MarshalRedactedJSON(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.FinishWithFiles(result, "", []agentruntime.RunFile{{
		Path: "evidence/proposal.json", Data: body, Mode: 0o644,
	}}); err != nil {
		t.Fatal(err)
	}
	return run
}

func recordKnowledgeApplyRun(t *testing.T, repo string, syncRun *agentruntime.Run,
	candidate knowledge.Result) *agentruntime.Run {
	t.Helper()
	proposalSHA256, err := contracts.FileSHA256(filepath.Join(syncRun.Evidence, "proposal.json"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := agentruntime.CreateRun(repo, "knowledge", map[string]any{
		"knowledge_action": "apply", "proposal_sha256": proposalSHA256,
	})
	if err != nil {
		t.Fatal(err)
	}
	applied, err := knowledge.ApplyWithRun(repo, candidate, run.RunID, syncRun.RunID)
	if err != nil {
		t.Fatal(err)
	}
	artifactValue, err := contracts.RedactedJSONValue(applied)
	if err != nil {
		t.Fatal(err)
	}
	artifact := artifactValue.(map[string]any)
	result := copyPolicyObject(artifact)
	result["knowledge_action"] = "apply"
	result["prev_run_id"] = syncRun.RunID
	result["evidence_refs"] = []any{"evidence/apply-result.json"}
	body, err := contracts.MarshalRedactedJSON(applied)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.FinishWithFiles(result, "", []agentruntime.RunFile{{
		Path: "evidence/apply-result.json", Data: body, Mode: 0o644,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := knowledge.CompleteRunApplication(repo, run.RunID); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestKnowledgePolicyRequiresCurrentSnapshotAndAppliedCandidate(t *testing.T) {
	repo := knowledgePolicyRepo(t)
	candidate, err := knowledge.Sync(repo, "main", &knowledge.Proposal{
		Action: knowledge.ActionSync,
		Changes: []knowledge.Change{{
			Path: "knowledge/modules/app.md", Content: "# App\n\n当前版本为 2。\n",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	syncRun := recordKnowledgeSyncRun(t, repo, candidate)

	check := evaluateKnowledgePolicy(repo)
	if check.Status != "BLOCKED" || check.SyncRunID != syncRun.RunID {
		t.Fatalf("未应用的知识候选必须阻断：%+v", check)
	}
	applyRun := recordKnowledgeApplyRun(t, repo, syncRun, candidate)
	check = evaluateKnowledgePolicy(repo)
	if check.Status != "PASS" || check.SyncRunID != syncRun.RunID || check.ApplyRunID != applyRun.RunID {
		t.Fatalf("同一源码快照的已应用候选应通过：%+v", check)
	}

	document := filepath.Join(repo, "knowledge", "modules", "app.md")
	applied, err := os.ReadFile(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(document, []byte("# App\n\n人工改写了已应用内容。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check = evaluateKnowledgePolicy(repo)
	if check.Status != "BLOCKED" {
		t.Fatalf("应用后的知识文件变化必须重新阻断：%+v", check)
	}
	if err := os.WriteFile(document, applied, 0o644); err != nil {
		t.Fatal(err)
	}

	testutil.Write(t, repo, "src/app.go", "package app\n\nconst Version = 3\n")
	check = evaluateKnowledgePolicy(repo)
	if check.Status != "BLOCKED" {
		t.Fatalf("源码变化后旧同步记录不能继续通过：%+v", check)
	}
}

func TestKnowledgePolicyAcceptsExplicitNoChangeForCurrentSnapshot(t *testing.T) {
	repo := knowledgePolicyRepo(t)
	candidate, err := knowledge.Sync(repo, "main", &knowledge.Proposal{Action: knowledge.ActionSync})
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Status != "PASS" || candidate.Decision != knowledge.DecisionNoChange {
		t.Fatalf("当前候选应明确确认无需修改：%+v", candidate)
	}
	syncRun := recordKnowledgeSyncRun(t, repo, candidate)
	check := evaluateKnowledgePolicy(repo)
	if check.Status != "PASS" || check.SyncRunID != syncRun.RunID || check.ApplyRunID != "" {
		t.Fatalf("明确 no_change 应通过且不要求 apply：%+v", check)
	}
}

func TestRegistryValidatesKnowledgePolicy(t *testing.T) {
	repo := t.TempDir()
	registry := `baseline: default_branch
knowledge_policy: block
commands: {}
gates:
  - id: scope
    modes: [admission]
    runner: script
    required: true
`
	testutil.Write(t, repo, "gates/registry.yml", registry)
	loaded, err := LoadRegistry(repo)
	if err != nil || loaded.KnowledgePolicy != "block" {
		t.Fatalf("knowledge_policy 未正确加载：%+v %v", loaded, err)
	}
	testutil.Write(t, repo, "gates/registry.yml", strings.Replace(
		registry, "knowledge_policy: block", "knowledge_policy: required", 1,
	))
	if _, err := LoadRegistry(repo); err == nil || !strings.Contains(err.Error(), "knowledge_policy") {
		t.Fatalf("无效 knowledge_policy 应被拒绝：%v", err)
	}
}

func TestReleaseBlocksConfiguredKnowledgePolicyWithoutSync(t *testing.T) {
	fixture := newGateFixtureWith(t, func(item *gateFixture) {
		item.registry(item.command("lint"), item.command("unittest"), map[string]any{
			"knowledge_policy": "block",
		})
	})
	fixture.goodChange()
	testutil.Write(t, fixture.repo, "knowledge/README.md", "# Knowledge\n")
	testutil.Write(t, fixture.repo, "knowledge/map.yml", "version: 1\nrules: []\n")
	admission := fixture.admission("")
	fixture.submit(admission, cleanReview(nil))
	released := fixture.release("alice")
	if resultStatus(released) != "BLOCKED" {
		t.Fatalf("缺少当前快照的知识同步结果时不能准出：%+v", released)
	}
	for _, item := range contracts.Objects(released["checks"]) {
		if contracts.String(item, "id") == "R6" &&
			contracts.String(item, "status") == "BLOCKED" {
			return
		}
	}
	t.Fatalf("准出结果缺少 R6 知识同步阻断：%+v", released)
}
