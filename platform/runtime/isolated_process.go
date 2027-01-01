package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
)

// IsolatedProcessOptions describes a direct process invocation that must run
// inside the platform sandbox. Env is used as-is and never inherits variables
// from the parent process when non-nil.
type IsolatedProcessOptions struct {
	Program                 string
	Args                    []string
	Dir                     string
	Cwd                     string
	Env                     []string
	TimeoutSeconds          float64
	Network                 bool
	ReadRoots               []string
	CaptureStdoutLimitBytes int
}

// RunIsolatedProcess starts a direct executable without a shell and confines
// its writable filesystem view to Dir and per-run temporary directories. Cwd
// defaults to Dir and must resolve inside Dir when provided.
func RunIsolatedProcess(options IsolatedProcessOptions) CommandResult {
	if strings.TrimSpace(options.Program) == "" {
		return isolationUnavailable(errors.New("隔离进程缺少 Program"))
	}
	if options.TimeoutSeconds <= 0 {
		return isolationUnavailable(errors.New("隔离进程超时必须大于 0"))
	}
	if options.CaptureStdoutLimitBytes < 0 {
		return isolationUnavailable(errors.New("隔离进程标准输出上限不能为负数"))
	}
	writableRoot, cwd, err := resolveIsolatedProcessDirectories(options.Dir, options.Cwd)
	if err != nil {
		return isolationUnavailable(err)
	}
	options.Dir = writableRoot
	options.Cwd = cwd
	return runIsolatedProcess(options)
}

func resolveIsolatedProcessDirectories(directory, cwd string) (string, string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", "", errors.New("隔离进程缺少可写根目录 Dir")
	}
	writableRoot, err := filepath.Abs(directory)
	if err != nil {
		return "", "", fmt.Errorf("无法定位隔离可写根目录：%w", err)
	}
	writableRoot, err = resolveExistingDirectory(writableRoot)
	if err != nil {
		return "", "", fmt.Errorf("无法解析隔离可写根目录：%w", err)
	}
	if err := validateIsolatedWritableRoot(writableRoot); err != nil {
		return "", "", err
	}
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return writableRoot, writableRoot, nil
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(writableRoot, cwd)
	}
	cwd, err = resolveExistingDirectory(cwd)
	if err != nil {
		return "", "", fmt.Errorf("无法解析隔离进程工作目录：%w", err)
	}
	inside, withinErr := pathWithin(writableRoot, cwd)
	if withinErr != nil || !inside {
		return "", "", errors.New("隔离进程工作目录必须位于 Dir 内：" + cwd)
	}
	return writableRoot, cwd, nil
}

func resolveExistingDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s 不是目录", absolute)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err = os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s 不是目录", resolved)
	}
	return resolved, nil
}

func pathWithin(directory, target string) (bool, error) {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return false, err
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return false, err
	}
	relative, err := filepath.Rel(directory, target)
	if err != nil {
		return false, nil
	}
	if relative == "." || relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return true, nil
	}
	if goruntime.GOOS != "windows" {
		return false, nil
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		return false, nil
	}
	for current := target; ; current = filepath.Dir(current) {
		currentInfo, err := os.Stat(current)
		if err == nil && os.SameFile(directoryInfo, currentInfo) {
			return true, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
	}
}
