package knowledge

import (
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"tayamaagent.local/platform/contracts"
)

type Map struct {
	Version int       `yaml:"version"`
	Rules   []MapRule `yaml:"rules"`
}

type MapRule struct {
	Paths []string `yaml:"paths"`
	Docs  []string `yaml:"docs"`
}

type compiledRule struct {
	paths []*regexp.Regexp
	rule  MapRule
}

func LoadMap(root string) (Map, error) {
	raw, exists, err := readKnowledgeFile(root, "knowledge/map.yml")
	if err != nil {
		return Map{}, err
	}
	if !exists {
		return Map{}, contracts.Errorf("缺少 knowledge/map.yml：文件不存在")
	}
	data := []byte(raw)
	var document Map
	var shape any
	if err := yaml.Unmarshal(data, &shape); err != nil {
		return Map{}, contracts.Errorf("knowledge/map.yml 无效：%v", err)
	}
	if _, legacy := shape.([]any); legacy {
		var legacy []MapRule
		if err := yaml.Unmarshal(data, &legacy); err != nil {
			return Map{}, contracts.Errorf("knowledge/map.yml 无效：%v", err)
		}
		document = Map{Version: 1, Rules: legacy}
	} else if err := yaml.Unmarshal(data, &document); err != nil {
		return Map{}, contracts.Errorf("knowledge/map.yml 无效：%v", err)
	}
	if document.Version == 0 {
		document.Version = 1
	}
	if document.Version != 1 {
		return Map{}, contracts.Errorf("不支持的 knowledge/map.yml 版本：%d", document.Version)
	}
	if _, err := compileRules(document.Rules); err != nil {
		return Map{}, err
	}
	return document, nil
}

func compileRules(rules []MapRule) ([]compiledRule, error) {
	result := make([]compiledRule, 0, len(rules))
	for index, rule := range rules {
		if len(rule.Paths) == 0 || len(rule.Docs) == 0 {
			return nil, contracts.Errorf("knowledge/map.yml 第 %d 条规则缺少 paths 或 docs", index+1)
		}
		item := compiledRule{rule: rule}
		for _, pattern := range rule.Paths {
			if _, err := normalizeRelativePath(pattern); err != nil {
				return nil, contracts.Errorf("knowledge/map.yml 路径规则无效：%v", err)
			}
			matcher, err := compileGlob(pattern)
			if err != nil {
				return nil, err
			}
			item.paths = append(item.paths, matcher)
		}
		for i, doc := range rule.Docs {
			clean, err := normalizeKnowledgePath(doc, false)
			if err != nil {
				return nil, err
			}
			item.rule.Docs[i] = clean
		}
		result = append(result, item)
	}
	return result, nil
}

func compileGlob(pattern string) (*regexp.Regexp, error) {
	clean, err := normalizeRelativePath(pattern)
	if err != nil {
		return nil, err
	}
	quoted := regexp.QuoteMeta(clean)
	quoted = strings.ReplaceAll(quoted, `\*\*/`, `(?:.*/)?`)
	quoted = strings.ReplaceAll(quoted, `\*\*`, `.*`)
	quoted = strings.ReplaceAll(quoted, `\*`, `[^/]*`)
	quoted = strings.ReplaceAll(quoted, `\?`, `[^/]`)
	matcher, err := regexp.Compile("^" + quoted + "$")
	if err != nil {
		return nil, contracts.Errorf("无效的路径匹配规则 %s：%v", pattern, err)
	}
	return matcher, nil
}

func AffectedDocs(root string, changedFiles []string) ([]string, []string, error) {
	document, err := LoadMap(root)
	if err != nil {
		return nil, nil, err
	}
	rules, err := compileRules(document.Rules)
	if err != nil {
		return nil, nil, err
	}
	affected := map[string]bool{}
	unmapped := []string{}
	for _, name := range changedFiles {
		clean, err := normalizeRelativePath(name)
		if err != nil {
			return nil, nil, err
		}
		if clean == "AGENTS.md" || strings.HasPrefix(clean, "knowledge/") {
			continue
		}
		matched := false
		for _, rule := range rules {
			for _, matcher := range rule.paths {
				if matcher.MatchString(clean) {
					matched = true
					for _, doc := range rule.rule.Docs {
						affected[doc] = true
					}
				}
			}
		}
		if !matched {
			unmapped = append(unmapped, clean)
		}
	}
	docs := sortedKeys(affected)
	return docs, sortedUnique(unmapped), nil
}
