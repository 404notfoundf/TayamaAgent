package evaluation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	t.Setenv("OPENAI_API_KEY", "must-not-pass")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "must-not-pass")
	t.Setenv("TAYAMA_ADAPTER_SECRET", "must-not-pass")
	environment := adapterEnvironment(map[string]string{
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
		values["TAYAMA_ADAPTER_AGENT"] != "diagnose" || values["TAYAMA_ADAPTER_OUTPUT"] != "out.json" {
		t.Fatalf("白名单环境变量缺失：%v", values)
	}
	for _, name := range []string{"OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY", "TAYAMA_ADAPTER_SECRET"} {
		if _, exists := values[name]; exists {
			t.Fatalf("未允许的环境变量被传给 Adapter：%s", name)
		}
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
}
