//go:build windows

package runtime

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"tayamaagent.local/platform/contracts"
)

var sandboxLockCleanupOnce sync.Once

func mirrorToolProgram(program isolatedProgram) (isolatedProgram, *contracts.FileLock, error) {
	cacheRoot, err := sandboxCacheRoot()
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	root, err := contracts.OpenDirectoryRoot(cacheRoot, true)
	if err != nil {
		return isolatedProgram{}, nil, fmt.Errorf("无法打开工具缓存目录：%w", err)
	}
	defer root.Close()
	key, err := toolCacheKey(program)
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	copyLock, err := contracts.AcquireFileLockInDirectory(
		cacheRoot, sandboxCopyLockName(key[:16]), 30*time.Second,
	)
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	defer copyLock.Release()
	sandboxLockCleanupOnce.Do(func() {
		_, _ = CleanSandboxCache(SandboxCacheCleanupOptions{
			ModifiedBefore: time.Now().Add(-sandboxCacheAutoRetention),
		})
	})
	stagePrefix := "." + key[:16] + "-stage-"
	if err := cleanupToolStagesAtRoot(root, stagePrefix); err != nil {
		return isolatedProgram{}, nil, err
	}
	relative, err := filepath.Rel(program.root, program.executable)
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return isolatedProgram{}, nil, fmt.Errorf("工具执行文件越出工具目录：%s", program.executable)
	}
	targetName := key[:24]
	mirrored := isolatedProgram{
		root: filepath.Join(cacheRoot, targetName), executable: filepath.Join(cacheRoot, targetName, relative),
	}
	targetInfo, statErr := root.Lstat(targetName)
	if statErr == nil && targetInfo.Mode()&os.ModeSymlink != 0 {
		return isolatedProgram{}, nil, fmt.Errorf("工具缓存不能是符号链接：%s", targetName)
	}
	if statErr == nil && !targetInfo.IsDir() {
		return isolatedProgram{}, nil, fmt.Errorf("工具缓存不是目录：%s", targetName)
	}
	if statErr == nil {
		executable, info, inspectErr := contracts.InspectFileAtRoot(
			root,
			filepath.Join(targetName, relative),
		)
		if inspectErr == nil && executable != nil && info.Mode().IsRegular() {
			_ = executable.Close()
			touchToolCache(mirrored.root)
			useLease, leaseErr := contracts.AcquireSharedFileLockInDirectory(
				cacheRoot, sandboxUseLockName(key[:16]), 30*time.Second,
			)
			if leaseErr != nil {
				return isolatedProgram{}, nil, leaseErr
			}
			return mirrored, useLease, nil
		}
		if inspectErr != nil && !os.IsNotExist(inspectErr) {
			return isolatedProgram{}, nil, fmt.Errorf("无法检查工具缓存：%w", inspectErr)
		}
		if executable != nil {
			_ = executable.Close()
		}
		return isolatedProgram{}, nil, fmt.Errorf("工具缓存不完整：%s", mirrored.root)
	}
	if !os.IsNotExist(statErr) {
		return isolatedProgram{}, nil, statErr
	}
	stageName, err := contracts.MkdirTempAtRoot(root, ".", stagePrefix)
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	stageRemoved := false
	defer func() {
		if !stageRemoved {
			_ = contracts.RemoveAllAtRoot(root, stageName)
		}
	}()
	stagePath := filepath.Join(cacheRoot, stageName)
	stageRoot, err := contracts.OpenDirectoryRoot(stagePath, false)
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	copyErr := copyToolTree(program, stageRoot)
	closeErr := stageRoot.Close()
	if copyErr != nil {
		return isolatedProgram{}, nil, copyErr
	}
	if closeErr != nil {
		return isolatedProgram{}, nil, closeErr
	}
	if _, err := root.Lstat(targetName); err == nil {
		return isolatedProgram{}, nil, fmt.Errorf("工具缓存已存在：%s", targetName)
	} else if !os.IsNotExist(err) {
		return isolatedProgram{}, nil, err
	}
	if err := contracts.ReplaceFileAtRoot(root, stageName, targetName); err != nil {
		return isolatedProgram{}, nil, fmt.Errorf("无法提交工具缓存：%w", err)
	}
	stageRemoved = true
	touchToolCache(mirrored.root)
	useLease, err := contracts.AcquireSharedFileLockInDirectory(
		cacheRoot, sandboxUseLockName(key[:16]), 30*time.Second,
	)
	if err != nil {
		return isolatedProgram{}, nil, err
	}
	return mirrored, useLease, nil
}

func touchToolCache(path string) {
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

func cleanupToolStages(cacheRoot, prefix string) error {
	root, err := contracts.OpenDirectoryRoot(cacheRoot, false)
	if err != nil {
		return err
	}
	defer root.Close()
	return cleanupToolStagesAtRoot(root, prefix)
}

func cleanupToolStagesAtRoot(root *os.Root, prefix string) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if err := contracts.RemoveAllAtRoot(root, entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

func toolCacheKey(program isolatedProgram) (string, error) {
	executable, err := os.Stat(program.executable)
	if err != nil {
		return "", err
	}
	root, err := os.Stat(program.root)
	if err != nil {
		return "", err
	}
	identity := strings.Join([]string{
		"v2",
		strings.ToLower(filepath.Clean(program.root)),
		strings.ToLower(filepath.Clean(program.executable)),
		strconv.FormatInt(executable.Size(), 10),
		strconv.FormatInt(executable.ModTime().UnixNano(), 10),
		strconv.FormatInt(root.ModTime().UnixNano(), 10),
	}, "\n")
	return contracts.SHA256Bytes([]byte(identity)), nil
}

func copyToolTree(program isolatedProgram, targetRoot *os.Root) error {
	kind := toolKind(program)
	return filepath.WalkDir(program.root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		reparse, err := isReparsePoint(path)
		if err != nil {
			return err
		}
		if reparse {
			return fmt.Errorf("工具目录不能包含符号链接或重解析点：%s", path)
		}
		relative, err := filepath.Rel(program.root, path)
		if err != nil {
			return err
		}
		if skipToolPath(relative, entry.IsDir(), kind) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return contracts.MkdirAllAtRoot(targetRoot, relative, 0o755)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("工具目录包含不支持的文件类型：%s", path)
		}
		return copyToolFile(path, relative, targetRoot)
	})
}

func toolKind(program isolatedProgram) string {
	if strings.HasPrefix(program.name, "python") {
		return "python"
	}
	if strings.EqualFold(program.name, "npm") || strings.EqualFold(program.name, "npx") {
		return "npm"
	}
	if strings.EqualFold(program.name, "pnpm") || strings.EqualFold(program.name, "pnpx") {
		return "pnpm"
	}
	root := strings.ToLower(program.root)
	if _, err := os.Stat(filepath.Join(program.root, "node.exe")); err == nil {
		return "node"
	}
	if strings.Contains(root, "nodejs") || strings.Contains(root, "node") {
		return "node"
	}
	return ""
}

func skipToolPath(relative string, directory bool, kind string) bool {
	clean := strings.ToLower(filepath.ToSlash(filepath.Clean(relative)))
	if clean == "." {
		return false
	}
	if kind == "python" {
		return skipPythonPath(clean, directory)
	}
	if kind == "node" || kind == "npm" || kind == "pnpm" {
		return skipNodePath(clean, directory, kind)
	}
	return false
}

func skipPythonPath(relative string, directory bool) bool {
	parts := strings.Split(relative, "/")
	if directory {
		switch parts[0] {
		case "doc", "tcl", "tools":
			return true
		}
		if parts[len(parts)-1] == "__pycache__" || strings.HasSuffix(relative, "/test") &&
			(len(parts) <= 2 || parts[0] == "lib") {
			return true
		}
	}
	return len(parts) == 1 && (parts[0] == "news.txt" || parts[0] == "license.txt")
}

func skipNodePath(relative string, directory bool, kind string) bool {
	parts := strings.Split(relative, "/")
	if directory && parts[0] == "node_modules" && len(parts) == 2 {
		switch kind {
		case "npm":
			return parts[1] != "npm"
		case "pnpm":
			return parts[1] != "pnpm"
		default:
			return true
		}
	}
	if directory && (parts[0] == "include" || parts[0] == "share") {
		return true
	}
	return kind == "node" && parts[0] == "node_modules"
}

func copyToolFile(source, relative string, targetRoot *os.Root) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	output, err := targetRoot.OpenFile(relative, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	syncErr := output.Sync()
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

func isReparsePoint(path string) (bool, error) {
	pointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	attributes, err := windows.GetFileAttributes(pointer)
	if err != nil {
		return false, err
	}
	return attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}

func rejectReparseTree(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		reparse, err := isReparsePoint(path)
		if err != nil {
			return err
		}
		if reparse {
			return fmt.Errorf("目录不能包含符号链接或重解析点：%s", path)
		}
		return nil
	})
}

func rewriteCommandExecutable(command, executable string) string {
	match := firstToken.FindStringSubmatchIndex(command)
	if len(match) < 6 {
		return command
	}
	if match[2] >= 0 {
		return command[:match[2]] + executable + command[match[3]:]
	}
	return command[:match[4]] + `"` + executable + `"` + command[match[5]:]
}
