package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type isolatedProcessHelperResult struct {
	Cwd                 string `json:"cwd"`
	Home                string `json:"home"`
	Temp                string `json:"temp"`
	ExplicitValue       string `json:"explicit_value"`
	ParentSecretPresent bool   `json:"parent_secret_present"`
	OutsideWrite        string `json:"outside_write"`
	HTTPStatus          int    `json:"http_status"`
	HTTPBody            string `json:"http_body"`
	HTTPError           string `json:"http_error"`
	ReadValue           string `json:"read_value"`
	ReadError           string `json:"read_error"`
	ReadWrite           string `json:"read_write"`
}

func TestIsolatedProcessEnvironmentDoesNotInheritParentSecrets(t *testing.T) {
	t.Setenv("TAYAMA_PARENT_SECRET", "must-not-leak")
	t.Setenv("NO_COLOR", "1")

	explicit := environmentValues(isolatedProcessEnvironment([]string{
		"TAYAMA_EXPLICIT=explicit-value",
		"HOME=caller-home",
		"TEMP=caller-temp",
	}, "/isolated"))
	if explicit["TAYAMA_EXPLICIT"] != "explicit-value" {
		t.Fatalf("显式环境变量未保留：%v", explicit)
	}
	if _, exists := explicit["TAYAMA_PARENT_SECRET"]; exists {
		t.Fatalf("父进程敏感变量泄漏到显式环境：%v", explicit)
	}
	if _, exists := explicit["NO_COLOR"]; exists {
		t.Fatalf("显式环境不应继承父进程变量：%v", explicit)
	}
	if explicit["HOME"] != filepath.Join("/isolated", "home") ||
		explicit["TEMP"] != filepath.Join("/isolated", "tmp") {
		t.Fatalf("隔离临时目录未覆盖调用方路径：%v", explicit)
	}

	inherited := environmentValues(isolatedProcessEnvironment(nil, "/isolated"))
	if inherited["NO_COLOR"] != "1" {
		t.Fatalf("默认安全白名单未保留安全变量：%v", inherited)
	}
	if _, exists := inherited["TAYAMA_PARENT_SECRET"]; exists {
		t.Fatalf("父进程敏感变量泄漏到默认环境：%v", inherited)
	}
}

func TestRunIsolatedProcessRejectsCwdOutsideDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	result := RunIsolatedProcess(IsolatedProcessOptions{
		Program:        "unused",
		Dir:            root,
		Cwd:            outside,
		TimeoutSeconds: 1,
	})
	if result.NotStarted == "" || !strings.Contains(result.NotStarted, "必须位于 Dir 内") {
		t.Fatalf("Dir 外工作目录未被拒绝：%+v", result)
	}
}

func TestResolveIsolatedProcessDirectoriesDefaultsAndContainsCwd(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gotRoot, gotCwd, err := resolveIsolatedProcessDirectories(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if !sameFile(t, gotRoot, root) || !sameFile(t, gotCwd, root) {
		t.Fatalf("默认 Cwd 未指向 Dir：root=%q cwd=%q", gotRoot, gotCwd)
	}
	gotRoot, gotCwd, err = resolveIsolatedProcessDirectories(root, "repo")
	if err != nil {
		t.Fatal(err)
	}
	if !sameFile(t, gotRoot, root) || !sameFile(t, gotCwd, repo) {
		t.Fatalf("相对 Cwd 解析不正确：root=%q cwd=%q", gotRoot, gotCwd)
	}
	if _, _, err := resolveIsolatedProcessDirectories(os.TempDir(), ""); err == nil {
		t.Fatalf("系统临时根目录不应作为可写根：%s", os.TempDir())
	}
}

func TestIsolatedProcessUsesWritableRootCwdAndExplicitEnvironment(t *testing.T) {
	requireSupportedIsolation(t)
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	evidence := filepath.Join(root, "run", "evidence")
	outsideDir := t.TempDir()
	for _, directory := range []string{repo, evidence} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(evidence, "result.json")
	outside := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAYAMA_PARENT_SECRET", "must-not-leak")

	result := RunIsolatedProcess(IsolatedProcessOptions{
		Program: executable,
		Args:    []string{"-test.run=^TestIsolatedProcessHelper$", "-test.v=false"},
		Dir:     root,
		Cwd:     repo,
		Env: []string{
			"TAYAMA_ISOLATED_HELPER=1",
			"TAYAMA_HELPER_OUTPUT=" + output,
			"TAYAMA_HELPER_OUTSIDE=" + outside,
			"TAYAMA_EXPLICIT_VALUE=visible",
			"PATH=" + os.Getenv("PATH"),
		},
		TimeoutSeconds: 15,
		Network:        true,
		ReadRoots:      []string{filepath.Dir(executable)},
	})
	if result.NotStarted != "" || result.TimedOut || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("隔离直启进程失败：%+v", result)
	}
	if !strings.Contains(result.Output, "isolated-helper-ok") {
		t.Fatalf("隔离进程输出缺少完成标记：%q", result.Output)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var got isolatedProcessHelperResult
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !sameFile(t, got.Cwd, repo) {
		t.Fatalf("隔离进程工作目录为 %q，期望 %q", got.Cwd, repo)
	}
	if got.ExplicitValue != "visible" || got.ParentSecretPresent {
		t.Fatalf("显式环境边界不正确：%+v", got)
	}
	if got.Home == "" || got.Temp == "" {
		t.Fatalf("隔离临时环境未设置：%+v", got)
	}
	if got.OutsideWrite != "blocked" {
		t.Fatalf("隔离进程写入了 Dir 外部：%+v", got)
	}
	content, err := os.ReadFile(outside)
	if err != nil || string(content) != "original" {
		t.Fatalf("Dir 外文件被修改：%q, %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "cwd-proof.txt")); err != nil {
		t.Fatalf("隔离进程未写入 Cwd 相对路径：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "cwd-proof.txt")); !os.IsNotExist(err) {
		t.Fatalf("相对路径写入了 Dir 根而不是 Cwd：%v", err)
	}
}

func TestIsolatedProcessTimeoutTerminatesDirectProcess(t *testing.T) {
	requireSupportedIsolation(t)
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result := RunIsolatedProcess(IsolatedProcessOptions{
		Program: executable,
		Args:    []string{"-test.run=^TestIsolatedProcessHelper$", "-test.v=false"},
		Dir:     root,
		Env: []string{
			"TAYAMA_ISOLATED_HELPER=1",
			"TAYAMA_HELPER_SLEEP=30s",
			"PATH=" + os.Getenv("PATH"),
		},
		TimeoutSeconds: 1,
		ReadRoots:      []string{filepath.Dir(executable)},
	})
	if !result.TimedOut {
		t.Fatalf("隔离直启进程未按超时终止：%+v", result)
	}
	if elapsed := time.Since(started); elapsed > 15*time.Second {
		t.Fatalf("超时终止耗时过长：%s", elapsed)
	}
}

func TestIsolatedProcessCapturesStdoutSeparatelyFromStderr(t *testing.T) {
	requireSupportedIsolation(t)
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	result := RunIsolatedProcess(IsolatedProcessOptions{
		Program: executable,
		Args:    []string{"-test.run=^TestIsolatedProcessHelper$", "-test.v=false"},
		Dir:     root,
		Env: []string{
			"TAYAMA_ISOLATED_HELPER=1",
			"TAYAMA_HELPER_STANDARD_STREAMS=1",
			"PATH=" + os.Getenv("PATH"),
		},
		TimeoutSeconds:          15,
		ReadRoots:               []string{filepath.Dir(executable)},
		CaptureStdoutLimitBytes: 64,
	})
	if result.NotStarted != "" || result.TimedOut || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("隔离标准流进程失败：%+v", result)
	}
	if string(result.Stdout) != "trusted-stdout\n" || result.StdoutTruncated {
		t.Fatalf("可信 stdout 未单独捕获：stdout=%q truncated=%t", result.Stdout, result.StdoutTruncated)
	}
	if !strings.Contains(result.Output, "diagnostic-stderr") ||
		strings.Contains(result.Output, "trusted-stdout") {
		t.Fatalf("stderr 日志与 stdout 混在一起：%q", result.Output)
	}
}

func TestIsolatedProcessHelper(t *testing.T) {
	if os.Getenv("TAYAMA_ISOLATED_HELPER") != "1" {
		return
	}
	if os.Getenv("TAYAMA_HELPER_STANDARD_STREAMS") == "1" {
		_, _ = os.Stdout.WriteString("trusted-stdout\n")
		_, _ = os.Stderr.WriteString("diagnostic-stderr\n")
		os.Exit(0)
	}
	if value := os.Getenv("TAYAMA_HELPER_SLEEP"); value != "" {
		duration, err := time.ParseDuration(value)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(duration)
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("cwd-proof.txt", []byte("cwd-ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideWrite := "blocked"
	if err := os.WriteFile(
		os.Getenv("TAYAMA_HELPER_OUTSIDE"),
		[]byte("changed"),
		0o600,
	); err == nil {
		outsideWrite = "allowed"
	}
	_, parentSecretPresent := os.LookupEnv("TAYAMA_PARENT_SECRET")
	result := isolatedProcessHelperResult{
		Cwd:                 cwd,
		Home:                os.Getenv("HOME"),
		Temp:                os.Getenv("TEMP"),
		ExplicitValue:       os.Getenv("TAYAMA_EXPLICIT_VALUE"),
		ParentSecretPresent: parentSecretPresent,
		OutsideWrite:        outsideWrite,
	}
	if target := os.Getenv("TAYAMA_HELPER_HTTP"); target != "" {
		response, requestErr := http.Get(target)
		if requestErr != nil {
			result.HTTPError = requestErr.Error()
		} else {
			result.HTTPStatus = response.StatusCode
			body, readErr := io.ReadAll(io.LimitReader(response.Body, 1024))
			_ = response.Body.Close()
			if readErr != nil {
				result.HTTPError = readErr.Error()
			} else {
				result.HTTPBody = string(body)
			}
		}
	}
	if target := os.Getenv("TAYAMA_HELPER_READ"); target != "" {
		data, readErr := os.ReadFile(target)
		if readErr != nil {
			result.ReadError = readErr.Error()
		} else {
			result.ReadValue = string(data)
		}
	}
	if target := os.Getenv("TAYAMA_HELPER_READ_WRITE"); target != "" {
		if err := os.WriteFile(target, []byte("changed"), 0o600); err == nil {
			result.ReadWrite = "allowed"
		} else {
			result.ReadWrite = "blocked"
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("TAYAMA_HELPER_OUTPUT"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	fmt.Println("isolated-helper-ok")
}

func sameFile(t *testing.T, left, right string) bool {
	t.Helper()
	leftInfo, err := os.Stat(left)
	if err != nil {
		return false
	}
	rightInfo, err := os.Stat(right)
	if err != nil {
		return false
	}
	return os.SameFile(leftInfo, rightInfo)
}

func requireSupportedIsolation(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skipf("%s 尚未提供受支持的隔离执行器", runtime.GOOS)
	}
}
