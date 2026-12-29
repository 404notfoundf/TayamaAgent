package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func installTestSkill(t *testing.T, name string) string {
	t.Helper()
	root := os.Getenv("CURSOR_HOME")
	if root == "" {
		root = t.TempDir()
		t.Setenv("CURSOR_HOME", root)
	}
	path := filepath.Join(root, "skills", name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("test skill: "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := contracts.FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	return "sha256:" + digest
}

func TestRecordHarnessCalls(t *testing.T) {
	repo := t.TempDir()
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	version := installTestSkill(t, "diagnosing-bugs")
	policy := Policy{
		Agent: "diagnose", InputRef: "evidence/analysis-submitted.json",
		Allowed: []string{"diagnosing-bugs"}, Required: []string{"diagnosing-bugs"},
		Sections: map[string][]string{"diagnosing-bugs": {"## 红绿循环"}},
	}
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{map[string]any{
			"name": "diagnosing-bugs", "version": version,
			"artifact": "## 红绿循环\n先复现失败，API_KEY=secret-value",
		}},
	})
	if err != nil || len(problems) != 0 || len(records) != 1 {
		t.Fatalf("有效调用失败：%v %v %v", records, problems, err)
	}
	artifact := contracts.String(records[0], "artifact")
	if strings.Contains(artifact, "secret-value") || !strings.Contains(artifact, "[REDACTED]") {
		t.Fatalf("产物未脱敏：%s", artifact)
	}
	ref := contracts.String(records[0], "artifact_ref")
	if !run.HasEvidence(ref) || contracts.String(records[0], "artifact_sha256") == "" {
		t.Fatalf("产物证据未保存：%v", records[0])
	}
	saved, err := contracts.ReadObject(filepath.Join(run.Evidence, "harness", "calls.json"))
	if err != nil || len(contracts.Objects(saved["calls"])) != 1 {
		t.Fatalf("调用清单不正确：%v %v", saved, err)
	}
}

func TestRecordRejectsWholeInvalidSubmission(t *testing.T) {
	repo := t.TempDir()
	run, err := agentruntime.CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	version := installTestSkill(t, "expert-reviewer")
	policy := Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
		Sections: map[string][]string{"expert-reviewer": {"## Spec", "## Standards"}},
	}
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{
			map[string]any{"name": "unknown", "version": "v1", "artifact": ""},
			map[string]any{"name": "expert-reviewer", "version": version, "artifact": "只有 Spec"},
			map[string]any{"name": "expert-reviewer", "version": version, "artifact": strings.Repeat("x", MaxArtifactBytes+1)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "；")
	for _, needle := range []string{"不允许", "version", "缺少 artifact", "缺少 ## Spec", "缺少 ## Standards", "超过"} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("缺少问题 %q：%s", needle, joined)
		}
	}
	if len(records) != 0 {
		t.Fatalf("无效提交不应返回调用：%v", records)
	}
	if _, err := os.Stat(filepath.Join(run.Evidence, "harness", "calls.json")); !os.IsNotExist(err) {
		t.Fatal("无效提交不应保存任何 Harness 证据")
	}
}

func TestRecordRejectsForgedHarnessVersion(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	installTestSkill(t, "expert-reviewer")
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
	}, map[string]any{"harness_calls": []any{map[string]any{
		"name":     "expert-reviewer",
		"version":  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"artifact": "reviewed the actual spec and standards",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 || !strings.Contains(strings.Join(problems, "；"), "version 与已安装 Harness SKILL.md") {
		t.Fatalf("伪造版本应被拒绝：records=%v problems=%v", records, problems)
	}
	if _, err := os.Stat(filepath.Join(run.Evidence, "harness", "calls.json")); !os.IsNotExist(err) {
		t.Fatal("伪造版本不应留下 Harness 调用证据")
	}
}

func TestRecordAllowsNoCallsWhenNoneRequired(t *testing.T) {
	repo := t.TempDir()
	run, err := agentruntime.CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"},
	}, map[string]any{"summary": "仅文档审查"})
	if err != nil || len(problems) != 0 || len(records) != 0 {
		t.Fatalf("没有必需 Skill 时允许省略调用：%v %v %v", records, problems, err)
	}
}

func TestRecordOptionalAdvisorMetadata(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	installTestSkill(t, "expert-reviewer")
	archReview := installTestSkill(t, "arch-review")
	policy := Policy{
		Agent: "gate", InputRef: "evidence/review-submitted.json",
		Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
		Advisor: AdvisorPolicy{
			Allowed: []string{"arch-review"}, Triggers: []string{"money"},
		},
	}
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{
			map[string]any{
				"name": "expert-reviewer", "version": installTestSkill(t, "expert-reviewer"),
				"artifact": "primary review",
			},
			map[string]any{
				"name": "arch-review", "version": archReview,
				"artifact": "金额换算存在舍入风险", "role": "advisor",
				"trigger": "money", "outcome": "ok", "duration_ms": 1250,
			},
		},
	})
	if err != nil || len(problems) != 0 || len(records) != 2 {
		t.Fatalf("Advisor 调用应被记录：%v %v %v", records, problems, err)
	}
	summary := SummarizeAdvisor(policy.Advisor, records)
	if contracts.String(summary, "status") != "completed" ||
		contracts.IntValue(summary["duration_ms"]) != 1250 ||
		!strings.Contains(strings.Join(contracts.StringSlice(summary["triggers"]), ","), "money") {
		t.Fatalf("Advisor 摘要不完整：%v", summary)
	}
}

func TestRecordAdvisorFailureKeepsCallEvidence(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	archReview := installTestSkill(t, "arch-review")
	policy := Policy{
		Agent: "gate", Allowed: []string{"arch-review"},
		Advisor: AdvisorPolicy{
			Allowed: []string{"arch-review"}, Triggers: []string{"user_requested"},
		},
	}
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{map[string]any{
			"name": "arch-review", "version": archReview, "role": "advisor",
			"trigger": "user_requested", "outcome": "timeout",
			"duration_ms": 5000, "error": "Advisor 在截止时间前没有完成，API_KEY=secret-advisor",
		}},
	})
	if err != nil || len(problems) != 0 || len(records) != 1 {
		t.Fatalf("Advisor 超时应保留调用证据：%v %v %v", records, problems, err)
	}
	if summary := SummarizeAdvisor(policy.Advisor, records); contracts.String(summary, "status") != "timeout" {
		t.Fatalf("超时状态未保留：%v", summary)
	}
	if strings.Contains(contracts.String(records[0], "error"), "secret-advisor") ||
		!strings.Contains(contracts.String(records[0], "error"), "[REDACTED]") {
		t.Fatalf("Advisor 错误未脱敏：%v", records[0])
	}
}

func TestRecordRejectsUntriggeredAdvisor(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	archReview := installTestSkill(t, "arch-review")
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"arch-review"},
		Advisor: AdvisorPolicy{Allowed: []string{"arch-review"}},
	}, map[string]any{
		"harness_calls": []any{map[string]any{
			"name": "arch-review", "version": archReview, "role": "advisor",
			"trigger": "money", "outcome": "ok", "duration_ms": 10, "artifact": "second opinion",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 ||
		!strings.Contains(strings.Join(problems, "；"), "未命中 Advisor 触发条件") {
		t.Fatalf("未触发时不能调用 Advisor：%v %v", records, problems)
	}
}
