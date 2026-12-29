package contracts

import (
	"path/filepath"
	"testing"
)

func TestTryAcquireFileLockConcurrentInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locks", "concurrent.lock")
	const contenders = 32
	start := make(chan struct{})
	type result struct {
		lock     *FileLock
		acquired bool
		err      error
	}
	results := make(chan result, contenders)
	for range contenders {
		go func() {
			<-start
			lock, acquired, err := TryAcquireFileLock(path)
			results <- result{lock: lock, acquired: acquired, err: err}
		}()
	}
	close(start)

	acquired := 0
	for range contenders {
		outcome := <-results
		if outcome.err != nil {
			t.Fatalf("并发创建锁文件失败：%v", outcome.err)
		}
		if outcome.acquired {
			acquired++
			defer outcome.lock.Release()
		}
	}
	if acquired != 1 {
		t.Fatalf("并发初始化应只有一个持有者，实际为 %d", acquired)
	}
}
