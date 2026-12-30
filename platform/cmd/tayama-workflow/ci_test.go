package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
	"tayamaagent.local/platform/workflow"
)

func buildCIGateHelper(t *testing.T) string {
	t.Helper()
	name := "ci-gate-helper"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	target := filepath.Join(t.TempDir(), name)
	command := exec.Command("go", "build", "-o", target, "./testdata/ci-gate-helper")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("构建 CI 门禁测试程序失败：%v\n%s", err, output)
	}
	return target
}

func initCITestRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# CI\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
			"commit", "-q", "-m", "base"},
	} {
		command := exec.Command("git", args...)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	return repo
}

func TestCIStartRecoversAdmissionHandoffAndReusesPendingReview(t *testing.T) {
	t.Setenv("TAYAMA_WORKFLOW_ID", "")
	repo := initCITestRepo(t)
	gate := buildCIGateHelper(t)
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"ci", "--repo-root", repo, "--task", "修复 CI 准入", "--reference", "ci-7",
		"--gate-bin", gate,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("CI 启动失败：%d %s", code, stderr.String())
	}
	var handoff ciHandoff
	if err := json.Unmarshal(stdout.Bytes(), &handoff); err != nil {
		t.Fatalf("CI 输出不是交接 JSON：%v\n%s", err, stdout.String())
	}
	if !handoff.ReadyForAgent || handoff.GateStatus != "PARTIAL" ||
		handoff.Workflow.Stage != workflow.StageAdmission || handoff.GateRunID == "" {
		t.Fatalf("CI 应把 PARTIAL 准入交给模型审查：%+v", handoff)
	}
	last := handoff.Workflow.Steps[len(handoff.Workflow.Steps)-1]
	if last.Step != "admission" || last.RunID != handoff.GateRunID {
		t.Fatalf("CI 没有恢复工作流自动关联：%+v", last)
	}
	record, err := agentruntime.OpenRun(repo, handoff.GateRunID)
	if err != nil {
		t.Fatal(err)
	}
	input, err := record.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "workflow_id") != handoff.Workflow.WorkflowID ||
		contracts.String(input, "trigger") != "ci" {
		t.Fatalf("CI 门禁运行缺少工作流或触发信息：%v", input)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(handoff.Handoff))); err != nil {
		t.Fatalf("CI 交接文件不存在：%v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"ci", "--repo-root", repo, "--workflow", handoff.Workflow.WorkflowID, "--gate-bin", gate,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("重复 CI 调用应恢复已有交接：%d %s", code, stderr.String())
	}
	var reused ciHandoff
	if err := json.Unmarshal(stdout.Bytes(), &reused); err != nil {
		t.Fatal(err)
	}
	if reused.GateRunID != handoff.GateRunID {
		t.Fatalf("等待模型审查时不应重复创建准入：%+v", reused)
	}
	entries, err := os.ReadDir(filepath.Join(repo, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	gateRuns := 0
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), "-gate-") {
			gateRuns++
		}
	}
	if gateRuns != 1 {
		t.Fatalf("重复 CI 调用创建了 %d 次准入", gateRuns)
	}
}

func TestCIResolveWindowsGateRejectsCommandLauncher(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("仅验证 Windows CreateProcess 的启动器边界")
	}
	launcher := filepath.Join(t.TempDir(), "tayama-gate.cmd")
	_, err := resolveCIGateBinary(launcher)
	if err == nil || !strings.Contains(err.Error(), ".exe") {
		t.Fatalf("应要求在 Windows 直接传入 .exe，实际错误：%v", err)
	}
}

func TestCIForwardsTrustedRegistryRef(t *testing.T) {
	repo := initCITestRepo(t)
	gate := buildCIGateHelper(t)
	command := exec.Command("git", "rev-parse", "HEAD")
	command.Dir = repo
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	registryRef := strings.TrimSpace(string(output))
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"ci", "--repo-root", repo, "--task", "验证可信注册表", "--gate-bin", gate,
		"--baseline", registryRef, "--registry-ref", registryRef,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("CI 启动失败：%d %s", code, stderr.String())
	}
	var handoff ciHandoff
	if err := json.Unmarshal(stdout.Bytes(), &handoff); err != nil {
		t.Fatalf("CI 输出无效：%v\n%s", err, stdout.String())
	}
	record, err := agentruntime.OpenRun(repo, handoff.GateRunID)
	if err != nil {
		t.Fatal(err)
	}
	input, err := record.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "registry_ref") != registryRef {
		t.Fatalf("准入没有收到可信注册表引用：%v", input)
	}
}
