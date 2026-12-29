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
	fileMounts, files, err := openUnixSandboxFiles(readFiles)
	if err != nil {
		return isolationUnavailable(err)
	}
	defer closeFiles(files)
	bubblewrap, err := exec.LookPath("bwrap")
	if err != nil {
		return isolationUnavailable(fmt.Errorf("缺少 bubblewrap（bwrap）"))
	}
	arguments := unixSandboxArgumentsWithFiles(
		workspace, unixSandboxTempRoot, readRoots, fileMounts,
	)
	arguments[len(arguments)-1] = command
	ctx, cancel := context.WithTimeout(
		context.Background(), time.Duration(timeout*float64(time.Second)),
	)
	defer cancel()
	process := CommandContext(ctx, bubblewrap, arguments...)
	process.ExtraFiles = files
	process.Dir = workspace
	process.Env = sandboxEnvironment(os.Environ(), unixSandboxTempRoot)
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

func openUnixSandboxFiles(paths []string) ([]unixSandboxFileMount, []*os.File, error) {
	mounts := make([]unixSandboxFileMount, 0, len(paths))
	files := make([]*os.File, 0, len(paths))
	for _, name := range paths {
		file, err := os.Open(name)
		if err != nil {
			closeFiles(files)
			return nil, nil, fmt.Errorf("无法打开隔离命令工具：%w", err)
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			closeFiles(files)
			return nil, nil, fmt.Errorf("无法读取隔离命令工具属性：%w", err)
		}
		if !info.Mode().IsRegular() {
			file.Close()
			closeFiles(files)
			return nil, nil, fmt.Errorf("隔离命令工具不是普通文件：%s", name)
		}
		files = append(files, file)
		mounts = append(mounts, unixSandboxFileMount{
			Path:       name,
			Descriptor: 2 + len(files),
			Mode:       info.Mode().Perm() | 0o500,
		})
	}
	return mounts, files, nil
}

func closeFiles(files []*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}

func unixSandboxReadRootsForCommand(command, workspace string) ([]string, []string, error) {
	roots := []string{}
	files := []string{}
	seen := map[string]bool{}
	for _, root := range unixSandboxReadRoots {
		if info, err := os.Stat(root); err == nil && info.IsDir() {
			roots = append(roots, root)
			seen[root] = true
		}
	}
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
	if !seen[root] {
		roots = append(roots, root)
	}
	return roots, files, nil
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

func isolationUnavailable(err error) CommandResult {
	message := "当前平台无法提供隔离执行：" + err.Error()
	return CommandResult{NotStarted: message, Output: message + "\n"}
}
