package gate

import (
	"bytes"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

var (
	docExtensions = map[string]bool{".md": true, ".markdown": true, ".rst": true, ".adoc": true}
	testPath      = regexp.MustCompile(`(^|/)(tests?|__tests__)/|(^|/)test_[^/]+$|_test\.[^/.]+$|\.(test|spec)\.[^/.]+$|Test\.java$`)
	hunkHeader    = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
)

const untrackedPrefixBytes = 8000

func numstat(text string) map[string]any {
	files, added, deleted := 0, 0, 0
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		files++
		if value, err := strconv.Atoi(parts[0]); err == nil {
			added += value
		}
		if value, err := strconv.Atoi(parts[1]); err == nil {
			deleted += value
		}
	}
	return map[string]any{"files": files, "added": added, "deleted": deleted}
}

func untrackedPatch(repo, name string, limit int) (string, int, error) {
	if limit <= 0 {
		return "", 0, contracts.Errorf("未跟踪文件 diff 已超过 %d 字节上限", agentruntime.MaxGitOutputBytes)
	}
	data, truncated, err := contracts.ReadRegularFileWithin(repo, name, untrackedPrefixBytes)
	if err != nil {
		return "", 0, contracts.Errorf("无法读取未跟踪文件 %s：%v", name, err)
	}
	head := "diff --git a/" + name + " b/" + name + "\nnew file mode 100644\n"
	if bytes.IndexByte(data, 0) >= 0 {
		body := head + "Binary files /dev/null and b/" + name + " differ\n"
		if len(body) > limit {
			return "", 0, contracts.Errorf("未跟踪文件 diff 超过 %d 字节上限：%s", agentruntime.MaxGitOutputBytes, name)
		}
		return body, 0, nil
	}
	if truncated {
		data, truncated, err = contracts.ReadRegularFileWithin(repo, name, int64(limit))
		if err != nil {
			return "", 0, contracts.Errorf("无法读取未跟踪文件 %s：%v", name, err)
		}
		if truncated {
			return "", 0, contracts.Errorf("未跟踪文件 diff 超过 %d 字节上限：%s", agentruntime.MaxGitOutputBytes, name)
		}
	}
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := []string{}
	if text != "" {
		lines = strings.Split(text, "\n")
		if strings.HasSuffix(text, "\n") {
			lines = lines[:len(lines)-1]
		}
	}
	if len(lines) == 0 {
		if len(head) > limit {
			return "", 0, contracts.Errorf("未跟踪文件 diff 超过 %d 字节上限：%s", agentruntime.MaxGitOutputBytes, name)
		}
		return head, 0, nil
	}
	var body strings.Builder
	body.WriteString(head)
	body.WriteString("--- /dev/null\n+++ b/" + name + "\n@@ -0,0 +1," + strconv.Itoa(len(lines)) + " @@\n")
	if body.Len() > limit {
		return "", 0, contracts.Errorf("未跟踪文件 diff 超过 %d 字节上限：%s", agentruntime.MaxGitOutputBytes, name)
	}
	for _, line := range lines {
		if body.Len()+len(line)+2 > limit {
			return "", 0, contracts.Errorf("未跟踪文件 diff 超过 %d 字节上限：%s", agentruntime.MaxGitOutputBytes, name)
		}
		body.WriteString("+" + line + "\n")
	}
	return body.String(), len(lines), nil
}

func ParseChangedLines(patch string) map[string][][2]int {
	ranges := map[string][][2]int{}
	current := ""
	body := 0
	for _, line := range strings.Split(patch, "\n") {
		if body > 0 && len(line) > 0 && (line[0] == '+' || line[0] == '-') {
			body--
			continue
		}
		if strings.HasPrefix(line, "diff --git ") {
			current = ""
			continue
		}
		if strings.HasPrefix(line, "+++ ") {
			name := strings.TrimRight(line[4:], "\t")
			if name == "/dev/null" {
				current = ""
			} else {
				current = strings.Trim(name, "\"")
				current = strings.TrimPrefix(current, "b/")
			}
			continue
		}
		match := hunkHeader.FindStringSubmatch(line)
		if len(match) == 0 {
			continue
		}
		removed := 1
		if match[1] != "" {
			removed, _ = strconv.Atoi(match[1])
		}
		start, _ := strconv.Atoi(match[2])
		count := 1
		if match[3] != "" {
			count, _ = strconv.Atoi(match[3])
		}
		body = removed + count
		if current != "" {
			var span [2]int
			if count > 0 {
				span = [2]int{start, start + count - 1}
			} else {
				low := start
				if low < 1 {
					low = 1
				}
				span = [2]int{low, start + 1}
			}
			ranges[current] = append(ranges[current], span)
		}
	}
	return ranges
}

func rangesValue(typed map[string][][2]int) map[string]any {
	result := map[string]any{}
	for name, items := range typed {
		values := make([]any, len(items))
		for index, item := range items {
			values[index] = []int{item[0], item[1]}
		}
		result[name] = values
	}
	return result
}

func inRanges(value any, name string, line int) bool {
	raw := map[string][][2]int{}
	switch ranges := value.(type) {
	case map[string][][2]int:
		raw = ranges
	case map[string]any:
		for file, items := range ranges {
			list, ok := items.([]any)
			if !ok {
				continue
			}
			for _, spanRaw := range list {
				span, ok := spanRaw.([]any)
				if !ok || len(span) != 2 {
					if typed, ok := spanRaw.([]int); ok && len(typed) == 2 {
						raw[file] = append(raw[file], [2]int{typed[0], typed[1]})
					}
					continue
				}
				low, okLow := contracts.Int(span[0])
				high, okHigh := contracts.Int(span[1])
				if okLow && okHigh {
					raw[file] = append(raw[file], [2]int{low, high})
				}
			}
		}
	}
	for _, span := range raw[name] {
		if span[0] <= line && line <= span[1] {
			return true
		}
	}
	return false
}

func Classify(files []string) string {
	isDoc := func(name string) bool {
		parsed := path.Clean(name)
		extension := strings.ToLower(path.Ext(parsed))
		first := strings.Split(parsed, "/")[0]
		return docExtensions[extension] || (extension == ".txt" && first == "docs")
	}
	allDocs := true
	allTests := true
	for _, name := range files {
		doc := isDoc(name)
		test := testPath.MatchString(name)
		if !doc {
			allDocs = false
		}
		if !(doc || test) {
			allTests = false
		}
	}
	if allDocs {
		return "docs"
	}
	if allTests {
		return "tests"
	}
	return "code"
}

func MergeBase(repo, explicit string) (string, string, string, error) {
	baseline, err := agentruntime.ResolveBaseline(repo, explicit)
	if err != nil {
		return "", "", "", err
	}
	ref, err := agentruntime.BaselineRef(repo, baseline, explicit != "")
	if err != nil {
		return "", "", "", err
	}
	output, err := agentruntime.MustGit(repo, "merge-base", ref, "HEAD")
	if err != nil {
		return "", "", "", contracts.Errorf("无法计算与 %s 的 merge-base", ref)
	}
	return baseline, ref, strings.TrimSpace(output), nil
}

type workspaceSnapshot struct {
	fingerprint string
	head        string
	modes       string
}

func readWorkspaceSnapshot(repo, base string) (workspaceSnapshot, error) {
	fingerprint, err := agentruntime.Fingerprint(repo, base)
	if err != nil {
		return workspaceSnapshot{}, err
	}
	head, err := agentruntime.MustGit(repo, "rev-parse", "HEAD")
	if err != nil {
		return workspaceSnapshot{}, err
	}
	files, err := agentruntime.ChangedFiles(repo, base)
	if err != nil {
		return workspaceSnapshot{}, err
	}
	var modes strings.Builder
	for _, name := range files {
		source, err := safeReplayPath(repo, name)
		if err != nil {
			return workspaceSnapshot{}, err
		}
		info, err := os.Lstat(source)
		if os.IsNotExist(err) {
			modes.WriteString("deleted\x00")
			modes.WriteString(name)
			modes.WriteByte(0)
			continue
		}
		if err != nil {
			return workspaceSnapshot{}, err
		}
		modes.WriteString(strconv.FormatUint(uint64(info.Mode()), 10))
		modes.WriteByte(0)
		modes.WriteString(name)
		modes.WriteByte(0)
	}
	return workspaceSnapshot{
		fingerprint: fingerprint,
		head:        strings.TrimSpace(head),
		modes:       modes.String(),
	}, nil
}

func captureStableWorkspace(repo, base string, capture func(workspaceSnapshot) error) (workspaceSnapshot, error) {
	// shortcut: an edit that fully restores the same identity can alias the capture;
	// upgrade to a filesystem snapshot if hostile concurrent editors are in scope.
	before, err := readWorkspaceSnapshot(repo, base)
	if err != nil {
		return workspaceSnapshot{}, err
	}
	if err := capture(before); err != nil {
		return workspaceSnapshot{}, err
	}
	after, err := readWorkspaceSnapshot(repo, base)
	if err != nil {
		return workspaceSnapshot{}, err
	}
	if before != after {
		return workspaceSnapshot{}, contracts.Errorf("工作区在快照采集期间发生变化，请停止编辑后重新运行")
	}
	return before, nil
}

func RunScope(repo string, record *agentruntime.Run, explicit, branchPolicy string) (map[string]any, error) {
	baseline, ref, base, err := MergeBase(repo, explicit)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	_, err = captureStableWorkspace(repo, base, func(snapshot workspaceSnapshot) error {
		var scopeErr error
		result, scopeErr = runScopeFromBase(
			repo, record, baseline, ref, base,
			snapshot.fingerprint, snapshot.head, branchPolicy,
		)
		return scopeErr
	})
	return result, err
}

func runScopeFromBase(
	repo string,
	record *agentruntime.Run,
	baseline, ref, base, fingerprint, head, branchPolicy string,
) (map[string]any, error) {
	behindText, err := agentruntime.MustGit(repo, "rev-list", "--count", "HEAD.."+ref)
	if err != nil {
		return nil, err
	}
	behind, _ := strconv.Atoi(strings.TrimSpace(behindText))
	files, err := agentruntime.ChangedFiles(repo, base)
	if err != nil {
		return nil, err
	}
	newFiles, err := agentruntime.Untracked(repo)
	if err != nil {
		return nil, err
	}
	patch, err := agentruntime.Diff(repo, base)
	if err != nil {
		return nil, err
	}
	zeroPatch, err := agentruntime.Diff(repo, "-U0", base)
	if err != nil {
		return nil, err
	}
	ranges := ParseChangedLines(zeroPatch)
	uncommittedText, err := agentruntime.Diff(repo, "--numstat", "HEAD")
	if err != nil {
		return nil, err
	}
	uncommitted := numstat(uncommittedText)
	var untracked strings.Builder
	remaining := agentruntime.MaxGitOutputBytes - len(patch)
	for _, name := range newFiles {
		text, count, untrackedErr := untrackedPatch(repo, name, remaining)
		if untrackedErr != nil {
			return nil, untrackedErr
		}
		untracked.WriteString(text)
		remaining -= len(text)
		uncommitted["files"] = uncommitted["files"].(int) + 1
		uncommitted["added"] = uncommitted["added"].(int) + count
		if count > 0 {
			ranges[name] = [][2]int{{1, count}}
		}
	}
	patch += untracked.String()
	if contracts.ContainsCredential(patch) {
		return nil, contracts.Errorf("增量 diff 包含疑似凭据，拒绝保存")
	}
	if err := record.WriteFiles([]agentruntime.RunFile{{
		Path: "evidence/diff.patch", Data: []byte(patch), Mode: 0o644,
	}}); err != nil {
		return nil, contracts.Errorf("无法写入 diff：%v", err)
	}
	committedText, err := agentruntime.Diff(repo, "--numstat", base, "HEAD")
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"gate_id": "scope", "status": "PASS", "reason": nil,
		"baseline": baseline, "baseline_ref": ref, "merge_base": base,
		"head": head, "behind": behind, "files": files, "kind": nil,
		"committed": numstat(committedText), "uncommitted": uncommitted,
		"changed_lines": rangesValue(ranges), "fingerprint": fingerprint,
		"findings": []any{}, "warnings": []string{},
	}
	if len(files) == 0 {
		result["status"] = "SKIPPED"
		result["reason"] = "相对基线没有增量"
	} else {
		result["kind"] = Classify(files)
	}
	if behind > 0 {
		result["warnings"] = []string{"当前分支落后 " + ref + " " + strconv.Itoa(behind) + " 个提交"}
	}
	applyBranchPolicy(result, branchPolicy)
	if err := record.WriteJSONFile("evidence/gates/scope.json", result); err != nil {
		return nil, err
	}
	return result, nil
}

func applyBranchPolicy(area map[string]any, policy string) {
	area["branch_policy"] = policy
	behind := contracts.IntValue(area["behind"])
	if behind <= 0 || policy == "prompt" {
		return
	}
	ref := contracts.String(area, "baseline_ref")
	area["status"] = "BLOCKED"
	area["human_action"] = "sync_branch"
	if policy == "sync" {
		area["status"] = "NEEDS_HUMAN"
		area["reason"] = "当前分支落后 " + ref + " " + strconv.Itoa(behind) +
			" 个提交；请显式执行 tayama-gate sync-branch --strategy merge|rebase"
		return
	}
	area["reason"] = "当前分支落后 " + ref + " " + strconv.Itoa(behind) +
		" 个提交，branch_policy=block 要求同步后重新准入"
}
