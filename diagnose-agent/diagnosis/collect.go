package diagnose

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	maxLines             = 2000
	aroundLines          = 80
	maxSources           = 5
	maxEvidenceFileBytes = 4 << 20
	maxLogFileBytes      = 16 << 20
	compactNone          = "无"
	unverifiedMsg        = "待验证"
)

var configFiles = []string{
	"pyproject.toml", "setup.cfg", "pytest.ini", "tox.ini", "requirements.txt",
	"package.json", "tsconfig.json", "go.mod", "Cargo.toml", "pom.xml",
}

var (
	failureLine = regexp.MustCompile(`(?i)Traceback|Error\b|Exception|FAILED|FAIL\b|panic:|fatal|错误|失败`)
	stackFrame  = regexp.MustCompile(`File "([^"]+)", line (\d+)`)
	location    = regexp.MustCompile(`((?:[A-Za-z]:)?[^\s:"'()<>|]+\.[A-Za-z]\w*):(\d+)`)
	ignoredPath = regexp.MustCompile(`^(runs|\.venv|venv|node_modules|\.git)/`)
)

type textEntry struct {
	Ref  string
	Text string
}

type sourceItem struct {
	File        string `json:"file"`
	Line        int    `json:"line"`
	EvidenceRef string `json:"evidence_ref"`
}

func normalizeText(data []byte) string {
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

func splitLines(text string) []string {
	if text == "" {
		return []string{}
	}
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func failurePoint(text string) int {
	lines := splitLines(text)
	hit := 0
	for index, line := range lines {
		if failureLine.MatchString(line) {
			hit = index + 1
		}
	}
	if hit == 0 {
		return len(lines)
	}
	return hit
}

func excerpt(text string, point int) string {
	lines := splitLines(text)
	if len(lines) <= maxLines {
		return text
	}
	low := point - aroundLines
	if low < 1 {
		low = 1
	}
	high := point + aroundLines
	if high > len(lines) {
		high = len(lines)
	}
	var body strings.Builder
	body.WriteString("[共 " + strconv.Itoa(len(lines)) + " 行，截取 " + strconv.Itoa(low) + "-" + strconv.Itoa(high) + " 行]\n")
	for number := low; number <= high; number++ {
		body.WriteString(strconv.Itoa(number) + "|" + lines[number-1] + "\n")
	}
	return body.String()
}

func rerun(repo string, record *agentruntime.Run, command string, timeout float64) (agentruntime.CommandResult, string, error) {
	return rerunCommandEvidence(repo, record, command, timeout, "command", "rerun_command")
}

func rerunCommandEvidence(
	repo string,
	record *agentruntime.Run,
	command string,
	timeout float64,
	stem string,
	step string,
) (agentruntime.CommandResult, string, error) {
	done := agentruntime.RunCommand(command, repo, timeout)
	done.Output = contracts.RedactText(done.Output)
	ref := "evidence/" + stem + ".log"
	files := []agentruntime.RunFile{{
		Path: ref, Data: []byte(done.Output), Mode: 0o644,
	}}
	if len(splitLines(done.Output)) > maxLines {
		files = append(files, agentruntime.RunFile{
			Path: "evidence/" + stem + ".excerpt.log",
			Data: []byte(excerpt(done.Output, failurePoint(done.Output))),
			Mode: 0o644,
		})
	}
	if err := record.WriteFiles(files); err != nil {
		return done, "", contracts.Errorf("无法写入命令日志：%v", err)
	}
	detail := ""
	switch {
	case done.TimedOut:
		detail = "超时"
	case done.NotStarted != "":
		detail = done.NotStarted
	case done.ExitCode != nil:
		detail = "exit=" + strconv.Itoa(*done.ExitCode)
	}
	status := "ok"
	if done.TimedOut {
		status = "failed"
	}
	if err := record.Trace(step, status, agentruntime.TraceOptions{
		Tool: command, InputRef: "input.json", OutputRef: ref, Detail: detail,
	}); err != nil {
		return done, "", err
	}
	return done, ref, nil
}

func copyLogs(repo string, record *agentruntime.Run, paths []string) ([]textEntry, []string, error) {
	texts := make([]textEntry, 0, len(paths))
	warnings := []string{}
	for index, raw := range paths {
		source := raw
		if !filepath.IsAbs(source) {
			source = filepath.Join(repo, raw)
		}
		capture, err := loadLogCapture(source)
		if err != nil {
			warning := "日志读取失败：" + raw + "（" + err.Error() + "）"
			warnings = append(warnings, warning)
			_ = record.Trace("copy_log", "failed", agentruntime.TraceOptions{InputRef: raw, Detail: err.Error()})
			continue
		}
		text := contracts.RedactText(capture.Text)
		text = contracts.RedactText(text)
		if strings.TrimSpace(text) == "" {
			warnings = append(warnings, "日志为空："+raw)
			_ = record.Trace("copy_log", "failed", agentruntime.TraceOptions{InputRef: raw, Detail: "日志为空"})
			continue
		}
		evidence := capture.Evidence
		if !capture.Streamed {
			evidence = excerpt(text, failurePoint(text))
		}
		evidence = contracts.RedactText(evidence)
		evidence = contracts.RedactText(evidence)
		ref := "evidence/log-" + strconv.Itoa(index+1) + ".txt"
		if err := record.WriteFiles([]agentruntime.RunFile{{
			Path: ref, Data: []byte(evidence), Mode: 0o644,
		}}); err != nil {
			return nil, nil, contracts.Errorf("无法复制日志：%v", err)
		}
		texts = append(texts, textEntry{Ref: ref, Text: text})
		if err := record.Trace("copy_log", "ok", agentruntime.TraceOptions{InputRef: raw, OutputRef: ref}); err != nil {
			return nil, nil, err
		}
	}
	return texts, warnings, nil
}

func resolvedRepo(repo string) string {
	if resolved, err := filepath.EvalSymlinks(repo); err == nil {
		return resolved
	}
	return repo
}

func repoRelative(repo, raw string) (string, bool) {
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(repo, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	root := resolvedRepo(repo)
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

func locate(repo string, texts []textEntry) []sourceItem {
	order := []string{}
	lines := map[string]int{}
	add := func(raw, number string) {
		name, ok := repoRelative(repo, raw)
		if !ok || ignoredPath.MatchString(name) {
			return
		}
		line, err := strconv.Atoi(number)
		if err != nil {
			return
		}
		if _, exists := lines[name]; exists {
			for index, existing := range order {
				if existing == name {
					order = append(order[:index], order[index+1:]...)
					break
				}
			}
		}
		order = append(order, name)
		lines[name] = line
	}
	for _, item := range texts {
		for _, match := range stackFrame.FindAllStringSubmatch(item.Text, -1) {
			add(match[1], match[2])
		}
		for _, match := range location.FindAllStringSubmatch(item.Text, -1) {
			add(match[1], match[2])
		}
	}
	result := make([]sourceItem, 0, maxSources)
	for index := len(order) - 1; index >= 0 && len(result) < maxSources; index-- {
		name := order[index]
		result = append(result, sourceItem{File: name, Line: lines[name]})
	}
	return result
}

func copySources(repo string, record *agentruntime.Run, places []sourceItem) ([]sourceItem, error) {
	items := make([]sourceItem, 0, len(places))
	files := make([]agentruntime.RunFile, 0, len(places)+len(configFiles))
	for _, item := range places {
		data, truncated, err := contracts.ReadRegularFileWithin(repo, item.File, maxEvidenceFileBytes)
		if err != nil {
			return nil, contracts.Errorf("无法读取源码 %s：%v", item.File, err)
		}
		if truncated {
			return nil, contracts.Errorf("源码文件超过 %d 字节上限：%s", maxEvidenceFileBytes, item.File)
		}
		text := contracts.RedactText(normalizeText(data))
		ref := "evidence/source/" + item.File + ".txt"
		files = append(files, agentruntime.RunFile{
			Path: ref, Data: []byte(excerpt(text, item.Line)), Mode: 0o644,
		})
		item.EvidenceRef = ref
		items = append(items, item)
	}
	for _, name := range configFiles {
		data, truncated, err := contracts.ReadRegularFileWithin(repo, name, maxEvidenceFileBytes)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, contracts.Errorf("无法读取配置 %s：%v", name, err)
		}
		if truncated {
			return nil, contracts.Errorf("配置文件超过 %d 字节上限：%s", maxEvidenceFileBytes, name)
		}
		text := contracts.RedactText(normalizeText(data))
		files = append(files, agentruntime.RunFile{
			Path: "evidence/config/" + name, Data: []byte(text), Mode: 0o644,
		})
	}
	if err := record.WriteFiles(files); err != nil {
		return nil, contracts.Errorf("无法写入源码或配置证据：%v", err)
	}
	payloadItems := make([]any, len(items))
	for index, item := range items {
		payloadItems[index] = map[string]any{
			"file": item.File, "line": item.Line, "evidence_ref": item.EvidenceRef,
		}
	}
	if err := record.WriteJSONFile("evidence/sources.json", map[string]any{"items": payloadItems}); err != nil {
		return nil, err
	}
	if err := record.Trace("collect_sources", "ok", agentruntime.TraceOptions{
		OutputRef: "evidence/sources.json", Detail: strconv.Itoa(len(items)) + " 个文件",
	}); err != nil {
		return nil, err
	}
	return items, nil
}

func splitNUL(text string) []string {
	result := []string{}
	for _, item := range strings.Split(text, "\x00") {
		if item != "" {
			result = append(result, item)
		}
	}
	return result
}

func recentDiff(repo string, record *agentruntime.Run) ([]string, []string) {
	text, err := agentruntime.Diff(repo, "HEAD")
	if err != nil {
		return nil, collectDiffFailure(record, err)
	}
	files, err := agentruntime.ChangedFiles(repo, "HEAD")
	if err != nil {
		return nil, collectDiffFailure(record, err)
	}
	previous, err := agentruntime.Git(repo, "rev-parse", "--verify", "--quiet", "HEAD~1")
	if err != nil {
		return nil, collectDiffFailure(record, err)
	}
	if previous.ExitCode == 0 {
		more, err := agentruntime.Diff(repo, "HEAD~1", "HEAD")
		if err != nil {
			return nil, collectDiffFailure(record, err)
		}
		text += "\n# 最近一次提交\n" + more
		names, err := agentruntime.Diff(repo, "--name-only", "-z", "HEAD~1", "HEAD")
		if err != nil {
			return nil, collectDiffFailure(record, err)
		}
		files = append(files, splitNUL(names)...)
	}
	if err := record.WriteFiles([]agentruntime.RunFile{{
		Path: "evidence/recent.diff", Data: []byte(contracts.RedactText(text)), Mode: 0o644,
	}}); err != nil {
		return nil, []string{"没有采集到最近 diff：" + err.Error()}
	}
	seen := map[string]bool{}
	for _, item := range files {
		seen[item] = true
	}
	unique := make([]string, 0, len(seen))
	for item := range seen {
		unique = append(unique, item)
	}
	sort.Strings(unique)
	if err := record.Trace("collect_diff", "ok", agentruntime.TraceOptions{
		Tool: "git", OutputRef: "evidence/recent.diff", Detail: strconv.Itoa(len(unique)) + " 个文件",
	}); err != nil {
		return unique, []string{err.Error()}
	}
	return unique, nil
}

func collectDiffFailure(record *agentruntime.Run, err error) []string {
	_ = record.Trace("collect_diff", "failed", agentruntime.TraceOptions{Tool: "git", Detail: err.Error()})
	return []string{"没有采集到最近 diff：" + err.Error()}
}

func limitRunes(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}
