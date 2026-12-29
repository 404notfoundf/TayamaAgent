package contracts

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCacheRootUsesAbsoluteOverride(t *testing.T) {
	root := filepath.Join(t.TempDir(), "custom-cache")
	t.Setenv(CacheDirEnv, "  "+root+"  ")
	resolved, err := CacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	if resolved != filepath.Clean(root) {
		t.Fatalf("缓存根目录覆盖没有生效：%s", resolved)
	}
}

func TestCacheRootRejectsRelativeOverride(t *testing.T) {
	t.Setenv(CacheDirEnv, "relative-cache")
	if _, err := CacheRoot(); err == nil {
		t.Fatal("相对缓存根目录必须被拒绝")
	}
}

func TestCacheRootFallsBackToUserCache(t *testing.T) {
	t.Setenv(CacheDirEnv, "")
	userCache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := CacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(userCache, "TayamaAgent")
	if resolved != expected {
		t.Fatalf("默认缓存根目录不正确：%s", resolved)
	}
}
