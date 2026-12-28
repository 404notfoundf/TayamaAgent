package diagnose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/diagnose-agent/internal/testutil"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestCopySourcesRejectsOversizedConfig(t *testing.T) {
	repo := t.TempDir()
	testutil.Write(t, repo, "package.json", strings.Repeat("x", maxEvidenceFileBytes+1))
	testutil.InitRepo(t, repo)
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copySources(repo, run, nil); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大配置应被拒绝：%v", err)
	}
}

func TestCopySourcesRejectsConfigSymbolicLink(t *testing.T) {
	repo := t.TempDir()
	outside := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(outside, []byte(`{"secret":"outside"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "package.json")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	testutil.InitRepo(t, repo)
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copySources(repo, run, nil); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("符号链接配置应被拒绝：%v", err)
	}
}
