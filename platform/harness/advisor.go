package harness

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const (
	PlatformAdvisorRecordPath = "evidence/advisor/result.json"
	maxPlatformAdvisorBytes   = 64 * 1024
)

// AdvisorPolicy controls the optional second-opinion Harness calls for one run.
type AdvisorPolicy struct {
	Allowed  []string
	Triggers []string
}

type advisorCallMetadata struct {
	trigger    string
	outcome    string
	durationMS int
	errorText  string
}

// AdvisorExecutionRecord is the platform-owned ledger for one independent
// Advisor invocation. The primary model can describe it, but cannot create it.
type AdvisorExecutionRecord struct {
	PlatformGenerated bool           `json:"platform_generated"`
	Role              string         `json:"role"`
	Name              string         `json:"name"`
	Version           string         `json:"version"`
	Trigger           string         `json:"trigger"`
	Outcome           string         `json:"outcome"`
	DurationMS        int64          `json:"duration_ms"`
	Adapter           string         `json:"adapter,omitempty"`
	ErrorText         string         `json:"error,omitempty"`
	Model             map[string]any `json:"model,omitempty"`
	Cost              map[string]any `json:"cost,omitempty"`
	ResponseRef       string         `json:"response_ref,omitempty"`
	ResponseSHA256    string         `json:"response_sha256,omitempty"`
}

func (record AdvisorExecutionRecord) Call(artifact string) map[string]any {
	call := map[string]any{
		"role": "advisor", "platform_generated": true,
		"name": record.Name, "version": record.Version, "trigger": record.Trigger,
		"outcome": record.Outcome, "duration_ms": record.DurationMS,
	}
	if artifact != "" {
		call["artifact"] = contracts.RedactText(artifact)
	}
	if record.ErrorText != "" {
		call["error"] = contracts.RedactText(record.ErrorText)
	}
	if record.Adapter != "" {
		call["adapter"] = record.Adapter
	}
	if len(record.Model) > 0 {
		call["model"] = record.Model
	}
	if len(record.Cost) > 0 {
		call["cost"] = record.Cost
	}
	if record.ResponseRef != "" {
		call["response_ref"] = record.ResponseRef
		call["response_sha256"] = record.ResponseSHA256
	}
	return call
}

// SavePlatformAdvisor persists the execution ledger before harness validation.
func SavePlatformAdvisor(
	run agentruntime.RunRecord,
	record AdvisorExecutionRecord,
) error {
	record.PlatformGenerated = true
	if record.Role == "" {
		record.Role = "advisor"
	}
	if record.ErrorText != "" {
		record.ErrorText = contracts.RedactText(record.ErrorText)
	}
	if err := validatePlatformAdvisorRecord(record); err != nil {
		return err
	}
	return run.WriteJSONFile(PlatformAdvisorRecordPath, record)
}

func readPlatformAdvisor(
	run agentruntime.RunRecord,
) (AdvisorExecutionRecord, bool, error) {
	path := filepath.Join(run.EvidencePath(), "advisor", "result.json")
	data, truncated, err := contracts.ReadRegularFile(path, maxPlatformAdvisorBytes)
	if os.IsNotExist(err) {
		return AdvisorExecutionRecord{}, false, nil
	}
	if err != nil {
		return AdvisorExecutionRecord{}, false, contracts.Errorf("无法读取平台 Advisor 执行记录：%v", err)
	}
	if truncated {
		return AdvisorExecutionRecord{}, false, contracts.Errorf("平台 Advisor 执行记录超过大小上限")
	}
	var record AdvisorExecutionRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return AdvisorExecutionRecord{}, false, contracts.Errorf("平台 Advisor 执行记录 JSON 无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return AdvisorExecutionRecord{}, false, contracts.Errorf("平台 Advisor 执行记录必须是单个 JSON 对象")
	}
	if err := validatePlatformAdvisorRecord(record); err != nil {
		return AdvisorExecutionRecord{}, false, err
	}
	if record.ResponseRef != "" {
		if !run.HasEvidence(record.ResponseRef) {
			return AdvisorExecutionRecord{}, false, contracts.Errorf(
				"平台 Advisor 响应证据不存在：%s", record.ResponseRef,
			)
		}
		if !validSHA256(record.ResponseSHA256) {
			return AdvisorExecutionRecord{}, false, contracts.Errorf("平台 Advisor 响应摘要无效")
		}
		path := filepath.Join(
			filepath.Dir(run.EvidencePath()), filepath.FromSlash(record.ResponseRef),
		)
		digest, err := contracts.FileSHA256(path)
		if err != nil || digest != record.ResponseSHA256 {
			return AdvisorExecutionRecord{}, false, contracts.Errorf("平台 Advisor 响应摘要不匹配")
		}
	}
	return record, true, nil
}

func validatePlatformAdvisorRecord(record AdvisorExecutionRecord) error {
	if !record.PlatformGenerated || record.Role != "advisor" {
		return contracts.Errorf("平台 Advisor 执行记录缺少平台身份")
	}
	if record.Name == "" || filepath.Base(record.Name) != record.Name {
		return contracts.Errorf("平台 Advisor 执行记录 Skill 名称无效")
	}
	if !versionPattern.MatchString(record.Version) {
		return contracts.Errorf("平台 Advisor 执行记录版本无效")
	}
	if record.Trigger == "" || record.DurationMS < 0 {
		return contracts.Errorf("平台 Advisor 执行记录缺少 trigger 或 duration_ms 无效")
	}
	if record.Outcome != "ok" && record.Outcome != "timeout" && record.Outcome != "failed" {
		return contracts.Errorf("平台 Advisor 执行记录 outcome 无效")
	}
	if record.Outcome != "ok" && strings.TrimSpace(record.ErrorText) == "" {
		return contracts.Errorf("平台 Advisor 失败记录缺少 error")
	}
	if record.Outcome == "ok" &&
		(record.ResponseRef == "" || !validSHA256(record.ResponseSHA256) ||
			len(record.Model) == 0 || len(record.Cost) == 0) {
		return contracts.Errorf("平台 Advisor 成功记录缺少响应、模型或成本")
	}
	return nil
}

func validatePlatformAdvisorCall(
	label string,
	object map[string]any,
	metadata advisorCallMetadata,
	ledger AdvisorExecutionRecord,
	present bool,
	problems []string,
) []string {
	if !present {
		return append(problems, label+" 缺少平台 Advisor 执行记录")
	}
	if !contracts.Bool(object, "platform_generated") {
		return append(problems, label+" 必须由平台执行记录生成")
	}
	if contracts.String(object, "name") != ledger.Name ||
		contracts.String(object, "version") != ledger.Version ||
		contracts.String(object, "adapter") != ledger.Adapter ||
		metadata.trigger != ledger.Trigger ||
		metadata.outcome != ledger.Outcome ||
		int64(metadata.durationMS) != ledger.DurationMS ||
		strings.TrimSpace(contracts.String(object, "error")) != ledger.ErrorText {
		return append(problems, label+" 与平台 Advisor 执行记录不一致")
	}
	for _, name := range []string{"model", "cost"} {
		if !sameAdvisorJSON(object[name], ledgerValue(ledger, name)) {
			return append(problems, label+" 的 "+name+" 与平台 Advisor 执行记录不一致")
		}
	}
	if contracts.String(object, "response_ref") != ledger.ResponseRef ||
		contracts.String(object, "response_sha256") != ledger.ResponseSHA256 {
		return append(problems, label+" 的响应证据与平台 Advisor 执行记录不一致")
	}
	return problems
}

func ledgerValue(record AdvisorExecutionRecord, name string) any {
	switch name {
	case "model":
		return record.Model
	case "cost":
		return record.Cost
	default:
		return nil
	}
}

func sameAdvisorJSON(left, right any) bool {
	leftBody, leftErr := contracts.MarshalRedactedJSON(left)
	rightBody, rightErr := contracts.MarshalRedactedJSON(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftBody, rightBody)
}

func validSHA256(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func parseAdvisorCall(
	label string,
	object map[string]any,
	policy AdvisorPolicy,
	problems []string,
) (advisorCallMetadata, []string) {
	metadata := advisorCallMetadata{
		trigger:    strings.TrimSpace(contracts.String(object, "trigger")),
		outcome:    strings.TrimSpace(contracts.String(object, "outcome")),
		errorText:  strings.TrimSpace(contracts.String(object, "error")),
		durationMS: -1,
	}
	if metadata.trigger == "" {
		problems = append(problems, label+" Advisor 调用缺少 trigger")
	} else if !stringSet(policy.Triggers)[metadata.trigger] {
		problems = append(problems, label+" Advisor trigger 未命中选择："+metadata.trigger)
	}
	if metadata.outcome != "ok" && metadata.outcome != "timeout" && metadata.outcome != "failed" {
		problems = append(problems, label+" Advisor outcome 只能是 ok、timeout 或 failed")
	}
	rawDuration, present := object["duration_ms"]
	if !present {
		problems = append(problems, label+" Advisor 调用缺少 duration_ms")
	} else if _, text := rawDuration.(string); !text {
		if duration, ok := contracts.Int(rawDuration); ok && duration >= 0 {
			metadata.durationMS = duration
		} else {
			problems = append(problems, label+" Advisor duration_ms 必须是非负整数")
		}
	} else {
		problems = append(problems, label+" Advisor duration_ms 必须是非负整数")
	}
	if metadata.outcome != "ok" && metadata.errorText == "" {
		problems = append(problems, label+" Advisor 超时或失败时必须填写 error")
	}
	return metadata, problems
}

// SummarizeAdvisor makes trigger, outcome, duration and non-authoritative effect visible.
func SummarizeAdvisor(policy AdvisorPolicy, calls []map[string]any) map[string]any {
	status := "not_triggered"
	if len(policy.Triggers) > 0 {
		status = "pending"
	}
	duration := 0
	count := 0
	errorStatus := ""
	for _, call := range calls {
		if contracts.String(call, "role") != "advisor" {
			continue
		}
		count++
		duration += contracts.IntValue(call["duration_ms"])
		switch contracts.String(call, "outcome") {
		case "ok":
			status = "completed"
		case "timeout":
			if errorStatus != "failed" {
				errorStatus = "timeout"
			}
		case "failed":
			errorStatus = "failed"
		}
	}
	if errorStatus != "" {
		status = errorStatus
	}
	allowed := append([]string{}, policy.Allowed...)
	triggers := append([]string{}, policy.Triggers...)
	if allowed == nil {
		allowed = []string{}
	}
	if triggers == nil {
		triggers = []string{}
	}
	return map[string]any{
		"status": status, "allowed": allowed, "triggers": triggers,
		"calls": count, "duration_ms": duration,
		"influence": "recorded_only_does_not_change_verdict",
	}
}
