package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func githubActionFile(t *testing.T, relative string) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法定位测试源码")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(source), "..", "..", ".."))
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGitHubCompositeActionContract(t *testing.T) {
	var metadata struct {
		Inputs  map[string]any `yaml:"inputs"`
		Outputs map[string]struct {
			Value string `yaml:"value"`
		} `yaml:"outputs"`
		Runs struct {
			Using string `yaml:"using"`
			Steps []struct {
				Uses string `yaml:"uses"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"runs"`
	}
	body := githubActionFile(t, ".github/actions/tayama-ci/action.yml")
	if err := yaml.Unmarshal([]byte(body), &metadata); err != nil {
		t.Fatalf("action.yml 无法解析：%v", err)
	}
	if metadata.Runs.Using != "composite" {
		t.Fatalf("Action 类型必须是 composite：%s", metadata.Runs.Using)
	}
	for _, input := range []string{
		"operation", "version", "repository", "release-base-url", "archive-path", "github-token",
		"repo-root", "task", "reference", "baseline", "registry-ref", "workflow",
		"timeout-seconds", "dependency-cache-dir", "upload-artifact", "artifact-name", "retention-days",
		"gate-run-id", "admission-actions-run-id", "advisor-model",
		"agent-runner", "agent-runner-args", "skill-home", "runner-api-key",
		"cursor-home", "cursor-api-key", "agent-timeout-seconds",
		"signoff-by", "release-draft-path", "release-draft-root",
		"quality-run-dir", "quality-binding-file", "quality-output-dir",
	} {
		if _, ok := metadata.Inputs[input]; !ok {
			t.Fatalf("Action 缺少输入 %s", input)
		}
	}
	if _, ok := metadata.Inputs["harness-skill-file"]; ok {
		t.Fatal("Action 不能接受业务仓提供的 Harness Skill 路径")
	}
	if _, ok := metadata.Inputs["agent-skill-file"]; ok {
		t.Fatal("Action 不能接受业务仓提供的 Agent Skill 路径")
	}
	if !strings.Contains(body, "TAYAMA_AGENT_MODEL: ${{ vars.TAYAMA_AGENT_MODEL }}") {
		t.Fatal("Action 必须从仓库级受信变量向最终审查传递固定模型")
	}
	if strings.Count(body, "TAYAMA_ADMISSION_ACTIONS_RUN_ID: ${{ github.run_id }}") != 2 {
		t.Fatal("Action 必须把准入 Actions run ID 传给 Linux 和 Windows 准入进程")
	}
	if strings.Count(body, "TAYAMA_ADMISSION_ACTIONS_RUN_ID: ${{ inputs.admission-actions-run-id }}") != 2 {
		t.Fatal("Action 必须把原始准入 Actions run ID 传给 Linux 和 Windows 最终操作")
	}
	if strings.Count(body, "TAYAMA_ADVISOR_MODEL: ${{ inputs.advisor-model || vars.TAYAMA_ADVISOR_MODEL }}") != 2 {
		t.Fatal("Action 必须把经校验的 Advisor 模型传给 Linux 和 Windows 最终操作")
	}
	if strings.Count(body, "TAYAMA_DEPENDENCY_CACHE_DIR: ${{ inputs.dependency-cache-dir }}") != 2 {
		t.Fatal("Action 必须把依赖缓存目录传给 Linux 和 Windows 准入进程")
	}
	if strings.Count(body, "TAYAMA_AGENT_RUNNER: ${{ inputs.agent-runner }}") != 2 {
		t.Fatal("Action 必须把显式 Agent Runner 传给 Linux 和 Windows 最终操作")
	}
	if strings.Count(body, "TAYAMA_SKILL_HOME: ${{ inputs.skill-home || inputs.cursor-home }}") != 2 {
		t.Fatal("Action 必须把通用 Skill 目录传给 Linux 和 Windows 最终操作")
	}
	if strings.Count(body, "TAYAMA_RUNNER_API_KEY: ${{ inputs.runner-api-key }}") != 2 {
		t.Fatal("Action 必须把通用 Runner 凭据传给 Linux 和 Windows 最终操作")
	}
	if strings.Count(body, "CURSOR_API_KEY: ${{ inputs.agent-runner == 'cursor' && inputs.cursor-api-key || '' }}") != 2 {
		t.Fatal("Action 只能在 Cursor 适配器上映射兼容凭据")
	}
	for _, required := range []string{
		"operation == 'quality'",
		"TAYAMA_QUALITY_RUN_DIR",
		"TAYAMA_QUALITY_BINDING_FILE",
		"TAYAMA_QUALITY_OUTPUT_DIR",
		"scripts/run-gate.js",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("Action 缺少隔离质量报告接入 %q", required)
		}
	}
	for _, output := range []string{
		"workflow-id", "gate-run-id", "gate-status", "ready-for-agent",
		"handoff-path", "gate-result-path", "gate-run-dir", "review-outcome", "artifact-name",
		"release-draft-path", "quality-evidence-path",
	} {
		if _, ok := metadata.Outputs[output]; !ok {
			t.Fatalf("Action 缺少输出 %s", output)
		}
	}
	steps := map[string]bool{}
	for _, step := range metadata.Runs.Steps {
		steps[step.Uses] = true
	}
	if !steps["actions/github-script@v7"] || !steps["actions/upload-artifact@v4"] {
		t.Fatalf("Action 缺少交接解析或证据上传步骤：%v", steps)
	}
	if strings.Count(body, "include-hidden-files: true") != 2 {
		t.Fatal("Action 上传运行证据时必须包含隐藏文件，避免 .github 回放文件丢失")
	}
	if strings.Contains(body, "pull_request_target") {
		t.Fatal("Action 不能要求 pull_request_target")
	}
}

func TestGitHubActionsTemplateUsesReadOnlyPullRequests(t *testing.T) {
	body := githubActionFile(t, "platform/templates/github-actions/tayama-ci.yml")
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
		t.Fatalf("准入模板无法解析：%v", err)
	}
	for _, required := range []string{
		"pull_request_target:",
		"ref: ${{ github.event.pull_request.head.sha }}",
		"test \"$(git rev-parse HEAD)\" = \"$HEAD_SHA\"",
		"permissions:\n  contents: read",
		"fetch-depth: 0",
		"persist-credentials: false",
		".github/actions/tayama-ci@v0.1.4",
		`version: "0.1.4"`,
		"baseline: ${{ github.event.pull_request.base.sha }}",
		"registry-ref: ${{ github.event.pull_request.base.sha }}",
		"dependency-cache-dir: ${{ vars.TAYAMA_DEPENDENCY_CACHE_DIR }}",
		"protected final Agent review workflow",
		"artifact-name: tayama-admission-",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("调用模板缺少 %q", required)
		}
	}
	if strings.Contains(body, "pull_request:\n") {
		t.Fatal("调用模板必须从受保护基线工作流读取 PR event，不能执行 PR 内的 workflow 定义")
	}
	for _, script := range []string{
		".github/actions/tayama-ci/scripts/run-ci.sh",
		".github/actions/tayama-ci/scripts/run-ci.ps1",
	} {
		if !strings.Contains(githubActionFile(t, script), "--registry-ref") {
			t.Fatalf("%s 没有转发 registry-ref", script)
		}
	}
}

func TestGitHubActionInstallVerifiesBundledRunner(t *testing.T) {
	linux := githubActionFile(t, ".github/actions/tayama-ci/scripts/install.sh")
	windows := githubActionFile(t, ".github/actions/tayama-ci/scripts/install.ps1")
	if !strings.Contains(linux, "runner-cursor.sh") ||
		!strings.Contains(linux, "runner-codex.sh") ||
		!strings.Contains(linux, `chmod 755 "$runner"`) {
		t.Fatal("Linux Action 安装脚本没有验证内置 Runner 并赋予执行权限")
	}
	if !strings.Contains(windows, "runner-cursor.ps1") ||
		!strings.Contains(windows, "runner-codex.ps1") ||
		!strings.Contains(windows, "ReparsePoint") {
		t.Fatal("Windows Action 安装脚本没有验证内置 Runner")
	}
}

func TestGitHubActionsFinalReviewUsesProtectedWorkflowRun(t *testing.T) {
	body := githubActionFile(t, "platform/templates/github-actions/tayama-review.yml")
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
		t.Fatalf("最终审查模板无法解析：%v", err)
	}
	for _, required := range []string{
		"workflow_run:",
		"workflows: [Tayama admission]",
		"github.event.workflow_run.event == 'pull_request_target'",
		"github.event.workflow_run.path == '.github/workflows/tayama-ci.yml'",
		"github.event.workflow_run.conclusion == 'success'",
		"github.event.workflow_run.head_repository.full_name == github.repository",
		"github.event.workflow_run.pull_requests[0].head.repo.full_name == github.repository",
		"github.event.workflow_run.pull_requests[0].base.repo.full_name == github.repository",
		"environment: tayama-agent-review",
		"statuses: write",
		"operation: review",
		"context: \"tayama/gate\"",
		"github-script@v7",
		"tayama-admission-${{ github.event.workflow_run.id }}",
		"github-token: ${{ github.token }}\n          path: ${{ runner.temp }}/tayama-admission-evidence",
		"Resolve reviewed commit from admission evidence",
		"EXPECTED_PR_SHA: ${{ github.event.workflow_run.pull_requests[0].head.sha }}",
		"EXPECTED_ADMISSION_ACTIONS_RUN_ID: ${{ github.event.workflow_run.id }}",
		".admission_actions_run_id == $actions_run_id",
		"target_sha=\"$(jq -er '.scope.head' \"$result\")\"",
		"test \"$target_sha\" = \"$EXPECTED_PR_SHA\"",
		"ref: ${{ steps.resolve_commit.outputs.target_sha }}",
		"Restore admission evidence",
		"cp -a \"$SOURCE_RUN_DIR\" \"$GITHUB_WORKSPACE/runs/$RUN_ID\"",
		"gate-run-id: ${{ steps.resolve_commit.outputs.run_id }}",
		"admission-actions-run-id: ${{ steps.resolve_commit.outputs.admission_actions_run_id }}",
		"advisor-model: ${{ vars.TAYAMA_ADVISOR_MODEL }}",
		"TARGET_SHA: ${{ steps.resolve_commit.outputs.target_sha }}",
		"group: tayama-review-${{ github.event.workflow_run.id }}",
		"agent-runner: ${{ vars.TAYAMA_AGENT_RUNNER || 'codex' }}",
		"skill-home: ${{ runner.temp }}/tayama-agent-home",
		"runner-api-key: ${{ secrets.TAYAMA_RUNNER_API_KEY || secrets.CURSOR_API_KEY }}",
		"if: ${{ vars.TAYAMA_AGENT_RUNNER == 'cursor' }}",
		"CURSOR_CLI_VERSION: \"2026.12.23-045d656\"",
		"CURSOR_CLI_SHA256: \"a3e30342107d18925ec8f0caaddfdaea187ea05b7d8498259c34e3bbb5635094\"",
		"if: ${{ vars.TAYAMA_AGENT_RUNNER == '' || vars.TAYAMA_AGENT_RUNNER == 'codex' }}",
		"TAYAMA_CODEX_CLI_VERSION: ${{ vars.TAYAMA_CODEX_CLI_VERSION }}",
		`npm install --global "@openai/codex@$TAYAMA_CODEX_CLI_VERSION"`,
		"Require fixed Harness source",
		"TAYAMA_HARNESS_REPOSITORY",
		"TAYAMA_HARNESS_REF",
		"TAYAMA_HARNESS_SKILL_ROOT",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/expert-reviewer",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/arch-review",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/security-audit",
		"test ! -L \"$checkout_root\"",
		"test \"$(realpath -e \"$checkout_root\")\" = \"$(realpath -e \"$GITHUB_WORKSPACE\")/.tayama-harness\"",
		"test \"$(realpath -e \"$skill_root\")\" = \"$(realpath -e \"$checkout_root\")/$TAYAMA_HARNESS_SKILL_ROOT\"",
		"test \"$(realpath -e \"$source\")\" = \"$(realpath -e \"$skill_root\")/$name\"",
		"find \"$source\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"cp -a -- \"$source\" \"$target\"",
		"find \"$target\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"test -f \"$target/SKILL.md\"",
		"test ! -L \"$source\"",
		"test -x \"$install_root/agent\"",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("最终审查模板缺少 %q", required)
		}
	}
	for _, forbidden := range []string{
		"TAYAMA_HARNESS_SKILL_PATH",
		".cursor/skills/expert-reviewer",
		"github.event.workflow_run.head_sha",
		"sparse-checkout: ${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/expert-reviewer/SKILL.md",
		"cursor-home:",
		"cursor-api-key:",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("最终审查模板不能包含 %q", forbidden)
		}
	}
	if strings.Contains(body, "\n  pull_request_target:") {
		t.Fatal("最终审查模板不能由 pull_request_target 直接触发")
	}
}

func TestGitHubActionsReleaseUsesProtectedManualFlow(t *testing.T) {
	body := githubActionFile(t, "platform/templates/github-actions/tayama-release.yml")
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
		t.Fatalf("发布模板无法解析：%v", err)
	}
	for _, required := range []string{
		"workflow_dispatch:",
		"admission_actions_run_id:",
		"permissions:\n  actions: read\n  contents: write",
		"environment: tayama-release",
		"Validate signer identity",
		"TAYAMA_RELEASE_SIGNOFF_USERS",
		"actions/runs/$GITHUB_RUN_ID/approvals",
		".state == \"approved\"",
		"(.user.login // \"\") | ascii_downcase",
		"(.name // \"\") == \"tayama-release\"",
		"tr ',;' '  '",
		"for (field = 1; field <= NF; field++)",
		"Validate protected evidence sources",
		"ADMISSION_ACTIONS_RUN_ID: ${{ inputs.admission_actions_run_id }}",
		"admission_run=\"$(gh api \"repos/$GITHUB_REPOSITORY/actions/runs/$ADMISSION_ACTIONS_RUN_ID\")\"",
		".path == \".github/workflows/tayama-ci.yml\"",
		".event == \"pull_request_target\"",
		"tayama-admission-$ADMISSION_ACTIONS_RUN_ID-$admission_attempt",
		"test \"$RELEASE_DRAFT_PATH_INPUT\" = \"release-draft.json\"",
		".path == \".github/workflows/tayama-review.yml\"",
		".event == \"workflow_run\"",
		".head_repository.full_name == $repo",
		"target_url=\"${GITHUB_SERVER_URL}/${GITHUB_REPOSITORY}/actions/runs/${EVIDENCE_RUN_ID}\"",
		"repos/$GITHUB_REPOSITORY/commits/$COMMIT_SHA/status",
		"--arg context \"tayama/gate\"",
		".target_url == $target",
		"tayama-review-$EVIDENCE_RUN_ID-$review_attempt",
		".path == \".github/workflows/tayama-quality.yml\"",
		".event == \"workflow_dispatch\"",
		"Validate bound release evidence",
		"final review result does not match the passed admission run",
		"draft.schema_version !== 1",
		"draft.commit_sha !== process.env.COMMIT_SHA",
		"draft.admission_run_id !== process.env.ADMISSION_RUN_ID",
		"draft.admission_actions_run_id !== process.env.ADMISSION_ACTIONS_RUN_ID",
		"draft.evidence_run_id !== process.env.EVIDENCE_RUN_ID",
		"draft.evidence_run_attempt !== Number(process.env.EVIDENCE_RUN_ATTEMPT)",
		"draft.evidence_artifact !== process.env.EVIDENCE_ARTIFACT",
		"harness-quality version does not match the trusted Skill",
		"platform quality evidence fields are incomplete or contain unexpected keys",
		"qualityEvidence.platform_generated !== true",
		"qualityEvidence.commit_sha !== process.env.COMMIT_SHA",
		"qualityEvidence.admission_actions_run_id !== process.env.ADMISSION_ACTIONS_RUN_ID",
		"platform evidence model differs from the normalized response",
		"platform quality evidence digests do not match the downloaded artifacts",
		"quality model identity is not backed by trusted Runner telemetry",
		"RUNNER_TELEMETRY_PATH: ${{ runner.temp }}/tayama-release-draft/runner-telemetry.json",
		"\"tayama-runner/v1\"",
		"\"cursor-cli-stream-json\"",
		"telemetry.source !== telemetrySource",
		"Runner telemetry identity, cost, or status is invalid",
		"\"runner_telemetry_sha256\"",
		"\"cursor_telemetry_sha256\"",
		"validateEvidenceRefs(process.env.REVIEW_RUN_ROOT, qualityEvidence.evidence_refs)",
		"operation: release",
		".github/actions/tayama-ci@v0.1.4",
		`version: "0.1.4"`,
		"gate-run-id: ${{ inputs.admission_run_id }}",
		"admission-actions-run-id: ${{ inputs.admission_actions_run_id }}",
		"advisor-model: ${{ vars.TAYAMA_ADVISOR_MODEL }}",
		"signoff-by: ${{ inputs.signoff_by }}",
		"name: ${{ inputs.release_draft_artifact }}",
		"run-id: ${{ inputs.release_draft_run_id }}",
		"path: runs/${{ inputs.admission_run_id }}",
		"release-draft-path: ${{ runner.temp }}/tayama-release-draft/${{ inputs.release_draft_path }}",
		"Require fixed Harness source",
		"TAYAMA_HARNESS_REF",
		"TAYAMA_HARNESS_SKILL_ROOT",
		"sparse-checkout: ${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/harness-quality",
		"test ! -L \"$checkout_root\"",
		"test \"$(realpath -e \"$checkout_root\")\" = \"$(realpath -e \"$GITHUB_WORKSPACE\")/.tayama-harness\"",
		"test \"$(realpath -e \"$source\")\" = \"$(realpath -e \"$checkout_root\")/$TAYAMA_HARNESS_SKILL_ROOT/harness-quality\"",
		"find \"$source\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"cp -a -- \"$source\" \"$target\"",
		"find \"$target\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"test -f \"$target/SKILL.md\"",
		"test ! -L \"$source\"",
		"skill-home: ${{ runner.temp }}/tayama-agent-home",
		"rm -rf -- \"$checkout_root\"",
		"gh release create",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("发布模板缺少 %q", required)
		}
	}
	for _, forbidden := range []string{
		"\n  pull_request_target:",
		".head_sha == $sha",
		"TAYAMA_HARNESS_QUALITY_SKILL_PATH",
		".cursor/skills/harness-quality",
		"sparse-checkout: ${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/harness-quality/SKILL.md",
		"cursor-home:",
		"cursor-api-key:",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("发布模板不能包含 %q", forbidden)
		}
	}
}

func TestGitHubActionsQualityBuildsTrustedReleaseDraft(t *testing.T) {
	body := githubActionFile(t, "platform/templates/github-actions/tayama-quality.yml")
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
		t.Fatalf("质量报告模板无法解析：%v", err)
	}
	for _, required := range []string{
		"workflow_dispatch:",
		"admission_actions_run_id:",
		"permissions:\n  actions: read\n  contents: read",
		"environment: tayama-agent-review",
		"test \"$(git rev-parse HEAD)\" = \"$COMMIT_SHA\"",
		"Validate final review source",
		"ADMISSION_ACTIONS_RUN_ID: ${{ inputs.admission_actions_run_id }}",
		"admission_run=\"$(gh api \"repos/$GITHUB_REPOSITORY/actions/runs/$ADMISSION_ACTIONS_RUN_ID\")\"",
		".path == \".github/workflows/tayama-ci.yml\"",
		".event == \"pull_request_target\"",
		"tayama-admission-$ADMISSION_ACTIONS_RUN_ID-$admission_attempt",
		".path == \".github/workflows/tayama-review.yml\"",
		".event == \"workflow_run\"",
		".head_repository.full_name == $repo",
		"target_url=\"${GITHUB_SERVER_URL}/${GITHUB_REPOSITORY}/actions/runs/${EVIDENCE_RUN_ID}\"",
		"repos/$GITHUB_REPOSITORY/commits/$COMMIT_SHA/status",
		"--arg context \"tayama/gate\"",
		".target_url == $target",
		"test \"$EVIDENCE_ARTIFACT\" = \"tayama-review-$EVIDENCE_RUN_ID-$attempt\"",
		"path: ${{ runner.temp }}/tayama-review-evidence/runs/${{ inputs.admission_run_id }}",
		"final review evidence for ${process.env.ADMISSION_RUN_ID} is not PASS",
		"result.admission_actions_run_id !== process.env.ADMISSION_ACTIONS_RUN_ID",
		"if: ${{ vars.TAYAMA_AGENT_RUNNER == 'cursor' }}",
		"CURSOR_CLI_VERSION: \"2026.12.23-045d656\"",
		"CURSOR_CLI_SHA256: \"a3e30342107d18925ec8f0caaddfdaea187ea05b7d8498259c34e3bbb5635094\"",
		"if: ${{ vars.TAYAMA_AGENT_RUNNER == '' || vars.TAYAMA_AGENT_RUNNER == 'codex' }}",
		"TAYAMA_CODEX_CLI_VERSION: ${{ vars.TAYAMA_CODEX_CLI_VERSION }}",
		`npm install --global "@openai/codex@$TAYAMA_CODEX_CLI_VERSION"`,
		"Require fixed Harness source",
		"repository: ${{ vars.TAYAMA_HARNESS_REPOSITORY }}",
		"ref: ${{ vars.TAYAMA_HARNESS_REF }}",
		"sparse-checkout: ${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/harness-quality",
		"test ! -L \"$checkout_root\"",
		"test \"$(realpath -e \"$checkout_root\")\" = \"$(realpath -e \"$GITHUB_WORKSPACE\")/.tayama-harness\"",
		"test \"$(realpath -e \"$source\")\" = \"$(realpath -e \"$checkout_root\")/$TAYAMA_HARNESS_SKILL_ROOT/harness-quality\"",
		"find \"$source\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"cp -a -- \"$source\" \"$target\"",
		"find \"$target\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"test -f \"$target/SKILL.md\"",
		"test ! -L \"$source\"",
		"rm -rf -- \"$checkout_root\"",
		"Bind isolated quality report to reviewed commit",
		"QUALITY_BINDING_PATH: ${{ runner.temp }}/tayama-quality-binding.json",
		"admission_actions_run_id: process.env.ADMISSION_ACTIONS_RUN_ID",
		"Prepare isolated quality output directory",
		"operation: quality",
		".github/actions/tayama-ci@v0.1.4",
		`version: "0.1.4"`,
		"admission-actions-run-id: ${{ inputs.admission_actions_run_id }}",
		"advisor-model: ${{ vars.TAYAMA_ADVISOR_MODEL }}",
		"quality-run-dir: ${{ runner.temp }}/tayama-review-evidence/runs/${{ inputs.admission_run_id }}",
		"quality-binding-file: ${{ runner.temp }}/tayama-quality-binding.json",
		"quality-output-dir: ${{ runner.temp }}/tayama-quality-output",
		"agent-runner: ${{ vars.TAYAMA_AGENT_RUNNER || 'codex' }}",
		"skill-home: ${{ runner.temp }}/tayama-agent-home",
		"runner-api-key: ${{ secrets.TAYAMA_RUNNER_API_KEY || secrets.CURSOR_API_KEY }}",
		"actions/github-script@v7",
		"actions/upload-artifact@v4",
		"name: ${{ inputs.release_draft_artifact }}",
		"path: ${{ runner.temp }}/tayama-quality-output",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("质量报告模板缺少 %q", required)
		}
	}
	for _, forbidden := range []string{
		"\n  pull_request_target:",
		".head_sha == $sha",
		"TAYAMA_HARNESS_QUALITY_SKILL_PATH",
		"agent_bin=\"$(command -v agent)\"",
		"--output-format text",
		"--model \"$TAYAMA_AGENT_MODEL\"",
		"sparse-checkout: ${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/harness-quality/SKILL.md",
		"cursor-home:",
		"cursor-api-key:",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("质量报告模板不能包含 %q", forbidden)
		}
	}
}

func TestTayamaAgentCIWorkflowCoversRepositoryChecks(t *testing.T) {
	body := githubActionFile(t, ".github/workflows/ci.yml")
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
		t.Fatalf("仓库 CI 工作流无法解析：%v", err)
	}
	for _, required := range []string{
		"pull_request:",
		"push:\n    branches: [main]",
		"workflow_call:",
		"permissions:\n  contents: read",
		"go-version: \"1.24.x\"",
		"node-version: \"20.x\"",
		"GOWORK=off go test -count=1 ./...",
		"node --test .github/actions/tayama-ci/tests/*.test.js",
		"bash -n scripts/*.sh .github/actions/tayama-ci/scripts/*.sh",
		"./scripts/package.sh",
		"./scripts/package.ps1",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("仓库 CI 缺少 %q", required)
		}
	}
	if strings.Contains(body, "pull_request_target") || strings.Contains(body, "CURSOR_API_KEY") {
		t.Fatal("普通仓库 CI 不能使用 pull_request_target 或模型密钥")
	}
}

func TestTayamaAgentReleaseRequiresRealRegressionAndVerification(t *testing.T) {
	body := githubActionFile(t, ".github/workflows/release.yml")
	var workflow struct {
		Jobs map[string]struct {
			Needs       any    `yaml:"needs"`
			Uses        string `yaml:"uses"`
			Environment string `yaml:"environment"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
		t.Fatalf("仓库发布工作流无法解析：%v", err)
	}
	if workflow.Jobs["checks"].Uses != "./.github/workflows/ci.yml" {
		t.Fatal("发布工作流必须复用仓库 CI")
	}
	for _, required := range []string{
		"workflow_dispatch:",
		"test \"$GITHUB_REF\" = \"refs/heads/main\"",
		"test \"$COMMIT_SHA\" = \"$GITHUB_SHA\"",
		"gh release view \"$BASELINE_TAG\"",
		"merge-base --is-ancestor \"$baseline_commit\" \"$COMMIT_SHA\"",
		"BUILD_VCS: \"true\"",
		"environment: tayama-agent-release",
		"agent_runner:",
		"default: codex",
		"- codex",
		"- cursor",
		"TAYAMA_RUNNER_API_KEY: ${{ secrets.TAYAMA_RUNNER_API_KEY || secrets.CURSOR_API_KEY }}",
		"Set TAYAMA_RUNNER_API_KEY in the tayama-agent-release Environment",
		"if: ${{ inputs.agent_runner == 'cursor' }}",
		"bash scripts/install-cursor-cli.sh",
		"if: ${{ inputs.agent_runner == 'codex' }}",
		"Install pinned Codex CLI",
		"TAYAMA_CODEX_CLI_VERSION: ${{ vars.TAYAMA_CODEX_CLI_VERSION }}",
		`npm install --global "@openai/codex@$TAYAMA_CODEX_CLI_VERSION"`,
		"Require fixed Harness Skill source",
		"TAYAMA_HARNESS_REF",
		"TAYAMA_HARNESS_SKILL_ROOT",
		"Check out trusted Harness Skills",
		"path: .tayama-harness",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/diagnosing-bugs",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/performance-toolkit",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/research",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/expert-reviewer",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/arch-review",
		"${{ vars.TAYAMA_HARNESS_SKILL_ROOT }}/security-audit",
		"test ! -L \"$checkout_root\"",
		"test \"$(realpath -e \"$checkout_root\")\" = \"$(realpath -e \"$GITHUB_WORKSPACE\")/.tayama-harness\"",
		"test \"$(realpath -e \"$skill_root\")\" = \"$(realpath -e \"$checkout_root\")/$TAYAMA_HARNESS_SKILL_ROOT\"",
		"test \"$(realpath -e \"$source\")\" = \"$(realpath -e \"$skill_root\")/$name\"",
		"find \"$source\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"cp -a -- \"$source\" \"$target\"",
		"find \"$target\" -mindepth 1 \\( -type l -o ! -type d ! -type f \\) -print -quit",
		"test -f \"$target/SKILL.md\"",
		"test ! -L \"$source\"",
		"rm -rf -- \"$checkout_root\"",
		"TAYAMA_SKILL_HOME: ${{ runner.temp }}/tayama-agent-home",
		"CURSOR_HOME: ${{ runner.temp }}/tayama-agent-home",
		"TAYAMA_AGENT_MODEL: ${{ vars.TAYAMA_AGENT_MODEL }}",
		"TAYAMA_AGENT_MODEL must pin one model",
		"advisor_model:",
		"TAYAMA_ADVISOR_MODEL: ${{ inputs.advisor_model || vars.TAYAMA_ADVISOR_MODEL }}",
		"TAYAMA_ADVISOR_MODEL must pin one model when configured",
		"baseline_supports_trusted_codex=false",
		"[ -f \"$baseline_root/scripts/runner-codex.sh\" ]",
		"-- 'tayama-runner/v1'",
		"-- 'codex-cli-jsonl'",
		"baseline_supports_trusted_codex=true",
		"runner=\"$GITHUB_WORKSPACE/scripts/runner-codex.sh\"",
		"[ \"$VARIANT\" = \"baseline\" ] &&",
		"baseline_supports_trusted_codex\" = \"false\"",
		"runner=\"$GITHUB_WORKSPACE/scripts/runner-codex-legacy.sh\"",
		`runner_args+=(--runner-arg "$TAYAMA_AGENT_MODEL")`,
		`runner_args+=(--runner-arg "$TAYAMA_ADVISOR_MODEL")`,
		"runner=\"$GITHUB_WORKSPACE/scripts/runner-cursor.sh\"",
		"runner-cursor-legacy.sh",
		"--output-format stream-json",
		"runner_args=(--runner-arg \"$runner\" \"${runner_args[@]}\")",
		"--history-dir \"$history\"",
		"--budget \"$BUDGET_USD\"",
		"--budget-tokens \"$BUDGET_TOKENS\"",
		".budget_tokens > 0 and .total_tokens > 0",
		"budget_tokens must be a positive integer",
		".budget_enforcement == \"post_case\"",
		"model_hash=\"$(printf '%s' \"$TAYAMA_AGENT_MODEL\" | sha256sum",
		".runtime.requested_model == $model",
		".runtime.requested_model_sha256 == $model_hash",
		".runtime.requested_advisor_model == $advisor_model",
		".runtime.requested_advisor_model_sha256 == $advisor_model_hash",
		"jq -e",
		".runs_per_case == 3",
		".environment.git_modified == false",
		"--version \"$VERSION\"",
		"--candidate \"${candidate[0]}\"",
		"--baseline \"${baseline[0]}\"",
		"--release-dir \"$releases\"",
		"sha256sum -c \"$seal\"",
		"gh release create \"$RELEASE_TAG\" dist/*",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("发布回归门禁缺少 %q", required)
		}
	}
	for _, forbidden := range []string{
		"pull_request_target",
		"diagnosing-bugs/SKILL.md",
		"performance-toolkit/SKILL.md",
		"--fixture-mode",
		"--model-outputs",
		"--repeats 1",
		"TAYAMA_AGENT_MODEL must pin one Cursor model",
		"TAYAMA_ADVISOR_MODEL must pin one Cursor model when configured",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("发布回归门禁不能包含 %q", forbidden)
		}
	}
}

func TestPinnedCursorInstallerAndPackageVCSContract(t *testing.T) {
	installer := githubActionFile(t, "scripts/install-cursor-cli.sh")
	for _, required := range []string{
		"CURSOR_CLI_VERSION=2026.12.23-045d656",
		"CURSOR_CLI_SHA256=a3e30342107d18925ec8f0caaddfdaea187ea05b7d8498259c34e3bbb5635094",
		"sha256sum -c -",
		"test -x \"$HOME/.local/bin/agent\"",
	} {
		if !strings.Contains(installer, required) {
			t.Fatalf("Cursor CLI 安装脚本缺少 %q", required)
		}
	}
	linux := githubActionFile(t, "scripts/package.sh")
	windows := githubActionFile(t, "scripts/package.ps1")
	if !strings.Contains(linux, "BUILD_VCS=${BUILD_VCS:-false}") ||
		!strings.Contains(linux, `-buildvcs="$BUILD_VCS"`) {
		t.Fatal("Linux 打包脚本没有保留可选的提交元数据注入")
	}
	if !strings.Contains(windows, `[string]$BuildVcs = "false"`) ||
		!strings.Contains(windows, `"-buildvcs=$BuildVcs"`) {
		t.Fatal("Windows 打包脚本没有保留可选的提交元数据注入")
	}
}
