package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/release"
	agentruntime "tayamaagent.local/platform/runtime"
	"tayamaagent.local/platform/workflow"
)

const (
	ciSchemaVersion         = 1
	ciDefaultTimeoutSeconds = 900
	ciMaxOutputBytes        = 8 << 20
)

type ciHandoff struct {
	SchemaVersion int           `json:"schema_version"`
	Workflow      workflow.View `json:"workflow"`
	GateRunID     string        `json:"gate_run_id,omitempty"`
	GateStatus    string        `json:"gate_status,omitempty"`
	ReadyForAgent bool          `json:"ready_for_agent"`
	Handoff       string        `json:"handoff,omitempty"`
	GateResult    string        `json:"gate_result,omitempty"`
}

func runCI(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("ci", stderr)
	repoRoot := flags.String("repo-root", "", "")
	task := flags.String("task", "", "")
	reference := flags.String("reference", "", "")
	workflowID := flags.String("workflow", "", "")
	baseline := flags.String("baseline", "", "")
	registryRef := flags.String("registry-ref", "", "")
	gateBin := flags.String("gate-bin", "", "")
	timeoutSeconds := flags.Int("timeout-seconds", ciDefaultTimeoutSeconds, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *timeoutSeconds <= 0 {
		fmt.Fprintln(stderr, "存在多余参数，或 --timeout-seconds 不是正数")
		return 2
	}
	root, err := agentruntime.BusinessRepoRoot(*repoRoot)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	var view workflow.View
	if strings.TrimSpace(*workflowID) == "" {
		if strings.TrimSpace(*task) == "" {
			fmt.Fprintln(stderr, "缺少 --task，或通过 --workflow 恢复已有工作流")
			return 2
		}
		view, err = workflow.Start(root, *task, *reference)
	} else {
		view, err = workflow.Open(root, *workflowID)
	}
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	lockPath := filepath.Join(root, "runs", "workflows", view.WorkflowID, ".ci.lock")
	lock, err := contracts.AcquireFileLock(lockPath, time.Duration(*timeoutSeconds)*time.Second+5*time.Second)
	if err != nil {
		fmt.Fprintln(stderr, "错误：无法取得 CI 工作流锁："+err.Error())
		return 2
	}
	defer lock.Release()
	view, err = workflow.Open(root, view.WorkflowID)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	if handoff, reused, ok := reuseCIHandoff(root, view); reused {
		if !ok {
			fmt.Fprintln(stderr, "错误：工作流无法进入 CI 准入")
			return 2
		}
		return writeCIHandoff(root, handoff, stdout, stderr)
	}
	if view.Stage == workflow.StageCoding {
		outputPath, err := writeCICodingHandoff(root, view.State)
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		view, err = workflow.Finish(root, view.WorkflowID, "coding", "success", outputPath, "CI 入口已接收编码结果")
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
	}
	if view.Stage != workflow.StageAdmission {
		fmt.Fprintf(stderr, "错误：当前阶段 %s 不能由 CI 启动准入；请先执行 resume\n", view.Stage)
		return 2
	}
	baselineValue := strings.TrimSpace(*baseline)
	if baselineValue == "" {
		baselineValue = strings.TrimSpace(os.Getenv("TAYAMA_BASELINE"))
	}
	registryRefValue := strings.TrimSpace(*registryRef)
	if registryRefValue == "" {
		registryRefValue = strings.TrimSpace(os.Getenv("TAYAMA_REGISTRY_REF"))
	}
	result, err := runCIGate(
		root, view.WorkflowID, baselineValue, registryRefValue,
		*gateBin, time.Duration(*timeoutSeconds)*time.Second,
	)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	runID := contracts.String(result, "run_id")
	status := contracts.String(result, "status")
	if runID == "" || status == "" {
		fmt.Fprintln(stderr, "错误：门禁结果缺少 run_id 或 status")
		return 2
	}
	view, err = workflow.Open(root, view.WorkflowID)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	if !workflowContainsRun(view, runID) {
		view, err = workflow.Attach(root, view.WorkflowID, runID)
		if err != nil {
			fmt.Fprintf(stderr, "错误：准入运行未能关联工作流：%v\n", err)
			return 2
		}
	}
	handoff := ciHandoff{
		SchemaVersion: ciSchemaVersion, Workflow: view,
		GateRunID: runID, GateStatus: status,
		ReadyForAgent: status == "PARTIAL",
		GateResult:    "runs/" + runID + "/result.json",
	}
	if code := writeCIHandoff(root, handoff, stdout, stderr); code != 0 {
		return code
	}
	return ciStatusExitCode(status)
}

func reuseCIHandoff(root string, view workflow.View) (ciHandoff, bool, bool) {
	if view.Stage == workflow.StageCompleted {
		return ciHandoff{
			SchemaVersion: ciSchemaVersion, Workflow: view,
			GateRunID: view.AdmissionRunID, GateStatus: "PASS",
		}, true, true
	}
	if view.Stage != workflow.StageAdmission || len(view.Steps) == 0 {
		return ciHandoff{}, false, false
	}
	last := view.Steps[len(view.Steps)-1]
	if last.Step != "admission" || last.RunID == "" || last.Status != "PARTIAL" {
		return ciHandoff{}, false, false
	}
	return ciHandoff{
		SchemaVersion: ciSchemaVersion, Workflow: view,
		GateRunID: last.RunID, GateStatus: last.Status, ReadyForAgent: true,
		GateResult: "runs/" + last.RunID + "/result.json",
	}, true, true
}

func writeCICodingHandoff(root string, state workflow.State) (string, error) {
	head, err := agentruntime.MustGit(root, "rev-parse", "HEAD")
	if err != nil {
		return "", contracts.Errorf("CI 无法确定当前提交：%v", err)
	}
	branch, _ := agentruntime.MustGit(root, "rev-parse", "--abbrev-ref", "HEAD")
	value := map[string]any{
		"schema_version": ciSchemaVersion,
		"workflow_id":    state.WorkflowID,
		"task":           state.Task,
		"reference":      state.Reference,
		"head":           strings.TrimSpace(head),
		"branch":         strings.TrimSpace(branch),
		"trigger":        "ci",
	}
	return writeWorkflowJSON(root, state.WorkflowID, "ci-coding.json", value)
}

func runCIGate(
	root, workflowID, baseline, registryRef, explicitBin string,
	timeout time.Duration,
) (map[string]any, error) {
	bin, err := resolveCIGateBinary(explicitBin)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args := []string{"admission", "--repo-root", root, "--json"}
	if strings.TrimSpace(baseline) != "" {
		args = append(args, "--baseline", strings.TrimSpace(baseline))
	}
	if strings.TrimSpace(registryRef) != "" {
		args = append(args, "--registry-ref", strings.TrimSpace(registryRef))
	}
	command := agentruntime.CommandContext(ctx, bin, args...)
	command.Dir = root
	command.Env = ciEnvironment(workflowID, baseline)
	stdout := agentruntime.NewTailBuffer(ciMaxOutputBytes)
	stderr := agentruntime.NewTailBuffer(ciMaxOutputBytes)
	command.Stdout = stdout
	command.Stderr = stderr
	err = command.Run()
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, contracts.Errorf("门禁命令超过 %s 未完成", timeout)
		}
		return nil, contracts.Errorf("门禁命令已取消")
	}
	exitCode := 0
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		exitCode = exitError.ExitCode()
	} else if err != nil {
		return nil, contracts.Errorf("无法启动门禁程序：%v", err)
	}
	if stdout.Truncated() || stderr.Truncated() {
		return nil, contracts.Errorf("门禁输出超过 %d 字节上限（退出码 %d）", ciMaxOutputBytes, exitCode)
	}
	result, decodeErr := contracts.DecodeStrictObject([]byte(stdout.String()))
	if decodeErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = "没有返回 JSON 结果"
		}
		return nil, contracts.Errorf("门禁结果无效（退出码 %d）：%v；%s", exitCode, decodeErr, detail)
	}
	return result, nil
}

func resolveCIGateBinary(explicitBin string) (string, error) {
	bin := strings.TrimSpace(explicitBin)
	if bin == "" {
		bin = strings.TrimSpace(os.Getenv("TAYAMA_GATE_BIN"))
	}
	if bin == "" {
		if runtime.GOOS != "windows" {
			return "tayama-gate", nil
		}
		current, err := release.CurrentBinary("gate")
		if err == nil {
			return current, nil
		}
		if !os.IsNotExist(err) {
			return "", contracts.Errorf("无法解析当前已发布的门禁程序：%v", err)
		}
		executable, err := os.Executable()
		if err != nil {
			return "", contracts.Errorf("无法定位工作流程序：%v", err)
		}
		bin = filepath.Join(filepath.Dir(executable), "tayama-gate.exe")
		if err := verifyAdjacentExecutable(bin); err != nil {
			return "", contracts.Errorf("没有可用的门禁程序；请使用 --gate-bin 指定 .exe：%v", err)
		}
		return bin, nil
	}
	if runtime.GOOS == "windows" {
		if !strings.ContainsAny(bin, `/\`) {
			resolved, err := exec.LookPath(bin)
			if err != nil {
				return "", contracts.Errorf("无法在 PATH 中解析门禁程序 %s：%v", bin, err)
			}
			bin = resolved
		}
		extension := strings.ToLower(filepath.Ext(bin))
		if extension == ".cmd" || extension == ".bat" {
			return "", contracts.Errorf("Windows 不能直接执行门禁启动器 %s，请传入 .exe（或省略 --gate-bin 使用已安装版本）", extension)
		}
	}
	if strings.ContainsAny(bin, `/\`) {
		absolute, err := filepath.Abs(bin)
		if err != nil {
			return "", contracts.Errorf("无法解析门禁程序路径：%v", err)
		}
		bin = absolute
	}
	return bin, nil
}

func verifyAdjacentExecutable(path string) error {
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer directory.Close()
	info, err := directory.Lstat(filepath.Base(path))
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return contracts.Errorf("目标必须是普通可执行文件：%s", path)
	}
	return nil
}

func ciEnvironment(workflowID, baseline string) []string {
	return ciEnvironmentFrom(os.Environ(), workflowID, baseline)
}

func ciEnvironmentFrom(parent []string, workflowID, baseline string) []string {
	result := agentruntime.ToolEnvironment(parent)
	for _, name := range []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_HEADERS",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
	} {
		if value := ciEnvironmentValue(parent, name); value != "" {
			result = setCIEnvironment(result, name, value)
		}
	}
	values := map[string]string{
		"TAYAMA_ADMISSION_ACTIONS_RUN_ID": ciEnvironmentValue(parent, "TAYAMA_ADMISSION_ACTIONS_RUN_ID"),
		"TAYAMA_BASELINE":                 strings.TrimSpace(baseline),
		"TAYAMA_TRIGGER_KIND":             "ci",
		"TAYAMA_TRIGGER_BY":               ciEnvironmentValue(parent, "TAYAMA_TRIGGER_BY"),
		"TAYAMA_WORKFLOW_ID":              workflowID,
	}
	if strings.TrimSpace(values["TAYAMA_TRIGGER_BY"]) == "" {
		values["TAYAMA_TRIGGER_BY"] = "ci"
	}
	for key, value := range values {
		result = setCIEnvironment(result, key, value)
	}
	return result
}

func ciEnvironmentValue(parent []string, name string) string {
	for _, item := range parent {
		key, value, found := strings.Cut(item, "=")
		if found && strings.EqualFold(key, name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func setCIEnvironment(environment []string, key, value string) []string {
	result := make([]string, 0, len(environment)+1)
	for _, item := range environment {
		name := item
		if index := strings.IndexByte(item, '='); index >= 0 {
			name = item[:index]
		}
		if strings.EqualFold(name, key) {
			continue
		}
		result = append(result, item)
	}
	if value == "" {
		return result
	}
	return append(result, key+"="+value)
}

func workflowContainsRun(view workflow.View, runID string) bool {
	for _, step := range view.Steps {
		if step.RunID == runID {
			return true
		}
	}
	return false
}

func ciStatusExitCode(status string) int {
	switch status {
	case "PASS", "SKIPPED", "PARTIAL":
		return 0
	case "BLOCKED":
		return 1
	case "NOT_RUN":
		return 2
	case "NEEDS_HUMAN":
		return 4
	default:
		return 2
	}
}

func writeCIHandoff(root string, handoff ciHandoff, stdout, stderr io.Writer) int {
	handoff.Handoff = filepath.ToSlash(filepath.Join(
		"runs", "workflows", handoff.Workflow.WorkflowID, "ci-handoff.json",
	))
	_, err := writeWorkflowJSON(root, handoff.Workflow.WorkflowID, "ci-handoff.json", handoff)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	body, err := contracts.MarshalRedactedJSON(handoff)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	if _, err := stdout.Write(body); err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	return 0
}

func writeWorkflowJSON(root, workflowID, name string, value any) (string, error) {
	relative := filepath.ToSlash(filepath.Join("runs", "workflows", workflowID, name))
	body, err := contracts.MarshalRedactedJSON(value)
	if err != nil {
		return "", err
	}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return "", contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	if err := contracts.WriteFileAtomicAtRoot(directory, relative, body, 0o644); err != nil {
		return "", contracts.Errorf("无法写入 %s：%v", relative, err)
	}
	return relative, nil
}
