package diagnose

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/diagnose-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
	"tayamaagent.local/platform/harness"
	agentruntime "tayamaagent.local/platform/runtime"
)

const buggy = "def discount(amount, percent):\n    return amount * percent\n"

const failingTest = `import sys, unittest
sys.path.insert(0, "src")
from price import discount
class T(unittest.TestCase):
    def test_percent(self):
        self.assertEqual(discount(100, 15), 15)
`

const fixPatch = `diff --git a/src/price.py b/src/price.py
--- a/src/price.py
+++ b/src/price.py
@@ -1,2 +1,2 @@
 def discount(amount, percent):
-    return amount * percent
+    return amount * percent / 100
`

func setupRepo(t *testing.T) (string, string) {
	t.Helper()
	installTestHarnessSkills(t, "diagnosing-bugs", "performance-toolkit", "research")
	repo := filepath.Join(t.TempDir(), "业务 仓")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.Write(t, repo, "src/price.py", buggy)
	testutil.Write(t, repo, "tests/test_price.py", failingTest)
	testutil.InitRepo(t, repo)
	patch := testutil.Write(t, t.TempDir(), "fix.diff", fixPatch)
	return repo, patch
}

func startRun(t *testing.T, repo string, command, previous string, logs []string, timeout float64) map[string]any {
	t.Helper()
	if command == "" && len(logs) == 0 {
		command = testCommand(t)
	}
	result, err := StartWithConfirmation("折扣不对", command, logs, repo, previous, timeout, true)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func testCommand(t *testing.T) string {
	return testutil.Python(t) + " -m unittest discover -s tests"
}

func installTestHarnessSkills(t *testing.T, names ...string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("TAYAMA_SKILL_HOME", root)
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

func testHarnessVersion(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(os.Getenv("TAYAMA_SKILL_HOME"), "skills", name, "SKILL.md")
	digest, err := contracts.FileSHA256(path)
	if err != nil {
		t.Fatalf("read test Harness Skill %s: %v", name, err)
	}
	return "sha256:" + digest
}

func analysis(t *testing.T, run map[string]any, confidence string) map[string]any {
	t.Helper()
	evidence := []any{}
	failure, location := "", ""
	for _, ref := range contracts.StringSlice(run["evidence_refs"]) {
		switch evidenceRefClass(ref) {
		case "failure":
			if failure == "" {
				failure = ref
			}
		case "location":
			if location == "" {
				location = ref
			}
		}
	}
	if failure != "" {
		evidence = append(evidence, failure)
	}
	if location != "" {
		evidence = append(evidence, location)
	}
	candidates := []any{}
	for _, item := range contracts.Objects(run["candidates"]) {
		candidates = append(candidates, map[string]any{
			"id": contracts.String(item, "id"), "verdict": "confirmed", "reason": "与日志一致",
		})
	}
	calls := []any{}
	for _, name := range contracts.StringSlice(object(run["harness"])["required"]) {
		calls = append(calls, map[string]any{
			"name":     name,
			"version":  testHarnessVersion(t, name),
			"artifact": "按 " + name + " 完成分析，复现信号与结论均已核对。",
		})
	}
	return map[string]any{
		"model": map[string]any{
			"provider": "test", "name": "fixture-model", "version": "1",
			"parameters": map[string]any{"mode": "confirm"},
		},
		"root_cause": map[string]any{
			"summary": "百分比未换算", "confidence": confidence,
			"evidence_refs": evidence,
		},
		"candidates":    candidates,
		"suggestion":    map[string]any{"summary": "除以 100", "verify_command": testCommandFor(run)},
		"harness_calls": calls,
	}
}

func testCommandFor(run map[string]any) string {
	loop, _ := run["feedback_loop"].(map[string]any)
	if command := contracts.String(loop, "command"); command != "" {
		return command
	}
	return ""
}

func status(result map[string]any) string {
	return contracts.String(result, "status")
}

func readTrace(t *testing.T, repo string, run map[string]any) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, "runs", contracts.String(run, "run_id"), "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	result := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatal(err)
		}
		result = append(result, item)
	}
	return result
}

func TestDiagnoseAcceptance(t *testing.T) {
	t.Run("reproducible failure", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		loop, _ := run["feedback_loop"].(map[string]any)
		if !contracts.Bool(loop, "reproduced") {
			t.Fatal("失败命令应被复现")
		}
		found := false
		for _, item := range contracts.Objects(run["candidates"]) {
			if contracts.String(item, "rule") == "assertion-failed" {
				found = true
			}
		}
		if !found {
			t.Fatalf("缺少 assertion-failed：%v", run["candidates"])
		}
		for _, ref := range contracts.StringSlice(run["evidence_refs"]) {
			if _, err := os.Stat(filepath.Join(repo, "runs", contracts.String(run, "run_id"), ref)); err != nil {
				t.Fatalf("证据不存在 %s", ref)
			}
		}
		type submitResult struct {
			value map[string]any
			err   error
		}
		start := make(chan struct{})
		results := make(chan submitResult, 2)
		inputs := []map[string]any{
			analysis(t, run, "confirmed"),
			analysis(t, run, "confirmed"),
		}
		for _, input := range inputs {
			prepareDiagnosisPrimaryHarness(
				t, repo, contracts.String(run, "run_id"), input,
			)
		}
		for _, input := range inputs {
			input := input
			go func() {
				<-start
				value, err := Submit(contracts.String(run, "run_id"), input, "", repo)
				results <- submitResult{value: value, err: err}
			}()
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
			t.Fatalf("并发提交应只有一次成功，实际成功 %d 次", successes)
		}
		if status(final) != "PASS" {
			t.Fatalf("应为 PASS：%v", final)
		}
		model, _ := final["model"].(map[string]any)
		if contracts.String(model, "name") != "fixture-model" {
			t.Fatalf("结果未保存模型信息：%v", final["model"])
		}
	})

	t.Run("missing input", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run, err := Start("折扣不对", "", nil, repo, "", 300)
		if err != nil {
			t.Fatal(err)
		}
		if status(run) != "NOT_RUN" {
			t.Fatalf("无命令和日志应为 NOT_RUN：%v", run)
		}
		missing := startRun(t, repo, "", "", []string{"missing.log"}, 300)
		if status(missing) != "NOT_RUN" {
			t.Fatalf("日志失败应为 NOT_RUN：%v", missing)
		}
	})

	t.Run("not reproduced stays unverified", func(t *testing.T) {
		repo, _ := setupRepo(t)
		command := testutil.Python(t) + ` -c "print(1)"`
		run := startRun(t, repo, command, "", nil, 300)
		final, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), "")
		if err != nil {
			t.Fatal(err)
		}
		cause := final["root_cause"].(map[string]any)
		if status(final) != "PARTIAL" || contracts.String(cause, "confidence") != "unverified" {
			t.Fatalf("未复现应保持 unverified：%v", final)
		}
	})

	t.Run("patch confirmation and rerun", func(t *testing.T) {
		repo, patch := setupRepo(t)
		command := testCommand(t)
		run := startRun(t, repo, command, "", nil, 300)
		final, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), patch)
		if err != nil {
			t.Fatal(err)
		}
		if status(final) != "NEEDS_HUMAN" || contracts.String(final, "human_action") != "confirm_patch" {
			t.Fatalf("补丁应等待确认：%v", final)
		}
		body, _ := os.ReadFile(filepath.Join(repo, "src", "price.py"))
		if string(body) != buggy {
			t.Fatal("确认前工作区发生了变化")
		}
		type resolveResult struct {
			value map[string]any
			err   error
		}
		start := make(chan struct{})
		results := make(chan resolveResult, 2)
		for index := 0; index < 2; index++ {
			go func() {
				<-start
				value, err := ResolvePatch(contracts.String(run, "run_id"), "apply", repo)
				results <- resolveResult{value: value, err: err}
			}()
		}
		close(start)
		var applied map[string]any
		successes := 0
		for index := 0; index < 2; index++ {
			item := <-results
			if item.err == nil {
				successes++
				applied = item.value
			}
		}
		if successes != 1 {
			t.Fatalf("并发确认补丁应只有一次成功，实际成功 %d 次", successes)
		}
		if status(applied) != "PASS" {
			t.Fatalf("补丁应用后应自动复验为 PASS：%v", applied)
		}
		body, _ = os.ReadFile(filepath.Join(repo, "src", "price.py"))
		if !strings.Contains(string(body), "/ 100") {
			t.Fatal("补丁未写入")
		}
		verification := object(applied["verification"])
		if contracts.String(verification, "status") != "passed" ||
			contracts.String(verification, "command") != command {
			t.Fatalf("缺少原命令自动复验结果：%v", applied)
		}
		if !strings.Contains(strings.Join(contracts.StringSlice(applied["evidence_refs"]), ","), "evidence/rerun.log") {
			t.Fatalf("复验输出未登记为证据：%v", applied)
		}
		steps := readTrace(t, repo, applied)
		verified := false
		for _, step := range steps {
			if step["step"] == "verify_patch" && step["output_ref"] == "evidence/rerun.log" {
				verified = true
			}
		}
		if !verified {
			t.Fatalf("Trace 缺少补丁命令复验：%v", steps)
		}
		if _, err := ResolvePatch(contracts.String(run, "run_id"), "apply", repo); err == nil {
			t.Fatal("重复应用应失败")
		}
	})

	t.Run("patch rerun still fails", func(t *testing.T) {
		repo, _ := setupRepo(t)
		patch := testutil.Write(t, t.TempDir(), "incomplete.diff",
			strings.Replace(fixPatch, "/ 100", "/ 10", 1))
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		if _, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), patch); err != nil {
			t.Fatal(err)
		}
		result, err := ResolvePatch(contracts.String(run, "run_id"), "apply", repo)
		if err != nil {
			t.Fatal(err)
		}
		if status(result) != "PARTIAL" || contracts.String(result, "human_action") != "complete_analysis" {
			t.Fatalf("补丁应用后原命令仍失败时应返回 PARTIAL：%v", result)
		}
		verification := object(result["verification"])
		if contracts.String(verification, "status") != "failed" {
			t.Fatalf("应记录复验仍然失败：%v", result)
		}
		for _, ref := range contracts.StringSlice(result["evidence_refs"]) {
			if ref == "evidence/rerun.log" {
				return
			}
		}
		t.Fatalf("失败的复验缺少命令输出证据：%v", result)
	})

	t.Run("trace links rule and model", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		if _, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), ""); err != nil {
			t.Fatal(err)
		}
		steps := readTrace(t, repo, run)
		rule, model := false, false
		for _, step := range steps {
			if step["step"] == "rule" && step["tool"] == "assertion-failed" {
				rule = true
			}
			if step["step"] == "model_review" && step["status"] == "confirmed" {
				model = true
			}
		}
		if !rule || !model {
			t.Fatalf("trace 缺少规则或模型记录：%v", steps)
		}
		harnessCalled := false
		for _, step := range steps {
			if step["step"] == "harness_call" && step["tool"] == "diagnosing-bugs" {
				harnessCalled = true
			}
		}
		if !harnessCalled {
			t.Fatalf("trace 缺少 Harness 调用：%v", steps)
		}
	})
}

func TestDiagnoseRulesAndValidation(t *testing.T) {
	t.Run("reject patch", func(t *testing.T) {
		repo, patch := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		if _, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), patch); err != nil {
			t.Fatal(err)
		}
		final, err := ResolvePatch(contracts.String(run, "run_id"), "reject", repo)
		if err != nil {
			t.Fatal(err)
		}
		if status(final) != "NEEDS_HUMAN" || contracts.String(final, "human_action") != "rejected" {
			t.Fatalf("拒绝结果不正确：%v", final)
		}
		body, _ := os.ReadFile(filepath.Join(repo, "src", "price.py"))
		if string(body) != buggy {
			t.Fatal("拒绝补丁却改了文件")
		}
	})

	t.Run("incomplete analysis stays partial", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		good := analysis(t, run, "confirmed")
		changes := []func(map[string]any){
			func(value map[string]any) { value["candidates"] = []any{} },
			func(value map[string]any) { value["suggestion"] = nil },
			func(value map[string]any) {
				value["root_cause"].(map[string]any)["evidence_refs"] = []any{}
			},
			func(value map[string]any) {
				value["root_cause"].(map[string]any)["evidence_refs"] = []any{"evidence/nope.log"}
			},
			func(value map[string]any) {
				value["root_cause"].(map[string]any)["evidence_refs"] = []any{"../../src/price.py"}
			},
		}
		for index, change := range changes {
			encoded, err := json.Marshal(good)
			if err != nil {
				t.Fatal(err)
			}
			candidate := map[string]any{}
			if err := json.Unmarshal(encoded, &candidate); err != nil {
				t.Fatal(err)
			}
			change(candidate)
			final, err := submitDiagnosis(t, repo, run, candidate, "")
			if err != nil {
				t.Fatal(err)
			}
			if status(final) != "PARTIAL" {
				t.Fatalf("第 %d 个不完整结论应为 PARTIAL：%v", index+1, final)
			}
		}
		final, err := submitDiagnosis(t, repo, run, good, "")
		if err != nil {
			t.Fatal(err)
		}
		if status(final) != "PASS" {
			t.Fatalf("完整结论应为 PASS：%v", final)
		}
	})

	t.Run("confirmed requires signal location and reviewed candidate", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		failure, source := "", ""
		for _, ref := range contracts.StringSlice(run["evidence_refs"]) {
			switch evidenceRefClass(ref) {
			case "failure":
				failure = ref
			case "location":
				source = ref
			}
		}
		if failure == "" || source == "" {
			t.Fatalf("测试现场缺少失败或源码证据：%v", run["evidence_refs"])
		}
		changes := []map[string]any{
			{"evidence_refs": []any{source}},
			{"evidence_refs": []any{failure}},
			{
				"evidence_refs": []any{failure, source},
				"reject_all":    true,
			},
		}
		for index, change := range changes {
			data := analysis(t, run, "confirmed")
			root := data["root_cause"].(map[string]any)
			root["evidence_refs"] = change["evidence_refs"]
			if contracts.Bool(change, "reject_all") {
				for _, item := range contracts.Objects(data["candidates"]) {
					item["verdict"] = "rejected"
				}
			}
			final, err := submitDiagnosis(t, repo, run, data, "")
			if err != nil {
				t.Fatal(err)
			}
			cause := final["root_cause"].(map[string]any)
			if status(final) != "PARTIAL" || contracts.String(cause, "confidence") != "unverified" {
				t.Fatalf("第 %d 个弱证据结论应降为 unverified：%v", index+1, final)
			}
		}
	})

	t.Run("invalid patch", func(t *testing.T) {
		repo, patch := setupRepo(t)
		body, _ := os.ReadFile(patch)
		if err := os.WriteFile(patch, []byte(strings.Replace(string(body), "amount * percent\n", "other\n", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		final, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), patch)
		if err != nil {
			t.Fatal(err)
		}
		if status(final) != "PARTIAL" {
			t.Fatalf("无法应用的补丁应为 PARTIAL：%v", final)
		}
	})

	t.Run("log only cannot confirm without source or config", func(t *testing.T) {
		repo, _ := setupRepo(t)
		testutil.Write(t, repo, "app.log", "start\nFileNotFoundError: config.yml\n")
		run := startRun(t, repo, "", "", []string{"app.log"}, 300)
		candidates := contracts.Objects(run["candidates"])
		if len(candidates) != 1 || contracts.String(candidates[0], "rule") != "file-not-found" {
			t.Fatalf("日志规则不正确：%v", candidates)
		}
		if contracts.String(candidates[0], "evidence_ref") != "evidence/log-1.txt#L2" {
			t.Fatalf("日志证据引用不正确：%v", candidates[0])
		}
		data := analysis(t, run, "confirmed")
		data["root_cause"].(map[string]any)["evidence_refs"] = []any{"evidence/log-1.txt"}
		data["suggestion"].(map[string]any)["verify_command"] = testCommand(t)
		final, err := submitDiagnosis(t, repo, run, data, "")
		if err != nil {
			t.Fatal(err)
		}
		cause := final["root_cause"].(map[string]any)
		if status(final) != "PARTIAL" || contracts.String(cause, "confidence") != "unverified" {
			t.Fatalf("只有日志时不能确认根因：%v", final)
		}
	})

	t.Run("long log excerpt", func(t *testing.T) {
		repo, _ := setupRepo(t)
		lines := make([]string, 5000)
		for index := range lines {
			lines[index] = fmt.Sprintf("line %d", index+1)
		}
		lines[2999] = "ValueError: boom"
		testutil.Write(t, repo, "app.log", strings.Join(lines, "\n"))
		run := startRun(t, repo, "", "", []string{"app.log"}, 300)
		body, _ := os.ReadFile(filepath.Join(repo, "runs", contracts.String(run, "run_id"), "evidence", "log-1.txt"))
		if len(strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")) != 162 {
			t.Fatalf("摘录行数不正确：%d", len(strings.Split(string(body), "\n"))-1)
		}
		if !strings.Contains(string(body), "3000|ValueError: boom") {
			t.Fatal("摘录未定位失败行")
		}
	})

	t.Run("missing program and timeout", func(t *testing.T) {
		repo, _ := setupRepo(t)
		missing := startRun(t, repo, "no_such_tool_xyz", "", nil, 300)
		rules := []string{}
		for _, item := range contracts.Objects(missing["candidates"]) {
			rules = append(rules, contracts.String(item, "rule"))
		}
		if len(rules) == 0 || rules[0] != "command-not-found" {
			t.Fatalf("缺少命令规则不正确：%v", rules)
		}
		timeout := startRun(t, repo,
			testutil.Python(t)+` -c "import time; time.sleep(30)"`, "", nil, 1)
		first := contracts.Objects(timeout["candidates"])[0]
		loop := timeout["feedback_loop"].(map[string]any)
		if contracts.String(first, "rule") != "timeout" || contracts.Bool(loop, "reproduced") {
			t.Fatalf("超时结果不正确：%v", timeout)
		}
		if !strings.Contains(strings.Join(contracts.StringSlice(
			object(timeout["harness"])["required"]), ","), "performance-toolkit") {
			t.Fatalf("超时应要求 performance-toolkit：%v", timeout["harness"])
		}
		data := analysis(t, timeout, "likely")
		kept := []any{}
		for _, call := range contracts.Objects(data["harness_calls"]) {
			if contracts.String(call, "name") != "performance-toolkit" {
				kept = append(kept, call)
			}
		}
		data["harness_calls"] = kept
		missing, err := submitDiagnosis(t, repo, timeout, data, "")
		if err != nil {
			t.Fatal(err)
		}
		if status(missing) != "PARTIAL" ||
			!strings.Contains(contracts.String(missing, "reason"), "performance-toolkit") {
			t.Fatalf("缺少性能 Skill 应为 PARTIAL：%v", missing)
		}
	})

	t.Run("command needs explicit confirmation", func(t *testing.T) {
		repo, _ := setupRepo(t)
		command := testutil.Python(t) + ` -c "import pathlib; pathlib.Path('created.txt').write_text('x')"`
		run, err := Start("副作用命令", command, nil, repo, "", 300)
		if err != nil {
			t.Fatal(err)
		}
		if status(run) != "NOT_RUN" || contracts.String(run, "human_action") != "confirm_command" {
			t.Fatalf("未确认命令应为 NOT_RUN：%v", run)
		}
		if _, err := os.Stat(filepath.Join(repo, "created.txt")); !os.IsNotExist(err) {
			t.Fatal("未确认命令改变了业务仓")
		}
		found := false
		for _, step := range readTrace(t, repo, run) {
			if step["step"] == "command_confirmation" && step["status"] == "NOT_RUN" {
				found = true
			}
		}
		if !found {
			t.Fatal("Trace 缺少拒绝执行记录")
		}
	})

	t.Run("log diagnosis does not execute unconfirmed command", func(t *testing.T) {
		repo, _ := setupRepo(t)
		testutil.Write(t, repo, "app.log", "ValueError: boom\n")
		command := testutil.Python(t) + ` -c "import pathlib; pathlib.Path('created.txt').write_text('x')"`
		run, err := Start("日志诊断", command, []string{"app.log"}, repo, "", 300)
		if err != nil {
			t.Fatal(err)
		}
		if status(run) != "PARTIAL" || len(contracts.Objects(run["candidates"])) == 0 {
			t.Fatalf("日志快照应继续诊断：%v", run)
		}
		if _, err := os.Stat(filepath.Join(repo, "created.txt")); !os.IsNotExist(err) {
			t.Fatal("日志诊断执行了未确认命令")
		}
	})

	t.Run("previous command must match", func(t *testing.T) {
		repo, _ := setupRepo(t)
		first := startRun(t, repo, testCommand(t), "", nil, 300)
		other := startRun(t, repo, testutil.Python(t)+` -c "print(1)"`, contracts.String(first, "run_id"), nil, 300)
		if status(other) != "PARTIAL" {
			t.Fatalf("不同命令不能证明修复：%v", other)
		}
	})

	t.Run("non git repo still works", func(t *testing.T) {
		repo := t.TempDir()
		command := testutil.Python(t) + ` -c "raise ValueError(1)"`
		run, err := StartWithConfirmation("x", command, nil, repo, "", 300, true)
		if err != nil {
			t.Fatal(err)
		}
		first := contracts.Objects(run["candidates"])[0]
		if contracts.String(first, "rule") != "code-error" {
			t.Fatalf("代码错误规则不正确：%v", first)
		}
		if !strings.Contains(strings.Join(contracts.StringSlice(run["warnings"]), " "), "diff") {
			t.Fatalf("应记录 diff 警告：%v", run["warnings"])
		}
	})
}

func TestDiagnoseCases(t *testing.T) {
	installTestHarnessSkills(t, "diagnosing-bugs", "performance-toolkit", "research")
	_, file, _, _ := runtime.Caller(0)
	source := filepath.Join(filepath.Dir(file), "..", "..", "diagnose-agent", "cases")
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
		analysisPath := filepath.Join(directory, "analysis.json")
		analysis, err := contracts.ReadObject(analysisPath)
		if err == nil {
			for _, call := range contracts.Objects(analysis["harness_calls"]) {
				call["version"] = testHarnessVersion(t, contracts.String(call, "name"))
			}
			if entry.Name() == "ruff-missing" {
				addDiagnosisAdvisor(t, analysis, "ok")
			}
			if err := contracts.WriteJSON(analysisPath, analysis); err != nil {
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

func addDiagnosisAdvisor(t *testing.T, data map[string]any, outcome string) {
	t.Helper()
	call := map[string]any{
		"name": "diagnosing-bugs", "version": testHarnessVersion(t, "diagnosing-bugs"),
		"role": "advisor", "trigger": "confidence_likely", "outcome": outcome,
		"duration_ms": 2400,
	}
	if outcome == "ok" {
		call["artifact"] = "第二意见复核了失败信号与源码证据，仍认为根因只能达到 likely。"
	} else {
		call["error"] = "根因第二意见超时"
	}
	calls := contracts.Objects(data["harness_calls"])
	data["harness_calls"] = append(calls, call)
}

func recordDiagnosisAdvisor(
	t *testing.T,
	repo string,
	run map[string]any,
	data map[string]any,
	outcome string,
) {
	t.Helper()
	record, err := agentruntime.OpenRun(repo, contracts.String(run, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	calls := contracts.Objects(data["harness_calls"])
	for index, call := range calls {
		if contracts.String(call, "role") != "advisor" {
			continue
		}
		ledger := harness.AdvisorExecutionRecord{
			PlatformGenerated: true, Role: "advisor",
			Name: contracts.String(call, "name"), Version: contracts.String(call, "version"),
			Trigger: contracts.String(call, "trigger"), Outcome: outcome,
			DurationMS: int64(contracts.IntValue(call["duration_ms"])),
			ErrorText:  contracts.String(call, "error"), Adapter: "diagnose-test-tool",
		}
		if outcome == "ok" {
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
			ledger.Cost = map[string]any{
				"amount": 0.1, "currency": "USD", "known": true,
			}
		}
		if err := harness.SavePlatformAdvisor(record, ledger); err != nil {
			t.Fatal(err)
		}
		calls[index] = ledger.Call(contracts.String(call, "artifact"))
	}
	data["harness_calls"] = calls
}

func prepareDiagnosisPrimaryHarness(
	t *testing.T,
	repo, runID string,
	data map[string]any,
) {
	t.Helper()
	calls := contracts.Objects(data["harness_calls"])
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
			DurationMS: 10, Adapter: "diagnose-test-tool",
			Artifact: contracts.String(call, "artifact"),
		}
		if entry.Version == "" {
			entry.Version = testHarnessVersion(t, name)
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
			"provider": "test", "name": "diagnose-primary-harness", "version": "1",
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
	data["harness_calls"] = recorded
}

func submitDiagnosis(
	t *testing.T,
	repo string,
	run map[string]any,
	data map[string]any,
	patch string,
) (map[string]any, error) {
	t.Helper()
	runID := contracts.String(run, "run_id")
	prepareDiagnosisPrimaryHarness(t, repo, runID, data)
	return Submit(runID, data, patch, repo)
}

func TestRootCauseAdvisorIsOptionalAndNeverUpgradesConfidence(t *testing.T) {
	t.Run("likely records pending second opinion without changing verdict", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		final, err := submitDiagnosis(t, repo, run, analysis(t, run, "likely"), "")
		if err != nil {
			t.Fatal(err)
		}
		advisor, _ := contracts.Object(final["advisor"])
		if status(final) != "PASS" ||
			contracts.String(advisor, "status") != "pending" ||
			!strings.Contains(strings.Join(contracts.StringSlice(advisor["triggers"]), ","), "confidence_likely") {
			t.Fatalf("likely 应提示第二意见且保留原结论：%v", final)
		}
	})

	t.Run("completed advisor stays recorded only", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		data := analysis(t, run, "likely")
		addDiagnosisAdvisor(t, data, "ok")
		recordDiagnosisAdvisor(t, repo, run, data, "ok")
		final, err := submitDiagnosis(t, repo, run, data, "")
		if err != nil {
			t.Fatal(err)
		}
		advisor, _ := contracts.Object(final["advisor"])
		rootCause := object(final["root_cause"])
		if contracts.String(advisor, "status") != "completed" ||
			contracts.IntValue(advisor["duration_ms"]) != 2400 ||
			contracts.String(rootCause, "confidence") != "likely" ||
			status(final) != "PASS" {
			t.Fatalf("Advisor 不能自动升级 likely 或 PASS：%v", final)
		}
	})

	t.Run("timeout records failure and preserves conclusion", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		data := analysis(t, run, "likely")
		addDiagnosisAdvisor(t, data, "timeout")
		recordDiagnosisAdvisor(t, repo, run, data, "timeout")
		final, err := submitDiagnosis(t, repo, run, data, "")
		if err != nil {
			t.Fatal(err)
		}
		advisor, _ := contracts.Object(final["advisor"])
		rootCause := object(final["root_cause"])
		if contracts.String(advisor, "status") != "timeout" ||
			contracts.String(rootCause, "confidence") != "likely" {
			t.Fatalf("Advisor 超时不能改变原结论：%v", final)
		}
	})

	t.Run("two cited conflicting evidence items trigger without likelihood", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		data := analysis(t, run, "confirmed")
		evidence := contracts.StringSlice(run["evidence_refs"])
		if len(evidence) < 2 {
			t.Fatalf("测试运行缺少两份证据：%v", evidence)
		}
		rootCause := object(data["root_cause"])
		rootCause["evidence_conflicts"] = []any{map[string]any{
			"summary":       "失败日志与源码定位给出不同结论",
			"evidence_refs": []any{evidence[0], evidence[1]},
		}}
		final, err := submitDiagnosis(t, repo, run, data, "")
		if err != nil {
			t.Fatal(err)
		}
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "pending" ||
			!strings.Contains(strings.Join(contracts.StringSlice(advisor["triggers"]), ","), "evidence_conflict") {
			t.Fatalf("存在 cited evidence conflict 时应有 Advisor 机会：%v", advisor)
		}
	})

	t.Run("confirmed without conflict does not trigger advisor", func(t *testing.T) {
		repo, _ := setupRepo(t)
		run := startRun(t, repo, testCommand(t), "", nil, 300)
		final, err := submitDiagnosis(t, repo, run, analysis(t, run, "confirmed"), "")
		if err != nil {
			t.Fatal(err)
		}
		advisor, _ := contracts.Object(final["advisor"])
		if contracts.String(advisor, "status") != "not_triggered" {
			t.Fatalf("普通 confirmed 结论不应触发 Advisor：%v", advisor)
		}
	})
}

func TestFeedbackBuildsRunnableCase(t *testing.T) {
	repo := t.TempDir()
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{
		"symptom": "折扣单测失败", "log_paths": []string{"recorded/command.log"},
	})
	if err != nil {
		t.Fatal(err)
	}
	testutil.Write(t, run.Evidence, "command.log", "AssertionError: 1500 != 15\n")
	_, err = run.Finish(map[string]any{
		"status": "PASS", "evidence_refs": []string{"evidence/command.log"},
		"warnings": []string{},
		"model": map[string]any{
			"provider": "test", "name": "old-model", "version": "1",
		},
	}, "旧运行")
	if err != nil {
		t.Fatal(err)
	}
	feedbackPath, err := agentruntime.SaveFeedback(repo, run.RunID, "没有引用测试证据", "指出折扣少除以 100",
		"model_evidence_unused", map[string]any{
			"expected_status": "PASS", "expected_rules": []string{"assertion-failed"},
		})
	if err != nil {
		t.Fatal(err)
	}
	feedback, err := contracts.ReadObject(feedbackPath)
	if err != nil {
		t.Fatal(err)
	}
	item := contracts.Objects(feedback["items"])[0]
	runtime, _ := contracts.Object(item["runtime"])
	model, _ := contracts.Object(item["original_model"])
	if contracts.String(item, "reason") != "model_evidence_unused" ||
		contracts.String(item, "trace_sha256") == "" ||
		contracts.String(model, "name") != "old-model" || len(runtime) == 0 {
		t.Fatalf("反馈没有保存 Trace、模型或运行版本：%+v", item)
	}
	cases := filepath.Join(t.TempDir(), "cases")
	target, err := PromoteFeedback(repo, run.RunID, cases, "feedback-case")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"case.yml", "feedback.json", "trace.jsonl", "origin.json", "repo/recorded/command.log",
	} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(name))); err != nil {
			t.Fatalf("生成的 Case 缺少 %s：%v", name, err)
		}
	}
	report, err := BacktestWithOptions(evaluation.BacktestOptions{
		CasesDir: cases, Repeats: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.NotRun != 1 || report.Partial != 0 {
		t.Fatalf("反馈 Case 应已具备输入和证据，只缺真实执行器：%+v", report)
	}
	origin, err := contracts.ReadObject(filepath.Join(target, "origin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(origin, "reason") != "model_evidence_unused" ||
		contracts.String(origin, "run_id") != run.RunID {
		t.Fatalf("Case 来源追踪不完整：%+v", origin)
	}
}
