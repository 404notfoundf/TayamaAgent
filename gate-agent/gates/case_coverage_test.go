package gate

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
	casesDir := filepath.Join(filepath.Dir(file), "..", "..", "gate-agent", "cases")
	entries, err := os.ReadDir(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{
		"clean-increment": true, "high-semantic-error": true, "tool-failure": true,
		"historical-issue": true, "model-false-positive": true,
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
		var config gateCaseConfig
		if err := yaml.Unmarshal(data, &config); err != nil {
			t.Fatalf("%s 的 case.yml 无法解析：%v", entry.Name(), err)
		}
		if err := evaluation.ValidateBacktestCaseMetadata(
			config.BacktestCaseMetadata, gateCaseCategories); err != nil {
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
		for _, name := range []string{"base", "base/gates/registry.yml", "change", "origin.json"} {
			if _, err := os.Stat(filepath.Join(directory, filepath.FromSlash(name))); err != nil {
				t.Fatalf("%s 缺少固定回放包文件 %s：%v", entry.Name(), name, err)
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
