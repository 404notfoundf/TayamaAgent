package contracts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFileAtomicAtRootReplacesExistingFile(t *testing.T) {
	rootPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(rootPath, "result.json"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := OpenDirectoryRoot(rootPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := WriteFileAtomicAtRoot(root, "result.json", []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(rootPath, "result.json"))
	if err != nil || string(data) != "new\n" {
		t.Fatalf("文件替换失败：%q，错误=%v", data, err)
	}
	entries, err := os.ReadDir(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "result.json" {
		t.Fatalf("原子写入残留临时文件：%v", entries)
	}
}

func TestRemoveAllAtRootRemovesTreeWithoutFollowingLinks(t *testing.T) {
	rootPath := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(rootPath, "target")
	if err := os.MkdirAll(filepath.Join(target, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "nested", "file.txt"), []byte("remove\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(target, "outside")); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	root, err := OpenDirectoryRoot(rootPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := RemoveAllAtRoot(root, "target"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("目标目录仍存在：%v", err)
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "keep\n" {
		t.Fatalf("递归清理跟随了符号链接：%q，错误=%v", data, err)
	}
}

func TestOpenRegularFileAtRootRejectsSymlink(t *testing.T) {
	rootPath := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.lock")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rootPath, "run.lock")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	root, err := OpenDirectoryRoot(rootPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if file, err := OpenRegularFileAtRoot(root, "run.lock", os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		_ = file.Close()
		t.Fatal("锁文件符号链接必须被拒绝")
	} else if !strings.Contains(err.Error(), "普通文件") {
		t.Fatalf("错误信息未说明文件类型：%v", err)
	}
}
