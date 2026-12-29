package diagnose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	evaluation "tayamaagent.local/platform/evaluation"
)

func TestCopyCaseDirRejectsSymlinkedMaterial(t *testing.T) {
	source := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(source, "linked.txt")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := copyCaseDir(source, target); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("Case 素材复制必须拒绝符号链接：%v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "linked.txt")); !os.IsNotExist(err) {
		t.Fatalf("Case 素材复制不应写入链接内容：%v", err)
	}
}

func TestCopyCaseDirRejectsOversizedMaterial(t *testing.T) {
	source := t.TempDir()
	path := filepath.Join(source, "large.txt")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(evaluation.MaxBacktestAssetBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := copyCaseDir(source, target); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("Case 素材复制必须拒绝超大文件：%v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "large.txt")); !os.IsNotExist(err) {
		t.Fatalf("Case 素材复制不应写入超大文件：%v", err)
	}
}
