package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func TestCacheCleanIsDryRunUntilApply(t *testing.T) {
	base := t.TempDir()
	t.Setenv(contracts.CacheDirEnv, base)
	historyLocks := filepath.Join(base, "locks", "backtest-history")
	knowledgeLocks := filepath.Join(base, "locks", "knowledge")
	aclLocks := filepath.Join(base, "locks", "acl")
	sandboxCache := filepath.Join(base, "sandbox-tools")
	gateWorkspaces := filepath.Join(base, "workspaces", "gate-replay")
	sandboxIsolation := filepath.Join(base, "workspaces", "isolation")
	backtestCases := filepath.Join(base, "workspaces", "backtest-case")
	for _, directory := range []string{
		historyLocks, knowledgeLocks, aclLocks, sandboxCache,
		gateWorkspaces, sandboxIsolation, backtestCases,
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staleKnowledgeLock := filepath.Join(knowledgeLocks, strings.Repeat("c", 64)+".lock")
	staleACLLock := filepath.Join(aclLocks, strings.Repeat("d", 24)+".lock")
	for _, path := range []string{staleKnowledgeLock, staleACLLock} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	staleWorkspace := filepath.Join(gateWorkspaces, "stale-workspace")
	staleIsolation := filepath.Join(sandboxIsolation, "stale-isolation")
	staleBacktestCase := filepath.Join(backtestCases, "stale-case")
	for _, directory := range []string{staleWorkspace, staleIsolation, staleBacktestCase} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staleLock := filepath.Join(historyLocks, strings.Repeat("a", 64)+".lock")
	if err := os.WriteFile(staleLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(staleLock, old, old); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		staleKnowledgeLock, staleACLLock, staleWorkspace, staleIsolation, staleBacktestCase,
	} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	staleTool := filepath.Join(sandboxCache, strings.Repeat("b", 24))
	if err := os.MkdirAll(staleTool, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleTool, "tool.bin"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleTool, old, old); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"cache", "clean", "--max-age-days", "1"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("缓存清理预演失败：%d %s", code, stderr.String())
	}
	var preview map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	previewLocks, _ := contracts.Object(preview["history_locks"])
	previewKnowledge, _ := contracts.Object(preview["knowledge_locks"])
	previewACL, _ := contracts.Object(preview["acl_locks"])
	previewSandbox, _ := contracts.Object(preview["sandbox"])
	previewWorkspaces, _ := contracts.Object(preview["gate_workspaces"])
	previewIsolation, _ := contracts.Object(preview["sandbox_isolation"])
	previewBacktestCases, _ := contracts.Object(preview["backtest_cases"])
	if !contracts.Bool(preview, "dry_run") ||
		contracts.IntValue(previewLocks["candidates"]) != 1 ||
		contracts.IntValue(previewKnowledge["candidates"]) != 1 ||
		contracts.IntValue(previewACL["candidates"]) != 1 ||
		contracts.IntValue(previewSandbox["candidates"]) != 1 ||
		contracts.IntValue(previewWorkspaces["candidates"]) != 1 ||
		contracts.IntValue(previewIsolation["candidates"]) != 1 ||
		contracts.IntValue(previewBacktestCases["candidates"]) != 1 ||
		contracts.IntValue(previewSandbox["removed"]) != 0 {
		t.Fatalf("缓存预演结果不正确：%v", preview)
	}
	if _, err := os.Stat(staleLock); err != nil {
		t.Fatalf("预演删除了历史锁：%v", err)
	}
	if _, err := os.Stat(staleTool); err != nil {
		t.Fatalf("预演删除了沙箱缓存：%v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"cache", "clean", "--max-age-days", "1", "--apply",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("缓存清理失败：%d %s", code, stderr.String())
	}
	var applied map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	appliedLocks, _ := contracts.Object(applied["history_locks"])
	appliedKnowledge, _ := contracts.Object(applied["knowledge_locks"])
	appliedACL, _ := contracts.Object(applied["acl_locks"])
	appliedSandbox, _ := contracts.Object(applied["sandbox"])
	appliedWorkspaces, _ := contracts.Object(applied["gate_workspaces"])
	appliedIsolation, _ := contracts.Object(applied["sandbox_isolation"])
	appliedBacktestCases, _ := contracts.Object(applied["backtest_cases"])
	if contracts.Bool(applied, "dry_run") ||
		contracts.IntValue(appliedLocks["removed"]) != 1 ||
		contracts.IntValue(appliedKnowledge["removed"]) != 1 ||
		contracts.IntValue(appliedACL["removed"]) != 1 ||
		contracts.IntValue(appliedWorkspaces["removed"]) != 1 ||
		contracts.IntValue(appliedIsolation["removed"]) != 1 ||
		contracts.IntValue(appliedBacktestCases["removed"]) != 1 ||
		contracts.IntValue(appliedSandbox["removed"]) != 1 {
		t.Fatalf("缓存清理结果不正确：%v", applied)
	}
	if _, err := os.Stat(staleLock); !os.IsNotExist(err) {
		t.Fatalf("旧历史锁仍然存在：%v", err)
	}
	if _, err := os.Stat(staleTool); !os.IsNotExist(err) {
		t.Fatalf("旧沙箱缓存仍然存在：%v", err)
	}
	for _, path := range []string{
		staleKnowledgeLock, staleACLLock, staleWorkspace, staleIsolation, staleBacktestCase,
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("旧缓存仍然存在：%s %v", path, err)
		}
	}
}
