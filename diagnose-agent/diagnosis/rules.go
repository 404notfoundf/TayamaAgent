package diagnose

import (
	"regexp"
	"strconv"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

type rulePattern struct {
	Name    string
	Pattern *regexp.Regexp
	Summary string
}

var rulePatterns = []rulePattern{
	{"module-not-found", regexp.MustCompile(`(?im)No module named '?[\w.]+|Cannot find module '[^']+'`), "依赖未安装，或导入路径不对"},
	{"command-not-found", regexp.MustCompile(`(?im)找不到命令：.+|command not found|is not recognized as an internal or external command|不是内部或外部命令`), "命令不存在，或不在 PATH 中"},
	{"syntax-error", regexp.MustCompile(`(?im)\b(?:SyntaxError|IndentationError|TabError)\b.*`), "源码语法错误"},
	{"file-not-found", regexp.MustCompile(`(?im)\bFileNotFoundError\b.*|ENOENT.*|No such file or directory.*`), "文件缺失，或工作目录不对"},
	{"permission-denied", regexp.MustCompile(`(?im)\bPermissionError\b.*|EACCES.*|Permission denied.*`), "权限不足，或文件被占用"},
	{"port-in-use", regexp.MustCompile(`(?im)EADDRINUSE.*|Address already in use.*|WinError 10048.*`), "端口被占用"},
	{"connection-failed", regexp.MustCompile(`(?im)\bConnectionRefusedError\b.*|ECONNREFUSED.*|Connection refused.*|WinError 10061.*`), "依赖的服务没有启动，或地址不对"},
	{"assertion-failed", regexp.MustCompile(`(?im)\bAssertionError\b.*|^--- FAIL.*`), "断言失败：实现与预期不一致，或预期已过期"},
	{"code-error", regexp.MustCompile(`(?im)\b(?:AttributeError|TypeError|KeyError|NameError|ValueError|IndexError|ImportError|ZeroDivisionError|UnboundLocalError|RecursionError|ReferenceError)\b.*|^panic: .*`), "代码运行时错误"},
	{"encoding-error", regexp.MustCompile(`(?im)\bUnicode(?:Decode|Encode)Error\b.*`), "文件或终端编码不一致"},
}

func candidates(record *agentruntime.Run, texts []textEntry, timedOut bool, sources []sourceItem, changed []string) ([]map[string]any, error) {
	items := []map[string]any{}
	add := func(rule, summary, text, ref string) error {
		item := map[string]any{
			"id": "C" + strconv.Itoa(len(items)+1), "rule": rule, "summary": summary,
			"excerpt": limitRunes(text, 300), "evidence_ref": ref, "verdict": "pending",
		}
		items = append(items, item)
		return record.Trace("rule", "candidate", agentruntime.TraceOptions{
			Tool: rule, InputRef: ref, OutputRef: "evidence/candidates.json", Detail: contracts.String(item, "id"),
		})
	}
	if timedOut {
		if err := add("timeout", "命令超时：可能死循环、等待输入或等待外部服务", "超时", "evidence/command.log"); err != nil {
			return nil, err
		}
	}
	for _, entry := range texts {
		for _, rule := range rulePatterns {
			hits := rule.Pattern.FindAllStringIndex(entry.Text, -1)
			if len(hits) == 0 {
				continue
			}
			hit := hits[len(hits)-1]
			line := 1 + countNewlines(entry.Text[:hit[0]])
			ref := entry.Ref + "#L" + strconv.Itoa(line)
			if err := add(rule.Name, rule.Summary, entry.Text[hit[0]:hit[1]], ref); err != nil {
				return nil, err
			}
		}
	}
	changedSet := map[string]bool{}
	for _, name := range changed {
		changedSet[name] = true
	}
	for _, source := range sources {
		if !changedSet[source.File] {
			continue
		}
		text := source.File + ":" + strconv.Itoa(source.Line)
		if err := add("recently-changed", "失败位置所在文件最近有改动", text, "evidence/recent.diff"); err != nil {
			return nil, err
		}
	}
	payloadItems := make([]any, len(items))
	for index, item := range items {
		payloadItems[index] = item
	}
	if err := record.WriteJSONFile("evidence/candidates.json", map[string]any{"items": payloadItems}); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		if err := record.Trace("rule", "no_match", agentruntime.TraceOptions{
			OutputRef: "evidence/candidates.json", Detail: "没有规则命中",
		}); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func countNewlines(text string) int {
	count := 0
	for _, character := range text {
		if character == '\n' {
			count++
		}
	}
	return count
}
