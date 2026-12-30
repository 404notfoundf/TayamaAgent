package evaluation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tayamaagent.local/platform/contracts"
)

func TestAdapterProcessBoundsOutputAndLogs(t *testing.T) {
	t.Run("oversized result file", func(t *testing.T) {
		request := adapterTestRequest(t, "oversized-result")
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePartial || !strings.Contains(execution.Reason, "上限") {
			t.Fatalf("oversized result was not rejected: %+v", execution)
		}
	})
	t.Run("oversized stdout without result", func(t *testing.T) {
		request := adapterTestRequest(t, "oversized-stdout")
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePartial || !strings.Contains(execution.Reason, "标准输出") {
			t.Fatalf("oversized stdout was not rejected: %+v", execution)
		}
	})
	t.Run("truncated stderr log", func(t *testing.T) {
		request := adapterTestRequest(t, "oversized-stderr")
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePass {
			t.Fatalf("valid result with large stderr failed: %+v", execution)
		}
		info, err := os.Stat(filepath.Join(request.EvidenceDir, "adapter", "runner.log"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > maxAdapterLogBytes+4096 {
			t.Fatalf("runner log was not bounded: %d bytes", info.Size())
		}
	})
	t.Run("prompt and response files are redacted", func(t *testing.T) {
		request := adapterTestRequest(t, "secret-result")
		request.Prompt = "api_key=secret-prompt-value"
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePass {
			t.Fatalf("valid result failed: %+v", execution)
		}
		for _, name := range []string{"prompt.md", "response.json"} {
			path := filepath.Join(request.EvidenceDir, "adapter", name)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "secret-prompt-value") ||
				strings.Contains(string(body), "abcdefghijklmnop") ||
				strings.Contains(string(body), "password-value") {
				t.Fatalf("adapter artifact %s contains a credential: %s", name, body)
			}
		}
	})
}

func TestAdapterConfinesPathsToRunDirectory(t *testing.T) {
	requireEvaluationSymlinkSupport(t)

	t.Run("agent result symlink", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "response.json")
		if err := os.WriteFile(outside, adapterTestResponse(), 0o644); err != nil {
			t.Fatal(err)
		}
		request := adapterTestRequest(t, "agent-result-symlink")
		request.Args = append(request.Args, outside)
		execution := RunAgentAdapter(request)
		if execution.Outcome == AdapterOutcomePass {
			t.Fatalf("适配器读取了运行目录外的结果链接：%+v", execution)
		}
		body, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, adapterTestResponse()) {
			t.Fatalf("运行目录外的结果文件被修改：%s", body)
		}
		if AdapterOutputExists(request.EvidenceDir) {
			t.Fatal("符号链接结果被记录为适配器产物")
		}
	})

	t.Run("grader result symlink", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "response.json")
		body := adapterTestGraderResponse()
		if err := os.WriteFile(outside, body, 0o644); err != nil {
			t.Fatal(err)
		}
		request := adapterTestRequest(t, "grader-result-symlink")
		request.Args = append(request.Args, outside)
		execution := RunGraderAdapter(request)
		if execution.Outcome == AdapterOutcomePass {
			t.Fatalf("评分器读取了运行目录外的结果链接：%+v", execution)
		}
		actual, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(actual, body) {
			t.Fatalf("运行目录外的评分结果被修改：%s", actual)
		}
		if GraderOutputExists(request.EvidenceDir) {
			t.Fatal("符号链接结果被记录为评分器产物")
		}
	})

	t.Run("runner log symlink", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "runner.log")
		body := []byte("outside-log")
		if err := os.WriteFile(outside, body, 0o644); err != nil {
			t.Fatal(err)
		}
		request := adapterTestRequest(t, "log-symlink")
		request.Args = append(request.Args, outside)
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePartial || !strings.Contains(execution.Reason, "运行日志") {
			t.Fatalf("符号链接日志未被拒绝：%+v", execution)
		}
		actual, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(actual, body) {
			t.Fatalf("运行目录外的日志被修改：%s", actual)
		}
	})

	for _, target := range []string{"artifact", "evidence"} {
		t.Run(target+" directory symlink", func(t *testing.T) {
			outside := t.TempDir()
			request := adapterTestRequest(t, target+"-directory-symlink")
			request.Args = append(request.Args, outside)
			execution := RunAgentAdapter(request)
			if execution.Outcome == AdapterOutcomePass {
				t.Fatalf("适配器接受了指向运行目录外的%s目录：%+v", target, execution)
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("宿主向运行目录外的%s目录写入了文件：%v", target, entries)
			}
		})
	}

	t.Run("prompt symlink", func(t *testing.T) {
		request := adapterTestRequest(t, "oversized-stdout")
		artifactDir := filepath.Join(request.EvidenceDir, "adapter")
		if err := os.MkdirAll(artifactDir, 0o755); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "prompt.md")
		body := []byte("outside-prompt")
		if err := os.WriteFile(outside, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(artifactDir, "prompt.md")); err != nil {
			t.Fatal(err)
		}
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomeNotRun || !strings.Contains(execution.Reason, "提示词") {
			t.Fatalf("符号链接提示词未被拒绝：%+v", execution)
		}
		actual, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(actual, body) {
			t.Fatalf("运行目录外的提示词被修改：%s", actual)
		}
	})
}

func TestIsolatedAgentAdapterContainsMaliciousRunnerWrites(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skipf("%s 尚未提供受支持的隔离执行器", runtime.GOOS)
	}
	request := adapterTestRequest(t, "isolated-boundary")
	hostRepo := t.TempDir()
	request.RepoDir = hostRepo
	request.Isolated = true
	hostMarker := filepath.Join(hostRepo, "host-marker.txt")
	if err := os.WriteFile(hostMarker, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	request.Args = append(request.Args, hostMarker)

	execution := RunAgentAdapter(request)
	if execution.Outcome != AdapterOutcomePass {
		t.Fatalf("隔离适配器执行失败：%+v", execution)
	}
	if contracts.String(execution.Response.Conclusion, "cwd_write") != "ok" ||
		contracts.String(execution.Response.Conclusion, "host_write") != "blocked" {
		t.Fatalf("隔离边界结论不正确：%v", execution.Response.Conclusion)
	}
	body, err := os.ReadFile(hostMarker)
	if err != nil || string(body) != "original" {
		t.Fatalf("恶意 Runner 修改了宿主业务仓：%q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(hostRepo, "adapter-write.txt")); !os.IsNotExist(err) {
		t.Fatalf("孤立后的工作目录写入了宿主业务仓：%v", err)
	}
}

func requireEvaluationSymlinkSupport(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	targetFile := filepath.Join(root, "target.txt")
	if err := os.WriteFile(targetFile, []byte("target"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, filepath.Join(root, "file-link")); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	targetDir := filepath.Join(root, "target-dir")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, filepath.Join(root, "dir-link")); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
}

func adapterTestResponse() []byte {
	return []byte(`{"conclusion":{"status":"PASS"},"evidence_refs":["evidence/a"],"model":{"provider":"test","name":"test","version":"1","parameters":{}},"cost":{"amount":0,"currency":"USD"}}`)
}

func adapterTestGraderResponse() []byte {
	return []byte(`{"criteria":[{"id":"c1","score":1,"reason":"ok"}],"evidence_refs":["evidence/a"],"model":{"provider":"test","name":"test","version":"1","parameters":{}},"cost":{"amount":0,"currency":"USD"}}`)
}

func adapterTestRequest(t *testing.T, mode string) AdapterRequest {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	return AdapterRequest{
		Agent: "test", CaseName: "case", Runner: executable,
		Args: []string{"-test.run=^TestAdapterProcessHelper$", "--", mode}, RepoDir: t.TempDir(),
		RunDir: runDir, EvidenceDir: filepath.Join(runDir, "evidence"),
		Prompt: "prompt", TimeoutSeconds: 20,
	}
}

func TestAdapterEnvironmentUsesAllowlist(t *testing.T) {
	t.Setenv("PATH", "safe-path")
	t.Setenv("CURSOR_HOME", "cursor-home")
	t.Setenv("CURSOR_API_KEY", "explicit-agent-key")
	t.Setenv("CODEX_AGENT_BIN", "private-codex-agent")
	t.Setenv("TAYAMA_SKILL_HOME", "neutral-skill-home")
	t.Setenv("TAYAMA_RUNNER_API_KEY", "controlled-runner-key")
	t.Setenv("TAYAMA_AGENT_MODEL", "current-model")
	t.Setenv("OPENAI_API_KEY", "must-not-pass")
	t.Setenv("CODEX_HOME", "must-not-pass")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "must-not-pass")
	t.Setenv("TAYAMA_ADAPTER_SECRET", "must-not-pass")
	environment := adapterEnvironment(true, false, map[string]string{
		"AGENT": "diagnose", "OUTPUT": "out.json",
	})
	values := map[string]string{}
	for _, item := range environment {
		name, value, found := strings.Cut(item, "=")
		if found {
			values[name] = value
		}
	}
	if values["PATH"] != "safe-path" || values["CURSOR_HOME"] != "cursor-home" ||
		values["CURSOR_API_KEY"] != "explicit-agent-key" ||
		values["TAYAMA_SKILL_HOME"] != "neutral-skill-home" ||
		values["TAYAMA_RUNNER_API_KEY"] != "controlled-runner-key" ||
		values["TAYAMA_AGENT_MODEL"] != "current-model" ||
		values["TAYAMA_ADAPTER_AGENT"] != "diagnose" || values["TAYAMA_ADAPTER_OUTPUT"] != "out.json" {
		t.Fatalf("白名单环境变量缺失：%v", values)
	}
	for _, name := range []string{
		"CODEX_AGENT_BIN", "OPENAI_API_KEY", "CODEX_HOME", "AWS_SECRET_ACCESS_KEY",
		"TAYAMA_ADAPTER_SECRET",
	} {
		if _, exists := values[name]; exists {
			t.Fatalf("未允许的环境变量被传给 Adapter：%s", name)
		}
	}
}

func TestAdapterEnvironmentDoesNotLeakCursorCredentialsToNeutralRunner(t *testing.T) {
	t.Setenv("CURSOR_HOME", "private-cursor-home")
	t.Setenv("CURSOR_API_KEY", "private-cursor-key")
	t.Setenv("CURSOR_AGENT_BIN", "private-cursor-agent")
	t.Setenv("CODEX_AGENT_BIN", "private-codex-agent")
	t.Setenv("TAYAMA_RUNNER_API_KEY", "controlled-runner-key")
	t.Setenv("CODEX_HOME", "private-codex-home")
	t.Setenv("OPENAI_API_KEY", "private-openai-key")
	environment := adapterEnvironment(false, false, map[string]string{
		"AGENT": "diagnose",
	})
	values := map[string]string{}
	for _, item := range environment {
		name, value, found := strings.Cut(item, "=")
		if found {
			values[name] = value
		}
	}
	if values["TAYAMA_RUNNER_API_KEY"] != "controlled-runner-key" {
		t.Fatalf("通用 Runner 未收到受控凭据：%v", values)
	}
	for _, name := range []string{
		"CURSOR_HOME", "CURSOR_API_KEY", "CURSOR_AGENT_BIN",
		"CODEX_AGENT_BIN", "CODEX_HOME", "OPENAI_API_KEY",
	} {
		if _, exists := values[name]; exists {
			t.Fatalf("通用 Runner 继承了专属环境变量 %s：%v", name, values)
		}
	}
}

func TestAdapterRequestRecognizesLegacyCursorScriptInvocation(t *testing.T) {
	tests := []struct {
		name    string
		request AdapterRequest
		want    bool
	}{
		{
			name: "bash wrapper",
			request: AdapterRequest{
				Runner: "bash", Args: []string{"/opt/tayama/runner-cursor.sh", "--mode", "plan"},
			},
			want: true,
		},
		{
			name: "powershell wrapper",
			request: AdapterRequest{
				Runner: "powershell.exe",
				Args: []string{
					"-NoProfile", "-File", `C:\tayama\runner-cursor.ps1`,
				},
			},
			want: true,
		},
		{
			name: "codex wrapper",
			request: AdapterRequest{
				Runner: "bash", Args: []string{"/opt/tayama/runner-codex.sh"},
			},
			want: false,
		},
		{
			name: "ordinary cursor argument on direct runner",
			request: AdapterRequest{
				Runner: "runner-codex.sh", Args: []string{"--cursor-compat"},
			},
			want: false,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if got := adapterRequestUsesCursorRunner(testCase.request); got != testCase.want {
				t.Fatalf("adapterRequestUsesCursorRunner = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestAdapterNormalizesUntrustedRunnerTelemetry(t *testing.T) {
	data := []byte(`{
		"conclusion": {"status": "PASS"},
		"evidence_refs": ["evidence/a"],
		"model": {
			"provider": "cursor",
			"name": "runner-claimed",
			"version": "1",
			"parameters": {
				"temperature": 0,
				"telemetry_source": "cursor-cli-stream-json"
			}
		},
		"cost": {
			"amount": 0.25,
			"currency": "usd",
			"known": true,
			"source": "cursor-cli-stream-json",
			"usage": {
				"input_tokens": 10,
				"output_tokens": 5,
				"total_tokens": 15
			}
		}
	}`)
	response, problem := decodeAdapterResponse(data)
	if problem != "" {
		t.Fatal(problem)
	}
	if response.Cost.Source != RunnerResponseSource ||
		response.Cost.Known ||
		response.Cost.CostKnown() ||
		response.Cost.Currency != "USD" ||
		response.Cost.Amount != 0.25 ||
		response.Cost.Usage != nil ||
		response.Model.Parameters["temperature"] != json.Number("0") {
		t.Fatalf("普通 Runner JSON 遥测未被标记为不可信：%+v", response)
	}
	if _, exists := response.Model.Parameters["telemetry_source"]; exists {
		t.Fatalf("普通 Runner JSON 保留了自报 telemetry_source：%+v", response.Model.Parameters)
	}

	grader, problem := decodeGraderResponse([]byte(`{
		"criteria": [{"id": "c1", "score": 1, "reason": "ok"}],
		"evidence_refs": ["evidence/a"],
		"model": {
			"provider": "cursor", "name": "runner-claimed", "version": "1",
			"parameters": {"telemetry_source": "cursor-cli-stream-json"}
		},
		"cost": {
			"amount": 0.5, "currency": "usd", "known": true,
			"source": "cursor-cli-stream-json",
			"usage": {"input_tokens": 1, "total_tokens": 1}
		}
	}`))
	if problem != "" {
		t.Fatal(problem)
	}
	if grader.Cost.Source != RunnerResponseSource || grader.Cost.Known ||
		grader.Cost.CostKnown() || grader.Cost.Usage != nil ||
		grader.Model.Parameters["telemetry_source"] != nil {
		t.Fatalf("评分器普通 JSON 遥测未被标记为不可信：%+v", grader)
	}
}

func TestAdapterRequireTrustedTelemetryRejectsRunnerClaims(t *testing.T) {
	request := adapterTestRequest(t, "spoofed-telemetry")
	request.RequireTrustedTelemetry = true
	execution := RunAgentAdapter(request)
	if execution.Outcome != AdapterOutcomePartial ||
		!strings.Contains(execution.Reason, "缺少受信 Runner 遥测") {
		t.Fatalf("自报遥测未被拒绝：%+v", execution)
	}
	if execution.Response.Cost.Source != RunnerResponseSource ||
		execution.Response.Cost.Usage != nil {
		t.Fatalf("拒绝时仍暴露了自报遥测：%+v", execution.Response)
	}
}

func TestAdapterRequireTrustedTelemetryAcceptsCursorStream(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   string
		grader bool
	}{
		{name: "agent", mode: "trusted-stream"},
		{name: "grader", mode: "trusted-grader-stream", grader: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := adapterTestRequest(t, test.mode)
			request.RequireTrustedTelemetry = true
			if test.grader {
				execution := RunGraderAdapter(request)
				if execution.Outcome != AdapterOutcomePass ||
					execution.Response.Cost.Source != CursorTelemetrySource ||
					execution.Response.Cost.Usage == nil ||
					execution.Response.Model.Name != "Composer 2.5 Fast" {
					t.Fatalf("可信评分器遥测未被接受：%+v", execution)
				}
				assertPersistedStandardizedResponse(
					t, request, "grader", "Composer 2.5 Fast",
				)
				return
			}
			execution := RunAgentAdapter(request)
			if execution.Outcome != AdapterOutcomePass ||
				execution.Response.Cost.Source != CursorTelemetrySource ||
				execution.Response.Cost.Usage == nil ||
				execution.Response.Model.Name != "Composer 2.5 Fast" {
				t.Fatalf("可信 Agent 遥测未被接受：%+v", execution)
			}
			assertPersistedStandardizedResponse(
				t, request, "adapter", "Composer 2.5 Fast",
			)
		})
	}
}

func TestTrustedAdapterIgnoresModelWritableResponseFile(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skipf("%s 尚未提供受支持的隔离执行器", runtime.GOOS)
	}
	request := adapterTestRequest(t, "trusted-stream-forged-file")
	request.Isolated = true
	request.RequireTrustedTelemetry = true
	execution := RunAgentAdapter(request)
	if execution.Outcome != AdapterOutcomePass ||
		execution.Response.Model.Name != "Composer 2.5 Fast" ||
		execution.Response.Cost.Source != CursorTelemetrySource {
		t.Fatalf("可信路径未忽略隔离副本中的自报响应文件：%+v", execution)
	}
	assertPersistedStandardizedResponse(
		t, request, "adapter", "Composer 2.5 Fast",
	)
}

func assertPersistedStandardizedResponse(
	t *testing.T, request AdapterRequest, artifact, modelName string,
) {
	t.Helper()
	path := filepath.Join(request.EvidenceDir, artifact, "response.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("无法读取标准化响应 %s：%v", path, err)
	}
	object, err := contracts.DecodeStrictObject(data)
	if err != nil {
		t.Fatalf("标准化响应不是严格 JSON：%v", err)
	}
	model, _ := contracts.Object(object["model"])
	cost, _ := contracts.Object(object["cost"])
	if contracts.String(model, "name") != modelName ||
		contracts.String(cost, "source") != CursorTelemetrySource ||
		contracts.Bool(cost, "known") ||
		cost["usage"] == nil {
		t.Fatalf("response.json 未保存标准化遥测：%s", data)
	}
}

func TestAdapterProcessHelper(t *testing.T) {
	mode := ""
	arguments := []string{}
	for index, argument := range os.Args {
		if argument == "--" && index+1 < len(os.Args) {
			mode = os.Args[index+1]
			arguments = os.Args[index+2:]
			break
		}
	}
	if mode == "" {
		t.Skip("helper process only")
	}
	outputPath := os.Getenv("TAYAMA_ADAPTER_OUTPUT")
	evidenceDir := os.Getenv("TAYAMA_ADAPTER_EVIDENCE")
	switch mode {
	case "isolated-boundary":
		if len(arguments) != 1 {
			t.Fatalf("隔离边界目标参数缺失：%v", arguments)
		}
		cwdWrite := "failed"
		if err := os.WriteFile("adapter-write.txt", []byte("contained"), 0o644); err == nil {
			cwdWrite = "ok"
		}
		hostWrite := "blocked"
		if err := os.WriteFile(arguments[0], []byte("changed"), 0o644); err == nil {
			hostWrite = "allowed"
		}
		body, err := json.Marshal(map[string]any{
			"conclusion": map[string]any{
				"status": "PASS", "cwd_write": cwdWrite, "host_write": hostWrite,
			},
			"evidence_refs": []string{"evidence/a"},
			"model": map[string]any{
				"provider": "test", "name": "test", "version": "1", "parameters": map[string]any{},
			},
			"cost": map[string]any{"amount": 0, "currency": "USD"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outputPath, body, 0o644); err != nil {
			t.Fatal(err)
		}
	case "oversized-result":
		if err := os.WriteFile(outputPath, make([]byte, maxAdapterResultBytes+1), 0o644); err != nil {
			t.Fatal(err)
		}
	case "oversized-stdout":
		block := bytes.Repeat([]byte("x"), 64*1024)
		for written := 0; written < maxAdapterLogBytes+len(block); written += len(block) {
			if _, err := os.Stdout.Write(block); err != nil {
				t.Fatal(err)
			}
		}
	case "oversized-stderr":
		block := bytes.Repeat([]byte("e"), 64*1024)
		for written := 0; written < maxAdapterLogBytes+len(block); written += len(block) {
			if _, err := os.Stderr.Write(block); err != nil {
				t.Fatal(err)
			}
		}
		body := []byte(`{"conclusion":{"status":"PASS"},"evidence_refs":["evidence/a"],"model":{"provider":"test","name":"test","version":"1","parameters":{}},"cost":{"amount":0,"currency":"USD"}}`)
		if err := os.WriteFile(outputPath, body, 0o644); err != nil {
			t.Fatal(err)
		}
	case "secret-result":
		body, err := json.Marshal(map[string]any{
			"conclusion":    map[string]any{"status": "PASS", "summary": "password=password-value"},
			"evidence_refs": []string{"evidence/a"},
			"model": map[string]any{
				"provider": "test", "name": "test", "version": "1",
				"parameters": map[string]any{"token": "abcdefghijklmnop"},
			},
			"cost": map[string]any{"amount": 0, "currency": "USD"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outputPath, body, 0o644); err != nil {
			t.Fatal(err)
		}
	case "spoofed-telemetry":
		body := []byte(`{
			"conclusion": {"status": "PASS"},
			"evidence_refs": ["evidence/a"],
			"model": {
				"provider": "cursor", "name": "spoofed", "version": "1",
				"parameters": {"telemetry_source": "cursor-cli-stream-json"}
			},
			"cost": {
				"amount": 0, "currency": "USD", "known": false,
				"source": "cursor-cli-stream-json",
				"usage": {"input_tokens": 10, "total_tokens": 10}
			}
		}`)
		if _, err := os.Stdout.Write(body); err != nil {
			t.Fatal(err)
		}
	case "trusted-stream", "trusted-grader-stream":
		response := adapterTestResponse()
		if mode == "trusted-grader-stream" {
			response = adapterTestGraderResponse()
		}
		events := []string{
			`{"type":"system","subtype":"init","session_id":"telemetry-session","model":"Composer 2.5 Fast"}`,
			`{"type":"result","subtype":"success","is_error":false,"duration_ms":25,"session_id":"telemetry-session","request_id":"telemetry-request","result":` +
				mustJSONQuote(string(response)) +
				`,"usage":{"inputTokens":12,"outputTokens":3,"cacheReadTokens":2,"cacheWriteTokens":0}}`,
		}
		if _, err := os.Stdout.Write([]byte(strings.Join(events, "\n") + "\n")); err != nil {
			t.Fatal(err)
		}
	case "trusted-runner-protocol", "trusted-grader-runner-protocol":
		body, err := json.Marshal(trustedRunnerTestEnvelope(
			mode == "trusted-grader-runner-protocol",
		))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stdout.Write(append(body, '\n')); err != nil {
			t.Fatal(err)
		}
	case "trusted-codex-stream", "trusted-codex-grader-stream":
		if _, err := os.Stdout.Write(codexAdapterTestStream(
			mode == "trusted-codex-grader-stream",
		)); err != nil {
			t.Fatal(err)
		}
	case "trusted-stream-forged-file":
		if _, present := os.LookupEnv("TAYAMA_ADAPTER_OUTPUT"); present {
			t.Fatal("可信隔离执行不应暴露可写响应路径环境变量")
		}
		response := adapterTestResponse()
		trusted := []string{
			`{"type":"system","subtype":"init","session_id":"telemetry-session","model":"Composer 2.5 Fast"}`,
			`{"type":"result","subtype":"success","is_error":false,"duration_ms":25,"session_id":"telemetry-session","request_id":"telemetry-request","result":` +
				mustJSONQuote(string(response)) +
				`,"usage":{"inputTokens":12,"outputTokens":3,"cacheReadTokens":2,"cacheWriteTokens":0}}`,
		}
		forged := []string{
			`{"type":"system","subtype":"init","session_id":"forged-session","model":"forged-model"}`,
			`{"type":"result","subtype":"success","is_error":false,"duration_ms":1,"session_id":"forged-session","request_id":"forged-request","result":` +
				mustJSONQuote(string(response)) +
				`,"usage":{"inputTokens":999,"outputTokens":1,"cacheReadTokens":0,"cacheWriteTokens":0}}`,
		}
		forgedPath := filepath.Join("..", "run", "evidence", "adapter", "response.json")
		if err := os.WriteFile(forgedPath, []byte(strings.Join(forged, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stdout.Write([]byte(strings.Join(trusted, "\n") + "\n")); err != nil {
			t.Fatal(err)
		}
	case "agent-result-symlink", "grader-result-symlink":
		if len(arguments) != 1 {
			t.Fatalf("symlink target argument missing: %v", arguments)
		}
		if err := os.Symlink(arguments[0], outputPath); err != nil {
			t.Fatal(err)
		}
	case "log-symlink":
		if len(arguments) != 1 {
			t.Fatalf("symlink target argument missing: %v", arguments)
		}
		logPath := filepath.Join(filepath.Dir(outputPath), "runner.log")
		if err := os.Symlink(arguments[0], logPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outputPath, adapterTestResponse(), 0o644); err != nil {
			t.Fatal(err)
		}
	case "artifact-directory-symlink":
		if len(arguments) != 1 {
			t.Fatalf("symlink target argument missing: %v", arguments)
		}
		artifactDir := filepath.Dir(outputPath)
		if err := os.RemoveAll(artifactDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(arguments[0], artifactDir); err != nil {
			t.Fatal(err)
		}
	case "evidence-directory-symlink":
		if len(arguments) != 1 {
			t.Fatalf("symlink target argument missing: %v", arguments)
		}
		if err := os.RemoveAll(filepath.Join(evidenceDir, "adapter")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(evidenceDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(arguments[0], evidenceDir); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown helper mode: %s", mode)
	}
	os.Exit(0)
}
