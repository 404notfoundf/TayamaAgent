package evaluation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func trustedRunnerTestEnvelope(grader bool) map[string]any {
	firstField := "conclusion"
	var firstValue any = map[string]any{"status": "PASS"}
	if grader {
		firstField = "criteria"
		firstValue = []any{map[string]any{"id": "c1", "score": 1, "reason": "ok"}}
	}
	return map[string]any{
		"protocol": TrustedRunnerProtocol,
		"status":   "success",
		"payload": map[string]any{
			firstField: firstValue, "evidence_refs": []any{"evidence/a"},
		},
		"telemetry": map[string]any{
			"adapter":     "test-generic-runner",
			"session_id":  "runner-session",
			"request_id":  "runner-request",
			"duration_ms": 321,
			"turns":       1,
			"model": map[string]any{
				"provider": "codex", "name": "deepseek-current",
				"version": "test-runner-1", "parameters": map[string]any{},
			},
			"usage": map[string]any{
				"input_tokens": 120, "output_tokens": 20,
				"cache_read_tokens": 30, "cache_write_tokens": 0,
				"reasoning_tokens": 0, "total_tokens": 170,
			},
			"tool_calls": []any{
				map[string]any{"name": "read_file", "type": "read", "id": "call-read"},
			},
			"cost": map[string]any{
				"amount": 0, "currency": "USD", "known": false,
			},
		},
	}
}

func codexAdapterTestStream(grader bool) []byte {
	payload := adapterTestResponse()
	if grader {
		payload = adapterTestGraderResponse()
	}
	events := []string{
		`{"type":"tayama_runner","protocol":"codex-cli-jsonl","model":{"provider":"codex","name":"deepseek-current","version":"codex-cli_0.180.0","parameters":{}}}`,
		`{"type":"thread.started","thread_id":"codex-session"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"command_execution","id":"call-read"}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":` +
			mustJSONQuote(string(payload)) + `}}`,
		`{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":40,"cache_write_input_tokens":10,"output_tokens":20,"reasoning_output_tokens":5,"total_tokens":120}}`,
	}
	return []byte(strings.Join(events, "\n") + "\n")
}

func TestTrustedRunnerProtocolCompletesAgentAndGraderPaths(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   string
		grader bool
	}{
		{name: "agent", mode: "trusted-runner-protocol"},
		{name: "grader", mode: "trusted-grader-runner-protocol", grader: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := adapterTestRequest(t, test.mode)
			request.RequireTrustedTelemetry = true
			if test.grader {
				grader := RunGraderAdapter(request)
				if grader.Outcome != AdapterOutcomePass {
					t.Fatalf("通用评分器 Runner 被拒绝：%+v", grader)
				}
				assertGenericRunnerResponse(t, grader.Response.Model, grader.Response.Cost)
				artifact := "grader"
				verified, err := readVerifiedRunnerTelemetryAt(
					request.EvidenceDir, "grader", AdapterResponse{
						Model: grader.Response.Model, Cost: grader.Response.Cost,
					},
				)
				if err != nil || verified.Legacy ||
					verified.ArtifactName() != RunnerTelemetryArtifact ||
					verified.Source != TrustedRunnerTelemetrySource {
					t.Fatalf("通用评分器遥测证据无效：%+v %v", verified, err)
				}
				if _, err := os.Stat(filepath.Join(
					request.EvidenceDir, artifact, "cursor-telemetry.json",
				)); !os.IsNotExist(err) {
					t.Fatalf("通用评分器不应生成 Cursor 专属遥测：%v", err)
				}
				return
			}
			execution := RunAgentAdapter(request)
			if execution.Outcome != AdapterOutcomePass {
				t.Fatalf("通用 Agent Runner 被拒绝：%+v", execution)
			}
			assertGenericRunnerResponse(t, execution.Response.Model, execution.Response.Cost)
			verified, err := ReadVerifiedRunnerTelemetry(
				request.EvidenceDir, execution.Response,
			)
			if err != nil || verified.Legacy ||
				verified.ArtifactName() != RunnerTelemetryArtifact ||
				verified.Source != TrustedRunnerTelemetrySource {
				t.Fatalf("通用 Agent 遥测证据无效：%+v %v", verified, err)
			}
		})
	}
}

func assertGenericRunnerResponse(
	t *testing.T, model AdapterModel, cost AdapterCost,
) {
	t.Helper()
	if model.Provider != "codex" || model.Name != "deepseek-current" ||
		model.Version != "test-runner-1" ||
		contracts.String(model.Parameters, "telemetry_source") != TrustedRunnerTelemetrySource ||
		cost.Source != TrustedRunnerTelemetrySource || cost.CostKnown() ||
		cost.Amount != 0 || cost.Currency != "USD" || cost.Usage == nil ||
		cost.Usage.InputTokens != 120 || cost.Usage.OutputTokens != 20 ||
		cost.Usage.CacheReadTokens != 30 || cost.Usage.TotalTokens != 170 ||
		cost.Usage.SessionID != "runner-session" ||
		cost.Usage.RequestID != "runner-request" ||
		cost.Usage.ToolCalls != 1 ||
		!reflectStringsEqual(cost.Usage.ToolNames, []string{"read_file"}) {
		t.Fatalf("通用 Runner 响应未采用标准化遥测：model=%+v cost=%+v", model, cost)
	}
}

func reflectStringsEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func TestCodexStreamCompletesAgentAndGraderPaths(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   string
		grader bool
	}{
		{name: "agent", mode: "trusted-codex-stream"},
		{name: "grader", mode: "trusted-codex-grader-stream", grader: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := adapterTestRequest(t, test.mode)
			request.RequireTrustedTelemetry = true
			var response AdapterResponse
			if test.grader {
				execution := RunGraderAdapter(request)
				if execution.Outcome != AdapterOutcomePass {
					t.Fatalf("Codex 评分器 Runner 被拒绝：%+v", execution)
				}
				response = AdapterResponse{
					Model: execution.Response.Model, Cost: execution.Response.Cost,
				}
			} else {
				execution := RunAgentAdapter(request)
				if execution.Outcome != AdapterOutcomePass {
					t.Fatalf("Codex Agent Runner 被拒绝：%+v", execution)
				}
				response = execution.Response
			}
			if response.Model.Provider != "codex" ||
				response.Model.Name != "deepseek-current" ||
				response.Model.Version != "codex-cli_0.180.0" ||
				response.Cost.Source != TrustedRunnerTelemetrySource ||
				response.Cost.CostKnown() || response.Cost.Usage == nil ||
				response.Cost.Usage.InputTokens != 50 ||
				response.Cost.Usage.CacheReadTokens != 40 ||
				response.Cost.Usage.CacheWriteTokens != 10 ||
				response.Cost.Usage.OutputTokens != 20 ||
				response.Cost.Usage.ReasoningTokens != 5 ||
				response.Cost.Usage.TotalTokens != 120 ||
				response.Cost.Usage.SessionID != "codex-session" ||
				response.Cost.Usage.ToolCalls != 1 ||
				!reflectStringsEqual(response.Cost.Usage.ToolNames, []string{"exec_command"}) {
				t.Fatalf("Codex 遥测没有覆盖模型自报字段：%+v", response)
			}
			artifact := "adapter"
			if test.grader {
				artifact = "grader"
			}
			verified, err := readVerifiedRunnerTelemetryAt(
				request.EvidenceDir, artifact, response,
			)
			if err != nil || verified.Legacy ||
				verified.Source != TrustedRunnerTelemetrySource {
				t.Fatalf("Codex Runner 证据无效：%+v %v", verified, err)
			}
			if !bytes.Contains(verified.Body, []byte(`"adapter": "codex-cli-jsonl"`)) {
				t.Fatalf("Codex Runner 证据缺少适配器格式：%s", verified.Body)
			}
		})
	}
}

func TestTrustedRunnerProtocolRejectsInvalidTelemetryAndShape(t *testing.T) {
	base, err := json.Marshal(trustedRunnerTestEnvelope(false))
	if err != nil {
		t.Fatal(err)
	}
	clone := func(t *testing.T) (map[string]any, []byte) {
		t.Helper()
		decoder := json.NewDecoder(bytes.NewReader(base))
		decoder.UseNumber()
		var object map[string]any
		if err := decoder.Decode(&object); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		return object, body
	}
	tests := []struct {
		name    string
		mutate  func(t *testing.T, object map[string]any) []byte
		problem string
	}{
		{
			name: "wrong protocol",
			mutate: func(t *testing.T, object map[string]any) []byte {
				object["protocol"] = "tayama-runner/v2"
				return mustRunnerJSON(t, object)
			},
			problem: "协议版本",
		},
		{
			name: "unknown root field",
			mutate: func(t *testing.T, object map[string]any) []byte {
				object["extra"] = true
				return mustRunnerJSON(t, object)
			},
			problem: "未知字段",
		},
		{
			name: "non-string adapter identity",
			mutate: func(t *testing.T, object map[string]any) []byte {
				object["telemetry"].(map[string]any)["adapter"] = json.Number("7")
				return mustRunnerJSON(t, object)
			},
			problem: "adapter",
		},
		{
			name: "fractional token",
			mutate: func(t *testing.T, object map[string]any) []byte {
				usage := contractsObjectForTest(t, object["telemetry"])["usage"].(map[string]any)
				usage["input_tokens"] = json.Number("10.5")
				return mustRunnerJSON(t, object)
			},
			problem: "input_tokens",
		},
		{
			name: "negative token",
			mutate: func(t *testing.T, object map[string]any) []byte {
				usage := contractsObjectForTest(t, object["telemetry"])["usage"].(map[string]any)
				usage["output_tokens"] = json.Number("-1")
				return mustRunnerJSON(t, object)
			},
			problem: "output_tokens",
		},
		{
			name: "known zero cost",
			mutate: func(t *testing.T, object map[string]any) []byte {
				cost := contractsObjectForTest(t, object["telemetry"])["cost"].(map[string]any)
				cost["known"] = true
				return mustRunnerJSON(t, object)
			},
			problem: "大于 0",
		},
		{
			name: "non-USD currency",
			mutate: func(t *testing.T, object map[string]any) []byte {
				cost := contractsObjectForTest(t, object["telemetry"])["cost"].(map[string]any)
				cost["currency"] = "EUR"
				return mustRunnerJSON(t, object)
			},
			problem: "USD",
		},
		{
			name: "unknown nonzero cost",
			mutate: func(t *testing.T, object map[string]any) []byte {
				cost := contractsObjectForTest(t, object["telemetry"])["cost"].(map[string]any)
				cost["amount"] = 0.25
				return mustRunnerJSON(t, object)
			},
			problem: "amount=0",
		},
		{
			name: "reserved model parameter",
			mutate: func(t *testing.T, object map[string]any) []byte {
				model := contractsObjectForTest(t, object["telemetry"])["model"].(map[string]any)
				model["parameters"].(map[string]any)["telemetry_source"] = "forged"
				return mustRunnerJSON(t, object)
			},
			problem: "保留字段",
		},
		{
			name: "missing session",
			mutate: func(t *testing.T, object map[string]any) []byte {
				delete(object["telemetry"].(map[string]any), "session_id")
				return mustRunnerJSON(t, object)
			},
			problem: "字段不完整",
		},
		{
			name: "duplicate protocol",
			mutate: func(t *testing.T, object map[string]any) []byte {
				_ = object
				return bytes.Replace(
					base,
					[]byte(`"protocol":"tayama-runner/v1"`),
					[]byte(`"protocol":"tayama-runner/v1","protocol":"tayama-runner/v1"`),
					1,
				)
			},
			problem: "重复",
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			object, _ := clone(t)
			body := testCase.mutate(t, object)
			if _, problem := decodeTrustedRunnerEnvelope(body); !strings.Contains(problem, testCase.problem) {
				t.Fatalf("非法协议未被拒绝：problem=%q body=%s", problem, body)
			}
		})
	}
}

func TestReadVerifiedRunnerTelemetryPrefersAndBindsNeutralArtifact(t *testing.T) {
	request := adapterTestRequest(t, "trusted-runner-protocol")
	request.RequireTrustedTelemetry = true
	execution := RunAgentAdapter(request)
	if execution.Outcome != AdapterOutcomePass {
		t.Fatalf("通用 Runner 未完成：%+v", execution)
	}
	legacyPath := filepath.Join(
		request.EvidenceDir, "adapter", "cursor-telemetry.json",
	)
	if err := os.WriteFile(legacyPath, []byte(`{"tampered":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if verified, err := ReadVerifiedRunnerTelemetry(
		request.EvidenceDir, execution.Response,
	); err != nil || verified.Legacy ||
		verified.ArtifactName() != RunnerTelemetryArtifact {
		t.Fatalf("存在通用遥测时不应回退旧 Cursor 文件：%+v %v", verified, err)
	}

	neutralPath := filepath.Join(
		request.EvidenceDir, "adapter", RunnerTelemetryArtifact,
	)
	body, err := os.ReadFile(neutralPath)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte(`"total_tokens": 170`), []byte(`"total_tokens": 171`), 1)
	if err := os.WriteFile(neutralPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRunnerTelemetry(
		request.EvidenceDir, execution.Response,
	); err == nil || !strings.Contains(err.Error(), "Token 用量") {
		t.Fatalf("篡改通用 Runner 遥测没有被拒绝：%v", err)
	}
}

func TestReadVerifiedRunnerTelemetryRejectsDuplicateJSONKeys(t *testing.T) {
	request := adapterTestRequest(t, "trusted-runner-protocol")
	request.RequireTrustedTelemetry = true
	execution := RunAgentAdapter(request)
	if execution.Outcome != AdapterOutcomePass {
		t.Fatalf("通用 Runner 未完成：%+v", execution)
	}
	path := filepath.Join(
		request.EvidenceDir, "adapter", RunnerTelemetryArtifact,
	)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(
		body,
		[]byte(`"status": "success"`),
		[]byte(`"status": "success", "status": "success"`),
		1,
	)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRunnerTelemetry(
		request.EvidenceDir, execution.Response,
	); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("重复 JSON 字段的 Runner 遥测未被拒绝：%v", err)
	}
}

func contractsObjectForTest(t *testing.T, raw any) map[string]any {
	t.Helper()
	object, ok := contracts.Object(raw)
	if !ok {
		t.Fatalf("测试对象类型无效：%T", raw)
	}
	return object
}

func mustRunnerJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}
