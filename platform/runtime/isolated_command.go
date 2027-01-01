package runtime

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// IsolatedCommandOptions describes a shell command for offline dependency
// preparation. Workspace is the only persistent writable root. Env follows
// IsolatedProcessOptions.Env semantics and ReadRoots must identify explicit,
// non-overlapping read-only directories outside Workspace.
type IsolatedCommandOptions struct {
	Command        string
	Workspace      string
	Env            []string
	TimeoutSeconds float64
	ReadRoots      []string
}

// ResolveIsolatedCommandPaths validates the writable workspace and read-only
// roots without starting a process. Callers that need to stage trusted reads
// before execution can reuse the same canonical paths.
func ResolveIsolatedCommandPaths(workspace string, rawRoots []string) (string, []string, error) {
	resolvedWorkspace, err := resolveIsolatedCommandWorkspace(workspace)
	if err != nil {
		return "", nil, err
	}
	resolvedRoots, err := resolveIsolatedReadRoots(resolvedWorkspace, rawRoots)
	if err != nil {
		return "", nil, err
	}
	return resolvedWorkspace, resolvedRoots, nil
}

// RunIsolatedCommand executes Command without network access. Persistent
// filesystem writes are confined to Workspace and per-run temporary paths.
func RunIsolatedCommand(options IsolatedCommandOptions) CommandResult {
	if strings.TrimSpace(options.Command) == "" {
		return isolationUnavailable(errors.New("隔离命令内容为空"))
	}
	if options.TimeoutSeconds <= 0 {
		return isolationUnavailable(errors.New("隔离命令超时必须大于 0"))
	}
	workspace, readRoots, err := ResolveIsolatedCommandPaths(options.Workspace, options.ReadRoots)
	if err != nil {
		return isolationUnavailable(err)
	}
	options.Workspace = workspace
	options.ReadRoots = readRoots
	return runIsolatedCommandOptions(options)
}

func resolveIsolatedCommandWorkspace(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("隔离命令缺少 Workspace")
	}
	absolute, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("无法定位隔离命令 Workspace：%w", err)
	}
	if err := rejectIsolatedSymlinkPath(absolute); err != nil {
		return "", fmt.Errorf("隔离命令 Workspace 不能经过符号链接：%w", err)
	}
	workspace, err := resolveExistingDirectory(absolute)
	if err != nil {
		return "", fmt.Errorf("无法解析隔离命令 Workspace：%w", err)
	}
	if err := validateIsolatedWritableRoot(workspace); err != nil {
		return "", err
	}
	return workspace, nil
}

func resolveIsolatedReadRoots(workspace string, rawRoots []string) ([]string, error) {
	roots := make([]string, 0, len(rawRoots))
	keys := map[string]bool{}
	for _, raw := range rawRoots {
		if raw == "" || strings.TrimSpace(raw) != raw ||
			!filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
			return nil, fmt.Errorf("隔离只读目录必须是绝对清理路径：%s", raw)
		}
		if err := rejectIsolatedSymlinkPath(raw); err != nil {
			return nil, fmt.Errorf("隔离只读目录不能经过符号链接：%s：%w", raw, err)
		}
		resolved, err := resolveExistingDirectory(raw)
		if err != nil {
			return nil, fmt.Errorf("无法读取隔离只读目录 %s：%w", raw, err)
		}
		if err := validateIsolatedReadRootPath(resolved); err != nil {
			return nil, err
		}
		if isolatedPathContains(workspace, resolved) {
			return nil, fmt.Errorf("隔离只读目录不能位于 Workspace 内：%s", resolved)
		}
		if isolatedPathContains(resolved, workspace) {
			return nil, fmt.Errorf("隔离只读目录不能覆盖 Workspace：%s", resolved)
		}
		key := isolatedPathKey(resolved)
		if keys[key] {
			return nil, fmt.Errorf("隔离只读目录重复：%s", resolved)
		}
		for _, existing := range roots {
			if isolatedPathContains(existing, resolved) ||
				isolatedPathContains(resolved, existing) {
				return nil, fmt.Errorf("隔离只读目录不能重复或互相包含：%s 与 %s", existing, resolved)
			}
		}
		keys[key] = true
		roots = append(roots, resolved)
	}
	return roots, nil
}

func isolatedPathContains(parent, target string) bool {
	if runtime.GOOS == "windows" {
		parent = strings.ToLower(parent)
		target = strings.ToLower(target)
	}
	within, err := pathWithin(parent, target)
	return err == nil && within
}
