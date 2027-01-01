package gate

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

var commandKey = map[string]string{"lint": "lint", "unit-test": "test"}

const maxSourceFileBytes int64 = 4 << 20

const dependencyCacheEnvironment = "TAYAMA_DEPENDENCY_CACHE_DIR"

const (
	dependencyCacheStageDirectory = ".tayama-dependencies"
	dependencyCacheMaxBytes       = int64(16 << 30)
	dependencyCacheMaxEntries     = 500000
)

var (
	findingLocation = regexp.MustCompile(`((?:[A-Za-z]:)?[^\s:"'()<>|]+\.[A-Za-z]\w*):(\d+)(?::\d+)?`)
	findingFrame    = regexp.MustCompile(`File "([^"]+)", line (\d+)`)
	testErrorLine   = regexp.MustCompile(`(?m)^(?:E\s+)?((?:\w+\.)*\w*(?:Error|Exception|Failure)\b.*)$`)
	leadingNumber   = regexp.MustCompile(`^\d+:\s*`)
)

func relativePath(repo, raw string) (string, bool) {
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(repo, filepath.FromSlash(raw))
	}
	root, _ := filepath.Abs(repo)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return filepath.ToSlash(relative), true
}

func sourceLine(repo, name string, line int) string {
	data, truncated, err := contracts.ReadRegularFileWithin(repo, filepath.ToSlash(name), maxSourceFileBytes)
	if err != nil || truncated {
		return ""
	}
	text := strings.ReplaceAll(strings.ToValidUTF8(string(data), "\uFFFD"), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if line > 0 && line <= len(lines) {
		return strings.TrimSpace(lines[line-1])
	}
	return ""
}

func finding(repo, gateID, name string, line int, summary, evidence, scope, severity, command string) map[string]any {
	before := sourceLine(repo, name, line)
	if before == "" {
		before = "（见证据日志）"
	}
	return map[string]any{
		"severity": severity, "file": name, "line": line, "summary": summary, "root_cause": summary,
		"evidence": evidence, "before": before, "after": "（工具未给出改法，按 suggestion 处理）",
		"suggestion": "修复后重新运行：" + command, "verify": command, "scope": scope,
		"sources": []string{gateID},
	}
}

func toolFindings(repo, gateID, output string, ranges any, command, log string) []map[string]any {
	findings := []map[string]any{}
	seen := map[string]bool{}
	lines := strings.Split(output, "\n")
	for index, text := range lines {
		matches := findingLocation.FindAllStringSubmatch(text, -1)
		for _, match := range matches {
			name, ok := relativePath(repo, match[1])
			if !ok {
				continue
			}
			line, _ := strconv.Atoi(match[2])
			arrow := strings.HasPrefix(strings.TrimSpace(text), "-->")
			message := ""
			if arrow && index > 0 {
				message = lines[index-1]
			} else {
				needle := match[1] + ":" + match[2]
				parts := strings.SplitN(text, needle, 2)
				message = text
				if len(parts) == 2 {
					message = parts[1]
				}
			}
			message = strings.Trim(message, " :")
			message = leadingNumber.ReplaceAllString(message, "")
			key := fmt.Sprintf("%s\x00%d\x00%s", name, line, message)
			if seen[key] {
				continue
			}
			seen[key] = true
			current := inRanges(ranges, name, line)
			scope := "historical"
			severity := "MEDIUM"
			if current {
				scope, severity = "incremental", "HIGH"
			}
			if message == "" {
				message = "检查未通过"
			}
			findings = append(findings, finding(
				repo, gateID, name, line, gateID+"："+message, log, scope, severity, command,
			))
		}
	}
	return findings
}

func lintFindings(repo, output string, ranges any, command, log string) []map[string]any {
	return toolFindings(repo, "lint", output, ranges, command, log)
}

func customGateFindings(
	repo, gateID, output string,
	ranges any,
	command, log string,
	required bool,
) []map[string]any {
	findings := toolFindings(repo, gateID, output, ranges, command, log)
	if len(findings) == 0 {
		severity := "HIGH"
		if !required {
			severity = "MEDIUM"
		}
		return []map[string]any{finding(
			repo, gateID, "（未能定位）", 0,
			gateID+" 未通过，输出中没有可识别的位置",
			log, "incremental", severity, command,
		)}
	}
	if !required {
		for _, item := range findings {
			item["severity"] = "MEDIUM"
		}
	}
	return findings
}

func testFinding(repo, output, command, log string) map[string]any {
	frames := [][2]any{}
	for _, match := range findingFrame.FindAllStringSubmatch(output, -1) {
		if name, ok := relativePath(repo, match[1]); ok && !strings.HasPrefix(name, "runs/") && !strings.HasPrefix(name, ".venv/") {
			line, _ := strconv.Atoi(match[2])
			frames = append(frames, [2]any{name, line})
		}
	}
	for _, match := range findingLocation.FindAllStringSubmatch(output, -1) {
		if name, ok := relativePath(repo, match[1]); ok && !strings.HasPrefix(name, "runs/") && !strings.HasPrefix(name, ".venv/") {
			line, _ := strconv.Atoi(match[2])
			frames = append(frames, [2]any{name, line})
		}
	}
	name, line := "（未能定位）", 0
	if len(frames) > 0 {
		name = frames[len(frames)-1][0].(string)
		line = frames[len(frames)-1][1].(int)
	}
	matches := testErrorLine.FindAllStringSubmatch(output, -1)
	summary := "单测失败"
	if len(matches) > 0 {
		summary = "单测失败：" + strings.TrimSpace(matches[len(matches)-1][1])
	}
	return finding(repo, "unit-test", name, line, summary, log, "incremental", "HIGH", command)
}

func PrepareWorkspace(repo string, record *agentruntime.Run, gateID, command string, timeout float64) (string, error) {
	if command == "" {
		return "", nil
	}
	if timeout <= 0 {
		reason := "整次运行已超时"
		if err := record.Trace("gate:"+gateID+":prepare", "NOT_RUN", agentruntime.TraceOptions{
			Tool: command, Detail: reason,
		}); err != nil {
			return "", err
		}
		return reason, nil
	}
	done := runPrepareCommand(repo, command, timeout)
	done.Output = contracts.RedactText(done.Output)
	ref := "evidence/" + gateID + "-prepare.log"
	if err := record.WriteFiles([]agentruntime.RunFile{{
		Path: ref, Data: []byte(done.Output), Mode: 0o644,
	}}); err != nil {
		return "", contracts.Errorf("无法写入依赖准备日志：%v", err)
	}
	status := "PASS"
	reason := ""
	switch {
	case done.NotStarted != "":
		status, reason = "NOT_RUN", done.NotStarted
	case done.ExitCode != nil && *done.ExitCode != 0:
		status = "NOT_RUN"
		reason = "commands.prepare 失败，退出码 " + strconv.Itoa(*done.ExitCode)
	}
	if err := record.Trace("gate:"+gateID+":prepare", status, agentruntime.TraceOptions{
		Tool: command, OutputRef: ref, Detail: reason,
	}); err != nil {
		return "", err
	}
	return reason, nil
}

func runPrepareCommand(workspace, command string, timeout float64) agentruntime.CommandResult {
	cacheRoot := os.Getenv(dependencyCacheEnvironment)
	if cacheRoot == "" {
		return agentruntime.RunCommandIsolated(command, workspace, timeout)
	}
	resolvedWorkspace, resolvedCacheRoots, err := agentruntime.ResolveIsolatedCommandPaths(
		workspace, []string{cacheRoot},
	)
	if err != nil {
		return agentruntime.CommandResult{NotStarted: err.Error()}
	}
	resolvedCacheRoot := resolvedCacheRoots[0]
	gradleCache, err := stageDependencyCachesForPrepare(resolvedCacheRoot, resolvedWorkspace)
	if err != nil {
		return agentruntime.CommandResult{NotStarted: err.Error()}
	}
	readRoots := []string{}
	if gradleCache != "" {
		_, readRoots, err = agentruntime.ResolveIsolatedCommandPaths(
			resolvedWorkspace, []string{gradleCache},
		)
		if err != nil {
			return agentruntime.CommandResult{NotStarted: err.Error()}
		}
	}
	return agentruntime.RunIsolatedCommand(agentruntime.IsolatedCommandOptions{
		Command: command, Workspace: resolvedWorkspace,
		Env: dependencyPrepareEnvironment(resolvedCacheRoot, resolvedWorkspace), TimeoutSeconds: timeout,
		ReadRoots: readRoots,
	})
}

func dependencyPrepareEnvironment(cacheRoot, workspace string) []string {
	environment := agentruntime.ToolEnvironment(os.Environ())
	stageRoot := filepath.Join(workspace, dependencyCacheStageDirectory)
	mavenRepository := filepath.Join(stageRoot, "maven")
	mavenOption := "-Dmaven.repo.local=" + mavenRepository
	if strings.ContainsAny(mavenRepository, " \t") {
		mavenOption = `-Dmaven.repo.local="` + strings.ReplaceAll(mavenRepository, `"`, `\"`) + `"`
	}
	values := [][2]string{
		{"NPM_CONFIG_CACHE", filepath.Join(stageRoot, "npm")},
		{"PIP_CACHE_DIR", filepath.Join(stageRoot, "pip")},
		{"UV_CACHE_DIR", filepath.Join(stageRoot, "uv")},
		{"MAVEN_OPTS", mavenOption},
		{"GRADLE_RO_DEP_CACHE", filepath.Join(cacheRoot, "gradle")},
		{"GRADLE_USER_HOME", filepath.Join(workspace, ".tayama-gradle-home")},
	}
	for _, item := range values {
		environment = replaceEnvironmentValue(environment, item[0], item[1])
	}
	return environment
}

func replaceEnvironmentValue(environment []string, name, value string) []string {
	result := environment[:0]
	for _, item := range environment {
		existing, _, found := strings.Cut(item, "=")
		if found && strings.EqualFold(existing, name) {
			continue
		}
		result = append(result, item)
	}
	return append(result, name+"="+value)
}

func stageDependencyCaches(cacheRoot, workspace string) error {
	_, err := stageDependencyCachesForPrepare(cacheRoot, workspace)
	return err
}

func stageDependencyCachesForPrepare(cacheRoot, workspace string) (string, error) {
	cacheRootHandle, err := contracts.OpenDirectoryRoot(cacheRoot, false)
	if err != nil {
		return "", fmt.Errorf("依赖缓存根必须是普通目录：%w", err)
	}
	defer func() {
		_ = cacheRootHandle.Close()
	}()
	stageRoot := filepath.Join(workspace, dependencyCacheStageDirectory)
	if err := os.MkdirAll(stageRoot, 0o755); err != nil {
		return "", fmt.Errorf("无法创建依赖缓存工作副本：%w", err)
	}
	for _, name := range []string{"npm", "pip", "uv", "maven"} {
		target := filepath.Join(stageRoot, name)
		root, exists, err := openDependencyCacheSource(cacheRootHandle, cacheRoot, name)
		if err != nil {
			return "", err
		}
		if !exists {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", fmt.Errorf("无法创建空依赖缓存 %s：%w", name, err)
			}
			continue
		}
		if err := validateDependencyCacheTree(root.FS()); err != nil {
			_ = root.Close()
			return "", fmt.Errorf("依赖缓存 %s 无效：%w", name, err)
		}
		if err := os.CopyFS(target, root.FS()); err != nil {
			_ = root.Close()
			return "", fmt.Errorf("无法复制依赖缓存 %s：%w", name, err)
		}
		if err := root.Close(); err != nil {
			return "", fmt.Errorf("无法关闭依赖缓存 %s：%w", name, err)
		}
	}
	gradleRoot, exists, err := openDependencyCacheSource(cacheRootHandle, cacheRoot, "gradle")
	if err != nil {
		return "", err
	}
	if !exists {
		return "", nil
	}
	if err := validateDependencyCacheTree(gradleRoot.FS()); err != nil {
		_ = gradleRoot.Close()
		return "", fmt.Errorf("依赖缓存 gradle 无效：%w", err)
	}
	if err := gradleRoot.Close(); err != nil {
		return "", fmt.Errorf("无法关闭依赖缓存 gradle：%w", err)
	}
	return filepath.Join(cacheRoot, "gradle"), nil
}

func openDependencyCacheSource(cacheRootHandle *os.Root, cacheRoot, name string) (*os.Root, bool, error) {
	info, err := cacheRootHandle.Lstat(name)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("无法读取依赖缓存 %s：%w", name, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, false, fmt.Errorf("依赖缓存 %s 必须是普通目录", name)
	}
	root, err := contracts.OpenChildDirectoryAtRoot(cacheRootHandle, name)
	if err != nil {
		return nil, false, fmt.Errorf("无法打开依赖缓存 %s（%s）：%w", name, filepath.Join(cacheRoot, name), err)
	}
	return root, true, nil
}

func validateDependencyCacheTree(fsys fs.FS) error {
	return validateDependencyCacheTreeWithin(
		fsys, dependencyCacheMaxEntries, dependencyCacheMaxBytes,
	)
}

func validateDependencyCacheTreeWithin(fsys fs.FS, maxEntries int, maxBytes int64) error {
	entries := 0
	var size int64
	err := fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		entries++
		if entries > maxEntries {
			return fmt.Errorf("条目超过 %d", maxEntries)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("包含符号链接：%s", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("包含非常规文件：%s", path)
		}
		if info.Size() > maxBytes-size {
			return fmt.Errorf("大小超过 %d 字节", maxBytes)
		}
		size += info.Size()
		return nil
	})
	return err
}

func RunCheck(
	repo string,
	record *agentruntime.Run,
	gateID, command string,
	timeout float64,
	ranges any,
	skipReason, partialReason, unavailable string,
	metadata gateCheckMetadata,
) (map[string]any, error) {
	result := map[string]any{
		"gate_id": gateID, "status": "PASS", "reason": nil, "command": nil,
		"exit_code": nil, "findings": []any{}, "evidence_refs": []string{},
		"required": metadata.Required, "areas": append([]string(nil), metadata.Areas...),
		"custom": metadata.Custom, "observed_area": metadata.ObservedArea,
		"started_at": time.Now().UTC().Format(time.RFC3339Nano),
	}
	if timeout > 0 {
		result["timeout_seconds"] = timeout
	}
	if command != "" {
		result["command"] = command
	}
	findings := []map[string]any{}
	switch {
	case skipReason != "":
		result["status"] = "SKIPPED"
		result["reason"] = skipReason
	case unavailable != "":
		result["status"] = "NOT_RUN"
		result["reason"] = unavailable
	case command == "":
		result["status"] = "NOT_RUN"
		key := commandKey[gateID]
		if key == "" {
			key = gateID
		}
		result["reason"] = "注册表缺少 commands." + key
	case timeout <= 0:
		result["status"] = "NOT_RUN"
		result["reason"] = "整次运行已超时"
	default:
		done := agentruntime.RunCommandIsolated(command, repo, timeout)
		done.Output = contracts.RedactText(done.Output)
		ref := "evidence/" + gateID + ".log"
		if err := record.WriteFiles([]agentruntime.RunFile{{
			Path: ref, Data: []byte(done.Output), Mode: 0o644,
		}}); err != nil {
			return nil, contracts.Errorf("无法写入 Gate 日志：%v", err)
		}
		result["evidence_refs"] = []string{ref}
		if done.ExitCode != nil {
			result["exit_code"] = *done.ExitCode
		}
		result["timed_out"] = done.TimedOut
		switch {
		case done.NotStarted != "":
			result["status"] = "NOT_RUN"
			result["reason"] = done.NotStarted
		case done.ExitCode != nil && *done.ExitCode != 0 && gateID == "unit-test":
			result["status"] = "BLOCKED"
			result["reason"] = "单测失败，退出码 " + strconv.Itoa(*done.ExitCode)
			findings = append(findings, testFinding(repo, done.Output, command, ref))
		case done.ExitCode != nil && *done.ExitCode != 0 && metadata.Custom:
			result["status"] = "BLOCKED"
			result["reason"] = gateID + " 未通过，退出码 " + strconv.Itoa(*done.ExitCode)
			findings = append(findings, customGateFindings(
				repo, gateID, done.Output, ranges, command, ref, metadata.Required,
			)...)
		case done.ExitCode != nil && *done.ExitCode != 0:
			findings = lintFindings(repo, done.Output, ranges, command, ref)
			if len(findings) == 0 {
				findings = append(findings, finding(
					repo, "lint", "（未能定位）", 0, "lint 未通过，输出中没有可识别的位置",
					ref, "incremental", "HIGH", command,
				))
			}
			blocked := false
			for _, item := range findings {
				if contracts.String(item, "scope") == "incremental" {
					blocked = true
				}
			}
			if blocked {
				result["status"] = "BLOCKED"
				result["reason"] = "lint 未通过，退出码 " + strconv.Itoa(*done.ExitCode)
			} else {
				result["reason"] = "lint 只报出历史问题，不计入本次阻断"
			}
		case partialReason != "":
			result["status"] = "PARTIAL"
			result["reason"] = partialReason
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		leftFile, rightFile := contracts.String(findings[i], "file"), contracts.String(findings[j], "file")
		if leftFile != rightFile {
			return leftFile < rightFile
		}
		left, _ := contracts.Int(findings[i]["line"])
		right, _ := contracts.Int(findings[j]["line"])
		if left != right {
			return left < right
		}
		return contracts.String(findings[i], "summary") < contracts.String(findings[j], "summary")
	})
	payload := make([]any, len(findings))
	for index, item := range findings {
		item["id"] = gateID + "-" + strconv.Itoa(index+1)
		payload[index] = item
	}
	result["findings"] = payload
	result["ended_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if err := record.WriteJSONFile("evidence/gates/"+gateID+".json", result); err != nil {
		return nil, err
	}
	if err := record.Trace("gate:"+gateID, contracts.String(result, "status"), agentruntime.TraceOptions{
		Tool: command, OutputRef: "evidence/gates/" + gateID + ".json", Detail: stringValue(result["reason"]),
	}); err != nil {
		return nil, err
	}
	return result, nil
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}
