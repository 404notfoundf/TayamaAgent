package workflow

import "tayamaagent.local/platform/contracts"

const StateSchemaVersion = 1

type Stage string

const (
	StageCoding       Stage = "coding"
	StageDiagnosis    Stage = "diagnosis"
	StagePatchConfirm Stage = "patch-confirmation"
	StageAdmission    Stage = "admission"
	StageFix          Stage = "fix"
	StageRerun        Stage = "rerun"
	StageRelease      Stage = "release"
	StageSignoff      Stage = "signoff"
	StageCompleted    Stage = "completed"
)

const (
	WorkflowActive    = "ACTIVE"
	WorkflowCompleted = "COMPLETED"
)

type Step struct {
	Sequence     int    `json:"sequence"`
	Step         string `json:"step"`
	Status       string `json:"status"`
	RunID        string `json:"run_id,omitempty"`
	Output       string `json:"output"`
	ResultSHA256 string `json:"result_sha256,omitempty"`
	Detail       string `json:"detail,omitempty"`
	RecordedAt   string `json:"recorded_at"`
}

type State struct {
	SchemaVersion          int    `json:"schema_version"`
	WorkflowID             string `json:"workflow_id"`
	Task                   string `json:"task"`
	Reference              string `json:"reference,omitempty"`
	Stage                  Stage  `json:"stage"`
	Status                 string `json:"status"`
	StageEnteredAt         string `json:"stage_entered_at"`
	DiagnosisRunID         string `json:"diagnosis_run_id,omitempty"`
	AdmissionRunID         string `json:"admission_run_id,omitempty"`
	PreviousAdmissionRunID string `json:"previous_admission_run_id,omitempty"`
	ReleaseRunID           string `json:"release_run_id,omitempty"`
	SignoffBy              string `json:"signoff_by,omitempty"`
	CreatedAt              string `json:"created_at"`
	UpdatedAt              string `json:"updated_at"`
	Steps                  []Step `json:"steps"`
}

type NextAction struct {
	Kind        string            `json:"kind"`
	Description string            `json:"description"`
	RunID       string            `json:"run_id,omitempty"`
	RequiredEnv map[string]string `json:"required_env,omitempty"`
}

type View struct {
	State
	NextAction NextAction `json:"next_action"`
}

type inputRecord struct {
	SchemaVersion int    `json:"schema_version"`
	WorkflowID    string `json:"workflow_id"`
	Task          string `json:"task"`
	Reference     string `json:"reference,omitempty"`
	CreatedAt     string `json:"created_at"`
}

type runRecord struct {
	RunID        string
	Agent        string
	Mode         string
	Status       string
	HumanAction  string
	PreviousRun  string
	SignoffBy    string
	HumanSignoff bool
	HasR4Pass    bool
	Output       string
	ResultSHA256 string
}

func newState(workflowID, task, reference, now string) State {
	return State{
		SchemaVersion:  StateSchemaVersion,
		WorkflowID:     workflowID,
		Task:           task,
		Reference:      reference,
		Stage:          StageCoding,
		Status:         WorkflowActive,
		StageEnteredAt: now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

func viewFor(state State) View {
	return View{State: state, NextAction: actionFor(state)}
}

func actionFor(state State) NextAction {
	workflowEnv := map[string]string{"TAYAMA_WORKFLOW_ID": state.WorkflowID}
	switch state.Stage {
	case StageCoding:
		return NextAction{
			Kind: "coding",
			Description: "由编码会话读取业务仓 AGENTS.md 并完成任务；成功后执行 " +
				"tayama-workflow finish --step coding --outcome success --output <产物文件>，本地失败则把 outcome 改为 failed。",
		}
	case StageDiagnosis:
		return NextAction{
			Kind:        "diagnose",
			Description: "运行 tayama-diagnose collect 并在同一 run 完成 analyze；完成后会自动关联工作流，自动关联失败时再执行 tayama-workflow attach。",
			RequiredEnv: workflowEnv,
		}
	case StagePatchConfirm:
		return NextAction{
			Kind:        "confirm-patch",
			Description: "由人决定 tayama-diagnose patch --decision apply 或 reject；apply 会应用补丁并自动用原失败命令复验，结果更新后会自动关联工作流。",
			RunID:       state.DiagnosisRunID,
		}
	case StageAdmission:
		if count := len(state.Steps); count > 0 {
			last := state.Steps[count-1]
			if last.Step == "admission" && last.Detail == "sync_branch" {
				return NextAction{
					Kind: "sync-branch",
					Description: "当前分支落后默认分支；由人确认后执行 " +
						"tayama-gate sync-branch --strategy merge|rebase，再重新运行 tayama-gate admission。",
					RequiredEnv: workflowEnv,
				}
			}
		}
		return NextAction{
			Kind:        "admission",
			Description: "运行 tayama-gate admission 并完成模型 review；结果完成后会自动关联工作流。",
			RequiredEnv: workflowEnv,
		}
	case StageFix:
		return NextAction{
			Kind:        "fix",
			Description: "由编码会话按阻断项修复；修复后执行 tayama-workflow finish --step fix --outcome success --output <产物文件>。",
		}
	case StageRerun:
		return NextAction{
			Kind:        "rerun-admission",
			Description: "携带上一失败的准入 run_id 重新运行 tayama-gate admission 和 review；新结果会自动关联工作流。",
			RunID:       state.PreviousAdmissionRunID,
			RequiredEnv: workflowEnv,
		}
	case StageRelease:
		signer := state.SignoffBy
		if signer != "" {
			return NextAction{
				Kind: "release",
				Description: "使用已记录的人工签字 " + signer +
					" 重新运行 tayama-gate release --signoff-by <签字人> --file <release-draft.json>；结果会自动关联工作流。",
				RequiredEnv: workflowEnv,
			}
		}
		return NextAction{
			Kind:        "release",
			Description: "运行 tayama-gate release；若 R5 为 PARTIAL，实际执行 harness-quality 并把调用产物写入 release-draft.json，再用 --file 重跑。缺少签字时状态会确定性进入 signoff。",
			RequiredEnv: workflowEnv,
		}
	case StageSignoff:
		return NextAction{
			Kind:        "signoff",
			Description: "确认准出内容后执行 tayama-workflow signoff --by <签字人>；程序随后要求重新运行带签字和 release-draft.json 的 gate release。",
		}
	default:
		return NextAction{Kind: "complete", Description: "工作流已完成。"}
	}
}

func validStage(stage Stage) bool {
	switch stage {
	case StageCoding, StageDiagnosis, StagePatchConfirm, StageAdmission, StageFix,
		StageRerun, StageRelease, StageSignoff, StageCompleted:
		return true
	default:
		return false
	}
}

func validTransitionStatus(status string) bool {
	return contracts.ValidRunStatus(status) || status == "success" ||
		status == "failed" || status == "recorded"
}
