package knowledge

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const maxSessionBytes = 8 * 1024 * 1024

func Distill(root, sessionPath string, proposal *Proposal) (Result, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return Result{}, err
	}
	result := baseResult(ActionDistill)
	sessionTarget := strings.TrimSpace(sessionPath)
	if sessionTarget == "" {
		return result, contracts.Errorf("缺少会话文件")
	}
	if !filepath.IsAbs(sessionTarget) {
		sessionTarget = filepath.Join(root, filepath.FromSlash(sessionTarget))
	}
	sessionTarget, err = filepath.Abs(sessionTarget)
	if err != nil {
		return result, contracts.Errorf("无法定位会话文件：%v", err)
	}
	info, err := os.Stat(sessionTarget)
	if err != nil || !info.Mode().IsRegular() {
		return result, contracts.Errorf("会话文件不存在或不是普通文件：%s", sessionPath)
	}
	if info.Size() > maxSessionBytes {
		return result, contracts.Errorf("会话文件过大：%s", sessionPath)
	}
	sessionBody, err := os.ReadFile(sessionTarget)
	if err != nil {
		return result, contracts.Errorf("无法读取会话文件：%v", err)
	}
	sessionText := normalizeNewlines(string(sessionBody))
	sessionEvidence := "session:" + digestText(sessionText)
	result.Evidence = []string{sessionEvidence}
	if proposal == nil {
		result.Status = "NEEDS_HUMAN"
		result.Decision = DecisionNeedsHuman
		result.HumanAction = "distill_session"
		result.Warnings = []string{"没有候选结论；需要外部会话提炼步骤提供结论、证据和候选修改"}
		return result, nil
	}
	if proposal.Action != "" && proposal.Action != ActionDistill {
		return result, contracts.Errorf("对话回写候选的 action 必须是 distill")
	}
	lineCount := len(textLines(sessionText))
	blocking := []Conflict{}
	duplicates := []Conflict{}
	seenStatements := map[string]string{}
	topics := map[string]string{}
	validConclusions := 0
	for index, conclusion := range proposal.Conclusions {
		topic := strings.TrimSpace(conclusion.Topic)
		statement := strings.TrimSpace(conclusion.Statement)
		label := fmt.Sprintf("conclusion[%d]", index+1)
		if topic == "" || statement == "" {
			blocking = append(blocking, Conflict{
				Code: "invalid_conclusion", Message: label + " 缺少 topic 或 statement",
			})
			continue
		}
		if contracts.ContainsCredential(statement) {
			blocking = append(blocking, Conflict{
				Code: "credential_detected", Message: label + " 包含疑似凭据",
			})
			continue
		}
		normalized := normalizeStatement(statement)
		if previous, ok := seenStatements[normalized]; ok {
			duplicates = append(duplicates, Conflict{
				Code: "duplicate_candidate", Path: previous,
				Message: "候选重复同一结论：" + statement,
			})
		}
		seenStatements[normalized] = topic
		if previous, ok := topics[strings.ToLower(topic)]; ok && previous != normalized {
			blocking = append(blocking, Conflict{
				Code: "topic_conflict", Path: topic, Message: "同一 topic 包含冲突结论",
			})
		}
		topics[strings.ToLower(topic)] = normalized
		if len(conclusion.Evidence) == 0 {
			blocking = append(blocking, Conflict{
				Code: "missing_evidence", Path: topic, Message: label + " 没有证据",
			})
			continue
		}
		evidenceValid := true
		for _, evidence := range conclusion.Evidence {
			if err := validateEvidence(root, lineCount, evidence); err != nil {
				blocking = append(blocking, Conflict{
					Code: "invalid_evidence", Path: evidence, Message: err.Error(),
				})
				evidenceValid = false
			} else {
				result.Evidence = append(result.Evidence, evidence)
			}
		}
		duplicate := duplicateInKnowledge(root, statement)
		if duplicate {
			duplicates = append(duplicates, Conflict{
				Code: "duplicate_existing", Path: topic,
				Message: "现有知识库已经包含相同结论：" + statement,
			})
		} else if evidenceValid {
			validConclusions++
		}
	}
	inputs := []Change{}
	for _, change := range proposal.Changes {
		clean, pathErr := normalizeKnowledgePath(change.Path, false)
		if pathErr != nil {
			return result, pathErr
		}
		if strings.ToLower(filepath.Ext(clean)) != ".md" {
			blocking = append(blocking, Conflict{
				Code: "invalid_target", Path: clean, Message: "对话回写只允许修改 knowledge/ 下的 Markdown",
			})
			continue
		}
		inputs = append(inputs, change)
	}
	if len(inputs) > 0 && validConclusions == 0 {
		blocking = append(blocking, Conflict{
			Code: "missing_conclusions", Message: "存在候选文件修改，但没有通过证据校验的新结论",
		})
	}
	changes, patch, changeConflicts, err := prepareChanges(root, inputs, false)
	if err != nil {
		return result, err
	}
	result.Evidence = sortedUnique(result.Evidence)
	result.Changes = changes
	result.ProposedPatch = patch
	result.Conflicts = append(result.Conflicts, blocking...)
	result.Conflicts = append(result.Conflicts, duplicates...)
	result.Conflicts = append(result.Conflicts, changeConflicts...)
	if len(changes) == 0 && len(blocking) == 0 && len(changeConflicts) == 0 {
		result.Status = "PASS"
		result.Decision = DecisionNoChange
		if len(duplicates) > 0 {
			result.Warnings = []string{"候选结论已经存在，未生成重复写回"}
		} else {
			result.Warnings = []string{"没有可回写的可靠结论"}
		}
		return result, nil
	}
	if len(blocking) > 0 || len(changeConflicts) > 0 ||
		(len(changes) > 0 && len(duplicates) > 0) {
		result.Status = "NEEDS_HUMAN"
		result.Decision = DecisionNeedsHuman
		result.HumanAction = "verify_distilled_evidence"
		return result, nil
	}
	result.Status = "NEEDS_HUMAN"
	result.Decision = DecisionUpdate
	result.HumanAction = "review_knowledge_patch"
	return result, nil
}

func validateEvidence(root string, sessionLines int, raw string) error {
	evidence := strings.TrimSpace(raw)
	if evidence == "" {
		return contracts.Errorf("证据不能为空")
	}
	if evidence == "session" {
		return nil
	}
	if strings.HasPrefix(evidence, "session#L") {
		line, err := strconv.Atoi(strings.TrimPrefix(evidence, "session#L"))
		if err != nil || line < 1 || line > sessionLines {
			return contracts.Errorf("会话行号无效：%s", evidence)
		}
		return nil
	}
	parts := strings.SplitN(evidence, "#L", 2)
	relative, err := normalizeRelativePath(parts[0])
	if err != nil {
		return contracts.Errorf("证据路径无效：%s", evidence)
	}
	target, err := safeTarget(root, relative)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return contracts.Errorf("证据文件不存在：%s", evidence)
	}
	if len(parts) != 2 {
		return nil
	}
	line, err := strconv.Atoi(parts[1])
	if err != nil || line < 1 {
		return contracts.Errorf("证据行号无效：%s", evidence)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return contracts.Errorf("无法读取证据 %s：%v", evidence, err)
	}
	if line > len(textLines(string(data))) {
		return contracts.Errorf("证据行号超出文件：%s", evidence)
	}
	return nil
}

func duplicateInKnowledge(root, statement string) bool {
	needle := normalizeStatement(statement)
	if needle == "" {
		return false
	}
	found := false
	base := filepath.Join(root, "knowledge")
	filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipAll
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() || strings.ToLower(filepath.Ext(entry.Name())) != ".md" {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr == nil && strings.Contains(normalizeStatement(string(data)), needle) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func normalizeStatement(text string) string {
	text = strings.ToLower(strings.Join(strings.Fields(text), " "))
	return strings.Trim(text, " .。;；")
}
