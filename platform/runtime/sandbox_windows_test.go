//go:build windows

package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"tayamaagent.local/platform/contracts"
)

func TestToolACLLockUsesCacheRoot(t *testing.T) {
	cache := t.TempDir()
	t.Setenv(contracts.CacheDirEnv, cache)
	if err := withToolACLLock(filepath.Join(t.TempDir(), "tool"), func() error {
		locks, err := filepath.Glob(filepath.Join(cache, "locks", "acl", "*.lock"))
		if err != nil {
			return err
		}
		if len(locks) != 1 {
			t.Fatalf("ACL 锁未位于统一缓存根目录：%v", locks)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedCommandWritesWorkspaceAndCannotEscape(t *testing.T) {
	workspace := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAYAMA_ISOLATION_SECRET", "must-not-leak")

	inside := RunCommandIsolated(`echo isolated>inside.txt`, workspace, 10)
	if inside.NotStarted != "" || inside.ExitCode == nil || *inside.ExitCode != 0 {
		t.Fatalf("workspace command failed: %+v", inside)
	}
	content, err := os.ReadFile(filepath.Join(workspace, "inside.txt"))
	if err != nil || !strings.Contains(string(content), "isolated") {
		t.Fatalf("workspace output was not written: %q, %v", content, err)
	}

	escaped := RunCommandIsolated(`echo changed>"`+outside+`"`, workspace, 10)
	if escaped.NotStarted == "" && (escaped.ExitCode == nil || *escaped.ExitCode == 0) {
		t.Fatalf("outside write unexpectedly succeeded: %+v", escaped)
	}
	content, err = os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "original" {
		t.Fatalf("outside file was modified: %q", content)
	}

	environment := RunCommandIsolated(`echo %TAYAMA_ISOLATION_SECRET%`, workspace, 10)
	if environment.NotStarted != "" || strings.Contains(environment.Output, "must-not-leak") {
		t.Fatalf("parent environment leaked into isolated command: %+v", environment)
	}
}

func TestIsolatedCommandRunsExternalTool(t *testing.T) {
	python, err := exec.LookPath("python")
	if err != nil {
		t.Skip("Python is not installed")
	}
	result := RunCommandIsolated(`"`+python+`" -c "print(123)"`, t.TempDir(), 10)
	if result.NotStarted != "" && strings.Contains(result.NotStarted, "无法提供隔离执行") {
		t.Skipf("外部工具目录不允许向临时 AppContainer 授予只读权限：%s", result.NotStarted)
	}
	if result.NotStarted != "" || result.ExitCode == nil || *result.ExitCode != 0 ||
		!strings.Contains(result.Output, "123") {
		t.Fatalf("external tool failed in isolation: %+v", result)
	}
}

func TestGateToolCapabilityIsStableAndGrantable(t *testing.T) {
	first, firstName, err := gateToolCapability()
	if err != nil {
		t.Fatal(err)
	}
	second, secondName, err := gateToolCapability()
	if err != nil {
		t.Fatal(err)
	}
	if firstName == "" || firstName != secondName || !first.Equals(second) {
		t.Fatalf("tool capability is not stable: %q %q", firstName, secondName)
	}
	root := t.TempDir()
	if err := ensureToolCapabilityAccess(root, firstName); err != nil {
		t.Fatal(err)
	}
	if !toolCapabilityAccessGranted(root, firstName) {
		t.Fatal("tool capability grant was not visible on the tool root")
	}
	if err := ensureToolCapabilityAccess(root, firstName); err != nil {
		t.Fatalf("reusing the capability grant failed: %v", err)
	}
}

func TestAppContainerNetworkCapabilitiesUseInternetSIDs(t *testing.T) {
	sids, err := appContainerNetworkCapabilities()
	if err != nil {
		t.Fatal(err)
	}
	if len(sids) != len(internetCapabilitySIDs) {
		t.Fatalf("网络 capability 数量不正确：%v", sids)
	}
	for index, sid := range sids {
		if sid == nil || sid.String() != internetCapabilitySIDs[index] {
			t.Fatalf("网络 capability 不正确：got %v want %s", sid, internetCapabilitySIDs[index])
		}
	}
}

func TestWindowsReadRootsRejectBroadDirectories(t *testing.T) {
	root := t.TempDir()
	accepted, err := windowsReadRootsForProcess([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(accepted) != 1 || !sameFile(t, accepted[0], root) {
		t.Fatalf("普通只读目录未接受：%v", accepted)
	}
	if _, err := windowsReadRootsForProcess([]string{os.TempDir()}); err == nil {
		t.Fatal("系统临时根目录不应被授予只读访问")
	}
	if _, err := windowsReadRootsForProcess([]string{filepath.VolumeName(root) + `\`}); err == nil {
		t.Fatal("卷根目录不应被授予只读访问")
	}
}

func TestWindowsPathBoundariesRecognizeShortPathAliases(t *testing.T) {
	longTemp := windowsLongPath(t, os.TempDir())
	if strings.EqualFold(longTemp, os.TempDir()) {
		t.Skip("当前卷未为临时目录提供不同的长短路径名")
	}
	if !windowsBroadReadRoot(longTemp) {
		t.Fatalf("Temp 长路径未与短路径保护项匹配：%s", longTemp)
	}

	root := windowsLongPath(t, t.TempDir())
	shortRoot := windowsShortPath(t, root)
	if strings.EqualFold(shortRoot, root) {
		t.Skip("当前卷未为测试目录生成 8.3 短路径别名")
	}
	child := filepath.Join(shortRoot, "nested")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if within, err := pathWithin(root, child); err != nil || !within {
		t.Fatalf("短路径子目录未识别为 root 内部：within=%t err=%v", within, err)
	}
	if within, err := pathWithin(child, root); err != nil || within {
		t.Fatalf("短路径别名破坏了包含方向：within=%t err=%v", within, err)
	}
}

func windowsShortPath(t *testing.T, path string) string {
	t.Helper()
	longPath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]uint16, 32768)
	length, err := windows.GetShortPathName(longPath, &buffer[0], uint32(len(buffer)))
	if err != nil || length == 0 || int(length) >= len(buffer) {
		t.Skipf("无法生成 Windows 短路径：%v", err)
	}
	return windows.UTF16ToString(buffer[:length])
}

func windowsLongPath(t *testing.T, path string) string {
	t.Helper()
	shortPath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]uint16, 32768)
	length, err := windows.GetLongPathName(shortPath, &buffer[0], uint32(len(buffer)))
	if err != nil || length == 0 || int(length) >= len(buffer) {
		t.Skipf("无法生成 Windows 长路径：%v", err)
	}
	return windows.UTF16ToString(buffer[:length])
}

func TestWindowsReadRootsRejectJunctionEscape(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "junction")
	if output, err := exec.Command("cmd.exe", "/C", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("当前环境不能创建目录联接：%v，%s", err, output)
	}
	if _, err := resolveIsolatedReadRoots(workspace, []string{link}); err == nil ||
		(!strings.Contains(err.Error(), "符号链接") && !strings.Contains(err.Error(), "重解析点")) {
		t.Fatalf("目录联接未被拒绝：%v", err)
	}
}

func TestIsolatedProcessWindowsInternetCapability(t *testing.T) {
	target := strings.TrimSpace(os.Getenv("TAYAMA_TEST_ISOLATED_NETWORK_URL"))
	if target == "" {
		t.Skip("设置 TAYAMA_TEST_ISOLATED_NETWORK_URL 后可验证 Windows 出网 capability")
	}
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
				"TAYAMA_HELPER_HTTP=" + target,
				"SYSTEMROOT=" + os.Getenv("SystemRoot"),
				"WINDIR=" + os.Getenv("WINDIR"),
				"PATHEXT=" + os.Getenv("PATHEXT"),
				"PATH=" + os.Getenv("PATH"),
			},
			TimeoutSeconds: 20,
			Network:        network,
			ReadRoots:      []string{filepath.Dir(executable)},
		})
		if result.NotStarted != "" || result.TimedOut ||
			result.ExitCode == nil || *result.ExitCode != 0 {
			t.Fatalf("%s Windows 隔离进程失败：%+v", name, result)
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
	if allowed.HTTPError != "" || allowed.HTTPStatus < 200 || allowed.HTTPStatus >= 400 {
		t.Fatalf("Windows 出网 capability 未生效：%+v", allowed)
	}
	blocked := run("network-off", false)
	if blocked.HTTPError == "" || blocked.HTTPStatus != 0 {
		t.Fatalf("Windows 断网 capability 边界未生效：%+v", blocked)
	}
}

func TestWindowsIsolatedCommandReadRootsAndOfflineBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("must-not-connect"))
	}))
	defer server.Close()

	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	readParent := filepath.Join(base, "read-parent")
	readRoot := filepath.Join(readParent, "deps")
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
	result := RunIsolatedCommand(IsolatedCommandOptions{
		Command: `"` + executable + `" -test.run=^TestIsolatedProcessHelper$ -test.v=false`,
		Env: []string{
			"TAYAMA_ISOLATED_HELPER=1",
			"TAYAMA_HELPER_OUTPUT=" + output,
			"TAYAMA_HELPER_HTTP=" + server.URL,
			"TAYAMA_HELPER_READ=" + readFile,
			"TAYAMA_HELPER_READ_WRITE=" + readFile,
			"TAYAMA_HELPER_OUTSIDE=" + outsideFile,
			"SYSTEMROOT=" + os.Getenv("SystemRoot"),
			"WINDIR=" + os.Getenv("WINDIR"),
			"PATHEXT=" + os.Getenv("PATHEXT"),
			"PATH=" + os.Getenv("PATH"),
		},
		Workspace:      workspace,
		TimeoutSeconds: 20,
		ReadRoots:      []string{readRoot, filepath.Dir(executable)},
	})
	if result.NotStarted != "" || result.TimedOut ||
		result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("Windows 隔离命令执行失败：%+v", result)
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

	_, sidText, err := gateToolCapability()
	if err != nil {
		t.Fatal(err)
	}
	if !toolCapabilityAccessGranted(readRoot, sidText) {
		t.Fatal("显式只读目录未获得 capability")
	}
	if toolCapabilityAccessGranted(readParent, sidText) {
		t.Fatal("只读目录的父目录被隐式授予 capability")
	}
	if _, err := resolveIsolatedReadRoots(
		workspace,
		[]string{readRoot, strings.ToUpper(readRoot)},
	); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("Windows 大小写等价只读目录未被判重：%v", err)
	}
}

func TestToolMirrorKeepsOnlyRequiredRuntimeTrees(t *testing.T) {
	if !skipToolPath("Lib/test", true, "python") {
		t.Fatal("Python test suite should not be copied into the runtime mirror")
	}
	if skipToolPath("Lib/site-packages/app", true, "python") {
		t.Fatal("Python site-packages must remain available")
	}
	if !skipToolPath("node_modules/unrelated", true, "npm") {
		t.Fatal("unrelated global Node packages should not be copied")
	}
	if skipToolPath("node_modules/npm", true, "npm") {
		t.Fatal("npm package is required by the npm shim")
	}
}

func TestRewriteCommandExecutablePreservesArguments(t *testing.T) {
	executable := `C:\cache\tool\python.exe`
	if got := rewriteCommandExecutable(`python -m pytest -q`, executable); got != `"C:\cache\tool\python.exe" -m pytest -q` {
		t.Fatalf("bare executable was not rewritten: %s", got)
	}
	if got := rewriteCommandExecutable(`"D:\python\python.exe" -V`, executable); got != `"C:\cache\tool\python.exe" -V` {
		t.Fatalf("quoted executable was not rewritten: %s", got)
	}
}

func TestCleanupToolStagesOnlyRemovesMatchingStages(t *testing.T) {
	root := t.TempDir()
	matching := filepath.Join(root, ".abc-stage-leftover")
	unrelated := filepath.Join(root, ".other-stage-active")
	for _, directory := range []string{matching, unrelated} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanupToolStages(root, ".abc-stage-"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(matching); !os.IsNotExist(err) {
		t.Fatalf("matching stage was not removed: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated stage was removed: %v", err)
	}
}
