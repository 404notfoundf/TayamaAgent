package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func TestCleanSandboxCacheProtectsActiveTool(t *testing.T) {
	cacheRoot := useTestCacheRoot(t, "sandbox-tools")
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	inactive := strings.Repeat("a", 24)
	active := strings.Repeat("b", 24)
	for _, name := range []string{inactive, active} {
		if err := os.MkdirAll(filepath.Join(cacheRoot, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cacheRoot, name, "tool.bin"), make([]byte, 1024), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(filepath.Join(cacheRoot, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	copyLease, err := contracts.AcquireFileLockInDirectory(
		cacheRoot, sandboxCopyLockName(active[:16]), time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer copyLease.Release()
	useLease, err := contracts.AcquireSharedFileLockInDirectory(
		cacheRoot, sandboxUseLockName(active[:16]), time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer useLease.Release()

	options := SandboxCacheCleanupOptions{
		ModifiedBefore: time.Now().Add(-24 * time.Hour),
		DryRun:         true,
	}
	dryRun, err := CleanSandboxCache(options)
	if err != nil {
		t.Fatal(err)
	}
	if dryRun.Candidates != 1 || dryRun.Protected != 1 || dryRun.Removed != 0 ||
		dryRun.SelectedBytes < 1024 {
		t.Fatalf("沙箱缓存预演结果不正确：%+v", dryRun)
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, inactive)); err != nil {
		t.Fatalf("预演删除了缓存目录：%v", err)
	}
	options.DryRun = false
	cleaned, err := CleanSandboxCache(options)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned.Removed != 1 || cleaned.Protected != 1 {
		t.Fatalf("沙箱缓存清理结果不正确：%+v", cleaned)
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, inactive)); !os.IsNotExist(err) {
		t.Fatalf("非活动缓存目录仍存在：%v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, active, "tool.bin")); err != nil {
		t.Fatalf("活动缓存目录被清理：%v", err)
	}
}

func TestCleanSandboxCacheDryRunDoesNotCreateLocks(t *testing.T) {
	cacheRoot := useTestCacheRoot(t, "sandbox-tools")
	target := filepath.Join(cacheRoot, strings.Repeat("c", 24))
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := CleanSandboxCache(SandboxCacheCleanupOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Candidates != 1 || result.Removed != 0 {
		t.Fatalf("预览结果不正确：%+v", result)
	}
	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(target) {
		t.Fatalf("预览创建了额外文件：%v", entries)
	}
}

func useTestCacheRoot(t *testing.T, name string) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv(contracts.CacheDirEnv, base)
	return filepath.Join(base, name)
}
