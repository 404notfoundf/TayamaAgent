package evaluation

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAdapterRunnerBinaryDiscoversCodexAndMountsReadOnlyRoot(t *testing.T) {
	t.Setenv("TAYAMA_RUNNER_BIN", "")
	t.Setenv("CODEX_AGENT_BIN", "")
	t.Setenv("CURSOR_AGENT_BIN", "")
	t.Setenv("CODEX_HOME", "host-private-codex-home")
	root := t.TempDir()
	codex := filepath.Join(root, "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(codex), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codex, []byte("codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	lookup := func(name string) (string, error) {
		if name == "codex" {
			return codex, nil
		}
		return "", errors.New("not found")
	}
	resolved := adapterRunnerBinaryForRequestWithLookup(AdapterRequest{}, lookup)
	if resolved != codex {
		t.Fatalf("未发现 codex Runner：got %q want %q", resolved, codex)
	}
	requested := adapterRunnerBinaryForRequestWithLookup(
		AdapterRequest{Runner: "runner-codex.sh"}, func(name string) (string, error) {
			if name == "agent" {
				return filepath.Join(root, "bin", "agent"), nil
			}
			return lookup(name)
		},
	)
	if requested != codex {
		t.Fatalf("Codex Runner 请求未优先发现 codex：got %q want %q", requested, codex)
	}
	for _, request := range []AdapterRequest{
		{
			Runner: "bash",
			Args:   []string{filepath.Join(root, "runner-codex.sh")},
		},
		{
			Runner: "powershell.exe",
			Args: []string{
				"-NoProfile", "-File", filepath.Join(root, "runner-codex.ps1"),
			},
		},
	} {
		resolved := adapterRunnerBinaryForRequestWithLookup(
			request, func(name string) (string, error) {
				if name == "agent" {
					return filepath.Join(root, "bin", "agent"), nil
				}
				return lookup(name)
			},
		)
		if resolved != codex {
			t.Fatalf(
				"Codex 包装脚本 %v 未优先发现 codex：got %q want %q",
				request.Args, resolved, codex,
			)
		}
	}
	if mount := adapterReadRoot(resolved); mount != root {
		t.Fatalf("Codex 可执行文件没有映射到安装根只读挂载：got %q want %q", mount, root)
	}

	stageRoot := t.TempDir()
	stage := &isolatedAdapterStage{
		root: stageRoot, repoDir: filepath.Join(stageRoot, "repo"),
		evidenceDir: filepath.Join(stageRoot, "run", "evidence"),
		promptPath:  filepath.Join(stageRoot, "prompt.md"),
		outputPath:  filepath.Join(stageRoot, "response.json"),
		cursorHome:  filepath.Join(stageRoot, "skill-home"),
	}
	environment := adapterIsolationEnvironmentWithRunner(
		AdapterRequest{}, stage, resolved,
	)
	if !containsEnvironment(environment, "TAYAMA_RUNNER_BIN", resolved) ||
		!containsEnvironment(environment, "CODEX_AGENT_BIN", resolved) {
		t.Fatalf("隔离 Runner 环境没有传入 Codex 可执行文件：%v", environment)
	}
	for _, item := range environment {
		if strings.HasPrefix(strings.ToUpper(item), "CODEX_HOME=") {
			t.Fatalf("隔离 Runner 环境不得隐式继承 CODEX_HOME：%v", environment)
		}
	}

	custom := filepath.Join(root, "acme-runner")
	if err := os.WriteFile(custom, []byte("custom-runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_AGENT_BIN", filepath.Join(root, "host-codex-agent"))
	t.Setenv("CURSOR_AGENT_BIN", filepath.Join(root, "host-cursor-agent"))
	t.Setenv("CURSOR_HOME", filepath.Join(root, "host-cursor-home"))
	t.Setenv("CURSOR_API_KEY", "host-cursor-key")
	customRequest := AdapterRequest{Runner: custom}
	resolvedCustom := adapterRunnerBinaryForRequestWithLookup(
		customRequest, func(string) (string, error) {
			t.Fatal("直接自定义 Runner 不应回退为 agent/codex 查找")
			return "", errors.New("unexpected lookup")
		},
	)
	if resolvedCustom != custom {
		t.Fatalf("直接自定义 Runner 未作为执行器：got %q want %q", resolvedCustom, custom)
	}
	if mount := adapterReadRoot(resolvedCustom); mount != root {
		t.Fatalf("自定义 Runner 安装根没有进入只读挂载：got %q want %q", mount, root)
	}
	customEnvironment := adapterIsolationEnvironmentWithRunner(
		customRequest, stage, resolvedCustom,
	)
	if !containsEnvironment(customEnvironment, "TAYAMA_RUNNER_BIN", resolvedCustom) {
		t.Fatalf("自定义 Runner 环境未指向直接可执行文件：%v", customEnvironment)
	}
	for _, name := range []string{
		"CODEX_AGENT_BIN", "CURSOR_AGENT_BIN", "CURSOR_HOME", "CURSOR_API_KEY",
	} {
		for _, item := range customEnvironment {
			if strings.HasPrefix(strings.ToUpper(item), strings.ToUpper(name)+"=") {
				t.Fatalf("自定义 Runner 不应收到专属变量 %s：%v", name, customEnvironment)
			}
		}
	}
}

func TestIsolatedAdapterStagesOnlyTrustedSkills(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	evidence := filepath.Join(root, "run", "evidence")
	agentSkill := filepath.Join(root, "trusted-agent-skill")
	harnessSource := filepath.Join(root, "trusted-agents-root", "diagnosing-bugs")
	decoyHome := filepath.Join(root, "decoy-cursor-home")
	for _, directory := range []string{
		filepath.Join(repo, ".cursor", "skills", "gate-agent"),
		filepath.Join(repo, ".agents", "skills", "diagnosing-bugs"),
		filepath.Join(repo, ".claude", "rules"),
		filepath.Join(repo, "packages", "api", ".cursor", "rules"),
		filepath.Join(repo, "packages", "api", ".agents", "skills", "helper"),
		filepath.Join(repo, "src"),
		evidence,
		agentSkill,
		filepath.Join(harnessSource, "nested"),
		filepath.Join(decoyHome, "skills", "diagnosing-bugs"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(repo, "src", "main.go"):                                             "package main\n",
		filepath.Join(repo, ".cursor", "skills", "gate-agent", "SKILL.md"):                "candidate skill",
		filepath.Join(repo, ".agents", "skills", "diagnosing-bugs", "SKILL.md"):           "candidate harness skill",
		filepath.Join(repo, ".cursorrules"):                                               "candidate cursor rule",
		filepath.Join(repo, "AGENTS.md"):                                                  "candidate repo instruction",
		filepath.Join(repo, "src", "AGENTS.md"):                                           "candidate nested instruction",
		filepath.Join(repo, ".claude", "rules", "review.md"):                              "candidate claude rule",
		filepath.Join(repo, "packages", "api", ".cursor", "rules", "review.mdc"):          "nested candidate cursor rule",
		filepath.Join(repo, "packages", "api", ".agents", "skills", "helper", "SKILL.md"): "nested candidate skill",
		filepath.Join(agentSkill, "SKILL.md"):                                             "trusted agent skill",
		filepath.Join(agentSkill, "analysis.md"):                                          "trusted support",
		filepath.Join(harnessSource, "SKILL.md"):                                          "trusted harness",
		filepath.Join(harnessSource, "notes.md"):                                          "trusted harness notes",
		filepath.Join(harnessSource, "AGENTS.md"):                                         "trusted nested instructions",
		filepath.Join(harnessSource, "nested", "reference.md"):                            "trusted nested reference",
		filepath.Join(decoyHome, "skills", "diagnosing-bugs", "SKILL.md"):                 "decoy harness",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CURSOR_HOME", decoyHome)
	t.Setenv("TAYAMA_RUNNER_API_KEY", "controlled-runner-key")
	t.Setenv("OPENAI_API_KEY", "must-not-leak")
	t.Setenv("CODEX_HOME", "must-not-leak")
	request := AdapterRequest{
		RepoDir: repo, EvidenceDir: evidence,
		SkillFile: filepath.Join(agentSkill, "SKILL.md"),
		TrustedSkillSources: map[string]string{
			"diagnosing-bugs": filepath.Join(harnessSource, "SKILL.md"),
		},
		Isolated: true,
	}
	stage, err := prepareIsolatedAdapterStage(request)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.close()

	for relative, directory := range map[string]string{
		"src/main.go":               stage.repoDir,
		"trusted-skill/SKILL.md":    stage.root,
		"trusted-skill/analysis.md": stage.root,
	} {
		body, err := os.ReadFile(filepath.Join(directory, relative))
		if err != nil {
			t.Fatalf("缺少隔离暂存文件 %s：%v", relative, err)
		}
		if relative == "trusted-skill/analysis.md" && string(body) != "trusted support" {
			t.Fatalf("Agent Skill 支持文件未完整暂存：%q", body)
		}
	}
	for _, relative := range []string{
		".cursor", ".agents", ".codex", ".claude", ".git",
		"packages/api/.cursor", "packages/api/.agents",
		".cursorrules", "AGENTS.md", "src/AGENTS.md",
	} {
		if _, err := os.Lstat(filepath.Join(stage.repoDir, relative)); !os.IsNotExist(err) {
			t.Fatalf("候选仓库规则或控制路径进入了隔离副本：%s", relative)
		}
	}
	harnessNotes, err := os.ReadFile(
		filepath.Join(stage.cursorHome, "skills", "diagnosing-bugs", "notes.md"),
	)
	if err != nil || string(harnessNotes) != "trusted harness notes" {
		t.Fatalf("受信 Harness Skill 支持文件未完整暂存：%q, %v", harnessNotes, err)
	}
	harnessSkill, err := os.ReadFile(
		filepath.Join(stage.cursorHome, "skills", "diagnosing-bugs", "SKILL.md"),
	)
	if err != nil || string(harnessSkill) != "trusted harness" {
		t.Fatalf("显式 SourcePath 没有优先于 CURSOR_HOME 中的诱饵目录：%q, %v", harnessSkill, err)
	}
	for relative, expected := range map[string]string{
		"AGENTS.md":           "trusted nested instructions",
		"nested/reference.md": "trusted nested reference",
	} {
		body, err := os.ReadFile(filepath.Join(
			stage.cursorHome, "skills", "diagnosing-bugs", relative,
		))
		if err != nil || string(body) != expected {
			t.Fatalf("受信 Skill 目录复制不完整 %s：%q, %v", relative, body, err)
		}
	}
	environment := adapterIsolationEnvironment(request, stage)
	for _, item := range environment {
		if strings.HasPrefix(strings.ToUpper(item), "CURSOR_HOME=") {
			t.Fatalf("通用 Runner 隔离环境不应注入 CURSOR_HOME：%v", environment)
		}
	}
	if !containsEnvironment(environment, "TAYAMA_SKILL_HOME", stage.cursorHome) ||
		!containsEnvironment(environment, "TAYAMA_RUNNER_API_KEY", "controlled-runner-key") {
		t.Fatalf("隔离环境缺少中性 Skill Home 或受控 Runner 凭据：%v", environment)
	}
	if containsEnvironment(environment, "OPENAI_API_KEY", "must-not-leak") ||
		containsEnvironment(environment, "CODEX_HOME", "must-not-leak") {
		t.Fatalf("隔离环境泄露了未允许的宿主凭据或配置：%v", environment)
	}
	if containsEnvironment(environment, "TAYAMA_ADAPTER_REPO", repo) {
		t.Fatalf("隔离环境暴露了业务仓原路径：%v", environment)
	}
}

func TestIsolatedLegacyCursorRunnerKeepsCursorCompatibilityEnvironment(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CURSOR_API_KEY", "legacy-cursor-key")
	stage := &isolatedAdapterStage{
		root: root, repoDir: filepath.Join(root, "repo"),
		evidenceDir: filepath.Join(root, "run", "evidence"),
		promptPath:  filepath.Join(root, "prompt.md"),
		outputPath:  filepath.Join(root, "response.json"),
		cursorHome:  filepath.Join(root, "skill-home"),
	}
	for _, request := range []AdapterRequest{
		{Agent: "gate", Runner: "runner-cursor.sh"},
		{
			Agent: "gate", Runner: "bash",
			Args: []string{filepath.Join(root, "runner-cursor.sh")},
		},
	} {
		environment := adapterIsolationEnvironmentWithRunner(
			request, stage, filepath.Join(root, "bin", "agent"),
		)
		if !containsEnvironment(environment, "CURSOR_HOME", stage.cursorHome) ||
			!containsEnvironment(environment, "CURSOR_API_KEY", "legacy-cursor-key") ||
			!containsEnvironment(environment, "TAYAMA_SKILL_HOME", stage.cursorHome) {
			t.Fatalf("旧 Cursor Runner 兼容环境缺失：%v", environment)
		}
	}
}

func TestTrustedSkillNamesResolveAcrossApprovedRoots(t *testing.T) {
	const skillName = "diagnosing-bugs"
	tests := []struct {
		name       string
		usesCursor bool
		relative   string
	}{
		{name: "cursor home", usesCursor: true},
		{name: "legacy cursor", relative: ".cursor/skills"},
		{name: "codex home", relative: ".codex/skills"},
		{name: "agents skills", relative: ".agents/skills"},
		{
			name:     "harness core skills",
			relative: ".agents/skills/harness-core/skills",
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			var sourceDirectory string
			if testCase.usesCursor {
				cursorHome := filepath.Join(root, "cursor-home")
				t.Setenv("CURSOR_HOME", cursorHome)
				sourceDirectory = filepath.Join(cursorHome, "skills", skillName)
			} else {
				t.Setenv("CURSOR_HOME", "")
				sourceDirectory = filepath.Join(home, filepath.FromSlash(testCase.relative), skillName)
			}
			if err := os.MkdirAll(filepath.Join(sourceDirectory, "assets"), 0o755); err != nil {
				t.Fatal(err)
			}
			for relative, body := range map[string]string{
				"SKILL.md":       "trusted " + testCase.name,
				"assets/details": "supporting details",
			} {
				if err := os.WriteFile(
					filepath.Join(sourceDirectory, filepath.FromSlash(relative)),
					[]byte(body), 0o644,
				); err != nil {
					t.Fatal(err)
				}
			}
			isolatedHome := filepath.Join(root, "isolated-home")
			if err := stageTrustedAdapterSkills(isolatedHome, []string{skillName}, nil); err != nil {
				t.Fatalf("受信 Skill 根查找失败：%v", err)
			}
			body, err := os.ReadFile(filepath.Join(
				isolatedHome, "skills", skillName, "SKILL.md",
			))
			if err != nil || string(body) != "trusted "+testCase.name {
				t.Fatalf("受信 Skill 副本来源不正确：%q, %v", body, err)
			}
			details, err := os.ReadFile(filepath.Join(
				isolatedHome, "skills", skillName, "assets", "details",
			))
			if err != nil || string(details) != "supporting details" {
				t.Fatalf("受信 Skill 支持目录未完整复制：%q, %v", details, err)
			}
		})
	}
}

func TestTrustedSkillSourcesRejectUnsafeInput(t *testing.T) {
	root := t.TempDir()
	validDirectory := filepath.Join(root, "valid-skill")
	notSkillDirectory := filepath.Join(root, "not-skill")
	directorySource := filepath.Join(root, "directory-source")
	for _, directory := range []string{validDirectory, notSkillDirectory, directorySource} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(validDirectory, "SKILL.md"), []byte("trusted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notSkillDirectory, "NOTES.md"), []byte("trusted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directorySource, "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	validSource := filepath.Join(validDirectory, "SKILL.md")
	tests := []struct {
		name       string
		skillName  string
		sourcePath string
	}{
		{name: "empty name", skillName: "", sourcePath: validSource},
		{name: "traversal name", skillName: "../escape", sourcePath: validSource},
		{name: "space name", skillName: "bad name", sourcePath: validSource},
		{name: "empty source", skillName: "diagnosing-bugs", sourcePath: ""},
		{
			name:       "wrong file name",
			skillName:  "diagnosing-bugs",
			sourcePath: filepath.Join(notSkillDirectory, "NOTES.md"),
		},
		{
			name:       "skill path is directory",
			skillName:  "diagnosing-bugs",
			sourcePath: filepath.Join(directorySource, "SKILL.md"),
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			target := filepath.Join(root, "target-"+strings.ReplaceAll(testCase.name, " ", "-"))
			err := stageTrustedAdapterSkills(
				target, nil, map[string]string{testCase.skillName: testCase.sourcePath},
			)
			if err == nil {
				t.Fatal("不安全的受信 Skill 输入应被拒绝")
			}
		})
	}
}

func TestTrustedSkillSourcesRejectSymlinks(t *testing.T) {
	requireEvaluationSymlinkSupport(t)
	root := t.TempDir()
	outside := filepath.Join(root, "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("source file", func(t *testing.T) {
		directory := filepath.Join(root, "linked-source-file")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(directory, "SKILL.md")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		if err := stageTrustedAdapterSkills(
			filepath.Join(root, "target-file"),
			nil,
			map[string]string{"diagnosing-bugs": link},
		); err == nil {
			t.Fatal("符号链接 SourcePath 应被拒绝")
		}
	})

	t.Run("source directory", func(t *testing.T) {
		realDirectory := filepath.Join(root, "real-skill-directory")
		if err := os.MkdirAll(realDirectory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(realDirectory, "SKILL.md"), []byte("trusted"), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "linked-skill-directory")
		if err := os.Symlink(realDirectory, link); err != nil {
			t.Fatal(err)
		}
		if err := stageTrustedAdapterSkills(
			filepath.Join(root, "target-directory"),
			nil,
			map[string]string{"diagnosing-bugs": filepath.Join(link, "SKILL.md")},
		); err == nil {
			t.Fatal("符号链接 Skill 目录应被拒绝")
		}
	})

	t.Run("source ancestor", func(t *testing.T) {
		realAncestor := filepath.Join(root, "real-ancestor")
		sourceDirectory := filepath.Join(realAncestor, "diagnosing-bugs")
		if err := os.MkdirAll(sourceDirectory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourceDirectory, "SKILL.md"), []byte("trusted"), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "linked-ancestor")
		if err := os.Symlink(realAncestor, link); err != nil {
			t.Fatal(err)
		}
		if err := stageTrustedAdapterSkills(
			filepath.Join(root, "target-ancestor"),
			nil,
			map[string]string{"diagnosing-bugs": filepath.Join(link, "diagnosing-bugs", "SKILL.md")},
		); err == nil {
			t.Fatal("祖先目录为符号链接的 SourcePath 应被拒绝")
		}
	})

	t.Run("support entry", func(t *testing.T) {
		directory := filepath.Join(root, "linked-support")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte("trusted"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(directory, "notes.md")); err != nil {
			t.Fatal(err)
		}
		if err := stageTrustedAdapterSkills(
			filepath.Join(root, "target-support"),
			nil,
			map[string]string{"diagnosing-bugs": filepath.Join(directory, "SKILL.md")},
		); err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("Skill 目录内符号链接未被拒绝：%v", err)
		}
	})

	t.Run("legacy name root", func(t *testing.T) {
		cursorHome := filepath.Join(root, "legacy-linked-root")
		directory := filepath.Join(cursorHome, "skills", "diagnosing-bugs")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(directory, "SKILL.md")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CURSOR_HOME", cursorHome)
		if err := stageTrustedAdapterSkills(
			filepath.Join(root, "target-legacy"),
			[]string{"diagnosing-bugs"},
			nil,
		); err == nil {
			t.Fatal("旧名称兼容入口接受了符号链接 SKILL.md")
		}
	})

	t.Run("legacy name ancestor", func(t *testing.T) {
		realHome := filepath.Join(root, "real-cursor-home")
		directory := filepath.Join(realHome, "skills", "diagnosing-bugs")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte("trusted"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkedHome := filepath.Join(root, "linked-cursor-home")
		if err := os.Symlink(realHome, linkedHome); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CURSOR_HOME", linkedHome)
		if err := stageTrustedAdapterSkills(
			filepath.Join(root, "target-linked-home"),
			[]string{"diagnosing-bugs"},
			nil,
		); err == nil {
			t.Fatal("CURSOR_HOME 祖先为符号链接时不应接受受信 Skill")
		}
	})
}

func TestResolveSkillDoesNotTrustWorkingRepository(t *testing.T) {
	root := t.TempDir()
	skill := filepath.Join(root, ".cursor", "skills", "gate-agent", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("untrusted"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CURSOR_HOME", filepath.Join(root, "empty-cursor-home"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })

	_, err = resolveSkillPath("", "gate-agent")
	if err == nil || strings.Contains(err.Error(), skill) {
		t.Fatalf("自动查找错误接受了当前业务仓 Skill：%v", err)
	}
}

func TestIsolatedScriptRunnerDoesNotInvokeShellScripts(t *testing.T) {
	if _, _, err := isolatedScriptCommand("run.cmd", []string{"arg"}); err == nil ||
		!strings.Contains(err.Error(), "shell") {
		t.Fatalf("隔离 Runner 未拒绝 cmd 脚本：%v", err)
	}
	if runtime.GOOS != "windows" {
		return
	}
	program, args, err := isolatedScriptCommand("runner.ps1", []string{"arg"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.ToLower(program), "powershell.exe") &&
		!strings.HasSuffix(strings.ToLower(program), "pwsh.exe") {
		t.Fatalf("PowerShell Runner 未改用解释器启动：%q", program)
	}
	if len(args) < 4 || args[len(args)-2] != "runner.ps1" || args[len(args)-1] != "arg" {
		t.Fatalf("PowerShell Runner 参数不正确：%v", args)
	}
}

func containsEnvironment(environment []string, targetName, targetValue string) bool {
	for _, item := range environment {
		name, value, found := strings.Cut(item, "=")
		if found && strings.EqualFold(name, targetName) && value == targetValue {
			return true
		}
	}
	return false
}
