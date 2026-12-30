//go:build !windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"
)

var unixSandboxReadRoots = []string{
	"/bin",
	"/sbin",
	"/lib",
	"/lib32",
	"/lib64",
	"/usr/bin",
	"/usr/sbin",
	"/usr/lib",
	"/usr/lib32",
	"/usr/lib64",
	"/usr/libexec",
	"/usr/include",
	"/usr/share",
	"/usr/local/bin",
	"/usr/local/lib",
	"/usr/local/libexec",
	"/usr/local/include",
	"/usr/local/share",
}

func runIsolatedCommand(command, cwd string, timeout float64) CommandResult {
	if goruntime.GOOS == "darwin" {
		return isolationUnavailable(fmt.Errorf("macOS 尚未提供受支持的 Gate 隔离执行器"))
	}
	workspace, err := filepath.Abs(cwd)
	if err != nil {
		return isolationUnavailable(fmt.Errorf("无法定位门禁副本：%w", err))
	}
	readRoots, readFiles, err := unixSandboxReadRootsForCommand(command, workspace)
	if err != nil {
		return isolationUnavailable(err)
	}
	return executeUnixIsolatedCommand(
		command, workspace, readRoots, readFiles,
		timeout, sandboxEnvironment(os.Environ(), unixSandboxTempRoot),
	)
}

func runIsolatedCommandOptions(options IsolatedCommandOptions) CommandResult {
	if goruntime.GOOS == "darwin" {
		return isolationUnavailable(fmt.Errorf("macOS 尚未提供受支持的 Gate 隔离执行器"))
	}
	readRoots, readFiles, err := unixSandboxReadRootsForCommand(options.Command, options.Workspace)
	if err != nil {
		return isolationUnavailable(err)
	}
	for _, root := range options.ReadRoots {
		readRoots, err = unixAddReadRoot(readRoots, root)
		if err != nil {
			return isolationUnavailable(err)
		}
	}
	return executeUnixIsolatedCommand(
		options.Command, options.Workspace, readRoots, readFiles,
		options.TimeoutSeconds,
		isolatedProcessEnvironment(options.Env, unixSandboxTempRoot),
	)
}

func executeUnixIsolatedCommand(
	command, workspace string,
	readRoots, readFiles []string,
	timeout float64,
	environment []string,
) CommandResult {
	bubblewrap, err := exec.LookPath("bwrap")
	if err != nil {
		return isolationUnavailable(fmt.Errorf("缺少 bubblewrap（bwrap）"))
	}
	arguments := unixSandboxArgumentsWithFiles(workspace, unixSandboxTempRoot, readRoots, readFiles)
	arguments[len(arguments)-1] = command
	ctx, cancel := context.WithTimeout(
		context.Background(), time.Duration(timeout*float64(time.Second)),
	)
	defer cancel()
	process := CommandContext(ctx, bubblewrap, arguments...)
	process.Dir = workspace
	process.Env = environment
	output := NewTailBuffer(maxCommandOutputBytes)
	process.Stdout = output
	process.Stderr = output
	if err := process.Start(); err != nil {
		return isolationUnavailable(err)
	}
	waitErr := process.Wait()
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	return commandResult(command, timeout, waitErr, output.String(), timedOut)
}

func runIsolatedProcess(options IsolatedProcessOptions) CommandResult {
	if goruntime.GOOS == "darwin" {
		return isolationUnavailable(fmt.Errorf("macOS 尚未提供受支持的隔离执行器"))
	}
	program, err := unixResolveProgram(options.Program, options.Cwd)
	if err != nil {
		return isolationUnavailable(err)
	}
	readRoots, readFiles, err := unixSandboxReadRootsForExecutable(program, options.Dir)
	if err != nil {
		return isolationUnavailable(err)
	}
	for _, root := range options.ReadRoots {
		readRoots, err = unixAddReadRoot(readRoots, root)
		if err != nil {
			return isolationUnavailable(err)
		}
	}
	bubblewrap, err := exec.LookPath("bwrap")
	if err != nil {
		return isolationUnavailable(fmt.Errorf("缺少 bubblewrap（bwrap）"))
	}
	arguments := unixSandboxArgumentsForProcess(
		options.Dir, options.Cwd, unixSandboxTempRoot, readRoots, readFiles,
		options.Network, program, options.Args,
	)
	ctx, cancel := context.WithTimeout(
		context.Background(), time.Duration(options.TimeoutSeconds*float64(time.Second)),
	)
	defer cancel()
	process := CommandContext(ctx, bubblewrap, arguments...)
	process.Dir = options.Cwd
	process.Env = isolatedProcessEnvironment(options.Env, unixSandboxTempRoot)
	output := NewTailBuffer(maxCommandOutputBytes)
	var stdout *PrefixBuffer
	if options.CaptureStdoutLimitBytes > 0 {
		stdout = NewPrefixBuffer(options.CaptureStdoutLimitBytes)
		process.Stdout = stdout
		process.Stderr = output
	} else {
		process.Stdout = output
		process.Stderr = output
	}
	if err := process.Start(); err != nil {
		return isolationUnavailable(err)
	}
	waitErr := process.Wait()
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	result := commandResult(
		options.Program, options.TimeoutSeconds, waitErr, output.String(), timedOut,
	)
	if stdout != nil {
		result.Stdout = stdout.Bytes()
		result.StdoutTruncated = stdout.Truncated()
	}
	return result
}

func unixResolveProgram(program, workspace string) (string, error) {
	program = strings.TrimSpace(program)
	if program == "" {
		return "", fmt.Errorf("隔离进程缺少程序路径")
	}
	resolved := program
	if !filepath.IsAbs(resolved) {
		if strings.ContainsAny(resolved, `/\`) {
			resolved = filepath.Join(workspace, resolved)
		} else {
			found, err := exec.LookPath(resolved)
			if err != nil {
				return "", fmt.Errorf("找不到隔离进程程序 %s：%w", program, err)
			}
			resolved = found
		}
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("无法定位隔离进程程序：%w", err)
	}
	if target, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = target
	} else {
		return "", fmt.Errorf("无法解析隔离进程程序：%w", err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("无法读取隔离进程程序：%w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("隔离进程程序不是普通文件：%s", absolute)
	}
	return absolute, nil
}

func unixSandboxReadRootsForCommand(command, workspace string) ([]string, []string, error) {
	roots, files := unixSandboxBaseReadRoots()
	token := commandToken(command)
	if token == "" || builtins[strings.ToLower(token)] {
		return roots, files, nil
	}
	executable, err := exec.LookPath(token)
	if err != nil {
		return roots, files, nil
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return nil, nil, fmt.Errorf("无法定位命令工具：%w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	return unixAppendExecutableReadRoot(roots, files, executable, workspace)
}

func unixSandboxReadRootsForExecutable(executable, workspace string) ([]string, []string, error) {
	roots, files := unixSandboxBaseReadRoots()
	return unixAppendExecutableReadRoot(roots, files, executable, workspace)
}

func unixSandboxBaseReadRoots() ([]string, []string) {
	roots := []string{}
	seen := map[string]bool{}
	for _, root := range unixSandboxReadRoots {
		if info, err := os.Stat(root); err == nil && info.IsDir() && !seen[root] {
			roots = append(roots, root)
			seen[root] = true
		}
	}
	return roots, []string{}
}

func unixAppendExecutableReadRoot(
	roots, files []string,
	executable, workspace string,
) ([]string, []string, error) {
	if within(workspace, executable) || unixPathCovered(executable, roots) {
		return roots, files, nil
	}
	root := unixExecutableRoot(executable)
	if unixBroadReadRoot(root) {
		info, statErr := os.Stat(executable)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("命令工具不是可读取的普通文件：%s", executable)
		}
		files = append(files, executable)
		return roots, files, nil
	}
	seen := map[string]bool{}
	for _, existing := range roots {
		seen[existing] = true
	}
	if !seen[root] {
		roots = append(roots, root)
	}
	return roots, files, nil
}

func unixAddReadRoot(roots []string, root string) ([]string, error) {
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, fmt.Errorf("隔离只读目录必须是绝对清理路径：%s", root)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("无法读取隔离只读目录 %s：%w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("隔离只读路径不是目录：%s", root)
	}
	if unixBroadReadRoot(root) {
		return nil, fmt.Errorf("拒绝对整个主目录或系统目录授予只读访问：%s", root)
	}
	seen := map[string]bool{}
	for _, existing := range roots {
		seen[existing] = true
	}
	if !seen[root] {
		roots = append(roots, root)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(root); resolveErr == nil && resolved != root {
		if unixBroadReadRoot(resolved) {
			return nil, fmt.Errorf("只读目录解析到不允许的宽目录：%s", resolved)
		}
		if !seen[resolved] {
			roots = append(roots, resolved)
		}
	}
	return roots, nil
}

func unixPathCovered(target string, roots []string) bool {
	for _, root := range roots {
		if within(root, target) {
			return true
		}
	}
	return false
}

func unixExecutableRoot(executable string) string {
	root := filepath.Dir(executable)
	for directory := root; directory != filepath.Dir(directory); directory = filepath.Dir(directory) {
		switch filepath.Base(directory) {
		case "bin", "sbin", "shims":
			return filepath.Clean(filepath.Dir(directory))
		}
		if directory == filepath.Dir(root) {
			break
		}
	}
	return filepath.Clean(root)
}

func unixBroadReadRoot(root string) bool {
	switch filepath.Clean(root) {
	case "/", "/home", "/Users", "/root", "/opt", "/var", "/run",
		"/mnt", "/media", "/srv", "/tmp", "/etc", "/proc", "/sys", "/dev",
		"/usr", "/usr/local":
		return true
	default:
		return false
	}
}

func validateIsolatedWritableRoot(root string) error {
	clean := filepath.Clean(root)
	if unixBroadReadRoot(clean) {
		return fmt.Errorf("拒绝对系统根目录、临时目录或用户根目录授予可写访问：%s", clean)
	}
	if home, err := os.UserHomeDir(); err == nil && clean == filepath.Clean(home) {
		return fmt.Errorf("拒绝对整个用户主目录授予可写访问：%s", clean)
	}
	return nil
}

func validateIsolatedReadRootPath(root string) error {
	clean := filepath.Clean(root)
	if unixBroadReadRoot(clean) {
		return fmt.Errorf("拒绝对系统根目录或临时目录授予只读访问：%s", clean)
	}
	if home, err := os.UserHomeDir(); err == nil && clean == filepath.Clean(home) {
		return fmt.Errorf("拒绝对整个用户主目录授予只读访问：%s", clean)
	}
	return nil
}

func rejectIsolatedSymlinkPath(path string) error {
	clean := filepath.Clean(path)
	current := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	for _, part := range parts {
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
	}
	return nil
}

// RejectSymlinkPath rejects symbolic links in every existing path component.
func RejectSymlinkPath(path string) error {
	return rejectIsolatedSymlinkPath(path)
}

func isolatedPathKey(path string) string {
	return filepath.Clean(path)
}

func isolationUnavailable(err error) CommandResult {
	message := "当前平台无法提供隔离执行：" + err.Error()
	return CommandResult{NotStarted: message, Output: message + "\n"}
}
