//go:build windows

package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"tayamaagent.local/platform/contracts"
)

const (
	procThreadAttributeHandleList           = 0x00020002
	procThreadAttributeSecurityCapabilities = 0x00020009
	procThreadAttributeJobList              = 0x0002000d
	jobMemoryLimitBytes                     = uintptr(2 << 30)
	jobProcessLimit                         = 64
)

var (
	userenvDLL             = windows.NewLazySystemDLL("userenv.dll")
	procCreateAppContainer = userenvDLL.NewProc("CreateAppContainerProfile")
	procDeleteAppContainer = userenvDLL.NewProc("DeleteAppContainerProfile")
)

type windowsSecurityCapabilities struct {
	AppContainerSid *windows.SID
	Capabilities    *windows.SIDAndAttributes
	CapabilityCount uint32
	Reserved        uint32
}

type appContainerRun struct {
	profile            string
	sid                *windows.SID
	sidString          string
	capabilitySIDs     []*windows.SID
	workspace          string
	tempRoot           string
	tempLease          *CacheDirectoryLease
	pathPrefix         []string
	aclPaths           []string
	job                windows.Handle
	processInfo        windows.ProcessInformation
	stdout             *os.File
	stderr             *os.File
	captureStdoutLimit int
}

func runIsolatedCommand(command, cwd string, timeout float64) CommandResult {
	workspace, err := filepath.Abs(cwd)
	if err != nil {
		return isolationUnavailable(fmt.Errorf("无法定位门禁副本：%w", err))
	}
	program, err := isolatedProgramForCommand(command, workspace)
	if err != nil {
		return isolationUnavailable(err)
	}
	var toolSID *windows.SID
	pathPrefix := []string{}
	if program.root != "" {
		var toolSIDText string
		toolSID, toolSIDText, err = gateToolCapability()
		if err != nil {
			return isolationUnavailable(err)
		}
		accessErr := ensureToolCapabilityAccess(program.root, toolSIDText)
		if accessErr != nil || !toolCapabilityAccessGranted(program.executable, toolSIDText) {
			var cacheLease *contracts.FileLock
			program, cacheLease, err = mirrorToolProgram(program)
			if err != nil {
				return isolationUnavailable(fmt.Errorf("无法准备隔离工具副本：%w", err))
			}
			if cacheLease != nil {
				defer cacheLease.Release()
			}
			if err := ensureToolCapabilityAccess(program.root, toolSIDText); err != nil {
				return isolationUnavailable(err)
			}
			if !toolCapabilityAccessGranted(program.executable, toolSIDText) {
				return isolationUnavailable(fmt.Errorf("工具 capability 未覆盖执行文件：%s", program.executable))
			}
			command = rewriteCommandExecutable(command, program.executable)
			pathPrefix = append(pathPrefix, filepath.Dir(program.executable))
		}
	}
	run, err := newAppContainerRun(workspace, toolSID, false, pathPrefix)
	if err != nil {
		return isolationUnavailable(err)
	}
	defer run.close()

	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = "cmd.exe"
	}
	resolvedShell, err := exec.LookPath(shell)
	if err != nil {
		return isolationUnavailable(fmt.Errorf("找不到命令解释器：%w", err))
	}
	process, err := run.start(resolvedShell, command, workspace)
	return run.execute(command, timeout, process, err)
}

func runIsolatedCommandOptions(options IsolatedCommandOptions) CommandResult {
	workspace := options.Workspace
	command := options.Command
	program, err := isolatedProgramForCommand(command, workspace)
	if err != nil {
		return isolationUnavailable(err)
	}
	var toolSID *windows.SID
	var toolSIDText string
	if program.root != "" || len(options.ReadRoots) > 0 {
		toolSID, toolSIDText, err = gateToolCapability()
		if err != nil {
			return isolationUnavailable(err)
		}
	}
	for _, root := range options.ReadRoots {
		if err := ensureToolCapabilityAccess(root, toolSIDText); err != nil {
			return isolationUnavailable(fmt.Errorf("无法授予只读目录 %s 的隔离访问权限：%w", root, err))
		}
		if !toolCapabilityAccessGranted(root, toolSIDText) {
			return isolationUnavailable(fmt.Errorf("只读目录 capability 未生效：%s", root))
		}
	}
	pathPrefix := []string{}
	if program.root != "" && !windowsReadRootsCover(program.executable, options.ReadRoots) {
		accessErr := ensureToolCapabilityAccess(program.root, toolSIDText)
		if accessErr != nil || !toolCapabilityAccessGranted(program.executable, toolSIDText) {
			var cacheLease *contracts.FileLock
			program, cacheLease, err = mirrorToolProgram(program)
			if err != nil {
				return isolationUnavailable(fmt.Errorf("无法准备隔离命令副本：%w", err))
			}
			if cacheLease != nil {
				defer cacheLease.Release()
			}
			if err := ensureToolCapabilityAccess(program.root, toolSIDText); err != nil {
				return isolationUnavailable(err)
			}
			if !toolCapabilityAccessGranted(program.executable, toolSIDText) {
				return isolationUnavailable(fmt.Errorf("命令 capability 未覆盖执行文件：%s", program.executable))
			}
			command = rewriteCommandExecutable(command, program.executable)
			pathPrefix = append(pathPrefix, filepath.Dir(program.executable))
		}
	}
	run, err := newAppContainerRun(workspace, toolSID, false, pathPrefix)
	if err != nil {
		return isolationUnavailable(err)
	}
	defer run.close()

	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = "cmd.exe"
	}
	resolvedShell, err := exec.LookPath(shell)
	if err != nil {
		return isolationUnavailable(fmt.Errorf("找不到命令解释器：%w", err))
	}
	process, err := run.startWithEnvironment(
		resolvedShell,
		command,
		workspace,
		isolatedProcessEnvironment(options.Env, run.tempRoot),
	)
	return run.execute(options.Command, options.TimeoutSeconds, process, err)
}

func runIsolatedProcess(options IsolatedProcessOptions) CommandResult {
	program, err := windowsResolveProgram(options.Program, options.Cwd, options.Dir)
	if err != nil {
		return isolationUnavailable(err)
	}
	readRoots, err := windowsReadRootsForProcess(options.ReadRoots)
	if err != nil {
		return isolationUnavailable(err)
	}
	var toolSID *windows.SID
	var toolSIDText string
	if program.root != "" || len(readRoots) > 0 {
		toolSID, toolSIDText, err = gateToolCapability()
		if err != nil {
			return isolationUnavailable(err)
		}
	}
	for _, root := range readRoots {
		if err := ensureToolCapabilityAccess(root, toolSIDText); err != nil {
			return isolationUnavailable(fmt.Errorf("无法授予只读目录 %s 的隔离访问权限：%w", root, err))
		}
		if !toolCapabilityAccessGranted(root, toolSIDText) {
			return isolationUnavailable(fmt.Errorf("只读目录 capability 未生效：%s", root))
		}
	}
	pathPrefix := []string{filepath.Dir(program.executable)}
	if program.root != "" && !windowsReadRootsCover(program.executable, readRoots) {
		accessErr := ensureToolCapabilityAccess(program.root, toolSIDText)
		if accessErr != nil || !toolCapabilityAccessGranted(program.executable, toolSIDText) {
			var cacheLease *contracts.FileLock
			program, cacheLease, err = mirrorToolProgram(program)
			if err != nil {
				return isolationUnavailable(fmt.Errorf("无法准备隔离进程副本：%w", err))
			}
			if cacheLease != nil {
				defer cacheLease.Release()
			}
			if err := ensureToolCapabilityAccess(program.root, toolSIDText); err != nil {
				return isolationUnavailable(err)
			}
			if !toolCapabilityAccessGranted(program.executable, toolSIDText) {
				return isolationUnavailable(fmt.Errorf("进程 capability 未覆盖执行文件：%s", program.executable))
			}
			pathPrefix = []string{filepath.Dir(program.executable)}
		}
	}
	run, err := newAppContainerRun(options.Dir, toolSID, options.Network, pathPrefix)
	if err != nil {
		return isolationUnavailable(err)
	}
	defer run.close()
	run.captureStdoutLimit = options.CaptureStdoutLimitBytes
	process, err := run.startProgram(
		program.executable,
		options.Args,
		options.Cwd,
		isolatedProcessEnvironment(options.Env, run.tempRoot),
	)
	return run.execute(options.Program, options.TimeoutSeconds, process, err)
}

func (run *appContainerRun) execute(
	command string,
	timeout float64,
	process windows.Handle,
	startErr error,
) CommandResult {
	if startErr != nil {
		message := "隔离进程启动失败：" + startErr.Error()
		return CommandResult{NotStarted: message, Output: message + "\n"}
	}
	output := NewTailBuffer(maxCommandOutputBytes)
	var stdout *PrefixBuffer
	readerCount := 1
	if run.captureStdoutLimit > 0 {
		stdout = NewPrefixBuffer(run.captureStdoutLimit)
		readerCount = 2
	}
	readerDone := make(chan error, readerCount)
	if stdout != nil {
		go func() {
			_, copyErr := io.Copy(stdout, run.stdout)
			readerDone <- copyErr
		}()
		go func() {
			_, copyErr := io.Copy(output, run.stderr)
			readerDone <- copyErr
		}()
	} else {
		go func() {
			_, copyErr := io.Copy(output, run.stdout)
			readerDone <- copyErr
		}()
	}
	attachStdout := func(result CommandResult) CommandResult {
		if stdout != nil {
			result.Stdout = stdout.Bytes()
			result.StdoutTruncated = stdout.Truncated()
		}
		return result
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- run.wait(process)
	}()
	timer := time.NewTimer(time.Duration(timeout * float64(time.Second)))
	timedOut := false
	terminated := true
	var waitErr error
	select {
	case waitErr = <-waitDone:
		timer.Stop()
	case <-timer.C:
		timedOut = true
		waitErr, terminated = waitForTermination(waitDone, func() { run.terminate(process) }, processTerminationGrace)
	}
	run.terminateDescendants()
	_ = run.stdout.Close()
	if run.stderr != nil {
		_ = run.stderr.Close()
	}
	for remaining := readerCount; remaining > 0; remaining-- {
		select {
		case <-readerDone:
		case <-time.After(5 * time.Second):
			remaining = 0
		}
	}
	text := output.String()
	if timedOut {
		if !terminated {
			text += "[进程终止未在宽限期内完成，可能仍在后台运行]\n"
		}
		return attachStdout(commandTimeout(command, timeout, text))
	}
	if waitErr != nil {
		return attachStdout(CommandResult{NotStarted: waitErr.Error(), Output: text})
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(process, &exitCode); err != nil {
		return attachStdout(CommandResult{
			NotStarted: "读取隔离命令退出码失败：" + err.Error(), Output: text,
		})
	}
	return attachStdout(commandExitResult(command, int(exitCode), text))
}

func isolationUnavailable(err error) CommandResult {
	message := "当前平台无法提供隔离执行：" + err.Error()
	return CommandResult{NotStarted: message, Output: message + "\n"}
}

func newAppContainerRun(
	workspace string,
	toolSID *windows.SID,
	network bool,
	pathPrefix []string,
) (*appContainerRun, error) {
	profile, err := appContainerName()
	if err != nil {
		return nil, err
	}
	tempLease, err := CreateCacheDirectory("isolation", "run-")
	if err != nil {
		return nil, fmt.Errorf("无法创建隔离临时目录：%w", err)
	}
	created := false
	defer func() {
		if !created {
			_ = tempLease.Close()
		}
	}()
	tempRoot := tempLease.Path
	run := &appContainerRun{
		profile: profile, workspace: workspace, tempRoot: tempRoot, tempLease: tempLease,
		pathPrefix: pathPrefix,
	}
	if toolSID != nil {
		run.capabilitySIDs = append(run.capabilitySIDs, toolSID)
	}
	if network {
		networkSIDs, networkErr := appContainerNetworkCapabilities()
		if networkErr != nil {
			return nil, networkErr
		}
		run.capabilitySIDs = append(run.capabilitySIDs, networkSIDs...)
	}
	for _, directory := range []string{"home", "tmp", "cache", "config", "go-cache"} {
		if err := os.MkdirAll(filepath.Join(tempRoot, directory), 0o700); err != nil {
			return nil, err
		}
	}
	if err := procCreateAppContainer.Find(); err != nil {
		return nil, fmt.Errorf("AppContainer API 不可用：%w", err)
	}
	name, _ := windows.UTF16PtrFromString(profile)
	display, _ := windows.UTF16PtrFromString("Tayama isolated gate")
	description, _ := windows.UTF16PtrFromString("Temporary file and network isolation for a Tayama gate command")
	result, _, callErr := procCreateAppContainer.Call(
		uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(display)),
		uintptr(unsafe.Pointer(description)),
		0,
		0,
		uintptr(unsafe.Pointer(&run.sid)),
	)
	if int32(result) < 0 || run.sid == nil {
		return nil, fmt.Errorf("无法创建 AppContainer 配置（HRESULT 0x%08x，%v）", uint32(result), callErr)
	}
	run.sidString = run.sid.String()
	if err := run.grantWorkspaceAccess(); err != nil {
		run.revokeWorkspaceAccess()
		run.deleteProfile()
		return nil, err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		run.revokeWorkspaceAccess()
		run.deleteProfile()
		return nil, fmt.Errorf("无法创建进程作业：%w", err)
	}
	run.job = job
	if err := configureJob(run.job); err != nil {
		run.revokeWorkspaceAccess()
		run.deleteProfile()
		return nil, err
	}
	created = true
	return run, nil
}

type isolatedProgram struct {
	root       string
	executable string
	name       string
}

func isolatedProgramForCommand(command, workspace string) (isolatedProgram, error) {
	token := commandToken(command)
	if token == "" || builtins[strings.ToLower(token)] {
		return isolatedProgram{}, nil
	}
	executable, err := exec.LookPath(token)
	if err != nil {
		executable = token
		if !filepath.IsAbs(executable) {
			executable = filepath.Join(workspace, executable)
		}
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return isolatedProgram{}, fmt.Errorf("工具路径无效：%w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	return isolatedProgramForExecutable(executable, workspace)
}

func windowsResolveProgram(program, cwd, workspace string) (isolatedProgram, error) {
	program = strings.TrimSpace(program)
	if program == "" {
		return isolatedProgram{}, fmt.Errorf("隔离进程缺少程序路径")
	}
	executable := program
	if !filepath.IsAbs(executable) {
		if strings.ContainsAny(executable, `/\`) {
			executable = filepath.Join(cwd, executable)
		} else {
			found, err := exec.LookPath(executable)
			if err != nil {
				return isolatedProgram{}, fmt.Errorf("找不到隔离进程程序 %s：%w", program, err)
			}
			executable = found
		}
	}
	absolute, err := filepath.Abs(executable)
	if err != nil {
		return isolatedProgram{}, fmt.Errorf("无法定位隔离进程程序：%w", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return isolatedProgram{}, fmt.Errorf("无法解析隔离进程程序：%w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return isolatedProgram{}, fmt.Errorf("无法读取隔离进程程序：%w", err)
	}
	if !info.Mode().IsRegular() {
		return isolatedProgram{}, fmt.Errorf("隔离进程程序不是普通文件：%s", resolved)
	}
	return isolatedProgramForExecutable(resolved, workspace)
}

func isolatedProgramForExecutable(executable, workspace string) (isolatedProgram, error) {
	executable, err := filepath.Abs(executable)
	if err != nil {
		return isolatedProgram{}, fmt.Errorf("工具路径无效：%w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	name := strings.TrimSuffix(filepath.Base(executable), filepath.Ext(executable))
	root := filepath.Dir(executable)
	within, err := pathWithin(workspace, root)
	if err != nil {
		return isolatedProgram{}, err
	}
	if within {
		return isolatedProgram{executable: executable, name: strings.ToLower(name)}, nil
	}
	base := filepath.Base(root)
	if strings.EqualFold(base, "bin") || strings.EqualFold(base, "scripts") {
		root = filepath.Dir(root)
	}
	if filepath.Dir(root) == root {
		return isolatedProgram{}, fmt.Errorf("拒绝为卷根目录授予工具只读权限：%s", root)
	}
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		if within, _ := pathWithin(systemRoot, root); within {
			return isolatedProgram{executable: executable, name: strings.ToLower(name)}, nil
		}
	}
	if windowsBroadReadRoot(root) {
		return isolatedProgram{}, fmt.Errorf("拒绝为宽目录授予进程只读权限：%s", root)
	}
	return isolatedProgram{
		root: root, executable: executable, name: strings.ToLower(name),
	}, nil
}

func windowsReadRootsForProcess(rawRoots []string) ([]string, error) {
	roots := []string{}
	seen := map[string]bool{}
	for _, raw := range rawRoots {
		if raw == "" || strings.TrimSpace(raw) != raw ||
			!filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
			return nil, fmt.Errorf("隔离只读目录必须是绝对清理路径：%s", raw)
		}
		resolved, err := resolveExistingDirectory(raw)
		if err != nil {
			return nil, fmt.Errorf("无法读取隔离只读目录 %s：%w", raw, err)
		}
		if windowsBroadReadRoot(resolved) {
			return nil, fmt.Errorf("拒绝对整个主目录、临时目录或系统目录授予只读访问：%s", resolved)
		}
		key := strings.ToLower(filepath.Clean(resolved))
		if !seen[key] {
			seen[key] = true
			roots = append(roots, resolved)
		}
	}
	return roots, nil
}

func windowsReadRootsCover(target string, roots []string) bool {
	for _, root := range roots {
		if within, err := pathWithin(root, target); err == nil && within {
			return true
		}
	}
	return false
}

func windowsBroadReadRoot(root string) bool {
	clean := filepath.Clean(root)
	if filepath.Dir(clean) == clean {
		return true
	}
	candidates := []string{
		os.Getenv("SystemRoot"),
		os.Getenv("WINDIR"),
		os.Getenv("USERPROFILE"),
		os.Getenv("HOME"),
		os.Getenv("LOCALAPPDATA"),
		os.Getenv("APPDATA"),
		os.Getenv("TEMP"),
		os.Getenv("TMP"),
		os.Getenv("ProgramData"),
		os.Getenv("ProgramFiles"),
		os.Getenv("ProgramFiles(x86)"),
		os.TempDir(),
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if windowsSamePath(clean, candidate) {
			return true
		}
	}
	return false
}

func windowsSamePath(left, right string) bool {
	if strings.EqualFold(filepath.Clean(left), filepath.Clean(right)) {
		return true
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	return leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo)
}

func validateIsolatedWritableRoot(root string) error {
	if windowsBroadReadRoot(root) {
		return fmt.Errorf("拒绝对系统根目录、临时目录或用户根目录授予可写访问：%s", root)
	}
	return nil
}

func validateIsolatedReadRootPath(root string) error {
	if windowsBroadReadRoot(root) {
		return fmt.Errorf("拒绝对整个主目录、临时目录或系统目录授予只读访问：%s", root)
	}
	return nil
}

func rejectIsolatedSymlinkPath(path string) error {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	remaining := strings.TrimLeft(strings.TrimPrefix(clean, volume), `\/`)
	current := volume + string(filepath.Separator)
	for _, part := range strings.Split(remaining, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("路径组件是符号链接：%s", current)
		}
		reparse, err := isReparsePoint(current)
		if err != nil {
			return err
		}
		if reparse {
			return fmt.Errorf("路径组件是重解析点：%s", current)
		}
	}
	return nil
}

// RejectSymlinkPath rejects symbolic links and reparse points in every path component.
func RejectSymlinkPath(path string) error {
	return rejectIsolatedSymlinkPath(path)
}

func isolatedPathKey(path string) string {
	return strings.ToLower(filepath.Clean(path))
}

func (run *appContainerRun) start(shell, command, cwd string) (windows.Handle, error) {
	environment := sandboxEnvironment(os.Environ(), run.tempRoot)
	return run.startWithEnvironment(shell, command, cwd, environment)
}

func (run *appContainerRun) startWithEnvironment(
	shell, command, cwd string,
	environment []string,
) (windows.Handle, error) {
	commandLine := windows.EscapeArg(shell) + ` /D /S /C "` + command + `"`
	return run.startCommand(shell, commandLine, cwd, environment)
}

func (run *appContainerRun) startProgram(
	program string,
	args []string,
	cwd string,
	environment []string,
) (windows.Handle, error) {
	command := make([]string, 0, len(args)+1)
	command = append(command, windows.EscapeArg(program))
	for _, argument := range args {
		command = append(command, windows.EscapeArg(argument))
	}
	return run.startCommand(program, strings.Join(command, " "), cwd, environment)
}

func (run *appContainerRun) startCommand(
	program, commandLine, cwd string,
	environment []string,
) (windows.Handle, error) {
	readPipe, writePipe, err := createInheritedPipe()
	if err != nil {
		return 0, err
	}
	run.stdout = os.NewFile(uintptr(readPipe), "tayama-isolated-output")
	defer windows.CloseHandle(writePipe)
	var stdoutWrite = writePipe
	var stderrRead, stderrWrite windows.Handle
	if run.captureStdoutLimit > 0 {
		stderrRead, stderrWrite, err = createInheritedPipe()
		if err != nil {
			return 0, err
		}
		run.stderr = os.NewFile(uintptr(stderrRead), "tayama-isolated-stderr")
		defer windows.CloseHandle(stderrWrite)
	}
	started := false
	defer func() {
		if !started {
			if run.stdout != nil {
				_ = run.stdout.Close()
				run.stdout = nil
			}
			if run.stderr != nil {
				_ = run.stderr.Close()
				run.stderr = nil
			}
		}
	}()

	attributes, err := windows.NewProcThreadAttributeList(3)
	if err != nil {
		return 0, err
	}
	defer attributes.Delete()
	capabilityAttributes := make([]windows.SIDAndAttributes, 0, len(run.capabilitySIDs))
	for _, sid := range run.capabilitySIDs {
		if sid == nil {
			continue
		}
		capabilityAttributes = append(capabilityAttributes, windows.SIDAndAttributes{
			Sid: sid, Attributes: windows.SE_GROUP_ENABLED,
		})
	}
	capabilities := windowsSecurityCapabilities{AppContainerSid: run.sid}
	if len(capabilityAttributes) > 0 {
		capabilities.Capabilities = &capabilityAttributes[0]
		capabilities.CapabilityCount = uint32(len(capabilityAttributes))
	}
	if err := attributes.Update(procThreadAttributeSecurityCapabilities,
		unsafe.Pointer(&capabilities), unsafe.Sizeof(capabilities)); err != nil {
		return 0, err
	}
	handles := []windows.Handle{writePipe}
	stderrTarget := writePipe
	if run.stderr != nil {
		handles = append(handles, stderrWrite)
		stderrTarget = stderrWrite
	}
	if err := attributes.Update(procThreadAttributeHandleList,
		unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return 0, err
	}
	jobs := [1]windows.Handle{run.job}
	if err := attributes.Update(procThreadAttributeJobList,
		unsafe.Pointer(&jobs[0]), unsafe.Sizeof(jobs[0])); err != nil {
		return 0, err
	}
	startup := windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{
			Cb:        uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
			Flags:     windows.STARTF_USESTDHANDLES,
			StdOutput: stdoutWrite,
			StdErr:    stderrTarget,
		},
		ProcThreadAttributeList: attributes.List(),
	}
	safeEnvironment := prependSandboxPath(environment, run.pathPrefix)
	environmentBlock := windowsEnvironmentBlock(safeEnvironment)
	application, _ := windows.UTF16PtrFromString(program)
	commandLineUTF16, _ := windows.UTF16PtrFromString(commandLine)
	currentDirectory, _ := windows.UTF16PtrFromString(cwd)
	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT |
		windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_NO_WINDOW)
	err = windows.CreateProcess(
		application,
		commandLineUTF16,
		nil,
		nil,
		true,
		flags,
		&environmentBlock[0],
		currentDirectory,
		&startup.StartupInfo,
		&run.processInfo,
	)
	if err != nil {
		return 0, err
	}
	if _, err := windows.ResumeThread(run.processInfo.Thread); err != nil {
		_ = windows.TerminateProcess(run.processInfo.Process, 1)
		return 0, fmt.Errorf("无法恢复隔离进程：%w", err)
	}
	_ = windows.CloseHandle(run.processInfo.Thread)
	run.processInfo.Thread = 0
	started = true
	return run.processInfo.Process, nil
}

func (run *appContainerRun) wait(process windows.Handle) error {
	event, err := windows.WaitForSingleObject(process, windows.INFINITE)
	if err != nil {
		return err
	}
	if event != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("等待隔离进程失败，状态 %d", event)
	}
	return nil
}

func (run *appContainerRun) terminate(process windows.Handle) {
	if run.job != 0 {
		_ = windows.TerminateJobObject(run.job, 1)
	}
	_ = windows.TerminateProcess(process, 1)
}

func (run *appContainerRun) terminateDescendants() {
	if run.job != 0 {
		_ = windows.TerminateJobObject(run.job, 0)
	}
}

func (run *appContainerRun) close() {
	if run.processInfo.Thread != 0 {
		_ = windows.CloseHandle(run.processInfo.Thread)
		run.processInfo.Thread = 0
	}
	if run.processInfo.Process != 0 {
		_ = windows.CloseHandle(run.processInfo.Process)
		run.processInfo.Process = 0
	}
	if run.job != 0 {
		_ = windows.CloseHandle(run.job)
		run.job = 0
	}
	run.revokeWorkspaceAccess()
	run.deleteProfile()
	_ = run.tempLease.Close()
	run.tempLease = nil
}

func configureJob(job windows.Handle) error {
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE |
		windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS | windows.JOB_OBJECT_LIMIT_JOB_MEMORY
	limits.BasicLimitInformation.ActiveProcessLimit = jobProcessLimit
	limits.JobMemoryLimit = jobMemoryLimitBytes
	_, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	)
	if err != nil {
		return fmt.Errorf("无法设置进程作业限制：%w", err)
	}
	return nil
}

func createInheritedPipe() (windows.Handle, windows.Handle, error) {
	attributes := windows.SecurityAttributes{
		Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
	}
	var read, write windows.Handle
	if err := windows.CreatePipe(&read, &write, &attributes, 0); err != nil {
		return 0, 0, fmt.Errorf("无法创建隔离命令管道：%w", err)
	}
	if err := windows.SetHandleInformation(write, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = windows.CloseHandle(read)
		_ = windows.CloseHandle(write)
		return 0, 0, err
	}
	return read, write, nil
}

func windowsEnvironmentBlock(environment []string) []uint16 {
	sorted := append([]string(nil), environment...)
	sort.Slice(sorted, func(left, right int) bool {
		leftName, _, _ := strings.Cut(sorted[left], "=")
		rightName, _, _ := strings.Cut(sorted[right], "=")
		return strings.ToUpper(leftName) < strings.ToUpper(rightName)
	})
	block := make([]uint16, 0, len(sorted)*16+2)
	for _, item := range sorted {
		entry, _ := windows.UTF16FromString(item)
		block = append(block, entry[:len(entry)-1]...)
		block = append(block, 0)
	}
	block = append(block, 0)
	return block
}

func appContainerName() (string, error) {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("无法生成隔离配置名称：%w", err)
	}
	return "TayamaGate." + hex.EncodeToString(random[:]), nil
}

func (run *appContainerRun) grantWorkspaceAccess() error {
	paths := []string{run.workspace, run.tempRoot}
	for _, target := range paths {
		run.aclPaths = append(run.aclPaths, target)
		if err := grantDirectoryAccess(target, run.sidString, "(OI)(CI)F"); err != nil {
			return err
		}
	}
	return nil
}

func (run *appContainerRun) revokeWorkspaceAccess() {
	for index := len(run.aclPaths) - 1; index >= 0; index-- {
		target := run.aclPaths[index]
		_, _ = runICACLS(target, "/remove", "*"+run.sidString, "/C", "/Q")
	}
	run.aclPaths = nil
}

func ensureToolCapabilityAccess(target, sidText string) error {
	absolute, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	return withToolACLLock(absolute, func() error {
		if toolCapabilityAccessGranted(absolute, sidText) {
			return nil
		}
		return grantDirectoryAccess(absolute, sidText, "(OI)(CI)RX")
	})
}

func toolCapabilityAccessGranted(target, sidText string) bool {
	output, err := runICACLS(target)
	return err == nil && strings.Contains(strings.ToUpper(string(output)), strings.ToUpper(sidText))
}

func grantDirectoryAccess(target, sidText, permission string) error {
	if err := rejectReparseTree(target); err != nil {
		return fmt.Errorf("无法授权含符号链接或重解析点的目录 %s：%v", target, err)
	}
	arguments := []string{
		target, "/grant", "*" + sidText + ":" + permission, "/C", "/Q",
	}
	output, err := runICACLS(arguments...)
	if err != nil {
		return fmt.Errorf("无法授予沙箱目录权限 %s：%v，%s", target, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func runICACLS(arguments ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := CommandContext(ctx, "icacls", arguments...)
	output := NewTailBuffer(maxCommandOutputBytes)
	command.Stdout = output
	command.Stderr = output
	err := command.Run()
	if ctx.Err() != nil {
		return []byte(output.String()), fmt.Errorf("icacls 超时")
	}
	return []byte(output.String()), err
}

func withToolACLLock(target string, operation func() error) error {
	absolute, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	digest := contracts.SHA256Bytes([]byte(strings.ToLower(filepath.Clean(absolute))))
	cache, err := contracts.CacheRoot()
	if err != nil {
		return fmt.Errorf("无法定位工具目录权限锁：%w", err)
	}
	lockPath := filepath.Join(cache, "locks", "acl", digest[:24]+".lock")
	lock, err := contracts.AcquireFileLock(lockPath, 30*time.Second)
	if err != nil {
		return fmt.Errorf("无法锁定工具目录权限：%w", err)
	}
	operationErr := operation()
	releaseErr := lock.Release()
	if operationErr != nil {
		return operationErr
	}
	return releaseErr
}

func (run *appContainerRun) deleteProfile() {
	if run.profile == "" || procDeleteAppContainer.Find() != nil {
		return
	}
	name, _ := windows.UTF16PtrFromString(run.profile)
	_, _, _ = procDeleteAppContainer.Call(uintptr(unsafe.Pointer(name)))
	if run.sid != nil {
		windows.CoTaskMemFree(unsafe.Pointer(run.sid))
		run.sid = nil
	}
}
