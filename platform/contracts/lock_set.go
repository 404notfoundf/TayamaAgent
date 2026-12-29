package contracts

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const lockSetRegistryName = ".tayama-locks.lock"

type FileLockCleanup struct {
	Scanned       int      `json:"scanned"`
	Candidates    int      `json:"candidates"`
	Removed       int      `json:"removed"`
	Protected     int      `json:"protected"`
	SkippedRecent int      `json:"skipped_recent"`
	Reclaimable   int64    `json:"reclaimable_bytes"`
	Issues        []string `json:"issues,omitempty"`
}

// AcquireFileLockInDirectory keeps lock creation and reclamation serialized
// without holding a file descriptor open while waiting for the target lock.
func AcquireFileLockInDirectory(
	directory, name string,
	timeout time.Duration,
) (*FileLock, error) {
	return acquireFileLockInDirectory(directory, name, timeout, true)
}

func AcquireSharedFileLockInDirectory(
	directory, name string,
	timeout time.Duration,
) (*FileLock, error) {
	return acquireFileLockInDirectory(directory, name, timeout, false)
}

func acquireFileLockInDirectory(
	directory, name string,
	timeout time.Duration,
	exclusive bool,
) (*FileLock, error) {
	directory, err := lockSetDirectory(directory)
	if err != nil {
		return nil, err
	}
	if !validLockSetName(name) {
		return nil, Errorf("锁文件名无效：%s", name)
	}
	deadline := time.Now().Add(timeout)
	for {
		registry, err := acquireLockSetRegistry(directory, time.Until(deadline))
		if err != nil {
			return nil, err
		}
		target, acquired, lockErr := tryLockSetFile(
			filepath.Join(directory, name), exclusive,
		)
		releaseErr := registry.Release()
		if lockErr != nil {
			return nil, lockErr
		}
		if releaseErr != nil {
			if target != nil {
				_ = target.Release()
			}
			return nil, releaseErr
		}
		if acquired {
			return target, nil
		}
		if time.Now().After(deadline) {
			return nil, Errorf("等待文件锁超时：%s", filepath.Join(directory, name))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TryAcquireFileLockInDirectory(directory, name string) (*FileLock, bool, error) {
	directory, err := lockSetDirectory(directory)
	if err != nil {
		return nil, false, err
	}
	if !validLockSetName(name) {
		return nil, false, Errorf("锁文件名无效：%s", name)
	}
	registry, err := acquireLockSetRegistry(directory, 10*time.Second)
	if err != nil {
		return nil, false, err
	}
	target, acquired, lockErr := tryLockSetFile(filepath.Join(directory, name), true)
	releaseErr := registry.Release()
	if lockErr != nil {
		return nil, false, lockErr
	}
	if releaseErr != nil {
		if target != nil {
			_ = target.Release()
		}
		return nil, false, releaseErr
	}
	if !acquired {
		return nil, false, nil
	}
	return target, true, nil
}

// FileLockHeldInDirectory checks an existing lock without creating files.
// It is intended for previews; mutating operations must use the coordinated
// acquire or reclaim functions.
func FileLockHeldInDirectory(directory, name string) (bool, error) {
	directory, err := lockSetDirectory(directory)
	if err != nil {
		return false, err
	}
	if !validLockSetName(name) {
		return false, Errorf("锁文件名无效：%s", name)
	}
	root, err := OpenDirectoryRoot(directory, false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer root.Close()
	file, err := OpenRegularFileAtRoot(root, name, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	acquired, lockErr := tryFileLockMode(file, true)
	closeErr := file.Close()
	if lockErr != nil {
		return false, lockErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return !acquired, nil
}

// ReclaimFileLocks removes inactive lock files from a dedicated lock
// directory. Active locks are detected by acquiring them under the registry
// lock; creation and deletion never race into two independent lock files.
func ReclaimFileLocks(
	directory string,
	modifiedBefore time.Time,
	dryRun bool,
) (FileLockCleanup, error) {
	result := FileLockCleanup{}
	absolute, err := lockSetDirectory(directory)
	if err != nil {
		return result, err
	}
	root, err := OpenDirectoryRoot(absolute, false)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer root.Close()
	var registry *FileLock
	if !dryRun {
		registry, err = acquireLockSetRegistry(absolute, 10*time.Second)
		if err != nil {
			return result, err
		}
	}
	entries, readErr := fs.ReadDir(root.FS(), ".")
	if readErr != nil {
		if registry != nil {
			_ = registry.Release()
		}
		return result, Errorf("无法扫描锁目录：%v", readErr)
	}
	for _, entry := range entries {
		if entry.Name() == lockSetRegistryName || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		result.Scanned++
		info, infoErr := entry.Info()
		if infoErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+infoErr.Error())
			continue
		}
		if !info.Mode().IsRegular() {
			result.Issues = append(result.Issues, entry.Name()+"：锁路径不是普通文件")
			continue
		}
		if !modifiedBefore.IsZero() && !info.ModTime().Before(modifiedBefore) {
			result.SkippedRecent++
			continue
		}
		if dryRun {
			held, probeErr := FileLockHeldInDirectory(absolute, entry.Name())
			if probeErr != nil {
				result.Issues = append(result.Issues, entry.Name()+"："+probeErr.Error())
				continue
			}
			if held {
				result.Protected++
				continue
			}
			result.Candidates++
			result.Reclaimable += info.Size()
			continue
		}
		lock, acquired, lockErr := tryLockSetFile(
			filepath.Join(absolute, entry.Name()), true,
		)
		if lockErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+lockErr.Error())
			continue
		}
		if !acquired {
			result.Protected++
			continue
		}
		result.Candidates++
		result.Reclaimable += info.Size()
		releaseErr := lock.Release()
		if releaseErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+releaseErr.Error())
			continue
		}
		if removeErr := RemoveFileAtRoot(root, entry.Name()); removeErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+removeErr.Error())
			continue
		}
		result.Removed++
	}
	if registry != nil {
		releaseErr := registry.Release()
		if releaseErr != nil {
			return result, releaseErr
		}
	}
	return result, nil
}

func acquireLockSetRegistry(directory string, timeout time.Duration) (*FileLock, error) {
	lock, err := AcquireFileLock(filepath.Join(directory, lockSetRegistryName), timeout)
	if err != nil {
		return nil, Errorf("无法锁定锁集合：%v", err)
	}
	return lock, nil
}

func tryLockSetFile(path string, exclusive bool) (*FileLock, bool, error) {
	file, err := openLockFile(path)
	if err != nil {
		return nil, false, err
	}
	acquired, lockErr := tryFileLockMode(file, exclusive)
	if lockErr != nil {
		_ = file.Close()
		return nil, false, lockErr
	}
	if !acquired {
		_ = file.Close()
		return nil, false, nil
	}
	return &FileLock{file: file}, true, nil
}

func lockSetDirectory(directory string) (string, error) {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

func validLockSetName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		name != lockSetRegistryName && filepath.Base(name) == name &&
		!strings.ContainsAny(name, `/\`)
}
