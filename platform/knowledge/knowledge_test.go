package knowledge

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitProposalRequiresReviewAndCanBeApplied(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "README.md", "# Billing\n\n计算并保存账单。\n")
	writeTestFile(t, repo, "AGENTS.md", "# Agent\n\n保留现有规则。\n")
	writeTestFile(t, repo, "src/billing/README.md", "# Billing module\n\n负责账单计算和持久化。\n")
	writeTestFile(t, repo, "src/billing/service.go", "package billing\n")

	result, err := Init(repo)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionInit || result.Decision != DecisionUpdate ||
		result.Status != "NEEDS_HUMAN" || len(result.Changes) == 0 ||
		!strings.Contains(result.ProposedPatch, "knowledge/README.md") ||
		!strings.Contains(result.ProposedPatch, "AGENTS.md") {
		t.Fatalf("初始化候选不完整：%+v", result)
	}
	if _, err := os.Stat(filepath.Join(repo, "knowledge")); !os.IsNotExist(err) {
		t.Fatal("预演不能直接创建 knowledge 目录")
	}
	applied, err := Apply(repo, result)
	if err != nil {
		t.Fatal(err)
	}
	if applied.Status != "PASS" || len(applied.Applied) == 0 {
		t.Fatalf("应用结果不正确：%+v", applied)
	}
	agents := readTestFile(t, repo, "AGENTS.md")
	if !strings.Contains(agents, "保留现有规则") || !strings.Contains(agents, "knowledge/README.md") {
		t.Fatalf("AGENTS.md 未保留原内容或缺少知识入口：%s", agents)
	}
	docs, _, err := AffectedDocs(repo, []string{"src/billing/service.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0] != "knowledge/modules/src-billing.md" {
		t.Fatalf("基线 map 未匹配模块：%v", docs)
	}
	health, err := Health(repo)
	if err != nil {
		t.Fatal(err)
	}
	if health.Status != "NEEDS_HUMAN" || !hasConflict(health, "draft_knowledge") {
		t.Fatalf("新建草案应要求负责人确认：%+v", health)
	}
	markdownFiles := []string{
		"knowledge/docs/architecture.md",
		"knowledge/modules/src-billing.md",
	}
	for _, name := range markdownFiles {
		body := strings.ReplaceAll(readTestFile(t, repo, name), "status: draft", "status: verified")
		writeTestFile(t, repo, name, body)
	}
	health, err = Health(repo)
	if err != nil {
		t.Fatal(err)
	}
	if health.Status != "PASS" || len(health.Conflicts) != 0 {
		t.Fatalf("确认后的基线健康检查应通过：%+v", health)
	}
}

func TestApplyRejectsStaleProposal(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "README.md", "# Demo\n\nDemo project.\n")
	writeTestFile(t, repo, "AGENTS.md", "# Agent\n")
	result, err := Init(repo)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, repo, "AGENTS.md", "# Agent\n\nchanged after proposal\n")
	if _, err := Apply(repo, result); err == nil || !strings.Contains(err.Error(), "已经变化") {
		t.Fatalf("过期候选应拒绝应用：%v", err)
	}
}

func TestSyncMapsCodeToDocsAndAppliesCandidate(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/core/service.go", "package core\n\nconst Version = 1\n")
	writeTestFile(t, repo, "knowledge/map.yml", `version: 1
rules:
  - paths: ["src/**"]
    docs: ["knowledge/modules/core.md"]
`)
	writeTestFile(t, repo, "knowledge/modules/core.md", "# Core\n\n旧说明。\n")
	initGitRepo(t, repo)
	writeTestFile(t, repo, "src/core/service.go", "package core\n\nconst Version = 2\n")

	result, err := Sync(repo, "HEAD", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != DecisionNeedsHuman || len(result.AffectedDocs) != 1 ||
		result.AffectedDocs[0] != "knowledge/modules/core.md" {
		t.Fatalf("代码同步未定位受影响文档：%+v", result)
	}
	proposal := &Proposal{
		Action: ActionSync,
		Changes: []Change{{
			Path: "knowledge/modules/core.md", Content: "# Core\n\n服务版本常量已更新。\n",
		}},
	}
	result, err = Sync(repo, "HEAD", proposal)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != DecisionUpdate || len(result.Changes) != 1 ||
		result.Changes[0].BeforeSHA256 == "" || result.ProposedPatch == "" ||
		result.BaselineCommit == "" || result.CodeFingerprint == "" {
		t.Fatalf("同步候选未生成：%+v", result)
	}
	fingerprint := result.CodeFingerprint
	if _, err := Apply(repo, result); err != nil {
		t.Fatal(err)
	}
	after, err := Sync(repo, "HEAD", nil)
	if err != nil {
		t.Fatal(err)
	}
	if after.CodeFingerprint != fingerprint {
		t.Fatalf("知识写回不应改变源码快照指纹：%s != %s", after.CodeFingerprint, fingerprint)
	}
	doc := readTestFile(t, repo, "knowledge/modules/core.md")
	if !strings.Contains(doc, "服务版本常量已更新") {
		t.Fatalf("知识文档未更新：%s", doc)
	}
	code := readTestFile(t, repo, "src/core/service.go")
	if !strings.Contains(code, "Version = 2") {
		t.Fatal("知识写回不能修改业务代码")
	}
}

func TestApplyRejectsPatchThatDoesNotMatchChanges(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "knowledge/modules/core.md", "# Core\n\n旧说明。\n")
	result := Result{
		SchemaVersion: SchemaVersion,
		Action:        ActionInit,
		Decision:      DecisionUpdate,
		ProposedPatch: "伪造的 patch",
		Changes: []Change{{
			Path:         "knowledge/modules/core.md",
			Content:      "# Core\n\n新说明。\n",
			BeforeSHA256: digestText(normalizeNewlines("# Core\n\n旧说明。\n")),
			AfterSHA256:  digestText(normalizeNewlines("# Core\n\n新说明。\n")),
		}},
	}
	if _, err := Apply(repo, result); err == nil || !strings.Contains(err.Error(), "proposed_patch") {
		t.Fatalf("patch 与 changes 不一致时必须拒绝：%v", err)
	}
	if got := readTestFile(t, repo, "knowledge/modules/core.md"); !strings.Contains(got, "旧说明") {
		t.Fatalf("拒绝候选后不能写入目标文件：%q", got)
	}
}

func TestDistillValidatesEvidenceAndPreventsDuplicateWriteback(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/billing.py", "ROUNDING = 'half-up'\n")
	writeTestFile(t, repo, "knowledge/topics/README.md", "# Topics\n")
	session := filepath.Join(t.TempDir(), "session.md")
	if err := os.WriteFile(session, []byte("user: 如何处理尾差？\nassistant: 已确认为四舍五入。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proposal := &Proposal{
		Action: ActionDistill,
		Conclusions: []Conclusion{{
			Topic: "billing-rounding", Statement: "账单金额四舍五入到两位小数。",
			Evidence: []string{"session#L2", "src/billing.py#L1"},
		}},
		Changes: []Change{{
			Path:    "knowledge/topics/billing-rounding.md",
			Content: "---\nstatus: verified\n---\n\n# 账单舍入\n\n账单金额四舍五入到两位小数。\n",
		}},
	}
	result, err := Distill(repo, session, proposal)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != DecisionUpdate || len(result.Changes) != 1 ||
		len(result.Evidence) < 3 || hasConflict(result, "invalid_evidence") {
		t.Fatalf("对话回写候选不正确：%+v", result)
	}
	if _, err := Apply(repo, result); err != nil {
		t.Fatal(err)
	}
	duplicate := &Proposal{
		Action:      ActionDistill,
		Conclusions: proposal.Conclusions,
		Changes: []Change{{
			Path:    "knowledge/topics/billing-rounding.md",
			Content: "---\nstatus: verified\n---\n\n# 账单舍入\n\n账单金额四舍五入到两位小数。\n",
		}},
	}
	result, err = Distill(repo, session, duplicate)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != DecisionNeedsHuman || !hasConflict(result, "duplicate_existing") {
		t.Fatalf("重复结论不能再次写回：%+v", result)
	}
	invalid := &Proposal{
		Action: ActionDistill,
		Conclusions: []Conclusion{{
			Topic: "bad", Statement: "没有证据的结论", Evidence: []string{"session#L99"},
		}},
		Changes: []Change{{
			Path: "knowledge/topics/bad.md", Content: "# Bad\n\n没有证据的结论\n",
		}},
	}
	result, err = Distill(repo, session, invalid)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != DecisionNeedsHuman || !hasConflict(result, "invalid_evidence") {
		t.Fatalf("无效证据必须阻断：%+v", result)
	}
}

func TestHealthFindsBrokenLinksDuplicatesAndDrafts(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "AGENTS.md", "# Agent\n")
	writeTestFile(t, repo, "knowledge/README.md", "# Knowledge\n")
	writeTestFile(t, repo, "knowledge/map.yml", "version: 1\nrules: []\n")
	writeTestFile(t, repo, "knowledge/docs/architecture.md",
		"---\nstatus: verified\n---\n\n# Architecture\n")
	body := "---\nstatus: draft\n---\n\n# Topic\n\n## Rule\n\n## Rule\n\n[missing](missing.md)\n"
	writeTestFile(t, repo, "knowledge/topics/one.md", body)
	writeTestFile(t, repo, "knowledge/topics/two.md", body)
	result, err := Health(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"draft_knowledge", "duplicate_heading", "broken_link", "duplicate_document"} {
		if !hasConflict(result, code) {
			t.Fatalf("健康检查缺少 %s：%+v", code, result.Conflicts)
		}
	}
}

func TestKnowledgePathsRejectDirectorySymlinksInsideRepository(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "README.md", "# Root\n")
	writeTestFile(t, repo, "AGENTS.md", "# Agent\n")
	writeTestFile(t, repo, "knowledge/README.md", "# Knowledge\n")
	writeTestFile(t, repo, "knowledge/map.yml", "version: 1\nrules: []\n")
	writeTestFile(t, repo, "knowledge/docs/architecture.md", "# Architecture\n")
	link := filepath.Join(repo, "knowledge", "escape")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	health, err := Health(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !hasConflict(health, "unsafe_file") {
		t.Fatalf("健康检查必须报告目录符号链接：%+v", health.Conflicts)
	}
	content := "# Escaped\n"
	result := Result{
		SchemaVersion: SchemaVersion,
		Action:        ActionInit,
		Decision:      DecisionUpdate,
		Changes: []Change{{
			Path:        "knowledge/escape/README.md",
			Content:     content,
			AfterSHA256: digestText(normalizeNewlines(content)),
		}},
	}
	if _, err := Apply(repo, result); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("知识写回不能穿过仓库内目录符号链接：%v", err)
	}
	if got := readTestFile(t, repo, "README.md"); got != "# Root\n" {
		t.Fatalf("不应写到符号链接指向的仓库根目录：%q", got)
	}
}

func TestHealthRejectsOversizedKnowledgeFile(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "README.md", "# Root\n")
	writeTestFile(t, repo, "AGENTS.md", "# Agent\n")
	writeTestFile(t, repo, "knowledge/README.md", "# Knowledge\n")
	writeTestFile(t, repo, "knowledge/map.yml", "version: 1\nrules: []\n")
	writeTestFile(t, repo, "knowledge/docs/architecture.md", "# Architecture\n")
	path := filepath.Join(repo, "knowledge", "oversized.md")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxKnowledgeFileBytes+1); err != nil {
		t.Fatal(err)
	}
	result, err := Health(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !hasConflict(result, "read_failed") {
		t.Fatalf("健康检查应拒绝超限知识文件：%+v", result.Conflicts)
	}
}

func hasConflict(result Result, code string) bool {
	for _, conflict := range result.Conflicts {
		if conflict.Code == code {
			return true
		}
	}
	return false
}

func writeTestFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func initGitRepo(t *testing.T, repo string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
			"commit", "-q", "-m", "base"},
	} {
		command := exec.Command("git", args...)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
}
