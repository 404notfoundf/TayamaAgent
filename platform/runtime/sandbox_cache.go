package runtime

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

const sandboxCacheAutoRetention = 30 * 24 * time.Hour

type SandboxCacheCleanupOptions struct {
	ModifiedBefore time.Time
	DryRun         bool
}

type SandboxCacheCleanup struct {
	Scanned       int                       `json:"scanned"`
	Candidates    int                       `json:"candidates"`
	Removed       int                       `json:"removed"`
	Protected     int                       `json:"protected"`
	SkippedRecent int                       `json:"skipped_recent"`
	SelectedBytes int64                     `json:"selected_bytes"`
	Locks         contracts.FileLockCleanup `json:"locks"`
	Issues        []string                  `json:"issues,omitempty"`
}

func CleanSandboxCache(options SandboxCacheCleanupOptions) (SandboxCacheCleanup, error) {
	result := SandboxCacheCleanup{}
	cacheRoot, err := sandboxCacheRoot()
	if err != nil {
		return result, err
	}
	root, err := contracts.OpenDirectoryRoot(cacheRoot, false)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return result, contracts.Errorf("无法扫描沙箱工具缓存：%v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		lockNames := []string{}
		switch {
		case isSandboxTargetName(entry.Name()):
			prefix := entry.Name()[:16]
			lockNames = append(lockNames, sandboxCopyLockName(prefix), sandboxUseLockName(prefix))
		case isSandboxStageName(entry.Name()):
			if lockName, ok := sandboxStageLockName(entry.Name()); ok {
				lockNames = append(lockNames, lockName)
			}
		default:
			continue
		}
		result.Scanned++
		info, infoErr := entry.Info()
		if infoErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+infoErr.Error())
			continue
		}
		if !options.ModifiedBefore.IsZero() &&
			!info.ModTime().Before(options.ModifiedBefore) {
			result.SkippedRecent++
			continue
		}
		locks := make([]*contracts.FileLock, 0, len(lockNames))
		protected := false
		for _, lockName := range lockNames {
			if options.DryRun {
				held, probeErr := contracts.FileLockHeldInDirectory(cacheRoot, lockName)
				if probeErr != nil {
					result.Issues = append(result.Issues, entry.Name()+"："+probeErr.Error())
					protected = true
					break
				}
				if held {
					protected = true
					break
				}
				continue
			}
			lock, acquired, lockErr := contracts.TryAcquireFileLockInDirectory(cacheRoot, lockName)
			if lockErr != nil {
				result.Issues = append(result.Issues, entry.Name()+"："+lockErr.Error())
				protected = true
				break
			}
			if !acquired {
				protected = true
				break
			}
			locks = append(locks, lock)
		}
		if protected {
			result.Protected++
			releaseSandboxLocks(locks)
			continue
		}
		result.Candidates++
		if isSandboxTargetName(entry.Name()) {
			result.SelectedBytes += directoryBytes(filepath.Join(cacheRoot, entry.Name()))
		}
		if !options.DryRun {
			if removeErr := contracts.RemoveAllAtRoot(root, entry.Name()); removeErr != nil {
				result.Issues = append(result.Issues, entry.Name()+"："+removeErr.Error())
			} else {
				result.Removed++
			}
		}
		for index := len(locks) - 1; index >= 0; index-- {
			if releaseErr := locks[index].Release(); releaseErr != nil {
				result.Issues = append(result.Issues, entry.Name()+"："+releaseErr.Error())
			}
		}
	}
	locks, err := contracts.ReclaimFileLocks(cacheRoot, options.ModifiedBefore, options.DryRun)
	if err != nil {
		return result, err
	}
	result.Locks = locks
	return result, nil
}

func sandboxCacheRoot() (string, error) {
	cache, err := contracts.CacheRoot()
	if err != nil {
		return "", contracts.Errorf("无法定位沙箱工具缓存目录：%v", err)
	}
	return filepath.Abs(filepath.Join(cache, "sandbox-tools"))
}

func isSandboxTargetName(name string) bool {
	return len(name) == 24 && isLowerHex(name)
}

func isSandboxStageName(name string) bool {
	if strings.HasPrefix(name, ".stage-") {
		return len(name) > len(".stage-")
	}
	_, ok := sandboxStageLockName(name)
	return ok
}

func sandboxStageLockName(name string) (string, bool) {
	if !strings.HasPrefix(name, ".") {
		return "", false
	}
	rest := strings.TrimPrefix(name, ".")
	index := strings.Index(rest, "-stage-")
	if index != 16 || !isLowerHex(rest[:index]) || index+len("-stage-") == len(rest) {
		return "", false
	}
	return sandboxCopyLockName(rest[:index]), true
}

func sandboxCopyLockName(prefix string) string {
	return "." + prefix + ".copy.lock"
}

func sandboxUseLockName(prefix string) string {
	return "." + prefix + ".use.lock"
}

func releaseSandboxLocks(locks []*contracts.FileLock) {
	for index := len(locks) - 1; index >= 0; index-- {
		_ = locks[index].Release()
	}
}

func isLowerHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') {
			return false
		}
	}
	return value != ""
}

func directoryBytes(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}
