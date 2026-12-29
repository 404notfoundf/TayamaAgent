package gate

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/harness"
)

type advisorRisk struct {
	trigger string
	terms   []string
}

var gateAdvisorRisks = []advisorRisk{
	{
		trigger: "transaction",
		terms: []string{
			"transaction", "transact", "commit", "rollback", "事务", "回滚",
		},
	},
	{
		trigger: "idempotency",
		terms: []string{
			"idempotent", "idempotency", "deduplicate", "dedupe", "unique constraint", "幂等", "唯一约束",
		},
	},
	{
		trigger: "money",
		terms: []string{
			"amount", "price", "discount", "currency", "payment", "charge", "balance",
			"金额", "价格", "折扣", "支付", "余额",
		},
	},
	{
		trigger: "authorization",
		terms: []string{
			"authentication", "authorization", "auth", "permission", "rbac", "oauth", "jwt", "acl",
			"鉴权", "权限", "认证", "授权", "越权",
		},
	},
}

func gateAdvisorPolicy(
	scope map[string]any,
	patch string,
	requested bool,
) harness.AdvisorPolicy {
	changed := advisorChangeText(scope, patch)
	triggers := []string{}
	for _, risk := range gateAdvisorRisks {
		for _, term := range risk.terms {
			if containsAdvisorTerm(changed, term) {
				triggers = append(triggers, risk.trigger)
				break
			}
		}
	}
	if requested {
		triggers = append(triggers, "user_requested")
	}
	return harness.AdvisorPolicy{
		Allowed:  []string{"arch-review", "security-audit"},
		Triggers: triggers,
	}
}

func advisorChangeText(scope map[string]any, patch string) string {
	parts := []string{}
	for _, name := range contracts.StringSlice(scope["files"]) {
		if name = reviewPath(name); advisorAutomaticRiskFile(name) {
			parts = append(parts, name)
		}
	}
	for name, hunks := range parseReviewPatch(patch) {
		if name = reviewPath(name); !advisorAutomaticRiskFile(name) {
			continue
		}
		parts = append(parts, name)
		for _, hunk := range hunks {
			for _, row := range hunk.Rows {
				if row.Kind == '+' || row.Kind == '-' {
					parts = append(parts, row.Text)
				}
			}
		}
	}
	return strings.ToLower(separateAdvisorCamelCase(strings.Join(parts, "\n")))
}

func advisorAutomaticRiskFile(name string) bool {
	name = strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(name))))
	name = strings.TrimPrefix(name, "./")
	if name == "" || name == "." ||
		strings.HasPrefix(name, "docs/") || strings.HasPrefix(name, "doc/") {
		return false
	}
	switch filepath.Ext(name) {
	case ".md", ".markdown", ".rst", ".txt", ".adoc":
		return false
	}
	switch filepath.Base(name) {
	case "readme", "changelog", "changes", "license", "copying", "contributing":
		return false
	}
	return true
}

func separateAdvisorCamelCase(text string) string {
	var body strings.Builder
	characters := []rune(text)
	for index, character := range characters {
		previousLower := index > 0 && (unicode.IsLower(characters[index-1]) || unicode.IsDigit(characters[index-1]))
		acronymEnd := index > 0 && index+1 < len(characters) &&
			unicode.IsUpper(characters[index-1]) && unicode.IsUpper(character) &&
			unicode.IsLower(characters[index+1])
		if unicode.IsUpper(character) && (previousLower || acronymEnd) {
			body.WriteByte(' ')
		}
		body.WriteRune(character)
	}
	return body.String()
}

func containsAdvisorTerm(text, term string) bool {
	term = strings.ToLower(term)
	if term == "" {
		return false
	}
	if strings.IndexFunc(term, func(character rune) bool { return character >= utf8.RuneSelf }) >= 0 {
		return strings.Contains(text, term)
	}
	for offset := 0; offset < len(text); {
		index := strings.Index(text[offset:], term)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(term)
		if (start == 0 || !asciiAdvisorWord(text[start-1])) &&
			(end == len(text) || !asciiAdvisorWord(text[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

func asciiAdvisorWord(character byte) bool {
	return character >= 'a' && character <= 'z' ||
		character >= '0' && character <= '9'
}
