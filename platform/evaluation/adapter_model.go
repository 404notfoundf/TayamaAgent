package evaluation

import (
	"fmt"
	"os"
	"strings"
	"unicode"
)

const (
	agentModelEnvironment   = "TAYAMA_AGENT_MODEL"
	advisorModelEnvironment = "TAYAMA_ADVISOR_MODEL"
)

func adapterRequestedModelEnvironment(agent string) string {
	normalizedAgent := strings.ToLower(strings.TrimSpace(agent))
	if normalizedAgent == "advisor" || strings.HasSuffix(normalizedAgent, "-advisor") {
		return advisorModelEnvironment
	}
	return agentModelEnvironment
}

// adapterRequestedModelSetting resolves the pinned model sent to the Runner.
// An explicit request value takes precedence over the role-specific process
// environment shared by the bundled Runner adapters.
func adapterRequestedModelSetting(request AdapterRequest) (string, string) {
	name := adapterRequestedModelEnvironment(request.Agent)
	model := strings.TrimSpace(request.RequestedModel)
	if model == "" {
		model = strings.TrimSpace(os.Getenv(name))
	}
	return name, model
}

func requestedAdapterModelProblem(model AdapterModel, requested string) string {
	requested = strings.TrimSpace(requested)
	if requested == "" || requestedModelMatches(requested, model) {
		return ""
	}
	return fmt.Sprintf(
		"Runner 实际模型 %q 与请求模型 %q 不一致",
		strings.TrimSpace(model.Name), requested,
	)
}

func requestedModelMatches(requested string, model AdapterModel) bool {
	wanted := normalizeRequestedModelIdentity(requested)
	if wanted == "" {
		return true
	}
	candidates := []string{model.Name}
	name := strings.TrimSpace(model.Name)
	if provider := strings.TrimSpace(model.Provider); provider != "" && name != "" {
		candidates = append(candidates, provider+"/"+name)
	}
	for _, candidate := range candidates {
		if wanted == normalizeRequestedModelIdentity(candidate) {
			return true
		}
	}
	return false
}

// normalizeRequestedModelIdentity treats case and runs of spaces/hyphens as
// equivalent while preserving every other character so distinct model aliases
// such as gpt-6.3 and gpt-63 cannot match.
func normalizeRequestedModelIdentity(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var normalized strings.Builder
	separator := false
	for _, character := range value {
		if unicode.IsSpace(character) || character == '-' {
			if !separator {
				normalized.WriteByte('-')
				separator = true
			}
			continue
		}
		separator = false
		normalized.WriteRune(character)
	}
	return normalized.String()
}
