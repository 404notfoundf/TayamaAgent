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

func SkillPath(name string) (string, error) {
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
	for _, configured := range []string{
		strings.TrimSpace(os.Getenv("TAYAMA_ADAPTER_SKILLS")),
		strings.TrimSpace(os.Getenv(contracts.SkillHomeEnv)),
	} {
		addRoot(configured)
	}
	if defaultHome, err := contracts.SkillHome(); err == nil {
		addRoot(defaultHome)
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
	for _, path := range candidates {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		return absolute, nil
	}
	return "", contracts.Errorf("找不到可校验的 Harness Skill %s/SKILL.md", name)
}

func SkillVersion(name string) (string, error) {
	path, err := SkillPath(name)
	if err != nil {
		return "", err
	}
	digest, err := contracts.FileSHA256(path)
	if err != nil {
		return "", contracts.Errorf("无法计算 Harness Skill %s 摘要：%v", name, err)
	}
	return "sha256:" + digest, nil
}

// Record validates platform-owned Harness executions and saves the resolved
// artifacts and trace only after the complete submission is valid.
func Record(run agentruntime.RunRecord, policy Policy, submitted map[string]any) ([]map[string]any, []string, error) {
	return record(run, policy, submitted, true)
}

// RecordRecorded is the compatibility path for offline fixtures and the
// externally authenticated release submission. Formal review and real
// backtest paths must call Record so model-reported calls cannot pass.
func RecordRecorded(run agentruntime.RunRecord, policy Policy, submitted map[string]any) ([]map[string]any, []string, error) {
	return record(run, policy, submitted, false)
}

func record(
	run agentruntime.RunRecord,
	policy Policy,
	submitted map[string]any,
	requirePlatform bool,
) ([]map[string]any, []string, error) {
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
		platform  *PlatformHarnessExecutionRecord
		object    map[string]any
	}
	pending := []pendingCall{}
	platformCalls := map[string]PlatformHarnessExecutionRecord{}
	platformLedgerMissing := false
	if requirePlatform {
		platformLedger, hasPlatformLedger, ledgerErr := readPlatformHarness(run)
		if ledgerErr != nil {
			problems = append(problems, ledgerErr.Error())
		} else if !hasPlatformLedger {
			platformLedgerMissing = true
		} else if hasPlatformLedger {
			for _, call := range platformLedger.Calls {
				platformCalls[call.Name] = call
			}
		}
		if hasNonEmptySelfReport(submitted["model_harness_calls"]) {
			problems = append(problems, "主模型自报 Harness 调用已拒绝，正式路径只接受平台执行记录")
		}
	}
	platformAdvisor, hasPlatformAdvisor, advisorErr := readPlatformAdvisor(run)
	if requirePlatform && advisorErr != nil {
		problems = append(problems, advisorErr.Error())
	}
	platformAdvisorUsed := false
	platformPrimaryUsed := map[string]bool{}
	primaryItemSeen := false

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
		if !isAdvisor {
			primaryItemSeen = true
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
			expected, err := SkillVersion(name)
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
			if requirePlatform {
				problems = validatePlatformAdvisorCall(
					label, object, metadata, platformAdvisor, hasPlatformAdvisor, problems,
				)
			}
			platformAdvisorUsed = true
		}
		var platformRecord *PlatformHarnessExecutionRecord
		if !isAdvisor && requirePlatform {
			ledger, exists := platformCalls[name]
			problems = validatePlatformHarnessCall(
				label, object, ledger, exists, problems,
			)
			if exists {
				copy := ledger
				platformRecord = &copy
				platformPrimaryUsed[name] = true
			}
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
				advisor: metadata, isAdvisor: isAdvisor, platform: platformRecord,
				object: object,
			})
		}
	}
	if requirePlatform && hasPlatformAdvisor && !platformAdvisorUsed {
		problems = append(problems, "平台已执行 Advisor，但 harness_calls 缺少对应调用")
	}
	if requirePlatform && platformLedgerMissing &&
		(len(policy.Required) > 0 || primaryItemSeen) {
		problems = append(problems, "缺少平台 Harness 执行账本")
	}
	if requirePlatform {
		for name := range platformCalls {
			if !platformPrimaryUsed[name] {
				problems = append(problems, "平台已执行 Harness Skill "+name+"，但 harness_calls 缺少对应调用")
			}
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
			for _, name := range []string{
				"platform_generated", "adapter", "model", "cost",
				"response_ref", "response_sha256",
			} {
				if value, present := item.object[name]; present {
					record[name] = value
				}
			}
		} else if item.platform != nil {
			for _, name := range []string{
				"role", "platform_generated", "outcome", "duration_ms", "error",
				"adapter", "model", "cost", "response_ref", "response_sha256",
			} {
				if value, present := item.object[name]; present {
					record[name] = value
				}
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
		} else if contracts.Bool(item, "platform_generated") {
			detail += "; platform_generated=true; outcome=" +
				contracts.String(item, "outcome") +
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

func validatePlatformHarnessCall(
	label string,
	object map[string]any,
	ledger PlatformHarnessExecutionRecord,
	present bool,
	problems []string,
) []string {
	if !present {
		return append(problems, label+" 缺少平台 Harness 执行记录")
	}
	if !contracts.Bool(object, "platform_generated") {
		return append(problems, label+" 必须由平台 Harness 执行记录生成")
	}
	if contracts.String(object, "name") != ledger.Name ||
		contracts.String(object, "version") != ledger.Version ||
		contracts.String(object, "adapter") != ledger.Adapter ||
		contracts.String(object, "outcome") != ledger.Outcome ||
		int64(contracts.IntValue(object["duration_ms"])) != ledger.DurationMS ||
		strings.TrimSpace(contracts.String(object, "error")) != ledger.ErrorText {
		problems = append(problems, label+" 与平台 Harness 执行记录不一致")
	}
	for _, name := range []string{"model", "cost"} {
		var expected any
		if name == "model" {
			expected = ledger.Model
		} else {
			expected = ledger.Cost
		}
		if !sameAdvisorJSON(object[name], expected) {
			problems = append(problems, label+" 的 "+name+" 与平台 Harness 执行记录不一致")
		}
	}
	if contracts.String(object, "response_ref") != ledger.ResponseRef ||
		contracts.String(object, "response_sha256") != ledger.ResponseSHA256 {
		problems = append(problems, label+" 的响应证据与平台 Harness 执行记录不一致")
	}
	if contracts.String(object, "artifact") != ledger.Artifact ||
		contracts.String(object, "artifact_sha256") != ledger.ArtifactSHA256 {
		problems = append(problems, label+" 的产物与平台 Harness 执行记录不一致")
	}
	if ledger.Outcome != "ok" {
		detail := strings.TrimSpace(ledger.ErrorText)
		if detail == "" {
			detail = ledger.Outcome
		}
		problems = append(problems, fmt.Sprintf(
			"平台 Harness Skill %s 执行未成功：%s", ledger.Name, detail,
		))
	}
	return problems
}

func hasNonEmptySelfReport(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case []any:
		return len(typed) > 0
	case []map[string]any:
		return len(typed) > 0
	default:
		return true
	}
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
