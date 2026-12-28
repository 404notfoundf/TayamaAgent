package diagnose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/diagnose-agent/internal/testutil"
	agentruntime "tayamaagent.local/platform/runtime"
)

func TestCollectedSourceConfigAndDiffRedactCredentials(t *testing.T) {
	repo := t.TempDir()
	testutil.Write(t, repo, "src/app.py", "print('safe')\n")
	testutil.Write(t, repo, "package.json", `{"api_key":"config-secret-value"}`)
	testutil.InitRepo(t, repo)
	testutil.Write(t, repo, "src/app.py",
		"api_key = \"source-secret-value\"\npassword = os.getenv(\"PASSWORD\")\n")
	run, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copySources(repo, run, []sourceItem{{File: "src/app.py", Line: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, warnings := recentDiff(repo, run); len(warnings) != 0 {
		t.Fatalf("采集最近 diff 失败：%v", warnings)
	}
	for name, path := range map[string]string{
		"source": filepath.Join(run.Evidence, "source", "src", "app.py.txt"),
		"config": filepath.Join(run.Evidence, "config", "package.json"),
		"diff":   filepath.Join(run.Evidence, "recent.diff"),
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("缺少 %s 证据：%v", name, err)
		}
		text := string(body)
		if strings.Contains(text, "source-secret-value") ||
			strings.Contains(text, "config-secret-value") ||
			!strings.Contains(text, "[REDACTED]") {
			t.Fatalf("%s 证据未正确脱敏：%s", name, text)
		}
	}
	source, err := os.ReadFile(filepath.Join(run.Evidence, "source", "src", "app.py.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), `os.getenv("PASSWORD")`) {
		t.Fatalf("环境变量引用不应被误判为明文：%s", source)
	}
}
