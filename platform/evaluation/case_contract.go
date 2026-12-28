package evaluation

import (
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

const (
	CaseProvenanceReal      = "real"
	CaseProvenanceSynthetic = "synthetic"
	DefaultCaseBudgetUSD    = 1.0
)

type BacktestCaseOrigin struct {
	Repository string `json:"repository" yaml:"repository"`
	Revision   string `json:"revision" yaml:"revision"`
	CapturedAt string `json:"captured_at" yaml:"captured_at"`
	Reference  string `json:"reference" yaml:"reference"`
	Method     string `json:"method" yaml:"method"`
}

type BacktestCaseMetadata struct {
	Provenance string             `json:"provenance" yaml:"provenance"`
	Category   string             `json:"category" yaml:"category"`
	Origin     BacktestCaseOrigin `json:"origin" yaml:"origin"`
	BudgetUSD  *float64           `json:"budget_usd" yaml:"budget_usd"`
}

func ValidateBacktestCaseMetadata(metadata BacktestCaseMetadata, categories map[string]bool) error {
	if metadata.Provenance != CaseProvenanceReal &&
		metadata.Provenance != CaseProvenanceSynthetic {
		return contracts.Errorf("Case provenance 必须是 real 或 synthetic")
	}
	category := strings.TrimSpace(metadata.Category)
	if category == "" {
		return contracts.Errorf("Case 缺少 category")
	}
	if !categories[category] {
		return contracts.Errorf("Case category 不属于当前 Agent：%s", category)
	}
	if metadata.BudgetUSD == nil || *metadata.BudgetUSD <= 0 {
		return contracts.Errorf("Case 的 budget_usd 必须大于 0")
	}
	if metadata.Provenance == CaseProvenanceSynthetic {
		return nil
	}
	origin := metadata.Origin
	for name, value := range map[string]string{
		"repository": origin.Repository, "revision": origin.Revision,
		"captured_at": origin.CapturedAt, "reference": origin.Reference,
		"method": origin.Method,
	} {
		if strings.TrimSpace(value) == "" {
			return contracts.Errorf("真实 Case 缺少 origin.%s", name)
		}
	}
	if _, err := time.Parse(time.RFC3339, origin.CapturedAt); err != nil {
		return contracts.Errorf("真实 Case 的 origin.captured_at 必须是 RFC3339 时间：%v", err)
	}
	return nil
}

func CheckBacktestCaseBudget(cost AdapterCost, budget *float64) (bool, error) {
	if budget == nil {
		return false, nil
	}
	if !strings.EqualFold(cost.Currency, "USD") {
		return false, contracts.Errorf("Case 预算只支持 USD，适配器返回 %s", cost.Currency)
	}
	if cost.Amount < 0 {
		return false, contracts.Errorf("Case 成本不能为负数")
	}
	return cost.Amount > *budget, nil
}
