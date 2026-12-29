package evaluation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func writeSizedFile(t *testing.T, path string, size int64) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(size); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBacktestReadersEnforceLimitsAndRootBoundary(t *testing.T) {
	rootPath := t.TempDir()
	root, err := contracts.OpenDirectoryRoot(rootPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	writeSizedFile(t, filepath.Join(rootPath, "case.yml"), MaxBacktestMetadataBytes+1)
	if _, err := ReadBacktestMetadataAtRoot(root, "case.yml"); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大 Case 元数据未被拒绝：%v", err)
	}
	writeSizedFile(t, filepath.Join(rootPath, "oversized.json"), MaxBacktestArtifactBytes+1)
	if _, err := ReadBacktestObjectAtRoot(root, "oversized.json"); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大回测对象未被拒绝：%v", err)
	}
	writeSizedFile(t, filepath.Join(rootPath, "grade.json"), MaxBacktestArtifactBytes+1)
	if _, err := ReadGraderResponse(root, "grade.json"); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大评分结果未被拒绝：%v", err)
	}

	requireEvaluationSymlinkSupport(t)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rootPath, "linked.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBacktestObjectAtRoot(root, "linked.json"); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("回测读取必须拒绝符号链接：%v", err)
	}
}
