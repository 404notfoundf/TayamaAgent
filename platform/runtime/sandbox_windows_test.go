//go:build windows

package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func TestToolACLLockUsesCacheRoot(t *testing.T) {
	cache := t.TempDir()
	t.Setenv(contracts.CacheDirEnv, cache)
	if err := withToolACLLock(filepath.Join(t.TempDir(), "tool"), func() error {
		locks, err := filepath.Glob(filepath.Join(cache, "locks", "acl", "*.lock"))
		if err != nil {
			return err
		}
		if len(locks) != 1 {
			t.Fatalf("ACL 锁未位于统一缓存根目录：%v", locks)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedCommandWritesWorkspaceAndCannotEscape(t *testing.T) {
	workspace := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAYAMA_ISOLATION_SECRET", "must-not-leak")

	inside := RunCommandIsolated(`echo isolated>inside.txt`, workspace, 10)
	if inside.NotStarted != "" || inside.ExitCode == nil || *inside.ExitCode != 0 {
		t.Fatalf("workspace command failed: %+v", inside)
	}
	content, err := os.ReadFile(filepath.Join(workspace, "inside.txt"))
	if err != nil || !strings.Contains(string(content), "isolated") {
		t.Fatalf("workspace output was not written: %q, %v", content, err)
	}

	escaped := RunCommandIsolated(`echo changed>"`+outside+`"`, workspace, 10)
	if escaped.NotStarted == "" && (escaped.ExitCode == nil || *escaped.ExitCode == 0) {
		t.Fatalf("outside write unexpectedly succeeded: %+v", escaped)
	}
	content, err = os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "original" {
		t.Fatalf("outside file was modified: %q", content)
	}

	environment := RunCommandIsolated(`echo %TAYAMA_ISOLATION_SECRET%`, workspace, 10)
	if environment.NotStarted != "" || strings.Contains(environment.Output, "must-not-leak") {
		t.Fatalf("parent environment leaked into isolated command: %+v", environment)
	}
}

func TestIsolatedCommandRunsExternalTool(t *testing.T) {
	python, err := exec.LookPath("python")
	if err != nil {
		t.Skip("Python is not installed")
	}
	result := RunCommandIsolated(`"`+python+`" -c "print(123)"`, t.TempDir(), 10)
	if result.NotStarted != "" && strings.Contains(result.NotStarted, "无法提供隔离执行") {
		t.Skipf("外部工具目录不允许向临时 AppContainer 授予只读权限：%s", result.NotStarted)
	}
	if result.NotStarted != "" || result.ExitCode == nil || *result.ExitCode != 0 ||
		!strings.Contains(result.Output, "123") {
		t.Fatalf("external tool failed in isolation: %+v", result)
	}
}

func TestGateToolCapabilityIsStableAndGrantable(t *testing.T) {
	first, firstName, err := gateToolCapability()
	if err != nil {
		t.Fatal(err)
	}
	second, secondName, err := gateToolCapability()
	if err != nil {
		t.Fatal(err)
	}
	if firstName == "" || firstName != secondName || !first.Equals(second) {
		t.Fatalf("tool capability is not stable: %q %q", firstName, secondName)
	}
	root := t.TempDir()
	if err := ensureToolCapabilityAccess(root, firstName); err != nil {
		t.Fatal(err)
	}
	if !toolCapabilityAccessGranted(root, firstName) {
		t.Fatal("tool capability grant was not visible on the tool root")
	}
	if err := ensureToolCapabilityAccess(root, firstName); err != nil {
		t.Fatalf("reusing the capability grant failed: %v", err)
	}
}

func TestToolMirrorKeepsOnlyRequiredRuntimeTrees(t *testing.T) {
	if !skipToolPath("Lib/test", true, "python") {
		t.Fatal("Python test suite should not be copied into the runtime mirror")
	}
	if skipToolPath("Lib/site-packages/app", true, "python") {
		t.Fatal("Python site-packages must remain available")
	}
	if !skipToolPath("node_modules/unrelated", true, "npm") {
		t.Fatal("unrelated global Node packages should not be copied")
	}
	if skipToolPath("node_modules/npm", true, "npm") {
		t.Fatal("npm package is required by the npm shim")
	}
}

func TestRewriteCommandExecutablePreservesArguments(t *testing.T) {
	executable := `C:\cache\tool\python.exe`
	if got := rewriteCommandExecutable(`python -m pytest -q`, executable); got != `"C:\cache\tool\python.exe" -m pytest -q` {
		t.Fatalf("bare executable was not rewritten: %s", got)
	}
	if got := rewriteCommandExecutable(`"D:\python\python.exe" -V`, executable); got != `"C:\cache\tool\python.exe" -V` {
		t.Fatalf("quoted executable was not rewritten: %s", got)
	}
}

func TestCleanupToolStagesOnlyRemovesMatchingStages(t *testing.T) {
	root := t.TempDir()
	matching := filepath.Join(root, ".abc-stage-leftover")
	unrelated := filepath.Join(root, ".other-stage-active")
	for _, directory := range []string{matching, unrelated} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanupToolStages(root, ".abc-stage-"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(matching); !os.IsNotExist(err) {
		t.Fatalf("matching stage was not removed: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated stage was removed: %v", err)
	}
}
