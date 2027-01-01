package evaluation

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRequestedModelMatchesNormalizedIdentity(t *testing.T) {
	tests := []struct {
		name      string
		requested string
		model     AdapterModel
		want      bool
	}{
		{
			name:      "case and space hyphen normalization",
			requested: "deepseek v3.2", model: AdapterModel{
				Provider: "codex", Name: "DeepSeek-V3.2",
			},
			want: true,
		},
		{
			name:      "provider qualified request",
			requested: "Codex/DeepSeek V3.2", model: AdapterModel{
				Provider: "codex", Name: "deepseek-v3.2",
			},
			want: true,
		},
		{
			name:      "repeated spaces and hyphens",
			requested: "deepseek--v3.2", model: AdapterModel{
				Name: "DeepSeek   V3.2",
			},
			want: true,
		},
		{
			name:      "version punctuation is significant",
			requested: "deepseek-v3.2", model: AdapterModel{
				Name: "deepseek-v3-2",
			},
			want: false,
		},
		{
			name:      "dots cannot be dropped",
			requested: "gpt-6.3", model: AdapterModel{
				Name: "gpt-63",
			},
			want: false,
		},
		{
			name:      "underscore is not a space or hyphen",
			requested: "gpt_6.3", model: AdapterModel{
				Name: "gpt-6.3",
			},
			want: false,
		},
		{
			name:      "provider must match when requested",
			requested: "other/model", model: AdapterModel{
				Provider: "codex", Name: "model",
			},
			want: false,
		},
		{
			name:      "extra suffix is not a loose alias",
			requested: "deepseek-v3.2", model: AdapterModel{
				Name: "deepseek-v3.2-fast",
			},
			want: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := requestedModelMatches(test.requested, test.model); got != test.want {
				t.Fatalf(
					"requestedModelMatches(%q, %+v) = %v, want %v",
					test.requested, test.model, got, test.want,
				)
			}
		})
	}
}

func TestRequestedAdapterModelSettingUsesAgentRole(t *testing.T) {
	t.Setenv(agentModelEnvironment, " primary-model ")
	t.Setenv(advisorModelEnvironment, " advisor-model ")
	tests := []struct {
		agent string
		name  string
		model string
	}{
		{agent: "gate", name: agentModelEnvironment, model: "primary-model"},
		{agent: "gate-advisor", name: advisorModelEnvironment, model: "advisor-model"},
		{agent: "advisor", name: advisorModelEnvironment, model: "advisor-model"},
	}
	for _, test := range tests {
		name, model := adapterRequestedModelSetting(AdapterRequest{Agent: test.agent})
		if name != test.name || model != test.model {
			t.Fatalf(
				"agent %q resolved %s=%q, want %s=%q",
				test.agent, name, model, test.name, test.model,
			)
		}
	}
	if name, model := adapterRequestedModelSetting(AdapterRequest{
		Agent: "gate-advisor", RequestedModel: " explicit-model ",
	}); name != advisorModelEnvironment || model != "explicit-model" {
		t.Fatalf("explicit request model did not override environment: %s=%q", name, model)
	}
}

func TestRequestedModelOverridesRunnerEnvironment(t *testing.T) {
	t.Setenv(agentModelEnvironment, "stale-primary-model")
	t.Setenv(advisorModelEnvironment, "stale-advisor-model")
	root := t.TempDir()
	stage := &isolatedAdapterStage{
		root:        root,
		repoDir:     filepath.Join(root, "repo"),
		evidenceDir: filepath.Join(root, "evidence"),
		promptPath:  filepath.Join(root, "prompt.md"),
		outputPath:  filepath.Join(root, "response.json"),
		skillHome:   filepath.Join(root, "skill-home"),
	}
	for _, test := range []struct {
		agent string
		name  string
		model string
	}{
		{
			agent: "gate", name: agentModelEnvironment,
			model: " DeepSeek V3.2 ",
		},
		{
			agent: "gate-advisor", name: advisorModelEnvironment,
			model: " deepseek-advisor ",
		},
	} {
		environment := adapterIsolationEnvironment(AdapterRequest{
			Agent: test.agent, RequestedModel: test.model,
		}, stage)
		if !containsEnvironment(environment, test.name, strings.TrimSpace(test.model)) {
			t.Fatalf(
				"%s 未把显式请求模型传给隔离 Runner：%v",
				test.agent, environment,
			)
		}
	}
}

func TestTrustedAdapterEnforcesRequestedModel(t *testing.T) {
	t.Run("matching normalized model", func(t *testing.T) {
		request := adapterTestRequest(t, "trusted-codex-stream")
		request.RequireTrustedTelemetry = true
		request.RequestedModel = "deepseek current"
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePass {
			t.Fatalf("规范化后相同的模型被拒绝：%+v", execution)
		}
	})

	t.Run("mismatched actual model", func(t *testing.T) {
		request := adapterTestRequest(t, "trusted-codex-stream")
		request.RequireTrustedTelemetry = true
		request.RequestedModel = "deepseek-v3.2"
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePartial ||
			!strings.Contains(execution.Reason, "实际模型") ||
			!strings.Contains(execution.Reason, "deepseek-current") {
			t.Fatalf("请求模型与实际模型不一致时未被拒绝：%+v", execution)
		}
		if AdapterOutputExists(request.EvidenceDir) {
			t.Fatal("模型不一致的响应不得保存为有效适配器产物")
		}
	})

	t.Run("grader model mismatch", func(t *testing.T) {
		request := adapterTestRequest(t, "trusted-codex-grader-stream")
		request.RequireTrustedTelemetry = true
		request.RequestedModel = "another-model"
		execution := RunGraderAdapter(request)
		if execution.Outcome != AdapterOutcomePartial ||
			!strings.Contains(execution.Reason, "实际模型") {
			t.Fatalf("评分器请求模型与实际模型不一致时未被拒绝：%+v", execution)
		}
	})

	t.Run("advisor uses advisor environment", func(t *testing.T) {
		t.Setenv(agentModelEnvironment, "wrong-primary-model")
		t.Setenv(advisorModelEnvironment, "deepseek current")
		request := adapterTestRequest(t, "trusted-codex-stream")
		request.Agent = "test-advisor"
		request.RequireTrustedTelemetry = true
		execution := RunAgentAdapter(request)
		if execution.Outcome != AdapterOutcomePass {
			t.Fatalf("Advisor 未按 TAYAMA_ADVISOR_MODEL 核对实际模型：%+v", execution)
		}
	})
}
