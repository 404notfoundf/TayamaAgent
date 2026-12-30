package repocontext

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func writeRepositoryFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contextRepository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeRepositoryFile(t, root, "src/price.py", `
discount_limit = "percent"
def calculate_discount(amount, percent):
    return amount * percent / 100
`)
	writeRepositoryFile(t, root, "src/order.py", `
from price import calculate_discount
def order_total(amount):
    return amount - calculate_discount(amount, 10)
`)
	writeRepositoryFile(t, root, "tests/test_price.py", `
from price import calculate_discount
assert calculate_discount(100, 10) == 10
`)
	writeRepositoryFile(t, root, "package.json", `{"discount_limit":"percent"}`)
	writeRepositoryFile(t, root, "knowledge/map.yml", `version: 1
rules:
  - paths: ["src/price.py"]
    docs: ["knowledge/modules/pricing.md"]
`)
	writeRepositoryFile(t, root, "knowledge/modules/pricing.md",
		"# Pricing\n\ncalculate_discount converts percentage values.\n")
	writeRepositoryFile(t, root, "node_modules/pkg/price.js", "calculate_discount\n")
	writeRepositoryFile(t, root, "image.png", "\x00calculate_discount")
	return root
}

func TestBuildAndWriteCreatesBoundedContextEvidence(t *testing.T) {
	root := contextRepository(t)
	writeRepositoryFile(t, root, "src/secret.py", `api_key = "source-secret-value"`+"\ncalculate_discount\n")
	outside := filepath.Join(t.TempDir(), "outside.py")
	if err := os.WriteFile(outside, []byte("calculate_discount\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkMade := os.Symlink(outside, filepath.Join(root, "linked.py")) == nil
	outsideDirectory := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(outsideDirectory, "outside.py"),
		[]byte("calculate_discount discount_limit\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	directorySymlinkMade := os.Symlink(outsideDirectory, filepath.Join(root, "linked-directory")) == nil

	run, err := agentruntime.CreateRun(root, "diagnose", map[string]any{"symptom": "discount failed"})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := BuildAndWrite(context.Background(), root, run, Options{
		SeedFiles: []string{"src/price.py"},
		Query:     "calculate_discount discount_limit",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("上下文证据未进入完整性清单：%v", err)
	}
	if len(manifest.Results) < 5 {
		t.Fatalf("上下文结果不足：%+v", manifest.Results)
	}
	paths := map[string]Result{}
	for _, item := range manifest.Results {
		paths[item.Path] = item
	}
	for _, expected := range []string{
		"src/price.py", "knowledge/modules/pricing.md", "src/order.py",
		"tests/test_price.py", "package.json",
	} {
		if _, ok := paths[expected]; !ok {
			t.Fatalf("缺少相关上下文 %s：%+v", expected, manifest.Results)
		}
	}
	if paths["knowledge/modules/pricing.md"].Reason != "knowledge_map" {
		t.Fatalf("知识映射原因不正确：%+v", paths["knowledge/modules/pricing.md"])
	}
	if _, ok := paths["node_modules/pkg/price.js"]; ok {
		t.Fatal("忽略目录进入了上下文")
	}
	if symlinkMade {
		if _, ok := paths["linked.py"]; ok {
			t.Fatal("符号链接进入了上下文")
		}
	}
	if directorySymlinkMade {
		if _, ok := paths["linked-directory/outside.py"]; ok {
			t.Fatal("目录符号链接进入了上下文")
		}
	}
	body, err := os.ReadFile(filepath.Join(run.Path, filepath.FromSlash(paths["src/secret.py"].EvidenceRef)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "source-secret-value") || !strings.Contains(string(body), "[REDACTED]") {
		t.Fatalf("上下文摘录未脱敏：%s", body)
	}
	pack, err := contracts.ReadObject(filepath.Join(run.Path, "evidence", "context", "pack.json"))
	if err != nil {
		t.Fatal(err)
	}
	if contracts.IntValue(pack["schema_version"]) != SchemaVersion {
		t.Fatalf("上下文清单版本不正确：%v", pack)
	}
}

func TestBuildIsDeterministicAndHonorsLimits(t *testing.T) {
	root := contextRepository(t)
	options := Options{
		SeedFiles: []string{"src/price.py"},
		Query:     "calculate_discount",
	}
	first, err := Build(context.Background(), root, options)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Build(context.Background(), root, options)
	if err != nil {
		t.Fatal(err)
	}
	firstBody, _ := json.Marshal(first)
	secondBody, _ := json.Marshal(second)
	if string(firstBody) != string(secondBody) {
		t.Fatalf("相同输入生成了不同上下文包\n%s\n%s", firstBody, secondBody)
	}

	limited, err := Build(context.Background(), root, Options{
		SeedFiles: []string{"src/price.py"},
		Query:     "calculate_discount",
		Limits: Limits{
			MaxResults:      1,
			MaxFiles:        1,
			MaxExcerptBytes: 96,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Results) != 1 {
		t.Fatalf("结果上限未生效：%d", len(limited.Results))
	}
	if limited.Stats.FilesRead > 1 {
		t.Fatalf("文件上限未生效：%+v", limited.Stats)
	}
	if len(limited.Warnings) == 0 {
		t.Fatal("超过限制时必须写 warning")
	}
	if len(limited.Results[0].excerpt) > 96 {
		t.Fatalf("摘录超过大小上限：%d", len(limited.Results[0].excerpt))
	}
}

func TestQueryTermsRedactSeedCredentials(t *testing.T) {
	terms := selectTerms(
		"",
		nil,
		[]string{`api_key = "source-secret-value"` + "\ncalculate_discount"},
		effectiveLimits(Limits{}),
	)
	joined := strings.Join(terms, ",")
	if strings.Contains(joined, "source") || strings.Contains(joined, "value") ||
		strings.Contains(joined, "secret") {
		t.Fatalf("种子凭据进入了查询词：%v", terms)
	}
	if !strings.Contains(joined, "calculate_discount") {
		t.Fatalf("脱敏后丢失正常查询词：%v", terms)
	}

	boundary := strings.Repeat("padding ", 4090) +
		`password="` + strings.Repeat("s", 256) + `"`
	terms = selectTerms("", nil, []string{boundary}, effectiveLimits(Limits{}))
	for _, term := range terms {
		if strings.Contains(term, strings.Repeat("s", 16)) {
			t.Fatalf("截断边界的凭据进入了查询词：%v", terms)
		}
	}
}

func TestRenderExcerptRedactsBeforeTruncation(t *testing.T) {
	line := strings.Repeat("padding ", 4090) +
		`password="` + strings.Repeat("s", 256) + `"`
	excerpt, _ := renderExcerpt(
		"secret.txt", "seed", []byte(line), []int{1}, 16<<10,
	)
	if strings.Contains(string(excerpt), strings.Repeat("s", 16)) {
		t.Fatalf("截断边界的凭据进入了上下文摘录：%s", excerpt)
	}
}

func TestRenderExcerptRedactsMultilineKeyOutsideMarkers(t *testing.T) {
	lines := []string{
		"before",
		"-----BEGIN PRIVATE KEY-----",
		"SECRETKEYDATA_ALPHA",
		"SECRETKEYDATA_BETA",
		"-----END PRIVATE KEY-----",
	}
	excerpt, _ := renderExcerpt(
		"key.txt", "content_match", []byte(strings.Join(lines, "\n")), []int{3}, 16<<10,
	)
	if strings.Contains(string(excerpt), "SECRETKEYDATA") ||
		!strings.Contains(string(excerpt), "[REDACTED PRIVATE KEY]") {
		t.Fatalf("未命中私钥边界的摘录泄露了内容：%s", excerpt)
	}
}

func TestRenderExcerptMergesOverlappingRanges(t *testing.T) {
	lines := strings.Repeat("target\n", 6)
	excerpt, _ := renderExcerpt(
		"hits.txt", "content_match", []byte(lines), []int{1, 2, 3, 4, 5}, 16<<10,
	)
	if strings.Count(string(excerpt), "1|target") != 1 ||
		!strings.Contains(string(excerpt), "6|target") {
		t.Fatalf("重叠命中范围未合并或挤掉后续行：%s", excerpt)
	}
}

func TestBuildDeduplicatesHardLinkedAliases(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, "config.txt", "needle\n")
	if err := os.Link(
		filepath.Join(root, "config.txt"), filepath.Join(root, "alias.txt"),
	); err != nil {
		t.Skipf("当前文件系统不支持硬链接：%v", err)
	}
	manifest, err := Build(context.Background(), root, Options{
		SeedFiles: []string{"alias.txt"},
		Query:     "needle",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Results) != 1 || manifest.Stats.FilesRead != 1 {
		t.Fatalf("同一文件的大小写或硬链接别名被重复读取：%+v", manifest)
	}
}

func TestBuildDeduplicatesAliasedSeedsBeforeQuota(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, "config.txt", "needle\n")
	writeRepositoryFile(t, root, "other.txt", "needle\n")
	if err := os.Link(
		filepath.Join(root, "config.txt"), filepath.Join(root, "alias.txt"),
	); err != nil {
		t.Skipf("当前文件系统不支持硬链接：%v", err)
	}
	manifest, err := Build(context.Background(), root, Options{
		SeedFiles: []string{"alias.txt", "config.txt", "other.txt"},
		Query:     "needle",
		Limits:    Limits{MaxSeeds: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Results) != 2 || manifest.Stats.FilesRead != 2 ||
		len(manifest.Seeds) != 2 {
		t.Fatalf("同一文件的种子别名在配额前没有去重：%+v", manifest)
	}
}

func TestBuildMarksTruncatedExcerpt(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, "long.txt", strings.Repeat("x", 2048)+"\n")
	manifest, err := Build(context.Background(), root, Options{
		SeedFiles: []string{"long.txt"},
		Query:     "long",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Results) != 1 || !manifest.Results[0].ExcerptTruncated {
		t.Fatalf("单行摘录截断未写入元数据：%+v", manifest.Results)
	}
}

func TestBuildStopsOversizedDirectoryWithoutEnumeratingItAll(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		writeRepositoryFile(t, root, name, "target\n")
	}
	manifest, err := Build(context.Background(), root, Options{
		Query:  "target",
		Limits: Limits{MaxWalkEntries: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Stats.WalkEntries > 2 ||
		!strings.Contains(strings.Join(manifest.Warnings, "；"), "条目上限") {
		t.Fatalf("目录遍历没有按条目上限收缩：%+v", manifest)
	}
}
