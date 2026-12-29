package workflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

var (
	workflowIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-workflow-\d{2}$`)
	runIDPattern      = regexp.MustCompile(`^\d{8}-\d{6}-(diagnose|gate)-\d{2}$`)
)

const maxWorkflowJSONBytes int64 = 16 << 20

func resolveRoot(explicit string) (string, error) {
	root, err := agentruntime.BusinessRepoRoot(explicit)
	if err != nil {
		return "", err
	}
	top, ok, err := agentruntime.Toplevel(root)
	if err != nil {
		return "", err
	}
	if ok {
		root = top
	}
	absolute, err := filepath.Abs(root)
	if err == nil {
		if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
			root = resolved
		} else {
			root = absolute
		}
	}
	return root, nil
}

func isWithin(parent, target string) bool {
	if absolute, err := filepath.Abs(parent); err == nil {
		parent = absolute
	}
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		parent = resolved
	}
	if absolute, err := filepath.Abs(target); err == nil {
		target = absolute
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	relative, err := filepath.Rel(parent, target)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func workflowDir(root, workflowID string) (string, error) {
	if !workflowIDPattern.MatchString(workflowID) {
		return "", contracts.Errorf("workflow_id 格式不正确：%s", workflowID)
	}
	base := filepath.Join(root, "runs", "workflows")
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		if !isWithin(root, resolved) {
			return "", contracts.Errorf("workflow 目录越出业务仓：%s", base)
		}
		base = resolved
	}
	path := filepath.Join(base, workflowID)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		if !isWithin(root, resolved) {
			return "", contracts.Errorf("workflow 目录越出业务仓：%s", path)
		}
		path = resolved
	}
	return path, nil
}

func writeJSONAtomic(path string, value any) error {
	return contracts.WriteRedactedJSON(path, value)
}

func lockWorkflow(root, workflowID string) (*contracts.FileLock, error) {
	dir, err := workflowDir(root, workflowID)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(dir, "input.json")); err != nil {
		if os.IsNotExist(err) {
			return nil, contracts.Errorf("找不到工作流：%s", workflowID)
		}
		return nil, contracts.Errorf("无法检查工作流：%v", err)
	}
	lock, err := contracts.AcquireFileLock(filepath.Join(dir, ".workflow.lock"), 10*time.Second)
	if err != nil {
		return nil, contracts.Errorf("无法锁定工作流：%v", err)
	}
	return lock, nil
}

func decodeStrict(path string, target any) error {
	data, truncated, err := contracts.ReadRegularFile(path, maxWorkflowJSONBytes)
	if err != nil {
		return contracts.Errorf("无法读取 %s：%v", path, err)
	}
	if truncated {
		return contracts.Errorf("无法读取 %s：文件超过 %d 字节大小上限", path, maxWorkflowJSONBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return contracts.Errorf("无法解析 %s：%v", path, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return contracts.Errorf("无法解析 %s：JSON 后存在多余内容", path)
	}
	return nil
}

func resolveOutput(root, output string) (string, string, error) {
	text := strings.TrimSpace(output)
	if text == "" {
		return "", "", contracts.Errorf("输出文件不能为空")
	}
	text = strings.ReplaceAll(text, `\`, "/")
	if filepath.IsAbs(filepath.FromSlash(text)) || filepath.VolumeName(filepath.FromSlash(text)) != "" {
		return "", "", contracts.Errorf("输出文件必须是业务仓内的相对路径：%s", output)
	}
	clean := filepath.Clean(filepath.FromSlash(text))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", "", contracts.Errorf("输出文件路径无效：%s", output)
	}
	path := filepath.Join(root, clean)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", contracts.Errorf("输出文件不存在：%s", output)
	}
	if !isWithin(root, resolved) {
		return "", "", contracts.Errorf("输出文件越出业务仓：%s", output)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", contracts.Errorf("输出路径不是普通文件：%s", output)
	}
	return resolved, contracts.ToSlash(clean), nil
}

func validateOutput(root, output string) error {
	_, _, err := resolveOutput(root, output)
	return err
}

func loadRunReference(root, runID, agent, mode string) (*agentruntime.RunSnapshot, error) {
	if !runIDPattern.MatchString(runID) {
		return nil, contracts.Errorf("工作流引用的 run_id 格式不正确：%s", runID)
	}
	record, err := agentruntime.OpenRun(root, runID)
	if err != nil {
		return nil, contracts.Errorf("工作流引用的运行记录不存在：%s", runID)
	}
	snapshot, err := record.Snapshot()
	if err != nil {
		if contracts.IsIntegrityError(err) {
			return nil, contracts.Errorf("工作流引用的运行记录完整性校验失败：%v", err)
		}
		return nil, contracts.Errorf("工作流引用的运行记录无法一致读取：%v", err)
	}
	input := snapshot.Input
	if contracts.String(input, "agent") != agent {
		return nil, contracts.Errorf("工作流引用的运行类型不一致：%s", runID)
	}
	if mode != "" && contracts.String(input, "mode") != mode {
		return nil, contracts.Errorf("工作流引用的门禁模式不一致：%s", runID)
	}
	output := filepath.ToSlash(filepath.Join("runs", runID, "result.json"))
	if _, _, err := resolveOutput(root, output); err != nil {
		return nil, contracts.Errorf("工作流引用的运行结果不存在：%s", runID)
	}
	return snapshot, nil
}

func validateState(root string, input inputRecord, state State, allowLegacyDigest bool) error {
	if state.SchemaVersion != StateSchemaVersion {
		return contracts.Errorf("不支持的 workflow schema 版本：%d", state.SchemaVersion)
	}
	if !validStage(state.Stage) {
		return contracts.Errorf("工作流阶段无效：%s", state.Stage)
	}
	if state.Status != WorkflowActive && state.Status != WorkflowCompleted {
		return contracts.Errorf("工作流状态无效：%s", state.Status)
	}
	if (state.Status == WorkflowCompleted) != (state.Stage == StageCompleted) {
		return contracts.Errorf("工作流阶段与完成状态不一致")
	}
	if state.WorkflowID == "" || state.Task == "" || state.CreatedAt == "" ||
		state.UpdatedAt == "" || state.StageEnteredAt == "" {
		return contracts.Errorf("工作流状态缺少必要字段")
	}
	if state.WorkflowID != input.WorkflowID || state.Task != input.Task ||
		state.Reference != input.Reference || state.CreatedAt != input.CreatedAt {
		return contracts.Errorf("工作流状态与原始输入不一致")
	}
	for index, step := range state.Steps {
		if step.Sequence != index+1 {
			return contracts.Errorf("工作流步骤序号不连续：%d", step.Sequence)
		}
		if !validStepName(step.Step) || step.RecordedAt == "" || !validTransitionStatus(step.Status) {
			return contracts.Errorf("工作流步骤 %d 不完整", step.Sequence)
		}
		resolved, _, err := resolveOutput(root, step.Output)
		if err != nil {
			return contracts.Errorf("工作流步骤 %d 的输出无效：%v", step.Sequence, err)
		}
		agent := stepAgent(step.Step)
		if agent == "" && step.RunID != "" {
			return contracts.Errorf("工作流步骤 %d 不应引用 run_id", step.Sequence)
		}
		if step.ResultSHA256 == "" {
			if allowLegacyDigest && agent == "" {
				continue
			}
			return contracts.Errorf("工作流步骤 %d 缺少结果摘要", step.Sequence)
		}
		if agent == "" {
			currentDigest, err := contracts.FileSHA256(resolved)
			if err != nil {
				return contracts.Errorf("工作流步骤 %d 无法读取结果", step.Sequence)
			}
			if currentDigest != step.ResultSHA256 {
				return contracts.Errorf("工作流步骤 %d 的结果摘要已变化", step.Sequence)
			}
			continue
		}
		if !runIDPattern.MatchString(step.RunID) {
			return contracts.Errorf("工作流步骤 %d 缺少有效 run_id", step.Sequence)
		}
		expected := contracts.ToSlash(filepath.Join("runs", step.RunID, "result.json"))
		if step.Output != expected {
			return contracts.Errorf("工作流步骤 %d 没有引用对应 Agent 结果", step.Sequence)
		}
		snapshot, err := loadRunReference(root, step.RunID, agent, stepMode(step.Step))
		if err != nil {
			return contracts.Errorf("工作流步骤 %d 引用无效：%v", step.Sequence, err)
		}
		if snapshot.ResultSHA256 != step.ResultSHA256 {
			archived := filepath.Join(root, "runs", step.RunID, ".result-history", step.ResultSHA256+".json")
			archivedDigest, archiveErr := contracts.FileSHA256(archived)
			if archiveErr != nil || archivedDigest != step.ResultSHA256 {
				return contracts.Errorf("工作流步骤 %d 的结果摘要已变化且没有可信历史版本", step.Sequence)
			}
		}
	}
	if state.DiagnosisRunID != "" {
		if _, err := loadRunReference(root, state.DiagnosisRunID, "diagnose", ""); err != nil {
			return err
		}
	}
	for _, runID := range []string{state.AdmissionRunID, state.PreviousAdmissionRunID} {
		if runID != "" {
			if _, err := loadRunReference(root, runID, "gate", "admission"); err != nil {
				return err
			}
		}
	}
	if state.ReleaseRunID != "" {
		if _, err := loadRunReference(root, state.ReleaseRunID, "gate", "release"); err != nil {
			return err
		}
	}
	return nil
}

func stepAgent(step string) string {
	switch step {
	case "diagnosis", "patch-confirmation":
		return "diagnose"
	case "admission", "rerun", "release":
		return "gate"
	default:
		return ""
	}
}

func validStepName(step string) bool {
	switch step {
	case "coding", "fix", "signoff", "diagnosis", "patch-confirmation",
		"admission", "rerun", "release":
		return true
	default:
		return false
	}
}

func stepMode(step string) string {
	switch step {
	case "admission", "rerun":
		return "admission"
	case "release":
		return "release"
	default:
		return ""
	}
}

func stepForStage(stage Stage) string {
	switch stage {
	case StageDiagnosis:
		return "diagnosis"
	case StagePatchConfirm:
		return "patch-confirmation"
	case StageAdmission:
		return "admission"
	case StageRerun:
		return "rerun"
	case StageRelease:
		return "release"
	default:
		return ""
	}
}

func loadStateLocked(root, workflowID string) (State, error) {
	dir, err := workflowDir(root, workflowID)
	if err != nil {
		return State{}, err
	}
	var input inputRecord
	if err := decodeStrict(filepath.Join(dir, "input.json"), &input); err != nil {
		return State{}, contracts.Errorf("找不到工作流：%s", workflowID)
	}
	if input.SchemaVersion != StateSchemaVersion || input.WorkflowID != workflowID {
		return State{}, contracts.Errorf("工作流输入与 workflow_id 不一致：%s", workflowID)
	}
	var state State
	if err := decodeStrict(filepath.Join(dir, "state.json"), &state); err != nil {
		return State{}, err
	}
	if err := validateState(root, input, state, true); err != nil {
		return State{}, err
	}
	migrated := false
	for index, step := range state.Steps {
		if stepAgent(step.Step) != "" || step.ResultSHA256 != "" {
			continue
		}
		resolved, _, err := resolveOutput(root, step.Output)
		if err != nil {
			return State{}, err
		}
		digest, err := contracts.FileSHA256(resolved)
		if err != nil {
			return State{}, contracts.Errorf("工作流步骤 %d 无法读取结果：%v", step.Sequence, err)
		}
		state.Steps[index].ResultSHA256 = digest
		migrated = true
	}
	if err := validateState(root, input, state, false); err != nil {
		return State{}, err
	}
	if migrated {
		if err := saveState(root, state); err != nil {
			return State{}, err
		}
	}
	return state, nil
}

func saveState(root string, state State) error {
	dir, err := workflowDir(root, state.WorkflowID)
	if err != nil {
		return err
	}
	return writeJSONAtomic(filepath.Join(dir, "state.json"), state)
}

func moveTo(state *State, stage Stage, now string) {
	if state.Stage != stage {
		state.Stage = stage
		state.StageEnteredAt = now
	}
	state.UpdatedAt = now
}

func appendStep(state *State, step Step) {
	step.Sequence = len(state.Steps) + 1
	state.Steps = append(state.Steps, step)
}

func Start(repoRoot, task, reference string) (View, error) {
	root, err := resolveRoot(repoRoot)
	if err != nil {
		return View{}, err
	}
	task = strings.TrimSpace(task)
	reference = strings.TrimSpace(reference)
	if task == "" {
		return View{}, contracts.Errorf("任务说明不能为空")
	}
	runs := filepath.Join(root, "runs")
	if resolved, err := filepath.EvalSymlinks(runs); err == nil && !isWithin(root, resolved) {
		return View{}, contracts.Errorf("运行目录越出业务仓：%s", runs)
	}
	base := filepath.Join(runs, "workflows")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return View{}, contracts.Errorf("无法创建工作流目录：%v", err)
	}
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil || !isWithin(root, resolvedBase) {
		return View{}, contracts.Errorf("工作流目录越出业务仓：%s", base)
	}
	stamp := time.Now().Format("20060102-150405")
	workflowID := ""
	var dir string
	for sequence := 1; sequence < 100; sequence++ {
		candidate := fmt.Sprintf("%s-workflow-%02d", stamp, sequence)
		path := filepath.Join(resolvedBase, candidate)
		if err := os.Mkdir(path, 0o755); err == nil {
			workflowID, dir = candidate, path
			break
		} else if !os.IsExist(err) {
			return View{}, contracts.Errorf("无法创建工作流：%v", err)
		}
	}
	if workflowID == "" {
		return View{}, contracts.Errorf("同一秒内创建的工作流过多")
	}
	now := contracts.NowISO()
	input := inputRecord{
		SchemaVersion: StateSchemaVersion, WorkflowID: workflowID,
		Task: task, Reference: reference, CreatedAt: now,
	}
	state := newState(workflowID, task, reference, now)
	state.Steps = []Step{}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := writeJSONAtomic(filepath.Join(dir, "input.json"), input); err != nil {
		return View{}, err
	}
	if err := writeJSONAtomic(filepath.Join(dir, "state.json"), state); err != nil {
		return View{}, err
	}
	committed = true
	return viewFor(state), nil
}

func Open(repoRoot, workflowID string) (View, error) {
	root, err := resolveRoot(repoRoot)
	if err != nil {
		return View{}, err
	}
	workflowID = strings.TrimSpace(workflowID)
	lock, err := lockWorkflow(root, workflowID)
	if err != nil {
		return View{}, err
	}
	defer lock.Release()
	state, err := loadStateLocked(root, workflowID)
	if err != nil {
		return View{}, err
	}
	return viewFor(state), nil
}

func Finish(repoRoot, workflowID, step, outcome, output, detail string) (View, error) {
	root, err := resolveRoot(repoRoot)
	if err != nil {
		return View{}, err
	}
	workflowID = strings.TrimSpace(workflowID)
	lock, err := lockWorkflow(root, workflowID)
	if err != nil {
		return View{}, err
	}
	defer lock.Release()
	state, err := loadStateLocked(root, workflowID)
	if err != nil {
		return View{}, err
	}
	if step != "coding" && step != "fix" {
		return View{}, contracts.Errorf("finish 只接受 coding 或 fix")
	}
	if outcome != "success" && outcome != "failed" {
		return View{}, contracts.Errorf("outcome 必须是 success 或 failed")
	}
	if (step == "coding" && state.Stage != StageCoding) || (step == "fix" && state.Stage != StageFix) {
		return View{}, contracts.Errorf("当前阶段 %s 不能记录 %s", state.Stage, step)
	}
	resolved, normalized, err := resolveOutput(root, output)
	if err != nil {
		return View{}, err
	}
	digest, err := contracts.FileSHA256(resolved)
	if err != nil {
		return View{}, contracts.Errorf("无法计算输出摘要：%v", err)
	}
	now := contracts.NowISO()
	next := state
	next.Steps = append([]Step(nil), state.Steps...)
	appendStep(&next, Step{
		Step: step, Status: outcome, Output: normalized, ResultSHA256: digest,
		Detail: strings.TrimSpace(detail), RecordedAt: now,
	})
	if step == "coding" {
		if outcome == "success" {
			moveTo(&next, StageAdmission, now)
		} else {
			moveTo(&next, StageDiagnosis, now)
		}
	} else {
		if outcome == "success" {
			if next.PreviousAdmissionRunID != "" {
				moveTo(&next, StageRerun, now)
			} else {
				moveTo(&next, StageAdmission, now)
			}
		} else {
			moveTo(&next, StageFix, now)
		}
	}
	if err := saveState(root, next); err != nil {
		return View{}, err
	}
	return viewFor(next), nil
}

func attachRecord(input, result map[string]any, runID, output, digest string) runRecord {
	record := runRecord{
		RunID: runID, Agent: contracts.String(input, "agent"),
		Mode: contracts.String(input, "mode"), Status: contracts.String(result, "status"),
		HumanAction:  contracts.String(result, "human_action"),
		PreviousRun:  contracts.String(input, "prev_run_id"),
		SignoffBy:    contracts.String(result, "signoff_by"),
		HumanSignoff: contracts.Bool(result, "human_signoff"),
		Output:       output, ResultSHA256: digest,
	}
	for _, check := range contracts.Objects(result["checks"]) {
		if contracts.String(check, "id") == "R4" && contracts.String(check, "status") == "PASS" {
			record.HasR4Pass = true
		}
	}
	return record
}

func applyRun(state *State, record runRecord, now string) error {
	step := stepForStage(state.Stage)
	switch state.Stage {
	case StageDiagnosis:
		state.DiagnosisRunID = record.RunID
		switch record.Status {
		case "PASS":
			moveTo(state, StageAdmission, now)
		case "NEEDS_HUMAN":
			if record.HumanAction != "confirm_patch" {
				return contracts.Errorf("诊断 NEEDS_HUMAN 缺少 confirm_patch 动作")
			}
			moveTo(state, StagePatchConfirm, now)
		case "NOT_RUN", "PARTIAL", "BLOCKED", "SKIPPED":
			moveTo(state, StageDiagnosis, now)
		}
	case StagePatchConfirm:
		if record.RunID != state.DiagnosisRunID {
			return contracts.Errorf("patch 确认必须使用诊断阶段的 run_id：%s", state.DiagnosisRunID)
		}
		if record.Status == "PASS" {
			moveTo(state, StageAdmission, now)
			break
		}
		if record.Status == "PARTIAL" || record.Status == "BLOCKED" || record.Status == "NOT_RUN" {
			moveTo(state, StageDiagnosis, now)
			break
		}
		switch record.HumanAction {
		case "rejected":
			moveTo(state, StageFix, now)
		case "confirm_patch", "applied", "rerun_pending":
			moveTo(state, StagePatchConfirm, now)
		default:
			return contracts.Errorf("诊断更新没有提供 rerun_pending、rejected 或 confirm_patch 动作")
		}
	case StageAdmission:
		switch record.Status {
		case "PASS":
			state.AdmissionRunID = record.RunID
			moveTo(state, StageRelease, now)
		case "BLOCKED":
			if record.HumanAction == "sync_branch" {
				moveTo(state, StageAdmission, now)
				break
			}
			state.AdmissionRunID = record.RunID
			state.PreviousAdmissionRunID = record.RunID
			moveTo(state, StageFix, now)
		case "NOT_RUN", "PARTIAL", "NEEDS_HUMAN", "SKIPPED":
			moveTo(state, StageAdmission, now)
		}
	case StageRerun:
		if state.PreviousAdmissionRunID == "" || record.PreviousRun != state.PreviousAdmissionRunID {
			return contracts.Errorf("复跑必须携带上一失败的准入 run_id：%s", state.PreviousAdmissionRunID)
		}
		if record.RunID == state.PreviousAdmissionRunID {
			return contracts.Errorf("复跑必须创建新的准入 run")
		}
		switch record.Status {
		case "PASS":
			state.AdmissionRunID = record.RunID
			state.PreviousAdmissionRunID = ""
			moveTo(state, StageRelease, now)
		case "BLOCKED":
			state.AdmissionRunID = record.RunID
			state.PreviousAdmissionRunID = record.RunID
			moveTo(state, StageFix, now)
		case "NOT_RUN", "PARTIAL", "NEEDS_HUMAN", "SKIPPED":
			moveTo(state, StageRerun, now)
		}
	case StageRelease:
		state.ReleaseRunID = record.RunID
		switch record.Status {
		case "PASS":
			if record.HumanSignoff && record.HasR4Pass && state.SignoffBy != "" &&
				record.SignoffBy == state.SignoffBy {
				moveTo(state, StageCompleted, now)
				state.Status = WorkflowCompleted
			} else if state.SignoffBy == "" {
				moveTo(state, StageSignoff, now)
			} else {
				moveTo(state, StageRelease, now)
			}
		case "NEEDS_HUMAN":
			if !record.HumanSignoff && state.SignoffBy == "" {
				moveTo(state, StageSignoff, now)
			} else {
				moveTo(state, StageRelease, now)
			}
		case "BLOCKED":
			state.PreviousAdmissionRunID = state.AdmissionRunID
			state.SignoffBy = ""
			moveTo(state, StageFix, now)
		case "NOT_RUN", "PARTIAL", "SKIPPED":
			moveTo(state, StageRelease, now)
		}
	default:
		return contracts.Errorf("当前阶段 %s 不接受 Agent 结果", state.Stage)
	}
	if step == "" {
		return contracts.Errorf("当前阶段不能关联运行记录：%s", state.Stage)
	}
	return nil
}

func Attach(repoRoot, workflowID, runID string) (View, error) {
	return agentruntime.WithRunReferenceLock(func() (View, error) {
		return attach(repoRoot, workflowID, runID)
	})
}

func attach(repoRoot, workflowID, runID string) (View, error) {
	root, err := resolveRoot(repoRoot)
	if err != nil {
		return View{}, err
	}
	workflowID = strings.TrimSpace(workflowID)
	lock, err := lockWorkflow(root, workflowID)
	if err != nil {
		return View{}, err
	}
	defer lock.Release()
	state, err := loadStateLocked(root, workflowID)
	if err != nil {
		return View{}, err
	}
	expectedStep := stepForStage(state.Stage)
	expectedAgent := stepAgent(expectedStep)
	if expectedAgent == "" {
		return View{}, contracts.Errorf("当前阶段 %s 不接受 Agent 结果", state.Stage)
	}
	record, err := agentruntime.OpenRun(root, runID)
	if err != nil {
		return View{}, err
	}
	snapshot, err := record.Snapshot()
	if err != nil {
		if contracts.IsIntegrityError(err) {
			return View{}, contracts.Errorf("运行记录完整性校验失败：%v", err)
		}
		return View{}, contracts.Errorf("运行记录无法一致读取：%v", err)
	}
	input := snapshot.Input
	if contracts.String(input, "workflow_id") != workflowID {
		return View{}, contracts.Errorf("run %s 不属于 workflow %s", runID, workflowID)
	}
	result := snapshot.Result
	output := contracts.ToSlash(filepath.Join("runs", runID, "result.json"))
	_, output, err = resolveOutput(root, output)
	if err != nil {
		return View{}, err
	}
	digest := snapshot.ResultSHA256
	for _, previous := range state.Steps {
		if previous.Step == expectedStep && previous.RunID == runID && previous.ResultSHA256 == digest {
			return viewFor(state), nil
		}
	}
	if contracts.String(input, "run_id") != runID || contracts.String(input, "agent") != expectedAgent {
		return View{}, contracts.Errorf("run %s 的类型与阶段 %s 不一致", runID, state.Stage)
	}
	mode := stepMode(expectedStep)
	if mode != "" && contracts.String(input, "mode") != mode {
		return View{}, contracts.Errorf("run %s 的 mode 必须为 %s", runID, mode)
	}
	if contracts.String(result, "run_id") != runID ||
		contracts.String(result, "agent") != expectedAgent ||
		contracts.String(result, "protocol_version") != contracts.ProtocolVersion {
		return View{}, contracts.Errorf("run %s 的结果契约与阶段不一致", runID)
	}
	status := contracts.String(result, "status")
	if !contracts.ValidRunStatus(status) {
		return View{}, contracts.Errorf("run %s 的结果状态无效：%s", runID, status)
	}
	now := contracts.NowISO()
	next := state
	next.Steps = append([]Step(nil), state.Steps...)
	run := attachRecord(input, result, runID, output, digest)
	if err := applyRun(&next, run, now); err != nil {
		return View{}, err
	}
	if expectedStep == "release" {
		reported := contracts.String(result, "admission_run_id")
		if reported != state.AdmissionRunID {
			return View{}, contracts.Errorf("release 结果引用的准入 run 与已确认状态不一致")
		}
	}
	appendStep(&next, Step{
		Step: expectedStep, Status: status, RunID: runID, Output: output,
		ResultSHA256: digest, Detail: run.HumanAction, RecordedAt: now,
	})
	next.UpdatedAt = now
	if err := saveState(root, next); err != nil {
		return View{}, err
	}
	return viewFor(next), nil
}

func Signoff(repoRoot, workflowID, by, comment string) (View, error) {
	root, err := resolveRoot(repoRoot)
	if err != nil {
		return View{}, err
	}
	workflowID = strings.TrimSpace(workflowID)
	lock, err := lockWorkflow(root, workflowID)
	if err != nil {
		return View{}, err
	}
	defer lock.Release()
	state, err := loadStateLocked(root, workflowID)
	if err != nil {
		return View{}, err
	}
	by = strings.TrimSpace(by)
	comment = strings.TrimSpace(comment)
	if state.Stage != StageSignoff {
		return View{}, contracts.Errorf("当前阶段 %s 不需要人工签字", state.Stage)
	}
	if by == "" {
		return View{}, contracts.Errorf("签字人不能为空")
	}
	next := state
	next.Steps = append([]Step(nil), state.Steps...)
	sequence := len(next.Steps) + 1
	output := filepath.ToSlash(filepath.Join(
		"runs", "workflows", state.WorkflowID, "signoffs", fmt.Sprintf("%d.json", sequence),
	))
	if _, err := workflowDir(root, state.WorkflowID); err != nil {
		return View{}, err
	}
	path := filepath.Join(root, filepath.FromSlash(output))
	if _, err := os.Stat(path); err == nil {
		return View{}, contracts.Errorf("签字记录已存在：%s", output)
	} else if !os.IsNotExist(err) {
		return View{}, contracts.Errorf("无法检查签字记录：%v", err)
	}
	now := contracts.NowISO()
	record := map[string]any{
		"workflow_id": state.WorkflowID, "sequence": sequence, "by": by,
		"comment": comment, "recorded_at": now,
	}
	if err := writeJSONAtomic(path, record); err != nil {
		return View{}, err
	}
	digest, err := contracts.FileSHA256(path)
	if err != nil {
		_ = os.Remove(path)
		return View{}, contracts.Errorf("无法计算签字记录摘要：%v", err)
	}
	next.SignoffBy = by
	appendStep(&next, Step{
		Step: "signoff", Status: "recorded", Output: output, ResultSHA256: digest,
		Detail: comment, RecordedAt: now,
	})
	moveTo(&next, StageRelease, now)
	if err := saveState(root, next); err != nil {
		_ = os.Remove(path)
		return View{}, err
	}
	return viewFor(next), nil
}
