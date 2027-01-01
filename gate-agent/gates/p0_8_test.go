package gate

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/gate-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func gateEvidence(t *testing.T, fixture *gateFixture, runID, gateID string) map[string]any {
	t.Helper()
	path := filepath.Join(fixture.repo, "runs", runID, "evidence", "gates", gateID+".json")
	result, err := contracts.ReadObject(path)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func slowUnitCommand(fixture *gateFixture, delay float64) string {
	return fixture.command("unittest-slow", strconv.FormatFloat(delay, 'f', -1, 64))
}

func TestScriptGatesRunConcurrentlyWithIsolation(t *testing.T) {
	t.Run("intervals overlap", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			item.registry(
				item.command("sleep", "0.8"),
				slowUnitCommand(item, 0.8),
				nil,
			)
		})
		fixture.goodChange()
		result := fixture.admission("")
		if gateStatus(result, "lint") != "PASS" || gateStatus(result, "unit-test") != "PASS" {
			t.Fatalf("并发 Gate 应全部通过：%v", result["gates"])
		}
		gates := contracts.Objects(result["gates"])
		if len(gates) != 4 || contracts.String(gates[1], "id") != "lint" ||
			contracts.String(gates[2], "id") != "review" ||
			contracts.String(gates[3], "id") != "unit-test" {
			t.Fatalf("聚合顺序应保持注册表顺序：%v", result["gates"])
		}
		runID := contracts.String(result, "run_id")
		lintResult := gateEvidence(t, fixture, runID, "lint")
		unitResult := gateEvidence(t, fixture, runID, "unit-test")
		lintStart, err := time.Parse(time.RFC3339Nano, contracts.String(lintResult, "started_at"))
		if err != nil {
			t.Fatal(err)
		}
		lintEnd, err := time.Parse(time.RFC3339Nano, contracts.String(lintResult, "ended_at"))
		if err != nil {
			t.Fatal(err)
		}
		unitStart, err := time.Parse(time.RFC3339Nano, contracts.String(unitResult, "started_at"))
		if err != nil {
			t.Fatal(err)
		}
		unitEnd, err := time.Parse(time.RFC3339Nano, contracts.String(unitResult, "ended_at"))
		if err != nil {
			t.Fatal(err)
		}
		if !lintStart.Before(unitEnd) || !unitStart.Before(lintEnd) {
			t.Fatalf("Gate 执行区间没有重叠：lint=%s..%s unit=%s..%s", lintStart, lintEnd, unitStart, unitEnd)
		}
	})

	t.Run("one gate timeout does not delay another", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			item.registry(item.command("sleep", "30"), slowUnitCommand(item, 0.3), map[string]any{
				"timeouts": map[string]any{"gate_seconds": 8, "run_seconds": 30},
			})
		})
		fixture.goodChange()
		result := fixture.admission("")
		if gateStatus(result, "lint") != "NOT_RUN" ||
			!strings.Contains(gateReason(t, fixture.repo, result, "lint"), "超时") {
			t.Fatalf("超时 Gate 应为 NOT_RUN：%v", result["gates"])
		}
		if gateStatus(result, "unit-test") != "PASS" {
			t.Fatalf("另一 Gate 应独立通过：%v", result["gates"])
		}
	})

	t.Run("overall deadline caps running commands", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			item.registry(item.command("print", "ok"), slowUnitCommand(item, 30), map[string]any{
				"timeouts": map[string]any{"gate_seconds": 30, "run_seconds": 10},
			})
		})
		fixture.goodChange()
		result := fixture.admission("")
		if gateStatus(result, "lint") != "PASS" || gateStatus(result, "unit-test") != "NOT_RUN" {
			log, _ := os.ReadFile(filepath.Join(
				fixture.repo, "runs", contracts.String(result, "run_id"),
				"evidence", "lint.log",
			))
			unitLog, _ := os.ReadFile(filepath.Join(
				fixture.repo, "runs", contracts.String(result, "run_id"),
				"evidence", "unit-test.log",
			))
			t.Fatalf("整体 deadline 应只截断未完成 Gate：%v\nlint=%q\nunit=%q", result["gates"], log, unitLog)
		}
		if !strings.Contains(gateReason(t, fixture.repo, result, "unit-test"), "超时") {
			t.Fatalf("整体截止原因缺失：%v", result["gates"])
		}
	})
}

func TestGateJobDeadlineScheduling(t *testing.T) {
	now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	overall := now.Add(20 * time.Second)
	short := gateJobDeadline(now, 3, overall)
	long := gateJobDeadline(now, 8, overall)
	if !short.Equal(now.Add(3*time.Second)) || !long.Equal(now.Add(8*time.Second)) {
		t.Fatalf("per-Gate deadline 未独立计算：short=%s long=%s", short, long)
	}
	capped := gateJobDeadline(now, 30, overall)
	if !capped.Equal(overall) {
		t.Fatalf("Gate deadline 未受整体 deadline 截断：got=%s want=%s", capped, overall)
	}
}

func gateReason(t *testing.T, repo string, result map[string]any, gateID string) string {
	t.Helper()
	path := filepath.Join(repo, "runs", contracts.String(result, "run_id"), "evidence", "gates", gateID+".json")
	item, err := contracts.ReadObject(path)
	if err != nil {
		t.Fatal(err)
	}
	return contracts.String(item, "reason")
}

func TestUnitGateRequiresRelatedTest(t *testing.T) {
	fixture := newGateFixtureWith(t, func(item *gateFixture) {
		item.registry(item.command("lint"), item.command("print", "all green"), nil)
	})
	fixture.goodChange()
	if err := os.Remove(filepath.Join(fixture.repo, "tests", "test_price.py")); err != nil {
		t.Fatal(err)
	}
	result := fixture.admission("")
	if gateStatus(result, "unit-test") != "PARTIAL" {
		t.Fatalf("缺少对应测试应停在 PARTIAL：%v", result["gates"])
	}
	reason := gateReason(t, fixture.repo, result, "unit-test")
	if !strings.Contains(reason, "src/price.py") || !strings.Contains(reason, "对应测试") {
		t.Fatalf("PARTIAL 原因应指出缺失关系：%s", reason)
	}

	workspace := t.TempDir()
	testutil.Write(t, workspace, "src/lib.rs", "pub fn value() -> i32 { 1 }\n")
	if gap := relatedTestGap(workspace, []string{"src/lib.rs"}); !strings.Contains(gap, "无法自动确定") {
		t.Fatalf("无法确定测试关系时应明确报告：%s", gap)
	}
	testutil.Write(t, workspace, "src/lib.rs", "#[cfg(test)]\nmod tests { #[test] fn works() {} }\n")
	if gap := relatedTestGap(workspace, []string{"src/lib.rs"}); gap != "" {
		t.Fatalf("内联 Rust 测试应被识别：%s", gap)
	}
}

func behindFixture(t *testing.T, policy string) *gateFixture {
	t.Helper()
	fixture := newGateFixtureWith(t, func(item *gateFixture) {
		item.registry(item.command("lint"), item.command("unittest"), map[string]any{
			"branch_policy": policy,
		})
	})
	fixture.goodChange()
	fixture.commit("feature")
	testutil.Git(t, fixture.repo, "checkout", "-q", "main")
	testutil.Write(t, fixture.repo, "other.txt", "x\n")
	fixture.commit("main moves")
	testutil.Git(t, fixture.repo, "checkout", "-q", "feature")
	return fixture
}

func TestBranchBehindPoliciesAndExplicitSync(t *testing.T) {
	t.Run("block", func(t *testing.T) {
		fixture := behindFixture(t, "block")
		result := fixture.admission("")
		if resultStatus(result) != "BLOCKED" || contracts.String(result, "human_action") != "sync_branch" {
			t.Fatalf("block 策略应阻断并指向同步：%v", result)
		}
	})

	t.Run("sync waits for explicit command", func(t *testing.T) {
		fixture := behindFixture(t, "sync")
		testutil.Write(t, fixture.repo, ".git/info/exclude", "runs/\n")
		testutil.Git(t, fixture.repo, "config", "user.name", "t")
		testutil.Git(t, fixture.repo, "config", "user.email", "t@t")
		gate := fixture.admission("")
		if resultStatus(gate) != "NEEDS_HUMAN" || contracts.String(gate, "human_action") != "sync_branch" {
			t.Fatalf("sync 策略应等待人工动作：%v", gate)
		}
		synced, err := SyncBranch(fixture.repo, "merge")
		if err != nil {
			t.Fatal(err)
		}
		if contracts.String(synced, "status") != "PASS" || contracts.IntValue(synced["behind"]) != 1 {
			t.Fatalf("显式同步结果错误：%v", synced)
		}
		next := fixture.admission("")
		scope := next["scope"].(map[string]any)
		if contracts.IntValue(scope["behind"]) != 0 || contracts.String(next, "human_action") == "sync_branch" {
			t.Fatalf("同步后应继续正常准入：%v", next)
		}
	})

	t.Run("conflict restores pre-sync state", func(t *testing.T) {
		fixture := newGateFixture(t)
		testutil.Git(t, fixture.repo, "config", "user.name", "t")
		testutil.Git(t, fixture.repo, "config", "user.email", "t@t")
		fixture.goodChange()
		fixture.commit("feature change")
		testutil.Git(t, fixture.repo, "checkout", "-q", "main")
		testutil.Write(t, fixture.repo, "src/price.py", "def discount(amount, percent):\n    return -1\n")
		fixture.commit("conflicting main change")
		testutil.Git(t, fixture.repo, "checkout", "-q", "feature")
		before, _ := os.ReadFile(filepath.Join(fixture.repo, "src", "price.py"))
		if _, err := SyncBranch(fixture.repo, "merge"); err == nil {
			t.Fatal("冲突同步应失败")
		}
		after, _ := os.ReadFile(filepath.Join(fixture.repo, "src", "price.py"))
		if string(before) != string(after) {
			t.Fatal("冲突同步失败后没有恢复分支文件")
		}
		status, err := agentruntime.MustGit(fixture.repo, "status", "--porcelain", "--untracked-files=all")
		if err != nil || strings.TrimSpace(status) != "" {
			t.Fatalf("冲突同步失败后工作区不干净：%q %v", status, err)
		}
	})
}

func TestFindingAggregationIsCompletionOrderIndependent(t *testing.T) {
	left := map[string]any{"gate_id": "lint", "findings": []any{
		map[string]any{"file": "b.go", "line": 2, "severity": "HIGH", "scope": "incremental", "root_cause": "b"},
	}}
	right := map[string]any{"gate_id": "unit-test", "findings": []any{
		map[string]any{"file": "a.go", "line": 3, "severity": "HIGH", "scope": "incremental", "root_cause": "a"},
	}}
	one := MergeFindings([]map[string]any{left, right})
	two := MergeFindings([]map[string]any{right, left})
	if !reflect.DeepEqual(one, two) {
		t.Fatalf("聚合结果依赖输入顺序：\n%v\n%v", one, two)
	}
}
