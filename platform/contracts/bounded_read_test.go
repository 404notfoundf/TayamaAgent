package contracts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadRegularFileWithinBoundsAndRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "target.txt"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, truncated, err := ReadRegularFileWithin(root, "target.txt", 6)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "012345" || !truncated {
		t.Fatalf("有界读取结果错误：%q truncated=%v", data, truncated)
	}

	if _, _, err := ReadRegularFileWithin(root, "../outside.txt", 6); err == nil {
		t.Fatal("越界路径应被拒绝")
	}

	if err := os.Symlink("target.txt", filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if _, _, err := ReadRegularFileWithin(root, "link.txt", 6); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("符号链接应被拒绝：%v", err)
	}
}

func TestReadRegularFileBoundsAndRejectsNonRegularTargets(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, truncated, err := ReadRegularFile(target, 6)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "012345" || !truncated {
		t.Fatalf("有界读取结果错误：%q truncated=%v", data, truncated)
	}

	if _, _, err := ReadRegularFile(root, 6); err == nil ||
		!strings.Contains(err.Error(), "普通文件") {
		t.Fatalf("目录应被拒绝：%v", err)
	}
}

func TestReadRegularFileRejectsTargetSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if _, _, err := ReadRegularFile(link, 64); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("目标符号链接应被拒绝：%v", err)
	}
}
