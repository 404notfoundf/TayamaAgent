package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

const (
	SchemaVersion = 1
	ActionInit    = "init"
	ActionSync    = "sync"
	ActionDistill = "distill"
	ActionHealth  = "health"

	DecisionUpdate     = "update"
	DecisionNoChange   = "no_change"
	DecisionNeedsHuman = "needs_human"
)

type Result struct {
	SchemaVersion   int               `json:"schema_version"`
	RunID           string            `json:"run_id,omitempty"`
	Action          string            `json:"action"`
	Status          string            `json:"status"`
	Decision        string            `json:"decision"`
	ChangedFiles    []string          `json:"changed_files"`
	AffectedDocs    []string          `json:"affected_docs"`
	Evidence        []string          `json:"evidence"`
	ProposedPatch   string            `json:"proposed_patch,omitempty"`
	Conflicts       []Conflict        `json:"conflicts"`
	Warnings        []string          `json:"warnings"`
	HumanAction     string            `json:"human_action,omitempty"`
	Changes         []Change          `json:"changes"`
	BaselineCommit  string            `json:"baseline_commit,omitempty"`
	CodeFingerprint string            `json:"code_fingerprint,omitempty"`
	Generation      *GenerationReport `json:"generation,omitempty"`
}

type Conflict struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

type Change struct {
	Path         string `json:"path"`
	Content      string `json:"content"`
	BeforeSHA256 string `json:"before_sha256,omitempty"`
	AfterSHA256  string `json:"after_sha256"`
}

type Proposal struct {
	Action      string       `json:"action,omitempty"`
	Evidence    []string     `json:"evidence,omitempty"`
	Conclusions []Conclusion `json:"conclusions,omitempty"`
	Changes     []Change     `json:"changes,omitempty"`
}

type Conclusion struct {
	Topic     string   `json:"topic"`
	Statement string   `json:"statement"`
	Evidence  []string `json:"evidence"`
}

type ApplyResult struct {
	SchemaVersion int      `json:"schema_version"`
	RunID         string   `json:"run_id,omitempty"`
	Status        string   `json:"status"`
	Applied       []string `json:"applied"`
}

type GenerationReport struct {
	Runner           string           `json:"runner"`
	RunnerArgsCount  int              `json:"runner_args_count"`
	RunnerArgsSHA256 string           `json:"runner_args_sha256,omitempty"`
	SkillSource      string           `json:"skill_source,omitempty"`
	SkillSHA256      string           `json:"skill_sha256,omitempty"`
	TimeoutSeconds   float64          `json:"timeout_seconds"`
	DurationMS       int64            `json:"duration_ms"`
	Model            GenerationModel  `json:"model"`
	CostKnown        bool             `json:"cost_known"`
	CostAmount       float64          `json:"cost_amount,omitempty"`
	CostCurrency     string           `json:"cost_currency,omitempty"`
	Usage            *GenerationUsage `json:"usage,omitempty"`
	TelemetryRef     string           `json:"telemetry_ref,omitempty"`
	TelemetrySHA256  string           `json:"telemetry_sha256,omitempty"`
}

type GenerationModel struct {
	Provider   string         `json:"provider"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	Parameters map[string]any `json:"parameters"`
}

type GenerationUsage struct {
	InputTokens      int64    `json:"input_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	CacheWriteTokens int64    `json:"cache_write_tokens"`
	ReasoningTokens  int64    `json:"reasoning_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	SessionID        string   `json:"session_id,omitempty"`
	RequestID        string   `json:"request_id,omitempty"`
	ToolCalls        int      `json:"tool_calls"`
	ToolNames        []string `json:"tool_names,omitempty"`
}

func baseResult(action string) Result {
	return Result{
		SchemaVersion: SchemaVersion,
		Action:        action,
		Decision:      DecisionNoChange,
		ChangedFiles:  []string{},
		AffectedDocs:  []string{},
		Evidence:      []string{},
		Conflicts:     []Conflict{},
		Warnings:      []string{},
		Changes:       []Change{},
	}
}

func CandidateDigest(result Result) string {
	body, _ := json.Marshal(result)
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}
