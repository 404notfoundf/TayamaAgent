package evaluation

import (
	"fmt"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	BacktestScoreZero         = 0.0
	BacktestScoreQuarter      = 0.25
	BacktestScoreHalf         = 0.5
	BacktestScoreThreeQuarter = 0.75
	BacktestScoreOne          = 1.0
)

type BacktestRubric struct {
	Version        string                    `json:"version" yaml:"version"`
	ConfirmedBy    string                    `json:"confirmed_by" yaml:"confirmed_by"`
	ExpectedAnswer string                    `json:"expected_answer" yaml:"expected_answer"`
	EvidenceRefs   []string                  `json:"evidence_refs" yaml:"evidence_refs"`
	Criteria       []BacktestRubricCriterion `json:"criteria" yaml:"criteria"`
}

type BacktestRubricCriterion struct {
	ID          string  `json:"id" yaml:"id"`
	Description string  `json:"description" yaml:"description"`
	Weight      float64 `json:"weight" yaml:"weight"`
}

type GraderCriterionResult struct {
	ID     string  `json:"id"`
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}

type GraderResponse struct {
	Criteria     []GraderCriterionResult `json:"criteria"`
	EvidenceRefs []string                `json:"evidence_refs"`
	Model        AdapterModel            `json:"model"`
	Cost         AdapterCost             `json:"cost"`
}

type GraderExecution struct {
	Outcome    string
	Reason     string
	Response   GraderResponse
	DurationMS int64
}

type BacktestCriterionScore struct {
	ID     string  `json:"id"`
	Weight float64 `json:"weight"`
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}

type BacktestScore struct {
	Level        float64                  `json:"level"`
	Reason       string                   `json:"reason"`
	Criteria     []BacktestCriterionScore `json:"criteria"`
	EvidenceRefs []string                 `json:"evidence_refs"`
}

func ValidBacktestScore(score float64) bool {
	return score == BacktestScoreZero ||
		score == BacktestScoreQuarter ||
		score == BacktestScoreHalf ||
		score == BacktestScoreThreeQuarter ||
		score == BacktestScoreOne
}

func ValidateBacktestRubric(rubric BacktestRubric) error {
	if strings.TrimSpace(rubric.Version) == "" {
		return contracts.Errorf("Case 缺少 rubric.version")
	}
	if strings.TrimSpace(rubric.ConfirmedBy) == "" {
		return contracts.Errorf("Case 缺少 rubric.confirmed_by")
	}
	if strings.TrimSpace(rubric.ExpectedAnswer) == "" {
		return contracts.Errorf("Case 缺少 rubric.expected_answer")
	}
	if len(rubric.EvidenceRefs) == 0 {
		return contracts.Errorf("Case 缺少 rubric.evidence_refs")
	}
	if len(rubric.Criteria) == 0 {
		return contracts.Errorf("Case 缺少 rubric.criteria")
	}
	ids := map[string]bool{}
	for _, item := range rubric.Criteria {
		id := strings.TrimSpace(item.ID)
		if id == "" || ids[id] {
			return contracts.Errorf("rubric 评分项 id 为空或重复")
		}
		if strings.TrimSpace(item.Description) == "" {
			return contracts.Errorf("rubric 评分项 %s 缺少 description", id)
		}
		if item.Weight <= 0 {
			return contracts.Errorf("rubric 评分项 %s 的 weight 必须大于 0", id)
		}
		ids[id] = true
	}
	return nil
}

func EvaluateGraderResponse(response GraderResponse, rubric BacktestRubric) (BacktestScore, error) {
	result := BacktestScore{EvidenceRefs: append([]string{}, response.EvidenceRefs...)}
	if err := ValidateBacktestRubric(rubric); err != nil {
		return result, err
	}
	if len(response.EvidenceRefs) == 0 {
		return result, contracts.Errorf("评分器没有引用 Case 证据")
	}
	byID := map[string]GraderCriterionResult{}
	for _, item := range response.Criteria {
		id := strings.TrimSpace(item.ID)
		if id == "" || byID[id].ID != "" {
			return result, contracts.Errorf("评分器返回了空或重复的评分项")
		}
		if !ValidBacktestScore(item.Score) {
			return result, contracts.Errorf("评分项 %s 的分数不是 0/0.25/0.5/0.75/1", id)
		}
		if strings.TrimSpace(item.Reason) == "" {
			return result, contracts.Errorf("评分项 %s 缺少评分理由", id)
		}
		byID[id] = item
	}
	totalWeight, weighted, reasons := 0.0, 0.0, []string{}
	for _, criterion := range rubric.Criteria {
		item, exists := byID[criterion.ID]
		if !exists {
			return result, contracts.Errorf("评分器缺少评分项 %s", criterion.ID)
		}
		totalWeight += criterion.Weight
		weighted += criterion.Weight * item.Score
		reasons = append(reasons, fmt.Sprintf("%s：%s", criterion.ID, strings.TrimSpace(item.Reason)))
		result.Criteria = append(result.Criteria, BacktestCriterionScore{
			ID: criterion.ID, Weight: criterion.Weight,
			Score: item.Score, Reason: strings.TrimSpace(item.Reason),
		})
		delete(byID, criterion.ID)
	}
	if len(byID) > 0 {
		return result, contracts.Errorf("评分器返回了 rubric 中不存在的评分项")
	}
	result.Level = quantizeRubricScore(weighted / totalWeight)
	result.Reason = strings.Join(reasons, "；")
	return result, nil
}

func quantizeRubricScore(score float64) float64 {
	switch {
	case score < 0.125:
		return BacktestScoreZero
	case score < 0.375:
		return BacktestScoreQuarter
	case score < 0.625:
		return BacktestScoreHalf
	case score < 0.875:
		return BacktestScoreThreeQuarter
	default:
		return BacktestScoreOne
	}
}

func CombineAdapterCosts(first, second AdapterCost) (AdapterCost, error) {
	if !strings.EqualFold(first.Currency, second.Currency) {
		return AdapterCost{}, contracts.Errorf("待合并调用的成本币种不一致")
	}
	if first.Amount < 0 || second.Amount < 0 {
		return AdapterCost{}, contracts.Errorf("成本不能为负数")
	}
	combined := AdapterCost{
		Amount: first.Amount + second.Amount, Currency: strings.ToUpper(first.Currency),
		Known:  first.CostKnown() && second.CostKnown(),
		Source: combineAdapterCostSource(first.Source, second.Source),
	}
	if !combined.CostKnown() {
		combined.Amount = 0
	}
	combined.Usage = combineAdapterUsage(first.Usage, second.Usage)
	return combined, nil
}

func combineAdapterCostSource(sources ...string) string {
	parts := []string{}
	seen := map[string]bool{}
	for _, source := range sources {
		for _, part := range strings.Split(source, "+") {
			part = strings.TrimSpace(part)
			if part == "" || seen[part] {
				continue
			}
			seen[part] = true
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "+")
}

func combineAdapterUsage(first, second *AdapterUsage) *AdapterUsage {
	if first == nil && second == nil {
		return nil
	}
	combined := &AdapterUsage{}
	for _, usage := range []*AdapterUsage{first, second} {
		if usage == nil {
			continue
		}
		combined.InputTokens += usage.InputTokens
		combined.OutputTokens += usage.OutputTokens
		combined.CacheReadTokens += usage.CacheReadTokens
		combined.CacheWriteTokens += usage.CacheWriteTokens
		combined.ReasoningTokens += usage.ReasoningTokens
		combined.TotalTokens += usage.TotalTokens
		combined.ToolCalls += usage.ToolCalls
		for _, name := range usage.ToolNames {
			if !containsString(combined.ToolNames, name) {
				combined.ToolNames = append(combined.ToolNames, name)
			}
		}
		if combined.SessionID == "" {
			combined.SessionID = usage.SessionID
		}
		if combined.RequestID == "" {
			combined.RequestID = usage.RequestID
		}
	}
	return combined
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
