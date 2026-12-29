package gate

import (
	"strings"
	"testing"
)

func TestGateFindingMatchesContainsGroups(t *testing.T) {
	actual := map[string]any{
		"severity": "HIGH",
		"file":     "git_sync.py",
		"summary":  "双端均新增复习记录时，更新的远程复习状态无法覆盖本地旧状态",
	}
	expected := gateExpectedFinding{
		Severity: "HIGH",
		File:     "git_sync.py",
		ContainsGroups: [][]string{
			{"远端", "远程"},
			{"较新", "更新", "覆盖"},
		},
	}
	if !gateFindingMatches(actual, expected) {
		t.Fatal("真实模型使用的同义表达应命中目标 finding")
	}

	expected.ContainsGroups[1] = []string{"较新"}
	if gateFindingMatches(actual, expected) {
		t.Fatal("任一关键词组未命中时不应把 finding 记为目标命中")
	}
}

func TestValidateGateExpectedFindingRejectsEmptyKeywords(t *testing.T) {
	tests := []gateExpectedFinding{
		{Contains: []string{" "}},
		{ContainsGroups: [][]string{{}}},
		{ContainsGroups: [][]string{{"远端", "\t"}}},
	}
	for _, expected := range tests {
		if err := validateGateExpectedFinding(expected); err == nil ||
			!strings.Contains(err.Error(), "空") {
			t.Fatalf("空关键词应使 Case 无效：%+v, err=%v", expected, err)
		}
	}
}
