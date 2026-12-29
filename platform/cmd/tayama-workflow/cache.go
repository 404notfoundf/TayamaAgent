package main

import (
	"fmt"
	"io"
	"path/filepath"
	"time"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/evaluation"
	agentruntime "tayamaagent.local/platform/runtime"
)

type cacheCleanupResult struct {
	Status           string                             `json:"status"`
	DryRun           bool                               `json:"dry_run"`
	MaxAgeDays       int                                `json:"max_age_days"`
	HistoryLocks     contracts.FileLockCleanup          `json:"history_locks"`
	KnowledgeLocks   contracts.FileLockCleanup          `json:"knowledge_locks"`
	ACLLocks         contracts.FileLockCleanup          `json:"acl_locks"`
	Sandbox          agentruntime.SandboxCacheCleanup   `json:"sandbox"`
	GateWorkspaces   agentruntime.CacheDirectoryCleanup `json:"gate_workspaces"`
	SandboxIsolation agentruntime.CacheDirectoryCleanup `json:"sandbox_isolation"`
	BacktestCases    agentruntime.CacheDirectoryCleanup `json:"backtest_cases"`
}

func runCache(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：tayama-workflow cache clean [--max-age-days N] [--apply]")
		return 2
	}
	if args[0] != "clean" {
		fmt.Fprintln(stderr, "未知缓存命令："+args[0])
		return 2
	}
	flags := newFlagSet("cache clean", stderr)
	maxAgeDays := flags.Int("max-age-days", 0, "")
	apply := flags.Bool("apply", false, "")
	outputFile := flags.String("output", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *maxAgeDays < 0 {
		fmt.Fprintln(stderr, "存在多余参数，或 --max-age-days 小于 0")
		return 2
	}
	modifiedBefore := time.Time{}
	if *maxAgeDays > 0 {
		modifiedBefore = time.Now().Add(-time.Duration(*maxAgeDays) * 24 * time.Hour)
	}
	dryRun := !*apply
	historyLocks, err := evaluation.ReclaimHistoryLocks(modifiedBefore, dryRun)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	cacheRoot, err := contracts.CacheRoot()
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	knowledgeLocks, err := contracts.ReclaimFileLocks(
		filepath.Join(cacheRoot, "locks", "knowledge"), modifiedBefore, dryRun,
	)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	aclLocks, err := contracts.ReclaimFileLocks(
		filepath.Join(cacheRoot, "locks", "acl"), modifiedBefore, dryRun,
	)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	sandbox, err := agentruntime.CleanSandboxCache(agentruntime.SandboxCacheCleanupOptions{
		ModifiedBefore: modifiedBefore,
		DryRun:         dryRun,
	})
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	gateWorkspaces, err := agentruntime.CleanCacheDirectories("gate-replay", agentruntime.CacheDirectoryCleanupOptions{
		ModifiedBefore: modifiedBefore,
		DryRun:         dryRun,
	})
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	sandboxIsolation, err := agentruntime.CleanCacheDirectories("isolation", agentruntime.CacheDirectoryCleanupOptions{
		ModifiedBefore: modifiedBefore,
		DryRun:         dryRun,
	})
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	backtestCases, err := agentruntime.CleanCacheDirectories("backtest-case", agentruntime.CacheDirectoryCleanupOptions{
		ModifiedBefore: modifiedBefore,
		DryRun:         dryRun,
	})
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	status := "PASS"
	if len(historyLocks.Issues) > 0 || len(knowledgeLocks.Issues) > 0 ||
		len(aclLocks.Issues) > 0 || len(sandbox.Issues) > 0 ||
		len(sandbox.Locks.Issues) > 0 || len(gateWorkspaces.Issues) > 0 ||
		len(gateWorkspaces.Locks.Issues) > 0 ||
		len(sandboxIsolation.Issues) > 0 || len(sandboxIsolation.Locks.Issues) > 0 ||
		len(backtestCases.Issues) > 0 || len(backtestCases.Locks.Issues) > 0 {
		status = "PARTIAL"
	}
	return writeJSONValue(cacheCleanupResult{
		Status: status, DryRun: dryRun, MaxAgeDays: *maxAgeDays,
		HistoryLocks: historyLocks, KnowledgeLocks: knowledgeLocks,
		ACLLocks: aclLocks, Sandbox: sandbox, GateWorkspaces: gateWorkspaces,
		SandboxIsolation: sandboxIsolation, BacktestCases: backtestCases,
	}, *outputFile, stdout, stderr)
}
