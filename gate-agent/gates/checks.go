package gate

import (
	"fmt"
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

func lintFindings(repo, output string, ranges any, command, log string) []map[string]any {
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
				repo, "lint", name, line, "lint："+message, log, scope, severity, command,
			))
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
	done := agentruntime.RunCommandIsolated(command, repo, timeout)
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

func RunCheck(repo string, record *agentruntime.Run, gateID, command string, timeout float64, ranges any, skipReason, partialReason, unavailable string) (map[string]any, error) {
	result := map[string]any{
		"gate_id": gateID, "status": "PASS", "reason": nil, "command": nil,
		"exit_code": nil, "findings": []any{}, "evidence_refs": []string{},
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
		result["reason"] = "注册表缺少 commands." + commandKey[gateID]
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
