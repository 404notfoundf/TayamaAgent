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

const cacheLeaseRegistryName = ".tayama-locks.lock"

type CacheDirectoryCleanupOptions struct {
	ModifiedBefore time.Time
	DryRun         bool
}

type CacheDirectoryCleanup struct {
	Scanned       int                       `json:"scanned"`
	Candidates    int                       `json:"candidates"`
	Removed       int                       `json:"removed"`
	Protected     int                       `json:"protected"`
	SkippedRecent int                       `json:"skipped_recent"`
	SelectedBytes int64                     `json:"selected_bytes"`
	Locks         contracts.FileLockCleanup `json:"locks"`
	Issues        []string                  `json:"issues,omitempty"`
}

// CacheDirectoryLease keeps a disposable cache directory protected from cache
// cleanup until the command using it has finished.
type CacheDirectoryLease struct {
	Path string
	root string
	lock *contracts.FileLock
}

func CreateCacheDirectory(namespace, prefix string) (*CacheDirectoryLease, error) {
	root, err := cacheDirectoryRoot(namespace)
	if err != nil {
		return nil, err
	}
	if prefix == "" || prefix == "." || prefix == ".." ||
		strings.ContainsAny(prefix, `/\`) {
		return nil, contracts.Errorf("缓存目录前缀无效：%s", prefix)
	}
	rootHandle, err := contracts.OpenDirectoryRoot(root, true)
	if err != nil {
		return nil, contracts.Errorf("无法打开缓存目录：%v", err)
	}
	defer rootHandle.Close()
	registry, err := contracts.AcquireFileLock(
		filepath.Join(root, cacheLeaseRegistryName), 10*time.Second,
	)
	if err != nil {
		return nil, contracts.Errorf("无法锁定缓存目录创建：%v", err)
	}
	defer registry.Release()
	path, err := os.MkdirTemp(root, prefix)
	if err != nil {
		return nil, contracts.Errorf("无法创建缓存目录：%v", err)
	}
	lockName := "." + filepath.Base(path) + ".lock"
	lock, err := contracts.AcquireFileLock(filepath.Join(root, lockName), 10*time.Second)
	if err != nil {
		_ = contracts.RemoveAllAtRoot(rootHandle, filepath.Base(path))
		return nil, contracts.Errorf("无法锁定缓存目录：%v", err)
	}
	return &CacheDirectoryLease{Path: path, root: root, lock: lock}, nil
}

func (lease *CacheDirectoryLease) Close() error {
	if lease == nil || lease.lock == nil {
		return nil
	}
	var removeErr error
	root, err := contracts.OpenDirectoryRoot(lease.root, false)
	if err != nil {
		removeErr = err
	} else {
		removeErr = contracts.RemoveAllAtRoot(root, filepath.Base(lease.Path))
		_ = root.Close()
	}
	releaseErr := lease.lock.Release()
	lease.lock = nil
	if removeErr != nil && releaseErr != nil {
		return contracts.Errorf("删除缓存目录失败：%v；释放缓存租约失败：%v", removeErr, releaseErr)
	}
	if removeErr != nil {
		return contracts.Errorf("删除缓存目录失败：%v", removeErr)
	}
	if releaseErr != nil {
		return contracts.Errorf("释放缓存租约失败：%v", releaseErr)
	}
	return nil
}

func CleanCacheDirectories(
	namespace string,
	options CacheDirectoryCleanupOptions,
) (CacheDirectoryCleanup, error) {
	result := CacheDirectoryCleanup{}
	root, err := cacheDirectoryRoot(namespace)
	if err != nil {
		return result, err
	}
	handle, err := contracts.OpenDirectoryRoot(root, false)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer handle.Close()
	entries, err := fs.ReadDir(handle.FS(), ".")
	if err != nil {
		return result, contracts.Errorf("无法扫描缓存目录：%v", err)
	}
	var registry *contracts.FileLock
	if !options.DryRun {
		registry, err = contracts.AcquireFileLock(
			filepath.Join(root, cacheLeaseRegistryName), 10*time.Second,
		)
		if err != nil {
			return result, contracts.Errorf("无法锁定缓存目录清理：%v", err)
		}
		defer func() {
			if registry != nil {
				_ = registry.Release()
			}
		}()
	}
	for _, entry := range entries {
		if !entry.IsDir() {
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
		lockName := "." + entry.Name() + ".lock"
		if options.DryRun {
			held, probeErr := contracts.FileLockHeldInDirectory(root, lockName)
			if probeErr != nil {
				result.Issues = append(result.Issues, entry.Name()+"："+probeErr.Error())
				continue
			}
			if held {
				result.Protected++
				continue
			}
			result.Candidates++
			result.SelectedBytes += directoryBytes(filepath.Join(root, entry.Name()))
			continue
		}
		lock, acquired, lockErr := contracts.TryAcquireFileLock(filepath.Join(root, lockName))
		if lockErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+lockErr.Error())
			continue
		}
		if !acquired {
			result.Protected++
			continue
		}
		result.Candidates++
		result.SelectedBytes += directoryBytes(filepath.Join(root, entry.Name()))
		removeErr := contracts.RemoveAllAtRoot(handle, entry.Name())
		releaseErr := lock.Release()
		if removeErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+removeErr.Error())
		} else {
			result.Removed++
			if lockRemoveErr := contracts.RemoveFileAtRoot(handle, lockName); lockRemoveErr != nil {
				result.Issues = append(result.Issues, entry.Name()+"："+lockRemoveErr.Error())
			}
		}
		if releaseErr != nil {
			result.Issues = append(result.Issues, entry.Name()+"："+releaseErr.Error())
		}
	}
	if registry != nil {
		if err := registry.Release(); err != nil {
			return result, err
		}
		registry = nil
	}
	locks, err := contracts.ReclaimFileLocks(root, options.ModifiedBefore, options.DryRun)
	if err != nil {
		return result, err
	}
	result.Locks = locks
	return result, nil
}

func cacheDirectoryRoot(namespace string) (string, error) {
	if namespace == "" || namespace == "." || namespace == ".." ||
		strings.ContainsAny(namespace, `/\`) {
		return "", contracts.Errorf("缓存目录类别无效：%s", namespace)
	}
	cache, err := contracts.CacheRoot()
	if err != nil {
		return "", contracts.Errorf("无法定位缓存目录：%v", err)
	}
	return filepath.Join(cache, "workspaces", namespace), nil
}
