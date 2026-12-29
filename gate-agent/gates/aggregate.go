package gate

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
)

var severityRank = map[string]int{"HIGH": 0, "MEDIUM": 1, "LOW": 2}

func IsOpenHigh(item map[string]any) bool {
	return contracts.String(item, "severity") == "HIGH" && contracts.String(item, "scope") == "incremental"
}

func findingKey(item map[string]any) string {
	cause := strings.ToLower(squash(contracts.String(item, "root_cause")))
	return contracts.String(item, "file") + "\x00" + cause
}

func sourceSet(items map[string]any) map[string]bool {
	result := map[string]bool{}
	for _, item := range contracts.StringSlice(items["sources"]) {
		result[item] = true
	}
	return result
}

func sameSources(left, right map[string]any) bool {
	a, b := sourceSet(left), sourceSet(right)
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

func MergeFindings(results []map[string]any) []map[string]any {
	merged := map[string]map[string]any{}
	for _, result := range results {
		for _, original := range contracts.Objects(result["findings"]) {
			item := map[string]any{}
			for key, value := range original {
				item[key] = value
			}
			item["sources"] = contracts.StringSlice(original["sources"])
			baseKey := findingKey(item) + "\x00" + contracts.String(item, "scope")
			key := baseKey
			if kept, exists := merged[key]; exists && sameSources(kept, item) && contracts.IntValue(kept["line"]) != contracts.IntValue(item["line"]) {
				key = baseKey + "\x00" + strconv.Itoa(contracts.IntValue(item["line"]))
				if _, duplicate := merged[key]; duplicate {
					continue
				}
				merged[key] = item
				continue
			}
			kept, exists := merged[key]
			if !exists {
				merged[key] = item
				continue
			}
			union := map[string]bool{}
			for source := range sourceSet(kept) {
				union[source] = true
			}
			for source := range sourceSet(item) {
				union[source] = true
			}
			sources := make([]string, 0, len(union))
			for source := range union {
				sources = append(sources, source)
			}
			sort.Strings(sources)
			kept["sources"] = sources
			evidence := contracts.String(kept, "evidence")
			incoming := contracts.String(item, "evidence")
			if !strings.Contains(evidence, incoming) {
				kept["evidence"] = evidence + "；" + incoming
			}
			if severityRank[contracts.String(item, "severity")] < severityRank[contracts.String(kept, "severity")] {
				kept["severity"] = item["severity"]
			}
			if previous := contracts.String(item, "prev_id"); previous != "" {
				kept["prev_id"] = previous
			}
		}
	}
	result := make([]map[string]any, 0, len(merged))
	for _, item := range merged {
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		leftSeverity := severityRank[contracts.String(result[i], "severity")]
		rightSeverity := severityRank[contracts.String(result[j], "severity")]
		if leftSeverity != rightSeverity {
			return leftSeverity < rightSeverity
		}
		leftFile, rightFile := contracts.String(result[i], "file"), contracts.String(result[j], "file")
		if leftFile != rightFile {
			return leftFile < rightFile
		}
		leftLine, rightLine := contracts.IntValue(result[i]["line"]), contracts.IntValue(result[j]["line"])
		if leftLine != rightLine {
			return leftLine < rightLine
		}
		leftCause, rightCause := contracts.String(result[i], "root_cause"), contracts.String(result[j], "root_cause")
		if leftCause != rightCause {
			return leftCause < rightCause
		}
		return contracts.String(result[i], "id") < contracts.String(result[j], "id")
	})
	return result
}

func OverallStatus(results []map[string]any, required map[string]bool, findings []map[string]any) string {
	statuses := []string{}
	for _, result := range results {
		if required[contracts.String(result, "gate_id")] {
			statuses = append(statuses, contracts.String(result, "status"))
		}
	}
	for _, item := range findings {
		if IsOpenHigh(item) {
			statuses = append(statuses, "BLOCKED")
			break
		}
	}
	return contracts.Worst(statuses)
}

func CompareRuns(previousRunID string, previous, findings, results []map[string]any) map[string]any {
	done := map[string]bool{}
	for _, result := range results {
		status := contracts.String(result, "status")
		if status == "PASS" || status == "BLOCKED" || status == "SKIPPED" {
			done[contracts.String(result, "gate_id")] = true
		}
	}
	current := []map[string]any{}
	for _, item := range findings {
		if IsOpenHigh(item) {
			current = append(current, item)
		}
	}
	closed, remaining, newHigh := []string{}, []string{}, []string{}
	matched := map[string]bool{}
	for _, old := range previous {
		hits := []string{}
		for _, item := range current {
			if contracts.String(item, "prev_id") == contracts.String(old, "id") || findingKey(item) == findingKey(old) {
				hits = append(hits, contracts.String(item, "id"))
			}
		}
		for _, hit := range hits {
			matched[hit] = true
		}
		verified := true
		for source := range sourceSet(old) {
			if !done[source] {
				verified = false
			}
		}
		if verified && len(hits) == 0 {
			closed = append(closed, contracts.String(old, "id"))
		} else {
			remaining = append(remaining, contracts.String(old, "id"))
		}
	}
	for _, item := range current {
		id := contracts.String(item, "id")
		if !matched[id] {
			newHigh = append(newHigh, id)
		}
	}
	return map[string]any{
		"prev_run_id": previousRunID, "closed_high": closed,
		"remaining_high": remaining, "new_high": newHigh,
	}
}

func bullets(items []string) []string {
	if len(items) == 0 {
		return []string{"- 无"}
	}
	result := make([]string, len(items))
	for index, item := range items {
		result[index] = "- " + item
	}
	return result
}

func Card(result map[string]any, rerun string) string {
	var body strings.Builder
	findings := contracts.Objects(result["findings"])
	high := []map[string]any{}
	focus := []string{}
	for _, item := range findings {
		if IsOpenHigh(item) {
			high = append(high, item)
		} else {
			focus = append(focus, fmt.Sprintf("[%s/%s] `%s:%d` %s",
				contracts.String(item, "severity"), contracts.String(item, "scope"),
				contracts.String(item, "file"), contracts.IntValue(item["line"]), contracts.String(item, "summary")))
		}
	}
	focus = append(focus, contracts.StringSlice(result["warnings"])...)
	fmt.Fprintf(&body, "# 门禁结果：%s\n\n- run_id：`%s`\n- 模式：%s\n- 原因：%s\n\n",
		contracts.String(result, "status"), contracts.String(result, "run_id"),
		contracts.String(result, "mode"), contracts.String(result, "reason"))
	body.WriteString("## 必须处理的 HIGH\n\n")
	if len(high) == 0 {
		body.WriteString("- 无\n")
	}
	for _, item := range high {
		fmt.Fprintf(&body, "### %s `%s:%d`\n\n%s\n\n修改前：\n\n```\n%s\n```\n\n修改后：\n\n```\n%s\n```\n\n",
			contracts.String(item, "id"), contracts.String(item, "file"), contracts.IntValue(item["line"]),
			contracts.String(item, "summary"), contracts.String(item, "before"), contracts.String(item, "after"))
		fmt.Fprintf(&body, "- 证据：%s\n- 建议：%s\n- 验证：%s\n\n",
			contracts.String(item, "evidence"), contracts.String(item, "suggestion"), contracts.String(item, "verify"))
	}
	body.WriteString("\n## 关注项\n\n")
	body.WriteString(strings.Join(bullets(focus), "\n") + "\n")
	body.WriteString("\n## Gate\n\n")
	gateLines := []string{}
	for _, item := range contracts.Objects(result["gates"]) {
		line := contracts.String(item, "id") + "：" + contracts.String(item, "status")
		if reason := contracts.String(item, "reason"); reason != "" {
			line += "（" + reason + "）"
		}
		gateLines = append(gateLines, line)
	}
	body.WriteString(strings.Join(bullets(gateLines), "\n") + "\n")
	if checks := contracts.Objects(result["checks"]); len(checks) > 0 {
		body.WriteString("\n## 准出检查\n\n")
		items := []string{}
		for _, item := range checks {
			items = append(items, fmt.Sprintf("%s %s：%s（%s）",
				contracts.String(item, "id"), contracts.String(item, "name"),
				contracts.String(item, "status"), contracts.String(item, "detail")))
		}
		body.WriteString(strings.Join(bullets(items), "\n") + "\n")
	}
	if _, present := result["harness_calls"]; present {
		body.WriteString("\n## Harness Skill\n\n")
		calls := contracts.Objects(result["harness_calls"])
		if len(calls) == 0 {
			body.WriteString("- 已调用：无\n")
		} else {
			items := []string{}
			for _, call := range calls {
				items = append(items, contracts.String(call, "name")+"（"+
					contracts.String(call, "version")+"）")
			}
			body.WriteString(strings.Join(bullets(items), "\n") + "\n")
		}
	}
	if advisor, _ := result["advisor"].(map[string]any); contracts.String(advisor, "status") != "" {
		body.WriteString("\n## Advisor\n\n")
		fmt.Fprintf(&body, "- 状态：%s\n- 触发：%s\n- 耗时：%sms\n- 作用：%s\n",
			contracts.String(advisor, "status"),
			strings.Join(contracts.StringSlice(advisor["triggers"]), "、"),
			fmt.Sprint(contracts.IntValue(advisor["duration_ms"])),
			contracts.String(advisor, "influence"))
	}
	if scope, ok := result["scope"].(map[string]any); ok {
		body.WriteString("\n## 基线\n\n")
		fmt.Fprintf(&body, "- 基线：%s，落后 %s 个提交\n",
			contracts.String(scope, "baseline_ref"), fmt.Sprint(scope["behind"]))
		for _, pair := range [][2]string{{"已提交", "committed"}, {"未提交", "uncommitted"}} {
			stat, _ := scope[pair[1]].(map[string]any)
			fmt.Fprintf(&body, "- %s：%s 个文件，+%s -%s\n", pair[0],
				fmt.Sprint(stat["files"]), fmt.Sprint(stat["added"]), fmt.Sprint(stat["deleted"]))
		}
	}
	if diff, ok := result["compare"].(map[string]any); ok {
		body.WriteString("\n## 与上次比较\n\n")
		fmt.Fprintf(&body, "- 上次：`%s`\n", contracts.String(diff, "prev_run_id"))
		for _, pair := range [][2]string{{"已关闭", "closed_high"}, {"仍存在", "remaining_high"}, {"新增", "new_high"}} {
			items := contracts.StringSlice(diff[pair[1]])
			text := "无"
			if len(items) > 0 {
				text = strings.Join(items, "、")
			}
			fmt.Fprintf(&body, "- %s：%s\n", pair[0], text)
		}
	}
	fmt.Fprintf(&body, "\n## 复跑\n\n`%s`\n", rerun)
	return body.String()
}
