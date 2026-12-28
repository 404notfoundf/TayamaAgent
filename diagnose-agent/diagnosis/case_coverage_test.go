package diagnose

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
	evaluation "tayamaagent.local/platform/evaluation"
)

func TestRealCaseCoverage(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	casesDir := filepath.Join(filepath.Dir(file), "..", "..", "diagnose-agent", "cases")
	entries, err := os.ReadDir(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{
		"reproducible-failure": true, "logs-only": true, "command-missing": true,
		"rule-misjudgment": true, "model-wrong-conclusion": true,
	}
	realCount := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		directory := filepath.Join(casesDir, entry.Name())
		if err := contracts.VerifyIntegrityManifest(directory); err != nil {
			t.Fatalf("%s 的完整性清单无效：%v", entry.Name(), err)
		}
		data, err := os.ReadFile(filepath.Join(directory, "case.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "??") {
			t.Fatalf("%s 的 case.yml 含连续问号，疑似非 UTF-8 转换损坏", entry.Name())
		}
		var config diagnoseCaseConfig
		if err := yaml.Unmarshal(data, &config); err != nil {
			t.Fatalf("%s 的 case.yml 无法解析：%v", entry.Name(), err)
		}
		if err := evaluation.ValidateBacktestCaseMetadata(
			config.BacktestCaseMetadata, diagnoseCaseCategories); err != nil {
			t.Fatalf("%s：%v", entry.Name(), err)
		}
		if err := evaluation.ValidateBacktestRubric(config.Rubric); err != nil {
			t.Fatalf("%s：%v", entry.Name(), err)
		}
		if !contracts.ValidRunStatus(config.Expect.Status) {
			t.Fatalf("%s 的允许状态无效：%q", entry.Name(), config.Expect.Status)
		}
		if config.Provenance != evaluation.CaseProvenanceReal {
			continue
		}
		if _, ok := required[config.Category]; ok {
			delete(required, config.Category)
		}
		realCount++
		if _, err := os.Stat(filepath.Join(directory, "repo")); err != nil {
			t.Fatalf("%s 缺少固定 repo 回放包：%v", entry.Name(), err)
		}
		if config.Command == "" && len(config.LogPaths) == 0 {
			t.Fatalf("%s 既没有命令也没有固定日志", entry.Name())
		}
		for _, logPath := range config.LogPaths {
			if _, err := os.Stat(filepath.Join(directory, "repo", filepath.FromSlash(logPath))); err != nil {
				t.Fatalf("%s 的日志不存在 %s：%v", entry.Name(), logPath, err)
			}
		}
		origin, err := contracts.ReadObject(filepath.Join(directory, "origin.json"))
		if err != nil || contracts.String(origin, "repository") == "" ||
			contracts.String(origin, "revision") == "" {
			t.Fatalf("%s 的来源记录不完整：%v", entry.Name(), err)
		}
		originBody, err := os.ReadFile(filepath.Join(directory, "origin.json"))
		if err != nil || strings.Contains(string(originBody), "??") {
			t.Fatalf("%s 的 origin.json 疑似编码损坏", entry.Name())
		}
	}
	if realCount < 5 {
		t.Fatalf("真实 Case 只有 %d 个，至少需要 5 个", realCount)
	}
	if len(required) > 0 {
		t.Fatalf("真实/合成 Case 总集缺少类别：%v", required)
	}
}
