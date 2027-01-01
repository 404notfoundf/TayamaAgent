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
	root := os.Getenv(contracts.SkillHomeEnv)
	if root == "" {
		root = t.TempDir()
		t.Setenv(contracts.SkillHomeEnv, root)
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

func platformAdvisorCall(
	t *testing.T,
	run agentruntime.RunRecord,
	record AdvisorExecutionRecord,
	artifact string,
) map[string]any {
	t.Helper()
	record.PlatformGenerated = true
	record.Role = "advisor"
	if record.Outcome == "ok" {
		if err := run.WriteJSONFile(
			"evidence/advisor/response.json",
			map[string]any{"conclusion": map[string]any{"summary": "second opinion"}},
		); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(run.EvidencePath(), "advisor", "response.json")
		digest, err := contracts.FileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		record.ResponseRef = "evidence/advisor/response.json"
		record.ResponseSHA256 = digest
		record.Model = map[string]any{
			"provider": "test", "name": "advisor", "version": "1", "parameters": map[string]any{},
		}
		record.Cost = map[string]any{"amount": 0.1, "currency": "USD", "known": true}
	}
	if err := SavePlatformAdvisor(run, record); err != nil {
		t.Fatal(err)
	}
	return record.Call(artifact)
}

func platformHarnessCall(
	t *testing.T,
	run agentruntime.RunRecord,
	record PlatformHarnessExecutionRecord,
) map[string]any {
	t.Helper()
	record.PlatformGenerated = true
	record.Role = "primary"
	if record.Outcome == "ok" {
		ref := "evidence/harness-" + record.Name + "/response.json"
		if err := run.WriteJSONFile(
			ref,
			map[string]any{"conclusion": map[string]any{"artifact": record.Artifact}},
		); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(filepath.Dir(run.EvidencePath()), filepath.FromSlash(ref))
		digest, err := contracts.FileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		record.ResponseRef = ref
		record.ResponseSHA256 = digest
		record.Model = map[string]any{
			"provider": "test", "name": "primary-harness", "version": "1",
			"parameters": map[string]any{},
		}
		record.Cost = map[string]any{"amount": 0.05, "currency": "USD", "known": true}
		record.Artifact = contracts.RedactText(record.Artifact)
	}
	ledger := PlatformHarnessLedger{
		SchemaVersion: 1, Calls: []PlatformHarnessExecutionRecord{record},
	}
	if err := SavePlatformHarness(run, &ledger); err != nil {
		t.Fatal(err)
	}
	return ledger.Calls[0].Call()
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
	artifact := "## 红绿循环\n先复现失败，API_KEY=secret-value"
	call := platformHarnessCall(t, run, PlatformHarnessExecutionRecord{
		Name: "diagnosing-bugs", Version: version,
		Outcome: "ok", DurationMS: 750, Adapter: "test-runner",
		Artifact: artifact,
	})
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{call},
	})
	if err != nil || len(problems) != 0 || len(records) != 1 {
		t.Fatalf("有效调用失败：%v %v %v", records, problems, err)
	}
	savedArtifact := contracts.String(records[0], "artifact")
	if strings.Contains(savedArtifact, "secret-value") || !strings.Contains(savedArtifact, "[REDACTED]") {
		t.Fatalf("产物未脱敏：%s", savedArtifact)
	}
	ref := contracts.String(records[0], "artifact_ref")
	if !run.HasEvidence(ref) || contracts.String(records[0], "artifact_sha256") == "" {
		t.Fatalf("产物证据未保存：%v", records[0])
	}
	if !contracts.Bool(records[0], "platform_generated") ||
		contracts.IntValue(records[0]["duration_ms"]) != 750 ||
		contracts.String(records[0], "adapter") != "test-runner" {
		t.Fatalf("平台 Harness 元数据未保留：%v", records[0])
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
	records, problems, err := RecordRecorded(run, policy, map[string]any{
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

func TestRecordIgnoresRepositoryLocalHarnessSkills(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("TAYAMA_SKILL_HOME", t.TempDir())
	t.Setenv(contracts.SkillHomeEnv, t.TempDir())
	local := filepath.Join(repo, ".cursor", "skills", "expert-reviewer", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("untrusted repository skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run, err := agentruntime.CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := contracts.FileSHA256(local)
	if err != nil {
		t.Fatal(err)
	}
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
	}, map[string]any{"harness_calls": []any{map[string]any{
		"name": "expert-reviewer", "version": "sha256:" + digest, "artifact": "repo supplied",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 ||
		!strings.Contains(strings.Join(problems, "；"), "找不到可校验的 Harness Skill") {
		t.Fatalf("业务仓内 Skill 不能作为可信 Harness：records=%v problems=%v", records, problems)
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
	primaryArtifact := "primary review"
	primaryCall := platformHarnessCall(t, run, PlatformHarnessExecutionRecord{
		Name: "expert-reviewer", Version: installTestSkill(t, "expert-reviewer"),
		Outcome: "ok", DurationMS: 400, Adapter: "test-runner",
		Artifact: primaryArtifact,
	})
	call := platformAdvisorCall(t, run, AdvisorExecutionRecord{
		Name: "arch-review", Version: archReview, Trigger: "money",
		Outcome: "ok", DurationMS: 1250,
	}, "金额换算存在舍入风险")
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{
			primaryCall,
			call,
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
	model, _ := contracts.Object(records[1]["model"])
	if !contracts.Bool(records[1], "platform_generated") ||
		contracts.String(model, "name") != "advisor" {
		t.Fatalf("Advisor 缺少平台身份或模型记录：%v", records[1])
	}
}

func TestRecordRejectsModelReportedPrimaryWithoutPlatformLedger(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	version := installTestSkill(t, "expert-reviewer")
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
	}, map[string]any{"harness_calls": []any{map[string]any{
		"name": "expert-reviewer", "version": version,
		"artifact": "## Spec\nmodel artifact\n## Standards\nmodel claims",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "；")
	if len(records) != 0 ||
		!strings.Contains(joined, "缺少平台 Harness 执行账本") ||
		!strings.Contains(joined, "缺少平台 Harness 执行记录") {
		t.Fatalf("模型自报主 Harness 必须被拒绝：records=%v problems=%v", records, problems)
	}
}

func TestRecordRejectsTamperedPlatformHarnessArtifact(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	version := installTestSkill(t, "expert-reviewer")
	call := platformHarnessCall(t, run, PlatformHarnessExecutionRecord{
		Name: "expert-reviewer", Version: version, Outcome: "ok", DurationMS: 25,
		Artifact: "## Spec\n原结论\n## Standards\n原证据",
	})
	call["artifact"] = "## Spec\n篡改结论\n## Standards\n原证据"
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
	}, map[string]any{"harness_calls": []any{call}})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 || !strings.Contains(strings.Join(problems, "；"), "产物与平台 Harness 执行记录不一致") {
		t.Fatalf("篡改平台产物必须被拒绝：records=%v problems=%v", records, problems)
	}
}

func TestRecordRejectsTamperedPlatformHarnessResponse(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	version := installTestSkill(t, "expert-reviewer")
	call := platformHarnessCall(t, run, PlatformHarnessExecutionRecord{
		Name: "expert-reviewer", Version: version, Outcome: "ok", DurationMS: 25,
		Artifact: "## Spec\n原结论\n## Standards\n原证据",
	})
	path := filepath.Join(run.EvidencePath(), "harness-expert-reviewer", "response.json")
	if err := os.WriteFile(path, []byte(`{"tampered":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
	}, map[string]any{"harness_calls": []any{call}})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 || !strings.Contains(strings.Join(problems, "；"), "响应摘要不匹配") {
		t.Fatalf("篡改平台响应必须被拒绝：records=%v problems=%v", records, problems)
	}
}

func TestRecordPlatformHarnessFailureAndModelSelfReportDegrade(t *testing.T) {
	t.Run("failed platform execution", func(t *testing.T) {
		run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
		if err != nil {
			t.Fatal(err)
		}
		version := installTestSkill(t, "expert-reviewer")
		call := platformHarnessCall(t, run, PlatformHarnessExecutionRecord{
			Name: "expert-reviewer", Version: version, Outcome: "timeout",
			DurationMS: 5000, ErrorText: "平台执行超时",
		})
		records, problems, err := Record(run, Policy{
			Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
		}, map[string]any{"harness_calls": []any{call}})
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != 0 || !strings.Contains(strings.Join(problems, "；"), "执行未成功") {
			t.Fatalf("失败的平台 Harness 不能通过：records=%v problems=%v", records, problems)
		}
	})

	t.Run("model self report beside platform ledger", func(t *testing.T) {
		run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
		if err != nil {
			t.Fatal(err)
		}
		version := installTestSkill(t, "expert-reviewer")
		call := platformHarnessCall(t, run, PlatformHarnessExecutionRecord{
			Name: "expert-reviewer", Version: version, Outcome: "ok", DurationMS: 25,
			Artifact: "## Spec\n原结论\n## Standards\n原证据",
		})
		records, problems, err := Record(run, Policy{
			Agent: "gate", Allowed: []string{"expert-reviewer"}, Required: []string{"expert-reviewer"},
		}, map[string]any{
			"harness_calls":       []any{call},
			"model_harness_calls": []any{map[string]any{"name": "expert-reviewer"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != 0 || !strings.Contains(strings.Join(problems, "；"), "主模型自报 Harness") {
			t.Fatalf("主模型自报必须导致降级：records=%v problems=%v", records, problems)
		}
	})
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
	call := platformAdvisorCall(t, run, AdvisorExecutionRecord{
		Name: "arch-review", Version: archReview, Trigger: "user_requested",
		Outcome: "timeout", DurationMS: 5000,
		ErrorText: "Advisor 在截止时间前没有完成，API_KEY=secret-advisor",
	}, "")
	records, problems, err := Record(run, policy, map[string]any{
		"harness_calls": []any{call},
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

func TestRecordRejectsAdvisorWithoutPlatformLedger(t *testing.T) {
	run, err := agentruntime.CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	archReview := installTestSkill(t, "arch-review")
	records, problems, err := Record(run, Policy{
		Agent: "gate", Allowed: []string{"arch-review"},
		Advisor: AdvisorPolicy{
			Allowed: []string{"arch-review"}, Triggers: []string{"money"},
		},
	}, map[string]any{
		"harness_calls": []any{map[string]any{
			"name": "arch-review", "version": archReview, "role": "advisor",
			"trigger": "money", "outcome": "ok", "duration_ms": 10,
			"artifact": "model-reported second opinion", "platform_generated": true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 ||
		!strings.Contains(strings.Join(problems, "；"), "缺少平台 Advisor 执行记录") {
		t.Fatalf("主模型自报 Advisor 必须被拒绝：%v %v", records, problems)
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
