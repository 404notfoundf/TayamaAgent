package runtime

import (
	"path/filepath"
	"time"

	"tayamaagent.local/platform/contracts"
)

const runReferenceLockTimeout = 30 * time.Second

// The lock is user-wide because history and release writers know referenced
// run IDs without retaining the repository that contains each run.
func acquireRunReferenceLock() (*contracts.FileLock, error) {
	cache, err := contracts.CacheRoot()
	if err != nil {
		return nil, contracts.Errorf("无法定位运行引用锁目录：%v", err)
	}
	path := filepath.Join(cache, "locks", "run-references.lock")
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

// RunReferenceTransaction keeps run creation, reference validation and
// completion under one user-wide reference lock so pruning cannot remove a
// referenced run between those steps.
type RunReferenceTransaction struct {
	finished []*Run
}

// WithRunReferenceTransaction holds the user-wide reference lock while the
// transaction callback runs. Finished-run hooks execute after the lock is released.
func WithRunReferenceTransaction[T any](
	action func(*RunReferenceTransaction) (T, error),
) (T, error) {
	var zero T
	if action == nil {
		return zero, contracts.Errorf("缺少运行引用事务步骤")
	}
	var transaction RunReferenceTransaction
	value, actionErr := WithRunReferenceLock(func() (T, error) {
		return action(&transaction)
	})
	var hookErr error
	for _, run := range transaction.finished {
		if err := notifyRunFinished(run); err != nil {
			hookErr = err
			break
		}
	}
	if actionErr != nil {
		if hookErr != nil {
			return zero, contracts.Errorf("%v；%v", actionErr, hookErr)
		}
		return zero, actionErr
	}
	if hookErr != nil {
		return zero, hookErr
	}
	return value, nil
}

// CreateRun creates a run without reacquiring the reference lock held by the transaction.
func (transaction *RunReferenceTransaction) CreateRun(
	repoRoot, agent string,
	payload map[string]any,
) (*Run, error) {
	if transaction == nil {
		return nil, contracts.Errorf("运行引用事务不能为空")
	}
	return createRun(repoRoot, agent, payload, true)
}

// FinishWithFiles completes a transaction-created run and releases the run
// record lock before returning. Finished-run hooks run after the transaction ends.
func (transaction *RunReferenceTransaction) FinishWithFiles(
	run *Run,
	result map[string]any,
	card string,
	files []RunFile,
) (map[string]any, error) {
	if transaction == nil || run == nil {
		return nil, contracts.Errorf("运行引用事务或运行记录不能为空")
	}
	changes, err := normalizeRunFiles(files)
	if err != nil {
		return nil, err
	}
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return nil, contracts.Errorf("无法锁定运行记录：%v", err)
	}
	finished, finishErr := run.finishWithFilesLocked(result, card, changes)
	releaseErr := lock.Release()
	if finishErr != nil {
		if releaseErr != nil {
			return nil, contracts.Errorf("%v；无法释放运行记录锁：%v", finishErr, releaseErr)
		}
		return nil, finishErr
	}
	if releaseErr != nil {
		return nil, contracts.Errorf("无法释放运行记录锁：%v", releaseErr)
	}
	transaction.finished = append(transaction.finished, run)
	return finished, nil
}
