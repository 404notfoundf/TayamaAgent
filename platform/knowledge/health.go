package knowledge

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"tayamaagent.local/platform/contracts"
)

var (
	markdownLinkPattern = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	markdownHeading     = regexp.MustCompile(`(?m)^#{1,6}\s+(.+?)\s*$`)
)

func Health(root string) (Result, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return Result{}, err
	}
	result := baseResult(ActionHealth)
	result.Evidence = []string{"knowledge/README.md", "knowledge/map.yml"}
	for _, name := range []string{"AGENTS.md", "knowledge/README.md", "knowledge/map.yml", "knowledge/docs/architecture.md"} {
		target, pathErr := safeTarget(root, name)
		if pathErr != nil {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "unsafe_path", Path: name, Message: pathErr.Error(),
			})
			continue
		}
		info, statErr := os.Stat(target)
		if statErr != nil || !info.Mode().IsRegular() {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "missing_required", Path: name, Message: "缺少知识库必需文件",
			})
		}
	}
	document, mapErr := LoadMap(root)
	if mapErr != nil {
		result.Conflicts = append(result.Conflicts, Conflict{
			Code: "invalid_map", Path: "knowledge/map.yml", Message: mapErr.Error(),
		})
	} else {
		for _, rule := range document.Rules {
			for _, doc := range rule.Docs {
				clean, pathErr := normalizeKnowledgePath(doc, false)
				if pathErr != nil {
					result.Conflicts = append(result.Conflicts, Conflict{
						Code: "invalid_map_target", Path: doc, Message: pathErr.Error(),
					})
					continue
				}
				if _, exists, readErr := readKnowledgeFile(root, clean); readErr != nil {
					result.Conflicts = append(result.Conflicts, Conflict{
						Code: "invalid_map_target", Path: clean, Message: readErr.Error(),
					})
				} else if !exists {
					result.Conflicts = append(result.Conflicts, Conflict{
						Code: "missing_map_target", Path: clean, Message: "映射目标文档不存在",
					})
				}
			}
		}
	}
	contentHashes := map[string]string{}
	filepath.WalkDir(filepath.Join(root, "knowledge"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "walk_failed", Path: filepath.ToSlash(path), Message: walkErr.Error(),
			})
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		name := filepath.ToSlash(relative)
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "unsafe_file", Path: name, Message: "知识目录只能包含普通文件或目录",
			})
			return nil
		}
		extension := strings.ToLower(filepath.Ext(name))
		if extension != ".md" && extension != ".yml" && extension != ".yaml" {
			return nil
		}
		text, exists, readErr := readKnowledgeFile(root, name)
		if readErr != nil || !exists {
			if readErr == nil {
				readErr = contracts.Errorf("知识文件不存在")
			}
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "read_failed", Path: name, Message: readErr.Error(),
			})
			return nil
		}
		if contracts.ContainsCredential(text) {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "credential_detected", Path: name, Message: "知识文件包含疑似凭据",
			})
		}
		if extension != ".md" {
			return nil
		}
		checkFrontMatter(name, text, &result)
		checkHeadings(name, text, &result)
		checkLinks(root, name, text, &result)
		normalized := normalizeStatement(stripFrontMatter(text))
		if normalized != "" {
			digest := digestText(normalized)
			if previous, exists := contentHashes[digest]; exists {
				result.Conflicts = append(result.Conflicts, Conflict{
					Code: "duplicate_document", Path: name,
					Message: "与 " + previous + " 内容重复",
				})
			} else {
				contentHashes[digest] = name
			}
		}
		return nil
	})
	result.Conflicts = dedupeConflicts(result.Conflicts)
	if len(result.Conflicts) == 0 {
		result.Status = "PASS"
		result.Decision = DecisionNoChange
		return result, nil
	}
	result.Status = "NEEDS_HUMAN"
	result.Decision = DecisionNeedsHuman
	result.HumanAction = "fix_knowledge_health"
	affected := map[string]bool{}
	for _, conflict := range result.Conflicts {
		if strings.HasPrefix(conflict.Path, "knowledge/") || conflict.Path == "AGENTS.md" {
			affected[conflict.Path] = true
		}
	}
	result.AffectedDocs = sortedKeys(affected)
	return result, nil
}

func checkFrontMatter(name, text string, result *Result) {
	if !strings.HasPrefix(text, "---\n") {
		return
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 {
		result.Conflicts = append(result.Conflicts, Conflict{
			Code: "invalid_front_matter", Path: name, Message: "front matter 没有结束标记",
		})
		return
	}
	var metadata map[string]any
	if err := yaml.Unmarshal([]byte(text[4:4+end]), &metadata); err != nil {
		result.Conflicts = append(result.Conflicts, Conflict{
			Code: "invalid_front_matter", Path: name, Message: err.Error(),
		})
		return
	}
	status, _ := metadata["status"].(string)
	if status == "draft" {
		result.Conflicts = append(result.Conflicts, Conflict{
			Code: "draft_knowledge", Path: name, Message: "知识页仍是 draft，等待负责人确认",
		})
	} else if status != "" && status != "verified" {
		result.Conflicts = append(result.Conflicts, Conflict{
			Code: "invalid_status", Path: name, Message: "知识页 status 只能是 draft 或 verified",
		})
	}
}

func checkHeadings(name, text string, result *Result) {
	seen := map[string]bool{}
	for _, match := range markdownHeading.FindAllStringSubmatch(stripFrontMatter(text), -1) {
		title := normalizeStatement(match[1])
		if title != "" && seen[title] {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "duplicate_heading", Path: name, Message: "重复标题：" + match[1],
			})
		}
		seen[title] = true
	}
}

func checkLinks(root, name, text string, result *Result) {
	for _, match := range markdownLinkPattern.FindAllStringSubmatch(text, -1) {
		raw := strings.Trim(match[1], "<>")
		lower := strings.ToLower(raw)
		if raw == "" || strings.HasPrefix(raw, "#") ||
			strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "mailto:") {
			continue
		}
		if index := strings.IndexAny(raw, "?#"); index >= 0 {
			raw = raw[:index]
		}
		if decoded, err := url.PathUnescape(raw); err == nil {
			raw = decoded
		}
		raw = strings.TrimPrefix(strings.ReplaceAll(raw, `\`, "/"), "/")
		targetRelative := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(name), filepath.FromSlash(raw))))
		if targetRelative == ".." || strings.HasPrefix(targetRelative, "../") {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "broken_link", Path: name, Message: "链接越出业务仓：" + match[1],
			})
			continue
		}
		target, err := safeTarget(root, targetRelative)
		if err != nil {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "broken_link", Path: name, Message: match[1] + "：" + err.Error(),
			})
			continue
		}
		if _, err := os.Stat(target); err != nil {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "broken_link", Path: name, Message: "链接目标不存在：" + match[1],
			})
		}
	}
}

func stripFrontMatter(text string) string {
	if !strings.HasPrefix(text, "---\n") {
		return text
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 {
		return text
	}
	return text[4+end+5:]
}

func dedupeConflicts(values []Conflict) []Conflict {
	seen := map[string]bool{}
	result := []Conflict{}
	for _, item := range values {
		key := item.Code + "\x00" + item.Path + "\x00" + item.Message
		if !seen[key] {
			seen[key] = true
			result = append(result, item)
		}
	}
	return result
}
