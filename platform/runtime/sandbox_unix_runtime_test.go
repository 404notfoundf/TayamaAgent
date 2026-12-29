//go:build linux

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnixSandboxRunsExactToolOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	tool := filepath.Join(root, "tools", "sandbox-check")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(tool), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf sandbox-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	command := `"` + tool + `"; code=$?; if [ $code -ne 0 ]; then ` +
		`/bin/ls -la "` + tool + `"; /bin/od -An -tx1 -N32 "` + tool + `"; fi; exit $code`
	result := RunCommandIsolated(command, workspace, 10)
	if result.NotStarted != "" || result.TimedOut || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("精确挂载的外部工具无法运行：%+v", result)
	}
	if strings.TrimSpace(result.Output) != "sandbox-ok" {
		t.Fatalf("隔离工具输出不正确：%+v", result)
	}
}
