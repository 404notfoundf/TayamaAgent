package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/gate-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestAdmissionReviewCarriesReplayRepositoryContext(t *testing.T) {
	fixture := newGateFixtureWith(t, func(item *gateFixture) {
		testutil.Write(t, item.repo, "src/order.py", `from price import discount

def order_total(amount):
    return amount - discount(amount, 10)
`)
		testutil.Write(t, item.repo, "knowledge/map.yml", `version: 1
rules:
  - paths: ["src/price.py"]
    docs: ["knowledge/modules/pricing.md"]
`)
		testutil.Write(t, item.repo, "knowledge/modules/pricing.md",
			"# Pricing\n\ndiscount converts percentage values for order totals.\n")
	})
	fixture.goodChange()

	pending := fixture.admission("")
	if resultStatus(pending) != "PARTIAL" {
		t.Fatalf("准入应等待模型审查：%v", pending)
	}
	run, err := agentruntime.OpenRun(fixture.repo, contracts.String(pending, "run_id"))
	if err != nil {
		t.Fatal(err)
	}
	request, err := contracts.ReadObject(filepath.Join(run.Evidence, "review-request.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(request, "context") != contextPackRef {
		t.Fatalf("审查请求缺少上下文包：%v", request)
	}
	if !containsText(contracts.StringSlice(request["evidence_refs"]), contextPackRef) {
		t.Fatalf("审查请求缺少上下文证据引用：%v", request["evidence_refs"])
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
		"src/order.py", "tests/test_price.py", "knowledge/modules/pricing.md",
	} {
		if _, ok := results[name]; !ok {
			t.Fatalf("准入上下文缺少 %s：%v", name, results)
		}
	}
	if contracts.String(results["knowledge/modules/pricing.md"], "reason") != "knowledge_map" {
		t.Fatalf("知识映射原因不正确：%v", results["knowledge/modules/pricing.md"])
	}
	review, err := contracts.ReadObject(filepath.Join(run.Evidence, "gates", "review.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !containsText(contracts.StringSlice(review["evidence_refs"]), contextPackRef) {
		t.Fatalf("待审查结果缺少上下文引用：%v", review["evidence_refs"])
	}

	accepted := fixture.submit(pending, cleanReview(nil))
	if resultStatus(accepted) != "PASS" {
		t.Fatalf("准入最终结果不正确：%v", accepted)
	}
	if !containsText(contracts.StringSlice(accepted["evidence_refs"]), contextPackRef) {
		t.Fatalf("最终准入结果缺少上下文引用：%v", accepted["evidence_refs"])
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("门禁上下文证据未进入完整性清单：%v", err)
	}
}

func TestAdmissionContextFailureOnlyAddsWarningAndTrace(t *testing.T) {
	repo := t.TempDir()
	record, err := agentruntime.CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	refs, warnings := buildAdmissionContext(t.TempDir(), record, nil, time.Now().Add(time.Second))
	if len(refs) != 0 {
		t.Fatalf("上下文失败不应返回证据引用：%v", refs)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "生成门禁仓库上下文失败") {
		t.Fatalf("上下文失败缺少 warning：%v", warnings)
	}
	trace, err := os.ReadFile(filepath.Join(record.Path, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(trace), `"collect_context"`) || !strings.Contains(string(trace), `"failed"`) {
		t.Fatalf("上下文失败缺少 Trace：%s", trace)
	}
	if err := record.VerifyIntegrity(); err != nil {
		t.Fatalf("上下文失败 Trace 破坏完整性：%v", err)
	}
}

func containsText(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
