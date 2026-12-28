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
	SchemaVersion   int        `json:"schema_version"`
	RunID           string     `json:"run_id,omitempty"`
	Action          string     `json:"action"`
	Status          string     `json:"status"`
	Decision        string     `json:"decision"`
	ChangedFiles    []string   `json:"changed_files"`
	AffectedDocs    []string   `json:"affected_docs"`
	Evidence        []string   `json:"evidence"`
	ProposedPatch   string     `json:"proposed_patch,omitempty"`
	Conflicts       []Conflict `json:"conflicts"`
	Warnings        []string   `json:"warnings"`
	HumanAction     string     `json:"human_action,omitempty"`
	Changes         []Change   `json:"changes"`
	BaselineCommit  string     `json:"baseline_commit,omitempty"`
	CodeFingerprint string     `json:"code_fingerprint,omitempty"`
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
