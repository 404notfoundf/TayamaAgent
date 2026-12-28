package evaluation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"runtime/debug"
	"strings"
)

type BacktestVersions struct {
	AgentVersion        string `json:"agent_version"`
	RulesVersion        string `json:"rules_version"`
	SkillVersion        string `json:"skill_version"`
	PromptVersion       string `json:"prompt_version"`
	GraderVersion       string `json:"grader_version"`
	GraderPromptVersion string `json:"grader_prompt_version"`
}

func ContentVersion(text string) string {
	digest := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(digest[:])
}

// AttachBacktestVersions freezes stable identities before the report leaves the process.
func AttachBacktestVersions(report *BacktestReport, prompt, graderPrompt string, runnerArgs, graderArgs []string) {
	if report.Environment == nil {
		report.Environment = map[string]any{}
	}
	commit, modified := codeRevision()
	report.GitCommit = commit
	report.Versions = BacktestVersions{
		AgentVersion:        runtimeString(report.Runtime, "agent_version"),
		RulesVersion:        runtimeString(report.Runtime, "rules_version"),
		SkillVersion:        versionValue(runtimeString(report.Runtime, "skill_hash")),
		PromptVersion:       ContentVersion(prompt),
		GraderVersion:       "scorer:" + BacktestScorerVersion,
		GraderPromptVersion: ContentVersion(graderPrompt),
	}
	report.Environment["git_commit"] = commit
	report.Environment["git_modified"] = modified
	report.Environment["adapter_args_sha256"] = argumentVersion(runnerArgs)
	report.Environment["grader_args_sha256"] = argumentVersion(graderArgs)
	report.ConfigHash = backtestConfigHash(*report)
	report.Environment["config_hash"] = report.ConfigHash
}

func versionValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unrecorded"
	}
	if len(value) == 64 {
		if _, err := hex.DecodeString(value); err == nil {
			return "sha256:" + strings.ToLower(value)
		}
	}
	return value
}

func runtimeString(runtime map[string]any, key string) string {
	value, _ := runtime[key].(string)
	return versionValue(value)
}

func argumentVersion(args []string) string {
	body, _ := json.Marshal(args)
	return ContentVersion(string(body))
}

func codeRevision() (string, any) {
	if info, ok := debug.ReadBuildInfo(); ok {
		revision := ""
		var modified any
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
		if revision != "" {
			return revision, modified
		}
	}
	return "unrecorded", nil
}

func backtestConfigHash(report BacktestReport) string {
	environment := map[string]any{}
	for key, value := range report.Environment {
		if key != "config_hash" {
			environment[key] = value
		}
	}
	identity := struct {
		Agent          string           `json:"agent"`
		Mode           string           `json:"mode"`
		Adapter        string           `json:"adapter"`
		DatasetHash    string           `json:"dataset_hash"`
		ScorerVersion  string           `json:"scorer_version"`
		Versions       BacktestVersions `json:"versions"`
		Runtime        map[string]any   `json:"runtime"`
		Environment    map[string]any   `json:"environment"`
		Budget         *float64         `json:"budget"`
		BudgetCurrency string           `json:"budget_currency"`
		MaxRuns        int              `json:"max_runs"`
		RunsPerCase    int              `json:"runs_per_case"`
	}{
		Agent: report.Agent, Mode: report.Mode, Adapter: report.Adapter,
		DatasetHash: report.DatasetHash, ScorerVersion: report.ScorerVersion,
		Versions: report.Versions, Runtime: report.Runtime, Environment: environment,
		Budget: report.Budget, BudgetCurrency: report.BudgetCurrency,
		MaxRuns: report.MaxRuns, RunsPerCase: report.RunsPerCase,
	}
	body, _ := json.Marshal(identity)
	return ContentVersion(string(body))
}
