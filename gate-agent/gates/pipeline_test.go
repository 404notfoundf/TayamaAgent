package gate

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"tayamaagent.local/gate-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	"tayamaagent.local/platform/harness"
	agentruntime "tayamaagent.local/platform/runtime"
)

const cleanImplementation = "def discount(amount, percent):\n    return amount * percent / 100\n"

const gateTest = `import sys, unittest
sys.path.insert(0, "src")
from price import discount
class T(unittest.TestCase):
    def test_zero(self):
        self.assertEqual(discount(100, 0), 0)
`

const lintScript = `import pathlib, sys
bad = [f"{p.as_posix()}:{n}:1: X001 禁止 TODO" for p in sorted(pathlib.Path("src").glob("*.py"))
       for n, t in enumerate(p.read_text(encoding="utf-8").splitlines(), 1) if "TODO" in t]
print("\n".join(bad))
sys.exit(1 if bad else 0)
`

type gateFixture struct {
	t    *testing.T
	repo string
	tool string
}

func newGateFixture(t *testing.T) *gateFixture {
	return newGateFixtureWith(t, nil)
}

func newGateFixtureWith(t *testing.T, configure func(*gateFixture)) *gateFixture {
	t.Helper()
	installTestHarnessSkills(t, "expert-reviewer", "harness-quality", "arch-review", "security-audit")
	fixture := &gateFixture{
		t: t, repo: filepath.Join(t.TempDir(), "业务 仓"),
		tool: installGateTestTool(t),
	}
	if err := os.MkdirAll(fixture.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, fixture.repo, "init", "-q", "-b", "main")
	testutil.Write(t, fixture.repo, "src/price.py", cleanImplementation)
	testutil.Write(t, fixture.repo, "tests/test_price.py", gateTest)
	testutil.Write(t, fixture.repo, "lint.py", lintScript)
	fixture.registry(fixture.command("lint"), fixture.command("unittest"), nil)
	if configure != nil {
		configure(fixture)
	}
	fixture.commit("base")
	testutil.Git(t, fixture.repo, "checkout", "-q", "-b", "feature")
	return fixture
}

func installTestHarnessSkills(t *testing.T, names ...string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CURSOR_HOME", root)
	for _, name := range names {
		path := filepath.Join(root, "skills", name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test harness skill: "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func fixtureHarnessVersion(name string) string {
	path := filepath.Join(os.Getenv("CURSOR_HOME"), "skills", name, "SKILL.md")
	digest, err := contracts.FileSHA256(path)
	if err != nil {
		panic(err)
	}
	return "sha256:" + digest
}

func installGateTestTool(t *testing.T) string {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "gate-test-tool"+filepath.Ext(source))
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	return target
}

func useCaseToolPath(t *testing.T) {
	t.Helper()
	tool := installGateTestTool(t)
	directory := filepath.Dir(tool)
	names := map[string]string{"python": "python", "npm": "npm"}
	if runtime.GOOS == "windows" {
		names = map[string]string{"python": "python.cmd", "npm": "npm.cmd"}
	}
	for argument, name := range names {
		path := filepath.Join(directory, name)
		mode := os.FileMode(0o755)
		if runtime.GOOS == "windows" {
			body := "@\"" + tool + "\" -test.run=TestGateToolHelper$ -- " + argument + " %*"
			mode = 0o644
			if err := os.WriteFile(path, []byte(body+"\n"), mode); err != nil {
				t.Fatal(err)
			}
		} else {
			body := "#!/bin/sh\nexec \"" + strings.ReplaceAll(tool, `"`, `\"`) +
				"\" -test.run=TestGateToolHelper$ -- " + argument + " \"$@\"\n"
			if err := os.WriteFile(path, []byte(body), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func (fixture *gateFixture) command(arguments ...string) string {
	values := []string{`"` + fixture.tool + `"`, "-test.run=^TestGateToolHelper$", "--"}
	for _, argument := range arguments {
		if strings.ContainsAny(argument, " \t\"") {
			argument = `"` + strings.ReplaceAll(argument, `"`, `\"`) + `"`
		}
		values = append(values, argument)
	}
	return strings.Join(values, " ")
}

func (fixture *gateFixture) registry(lint, test string, overrides map[string]any) {
	fixture.t.Helper()
	_, file, _, _ := runtime.Caller(0)
	template := filepath.Join(filepath.Dir(file), "..", "..", "gate-agent", "templates", "registry.yml")
	data, err := os.ReadFile(template)
	if err != nil {
		fixture.t.Fatal(err)
	}
	value := map[string]any{}
	if err := yaml.Unmarshal(data, &value); err != nil {
		fixture.t.Fatal(err)
	}
	value["commands"] = map[string]any{"lint": lint, "test": test}
	for key, item := range overrides {
		value[key] = item
	}
	body, err := yaml.Marshal(value)
	if err != nil {
		fixture.t.Fatal(err)
	}
	testutil.Write(fixture.t, fixture.repo, "gates/registry.yml", string(body))
}

func (fixture *gateFixture) commit(message string) {
	fixture.t.Helper()
	testutil.Git(fixture.t, fixture.repo, "add", "-A", "--", ".", ":(exclude)runs")
	testutil.Git(fixture.t, fixture.repo, "-c", "user.name=t", "-c", "user.email=t@t",
		"-c", "commit.gpgsign=false", "commit", "-q", "-m", message)
}

func (fixture *gateFixture) goodChange() {
	testutil.Write(fixture.t, fixture.repo, "src/price.py",
		"def discount(amount, percent):\n    return round(amount * percent / 100, 2)\n")
}

func (fixture *gateFixture) badChange() {
	testutil.Write(fixture.t, fixture.repo, "src/price.py",
		"def discount(amount, percent):\n    return amount * percent\n")
}

func (fixture *gateFixture) admission(previous string) map[string]any {
	fixture.t.Helper()
	result, err := Admission(fixture.repo, "", previous)
	if err != nil {
		fixture.t.Fatal(err)
	}
	return result
}

func (fixture *gateFixture) submit(run map[string]any, review map[string]any) map[string]any {
	fixture.t.Helper()
	if _, exists := review["harness_calls"]; !exists {
		review["harness_calls"] = expertReviewHarness()
	}
	prepareGatePrimaryHarness(fixture.t, fixture.repo, contracts.String(run, "run_id"), review)
	result, err := SubmitReview(contracts.String(run, "run_id"), review, fixture.repo)
	if err != nil {
		fixture.t.Fatal(err)
	}
	return result
}

func prepareGatePrimaryHarness(
	t *testing.T,
	repo, runID string,
	review map[string]any,
) {
	t.Helper()
	calls := contracts.Objects(review["harness_calls"])
	if len(calls) == 0 {
		return
	}
	record, err := agentruntime.OpenRun(repo, runID)
	if err != nil {
		t.Fatal(err)
	}
	ledger := harness.PlatformHarnessLedger{
		SchemaVersion: 1,
		Calls:         []harness.PlatformHarnessExecutionRecord{},
	}
	for _, call := range calls {
		if contracts.String(call, "role") == "advisor" {
			continue
		}
		name := contracts.String(call, "name")
		entry := harness.PlatformHarnessExecutionRecord{
			PlatformGenerated: true, Role: "primary", Name: name,
			Version: contracts.String(call, "version"), Outcome: "ok",
			DurationMS: 10, Adapter: "gate-test-tool",
			Artifact: contracts.String(call, "artifact"),
		}
		if entry.Version == "" {
			entry.Version = fixtureHarnessVersion(name)
		}
		ref := evaluation.HarnessArtifactRef(name, "response.json")
		if err := record.WriteJSONFile(ref, map[string]any{
			"conclusion": map[string]any{"artifact": entry.Artifact},
		}); err != nil {
			t.Fatal(err)
		}
		digest, err := contracts.FileSHA256(
			filepath.Join(record.Path, filepath.FromSlash(ref)),
		)
		if err != nil {
			t.Fatal(err)
		}
		entry.ResponseRef = ref
		entry.ResponseSHA256 = digest
		entry.Model = map[string]any{
			"provider": "test", "name": "gate-primary-harness", "version": "1",
			"parameters": map[string]any{},
		}
		entry.Cost = map[string]any{"amount": 0.01, "currency": "USD", "known": true}
		ledger.Calls = append(ledger.Calls, entry)
	}
	if len(ledger.Calls) == 0 {
		return
	}
	if err := harness.SavePlatformHarness(record, &ledger); err != nil {
		t.Fatal(err)
	}
	recorded := make([]any, 0, len(calls))
	index := 0
	for _, call := range calls {
		if contracts.String(call, "role") == "advisor" {
			recorded = append(recorded, call)
			continue
		}
		recorded = append(recorded, ledger.Calls[index].Call())
		index++
	}
	review["harness_calls"] = recorded
}

func (fixture *gateFixture) release(signer string) map[string]any {
	fixture.t.Helper()
	result, err := Release(fixture.repo, signer, releaseHarnessSubmission())
	if err != nil {
		fixture.t.Fatal(err)
	}
	return result
}

func TestReleaseRunRejectsWrongExplicitAdmission(t *testing.T) {
	fixture := newGateFixture(t)
	fixture.goodChange()
	first := fixture.admission("")
	admitted := fixture.submit(first, cleanReview(nil))
	if contracts.String(admitted, "status") != "PASS" {
		t.Fatalf("前置准入应通过：%v", admitted)
	}
	result, err := ReleaseRun(
		fixture.repo, "20990101-000000-gate-01", "reviewer",
		releaseHarnessSubmission(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "status") != "NOT_RUN" ||
		result["admission_run_id"] != nil ||
		!strings.Contains(contracts.String(result, "reason"), "20990101-000000-gate-01") {
		t.Fatalf("准出没有绑定显式准入运行：%v", result)
	}
}

func TestAdmissionKeepsMeasuredModelCostAndAdapterEvidence(t *testing.T) {
	fixture := newGateFixture(t)
	fixture.goodChange()
	first := fixture.admission("")
	record, err := agentruntime.OpenRun(fixture.repo, contracts.String(first, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	err = record.Update(func(update *agentruntime.RunUpdate) error {
		for _, name := range []string{"response.json", "cursor-telemetry.json"} {
			if err := update.WriteJSONFile("evidence/adapter/"+name, map[string]any{}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cost := map[string]any{
		"amount": 0.25, "currency": "USD", "known": true,
		"source": "cursor-cli-stream-json",
	}
	review := cleanReview(map[string]any{
		"model": map[string]any{
			"provider": "cursor", "name": "gpt-test", "version": "2026-12-30",
			"parameters": map[string]any{},
		},
		"cost": cost,
	})
	prepareGatePrimaryHarness(t, fixture.repo, contracts.String(first, "run_id"), review)
	final, err := SubmitReview(contracts.String(first, "run_id"), review, fixture.repo)
	if err != nil {
		t.Fatal(err)
	}
	model, _ := final["model"].(map[string]any)
	if contracts.String(model, "version") != "2026-12-30" {
		t.Fatalf("准入结果缺少平台遥测模型：%v", final)
	}
	savedCost, _ := final["cost"].(map[string]any)
	if contracts.String(savedCost, "source") != "cursor-cli-stream-json" {
		t.Fatalf("准入结果缺少实测成本：%v", final)
	}
	refs := contracts.StringSlice(final["evidence_refs"])
	for _, ref := range []string{
		"evidence/adapter/response.json",
		"evidence/adapter/cursor-telemetry.json",
	} {
		if !containString(refs, ref) {
			t.Fatalf("准入结果缺少适配器证据 %s：%v", ref, refs)
		}
	}
}

func TestAdmissionActionsRunIDBindsAdmissionAndReview(t *testing.T) {
	fixture := newGateFixture(t)
	t.Setenv("TAYAMA_ADMISSION_ACTIONS_RUN_ID", "123456789")
	fixture.goodChange()
	first := fixture.admission("")
	if contracts.String(first, "admission_actions_run_id") != "123456789" {
		t.Fatalf("准入结果没有绑定原始 Actions admission run ID：%v", first)
	}

	t.Setenv("TAYAMA_ADMISSION_ACTIONS_RUN_ID", "987654321")
	if _, err := SubmitReview(
		contracts.String(first, "run_id"), cleanReview(nil), fixture.repo,
	); err == nil || !strings.Contains(err.Error(), "Actions admission run ID") {
		t.Fatalf("错配的原始 Actions admission run ID 未被拒绝：%v", err)
	}

	t.Setenv("TAYAMA_ADMISSION_ACTIONS_RUN_ID", "123456789")
	final := fixture.submit(first, cleanReview(nil))
	if contracts.String(final, "admission_actions_run_id") != "123456789" {
		t.Fatalf("最终审查结果丢失原始 Actions admission run ID：%v", final)
	}

	t.Setenv("TAYAMA_ADMISSION_ACTIONS_RUN_ID", "987654321")
	mismatched, err := ReleaseRun(
		fixture.repo,
		contracts.String(final, "run_id"),
		"reviewer",
		releaseHarnessSubmission(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(mismatched, "status") != "NOT_RUN" ||
		!strings.Contains(contracts.String(mismatched, "reason"), "Actions admission run ID") {
		t.Fatalf("准出没有拒绝错配的原始 Actions admission run ID：%v", mismatched)
	}

	t.Setenv("TAYAMA_ADMISSION_ACTIONS_RUN_ID", "123456789")
	released, err := ReleaseRun(
		fixture.repo,
		contracts.String(final, "run_id"),
		"reviewer",
		releaseHarnessSubmission(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(released, "status") != "PASS" ||
		contracts.String(released, "admission_run_id") != contracts.String(final, "run_id") ||
		contracts.String(released, "admission_actions_run_id") != "123456789" {
		t.Fatalf("准出结果没有保留原始准入与 Actions run ID 绑定：%v", released)
	}
}

func reviewFinding(extra map[string]any) map[string]any {
	item := map[string]any{
		"severity": "HIGH", "file": "src/price.py", "line": 2, "summary": "百分比未换算",
		"root_cause": "百分比未换算", "evidence": "percent 是百分比",
		"before": "return amount * percent", "after": "return amount * percent / 100",
		"suggestion": "除以 100", "verify": "补单测", "scope": "incremental",
	}
	for key, value := range extra {
		item[key] = value
	}
	return item
}

func cleanReview(extra map[string]any) map[string]any {
	item := map[string]any{"summary": "审查了 price.py", "findings": []any{}}
	for key, value := range extra {
		item[key] = value
	}
	if _, exists := item["harness_calls"]; !exists {
		item["harness_calls"] = expertReviewHarness()
	}
	return item
}

func expertReviewHarness() []any {
	return []any{map[string]any{
		"name":     "expert-reviewer",
		"version":  fixtureHarnessVersion("expert-reviewer"),
		"artifact": "## Spec\n核对本次需求的百分比语义。\n## Standards\n检查实现是否符合契约和现有测试。",
	}}
}

func releaseHarnessSubmission() map[string]any {
	return map[string]any{"harness_calls": []any{map[string]any{
		"name":     "harness-quality",
		"version":  fixtureHarnessVersion("harness-quality"),
		"artifact": "## 真实检查\nR1-R3 来自真实门禁结果，单测命令实际执行。\n## 人工签字\n尚未签字，等待用户明确确认。",
	}}}
}

func advisorReview(t *testing.T, trigger, outcome, errorText string, duration int) map[string]any {
	t.Helper()
	review := cleanReview(nil)
	call := map[string]any{
		"name": "arch-review", "version": fixtureHarnessVersion("arch-review"),
		"role": "advisor", "trigger": trigger, "outcome": outcome,
		"duration_ms": duration,
	}
	if outcome == "ok" {
		call["artifact"] = "## 架构第二意见\n金额换算需要保持输入单位与输出单位一致。"
	} else {
		call["error"] = errorText
	}
	calls := contracts.Objects(review["harness_calls"])
	review["harness_calls"] = append(calls, call)
	return review
}

func recordAdvisorReview(
	t *testing.T,
	fixture *gateFixture,
	run map[string]any,
	review map[string]any,
) map[string]any {
	t.Helper()
	calls := contracts.Objects(review["harness_calls"])
	for index, call := range calls {
		if contracts.String(call, "role") != "advisor" {
			continue
		}
		record, err := agentruntime.OpenRun(fixture.repo, contracts.String(run, "run_id"))
		if err != nil {
			t.Fatal(err)
		}
		ledger := harness.AdvisorExecutionRecord{
			PlatformGenerated: true, Role: "advisor",
			Name: contracts.String(call, "name"), Version: contracts.String(call, "version"),
			Trigger: contracts.String(call, "trigger"), Outcome: contracts.String(call, "outcome"),
			DurationMS: int64(contracts.IntValue(call["duration_ms"])),
			ErrorText:  contracts.String(call, "error"), Adapter: "gate-test-tool",
		}
		if ledger.Outcome == "ok" {
			if err := record.WriteJSONFile(
				"evidence/advisor/response.json",
				map[string]any{"conclusion": map[string]any{"summary": "second opinion"}},
			); err != nil {
				t.Fatal(err)
			}
			digest, err := contracts.FileSHA256(
				filepath.Join(record.Evidence, "advisor", "response.json"),
			)
			if err != nil {
				t.Fatal(err)
			}
			ledger.ResponseRef = evaluation.AdvisorArtifactRef("response.json")
			ledger.ResponseSHA256 = digest
			ledger.Model = map[string]any{
				"provider": "test", "name": "advisor", "version": "1",
				"parameters": map[string]any{},
			}
			ledger.Cost = map[string]any{"amount": 0.1, "currency": "USD", "known": true}
		}
		if err := harness.SavePlatformAdvisor(record, ledger); err != nil {
			t.Fatal(err)
		}
		calls[index] = ledger.Call(contracts.String(call, "artifact"))
	}
	review["harness_calls"] = calls
	return review
}

func gateStatus(result map[string]any, name string) string {
	for _, item := range contracts.Objects(result["gates"]) {
		if contracts.String(item, "id") == name {
			return contracts.String(item, "status")
		}
	}
	return ""
}

func checkStatus(result map[string]any, name string) string {
	for _, item := range contracts.Objects(result["checks"]) {
		if contracts.String(item, "id") == name {
			return contracts.String(item, "status")
		}
	}
	return ""
}

func resultStatus(result map[string]any) string {
	return contracts.String(result, "status")
}

func TestGateAcceptance(t *testing.T) {
	t.Run("no increment is skipped", func(t *testing.T) {
		fixture := newGateFixture(t)
		if result := fixture.admission(""); resultStatus(result) != "SKIPPED" {
			t.Fatalf("无增量应为 SKIPPED：%v", result)
		}
	})

	t.Run("clean increment passes only after review", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		if resultStatus(first) != "PARTIAL" || contracts.String(first, "human_action") != "submit_review" {
			t.Fatalf("应等待审查：%v", first)
		}
		review := func() map[string]any {
			return cleanReview(map[string]any{
				"model": map[string]any{
					"provider": "test", "name": "gate-fixture", "version": "1",
					"parameters": map[string]any{"mode": "review"},
				},
			})
		}
		type reviewResult struct {
			value map[string]any
			err   error
		}
		start := make(chan struct{})
		results := make(chan reviewResult, 2)
		submissions := make([]map[string]any, 2)
		for index := range submissions {
			submissions[index] = review()
			prepareGatePrimaryHarness(
				t, fixture.repo, contracts.String(first, "run_id"), submissions[index],
			)
		}
		for index := range submissions {
			submission := submissions[index]
			go func(submission map[string]any) {
				<-start
				value, err := SubmitReview(contracts.String(first, "run_id"), submission, fixture.repo)
				results <- reviewResult{value: value, err: err}
			}(submission)
		}
		close(start)
		var final map[string]any
		successes := 0
		for index := 0; index < 2; index++ {
			item := <-results
			if item.err == nil {
				successes++
				final = item.value
			}
		}
		if successes != 1 {
			t.Fatalf("并发审查提交应只有一次成功，实际成功 %d 次", successes)
		}
		if resultStatus(final) != "PASS" {
			t.Fatalf("审查后应为 PASS：%v", final)
		}
		model, _ := final["model"].(map[string]any)
		if contracts.String(model, "name") != "gate-fixture" {
			t.Fatalf("结果未保存审查模型信息：%v", final["model"])
		}
		for _, name := range []string{
			"input.json", "result.json", "card.md", "trace.jsonl", "evidence/diff.patch",
			"evidence/replay/base.zip", "evidence/replay/diff.patch", "evidence/replay/input.json",
			"evidence/replay/registry.yml", "evidence/replay/manifest.json",
			"evidence/replay/checksums.json", "evidence/replay/change/src/price.py",
		} {
			if _, err := os.Stat(filepath.Join(fixture.repo, "runs", contracts.String(final, "run_id"), name)); err != nil {
				t.Fatalf("缺少运行文件 %s", name)
			}
		}
		replayDir := filepath.Join(fixture.repo, "runs", contracts.String(final, "run_id"), "evidence", "replay")
		testutil.Write(t, fixture.repo, "src/price.py", "this is no longer the admitted change\n")
		restored := filepath.Join(t.TempDir(), "restored")
		if err := MaterializeReplay(replayDir, restored); err != nil {
			t.Fatalf("无法从回放包重建：%v", err)
		}
		body, err := os.ReadFile(filepath.Join(restored, "src", "price.py"))
		if err != nil || !strings.Contains(string(body), "round(") {
			t.Fatalf("重建内容不是准入快照：%s %v", body, err)
		}
	})

	t.Run("registry commands run in an isolated copy", func(t *testing.T) {
		command := ""
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			command = item.command("write", "generated.txt", "x")
			item.registry(command, item.command("unittest"), nil)
		})
		fixture.goodChange()
		testutil.Write(t, fixture.repo, "notes.txt", "keep me\n")
		beforePrice, _ := os.ReadFile(filepath.Join(fixture.repo, "src", "price.py"))
		final := fixture.submit(fixture.admission(""), cleanReview(nil))
		if resultStatus(final) != "PASS" {
			t.Fatalf("隔离副本中的命令应正常完成：%v", final)
		}
		afterPrice, _ := os.ReadFile(filepath.Join(fixture.repo, "src", "price.py"))
		notes, notesErr := os.ReadFile(filepath.Join(fixture.repo, "notes.txt"))
		if string(afterPrice) != string(beforePrice) || notesErr != nil || string(notes) != "keep me\n" {
			t.Fatal("注册表命令修改了业务仓")
		}
		if _, err := os.Stat(filepath.Join(fixture.repo, "generated.txt")); !os.IsNotExist(err) {
			t.Fatal("注册表命令在业务仓写出了文件")
		}
	})

	t.Run("dependency preparation must succeed", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			item.registry("", item.command("unittest"), map[string]any{
				"commands": map[string]any{
					"lint": item.command("lint"), "test": item.command("unittest"),
					"prepare": item.command("write-fail", "prepared.txt", "x"),
				},
			})
		})
		fixture.goodChange()
		result := fixture.admission("")
		if resultStatus(result) != "NOT_RUN" || gateStatus(result, "lint") != "NOT_RUN" ||
			gateStatus(result, "unit-test") != "NOT_RUN" {
			t.Fatalf("依赖准备失败时脚本 Gate 应 NOT_RUN：%v", result)
		}
		if _, err := os.Stat(filepath.Join(fixture.repo, "prepared.txt")); !os.IsNotExist(err) {
			t.Fatal("依赖准备命令修改了业务仓")
		}
	})

	t.Run("credential diff is rejected before evidence is saved", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "src/price.py",
			"api_key = \"gate-secret-value\"\n")
		result := fixture.admission("")
		if resultStatus(result) != "NOT_RUN" {
			t.Fatalf("包含凭据的 diff 应拒绝准入：%v", result)
		}
		diff := filepath.Join(fixture.repo, "runs", contracts.String(result, "run_id"),
			"evidence", "diff.patch")
		if _, err := os.Stat(diff); !os.IsNotExist(err) {
			t.Fatal("凭据 diff 不应落盘")
		}
	})

	t.Run("semantic high blocks", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		first := fixture.admission("")
		final := fixture.submit(first, map[string]any{
			"summary": "x", "findings": []any{reviewFinding(nil)},
		})
		if resultStatus(final) != "BLOCKED" {
			t.Fatalf("应为 BLOCKED：%v", final)
		}
		item := contracts.Objects(final["findings"])[0]
		if contracts.String(item, "file") == "" || contracts.IntValue(item["line"]) == 0 ||
			contracts.String(item, "before") == "" || contracts.String(item, "after") == "" {
			t.Fatalf("finding 缺少证据：%v", item)
		}
		if len(contracts.Objects(final["harness_calls"])) != 1 {
			t.Fatalf("最终结果缺少 Harness 调用：%v", final["harness_calls"])
		}
	})

	t.Run("code review requires expert reviewer", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		review := cleanReview(nil)
		delete(review, "harness_calls")
		final, err := SubmitReview(contracts.String(first, "run_id"), review, fixture.repo)
		if err != nil {
			t.Fatal(err)
		}
		if resultStatus(final) != "PARTIAL" ||
			!strings.Contains(contracts.String(final, "reason"), "expert-reviewer") {
			t.Fatalf("代码审查缺少 expert-reviewer 应为 PARTIAL：%v", final)
		}
	})

	t.Run("tool not started and timeout", func(t *testing.T) {
		lints := []string{"no_such_tool_xyz check", ""}
		for _, lint := range lints {
			fixture := newGateFixtureWith(t, func(item *gateFixture) {
				if lint == "" {
					lint = item.command("-m", "no_such_module_xyz", "check")
				}
				item.registry(lint, item.command("unittest"), nil)
			})
			fixture.goodChange()
			first := fixture.admission("")
			final := fixture.submit(first, cleanReview(nil))
			if resultStatus(final) != "NOT_RUN" || gateStatus(final, "lint") != "NOT_RUN" {
				t.Fatalf("工具未启动应为 NOT_RUN：%v", final)
			}
		}
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			item.registry(item.command("sleep", "30"),
				item.command("unittest"),
				map[string]any{"timeouts": map[string]any{"gate_seconds": 1, "run_seconds": 60}})
		})
		fixture.goodChange()
		first := fixture.admission("")
		if resultStatus(first) != "NOT_RUN" {
			t.Fatalf("超时应为 NOT_RUN：%v", first)
		}
		lintStatus := ""
		for _, item := range contracts.Objects(first["gates"]) {
			if contracts.String(item, "id") == "lint" {
				lintStatus = contracts.String(item, "reason")
			}
		}
		if !strings.Contains(lintStatus, "超时") {
			t.Fatalf("超时原因缺失：%v", first["gates"])
		}
	})

	t.Run("changed lint finding blocks", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "src/price.py",
			"def discount(amount, percent):\n    return amount * percent / 100  # TODO\n")
		final := fixture.submit(fixture.admission(""), cleanReview(nil))
		if resultStatus(final) != "BLOCKED" || gateStatus(final, "lint") != "BLOCKED" {
			t.Fatalf("改动行 lint 失败应阻断：%v", final)
		}
		item := contracts.Objects(final["findings"])[0]
		if contracts.String(item, "file") != "src/price.py" || contracts.IntValue(item["line"]) != 2 {
			t.Fatalf("lint finding 位置不正确：%v", item)
		}
		quality, _ := contracts.Object(final["review_quality"])
		if len(contracts.StringSlice(quality["missed_existing_high"])) == 0 {
			t.Fatalf("模型遗漏已有 HIGH 应记入质量结果：%v", final["review_quality"])
		}
	})

	t.Run("broken candidate registry blocks", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		for _, body := range []string{"gates: [", "gates: []", "gates:\n  - id: unknown\n"} {
			testutil.Write(t, fixture.repo, "gates/registry.yml", body)
			result := fixture.admission("")
			if resultStatus(result) != "BLOCKED" || gateStatus(result, "registry") != "BLOCKED" {
				t.Fatalf("候选注册表损坏应在执行前阻断：%v", result)
			}
		}
	})

	t.Run("existing problem is historical", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Git(t, fixture.repo, "checkout", "-q", "main")
		testutil.Write(t, fixture.repo, "src/old.py", "x = 1  # TODO\n")
		fixture.commit("old problem")
		testutil.Git(t, fixture.repo, "checkout", "-q", "feature")
		testutil.Git(t, fixture.repo, "merge", "-q", "main")
		fixture.goodChange()
		final := fixture.submit(fixture.admission(""), cleanReview(nil))
		if resultStatus(final) != "PASS" {
			t.Fatalf("历史问题不应阻断：%v", final)
		}
		for _, item := range contracts.Objects(final["findings"]) {
			if contracts.String(item, "scope") != "historical" {
				t.Fatalf("历史问题标记错误：%v", item)
			}
		}
	})

	t.Run("rerun compares high", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		first := fixture.submit(fixture.admission(""), map[string]any{
			"summary": "x", "findings": []any{reviewFinding(nil)},
		})
		second := fixture.admission(contracts.String(first, "run_id"))
		compare := second["compare"].(map[string]any)
		if strings.Join(contracts.StringSlice(compare["remaining_high"]), ",") != "review-1" {
			t.Fatalf("仍存在的 HIGH 不正确：%v", compare)
		}
		missing := fixture.submit(second, cleanReview(nil))
		if resultStatus(missing) != "PARTIAL" {
			t.Fatalf("未交代上次 HIGH 应 PARTIAL：%v", missing)
		}
		still := fixture.submit(second, map[string]any{
			"summary": "x",
			"findings": []any{reviewFinding(map[string]any{
				"summary": "另一种说法", "root_cause": "另一种说法", "prev_id": "review-1",
			})},
			"previous": []any{map[string]any{"id": "review-1", "status": "remaining", "evidence": "未改"}},
		})
		compare = still["compare"].(map[string]any)
		if len(contracts.StringSlice(compare["remaining_high"])) != 1 || len(contracts.StringSlice(compare["new_high"])) != 0 {
			t.Fatalf("仍存在比较不正确：%v", compare)
		}
		fixture.goodChange()
		third := fixture.submit(fixture.admission(contracts.String(still, "run_id")),
			cleanReview(map[string]any{
				"previous": []any{map[string]any{"id": "review-1", "status": "closed", "evidence": "已除以 100"}},
			}))
		if resultStatus(third) != "PASS" ||
			strings.Join(contracts.StringSlice(third["compare"].(map[string]any)["closed_high"]), ",") != "review-1" {
			t.Fatalf("复跑关闭比较不正确：%v", third)
		}
	})

	t.Run("release needs signoff", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		fixture.submit(fixture.admission(""), cleanReview(nil))
		if resultStatus(fixture.release("")) != "NEEDS_HUMAN" || resultStatus(fixture.release("  ")) != "NEEDS_HUMAN" {
			t.Fatal("未签字应为 NEEDS_HUMAN")
		}
		if resultStatus(fixture.release("张三")) != "PASS" {
			t.Fatal("签字后应为 PASS")
		}
	})

	t.Run("release requires harness quality", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		fixture.submit(fixture.admission(""), cleanReview(nil))
		missing, err := Release(fixture.repo, "张三")
		if err != nil {
			t.Fatal(err)
		}
		if resultStatus(missing) != "PARTIAL" || checkStatus(missing, "R5") != "PARTIAL" ||
			contracts.String(missing, "human_action") != "run_harness_quality" {
			t.Fatalf("缺少 harness-quality 应为 PARTIAL：%v", missing)
		}
		if resultStatus(fixture.release("张三")) != "PASS" {
			t.Fatal("提交 harness-quality 后应通过")
		}
	})

	t.Run("release rejects admission with missing evidence", func(t *testing.T) {
		for _, name := range []string{"evidence/diff.patch", "result.json"} {
			t.Run(name, func(t *testing.T) {
				fixture := newGateFixture(t)
				fixture.goodChange()
				admission := fixture.submit(fixture.admission(""), cleanReview(nil))
				target := filepath.Join(fixture.repo, "runs",
					contracts.String(admission, "run_id"), filepath.FromSlash(name))
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
				result := fixture.release("张三")
				if resultStatus(result) != "NOT_RUN" || checkStatus(result, "R1") != "NOT_RUN" {
					t.Fatalf("准入证据缺失时准出应记 NOT_RUN：%v", result)
				}
			})
		}
	})
}

func TestGateRules(t *testing.T) {
	t.Run("release requires matching admission", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		if resultStatus(fixture.release("张三")) != "BLOCKED" {
			t.Fatal("无准入应阻断")
		}
		fixture.submit(fixture.admission(""), cleanReview(nil))
		fixture.commit("只提交，内容不变")
		if resultStatus(fixture.release("张三")) != "PASS" {
			t.Fatal("只提交不改内容不应使准入失效")
		}
		testutil.Write(t, fixture.repo, "src/price.py", "def discount(amount, percent):\n    return 0\n")
		if resultStatus(fixture.release("张三")) != "BLOCKED" {
			t.Fatal("内容变化后应阻断")
		}
	})

	t.Run("unit test failure blocks", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "src/price.py", "def discount(amount, percent):\n    return 1\n")
		final := fixture.submit(fixture.admission(""), cleanReview(nil))
		if resultStatus(final) != "BLOCKED" || gateStatus(final, "unit-test") != "BLOCKED" {
			t.Fatalf("单测失败应阻断：%v", final)
		}
		if contracts.String(contracts.Objects(final["findings"])[0], "file") != "tests/test_price.py" {
			t.Fatalf("单测 finding 位置不对：%v", final["findings"])
		}
	})

	t.Run("release command is isolated", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			command := item.command("write", "release-generated.txt", "x")
			item.registry(command, command, nil)
		})
		fixture.goodChange()
		fixture.submit(fixture.admission(""), cleanReview(nil))
		result := fixture.release("张三")
		if checkStatus(result, "R2") != "PASS" {
			t.Fatalf("准出命令应在隔离副本中运行：%v", result)
		}
		if _, err := os.Stat(filepath.Join(fixture.repo, "release-generated.txt")); !os.IsNotExist(err) {
			t.Fatal("准出命令修改了业务仓")
		}
	})

	t.Run("committed dirty and untracked are covered", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		fixture.commit("committed")
		testutil.Write(t, fixture.repo, "lint.py", lintScript+"# dirty\n")
		testutil.Write(t, fixture.repo, "src/新文件.py", "y = 1\n")
		result := fixture.admission("")
		scope := result["scope"].(map[string]any)
		if strings.Join(contracts.StringSlice(scope["files"]), ",") != "lint.py,src/price.py,src/新文件.py" {
			t.Fatalf("增量文件不正确：%v", scope["files"])
		}
		committed := scope["committed"].(map[string]any)
		uncommitted := scope["uncommitted"].(map[string]any)
		if contracts.IntValue(committed["files"]) != 1 || contracts.IntValue(uncommitted["files"]) != 2 {
			t.Fatalf("统计不正确：%v %v", committed, uncommitted)
		}
		patch, _ := os.ReadFile(filepath.Join(fixture.repo, "runs", contracts.String(result, "run_id"), "evidence", "diff.patch"))
		for _, needle := range []string{"round(", "# dirty", "+y = 1"} {
			if !strings.Contains(string(patch), needle) {
				t.Fatalf("diff 缺少 %s", needle)
			}
		}
	})

	t.Run("behind is warning only", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		fixture.commit("feature")
		testutil.Git(t, fixture.repo, "checkout", "-q", "main")
		testutil.Write(t, fixture.repo, "other.txt", "x\n")
		fixture.commit("main moves")
		testutil.Git(t, fixture.repo, "checkout", "-q", "feature")
		final := fixture.submit(fixture.admission(""), cleanReview(nil))
		scope := final["scope"].(map[string]any)
		if resultStatus(final) != "PASS" || contracts.IntValue(scope["behind"]) != 1 {
			t.Fatalf("落后应只警告：%v", final)
		}
		if !strings.Contains(strings.Join(contracts.StringSlice(final["warnings"]), " "), "落后") {
			t.Fatalf("缺少落后警告：%v", final["warnings"])
		}
	})

	t.Run("no merge base", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Git(t, fixture.repo, "checkout", "-q", "--orphan", "lonely")
		fixture.commit("orphan")
		if resultStatus(fixture.admission("")) != "NOT_RUN" {
			t.Fatal("无 merge-base 应为 NOT_RUN")
		}
	})

	t.Run("docs only needs review", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "README.md", "hi\n")
		first := fixture.admission("")
		for _, name := range []string{"lint", "unit-test", "review"} {
			want := map[string]string{"lint": "SKIPPED", "unit-test": "SKIPPED", "review": "PARTIAL"}[name]
			if gateStatus(first, name) != want {
				t.Fatalf("%s 状态不正确：%v", name, first["gates"])
			}
		}
		final, err := SubmitReview(contracts.String(first, "run_id"), map[string]any{
			"summary": "审查了文档", "findings": []any{},
		}, fixture.repo)
		if err != nil {
			t.Fatal(err)
		}
		if resultStatus(final) != "PASS" {
			t.Fatal("文档审查后应通过")
		}
	})

	t.Run("docs only cannot skip missing review", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Git(t, fixture.repo, "checkout", "-q", "main")
		fixture.registry(fixture.command("lint"), fixture.command("unittest"), map[string]any{
			"gates": []any{
				map[string]any{"id": "scope", "modes": []any{"admission"}, "runner": "script", "required": true},
				map[string]any{"id": "lint", "modes": []any{"admission"}, "runner": "script", "required": true},
				map[string]any{"id": "unit-test", "modes": []any{"admission", "release"}, "runner": "script", "required": true},
			},
		})
		fixture.commit("remove review gate")
		testutil.Git(t, fixture.repo, "checkout", "-q", "feature")
		testutil.Git(t, fixture.repo, "merge", "-q", "main")
		testutil.Write(t, fixture.repo, "README.md", "hi\n")
		first := fixture.admission("")
		if resultStatus(first) != "PARTIAL" || gateStatus(first, "review") != "" {
			t.Fatalf("缺少 review 时文档变更应保持 PARTIAL：%v", first)
		}
		if !strings.Contains(contracts.String(first, "reason"), "review") {
			t.Fatalf("PARTIAL 原因应指出缺少 review：%v", first)
		}
	})

	t.Run("invalid review stays partial", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		changes := []map[string]any{
			{"after": ""}, {"before": "编造的代码"}, {"file": "lint.py"}, {"line": 999},
			{"severity": "FATAL"}, {"file": "../x.py"},
			{"after": "return amount * percent"},
			{"before": "def discount(amount, percent):"},
			{"line": 1},
		}
		for _, change := range changes {
			first := fixture.admission("")
			final := fixture.submit(first, map[string]any{
				"summary": "x", "findings": []any{reviewFinding(change)},
			})
			if resultStatus(final) != "PARTIAL" {
				t.Fatalf("无效审查应为 PARTIAL %v：%v", change, final)
			}
		}
	})

	t.Run("before must belong to the finding file hunk", func(t *testing.T) {
		repo := t.TempDir()
		testutil.Write(t, repo, "src/price.py", "return new_value\n")
		scope := map[string]any{
			"files":         []string{"src/price.py"},
			"changed_lines": map[string]any{"src/price.py": []any{[]int{1, 1}}},
		}
		patch := `diff --git a/src/price.py b/src/price.py
--- a/src/price.py
+++ b/src/price.py
@@ -0,0 +1 @@
+return new_value
diff --git a/src/other.py b/src/other.py
--- a/src/other.py
+++ b/src/other.py
@@ -1 +0,0 @@
-return amount * percent
`
		bad, _, _ := reviewCheck(repo, reviewFinding(map[string]any{"line": 1}), scope, patch)
		if len(bad) == 0 {
			t.Fatal("其他文件 hunk 中的删除行不能证明本文件的 before")
		}
	})

	t.Run("changed line cannot be historical", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		final := fixture.submit(fixture.admission(""), map[string]any{
			"summary": "x", "findings": []any{reviewFinding(map[string]any{"scope": "historical"})},
		})
		if resultStatus(final) != "BLOCKED" {
			t.Fatalf("改动行应改为 incremental 并阻断：%v", final)
		}
	})

	t.Run("stale and repeated review are rejected", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		fixture.badChange()
		stale := cleanReview(nil)
		prepareGatePrimaryHarness(t, fixture.repo, contracts.String(first, "run_id"), stale)
		if _, err := SubmitReview(contracts.String(first, "run_id"), stale, fixture.repo); err == nil {
			t.Fatal("代码变化后旧证据应被拒绝")
		}
		fixture.goodChange()
		valid := cleanReview(nil)
		prepareGatePrimaryHarness(t, fixture.repo, contracts.String(first, "run_id"), valid)
		if _, err := SubmitReview(contracts.String(first, "run_id"), valid, fixture.repo); err != nil {
			t.Fatal(err)
		}
		repeated := cleanReview(nil)
		prepareGatePrimaryHarness(t, fixture.repo, contracts.String(first, "run_id"), repeated)
		if _, err := SubmitReview(contracts.String(first, "run_id"), repeated, fixture.repo); err == nil {
			t.Fatal("重复提交应被拒绝")
		}
	})

	t.Run("same root cause is merged", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "src/price.py",
			"def discount(amount, percent):\n    return amount * percent / 100  # TODO\n")
		first := fixture.admission("")
		tool := contracts.Objects(first["findings"])[0]
		final := fixture.submit(first, map[string]any{
			"summary": "x",
			"findings": []any{reviewFinding(map[string]any{
				"before": "# TODO", "root_cause": tool["root_cause"],
			})},
		})
		sources := contracts.StringSlice(contracts.Objects(final["findings"])[0]["sources"])
		if strings.Join(sources, ",") != "lint,review" {
			t.Fatalf("finding 未合并：%v", final["findings"])
		}
		quality, _ := contracts.Object(final["review_quality"])
		if len(contracts.StringSlice(quality["missed_existing_high"])) != 0 {
			t.Fatalf("模型已指出同一位置的 HIGH，不应记作遗漏：%v", quality)
		}
	})

	t.Run("diff header-like content", func(t *testing.T) {
		patch := "+++ b/a.sql\n@@ -1 +1,2 @@\n--- old\n+++ b/fake\n+x\n@@ -9,0 +11 @@\n+y\n"
		got := ParseChangedLines(patch)
		if fmt.Sprint(got) != "map[a.sql:[[1 2] [11 11]]]" {
			t.Fatalf("diff 解析不正确：%v", got)
		}
	})

	t.Run("feedback", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		result := fixture.admission("")
		path, err := agentruntime.SaveFeedback(
			fixture.repo, contracts.String(result, "run_id"), "不准", "应阻断",
			"model_conclusion_wrong", map[string]any{
				"expected_status": "BLOCKED",
				"expected_findings": []map[string]any{
					{"severity": "HIGH", "file": "src/price.py", "contains": []string{"百分比"}},
				},
			})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := contracts.ReadObject(path)
		items := contracts.Objects(data["items"])
		runtime, _ := contracts.Object(items[0]["runtime"])
		model, _ := contracts.Object(items[0]["original_model"])
		if contracts.String(items[0], "expected") != "应阻断" ||
			contracts.String(items[0], "reason") != "model_conclusion_wrong" ||
			contracts.String(items[0], "trace_sha256") == "" ||
			len(runtime) == 0 || contracts.String(model, "version") == "" {
			t.Fatalf("反馈内容不正确：%v", data)
		}
		if _, err := agentruntime.SaveFeedback(
			fixture.repo, "../../x", "a", "b", "rule_error", nil); err == nil {
			t.Fatal("非法 run_id 应失败")
		}
		if _, err := agentruntime.SaveFeedback(
			fixture.repo, contracts.String(result, "run_id"), "a", "b", "unknown", nil); err == nil {
			t.Fatal("未知反馈分类应失败")
		}
		cases := filepath.Join(t.TempDir(), "cases")
		target, err := PromoteFeedback(
			fixture.repo, contracts.String(result, "run_id"), cases, "feedback-case")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{
			"case.yml", "feedback.json", "trace.jsonl", "origin.json",
			"base/src/price.py", "change/src/price.py", "change-manifest.json",
		} {
			if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(name))); err != nil {
				t.Fatalf("反馈 Case 缺少 %s：%v", name, err)
			}
		}
		report, err := BacktestWithOptions(evaluation.BacktestOptions{
			CasesDir: cases, Repeats: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.NotRun != 1 || report.Partial != 0 {
			t.Fatalf("回放包生成的 Case 应可直接运行到执行器：%+v", report)
		}
	})
}

func TestAdvisorGateTriggersAndPreservesVerdict(t *testing.T) {
	t.Run("money change requests without blocking an unadvised pass", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		final := fixture.submit(first, cleanReview(nil))
		if resultStatus(final) != "PASS" {
			t.Fatalf("待补充 Advisor 不应改变原门禁状态：%v", final)
		}
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "pending" ||
			!strings.Contains(strings.Join(contracts.StringSlice(advisor["triggers"]), ","), "money") {
			t.Fatalf("金额变更应命中 Advisor 并保留待补充状态：%v", advisor)
		}
	})

	t.Run("successful second opinion records duration and artifact", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		review := recordAdvisorReview(t, fixture, first, advisorReview(t, "money", "ok", "", 1250))
		final := fixture.submit(first, review)
		if resultStatus(final) != "PASS" {
			t.Fatalf("Advisor 不应自动改判：%v", final)
		}
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "completed" ||
			contracts.IntValue(advisor["duration_ms"]) != 1250 ||
			contracts.String(advisor, "influence") != "recorded_only_does_not_change_verdict" {
			t.Fatalf("Advisor 成功调用信息不完整：%v", advisor)
		}
		if len(contracts.Objects(final["harness_calls"])) != 2 {
			t.Fatalf("最终结果应同时保留主审查与 Advisor 调用：%v", final["harness_calls"])
		}
	})

	t.Run("timeout remains visible and does not upgrade or block", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		first := fixture.admission("")
		review := recordAdvisorReview(t, fixture, first, advisorReview(
			t, "money", "timeout", "第二意见超时", 5000,
		))
		final := fixture.submit(first, review)
		if resultStatus(final) != "PASS" {
			t.Fatalf("Advisor 超时不能改变原门禁状态：%v", final)
		}
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "timeout" {
			t.Fatalf("Advisor 超时未保留：%v", advisor)
		}
	})

	t.Run("ordinary documentation change does not request advisor", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "docs/usage.md", "This guide explains local usage.\n")
		first := fixture.admission("")
		final := fixture.submit(first, cleanReview(nil))
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "not_triggered" {
			t.Fatalf("普通文档变更不应触发 Advisor：%v", advisor)
		}
	})

	t.Run("explicit user request enables second opinion without risk keywords", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Write(t, fixture.repo, "docs/usage.md", "This guide explains local usage.\n")
		first, err := AdmissionWithAdvisor(fixture.repo, "", "", true)
		if err != nil {
			t.Fatal(err)
		}
		review := recordAdvisorReview(t, fixture, first, advisorReview(
			t, "user_requested", "ok", "", 900,
		))
		final := fixture.submit(first, review)
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "completed" ||
			!strings.Contains(strings.Join(contracts.StringSlice(advisor["triggers"]), ","), "user_requested") {
			t.Fatalf("用户显式请求应允许 Advisor：%v", final)
		}
	})
}

func TestGateCases(t *testing.T) {
	installTestHarnessSkills(t, "expert-reviewer", "harness-quality", "arch-review")
	useCaseToolPath(t)
	_, file, _, _ := runtime.Caller(0)
	source := filepath.Join(filepath.Dir(file), "..", "..", "gate-agent", "cases")
	root := filepath.Join(t.TempDir(), "cases")
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		directory := filepath.Join(root, entry.Name())
		if err := copyCaseDir(filepath.Join(source, entry.Name()), directory); err != nil {
			t.Fatal(err)
		}
		reviewPath := filepath.Join(directory, "review.json")
		review, err := contracts.ReadObject(reviewPath)
		if err == nil {
			for _, call := range contracts.Objects(review["harness_calls"]) {
				call["version"] = fixtureHarnessVersion(contracts.String(call, "name"))
			}
			if entry.Name() == "percent-semantics" {
				calls := contracts.Objects(review["harness_calls"])
				review["harness_calls"] = append(calls, map[string]any{
					"name": "arch-review", "version": fixtureHarnessVersion("arch-review"),
					"role": "advisor", "trigger": "money", "outcome": "ok",
					"duration_ms": 1200, "artifact": "金额语义第二意见未改变门禁结论。",
				})
			}
			if err := contracts.WriteJSON(reviewPath, review); err != nil {
				t.Fatal(err)
			}
		}
		if err := contracts.WriteIntegrityManifest(directory); err != nil {
			t.Fatal(err)
		}
	}
	report, err := BacktestFixture(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Total < 7 || report.Failed > 0 || report.Partial > 0 || report.NotRun > 0 {
		t.Fatalf("Case 回测失败：%+v", report)
	}
	if report.DatasetHash == "" || report.ScorerVersion == "" || len(report.Environment) == 0 {
		t.Fatalf("回测报告缺少实验契约：%+v", report)
	}
	if report.Mode != "fixture" || report.QualityEligible {
		t.Fatalf("固定结论不能算真实 Agent 质量回测：%+v", report)
	}
	if report.Advisor == nil || report.Advisor.ObservedRuns < 1 ||
		report.Advisor.PendingRuns < 1 || report.Advisor.CompletedRuns != 0 {
		t.Fatalf("离线自报 Advisor 不能冒充平台完成：%+v", report.Advisor)
	}
}
