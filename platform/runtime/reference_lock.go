package runtime

import (
	"os"
	"path/filepath"
	"time"

	"tayamaagent.local/platform/contracts"
)

const runReferenceLockTimeout = 30 * time.Second

// The lock is user-wide because history and release writers know referenced
// run IDs without retaining the repository that contains each run.
func acquireRunReferenceLock() (*contracts.FileLock, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, contracts.Errorf("无法定位运行引用锁目录：%v", err)
	}
	path := filepath.Join(cache, "TayamaAgent", "locks", "run-references.lock")
	lock, err := contracts.AcquireFileLock(path, runReferenceLockTimeout)
	if err != nil {
		return nil, contracts.Errorf("无法锁定运行引用：%v", err)
	}
	return lock, nil
}

// WithRunReferenceLock serializes run-reference writers and pruning.
func WithRunReferenceLock[T any](action func() (T, error)) (T, error) {
	var zero T
	lock, err := acquireRunReferenceLock()
	if err != nil {
		return zero, err
	}
	value, actionErr := action()
	releaseErr := lock.Release()
	if actionErr != nil {
		if releaseErr != nil {
			return zero, contracts.Errorf("%v；无法释放运行引用锁：%v", actionErr, releaseErr)
		}
		return zero, actionErr
	}
	if releaseErr != nil {
		return zero, contracts.Errorf("无法释放运行引用锁：%v", releaseErr)
	}
	return value, nil
}
