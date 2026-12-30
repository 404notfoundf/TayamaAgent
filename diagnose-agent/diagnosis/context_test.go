package diagnose

import (
	"os"
	"path/filepath"
	"testing"

	"tayamaagent.local/diagnose-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestDiagnosisEvidenceIncludesRepositoryContext(t *testing.T) {
	installTestHarnessSkills(t, "diagnosing-bugs", "performance-toolkit", "research")
	repo := filepath.Join(t.TempDir(), "业务 仓")
	testutil.Write(t, repo, "src/price.py", buggy)
	testutil.Write(t, repo, "src/order.py", `from price import discount

def order_total(amount):
    return amount - discount(amount, 10)
`)
	testutil.Write(t, repo, "tests/test_price.py", failingTest)
	testutil.Write(t, repo, "knowledge/map.yml", `version: 1
rules:
  - paths: ["src/price.py"]
    docs: ["knowledge/modules/pricing.md"]
`)
	testutil.Write(t, repo, "knowledge/modules/pricing.md",
		"# Pricing\n\ndiscount converts percentage values for order totals.\n")
	testutil.Write(t, repo, "failure.log", `Traceback (most recent call last):
  File "src/price.py", line 2, in discount
    return amount * percent
TypeError: discount failed
`)
	testutil.InitRepo(t, repo)

	result, err := StartWithConfirmation(
		"折扣计算结果错误", "", []string{"failure.log"}, repo, "", 30, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if status(result) != "PARTIAL" {
		t.Fatalf("诊断状态不正确：%v", result)
	}
	refs := contracts.StringSlice(result["evidence_refs"])
	if !containsString(refs, "evidence/context/pack.json") {
		t.Fatalf("诊断结果缺少上下文包引用：%v", refs)
	}
	run, err := agentruntime.OpenRun(repo, contracts.String(result, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("诊断上下文证据未进入完整性清单：%v", err)
	}
	pack, err := contracts.ReadObject(filepath.Join(run.Evidence, "context", "pack.json"))
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]map[string]any{}
	for _, item := range contracts.Objects(pack["results"]) {
		results[contracts.String(item, "path")] = item
	}
	for _, name := range []string{
		"src/price.py", "src/order.py", "tests/test_price.py",
		"knowledge/modules/pricing.md",
	} {
		if _, ok := results[name]; !ok {
			t.Fatalf("诊断上下文缺少 %s：%v", name, results)
		}
	}
	if contracts.String(results["knowledge/modules/pricing.md"], "reason") != "knowledge_map" {
		t.Fatalf("知识映射原因不正确：%v", results["knowledge/modules/pricing.md"])
	}
	if _, err := os.Stat(filepath.Join(run.Evidence, "log-1.txt")); err != nil {
		t.Fatalf("失败日志证据缺失：%v", err)
	}
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
