package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	contracts "tayamaagent.local/platform/contracts"
)

func TestDependencyPrepareEnvironmentUsesTrustedCacheLayout(t *testing.T) {
	cacheRoot := filepath.Join(t.TempDir(), "shared cache")
	workspace := filepath.Join(t.TempDir(), "workspace")
	t.Setenv("PATH", "safe-path")
	t.Setenv(dependencyCacheEnvironment, cacheRoot)
	t.Setenv("TAYAMA_ISOLATION_SECRET", "must-not-leak")

	environment := dependencyPrepareEnvironment(cacheRoot, workspace)
	stageRoot := filepath.Join(workspace, dependencyCacheStageDirectory)
	values := map[string]string{}
	for _, item := range environment {
		name, value, found := strings.Cut(item, "=")
		if found {
			values[strings.ToUpper(name)] = value
		}
	}
	expected := map[string]string{
		"PATH":                "safe-path",
		"NPM_CONFIG_CACHE":    filepath.Join(stageRoot, "npm"),
		"PIP_CACHE_DIR":       filepath.Join(stageRoot, "pip"),
		"UV_CACHE_DIR":        filepath.Join(stageRoot, "uv"),
		"GRADLE_RO_DEP_CACHE": filepath.Join(cacheRoot, "gradle"),
		"GRADLE_USER_HOME":    filepath.Join(workspace, ".tayama-gradle-home"),
	}
	for name, want := range expected {
		if values[name] != want {
			t.Fatalf("%s=%q，期望 %q：%v", name, values[name], want, values)
		}
	}
	mavenRepository := filepath.Join(stageRoot, "maven")
	mavenOption := "-Dmaven.repo.local=" + mavenRepository
	if strings.ContainsAny(mavenRepository, " \t") {
		mavenOption = `-Dmaven.repo.local="` + mavenRepository + `"`
	}
	if values["MAVEN_OPTS"] != mavenOption {
		t.Fatalf("MAVEN_OPTS=%q，期望 %q", values["MAVEN_OPTS"], mavenOption)
	}
	for _, name := range []string{
		"TAYAMA_DEPENDENCY_CACHE_DIR", "TAYAMA_ISOLATION_SECRET",
	} {
		if _, present := values[name]; present {
			t.Fatalf("prepare 环境不应暴露 %s：%v", name, values)
		}
	}
}

func TestDependencyPrepareRejectsNonCanonicalCachePath(t *testing.T) {
	t.Setenv(dependencyCacheEnvironment, "relative-cache")
	result := runPrepareCommand(t.TempDir(), "echo must-not-run", 10)
	if result.NotStarted == "" || !strings.Contains(result.NotStarted, "绝对清理路径") {
		t.Fatalf("非规范缓存路径应在启动隔离命令前被拒绝：%+v", result)
	}
	if strings.Contains(result.Output, "must-not-run") {
		t.Fatalf("被拒绝的依赖准备命令仍被执行：%q", result.Output)
	}
}

func TestDependencyPrepareRejectsInvalidCacheRootAndGradleCache(t *testing.T) {
	assertRejected := func(t *testing.T, cacheRoot, want string) {
		t.Helper()
		t.Setenv(dependencyCacheEnvironment, cacheRoot)
		result := runPrepareCommand(t.TempDir(), "echo must-not-run", 10)
		if result.NotStarted == "" || !strings.Contains(result.NotStarted, want) {
			t.Fatalf("无效缓存应在启动隔离命令前被拒绝：%+v", result)
		}
		if strings.Contains(result.Output, "must-not-run") {
			t.Fatalf("被拒绝的依赖准备命令仍被执行：%q", result.Output)
		}
	}

	t.Run("cache root is a file", func(t *testing.T) {
		cacheRoot := filepath.Join(t.TempDir(), "cache-root")
		if err := os.WriteFile(cacheRoot, []byte("not-a-directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		assertRejected(t, cacheRoot, "不是目录")
	})

	t.Run("cache root is a symlink", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "cache-link")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("当前环境不能创建符号链接：%v", err)
		}
		assertRejected(t, link, "符号链接")
	})

	t.Run("gradle root is a symlink", func(t *testing.T) {
		base := t.TempDir()
		cacheRoot := filepath.Join(base, "cache")
		outside := filepath.Join(base, "outside")
		for _, directory := range []string{cacheRoot, outside} {
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(outside, filepath.Join(cacheRoot, "gradle")); err != nil {
			t.Skipf("当前环境不能创建符号链接：%v", err)
		}
		assertRejected(t, cacheRoot, "依赖缓存 gradle 必须是普通目录")
	})

	t.Run("gradle tree contains a symlink", func(t *testing.T) {
		base := t.TempDir()
		cacheRoot := filepath.Join(base, "cache")
		gradleRoot := filepath.Join(cacheRoot, "gradle")
		if err := os.MkdirAll(gradleRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(base, "outside.txt")
		if err := os.WriteFile(outside, []byte("must-not-read"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(gradleRoot, "linked.txt")); err != nil {
			t.Skipf("当前环境不能创建符号链接：%v", err)
		}
		assertRejected(t, cacheRoot, "依赖缓存 gradle 无效")
	})
}

func TestDependencyCacheValidationEnforcesLimits(t *testing.T) {
	gradleRoot := filepath.Join(t.TempDir(), "gradle")
	if err := os.MkdirAll(filepath.Join(gradleRoot, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gradleRoot, "one.bin"), []byte("12345678"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gradleRoot, "nested", "two.bin"), []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := contracts.OpenDirectoryRoot(gradleRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := validateDependencyCacheTreeWithin(root.FS(), 4, 12); err != nil {
		t.Fatalf("边界内的缓存不应被拒绝：%v", err)
	}
	if err := validateDependencyCacheTreeWithin(root.FS(), 3, 12); err == nil ||
		!strings.Contains(err.Error(), "条目超过 3") {
		t.Fatalf("条目数超限未被拒绝：%v", err)
	}
	if err := validateDependencyCacheTreeWithin(root.FS(), 4, 11); err == nil ||
		!strings.Contains(err.Error(), "大小超过 11 字节") {
		t.Fatalf("总大小超限未被拒绝：%v", err)
	}
}

func TestDependencyPrepareMountsCacheReadOnlyForToolEnvironment(t *testing.T) {
	cacheRoot := t.TempDir()
	workspace := t.TempDir()
	for _, name := range []string{"npm", "gradle"} {
		if err := os.MkdirAll(filepath.Join(cacheRoot, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cacheRoot, "decoy.txt"), []byte("untrusted-root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheRoot, "npm", "marker.txt"), []byte("npm-cache\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheRoot, "gradle", "marker.txt"), []byte("gradle-cache\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(dependencyCacheEnvironment, cacheRoot)
	tool := installGateTestTool(t)
	command := (&gateFixture{t: t, tool: tool}).command("cache-env")
	result := runPrepareCommand(workspace, command, 20)
	if strings.Contains(result.NotStarted, "缺少 bubblewrap") {
		t.Skipf("当前 Linux Runner 未安装 bwrap：%s", result.NotStarted)
	}
	if result.NotStarted != "" || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("缓存准备命令失败：%+v", result)
	}
	for name, want := range map[string]string{
		"NPM_CONFIG_CACHE":    filepath.Join(workspace, dependencyCacheStageDirectory, "npm"),
		"PIP_CACHE_DIR":       filepath.Join(workspace, dependencyCacheStageDirectory, "pip"),
		"UV_CACHE_DIR":        filepath.Join(workspace, dependencyCacheStageDirectory, "uv"),
		"GRADLE_RO_DEP_CACHE": filepath.Join(cacheRoot, "gradle"),
		"GRADLE_USER_HOME":    filepath.Join(workspace, ".tayama-gradle-home"),
	} {
		var actual string
		for _, line := range strings.Split(result.Output, "\n") {
			nameValue, value, found := strings.Cut(line, "=")
			if found && nameValue == name {
				actual = strings.TrimSuffix(value, "\r")
				break
			}
		}
		actualInfo, actualErr := os.Stat(actual)
		wantInfo, wantErr := os.Stat(want)
		if actual == "" || actualErr != nil || wantErr != nil ||
			!os.SameFile(actualInfo, wantInfo) {
			t.Fatalf("隔离环境输出的 %s 未指向预期目录：got %q want %q", name, actual, want)
		}
	}
	for _, want := range []string{
		"gradle-marker=gradle-cache",
		"gradle-cache-writable=false",
		"cache-root-decoy=blocked",
		"npm-marker=npm-cache",
		"npm-cache-writable=true",
		"gradle-user-home-writable=true",
	} {
		if !strings.Contains(result.Output, want) {
			t.Fatalf("隔离环境输出缺少 %q：%q", want, result.Output)
		}
	}
	if strings.Contains(result.Output, "configuration-leaked") ||
		strings.Contains(result.Output, "cache-was-writable") ||
		strings.Contains(result.Output, "cache-root-decoy-visible") {
		t.Fatalf("依赖缓存边界未生效：%q", result.Output)
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, "npm", "write-probe")); !os.IsNotExist(err) {
		t.Fatalf("prepare 写入污染了共享依赖缓存：%v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, "gradle", "write-probe")); !os.IsNotExist(err) {
		t.Fatalf("prepare 写入污染了只读 Gradle 缓存：%v", err)
	}
	decoy, err := os.ReadFile(filepath.Join(cacheRoot, "decoy.txt"))
	if err != nil || string(decoy) != "untrusted-root\n" {
		t.Fatalf("缓存根中的未验证条目发生变化：%q, %v", decoy, err)
	}
}
