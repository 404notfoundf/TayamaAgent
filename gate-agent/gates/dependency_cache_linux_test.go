//go:build linux

package gate

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestStageDependencyCachesRejectsNonRegularGradleEntry(t *testing.T) {
	cacheRoot := t.TempDir()
	gradleRoot := filepath.Join(cacheRoot, "gradle")
	if err := os.MkdirAll(gradleRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(gradleRoot, "named-pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("当前环境不能创建命名管道：%v", err)
	}
	err := stageDependencyCaches(cacheRoot, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "依赖缓存 gradle 无效") ||
		!strings.Contains(err.Error(), "非常规文件") {
		t.Fatalf("Gradle 缓存中的非常规文件未被拒绝：%v", err)
	}
}
