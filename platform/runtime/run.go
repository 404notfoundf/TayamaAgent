package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"tayamaagent.local/platform/contracts"
)

var (
	runIDPattern  = regexp.MustCompile(`^\d{8}-\d{6}-(diagnose|gate|knowledge)-\d{2}$`)
	requiredField = []string{"run_id", "agent", "status", "started_at", "ended_at", "evidence_refs", "warnings"}
	inputReserved = map[string]bool{
		"run_id": true, "agent": true, "repo_root": true, "application": true,
		"requirement_id": true, "branch": true, "trigger": true, "trigger_by": true,
		"runtime": true, "started_at": true, "protocol_version": true, "workflow_id": true,
	}
	resultReserved = map[string]bool{
		"run_id": true, "agent": true, "repo_root": true, "application": true,
		"requirement_id": true, "branch": true, "baseline": true, "trigger": true, "trigger_by": true,
		"runtime": true, "started_at": true, "ended_at": true, "protocol_version": true, "workflow_id": true,
	}
)

func runRecordLockPath(runPath string) string {
	return filepath.Join(filepath.Dir(runPath), ".run-locks", filepath.Base(runPath)+".lock")
}

func currentBranch(repo string) string {
	result, err := Git(repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(result.Stdout)
}

func triggerUser() string {
	for _, name := range []string{"TAYAMA_TRIGGER_BY", "USERNAME", "USER"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return "local-user"
}

func branchName(repo string) string {
	if branch := currentBranch(repo); branch != "" {
		return branch
	}
	return "unavailable"
}

func BusinessRepoRoot(explicit string) (string, error) {
	root := explicit
	if root == "" {
		root = os.Getenv("AGENT_REPO_ROOT")
	}
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return "", contracts.Errorf("无法读取当前目录：%v", err)
		}
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", contracts.Errorf("业务仓目录无效：%v", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", contracts.Errorf("业务仓目录不存在：%s", absolute)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", contracts.Errorf("业务仓目录不存在：%s", resolved)
	}
	return resolved, nil
}

func runDirectory(repoRoot string, create bool) (string, error) {
	root, err := BusinessRepoRoot(repoRoot)
	if err != nil {
		return "", err
	}
	path := filepath.Join(root, "runs")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) && create {
		if err := os.Mkdir(path, 0o755); err != nil && !os.IsExist(err) {
			return "", contracts.Errorf("无法创建运行目录：%v", err)
		}
		info, err = os.Lstat(path)
	}
	if os.IsNotExist(err) && !create {
		return path, nil
	}
	if err != nil {
		return "", contracts.Errorf("无法检查运行目录：%v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", contracts.Errorf("运行目录必须是业务仓内的普通目录：%s", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !within(root, resolved) {
		return "", contracts.Errorf("运行目录越出业务仓：%s", path)
	}
	return resolved, nil
}

type Run struct {
	Path     string
	RunID    string
	Evidence string
	traceMu  sync.Mutex
}

// RunRecord is the lifecycle surface implemented by Run and its locked update handle.
type RunRecord interface {
	Identifier() string
	RunPath() string
	EvidencePath() string
	Input() (map[string]any, error)
	Result() (map[string]any, error)
	HasEvidence(ref any) bool
	VerifyIntegrity() error
	WriteFiles(files []RunFile) error
	WriteJSONFile(path string, value any) error
	Trace(step, status string, options TraceOptions) error
	Finish(result map[string]any, card string) (map[string]any, error)
}

// RunSnapshot is an integrity-checked input and result read from one lifecycle
// lock interval. Its digest belongs to the same result bytes.
type RunSnapshot struct {
	Input        map[string]any
	Result       map[string]any
	ResultSHA256 string
}

func (run *Run) Identifier() string {
	return run.RunID
}

func (run *Run) RunPath() string {
	return run.Path
}

func (run *Run) EvidencePath() string {
	return run.Evidence
}

func existingResultDigest(runPath string) (string, error) {
	state, err := inspectRunFile(runPath, "result.json")
	if err != nil {
		return "", contracts.Errorf("无法读取运行结果：%v", err)
	}
	if !state.exists {
		return "", nil
	}
	return state.digest, nil
}

type RunUpdate struct {
	*Run
	expectedResultSHA256 string
	finishCommitted      bool
}

// Update holds the run lifecycle lock across validation and all callback writes.
func (run *Run) Update(action func(*RunUpdate) error) error {
	if action == nil {
		return contracts.Errorf("缺少运行更新步骤")
	}
	finished := false
	_, err := WithRunReferenceLock(func() (struct{}, error) {
		var updateErr error
		finished, updateErr = run.update(action)
		return struct{}{}, updateErr
	})
	if err != nil {
		return err
	}
	if finished {
		return notifyRunFinished(run)
	}
	return nil
}

func (run *Run) update(action func(*RunUpdate) error) (bool, error) {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return false, contracts.Errorf("无法锁定运行记录：%v", err)
	}
	if err := run.verifyIntegrityLocked(); err != nil {
		_ = lock.Release()
		return false, err
	}
	expected, err := existingResultDigest(run.Path)
	if err != nil {
		_ = lock.Release()
		return false, err
	}
	update := &RunUpdate{Run: run, expectedResultSHA256: expected}
	actionErr := action(update)
	releaseErr := lock.Release()
	if actionErr != nil {
		if releaseErr != nil {
			return false, contracts.Errorf("%v；无法释放运行锁：%v", actionErr, releaseErr)
		}
		return false, actionErr
	}
	if releaseErr != nil {
		return false, contracts.Errorf("无法释放运行锁：%v", releaseErr)
	}
	return update.finishCommitted, nil
}

func (update *RunUpdate) Trace(step, status string, options TraceOptions) error {
	if err := update.checkResultDigest(); err != nil {
		return err
	}
	return update.Run.traceLocked(step, status, options)
}

// WriteFiles commits evidence files together with the run manifest while the
// lifecycle lock is already held.
func (update *RunUpdate) WriteFiles(files []RunFile) error {
	if err := update.checkResultDigest(); err != nil {
		return err
	}
	changes, err := normalizeMutableRunFiles(files, true)
	if err != nil {
		return err
	}
	return commitRunFilesLocked(update.Run, changes)
}

// WriteFiles commits evidence files under a fresh lifecycle lock.
func (run *Run) WriteFiles(files []RunFile) error {
	return run.Update(func(update *RunUpdate) error {
		return update.WriteFiles(files)
	})
}

func (update *RunUpdate) WriteJSONFile(path string, value any) error {
	body, err := contracts.MarshalRedactedJSON(value)
	if err != nil {
		return contracts.Errorf("无法脱敏运行证据 %s：%v", path, err)
	}
	return update.WriteFiles([]RunFile{{Path: path, Data: body, Mode: 0o644}})
}

func (run *Run) WriteJSONFile(path string, value any) error {
	body, err := contracts.MarshalRedactedJSON(value)
	if err != nil {
		return contracts.Errorf("无法脱敏运行证据 %s：%v", path, err)
	}
	return run.WriteFiles([]RunFile{{Path: path, Data: body, Mode: 0o644}})
}

func (update *RunUpdate) checkResultDigest() error {
	current, err := existingResultDigest(update.Run.Path)
	if err != nil {
		return err
	}
	if current != update.expectedResultSHA256 {
		return contracts.Errorf("运行结果在更新期间发生变化：%s", update.Run.RunID)
	}
	return nil
}

func (update *RunUpdate) Finish(result map[string]any, card string) (map[string]any, error) {
	if err := update.checkResultDigest(); err != nil {
		return nil, err
	}
	finished, err := update.Run.finishLocked(result, card)
	if err == nil {
		update.finishCommitted = true
	}
	return finished, err
}

func (update *RunUpdate) FinishWithFiles(result map[string]any, card string, files []RunFile) (map[string]any, error) {
	if err := update.checkResultDigest(); err != nil {
		return nil, err
	}
	changes, err := normalizeRunFiles(files)
	if err != nil {
		return nil, err
	}
	finished, err := update.Run.finishWithFilesLocked(result, card, changes)
	if err == nil {
		update.finishCommitted = true
	}
	return finished, err
}

func (update *RunUpdate) Snapshot() (*RunSnapshot, error) {
	if err := update.checkResultDigest(); err != nil {
		return nil, err
	}
	return update.Run.snapshotLocked()
}

func CreateRun(repoRoot, agent string, payload map[string]any) (*Run, error) {
	return WithRunReferenceLock(func() (*Run, error) {
		return createRun(repoRoot, agent, payload, true)
	})
}

// CreateRunWithoutWorkflow is used for internal runs such as backtest cases.
// They must not inherit an interactive session's workflow binding.
func CreateRunWithoutWorkflow(repoRoot, agent string, payload map[string]any) (*Run, error) {
	return WithRunReferenceLock(func() (*Run, error) {
		return createRun(repoRoot, agent, payload, false)
	})
}

func createRun(repoRoot, agent string, payload map[string]any, bindWorkflow bool) (*Run, error) {
	if !validRunAgent(agent) {
		return nil, contracts.Errorf("不支持的运行类型：%s", agent)
	}
	root, err := BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	runsRoot, err := runDirectory(root, true)
	if err != nil {
		return nil, err
	}
	stamp := time.Now().Format("20060102-150405")
	var path string
	for sequence := 1; sequence < 100; sequence++ {
		candidate := filepath.Join(runsRoot, fmt.Sprintf("%s-%s-%02d", stamp, agent, sequence))
		if err := os.Mkdir(candidate, 0o755); err == nil {
			path = candidate
			break
		} else if !os.IsExist(err) {
			return nil, contracts.Errorf("无法创建运行目录：%v", err)
		}
	}
	if path == "" {
		return nil, contracts.Errorf("同一秒内的运行次数过多")
	}
	run := &Run{Path: path, RunID: filepath.Base(path), Evidence: filepath.Join(path, "evidence")}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(path)
		}
	}()
	if err := os.Mkdir(run.Evidence, 0o755); err != nil {
		return nil, contracts.Errorf("无法创建证据目录：%v", err)
	}
	var baseline any
	if value := strings.TrimSpace(os.Getenv("TAYAMA_BASELINE")); value != "" {
		baseline = value
	}
	input := map[string]any{
		"run_id":           run.RunID,
		"agent":            agent,
		"repo_root":        contracts.ToSlash(root),
		"application":      firstEnvironment("TAYAMA_APPLICATION", filepath.Base(filepath.Clean(root))),
		"requirement_id":   firstEnvironment("TAYAMA_REQUIREMENT_ID", "unrecorded"),
		"branch":           branchName(root),
		"baseline":         baseline,
		"trigger":          firstEnvironment("TAYAMA_TRIGGER_KIND", "user"),
		"trigger_by":       triggerUser(),
		"runtime":          contracts.RuntimeMetadata(),
		"started_at":       contracts.NowISO(),
		"protocol_version": contracts.ProtocolVersion,
	}
	for key, value := range payload {
		if inputReserved[key] {
			continue
		}
		input[key] = value
	}
	if workflowID := strings.TrimSpace(os.Getenv("TAYAMA_WORKFLOW_ID")); bindWorkflow && workflowID != "" {
		input["workflow_id"] = workflowID
	}
	if err := contracts.WriteRedactedJSON(filepath.Join(path, "input.json"), input); err != nil {
		return nil, err
	}
	if err := contracts.WriteIntegrityManifest(path); err != nil {
		return nil, contracts.Errorf("无法建立运行完整性清单：%v", err)
	}
	if err := run.Trace("create_run", "ok", TraceOptions{OutputRef: "input.json"}); err != nil {
		return nil, err
	}
	committed = true
	return run, nil
}

func validRunAgent(agent string) bool {
	return agent == "diagnose" || agent == "gate" || agent == "knowledge"
}

func firstEnvironment(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func OpenRun(repoRoot, runID string) (*Run, error) {
	matches := runIDPattern.FindStringSubmatch(runID)
	if len(matches) != 2 {
		return nil, contracts.Errorf("run_id 格式不正确：%s", runID)
	}
	runsRoot, err := runDirectory(repoRoot, false)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(runsRoot, runID)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, contracts.Errorf("找不到运行记录：%s", runID)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !within(runsRoot, resolved) {
		return nil, contracts.IntegrityErrorf("运行目录越出业务仓：%s", runID)
	}
	path = resolved
	inputPath := filepath.Join(path, "input.json")
	inputInfo, err := os.Lstat(inputPath)
	if err != nil || inputInfo.Mode()&os.ModeSymlink != 0 || !inputInfo.Mode().IsRegular() {
		return nil, contracts.Errorf("找不到运行记录：%s", runID)
	}
	run := &Run{Path: path, RunID: runID, Evidence: filepath.Join(path, "evidence")}
	input, err := run.Input()
	if err != nil {
		return nil, err
	}
	if contracts.String(input, "run_id") != runID || contracts.String(input, "agent") != matches[1] {
		return nil, contracts.IntegrityErrorf("运行目录身份与 input.json 不一致：%s", runID)
	}
	version := contracts.String(input, "protocol_version")
	if version != contracts.ProtocolVersion {
		return nil, contracts.Errorf("协议版本不一致：%s 为 %s，当前为 %s", runID, version, contracts.ProtocolVersion)
	}
	if err := run.recoverPendingTransactions(); err != nil {
		return nil, err
	}
	return run, nil
}

// Snapshot reads the immutable input and current result while holding the same
// lifecycle lock used by result updates.
func (run *Run) Snapshot() (*RunSnapshot, error) {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return nil, contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	return run.snapshotLocked()
}

func (run *Run) snapshotLocked() (*RunSnapshot, error) {
	if err := run.verifyIntegrityLocked(); err != nil {
		return nil, err
	}
	input, err := run.Input()
	if err != nil {
		return nil, err
	}
	content, err := readRunFile(run.Path, "result.json", maxRunMetadataBytes)
	if err != nil {
		return nil, contracts.Errorf("无法读取运行结果：%v", err)
	}
	state := content.state
	if !state.exists {
		return nil, contracts.Errorf("无法读取运行结果：%v", os.ErrNotExist)
	}
	result, err := contracts.DecodeStrictObject(content.data)
	if err != nil {
		return nil, contracts.Errorf("无法解析运行结果：%v", err)
	}
	matches := runIDPattern.FindStringSubmatch(run.RunID)
	if len(matches) != 2 || contracts.String(input, "run_id") != run.RunID ||
		contracts.String(input, "agent") != matches[1] ||
		contracts.String(result, "agent") != matches[1] ||
		contracts.String(result, "run_id") != run.RunID {
		return nil, contracts.IntegrityErrorf("运行快照身份不一致：%s", run.RunID)
	}
	return &RunSnapshot{
		Input: input, Result: result, ResultSHA256: state.digest,
	}, nil
}

func (run *Run) VerifyIntegrity() error {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	return run.verifyIntegrityLocked()
}

func (run *Run) verifyIntegrityLocked() error {
	if err := recoverRunTransactionLocked(run.Path); err != nil {
		return err
	}
	if err := contracts.VerifyIntegrityManifest(run.Path); err != nil {
		return err
	}
	if _, err := traceHead(filepath.Join(run.Path, "trace.jsonl")); err != nil {
		return contracts.IntegrityErrorf("Trace 链校验失败：%v", err)
	}
	return nil
}

func (run *Run) prepareMutationLocked() error {
	if err := recoverRunTransactionLocked(run.Path); err != nil {
		return err
	}
	allowMutable := func(name string) bool {
		if !mutableRunFile(name) {
			return false
		}
		info, err := os.Lstat(filepath.Join(run.Path, filepath.FromSlash(name)))
		if os.IsNotExist(err) {
			return true
		}
		return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
	}
	if err := contracts.VerifyIntegrityManifestAllowing(run.Path, allowMutable); err != nil {
		return err
	}
	// The mutation path checks the Trace chain from the same bytes it appends.
	return nil
}

func (run *Run) recoverPendingTransactions() error {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	return recoverRunTransactionLocked(run.Path)
}

func (run *Run) Input() (map[string]any, error) {
	return readRunObject(run.Path, "input.json")
}

func (run *Run) Result() (map[string]any, error) {
	return readRunObject(run.Path, "result.json")
}

func readRunObject(runPath, relative string) (map[string]any, error) {
	content, err := readRunFile(runPath, relative, maxRunMetadataBytes)
	if err != nil {
		return nil, err
	}
	if !content.state.exists {
		return nil, contracts.Errorf("无法读取 %s：%v", filepath.Join(runPath, relative), os.ErrNotExist)
	}
	value, err := contracts.DecodeStrictObject(content.data)
	if err != nil {
		return nil, contracts.Errorf("无法读取 %s：%v", filepath.Join(runPath, relative), err)
	}
	return value, nil
}

// SetBaseline records a baseline resolved during the initial run without
// rewriting lifecycle identity outside the run transaction.
func (run *Run) SetBaseline(value string) error {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	if err := run.verifyIntegrityLocked(); err != nil {
		return err
	}
	input, err := run.Input()
	if err != nil {
		return err
	}
	if current, exists := input["baseline"]; exists && current != nil {
		if contracts.String(input, "baseline") != value {
			return contracts.Errorf("运行基线已经固化：%s", contracts.String(input, "baseline"))
		}
		return nil
	}
	input["baseline"] = value
	inputBody, err := contracts.MarshalRedactedJSON(input)
	if err != nil {
		return err
	}
	trace, err := nextTraceData(run.Path, newTraceLine("set_baseline", "ok", TraceOptions{
		Detail: value,
	}))
	if err != nil {
		return err
	}
	return commitRunFilesLocked(run, []runFileChange{
		{Path: "input.json", Data: inputBody, Mode: 0o644},
		{Path: "trace.jsonl", Data: trace, Mode: 0o644},
	})
}

func (run *Run) Ref(path string) (string, error) {
	relative, err := filepath.Rel(run.Path, path)
	if err != nil {
		return "", contracts.Errorf("无法计算证据路径：%v", err)
	}
	return contracts.ToSlash(relative), nil
}

func within(parent, target string) bool {
	relative, err := filepath.Rel(parent, target)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (run *Run) HasEvidence(ref any) bool {
	text, ok := ref.(string)
	if !ok || text == "" {
		return false
	}
	if index := strings.IndexByte(text, '#'); index >= 0 {
		text = text[:index]
	}
	clean, err := cleanRunFilePath(text)
	if err != nil {
		return false
	}
	evidenceRelative, err := filepath.Rel(run.Path, run.Evidence)
	if err != nil || evidenceRelative == "." || !within(run.Path, run.Evidence) {
		return false
	}
	evidenceName := filepath.ToSlash(filepath.Clean(evidenceRelative))
	if clean != evidenceName && !strings.HasPrefix(clean, evidenceName+"/") {
		return false
	}
	root, err := contracts.OpenDirectoryRoot(run.Path, false)
	if err != nil {
		return false
	}
	defer root.Close()
	file, info, err := contracts.InspectFileAtRoot(root, filepath.FromSlash(clean))
	if err != nil {
		return false
	}
	if file == nil {
		return false
	}
	defer file.Close()
	return info.Mode().IsRegular()
}

type TraceOptions struct {
	Tool      string
	InputRef  string
	OutputRef string
	Detail    string
}

func (run *Run) Trace(step, status string, options TraceOptions) error {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	return run.traceLocked(step, status, options)
}

func newTraceLine(step, status string, options TraceOptions) map[string]any {
	line := map[string]any{
		"ts": contracts.NowISO(), "step": step, "status": status, "tool": nil,
		"input_ref": nil, "output_ref": nil, "detail": options.Detail,
	}
	if options.Tool != "" {
		line["tool"] = options.Tool
	}
	if options.InputRef != "" {
		line["input_ref"] = options.InputRef
	}
	if options.OutputRef != "" {
		line["output_ref"] = options.OutputRef
	}
	return line
}

func (run *Run) traceLocked(step, status string, options TraceOptions) error {
	run.traceMu.Lock()
	defer run.traceMu.Unlock()
	if err := run.prepareMutationLocked(); err != nil {
		return err
	}
	data, err := nextTraceData(run.Path, newTraceLine(step, status, options))
	if err != nil {
		return err
	}
	changes := []runFileChange{{
		Path: "trace.jsonl", Data: data, Mode: 0o644,
	}}
	return commitRunFilesLocked(run, changes)
}

func (run *Run) Finish(result map[string]any, card string) (map[string]any, error) {
	finished, err := WithRunReferenceLock(func() (map[string]any, error) {
		lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
		if err != nil {
			return nil, contracts.Errorf("无法锁定运行记录：%v", err)
		}
		defer lock.Release()
		return run.finishLocked(result, card)
	})
	if err != nil {
		return nil, err
	}
	if err := notifyRunFinished(run); err != nil {
		return nil, err
	}
	return finished, nil
}

func (run *Run) FinishWithFiles(result map[string]any, card string, files []RunFile) (map[string]any, error) {
	changes, err := normalizeRunFiles(files)
	if err != nil {
		return nil, err
	}
	finished, err := WithRunReferenceLock(func() (map[string]any, error) {
		lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
		if err != nil {
			return nil, contracts.Errorf("无法锁定运行记录：%v", err)
		}
		defer lock.Release()
		return run.finishWithFilesLocked(result, card, changes)
	})
	if err != nil {
		return nil, err
	}
	if err := notifyRunFinished(run); err != nil {
		return nil, err
	}
	return finished, nil
}

func (run *Run) finishLocked(result map[string]any, card string) (map[string]any, error) {
	return run.finishWithFilesLocked(result, card, nil)
}

func (run *Run) finishWithFilesLocked(result map[string]any, card string, files []runFileChange) (map[string]any, error) {
	if err := run.prepareMutationLocked(); err != nil {
		return nil, err
	}
	input, err := run.Input()
	if err != nil {
		return nil, err
	}
	data := map[string]any{
		"run_id":           run.RunID,
		"agent":            input["agent"],
		"started_at":       input["started_at"],
		"ended_at":         contracts.NowISO(),
		"evidence_refs":    []any{},
		"warnings":         []any{},
		"human_action":     nil,
		"runtime":          input["runtime"],
		"protocol_version": contracts.ProtocolVersion,
	}
	for key, value := range result {
		if resultReserved[key] {
			if reflect.DeepEqual(data[key], value) {
				continue
			}
			return nil, contracts.Errorf("结果不能覆盖运行生命周期字段：%s", key)
		}
		data[key] = value
	}
	for _, field := range requiredField {
		if _, ok := data[field]; !ok {
			return nil, contracts.Errorf("结果不符合协议：缺少 %s，状态 %v", field, data["status"])
		}
	}
	data["model"] = contracts.ModelMetadata(result["model"])
	status := contracts.String(data, "status")
	if !contracts.ValidRunStatus(status) {
		return nil, contracts.Errorf("结果不符合协议：状态 %s 不正确", status)
	}
	pendingEvidence := map[string]bool{}
	for _, file := range files {
		pendingEvidence[file.Path] = true
	}
	for _, ref := range contracts.StringSlice(data["evidence_refs"]) {
		if !run.hasEvidence(ref, pendingEvidence) {
			return nil, contracts.IntegrityErrorf("结果引用的证据缺失：%s", ref)
		}
	}
	redacted, err := contracts.RedactedJSONValue(data)
	if err != nil {
		return nil, contracts.Errorf("无法脱敏运行结果：%v", err)
	}
	data, ok := redacted.(map[string]any)
	if !ok {
		return nil, contracts.Errorf("运行结果脱敏后不是对象")
	}
	resultBody, err := contracts.MarshalRedactedJSON(data)
	if err != nil {
		return nil, contracts.Errorf("无法序列化运行结果：%v", err)
	}
	changes := []runFileChange{}
	archive, err := previousResultArchiveChange(run.Path)
	if err != nil {
		return nil, err
	}
	if archive != nil {
		changes = append(changes, *archive)
	}
	changes = append(changes, files...)
	changes = append(changes,
		runFileChange{Path: "result.json", Data: resultBody, Mode: 0o644},
		runFileChange{Path: "card.md", Data: []byte(contracts.RedactText(card)), Mode: 0o644},
	)
	trace, err := nextTraceData(run.Path, newTraceLine(
		"write_result", status, TraceOptions{OutputRef: "result.json"},
	))
	if err != nil {
		return nil, err
	}
	changes = append(changes, runFileChange{Path: "trace.jsonl", Data: trace, Mode: 0o644})
	if err := commitRunFilesLocked(run, changes); err != nil {
		return nil, contracts.Errorf("无法提交运行结果：%v", err)
	}
	data["run_path"] = run.Path
	return data, nil
}

func (run *Run) hasEvidence(ref any, pending map[string]bool) bool {
	if run.HasEvidence(ref) {
		return true
	}
	text, ok := ref.(string)
	if !ok || text == "" {
		return false
	}
	if index := strings.IndexByte(text, '#'); index >= 0 {
		text = text[:index]
	}
	clean, _, err := normalizeRunFilePath(run.Path, text)
	return err == nil && pending[clean] && strings.HasPrefix(clean, "evidence/")
}

func previousResultArchiveChange(runPath string) (*runFileChange, error) {
	content, err := readRunFile(runPath, "result.json", maxRunMetadataBytes)
	if err != nil {
		return nil, contracts.Errorf("无法读取上一版运行结果：%v", err)
	}
	if !content.state.exists {
		return nil, nil
	}
	relative := ".result-history/" + content.state.digest + ".json"
	archive, err := inspectRunFile(runPath, relative)
	if err != nil {
		return nil, err
	}
	if archive.exists {
		if archive.digest != content.state.digest {
			return nil, contracts.Errorf("已有结果归档与上一版运行结果不一致：%s", relative)
		}
		return nil, nil
	}
	return &runFileChange{Path: relative, Data: content.data, Mode: 0o644}, nil
}

func SaveFeedback(repoRoot, runID, comment, expected, reason string, details map[string]any) (string, error) {
	return WithRunReferenceLock(func() (string, error) {
		return saveFeedback(repoRoot, runID, comment, expected, reason, details)
	})
}

func saveFeedback(repoRoot, runID, comment, expected, reason string, details map[string]any) (string, error) {
	run, err := OpenRun(repoRoot, runID)
	if err != nil {
		return "", err
	}
	if !contracts.ValidFeedbackReason(reason) {
		return "", contracts.Errorf("反馈原因不在允许列表：%s", reason)
	}
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return "", contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	if err := run.prepareMutationLocked(); err != nil {
		return "", err
	}
	input, err := run.Input()
	if err != nil {
		return "", err
	}
	path := filepath.Join(run.Path, "feedback.json")
	history := make([]any, 0)
	if _, err := os.Stat(path); err == nil {
		existing, err := contracts.ReadObject(path)
		if err != nil {
			return "", err
		}
		if items, ok := existing["items"].([]any); ok {
			history = items
		}
	}
	item := map[string]any{
		"run_id": runID, "ts": contracts.NowISO(), "by": triggerUser(),
		"reason": reason, "comment": comment, "expected": expected,
		"trace_ref": "trace.jsonl", "runtime": input["runtime"],
	}
	for key, value := range details {
		item[key] = value
	}
	if result, resultErr := run.Result(); resultErr == nil {
		item["original_status"] = result["status"]
		item["original_model"] = contracts.ModelMetadata(result["model"])
		item["original_evidence_refs"] = result["evidence_refs"]
	} else {
		item["original_model"] = contracts.ModelMetadata(nil)
	}
	trace, err := nextTraceData(run.Path, newTraceLine("feedback", "ok", TraceOptions{
		Tool: "user:" + reason, OutputRef: "feedback.json", Detail: comment,
	}))
	if err != nil {
		return "", err
	}
	item["trace_sha256"] = contracts.SHA256Bytes(trace)
	history = append(history, item)
	feedback, err := contracts.MarshalRedactedJSON(map[string]any{"items": history})
	if err != nil {
		return "", err
	}
	changes := []runFileChange{
		runFileChange{Path: "trace.jsonl", Data: trace, Mode: 0o644},
		runFileChange{Path: "feedback.json", Data: feedback, Mode: 0o644},
	}
	if err := commitRunFilesLocked(run, changes); err != nil {
		return "", err
	}
	return path, nil
}
