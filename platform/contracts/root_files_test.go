package contracts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootFileOperationsStayWithinRoot(t *testing.T) {
	rootPath := t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := WriteFileAtRoot(root, "nested/file.txt", []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtRoot(root, "nested/file.txt", []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, truncated, err := ReadRegularFileAtRoot(root, "nested/file.txt", 16)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "second" || truncated {
		t.Fatalf("根目录文件读写结果错误：%q truncated=%v", data, truncated)
	}
	if err := RemoveFileAtRoot(root, "nested/file.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootPath, "nested", "file.txt")); !os.IsNotExist(err) {
		t.Fatalf("根目录文件未删除：%v", err)
	}
	if err := WriteFileAtRoot(root, "../outside.txt", []byte("escape"), 0o644); err == nil {
		t.Fatal("越界写入应被拒绝")
	}
}

func TestRootFileOperationsRejectSymlinks(t *testing.T) {
	rootPath := t.TempDir()
	outsidePath := t.TempDir()
	outsideFile := filepath.Join(outsidePath, "target.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(rootPath, "file-link")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if err := os.Symlink(outsidePath, filepath.Join(rootPath, "dir-link")); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for name, operation := range map[string]func() error{
		"read file": func() error {
			_, _, err := ReadRegularFileAtRoot(root, "file-link", 32)
			return err
		},
		"write file": func() error {
			return WriteFileAtRoot(root, "file-link", []byte("changed"), 0o644)
		},
		"write directory": func() error {
			return WriteFileAtRoot(root, "dir-link/created.txt", []byte("changed"), 0o644)
		},
		"remove file": func() error {
			return RemoveFileAtRoot(root, "file-link")
		},
	} {
		err := operation()
		if err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("%s 应拒绝符号链接：%v", name, err)
		}
	}
	body, err := os.ReadFile(outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "outside" {
		t.Fatalf("根目录外文件被修改：%s", body)
	}
}
