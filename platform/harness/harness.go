package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const MaxArtifactBytes = 64 * 1024

var versionPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type Policy struct {
	Agent    string
	InputRef string
	Allowed  []string
	Required []string
	Sections map[string][]string
	Advisor  AdvisorPolicy
}

func Describe(required, optional []string) map[string]any {
	if required == nil {
		required = []string{}
	}
	if optional == nil {
		optional = []string{}
	}
	return map[string]any{"required": append([]string(nil), required...), "optional": append([]string(nil), optional...)}
}

func installedSkillVersion(runPath, name string) (string, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", contracts.Errorf("Harness Skill 名称无效：%s", name)
	}
	candidates := []string{}
	addRoot := func(root string) {
		if root == "" {
			return
		}
		candidates = append(candidates, filepath.Join(root, "skills", name, "SKILL.md"))
	}
	if cursorHome := strings.TrimSpace(os.Getenv("CURSOR_HOME")); cursorHome != "" {
		addRoot(cursorHome)
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		addRoot(filepath.Join(home, ".cursor"))
		addRoot(filepath.Join(home, ".codex"))
		candidates = append(candidates,
			filepath.Join(home, ".agents", "skills", name, "SKILL.md"),
			filepath.Join(home, ".agents", "skills", "harness-core", "skills", name, "SKILL.md"),
		)
	}
	repoRoot := filepath.Dir(filepath.Dir(runPath))
	candidates = append(candidates,
		filepath.Join(repoRoot, ".cursor", "skills", name, "SKILL.md"),
		filepath.Join(repoRoot, ".agents", "skills", name, "SKILL.md"),
		filepath.Join(repoRoot, ".agents", "skills", "harness-core", "skills", name, "SKILL.md"),
	)
	for _, path := range candidates {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		digest, err := contracts.FileSHA256(path)
		if err != nil {
			return "", contracts.Errorf("无法计算 Harness Skill %s 摘要：%v", name, err)
		}
		return "sha256:" + digest, nil
	}
	return "", contracts.Errorf("找不到可校验的 Harness Skill %s/SKILL.md", name)
}

// Record validates the complete submission before saving any artifact or trace.
func Record(run agentruntime.RunRecord, policy Policy, submitted map[string]any) ([]map[string]any, []string, error) {
	raw, present := submitted["harness_calls"]
	items, problems := callItems(raw, present)
	if !present && len(policy.Required) == 0 {
		problems = nil
	}
	allowed := stringSet(policy.Allowed)
	required := stringSet(policy.Required)
	seen := map[string]bool{}
	valid := map[string]bool{}
	type pendingCall struct {
		name      string
		version   string
		artifact  string
		index     int
		advisor   advisorCallMetadata
		isAdvisor bool
	}
	pending := []pendingCall{}

	for index, item := range items {
		label := fmt.Sprintf("harness_calls 第 %d 项", index+1)
		object, ok := item.(map[string]any)
		if !ok {
			problems = append(problems, label+"必须是对象")
			continue
		}
		name := strings.TrimSpace(contracts.String(object, "name"))
		version := strings.TrimSpace(contracts.String(object, "version"))
		role := strings.TrimSpace(contracts.String(object, "role"))
		if role == "" {
			role = "primary"
		}
		isAdvisor := role == "advisor"
		validItem := true
		eligible := false
		if role != "primary" && !isAdvisor {
			problems = append(problems, label+" role 只能是 primary 或 advisor")
			validItem = false
		}
		if name == "" {
			problems = append(problems, label+"缺少 name")
			validItem = false
		} else if isAdvisor {
			if !stringSet(policy.Advisor.Allowed)[name] {
				problems = append(problems, fmt.Sprintf("%s 不允许调用 Advisor Skill %s", policy.Agent, name))
				validItem = false
			} else if len(policy.Advisor.Triggers) == 0 {
				problems = append(problems, fmt.Sprintf("%s 未命中 Advisor 触发条件，不能调用 %s", policy.Agent, name))
				validItem = false
			} else {
				eligible = true
			}
		} else if !allowed[name] {
			problems = append(problems, fmt.Sprintf("%s 不允许调用 Harness Skill %s", policy.Agent, name))
			validItem = false
		} else {
			seen[name] = true
			eligible = true
		}
		if !versionPattern.MatchString(version) {
			problems = append(problems, label+" version 必须是 sha256:<64 位小写十六进制>")
			validItem = false
		} else if eligible {
			expected, err := installedSkillVersion(run.RunPath(), name)
			if err != nil {
				problems = append(problems, label+" "+err.Error())
				validItem = false
			} else if version != expected {
				problems = append(problems, label+" version 与已安装 Harness SKILL.md 内容不一致："+name)
				validItem = false
			}
		}
		metadata := advisorCallMetadata{}
		if isAdvisor {
			metadata, problems = parseAdvisorCall(label, object, policy.Advisor, problems)
		}
		artifact := ""
		artifactOK := true
		if value, present := object["artifact"]; present {
			artifact, artifactOK = value.(string)
		}
		if !artifactOK {
			problems = append(problems, label+" artifact 必须是字符串")
			validItem = false
		}
		requireArtifact := !isAdvisor || metadata.outcome == "ok"
		if requireArtifact && strings.TrimSpace(artifact) == "" {
			problems = append(problems, label+"缺少 artifact")
			validItem = false
		}
		if strings.TrimSpace(artifact) != "" && len([]byte(artifact)) > MaxArtifactBytes {
			problems = append(problems, fmt.Sprintf("%s artifact 超过 %d 字节", label, MaxArtifactBytes))
			validItem = false
		}
		for _, section := range policy.Sections[name] {
			if !strings.Contains(artifact, section) {
				problems = append(problems, fmt.Sprintf("%s artifact 缺少 %s", label, section))
				validItem = false
			}
		}
		if validItem {
			if !isAdvisor {
				valid[name] = true
			}
			pending = append(pending, pendingCall{
				name: name, version: version, artifact: artifact, index: index + 1,
				advisor: metadata, isAdvisor: isAdvisor,
			})
		}
	}

	for _, name := range policy.Required {
		if !required[name] || valid[name] {
			continue
		}
		if seen[name] {
			problems = append(problems, "Harness Skill "+name+" 没有有效调用")
		} else {
			problems = append(problems, "缺少必需的 Harness Skill："+name)
		}
	}
	if len(problems) > 0 {
		return []map[string]any{}, problems, nil
	}

	records := make([]map[string]any, 0, len(pending))
	files := make([]agentruntime.RunFile, 0, len(pending)+1)
	for _, item := range pending {
		artifact := contracts.RedactText(item.artifact)
		ref, hash := "", ""
		if strings.TrimSpace(artifact) != "" {
			ref = fmt.Sprintf("evidence/harness/%s-%d.md", item.name, item.index)
			files = append(files, agentruntime.RunFile{
				Path: ref, Data: []byte(artifact), Mode: 0o644,
			})
			digest := sha256.Sum256([]byte(artifact))
			hash = hex.EncodeToString(digest[:])
		}
		record := map[string]any{
			"name": item.name, "version": item.version, "artifact": artifact,
		}
		if ref != "" {
			record["artifact_ref"] = ref
			record["artifact_sha256"] = hash
		}
		if item.isAdvisor {
			record["role"] = "advisor"
			record["trigger"] = item.advisor.trigger
			record["outcome"] = item.advisor.outcome
			record["duration_ms"] = item.advisor.durationMS
			if item.advisor.errorText != "" {
				record["error"] = contracts.RedactText(item.advisor.errorText)
			}
		}
		records = append(records, record)
	}
	callsBody, err := contracts.MarshalRedactedJSON(map[string]any{
		"agent": policy.Agent, "required": append([]string(nil), policy.Required...), "calls": records,
	})
	if err != nil {
		return nil, nil, err
	}
	files = append(files, agentruntime.RunFile{
		Path: "evidence/harness/calls.json", Data: callsBody, Mode: 0o644,
	})
	if err := run.WriteFiles(files); err != nil {
		return nil, nil, contracts.Errorf("无法保存 Harness 证据：%v", err)
	}
	for _, item := range records {
		status := contracts.String(item, "outcome")
		if status == "" {
			status = "ok"
		}
		detail := "version=" + contracts.String(item, "version") +
			"; artifact_sha256=" + contracts.String(item, "artifact_sha256")
		if contracts.String(item, "role") == "advisor" {
			detail += "; trigger=" + contracts.String(item, "trigger") +
				"; duration_ms=" + fmt.Sprint(contracts.IntValue(item["duration_ms"]))
		}
		if err := run.Trace("harness_call", status, agentruntime.TraceOptions{
			Tool:      contracts.String(item, "name"),
			InputRef:  policy.InputRef,
			OutputRef: contracts.String(item, "artifact_ref"),
			Detail:    detail,
		}); err != nil {
			return nil, nil, err
		}
	}
	return records, nil, nil
}

func callItems(raw any, present bool) ([]any, []string) {
	if !present || raw == nil {
		return nil, []string{"缺少 harness_calls 列表"}
	}
	switch value := raw.(type) {
	case []any:
		return value, nil
	case []map[string]any:
		items := make([]any, len(value))
		for index := range value {
			items[index] = value[index]
		}
		return items, nil
	default:
		return nil, []string{"harness_calls 必须是列表"}
	}
}

func stringSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		if value != "" {
			result[value] = true
		}
	}
	return result
}
