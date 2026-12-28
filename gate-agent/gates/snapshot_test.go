package gate

import (
	"os"
	"strings"
	"testing"

	"tayamaagent.local/gate-agent/internal/testutil"
)

func TestCaptureStableWorkspaceRejectsConcurrentChange(t *testing.T) {
	repo := t.TempDir()
	target := testutil.Write(t, repo, "value.txt", "before\n")
	testutil.InitRepo(t, repo)
	base := strings.TrimSpace(testutil.Git(t, repo, "rev-parse", "HEAD"))

	_, err := captureStableWorkspace(repo, base, func(snapshot workspaceSnapshot) error {
		if snapshot.fingerprint == "" || snapshot.head == "" {
			t.Fatal("快照身份不完整")
		}
		return os.WriteFile(target, []byte("after\n"), 0o644)
	})
	if err == nil || !strings.Contains(err.Error(), "快照采集期间发生变化") {
		t.Fatalf("采集期间修改工作区必须拒绝快照：%v", err)
	}
}
