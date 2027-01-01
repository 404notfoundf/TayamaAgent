package harness

import (
	"bytes"
	"crypto/sha256"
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
	PlatformHarnessRecordPath = "evidence/harness/platform.json"
	maxPlatformHarnessBytes   = 4 << 20
)

// PlatformHarnessLedger is written by the host after isolated Harness Skill
// executions. Primary model output can cite it, but cannot create it.
type PlatformHarnessLedger struct {
	SchemaVersion int                              `json:"schema_version"`
	Calls         []PlatformHarnessExecutionRecord `json:"calls"`
}

// PlatformHarnessExecutionRecord binds one primary Harness execution to its
// response, model telemetry, and produced artifact.
type PlatformHarnessExecutionRecord struct {
	PlatformGenerated bool           `json:"platform_generated"`
	Role              string         `json:"role"`
	Name              string         `json:"name"`
	Version           string         `json:"version"`
	Outcome           string         `json:"outcome"`
	DurationMS        int64          `json:"duration_ms"`
	Adapter           string         `json:"adapter,omitempty"`
	ErrorText         string         `json:"error,omitempty"`
	Model             map[string]any `json:"model,omitempty"`
	Cost              map[string]any `json:"cost,omitempty"`
	ResponseRef       string         `json:"response_ref,omitempty"`
	ResponseSHA256    string         `json:"response_sha256,omitempty"`
	Artifact          string         `json:"artifact,omitempty"`
	ArtifactSHA256    string         `json:"artifact_sha256,omitempty"`
}

func (record PlatformHarnessExecutionRecord) Call() map[string]any {
	call := map[string]any{
		"role": "primary", "platform_generated": true,
		"name": record.Name, "version": record.Version,
		"outcome": record.Outcome, "duration_ms": record.DurationMS,
	}
	if record.Artifact != "" {
		call["artifact"] = record.Artifact
		call["artifact_sha256"] = record.ArtifactSHA256
	}
	if record.ErrorText != "" {
		call["error"] = record.ErrorText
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

// SavePlatformHarness persists the host-owned ledger before Harness validation.
func SavePlatformHarness(
	run agentruntime.RunRecord,
	ledger *PlatformHarnessLedger,
) error {
	if ledger == nil {
		return contracts.Errorf("平台 Harness 账本为空")
	}
	if ledger.SchemaVersion == 0 {
		ledger.SchemaVersion = 1
	}
	normalized := make([]PlatformHarnessExecutionRecord, len(ledger.Calls))
	for index, item := range ledger.Calls {
		item.PlatformGenerated = true
		if item.Role == "" {
			item.Role = "primary"
		}
		item.ErrorText = contracts.RedactText(item.ErrorText)
		item.Artifact = contracts.RedactText(item.Artifact)
		item.Model = redactJSONObject(item.Model)
		item.Cost = redactJSONObject(item.Cost)
		if item.Artifact != "" {
			digest := sha256.Sum256([]byte(item.Artifact))
			item.ArtifactSHA256 = hex.EncodeToString(digest[:])
		} else {
			item.ArtifactSHA256 = ""
		}
		normalized[index] = item
	}
	ledger.Calls = normalized
	if err := validatePlatformHarnessLedger(*ledger); err != nil {
		return err
	}
	return run.WriteJSONFile(PlatformHarnessRecordPath, ledger)
}

func readPlatformHarness(
	run agentruntime.RunRecord,
) (PlatformHarnessLedger, bool, error) {
	path := filepath.Join(run.EvidencePath(), "harness", "platform.json")
	data, truncated, err := contracts.ReadRegularFile(path, maxPlatformHarnessBytes)
	if os.IsNotExist(err) {
		return PlatformHarnessLedger{}, false, nil
	}
	if err != nil {
		return PlatformHarnessLedger{}, false, contracts.Errorf("无法读取平台 Harness 执行记录：%v", err)
	}
	if truncated {
		return PlatformHarnessLedger{}, false, contracts.Errorf("平台 Harness 执行记录超过大小上限")
	}
	var ledger PlatformHarnessLedger
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ledger); err != nil {
		return PlatformHarnessLedger{}, false, contracts.Errorf("平台 Harness 执行记录 JSON 无效：%v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return PlatformHarnessLedger{}, false, contracts.Errorf("平台 Harness 执行记录必须是单个 JSON 对象")
	}
	if err := validatePlatformHarnessLedger(ledger); err != nil {
		return PlatformHarnessLedger{}, false, err
	}
	for _, record := range ledger.Calls {
		if record.Artifact != "" {
			digest := sha256.Sum256([]byte(record.Artifact))
			if hex.EncodeToString(digest[:]) != record.ArtifactSHA256 {
				return PlatformHarnessLedger{}, false, contracts.Errorf(
					"平台 Harness 产物摘要不匹配：%s", record.Name,
				)
			}
		}
		if record.ResponseRef != "" {
			if !run.HasEvidence(record.ResponseRef) {
				return PlatformHarnessLedger{}, false, contracts.Errorf(
					"平台 Harness 响应证据不存在：%s", record.ResponseRef,
				)
			}
			if !validSHA256(record.ResponseSHA256) {
				return PlatformHarnessLedger{}, false, contracts.Errorf(
					"平台 Harness 响应摘要无效：%s", record.Name,
				)
			}
			path := filepath.Join(
				filepath.Dir(run.EvidencePath()), filepath.FromSlash(record.ResponseRef),
			)
			digest, err := contracts.FileSHA256(path)
			if err != nil || digest != record.ResponseSHA256 {
				return PlatformHarnessLedger{}, false, contracts.Errorf(
					"平台 Harness 响应摘要不匹配：%s", record.Name,
				)
			}
		}
	}
	return ledger, true, nil
}

func validatePlatformHarnessLedger(ledger PlatformHarnessLedger) error {
	if ledger.SchemaVersion != 1 {
		return contracts.Errorf("平台 Harness 账本 schema_version 无效")
	}
	if len(ledger.Calls) == 0 {
		return contracts.Errorf("平台 Harness 账本没有调用记录")
	}
	seen := map[string]bool{}
	for _, record := range ledger.Calls {
		if !record.PlatformGenerated || record.Role != "primary" {
			return contracts.Errorf("平台 Harness 执行记录缺少平台身份")
		}
		if !validHarnessName(record.Name) {
			return contracts.Errorf("平台 Harness 执行记录 Skill 名称无效")
		}
		if seen[record.Name] {
			return contracts.Errorf("平台 Harness 账本包含重复 Skill：%s", record.Name)
		}
		seen[record.Name] = true
		if record.Version != "" && !versionPattern.MatchString(record.Version) {
			return contracts.Errorf("平台 Harness 执行记录版本无效：%s", record.Name)
		}
		if record.DurationMS < 0 {
			return contracts.Errorf("平台 Harness 执行记录 duration_ms 无效：%s", record.Name)
		}
		if record.Outcome != "ok" && record.Outcome != "timeout" && record.Outcome != "failed" {
			return contracts.Errorf("平台 Harness 执行记录 outcome 无效：%s", record.Name)
		}
		if record.Outcome == "ok" {
			if !versionPattern.MatchString(record.Version) ||
				strings.TrimSpace(record.Artifact) == "" ||
				!validSHA256(record.ArtifactSHA256) ||
				record.ResponseRef == "" || !validSHA256(record.ResponseSHA256) ||
				len(record.Model) == 0 || len(record.Cost) == 0 {
				return contracts.Errorf("平台 Harness 成功记录缺少版本、产物、响应、模型或成本：%s", record.Name)
			}
		} else if strings.TrimSpace(record.ErrorText) == "" {
			return contracts.Errorf("平台 Harness 失败记录缺少 error：%s", record.Name)
		}
		if len([]byte(record.Artifact)) > MaxArtifactBytes {
			return contracts.Errorf("平台 Harness 产物超过 %d 字节：%s", MaxArtifactBytes, record.Name)
		}
	}
	return nil
}

func validHarnessName(name string) bool {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return false
	}
	for _, character := range name {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '-' || character == '_' || character == '.' {
			continue
		}
		return false
	}
	return true
}

func redactJSONObject(value map[string]any) map[string]any {
	if len(value) == 0 {
		return value
	}
	body, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var generic any
	if err := json.Unmarshal(body, &generic); err != nil {
		return value
	}
	result, _ := contracts.RedactObject(generic).(map[string]any)
	return result
}
