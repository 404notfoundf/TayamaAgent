package evaluation

import "testing"

func TestValidateBacktestCaseMetadata(t *testing.T) {
	budget := 1.0
	categories := map[string]bool{"clean-increment": true}
	valid := BacktestCaseMetadata{
		Provenance: CaseProvenanceReal,
		Category:   "clean-increment",
		Origin: BacktestCaseOrigin{
			Repository: "repo", Revision: "abc123",
			CapturedAt: "2026-12-24T10:00:00+08:00",
			Reference:  "commit abc123", Method: "fixed snapshot",
		},
		BudgetUSD: &budget,
	}
	if err := ValidateBacktestCaseMetadata(valid, categories); err != nil {
		t.Fatalf("有效真实 Case 被拒绝：%v", err)
	}

	for name, mutate := range map[string]func(*BacktestCaseMetadata){
		"无来源类型": func(value *BacktestCaseMetadata) { value.Provenance = "" },
		"无类别":   func(value *BacktestCaseMetadata) { value.Category = "" },
		"无版本":   func(value *BacktestCaseMetadata) { value.Origin.Revision = "" },
		"无预算":   func(value *BacktestCaseMetadata) { value.BudgetUSD = nil },
		"时间无效":  func(value *BacktestCaseMetadata) { value.Origin.CapturedAt = "today" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			mutate(&candidate)
			if err := ValidateBacktestCaseMetadata(candidate, categories); err == nil {
				t.Fatal("无效真实 Case 应被拒绝")
			}
		})
	}

	synthetic := BacktestCaseMetadata{
		Provenance: CaseProvenanceSynthetic, Category: "clean-increment", BudgetUSD: &budget,
	}
	if err := ValidateBacktestCaseMetadata(synthetic, categories); err != nil {
		t.Fatalf("合成程序样例应允许没有真实来源和预算：%v", err)
	}
}

func TestCheckBacktestCaseBudget(t *testing.T) {
	budget := 0.5
	if exceeded, err := CheckBacktestCaseBudget(AdapterCost{Amount: 0.5, Currency: "USD", Known: true}, &budget); err != nil || exceeded {
		t.Fatalf("恰好等于预算不应超限：exceeded=%v err=%v", exceeded, err)
	}
	if exceeded, err := CheckBacktestCaseBudget(AdapterCost{Amount: 0.51, Currency: "USD", Known: true}, &budget); err != nil || !exceeded {
		t.Fatalf("超过预算应被识别：exceeded=%v err=%v", exceeded, err)
	}
	if _, err := CheckBacktestCaseBudget(AdapterCost{Amount: 1, Currency: "CNY", Known: true}, &budget); err == nil {
		t.Fatal("非 USD 预算应被拒绝")
	}
	if exceeded, err := CheckBacktestCaseBudget(
		AdapterCost{
			Amount: 0, Currency: "USD", Known: false,
			Source: RunnerResponseSource,
		}, &budget,
	); err == nil || exceeded {
		t.Fatalf("未知成本必须拒绝验证 Case 美元预算：exceeded=%v err=%v", exceeded, err)
	}
}

func TestTrustedCursorUnknownCost(t *testing.T) {
	valid := AdapterCost{
		Amount: 0, Currency: "USD", Known: false,
		Source: CursorTelemetrySource,
		Usage: &AdapterUsage{
			InputTokens: 80, OutputTokens: 20, TotalTokens: 100,
			SessionID: "session-1", RequestID: "request-1",
		},
	}
	if !TrustedCursorUnknownCost(valid) {
		t.Fatal("有效 Cursor Token 遥测应被识别为可信未知成本")
	}
	for name, mutate := range map[string]func(*AdapterCost){
		"legacy runner": func(cost *AdapterCost) {
			cost.Source = RunnerResponseSource
		},
		"known cost": func(cost *AdapterCost) {
			cost.Known = true
		},
		"nonzero amount": func(cost *AdapterCost) {
			cost.Amount = 0.01
		},
		"non USD": func(cost *AdapterCost) {
			cost.Currency = "CNY"
		},
		"missing usage": func(cost *AdapterCost) {
			cost.Usage = nil
		},
		"missing session": func(cost *AdapterCost) {
			cost.Usage.SessionID = ""
		},
		"zero total": func(cost *AdapterCost) {
			cost.Usage.TotalTokens = 0
		},
		"no input or output": func(cost *AdapterCost) {
			cost.Usage.InputTokens = 0
			cost.Usage.OutputTokens = 0
			cost.Usage.CacheReadTokens = 100
		},
		"invalid total": func(cost *AdapterCost) {
			cost.Usage.TotalTokens = 50
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			usage := *valid.Usage
			candidate.Usage = &usage
			mutate(&candidate)
			if TrustedCursorUnknownCost(candidate) {
				t.Fatalf("无效遥测不应获得预算豁免：%+v", candidate)
			}
		})
	}
}

func TestExemptCaseUSDBudgetForTrustedCursor(t *testing.T) {
	cost := &AdapterCost{
		Amount: 0, Currency: "USD", Known: false,
		Source: CursorTelemetrySource,
		Usage: &AdapterUsage{
			InputTokens: 80, OutputTokens: 20, TotalTokens: 100,
			SessionID: "session-1", RequestID: "request-1",
		},
	}
	if !ExemptCaseUSDBudgetForTrustedCursor(cost, nil, 1000) {
		t.Fatal("正 Token 预算下应豁免可信 Cursor 的 Case 美元预算")
	}
	if ExemptCaseUSDBudgetForTrustedCursor(cost, nil, 0) {
		t.Fatal("没有 Token 预算时不得豁免 Case 美元预算")
	}
	usdBudget := 1.0
	if ExemptCaseUSDBudgetForTrustedCursor(cost, &usdBudget, 1000) {
		t.Fatal("显式 USD 预算不得被 Token 预算豁免")
	}
}
