package knowledge

import (
	"fmt"
	"sort"
	"strings"

	"tayamaagent.local/platform/contracts"
)

type preparedChange struct {
	Change
	old     string
	existed bool
}

func prepareChanges(root string, inputs []Change, allowAgents bool) ([]Change, string, []Conflict, error) {
	if len(inputs) == 0 {
		return []Change{}, "", []Conflict{}, nil
	}
	seen := map[string]bool{}
	prepared := make([]preparedChange, 0, len(inputs))
	conflicts := []Conflict{}
	for _, input := range inputs {
		clean, err := normalizeKnowledgePath(input.Path, allowAgents)
		if err != nil {
			return nil, "", nil, err
		}
		if seen[clean] {
			return nil, "", nil, contracts.Errorf("同一候选 patch 重复修改：%s", clean)
		}
		seen[clean] = true
		old, existed, err := readKnowledgeFile(root, clean)
		if err != nil {
			return nil, "", nil, err
		}
		if input.BeforeSHA256 != "" && (!existed || digestText(old) != input.BeforeSHA256) {
			conflicts = append(conflicts, Conflict{
				Code: "stale_target", Path: clean,
				Message: "知识文件在候选生成后已经变化",
			})
			continue
		}
		content := normalizeNewlines(input.Content)
		if strings.TrimSpace(content) == "" {
			conflicts = append(conflicts, Conflict{
				Code: "empty_content", Path: clean, Message: "候选内容为空",
			})
			continue
		}
		if len(content) > maxKnowledgeFileBytes {
			return nil, "", nil, contracts.Errorf("候选知识文件过大：%s", clean)
		}
		if contracts.ContainsCredential(content) {
			conflicts = append(conflicts, Conflict{
				Code: "credential_detected", Path: clean,
				Message: "候选知识包含疑似凭据，拒绝生成写回",
			})
			continue
		}
		if existed && old == content {
			continue
		}
		item := preparedChange{
			Change: Change{
				Path: clean, Content: content,
				AfterSHA256: digestText(content),
			},
			old: old, existed: existed,
		}
		if existed {
			item.BeforeSHA256 = digestText(old)
		}
		prepared = append(prepared, item)
	}
	sort.Slice(prepared, func(i, j int) bool { return prepared[i].Path < prepared[j].Path })
	changes := make([]Change, 0, len(prepared))
	var patch strings.Builder
	for _, item := range prepared {
		changes = append(changes, item.Change)
		patch.WriteString(renderPatch(item))
	}
	return changes, patch.String(), conflicts, nil
}

func renderPatch(item preparedChange) string {
	oldText := item.old
	oldCount := len(textLines(oldText))
	newLines := textLines(item.Content)
	patch := strings.Builder{}
	fmt.Fprintf(&patch, "diff --git a/%s b/%s\n", item.Path, item.Path)
	if !item.existed {
		patch.WriteString("new file mode 100644\n--- /dev/null\n")
	} else {
		patch.WriteString("--- a/" + item.Path + "\n")
	}
	patch.WriteString("+++ b/" + item.Path + "\n")
	oldStart := 1
	if oldCount == 0 {
		oldStart = 0
	}
	fmt.Fprintf(&patch, "@@ -%d,%d +1,%d @@\n", oldStart, oldCount, len(newLines))
	for _, line := range textLines(oldText) {
		patch.WriteString("-" + line + "\n")
	}
	for _, line := range newLines {
		patch.WriteString("+" + line + "\n")
	}
	return patch.String()
}

func textLines(text string) []string {
	text = strings.TrimSuffix(normalizeNewlines(text), "\n")
	if text == "" {
		return []string{}
	}
	return strings.Split(text, "\n")
}
