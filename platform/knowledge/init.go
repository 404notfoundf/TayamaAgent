package knowledge

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"tayamaagent.local/platform/contracts"
)

type moduleInfo struct {
	Path    string
	Title   string
	Summary string
	Doc     string
}

func Init(root string) (Result, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return Result{}, err
	}
	title, summary := projectOverview(root)
	modules, evidence := discoverModules(root)
	inputs := []Change{}
	addMissing := func(path, content string) error {
		_, exists, err := readKnowledgeFile(root, path)
		if err != nil {
			return err
		}
		if !exists {
			inputs = append(inputs, Change{Path: path, Content: content})
		}
		return nil
	}

	agents, hasAgents, err := readKnowledgeFile(root, "AGENTS.md")
	if err != nil {
		return Result{}, err
	}
	if !hasAgents {
		agents = agentsGuide
		inputs = append(inputs, Change{Path: "AGENTS.md", Content: agents})
	} else if !strings.Contains(agents, "knowledge/README.md") {
		agents = strings.TrimRight(agents, "\n") + "\n\n" + agentsGuide
		inputs = append(inputs, Change{Path: "AGENTS.md", Content: agents})
	}

	moduleLines := []string{}
	for _, module := range modules {
		moduleLines = append(moduleLines, fmt.Sprintf("- `%s` → [`%s`](%s) — %s",
			module.Path, module.Doc, strings.TrimPrefix(module.Doc, "knowledge/"), module.Summary))
		if err := addMissing(module.Doc, renderModuleDoc(module)); err != nil {
			return Result{}, err
		}
	}
	if len(moduleLines) == 0 {
		moduleLines = append(moduleLines, "- 尚未识别到独立模块，请负责人补充。")
	}
	if err := addMissing("knowledge/README.md", renderKnowledgeIndex(title, summary, moduleLines)); err != nil {
		return Result{}, err
	}
	if err := addMissing("knowledge/docs/architecture.md", renderArchitecture(title, summary, modules)); err != nil {
		return Result{}, err
	}
	if err := addMissing("knowledge/topics/README.md", topicsGuide); err != nil {
		return Result{}, err
	}
	if err := addMissing("knowledge/skills/README.md", skillsGuide); err != nil {
		return Result{}, err
	}
	if err := addMissing("knowledge/map.yml", renderMap(modules)); err != nil {
		return Result{}, err
	}

	changes, patch, conflicts, err := prepareChanges(root, inputs, true)
	if err != nil {
		return Result{}, err
	}
	result := baseResult(ActionInit)
	result.Changes = changes
	result.ProposedPatch = patch
	result.Conflicts = conflicts
	result.Evidence = sortedUnique((append([]string{"knowledge/map.yml"}, evidence...)))
	if len(conflicts) > 0 {
		result.Status = "NEEDS_HUMAN"
		result.Decision = DecisionNeedsHuman
		result.HumanAction = "resolve_knowledge_conflicts"
		return result, nil
	}
	if len(changes) == 0 {
		result.Status = "PASS"
		result.Decision = DecisionNoChange
		result.Warnings = []string{"知识库基线已经存在，没有生成修改"}
		return result, nil
	}
	result.Status = "NEEDS_HUMAN"
	result.Decision = DecisionUpdate
	result.HumanAction = "review_knowledge_patch"
	result.Warnings = []string{"新建文档使用 status=draft，负责人确认后改为 verified"}
	return result, nil
}

func repositoryRoot(explicit string) (string, error) {
	root := strings.TrimSpace(explicit)
	if root == "" {
		current, err := os.Getwd()
		if err != nil {
			return "", contracts.Errorf("无法定位当前目录：%v", err)
		}
		root = current
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", contracts.Errorf("无法定位业务仓：%v", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
		absolute = resolved
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.IsDir() {
		return "", contracts.Errorf("业务仓目录不存在：%s", root)
	}
	return absolute, nil
}

func projectOverview(root string) (string, string) {
	title := filepath.Base(root)
	data, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return title, "待负责人补充项目目标、用户和主要边界。"
	}
	text := normalizeNewlines(string(data))
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			title = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			break
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "```") ||
			strings.HasPrefix(trimmed, "[!") || strings.HasPrefix(trimmed, "<") {
			continue
		}
		return title, trimmed
	}
	return title, "待负责人补充项目目标、用户和主要边界。"
}

func discoverModules(root string) ([]moduleInfo, []string) {
	paths := map[string]bool{}
	for _, container := range []string{"src", "app", "lib", "internal", "pkg", "modules", "packages", "cmd"} {
		base := filepath.Join(root, container)
		entries, err := os.ReadDir(base)
		if err != nil || !isDirectory(base) {
			continue
		}
		children := 0
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") {
				continue
			}
			paths[filepath.ToSlash(filepath.Join(container, entry.Name()))] = true
			children++
		}
		if children == 0 {
			paths[container] = true
		}
	}
	if len(paths) == 0 {
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if entry.IsDir() && !ignoredTopLevel(entry.Name()) {
				path := filepath.Join(root, entry.Name())
				if hasSourceFile(path) || fileExists(filepath.Join(path, "README.md")) {
					paths[entry.Name()] = true
				}
			}
		}
	}
	names := sortedKeys(paths)
	modules := make([]moduleInfo, 0, len(names))
	evidence := []string{"knowledge/map.yml"}
	usedDocs := map[string]bool{}
	for _, name := range names {
		doc := "knowledge/modules/" + slug(name) + ".md"
		if usedDocs[doc] {
			doc = "knowledge/modules/" + slug(name) + "-" + digestText(name)[:8] + ".md"
		}
		usedDocs[doc] = true
		summary := moduleSummary(root, name)
		modules = append(modules, moduleInfo{
			Path: name, Title: strings.ReplaceAll(name, "/", " / "),
			Summary: summary, Doc: doc,
		})
		evidence = append(evidence, name)
		for _, candidate := range []string{name + "/README.md", filepath.ToSlash(filepath.Join(name, "README.md"))} {
			if fileExists(filepath.Join(root, filepath.FromSlash(candidate))) {
				evidence = append(evidence, candidate)
				break
			}
		}
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].Path < modules[j].Path })
	return modules, sortedUnique(evidence)
}

func moduleSummary(root, name string) string {
	for _, candidate := range []string{name + "/README.md", filepath.ToSlash(filepath.Join(name, "README.md"))} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(candidate)))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(normalizeNewlines(string(data)), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "```") &&
				!strings.HasPrefix(line, "<") {
				return line
			}
		}
	}
	return "负责人待确认该模块的职责和边界"
}

func slug(value string) string {
	var builder strings.Builder
	lastDash := false
	for _, char := range strings.ToLower(value) {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			builder.WriteRune(char)
			lastDash = false
		} else if !lastDash {
			builder.WriteByte('-')
			lastDash = true
		}
	}
	result := strings.Trim(builder.String(), "-")
	if result == "" {
		return "module"
	}
	return result
}

func renderMap(modules []moduleInfo) string {
	var builder strings.Builder
	if len(modules) == 0 {
		builder.WriteString("version: 1\nrules: []\n")
		return builder.String()
	}
	builder.WriteString("version: 1\nrules:\n")
	for _, module := range modules {
		fmt.Fprintf(&builder, "  - paths:\n      - %s\n    docs:\n      - %s\n",
			yamlScalar(module.Path+"/**"), yamlScalar(module.Doc))
	}
	return builder.String()
}

func renderKnowledgeIndex(title, summary string, moduleLines []string) string {
	return fmt.Sprintf("# %s 知识库\n\n%s\n\n", title, summary) +
		"## 阅读顺序\n\n1. 本页\n2. [架构](docs/architecture.md)\n" +
		"3. 与任务相关的模块页\n4. [专题](topics/README.md)与[任务说明](skills/README.md)\n\n" +
		"## 模块\n\n" + strings.Join(moduleLines, "\n") + "\n\n" +
		"## 维护规则\n\n" +
		"- 正文必须有源码、测试、运行记录或人工确认作为证据。\n" +
		"- 代码变更后运行 `tayama-workflow knowledge sync`，先看受影响文档和候选 patch。\n" +
		"- 候选 patch 经人确认后再运行 `tayama-workflow knowledge apply`。\n" +
		"- `status: draft` 的页面在负责人确认前不能视为已核准知识。\n"
}

func renderArchitecture(title, summary string, modules []moduleInfo) string {
	var moduleLines []string
	for _, module := range modules {
		moduleLines = append(moduleLines, fmt.Sprintf("- `%s`：%s", module.Path, module.Summary))
	}
	if len(moduleLines) == 0 {
		moduleLines = []string{"- 尚未识别到独立模块。"}
	}
	return fmt.Sprintf(`---
title: %s
status: draft
---

# 架构

%s

## 模块边界

%s

## 负责人确认项

- 核心数据流与调用关系
- 外部依赖与失败边界
- 配置、权限和部署约束
`, yamlScalar(title+" 架构"), summary, strings.Join(moduleLines, "\n"))
}

func renderModuleDoc(module moduleInfo) string {
	return fmt.Sprintf(`---
title: %s
status: draft
source_paths:
  - %s
---

# %s

%s

## 职责

待负责人补充。

## 入口与依赖

待负责人补充。

## 配置与数据

待负责人补充。

## 验证

待负责人补充。
`, yamlScalar(module.Title), yamlScalar(module.Path+"/**"), module.Title, module.Summary)
}

func yamlScalar(value string) string {
	return fmt.Sprintf("%q", value)
}

func ignoredTopLevel(name string) bool {
	name = strings.ToLower(name)
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	switch name {
	case "docs", "knowledge", "runs", "tests", "test", "scripts", "vendor", "node_modules", "dist", "build":
		return true
	}
	return false
}

func hasSourceFile(root string) bool {
	found := false
	filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			if path != root && ignoredTopLevel(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(entry.Name())) {
		case ".go", ".py", ".js", ".jsx", ".ts", ".tsx", ".java", ".kt", ".rs", ".c", ".cc", ".cpp", ".cs", ".rb", ".php", ".swift":
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

const agentsGuide = `## 项目知识

开始修改前读取 ` + "`knowledge/README.md`" + `，并只加载与当前任务相关的模块页。

提交前运行 ` + "`tayama-workflow knowledge sync --repo-root . --baseline <基线>`" + `。知识候选只生成 patch，经人确认后再应用；代码变更与受影响知识应一起提交。
`

const topicsGuide = `# 专题

专题页记录跨模块规则、术语、配置和已确认决策。每页使用 ` + "`status: draft|verified`" + ` 标注确认状态，并在正文保留对应源码、测试或运行记录证据。
`

const skillsGuide = `# 任务说明

任务说明页记录可重复执行的操作步骤、前置条件和验证方式。操作步骤不能替代业务代码，也不能保存凭据。
`
