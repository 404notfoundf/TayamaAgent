package contracts

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReclaimFileLocksSkipsActiveAndRemovesReleased(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "locks")
	lock, err := AcquireFileLockInDirectory(directory, "history.lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ReclaimFileLocks(directory, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Protected != 1 || result.Removed != 0 {
		t.Fatalf("活动锁不应被回收：%+v", result)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	result, err = ReclaimFileLocks(directory, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("已释放锁没有回收：%+v", result)
	}
	if _, err := os.Stat(filepath.Join(directory, "history.lock")); !os.IsNotExist(err) {
		t.Fatalf("锁文件仍然存在：%v", err)
	}
}

func TestReclaimFileLocksRespectsAge(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "locks")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "old.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	result, err := ReclaimFileLocks(directory, time.Now().Add(-24*time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Candidates != 1 || result.Removed != 0 {
		t.Fatalf("预演应只报告候选：%+v", result)
	}
	if _, err := os.Stat(filepath.Join(directory, lockSetRegistryName)); !os.IsNotExist(err) {
		t.Fatalf("预演创建了锁集合协调文件：%v", err)
	}
	result, err = ReclaimFileLocks(directory, time.Now().Add(-24*time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("超过保留时间的锁没有回收：%+v", result)
	}
}

func TestSharedFileLocksAllowReadersAndProtectReclamation(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "locks")
	first, err := AcquireSharedFileLockInDirectory(directory, "tool.lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AcquireSharedFileLockInDirectory(directory, "tool.lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	if _, acquired, err := TryAcquireFileLockInDirectory(directory, "tool.lock"); err != nil || acquired {
		t.Fatalf("共享租约存在时独占锁不应成功：%v %t", err, acquired)
	}
	result, err := ReclaimFileLocks(directory, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Protected != 1 || result.Removed != 0 {
		t.Fatalf("共享中的锁被回收：%+v", result)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
	result, err = ReclaimFileLocks(directory, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("共享租约结束后锁没有回收：%+v", result)
	}
}

func TestFileLockProcessHelper(t *testing.T) {
	if os.Getenv("TAYAMA_LOCK_PROCESS_HELPER") != "1" {
		return
	}
	lock, err := AcquireSharedFileLockInDirectory(
		os.Getenv("TAYAMA_LOCK_PROCESS_DIR"),
		"cross-process.lock",
		5*time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.WriteString("ready\n"); err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(os.Stdin)
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestSharedFileLockProtectsAcrossProcesses(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "locks")
	command := exec.Command(os.Args[0], "-test.run=^TestFileLockProcessHelper$", "-test.count=1")
	command.Env = append(
		os.Environ(),
		"TAYAMA_LOCK_PROCESS_HELPER=1",
		"TAYAMA_LOCK_PROCESS_DIR="+directory,
	)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("锁辅助进程没有就绪：%q %v", line, err)
	}
	parent, err := AcquireSharedFileLockInDirectory(directory, "cross-process.lock", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, acquired, err := TryAcquireFileLockInDirectory(
		directory, "cross-process.lock",
	); err != nil || acquired {
		t.Fatalf("跨进程共享租约存在时不应取得独占锁：%v %t", err, acquired)
	}
	result, err := ReclaimFileLocks(directory, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Protected != 1 || result.Removed != 0 {
		t.Fatalf("跨进程活动锁被回收：%+v", result)
	}
	if err := parent.Release(); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- command.Wait()
	}()
	select {
	case err := <-done:
		finished = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("锁辅助进程未在租约结束后退出")
	}
	result, err = ReclaimFileLocks(directory, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("跨进程租约结束后锁没有回收：%+v", result)
	}
}

func TestReclaimFileLocksDoesNotSplitConcurrentHolders(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "locks")
	var active atomic.Int32
	errors := make(chan error, 1)
	report := func(err error) {
		select {
		case errors <- err:
		default:
		}
	}
	var workers sync.WaitGroup
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 40 {
				lock, err := AcquireFileLockInDirectory(directory, "shared.lock", 2*time.Second)
				if err != nil {
					report(err)
					return
				}
				if active.Add(1) != 1 {
					report(os.ErrExist)
				}
				time.Sleep(200 * time.Microsecond)
				active.Add(-1)
				if err := lock.Release(); err != nil {
					report(err)
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	for {
		select {
		case <-done:
			select {
			case err := <-errors:
				t.Fatal(err)
			default:
			}
			return
		default:
			if _, err := ReclaimFileLocks(directory, time.Time{}, false); err != nil {
				t.Fatal(err)
			}
		}
	}
}
