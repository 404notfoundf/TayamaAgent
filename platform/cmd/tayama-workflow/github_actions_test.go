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
		"upload-artifact", "artifact-name", "retention-days",
		"gate-run-id", "agent-runner", "agent-runner-args", "agent-skill-file",
		"harness-skill-file", "cursor-home", "cursor-api-key", "agent-timeout-seconds",
		"signoff-by", "release-draft-path", "release-draft-root",
	} {
		if _, ok := metadata.Inputs[input]; !ok {
			t.Fatalf("Action 缺少输入 %s", input)
		}
	}
	for _, output := range []string{
		"workflow-id", "gate-run-id", "gate-status", "ready-for-agent",
		"handoff-path", "gate-result-path", "gate-run-dir", "review-outcome", "artifact-name",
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
	for _, required := range []string{
		"pull_request:",
		"permissions:\n  contents: read",
		"fetch-depth: 0",
		"persist-credentials: false",
		".github/actions/tayama-ci@v0.1.3",
		"baseline: ${{ github.event.pull_request.base.sha }}",
		"registry-ref: ${{ github.event.pull_request.base.sha }}",
		"protected final Agent review workflow",
		"artifact-name: tayama-admission-",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("调用模板缺少 %q", required)
		}
	}
	if strings.Contains(body, "pull_request_target") {
		t.Fatal("调用模板不能使用 pull_request_target")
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
		!strings.Contains(linux, `chmod 755 "$runner"`) {
		t.Fatal("Linux Action 安装脚本没有固定 Cursor runner 并赋予执行权限")
	}
	if !strings.Contains(windows, "runner-cursor.ps1") ||
		!strings.Contains(windows, "ReparsePoint") {
		t.Fatal("Windows Action 安装脚本没有验证 Cursor runner")
	}
}

func TestGitHubActionsFinalReviewUsesProtectedWorkflowRun(t *testing.T) {
	body := githubActionFile(t, "platform/templates/github-actions/tayama-review.yml")
	for _, required := range []string{
		"workflow_run:",
		"workflows: [Tayama admission]",
		"github.event.workflow_run.conclusion == 'success'",
		"github.event.workflow_run.head_repository.full_name == github.repository",
		"environment: tayama-agent-review",
		"statuses: write",
		"operation: review",
		"secrets.CURSOR_API_KEY",
		"context: \"tayama/gate\"",
		"github-script@v7",
		"tayama-admission-${{ github.event.workflow_run.id }}",
		"github-token: ${{ github.token }}\n          path: runs",
		"Harness reviewer Skill",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("最终审查模板缺少 %q", required)
		}
	}
	if strings.Contains(body, "pull_request_target") {
		t.Fatal("最终审查模板不能使用 pull_request_target")
	}
}

func TestGitHubActionsReleaseUsesProtectedManualFlow(t *testing.T) {
	body := githubActionFile(t, "platform/templates/github-actions/tayama-release.yml")
	for _, required := range []string{
		"workflow_dispatch:",
		"permissions:\n  actions: read\n  contents: write",
		"environment: tayama-release",
		"operation: release",
		"gate-run-id: ${{ inputs.admission_run_id }}",
		"signoff-by: ${{ inputs.signoff_by }}",
		"name: ${{ inputs.release_draft_artifact }}",
		"run-id: ${{ inputs.release_draft_run_id }}",
		"path: runs/${{ inputs.admission_run_id }}",
		"release-draft-path: ${{ runner.temp }}/tayama-release-draft/${{ inputs.release_draft_path }}",
		"TAYAMA_HARNESS_QUALITY_SKILL_PATH",
		"cursor-home: ${{ runner.temp }}/tayama-quality-home",
		"rm -rf \"$GITHUB_WORKSPACE/.tayama-harness\"",
		"gh release create",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("发布模板缺少 %q", required)
		}
	}
	if strings.Contains(body, "pull_request_target") {
		t.Fatal("发布模板不能使用 pull_request_target")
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
		"permissions:\n  actions: read\n  contents: read",
		"environment: tayama-agent-review",
		"test \"$(git rev-parse HEAD)\" = \"$COMMIT_SHA\"",
		"path: ${{ runner.temp }}/tayama-review-evidence/runs/${{ inputs.admission_run_id }}",
		"final review evidence for ${process.env.ADMISSION_RUN_ID} is not PASS",
		"repository: ${{ vars.TAYAMA_HARNESS_REPOSITORY }}",
		"ref: ${{ vars.TAYAMA_HARNESS_REF }}",
		"sparse-checkout: ${{ vars.TAYAMA_HARNESS_QUALITY_SKILL_PATH }}",
		"test ! -L \"$source\"",
		"rm -rf \"$GITHUB_WORKSPACE/.tayama-harness\"",
		"secrets.CURSOR_API_KEY",
		"actions/github-script@v7",
		"release-draft.json must contain only harness_calls",
		"harness-quality name or version does not match the trusted Skill",
		"artifact exceeds 64 KiB",
		"actions/upload-artifact@v4",
		"name: ${{ inputs.release_draft_artifact }}",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("质量报告模板缺少 %q", required)
		}
	}
	if strings.Contains(body, "pull_request_target") {
		t.Fatal("质量报告模板不能使用 pull_request_target")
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
		"secrets.CURSOR_API_KEY",
		"bash scripts/install-cursor-cli.sh",
		"--history-dir \"$history\"",
		"--budget \"$BUDGET_USD\"",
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
		"--fixture-mode",
		"--model-outputs",
		"--repeats 1",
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
