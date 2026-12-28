package evaluation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func TestBacktestComparison(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baseline.json")
	baseline := BacktestReport{
		Agent: "diagnose", Cases: []BacktestCaseResult{
			{Name: "fixed"}, {Name: "regressed", Passed: true}, {Name: "removed", Passed: true},
		},
	}
	if err := contracts.WriteJSON(path, baseline); err != nil {
		t.Fatal(err)
	}
	current := BacktestReport{
		Agent: "diagnose", Cases: []BacktestCaseResult{
			{Name: "fixed", Passed: true}, {Name: "regressed"}, {Name: "added", Passed: true},
		},
	}
	if err := AttachBacktestBaseline(&current, path); err != nil {
		t.Fatal(err)
	}
	if len(current.Compare.Fixed) != 1 || current.Compare.Fixed[0] != "fixed" ||
		len(current.Compare.Regressed) != 1 || current.Compare.Regressed[0] != "regressed" ||
		len(current.Compare.Added) != 1 || len(current.Compare.Removed) != 1 {
		t.Fatalf("前后差异不正确：%+v", current.Compare)
	}
}

func TestDatasetHashTracksCaseContents(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "case.yml"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := DatasetHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "case.yml"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := DatasetHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("数据集内容变化后哈希应变化")
	}
}

func TestBacktestIdentityRecordsVersionsAndConfig(t *testing.T) {
	report := BacktestReport{
		Agent: "diagnose", Mode: "real", DatasetHash: "dataset",
		ScorerVersion: BacktestScorerVersion,
		Runtime: map[string]any{
			"agent_version": "1.2.3", "rules_version": "rules-7",
			"skill_hash": strings.Repeat("a", 64),
		},
		Environment: BacktestEnvironment(),
	}
	AttachBacktestVersions(&report, "agent prompt", "grader prompt", []string{"--one"}, []string{"--grade"})
	if report.Versions.AgentVersion != "1.2.3" || report.Versions.RulesVersion != "rules-7" ||
		report.Versions.SkillVersion != "sha256:"+strings.Repeat("a", 64) ||
		report.Versions.PromptVersion == "" || report.Versions.GraderVersion != "scorer:3" ||
		report.Versions.GraderPromptVersion == "" || report.GitCommit == "" ||
		!strings.HasPrefix(report.ConfigHash, "sha256:") ||
		report.Environment["config_hash"] != report.ConfigHash ||
		report.Environment["adapter_args_sha256"] == report.Environment["grader_args_sha256"] {
		t.Fatalf("回测版本与配置身份不完整：%+v", report)
	}
	firstHash := report.ConfigHash
	report.Environment["timeout_seconds"] = 300.0
	AttachBacktestVersions(&report, "agent prompt", "grader prompt", []string{"--one"}, []string{"--grade"})
	if report.ConfigHash == firstHash {
		t.Fatal("超时配置变化后配置哈希应变化")
	}
	firstHash = report.ConfigHash
	AttachBacktestVersions(&report, "changed prompt", "grader prompt", []string{"--one"}, []string{"--grade"})
	if report.ConfigHash == firstHash {
		t.Fatal("提示词变化后配置哈希应变化")
	}
}
