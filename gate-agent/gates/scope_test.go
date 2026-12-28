package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentruntime "tayamaagent.local/platform/runtime"
)

func TestUntrackedPatchUsesBoundedRepositoryReads(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	patch, count, err := untrackedPatch(repo, "new.txt", agentruntime.MaxGitOutputBytes)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || !strings.Contains(patch, "+first") {
		t.Fatalf("未跟踪文本 diff 不正确：count=%d patch=%q", count, patch)
	}

	if err := os.WriteFile(filepath.Join(repo, "large.txt"), []byte(strings.Repeat("x", 256)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := untrackedPatch(repo, "large.txt", 128); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("超限未跟踪文本应被拒绝：%v", err)
	}
}

func TestUntrackedPatchRejectsSymbolicLinks(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "target.txt"), []byte("content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.txt", filepath.Join(repo, "link.txt")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if _, _, err := untrackedPatch(repo, "link.txt", agentruntime.MaxGitOutputBytes); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("未跟踪符号链接应被拒绝：%v", err)
	}
}
