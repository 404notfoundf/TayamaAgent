package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/gate-agent/internal/testutil"
	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func commitRegistryModeFixture(t *testing.T, body []byte, mode string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, repo, "init", "-q", "-b", "main")
	testutil.Write(t, repo, "registry-source.txt", string(body))
	testutil.Git(t, repo, "add", "registry-source.txt")
	blob := strings.TrimSpace(testutil.Git(t, repo, "hash-object", "-w", "registry-source.txt"))
	testutil.Git(t, repo, "update-index", "--add", "--cacheinfo",
		mode+","+blob+",gates/registry.yml")
	testutil.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "registry fixture")
	return repo
}

func TestTrustedRegistryReadRejectsNonRegularAndOversizedBlob(t *testing.T) {
	linkRepo := commitRegistryModeFixture(t, []byte("gates/registry.yml"), "120000")
	if _, err := loadRegistryAtRef(linkRepo, "HEAD", "baseline"); err == nil ||
		!strings.Contains(err.Error(), "不是普通文件") {
		t.Fatalf("可信注册表符号链接必须失败关闭：%v", err)
	}
	largeRepo := commitRegistryModeFixture(
		t, []byte(strings.Repeat("x", int(maxRegistryBytes)+1)), "100644",
	)
	if _, err := loadRegistryAtRef(largeRepo, "HEAD", "baseline"); err == nil ||
		!strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限可信注册表必须失败关闭：%v", err)
	}
}

func TestAdmissionUsesTrustedBaselineRegistry(t *testing.T) {
	t.Run("blocks candidate weakening and preserves trusted bytes", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		trusted := testutil.Git(t, fixture.repo, "show", "main:gates/registry.yml")
		testutil.Write(t, fixture.repo, "gates/registry.yml", `baseline: default_branch
commands:
  lint: echo skipped
  test: echo skipped
gates:
  - id: scope
    modes: [admission]
    runner: script
    required: true
`)
		result := fixture.admission("")
		if resultStatus(result) != "BLOCKED" || gateStatus(result, "registry") != "BLOCKED" {
			t.Fatalf("改弱注册表应在运行脚本前阻断：%v", result)
		}
		if strings.Contains(contracts.String(result, "reason"), "本次引入 0 个 HIGH") {
			t.Fatalf("阻断原因应明确指出注册表偏差：%v", result)
		}
		registry, ok := result["registry"].(map[string]any)
		if !ok || registry["worktree_matches"] != false {
			t.Fatalf("结果缺少候选注册表偏差：%v", result["registry"])
		}
		runID := contracts.String(result, "run_id")
		replayRegistry, err := os.ReadFile(filepath.Join(
			fixture.repo, "runs", runID, "evidence", "replay", "registry.yml",
		))
		if err != nil {
			t.Fatal(err)
		}
		if string(replayRegistry) != trusted {
			t.Fatal("执行证据没有保存可信基线注册表原始内容")
		}
		manifest, err := contracts.ReadObject(filepath.Join(
			fixture.repo, "runs", runID, "evidence", "replay", "manifest.json",
		))
		if err != nil {
			t.Fatal(err)
		}
		mainCommit := strings.TrimSpace(testutil.Git(t, fixture.repo, "rev-parse", "main"))
		if contracts.String(manifest, "registry_source") != "baseline" ||
			contracts.String(manifest, "registry_commit") != mainCommit ||
			contracts.String(manifest, "registry_sha256") != contracts.SHA256Bytes(replayRegistry) {
			t.Fatalf("回放清单缺少可信来源：%v", manifest)
		}
	})

	t.Run("blocks deleted candidate registry", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		if err := os.Remove(filepath.Join(fixture.repo, "gates", "registry.yml")); err != nil {
			t.Fatal(err)
		}
		result := fixture.admission("")
		if resultStatus(result) != "BLOCKED" || gateStatus(result, "registry") != "BLOCKED" {
			t.Fatalf("删除候选注册表应被阻断：%v", result)
		}
	})

	t.Run("blocks no-op command replacement", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.badChange()
		noop := fixture.command("print", "skipped")
		fixture.registry(noop, noop, nil)
		result := fixture.admission("")
		if resultStatus(result) != "BLOCKED" || gateStatus(result, "registry") != "BLOCKED" {
			t.Fatalf("把测试命令替换为空操作应被阻断：%v", result)
		}
		if gateStatus(result, "lint") != "" || gateStatus(result, "unit-test") != "" {
			t.Fatalf("注册表阻断前不应运行业务脚本：%v", result["gates"])
		}
	})

	t.Run("allows comments with identical semantics", func(t *testing.T) {
		fixture := newGateFixture(t)
		fixture.goodChange()
		path := filepath.Join(fixture.repo, "gates", "registry.yml")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		testutil.Write(t, fixture.repo, "gates/registry.yml", "# 仅说明\n"+string(body))
		result := fixture.admission("")
		if resultStatus(result) != "PARTIAL" || gateStatus(result, "registry") != "" {
			t.Fatalf("无语义差异的注释不应阻断：%v", result)
		}
		value, _ := result["registry"].(map[string]any)
		if value["worktree_matches"] != true {
			t.Fatalf("语义相同应记录 worktree_matches=true：%v", result["registry"])
		}
	})
}

func TestAdmissionRequiresRegistryOnTrustedBaseline(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, repo, "init", "-q", "-b", "main")
	testutil.Write(t, repo, "src/lib.py", "value = 1\n")
	testutil.Git(t, repo, "add", "-A")
	testutil.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "base")
	testutil.Git(t, repo, "checkout", "-q", "-b", "feature")
	testutil.Write(t, repo, "gates/registry.yml", `commands: {}
gates:
  - id: scope
    modes: [admission]
    runner: script
    required: true
`)
	testutil.Write(t, repo, "src/lib.py", "value = 2\n")
	result, err := Admission(repo, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if resultStatus(result) != "NOT_RUN" ||
		!strings.Contains(contracts.String(result, "reason"), "缺少普通文件") {
		t.Fatalf("可信基线缺少注册表时必须失败关闭：%v", result)
	}
}

func TestAdmissionRejectsRegistryRefOutsideBaselineHistory(t *testing.T) {
	fixture := newGateFixture(t)
	fixture.goodChange()
	fixture.registry(fixture.command("lint"), fixture.command("unittest"), map[string]any{
		"knowledge_policy": "block",
	})
	fixture.commit("feature registry change")
	head, err := agentruntime.MustGit(fixture.repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	result, err := AdmissionWithRegistry(fixture.repo, "", "", strings.TrimSpace(head), false)
	if err != nil {
		t.Fatal(err)
	}
	if resultStatus(result) != "NOT_RUN" ||
		!strings.Contains(contracts.String(result, "reason"), "不在基线提交") {
		t.Fatalf("显式引用不得用 PR 提交自授权：%v", result)
	}
}

func TestAdmissionRecordsExplicitRegistryRef(t *testing.T) {
	fixture := newGateFixture(t)
	fixture.goodChange()
	mainRef, err := agentruntime.MustGit(fixture.repo, "rev-parse", "main")
	if err != nil {
		t.Fatal(err)
	}
	mainRef = strings.TrimSpace(mainRef)
	result, err := AdmissionWithRegistry(fixture.repo, mainRef, "", mainRef, false)
	if err != nil {
		t.Fatal(err)
	}
	registry, ok := result["registry"].(map[string]any)
	if resultStatus(result) != "PARTIAL" || !ok ||
		contracts.String(registry, "source") != "explicit" ||
		contracts.String(registry, "commit") != mainRef ||
		contracts.String(registry, "sha256") == "" {
		t.Fatalf("显式可信注册表来源没有完整记录：%v", result)
	}
}

func TestReleaseReusesAdmissionTrustedRegistry(t *testing.T) {
	fixture := newGateFixtureWith(t, func(item *gateFixture) {
		command := item.command("print", "trusted-command")
		item.registry(command, command, nil)
	})
	fixture.goodChange()
	admitted := fixture.submit(fixture.admission(""), cleanReview(nil))
	if resultStatus(admitted) != "PASS" {
		t.Fatalf("前置准入应通过：%v", admitted)
	}
	failing := fixture.command("not-a-supported-action")
	fixture.registry(failing, failing, nil)
	result := fixture.release("张三")
	if checkStatus(result, "R1") == "PASS" || checkStatus(result, "R2") != "PASS" {
		t.Fatalf("准出必须复用准入固化的可信注册表：%v", result)
	}
	registry, ok := result["registry"].(map[string]any)
	if !ok || contracts.String(registry, "commit") == "" {
		t.Fatalf("准出结果缺少注册表来源：%v", result["registry"])
	}
}
