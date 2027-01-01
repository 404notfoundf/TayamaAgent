package evaluation

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunnerScriptsMapOnlyControlledCredentials(t *testing.T) {
	tests := []struct {
		name     string
		required []string
	}{
		{
			name: "runner-codex.sh",
			required: []string{
				"TAYAMA_RUNNER_API_KEY", "TAYAMA_RUNNER_AUTH_FILE", "login --with-api-key",
				"CODEX_HOME", "--ignore-user-config", "unset TAYAMA_RUNNER_API_KEY",
				"--sandbox read-only", "--ephemeral",
			},
		},
		{
			name: "runner-codex.ps1",
			required: []string{
				"TAYAMA_RUNNER_API_KEY", "TAYAMA_RUNNER_AUTH_FILE", "login", "--with-api-key",
				"CODEX_HOME", "--ignore-user-config", "Remove-Item Env:TAYAMA_RUNNER_API_KEY",
				"--sandbox", "read-only", "--ephemeral",
			},
		},
		{
			name: "runner-claude.sh",
			required: []string{
				"CLAUDE_CONFIG_DIR", "TAYAMA_RUNNER_AUTH_FILE", "ANTHROPIC_API_KEY",
				"--output-format stream-json", "--permission-mode plan",
				"--no-session-persistence", "claude-code-stream-json",
			},
		},
		{
			name: "runner-claude.ps1",
			required: []string{
				"CLAUDE_CONFIG_DIR", "TAYAMA_RUNNER_AUTH_FILE", "ANTHROPIC_API_KEY",
				"--output-format", "stream-json", "--permission-mode",
				"--no-session-persistence", "claude-code-stream-json",
			},
		},
		{
			name: "runner-codex-legacy.sh",
			required: []string{
				"TAYAMA_RUNNER_API_KEY", "login --with-api-key",
				"CODEX_HOME", "--ignore-user-config", "--ignore-rules",
				"--no-subagents", "--sandbox read-only", "--ephemeral",
				"TAYAMA_ADAPTER_OUTPUT", "provider: \"codex\"", "currency: \"USD\"",
				"flag: \"wx\"",
			},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("..", "..", "scripts", testCase.name))
			if err != nil {
				t.Fatal(err)
			}
			text := string(body)
			for _, needle := range testCase.required {
				if !strings.Contains(text, needle) {
					t.Errorf("%s 缺少受控凭据或隔离约定 %q", testCase.name, needle)
				}
			}
			if strings.Contains(text, "openai_api_key") ||
				strings.Contains(text, "OPENAI_API_KEY") {
				t.Errorf("%s 不应隐式读取宿主 OpenAI 凭据", testCase.name)
			}
		})
	}
}

func TestCodexLegacyRunnerWritesStrictCompatibilityResponse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("legacy shell wrapper is exercised on Unix")
	}
	for _, command := range []string{"bash", "node"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Skipf("%s is unavailable: %v", command, err)
		}
	}

	root := t.TempDir()
	fakeCodex := filepath.Join(root, "codex")
	argsLog := filepath.Join(root, "codex-args.txt")
	outputPath := filepath.Join(root, "response.json")
	promptPath := filepath.Join(root, "prompt.md")
	if err := os.WriteFile(promptPath, []byte("legacy prompt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := `#!/usr/bin/env bash
set -euo pipefail
if [[ "${1:-}" == "login" ]]; then
    cat >/dev/null
    exit 0
fi
if [[ "${1:-}" == "--version" ]]; then
    printf 'codex-cli 1.2.3\n'
    exit 0
fi
printf '%s\n' "$*" > "$FAKE_CODEX_ARGS"
node - "$FAKE_CODEX_MESSAGE" <<'NODE'
const message = process.argv[2];
process.stdout.write(JSON.stringify({ type: "thread.started", thread_id: "thread-1" }) + "\n");
process.stdout.write(JSON.stringify({ type: "item.completed", item: { type: "agent_message", text: message } }) + "\n");
process.stdout.write(JSON.stringify({ type: "turn.completed", usage: { input_tokens: 10, output_tokens: 5 } }) + "\n");
NODE
`
	if err := os.WriteFile(fakeCodex, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	modelMessage := `{"conclusion":{"status":"PASS"},"evidence_refs":["evidence/diff.patch"],` +
		`"model":{"provider":"model-claimed","name":"other","version":"old","parameters":{"spoof":true}},` +
		`"cost":{"amount":99,"currency":"EUR"}}`
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"TMPDIR=" + root,
		"CODEX_AGENT_BIN=" + fakeCodex,
		"TAYAMA_RUNNER_API_KEY=legacy-controlled-key",
		"TAYAMA_ADAPTER_PROMPT=" + promptPath,
		"TAYAMA_ADAPTER_OUTPUT=" + outputPath,
		"TAYAMA_ADAPTER_AGENT=diagnose",
		"FAKE_CODEX_ARGS=" + argsLog,
		"FAKE_CODEX_MESSAGE=" + modelMessage,
	}
	command := exec.Command("bash", filepath.Join("..", "..", "scripts", "runner-codex-legacy.sh"), "pinned-model")
	command.Stdin = strings.NewReader("stdin prompt must not replace the explicit prompt file\n")
	command.Env = env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("legacy Codex runner failed: %v\n%s", err, output)
	}

	body, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("legacy response is not strict JSON: %v\n%s", err, body)
	}
	model, ok := response["model"].(map[string]any)
	if !ok || model["provider"] != "codex" || model["name"] != "pinned-model" ||
		model["version"] != "codex-cli 1.2.3" {
		t.Fatalf("legacy response did not replace model identity: %v", response["model"])
	}
	parameters, ok := model["parameters"].(map[string]any)
	if !ok || len(parameters) != 0 {
		t.Fatalf("legacy response model parameters are invalid: %v", model["parameters"])
	}
	cost, ok := response["cost"].(map[string]any)
	if !ok || cost["amount"] != float64(0) || cost["currency"] != "USD" {
		t.Fatalf("legacy response cost is invalid: %v", response["cost"])
	}
	args, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"--json", "--ephemeral", "--sandbox read-only", "--ignore-user-config",
		"--ignore-rules", "--no-subagents", "--model pinned-model",
	} {
		if !strings.Contains(string(args), required) {
			t.Errorf("legacy Codex invocation is missing %q: %s", required, args)
		}
	}
	if strings.Contains(string(args), "legacy-controlled-key") {
		t.Fatal("legacy Codex invocation leaked the controlled API key into arguments")
	}
}
