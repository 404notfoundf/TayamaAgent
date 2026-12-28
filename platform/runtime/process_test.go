package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestWaitForTerminationReturnsWhenProcessExits(t *testing.T) {
	done := make(chan error, 1)
	want := errors.New("exited")
	go func() {
		time.Sleep(10 * time.Millisecond)
		done <- want
	}()
	got, terminated := waitForTermination(done, func() {}, time.Second)
	if !terminated || !errors.Is(got, want) {
		t.Fatalf("进程退出结果错误：terminated=%t err=%v", terminated, got)
	}
}

func TestWaitForTerminationHasBoundedGracePeriod(t *testing.T) {
	started := time.Now()
	_, terminated := waitForTermination(make(chan error), func() {}, 25*time.Millisecond)
	if terminated {
		t.Fatal("未退出的进程不应被报告为已终止")
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("终止等待没有收敛：%v", elapsed)
	}
}

func TestWaitForTerminationTimeIncludesBlockingTerminate(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	started := time.Now()
	_, terminated := waitForTermination(make(chan error), func() { <-release }, 25*time.Millisecond)
	if terminated {
		t.Fatal("未退出的进程不应被报告为已终止")
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("终止函数阻塞了宽限期计时：%v", elapsed)
	}
}

func TestCommandContextBoundsInheritedOutput(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := CommandContext(
		ctx, executable, "-test.run=^TestCommandInheritedOutputHelper$", "--", "parent",
	)
	command.WaitDelay = 100 * time.Millisecond
	output := NewTailBuffer(64 * 1024)
	command.Stdout = output
	command.Stderr = output
	started := time.Now()
	err = command.Run()
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("遗留子进程持有输出管道时应在宽限期内返回：err=%v output=%q", err, output.String())
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("输出管道等待没有收敛：%v", elapsed)
	}
	time.Sleep(350 * time.Millisecond)
}

func TestCommandInheritedOutputHelper(t *testing.T) {
	mode := ""
	for index, argument := range os.Args {
		if argument == "--" && index+1 < len(os.Args) {
			mode = os.Args[index+1]
			break
		}
	}
	if mode == "" {
		t.Skip("helper process only")
	}
	switch mode {
	case "parent":
		child := exec.Command(
			os.Args[0], "-test.run=^TestCommandInheritedOutputHelper$", "--", "child",
		)
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
	case "child":
		time.Sleep(400 * time.Millisecond)
		os.Exit(0)
	default:
		t.Fatalf("unknown helper mode: %s", mode)
	}
}
