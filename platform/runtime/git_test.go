package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestGitOutputHelper(t *testing.T) {
	if os.Getenv("TAYAMA_GIT_HELPER") != "1" {
		return
	}
	_, _ = io.WriteString(os.Stdout, strings.Repeat("stdout-data", MaxGitOutputBytes/10))
	_, _ = io.WriteString(os.Stderr, strings.Repeat("stderr-data", MaxGitOutputBytes/10))
}

func TestGitOutputIsBounded(t *testing.T) {
	installGitTestWrapper(t, "TestGitOutputHelper")
	t.Setenv("TAYAMA_GIT_HELPER", "1")
	result, err := Git(t.TempDir(), "status")
	if err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("Git 输出超限应失败：result=%+v err=%v", result, err)
	}
	for name, output := range map[string]string{"stdout": result.Stdout, "stderr": result.Stderr} {
		if len([]byte(output)) > MaxGitOutputBytes+128 {
			t.Fatalf("Git %s 未限制输出：%d", name, len([]byte(output)))
		}
		if !strings.Contains(output, "输出过长") {
			t.Fatalf("Git %s 缺少截断标记", name)
		}
	}
}

func TestHashNormalizedCRLFAcrossReadBoundaries(t *testing.T) {
	cases := map[string]string{
		"a\r\nb\r\n": "a\nb\n",
		"a\rb":       "a\rb",
		"\r":         "\r",
		"\r\r\n":     "\r\n",
	}
	for input, expected := range cases {
		digest := sha256.New()
		if err := hashNormalizedCRLF(digest, iotest.OneByteReader(strings.NewReader(input))); err != nil {
			t.Fatal(err)
		}
		want := sha256.Sum256([]byte(expected))
		if !bytes.Equal(digest.Sum(nil), want[:]) {
			t.Fatalf("CRLF 流式归一化错误：输入=%q，期望=%q", input, expected)
		}
	}
}

func TestGitContextTimeoutTerminatesProcessTree(t *testing.T) {
	installGitTestWrapper(t, "TestGitTimeoutHelper")
	ready := filepath.Join(t.TempDir(), "ready")
	marker := filepath.Join(t.TempDir(), "child-survived")
	t.Setenv("TAYAMA_GIT_TIMEOUT_HELPER", "parent")
	t.Setenv("TAYAMA_GIT_TIMEOUT_READY", ready)
	t.Setenv("TAYAMA_GIT_TIMEOUT_MARKER", marker)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := GitContext(ctx, t.TempDir(), "status")
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("Git 超时应返回明确错误：result=%+v err=%v", result, err)
	}
	info, statErr := os.Stat(ready)
	if statErr != nil {
		t.Fatalf("Git 测试进程尚未启动进程树：%v", statErr)
	}
	wait := 2700*time.Millisecond - time.Since(info.ModTime())
	if wait > 0 {
		time.Sleep(wait)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("Git 超时后遗留了仍在运行的子进程：%v", statErr)
	}
}

func TestGitTimeoutHelper(t *testing.T) {
	mode := os.Getenv("TAYAMA_GIT_TIMEOUT_HELPER")
	for index, argument := range os.Args {
		if argument == "--" && index+1 < len(os.Args) && os.Args[index+1] == "child" {
			mode = os.Args[index+1]
			break
		}
	}
	if mode == "" {
		return
	}
	if mode == "child" {
		time.Sleep(2600 * time.Millisecond)
		_ = os.WriteFile(os.Getenv("TAYAMA_GIT_TIMEOUT_MARKER"), []byte("alive"), 0o644)
		os.Exit(0)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(executable, "-test.run=^TestGitTimeoutHelper$", "--", "child")
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("TAYAMA_GIT_TIMEOUT_READY"), []byte("ready"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Second)
}

func installGitTestWrapper(t *testing.T, testName string) {
	t.Helper()
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		wrapper := filepath.Join(root, "git.cmd")
		body := "@echo off\r\n\"" + executable + "\" \"-test.run=^" + testName + "$\" -- %*\r\n"
		if err := os.WriteFile(wrapper, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		wrapper := filepath.Join(root, "git")
		body := "#!/bin/sh\nexec \"" + strings.ReplaceAll(executable, "\"", "\\\"") +
			"\" '-test.run=^" + testName + "$' -- \"$@\"\n"
		if err := os.WriteFile(wrapper, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
}
