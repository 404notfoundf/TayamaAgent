package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func TestCacheDirectoryLeaseProtectsCleanup(t *testing.T) {
	root := useTestCacheRoot(t, filepath.Join("workspaces", "gate-replay"))
	active, err := CreateCacheDirectory("gate-replay", "sandbox-")
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	if !strings.HasPrefix(active.Path, root+string(filepath.Separator)) {
		t.Fatalf("缓存目录未位于统一根目录：%s", active.Path)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(active.Path, old, old); err != nil {
		t.Fatal(err)
	}
	options := CacheDirectoryCleanupOptions{
		ModifiedBefore: time.Now().Add(-24 * time.Hour),
		DryRun:         true,
	}
	preview, err := CleanCacheDirectories("gate-replay", options)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Candidates != 0 || preview.Protected != 1 || preview.Removed != 0 {
		t.Fatalf("活动工作区预演结果不正确：%+v", preview)
	}
	options.DryRun = false
	cleaned, err := CleanCacheDirectories("gate-replay", options)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned.Removed != 0 || cleaned.Protected != 1 {
		t.Fatalf("活动工作区被错误清理：%+v", cleaned)
	}
	if _, err := os.Stat(active.Path); err != nil {
		t.Fatalf("活动工作区不存在：%v", err)
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(active.Path); !os.IsNotExist(err) {
		t.Fatalf("工作区释放后仍然存在：%v", err)
	}

	stale := filepath.Join(root, "stale-"+strings.Repeat("a", 8))
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	cleaned, err = CleanCacheDirectories("gate-replay", options)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned.Removed != 1 {
		t.Fatalf("中断遗留工作区未清理：%+v", cleaned)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("遗留工作区仍然存在：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "."+filepath.Base(stale)+".lock")); !os.IsNotExist(err) {
		t.Fatalf("遗留工作区锁未回收：%v", err)
	}
}

func TestCreateCacheDirectoryRejectsInvalidNamespace(t *testing.T) {
	t.Setenv(contracts.CacheDirEnv, t.TempDir())
	if _, err := CreateCacheDirectory("../outside", "sandbox-"); err == nil {
		t.Fatal("越界缓存类别必须被拒绝")
	}
}
