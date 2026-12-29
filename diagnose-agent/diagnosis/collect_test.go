package diagnose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentruntime "tayamaagent.local/platform/runtime"
)

func TestCopyLogsRejectsOversizedFile(t *testing.T) {
	repo := t.TempDir()
	record, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "oversized.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxLogFileBytes+1); err != nil {
		t.Fatal(err)
	}

	texts, warnings, err := copyLogs(repo, record, []string{"oversized.log"})
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "大小上限") {
		t.Fatalf("超限日志应被拒绝并记录警告：texts=%d warnings=%v", len(texts), warnings)
	}
}
