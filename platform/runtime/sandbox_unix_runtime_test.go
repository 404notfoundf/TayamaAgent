//go:build linux

package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnixSandboxRunsExactToolOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	tool := filepath.Join(root, "tools", "sandbox-check")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(tool), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf sandbox-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	result := RunCommandIsolated(`"`+tool+`"`, workspace, 10)
	if result.NotStarted != "" || result.TimedOut || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("精确挂载的外部工具无法运行：%+v", result)
	}
	if strings.TrimSpace(result.Output) != "sandbox-ok" {
		t.Fatalf("隔离工具输出不正确：%+v", result)
	}
}

func TestUnixIsolatedProcessNetworkBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("isolated-network-ok"))
	}))
	defer server.Close()
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, network bool) isolatedProcessHelperResult {
		t.Helper()
		output := filepath.Join(root, name+".json")
		result := RunIsolatedProcess(IsolatedProcessOptions{
			Program: executable,
			Args:    []string{"-test.run=^TestIsolatedProcessHelper$", "-test.v=false"},
			Dir:     root,
			Env: []string{
				"TAYAMA_ISOLATED_HELPER=1",
				"TAYAMA_HELPER_OUTPUT=" + output,
				"TAYAMA_HELPER_HTTP=" + server.URL,
				"PATH=" + os.Getenv("PATH"),
			},
			TimeoutSeconds: 15,
			Network:        network,
			ReadRoots:      []string{filepath.Dir(executable)},
		})
		if result.NotStarted != "" || result.TimedOut ||
			result.ExitCode == nil || *result.ExitCode != 0 {
			t.Fatalf("%s 隔离直启进程失败：%+v", name, result)
		}
		data, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		var got isolatedProcessHelperResult
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	allowed := run("network-on", true)
	if allowed.HTTPStatus != http.StatusOK || allowed.HTTPBody != "isolated-network-ok" ||
		allowed.HTTPError != "" {
		t.Fatalf("联网隔离进程无法访问网络：%+v", allowed)
	}
	blocked := run("network-off", false)
	if blocked.HTTPStatus != 0 || blocked.HTTPError == "" {
		t.Fatalf("断网隔离进程仍可访问网络：%+v", blocked)
	}
}

func TestUnixIsolatedCommandReadRootsAndOfflineBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("must-not-connect"))
	}))
	defer server.Close()

	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	readRoot := filepath.Join(base, "deps")
	outsideDir := filepath.Join(base, "outside")
	for _, directory := range []string{workspace, readRoot, outsideDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	readFile := filepath.Join(readRoot, "input.txt")
	if err := os.WriteFile(readFile, []byte("trusted-read-root"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(workspace, "result.json")
	command := "'" + strings.ReplaceAll(executable, "'", `'\''`) +
		"' -test.run=^TestIsolatedProcessHelper$ -test.v=false"
	result := RunIsolatedCommand(IsolatedCommandOptions{
		Command:   command,
		Workspace: workspace,
		Env: []string{
			"TAYAMA_ISOLATED_HELPER=1",
			"TAYAMA_HELPER_OUTPUT=" + output,
			"TAYAMA_HELPER_HTTP=" + server.URL,
			"TAYAMA_HELPER_READ=" + readFile,
			"TAYAMA_HELPER_READ_WRITE=" + readFile,
			"TAYAMA_HELPER_OUTSIDE=" + outsideFile,
			"PATH=/usr/bin:/bin",
		},
		TimeoutSeconds: 15,
		ReadRoots:      []string{readRoot, filepath.Dir(executable)},
	})
	if result.NotStarted != "" || result.TimedOut ||
		result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("隔离命令执行失败：%+v", result)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var got isolatedProcessHelperResult
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.ReadError != "" || got.ReadValue != "trusted-read-root" {
		t.Fatalf("隔离命令无法读取只读目录：%+v", got)
	}
	if got.ReadWrite != "blocked" || got.OutsideWrite != "blocked" {
		t.Fatalf("隔离命令向只读目录或 Workspace 外写入成功：%+v", got)
	}
	if got.HTTPStatus != 0 || got.HTTPError == "" {
		t.Fatalf("断网隔离命令仍能访问网络：%+v", got)
	}
	content, err := os.ReadFile(readFile)
	if err != nil || string(content) != "trusted-read-root" {
		t.Fatalf("只读目录文件被修改：%q, %v", content, err)
	}
	content, err = os.ReadFile(outsideFile)
	if err != nil || string(content) != "original" {
		t.Fatalf("Workspace 外文件被修改：%q, %v", content, err)
	}
}
