package repocontext

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	contracts "tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/knowledge"
)

const packRef = "evidence/context/pack.json"

var (
	termPattern     = regexp.MustCompile(`[\p{L}\p{N}_]+`)
	testPathPattern = regexp.MustCompile(`(^|/)(test|tests|spec|__tests__)/|(_test|\.test|\.spec|_spec)\.[^.]+$`)
	keyBeginPattern = regexp.MustCompile(`(?i)-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY(?: BLOCK)?-----`)
	keyEndPattern   = regexp.MustCompile(`(?i)-----END (?:[A-Z0-9 ]+ )?PRIVATE KEY(?: BLOCK)?-----`)
	errStopWalk     = errors.New("stop repository context scan")

	ignoredDirectories = map[string]bool{
		".cache": true, ".git": true, ".hg": true, ".svn": true, ".tmp-validation": true,
		".venv": true, "build": true, "coverage": true, "dist": true, "node_modules": true,
		"runs": true, "target": true, "vendor": true, "venv": true,
	}
	binaryExtensions = map[string]bool{
		".a": true, ".bin": true, ".class": true, ".dll": true, ".dylib": true,
		".exe": true, ".gif": true, ".gz": true, ".ico": true, ".jar": true,
		".jpeg": true, ".jpg": true, ".mp3": true, ".mp4": true, ".o": true,
		".obj": true, ".pdf": true, ".png": true, ".so": true, ".tar": true,
		".wasm": true, ".webp": true, ".woff": true, ".woff2": true, ".zip": true,
	}
	stopTerms = map[string]bool{
		"and": true, "const": true, "def": true, "else": true, "false": true, "for": true,
		"from": true, "func": true, "function": true, "if": true, "import": true,
		"int": true, "let": true, "new": true, "nil": true, "null": true, "package": true,
		"return": true, "self": true, "src": true, "string": true, "test": true,
		"tests": true, "that": true, "the": true, "this": true, "true": true, "type": true,
		"var": true, "void": true, "with": true,
	}
)

type candidate struct {
	path         string
	kind         string
	reason       string
	matchedTerms []string
	hitLines     []int
	content      []byte
	identity     os.FileInfo
	sha256       string
	truncated    bool
	score        int
}

// Build produces a deterministic context pack without writing to disk.
func Build(ctx context.Context, root string, options Options) (Manifest, error) {
	limits := effectiveLimits(options.Limits)
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return Manifest{}, contracts.Errorf("无法定位上下文仓库：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(absoluteRoot, false)
	if err != nil {
		return Manifest{}, contracts.Errorf("无法打开上下文仓库：%v", err)
	}
	defer directory.Close()

	manifest := Manifest{
		SchemaVersion: SchemaVersion,
		QueryTerms:    []string{},
		Seeds:         []string{},
		Results:       []Result{},
		Warnings:      []string{},
		EvidenceRefs:  []string{packRef},
	}
	seedFiles, seedReasons, seedWarnings := resolveSeeds(
		directory, absoluteRoot, options.SeedFiles, limits,
	)
	manifest.Warnings = append(manifest.Warnings, seedWarnings...)

	loaded := map[string]candidate{}
	seenFiles := newFileIdentitySet()
	for _, name := range seedFiles {
		if err := ctx.Err(); err != nil {
			manifest.Warnings = append(manifest.Warnings, "上下文扫描在读取种子文件前终止："+err.Error())
			return finalizeManifest(manifest, nil, limits), nil
		}
		item, warnings, stop := readCandidate(
			directory, name, seedReasons[name], limits, &manifest.Stats,
		)
		manifest.Warnings = append(manifest.Warnings, warnings...)
		if item != nil {
			if seenFiles.has(item.identity) {
				continue
			}
			manifest.Seeds = append(manifest.Seeds, name)
			seenFiles.add(item.identity)
			loaded[name] = *item
		}
		if stop {
			return finalizeManifest(manifest, loaded, limits), nil
		}
	}

	seedContents := make([]string, 0, len(loaded))
	for _, name := range manifest.Seeds {
		if item, ok := loaded[name]; ok {
			seedContents = append(seedContents, string(item.content))
		}
	}
	terms := selectTerms(options.Query, manifest.Seeds, seedContents, limits)
	manifest.QueryTerms = terms
	termSet := make(map[string]bool, len(terms))
	for _, term := range terms {
		termSet[term] = true
	}

	for name, item := range loaded {
		scoreCandidate(&item, terms, termSet)
		loaded[name] = item
	}
	scanned := map[string]bool{}
	for name := range loaded {
		scanned[name] = true
	}
	stopReason := ""
	limitReason, walkErr := walkContextRepository(
		ctx, directory, limits, &manifest.Stats, &manifest.Warnings,
		func(current string, entry fs.DirEntry) error {
			if err := ctx.Err(); err != nil {
				stopReason = "上下文扫描达到截止时间：" + err.Error()
				return errStopWalk
			}
			if entry.Type()&os.ModeSymlink != 0 {
				manifest.Stats.SymlinksSkipped++
				return nil
			}
			if !entry.Type().IsRegular() {
				manifest.Stats.BinariesSkipped++
				return nil
			}
			name := filepath.ToSlash(current)
			if scanned[name] {
				return nil
			}
			entryInfo, infoErr := entry.Info()
			if infoErr != nil {
				manifest.Warnings = append(manifest.Warnings, "跳过无法读取元数据的路径："+name)
				scanned[name] = true
				return nil
			}
			if seenFiles.has(entryInfo) {
				scanned[name] = true
				return nil
			}
			if binaryExtensions[strings.ToLower(filepath.Ext(name))] {
				manifest.Stats.BinariesSkipped++
				scanned[name] = true
				return nil
			}
			if manifest.Stats.FilesRead >= limits.MaxFiles {
				stopReason = fmt.Sprintf("上下文扫描达到 %d 个文件上限", limits.MaxFiles)
				return errStopWalk
			}
			item, warnings, stop := readCandidate(
				directory, name, "", limits, &manifest.Stats,
			)
			manifest.Warnings = append(manifest.Warnings, warnings...)
			scanned[name] = true
			if item != nil {
				if seenFiles.has(item.identity) {
					scanned[name] = true
					return nil
				}
				seenFiles.add(item.identity)
				scoreCandidate(item, terms, termSet)
				if item.score > 0 {
					loaded[name] = *item
				}
			}
			if stop {
				stopReason = "上下文扫描达到字节上限或遇到无法读取的文件"
				return errStopWalk
			}
			return nil
		},
	)
	if limitReason != "" {
		stopReason = limitReason
	}
	if walkErr != nil && !errors.Is(walkErr, errStopWalk) {
		return Manifest{}, contracts.Errorf("无法扫描上下文仓库：%v", walkErr)
	}
	if stopReason != "" {
		manifest.Warnings = append(manifest.Warnings, stopReason)
	}
	return finalizeManifest(manifest, loaded, limits), nil
}

type contextWalkEntry struct {
	name  string
	entry fs.DirEntry
	root  bool
	limit bool
}

func walkContextRepository(
	ctx context.Context,
	root *os.Root,
	limits Limits,
	stats *Stats,
	warnings *[]string,
	visit func(string, fs.DirEntry) error,
) (string, error) {
	stack := []contextWalkEntry{{name: ".", root: true}}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if current.limit {
			return fmt.Sprintf("上下文扫描达到 %d 个条目上限", limits.MaxWalkEntries), nil
		}
		if err := ctx.Err(); err != nil {
			return "上下文扫描达到截止时间：" + err.Error(), nil
		}
		if stats.WalkEntries >= limits.MaxWalkEntries {
			return fmt.Sprintf("上下文扫描达到 %d 个条目上限", limits.MaxWalkEntries), nil
		}
		stats.WalkEntries++
		if !current.root && current.entry.Type()&os.ModeSymlink != 0 {
			if err := visit(current.name, current.entry); err != nil {
				return "", err
			}
			continue
		}
		if current.root || current.entry.IsDir() {
			if !current.root && ignoredDirectories[strings.ToLower(current.entry.Name())] {
				stats.IgnoredDirectories++
				continue
			}
			remaining := limits.MaxWalkEntries - stats.WalkEntries
			directory, err := root.Open(filepath.FromSlash(current.name))
			if err != nil {
				*warnings = append(*warnings, "跳过无法访问的路径："+current.name)
				continue
			}
			entries, readErr := directory.ReadDir(remaining + 1)
			closeErr := directory.Close()
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				*warnings = append(*warnings, "跳过无法读取的目录："+current.name)
				continue
			}
			if closeErr != nil {
				*warnings = append(*warnings, "关闭目录时发生错误："+current.name)
			}
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].Name() < entries[j].Name()
			})
			overflow := len(entries) > remaining
			if overflow {
				entries = entries[:remaining]
				stack = []contextWalkEntry{{limit: true}}
			}
			for index := len(entries) - 1; index >= 0; index-- {
				stack = append(stack, contextWalkEntry{
					name:  filepath.ToSlash(filepath.Join(current.name, entries[index].Name())),
					entry: entries[index],
				})
			}
			continue
		}
		if err := visit(current.name, current.entry); err != nil {
			return "", err
		}
	}
	return "", nil
}

func resolveSeeds(
	directory *os.Root,
	root string,
	raw []string,
	limits Limits,
) ([]string, map[string]string, []string) {
	ordered := []string{}
	reasons := map[string]string{}
	warnings := []string{}
	seenNames := map[string]bool{}
	seenFiles := newFileIdentitySet()
	add := func(name, reason string) bool {
		if seenNames[name] {
			return true
		}
		file, identity, err := contracts.InspectFileAtRoot(
			directory, filepath.FromSlash(name),
		)
		if file != nil {
			_ = file.Close()
		}
		if err != nil || file == nil ||
			identity == nil || !identity.Mode().IsRegular() {
			return false
		}
		if seenFiles.has(identity) {
			seenNames[name] = true
			return true
		}
		if len(ordered) >= limits.MaxSeeds {
			return false
		}
		seenNames[name] = true
		seenFiles.add(identity)
		reasons[name] = reason
		ordered = append(ordered, name)
		return true
	}
	for index, value := range raw {
		name, err := cleanRelative(value)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("忽略第 %d 个无效上下文种子", index+1))
			continue
		}
		if seenNames[name] {
			continue
		}
		before := len(ordered)
		if !add(name, "seed") {
			if before >= limits.MaxSeeds {
				warnings = append(warnings, fmt.Sprintf("上下文种子超过 %d 个，其余已忽略", limits.MaxSeeds))
				break
			}
			warnings = append(warnings, fmt.Sprintf("忽略第 %d 个无法读取的上下文种子", index+1))
		}
	}

	if _, _, err := contracts.ReadRegularFileWithin(root, "knowledge/map.yml", defaultMaxFileBytes); err == nil {
		docs, _, mapErr := knowledge.AffectedDocs(root, ordered)
		if mapErr != nil {
			warnings = append(warnings, "无法读取知识映射："+mapErr.Error())
		} else {
			for _, doc := range docs {
				if seenNames[doc] {
					continue
				}
				before := len(ordered)
				if !add(doc, "knowledge_map") {
					if before >= limits.MaxSeeds {
						warnings = append(warnings, fmt.Sprintf("知识映射文档超过 %d 个种子上限，其余已忽略", limits.MaxSeeds))
						break
					}
					warnings = append(warnings, "忽略无法读取的知识映射上下文文档")
				}
			}
		}
	}
	return ordered, reasons, warnings
}

func readCandidate(
	directory *os.Root,
	name, reason string,
	limits Limits,
	stats *Stats,
) (*candidate, []string, bool) {
	warnings := []string{}
	if stats.FilesRead >= limits.MaxFiles {
		warnings = append(warnings, fmt.Sprintf("上下文扫描达到 %d 个文件上限", limits.MaxFiles))
		return nil, warnings, true
	}
	remaining := limits.MaxScanBytes - stats.BytesScanned
	if remaining <= 0 {
		warnings = append(warnings, fmt.Sprintf("上下文扫描达到 %d 字节上限", limits.MaxScanBytes))
		return nil, warnings, true
	}
	readLimit := limits.MaxFileBytes
	if readLimit > remaining {
		readLimit = remaining
	}
	data, truncated, identity, err := contracts.ReadRegularFileAtRootWithInfo(
		directory, filepath.FromSlash(name), readLimit,
	)
	if err != nil {
		warnings = append(warnings, "跳过无法读取的上下文文件："+name)
		return nil, warnings, false
	}
	stats.FilesRead++
	stats.BytesScanned += int64(len(data))
	if bytes.IndexByte(data, 0) >= 0 {
		stats.BinariesSkipped++
		return nil, warnings, false
	}
	if truncated {
		warnings = append(warnings, "上下文文件达到读取上限，仅扫描前缀："+name)
	}
	content := []byte(redactContextContent(string(data)))
	item := candidate{
		path: name, kind: classify(name), reason: reason,
		content: content, identity: identity, sha256: hashBytes(data), truncated: truncated,
	}
	stop := stats.BytesScanned >= limits.MaxScanBytes
	if stop {
		warnings = append(warnings, fmt.Sprintf("上下文扫描达到 %d 字节上限", limits.MaxScanBytes))
	}
	return &item, warnings, stop
}

func scoreCandidate(item *candidate, terms []string, wanted map[string]bool) {
	content := strings.ToLower(string(item.content))
	pathTokens := tokenSet(strings.ReplaceAll(strings.ToLower(item.path), "\\", "/"))
	contentCounts := tokenCounts(content, wanted)
	score := 0
	matched := []string{}
	for _, term := range terms {
		matchedHere := false
		if pathTokens[term] {
			score += 4
			matchedHere = true
		}
		if count := contentCounts[term]; count > 0 {
			if count > 10 {
				count = 10
			}
			score += count * 2
			matchedHere = true
		}
		if matchedHere {
			matched = append(matched, term)
		}
	}
	item.score = score
	item.matchedTerms = matched
	if item.reason == "" {
		pathMatch := len(matched) > 0 && hasPathMatch(item.path, matched)
		switch {
		case pathMatch && len(matched) > 1:
			item.reason = "path_match+content_match"
		case pathMatch:
			item.reason = "path_match"
		default:
			item.reason = "content_match"
		}
	}
	lines := strings.Split(strings.ReplaceAll(string(item.content), "\r\n", "\n"), "\n")
	type rankedLine struct {
		number int
		score  int
	}
	ranked := []rankedLine{}
	for index, line := range lines {
		counts := tokenCounts(strings.ToLower(line), wanted)
		score := 0
		for _, count := range counts {
			score += count
		}
		if score > 0 {
			ranked = append(ranked, rankedLine{number: index + 1, score: score})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].number < ranked[j].number
	})
	if len(ranked) > 5 {
		ranked = ranked[:5]
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].number < ranked[j].number })
	for _, line := range ranked {
		item.hitLines = append(item.hitLines, line.number)
	}
}

func finalizeManifest(manifest Manifest, candidates map[string]candidate, limits Limits) Manifest {
	seedOrder := map[string]bool{}
	for _, seed := range manifest.Seeds {
		seedOrder[seed] = true
	}
	remaining := []candidate{}
	for name, item := range candidates {
		if !seedOrder[name] {
			remaining = append(remaining, item)
		}
	}
	sort.Slice(remaining, func(i, j int) bool {
		if remaining[i].score != remaining[j].score {
			return remaining[i].score > remaining[j].score
		}
		return remaining[i].path < remaining[j].path
	})
	ordered := make([]candidate, 0, len(candidates))
	for _, name := range manifest.Seeds {
		if item, ok := candidates[name]; ok {
			ordered = append(ordered, item)
		}
	}
	ordered = append(ordered, remaining...)
	if len(ordered) > limits.MaxResults {
		manifest.Warnings = append(manifest.Warnings, fmt.Sprintf("上下文结果超过 %d 个，其余已忽略", limits.MaxResults))
		ordered = ordered[:limits.MaxResults]
	}
	for index, item := range ordered {
		excerpt, excerptTruncated := renderExcerpt(
			item.path, item.reason, item.content, item.hitLines, limits.MaxExcerptBytes,
		)
		ref := contextRef(index, item.path)
		manifest.Results = append(manifest.Results, Result{
			Path: item.path, Kind: item.kind, Reason: item.reason,
			MatchedTerms: nonNilStrings(item.matchedTerms), HitLines: nonNilInts(item.hitLines),
			ContentSHA256: item.sha256, ExcerptSHA256: hashBytes(excerpt),
			EvidenceRef: ref, Truncated: item.truncated,
			ExcerptTruncated: excerptTruncated, excerpt: excerpt,
		})
		manifest.EvidenceRefs = append(manifest.EvidenceRefs, ref)
	}
	addSkipWarnings(&manifest)
	manifest.Warnings = uniqueStrings(manifest.Warnings)
	return manifest
}

func addSkipWarnings(manifest *Manifest) {
	if manifest.Stats.IgnoredDirectories > 0 {
		manifest.Warnings = append(manifest.Warnings,
			fmt.Sprintf("跳过 %d 个忽略目录", manifest.Stats.IgnoredDirectories))
	}
	if manifest.Stats.SymlinksSkipped > 0 {
		manifest.Warnings = append(manifest.Warnings,
			fmt.Sprintf("跳过 %d 个符号链接", manifest.Stats.SymlinksSkipped))
	}
	if manifest.Stats.BinariesSkipped > 0 {
		manifest.Warnings = append(manifest.Warnings,
			fmt.Sprintf("跳过 %d 个二进制或特殊文件", manifest.Stats.BinariesSkipped))
	}
}

func selectTerms(query string, seeds, contents []string, limits Limits) []string {
	query = truncateUTF8(contracts.RedactText(query), limits.MaxQueryBytes)
	ordered := []string{}
	seen := map[string]bool{}
	add := func(values []string) {
		for _, value := range values {
			if len(ordered) >= limits.MaxTerms {
				return
			}
			if !seen[value] && !stopTerms[value] {
				seen[value] = true
				ordered = append(ordered, value)
			}
		}
	}
	for _, seed := range seeds {
		add(extractTerms(seed))
	}
	add(extractTerms(query))
	for _, content := range contents {
		add(extractTerms(truncateUTF8(contracts.RedactText(content), 32<<10)))
	}
	return ordered
}

func extractTerms(text string) []string {
	values := termPattern.FindAllString(strings.ToLower(text), -1)
	result := []string{}
	for _, value := range values {
		if utf8.RuneCountInString(value) < 2 || allDigits(value) || stopTerms[value] {
			continue
		}
		result = append(result, value)
	}
	return result
}

func tokenCounts(text string, wanted map[string]bool) map[string]int {
	result := map[string]int{}
	for _, value := range termPattern.FindAllString(text, -1) {
		if wanted[value] {
			result[value]++
		}
	}
	return result
}

func tokenSet(text string) map[string]bool {
	result := map[string]bool{}
	for _, value := range termPattern.FindAllString(text, -1) {
		result[value] = true
	}
	return result
}

func hasPathMatch(name string, terms []string) bool {
	tokens := tokenSet(strings.ToLower(name))
	for _, term := range terms {
		if tokens[term] {
			return true
		}
	}
	return false
}

func renderExcerpt(
	name, reason string,
	content []byte,
	hits []int,
	limit int,
) ([]byte, bool) {
	contentText := redactContextContent(string(content))
	lines := strings.Split(strings.ReplaceAll(contentText, "\r\n", "\n"), "\n")
	ranges := [][2]int{}
	if len(hits) == 0 {
		high := len(lines)
		if high > 80 {
			high = 80
		}
		if high > 0 {
			ranges = append(ranges, [2]int{1, high})
		}
	} else {
		for _, line := range hits {
			low, high := line-2, line+2
			if low < 1 {
				low = 1
			}
			if high > len(lines) {
				high = len(lines)
			}
			if low <= high {
				ranges = append(ranges, [2]int{low, high})
			}
		}
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i][0] != ranges[j][0] {
			return ranges[i][0] < ranges[j][0]
		}
		return ranges[i][1] < ranges[j][1]
	})
	merged := ranges[:0]
	for _, current := range ranges {
		if len(merged) == 0 || current[0] > merged[len(merged)-1][1]+1 {
			merged = append(merged, current)
			continue
		}
		if current[1] > merged[len(merged)-1][1] {
			merged[len(merged)-1][1] = current[1]
		}
	}
	var body strings.Builder
	fmt.Fprintf(&body, "# %s\n# reason: %s\n", name, reason)
	truncated := false
	for _, span := range merged {
		for number := span[0]; number <= span[1]; number++ {
			safe := contracts.RedactText(lines[number-1])
			if int64(len(safe)) > 1024 {
				truncated = true
			}
			line := truncateUTF8(safe, 1024)
			fmt.Fprintf(&body, "%d|%s\n", number, line)
		}
	}
	text := contracts.RedactText(body.String())
	data := []byte(text)
	if len(data) <= limit {
		return data, truncated
	}
	truncated = true
	suffix := []byte("\n[truncated]\n")
	if limit <= len(suffix) {
		return []byte(truncateUTF8(text, int64(limit))), truncated
	}
	return append([]byte(truncateUTF8(text, int64(limit-len(suffix)))), suffix...), truncated
}

func redactContextContent(text string) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	lines := strings.Split(text, "\n")
	redactingKey := false
	for index, line := range lines {
		begin := keyBeginPattern.MatchString(line)
		end := keyEndPattern.MatchString(line)
		if redactingKey || begin {
			lines[index] = "[REDACTED PRIVATE KEY]"
		}
		if begin {
			redactingKey = true
		}
		if redactingKey && end {
			redactingKey = false
		}
	}
	return contracts.RedactText(strings.Join(lines, "\n"))
}

type fileIdentitySet struct {
	buckets map[string][]os.FileInfo
}

func newFileIdentitySet() *fileIdentitySet {
	return &fileIdentitySet{buckets: map[string][]os.FileInfo{}}
}

func (set *fileIdentitySet) signature(info os.FileInfo) string {
	return fmt.Sprintf(
		"%d|%d|%d",
		info.Size(), info.ModTime().UnixNano(), uint32(info.Mode()),
	)
}

func (set *fileIdentitySet) has(info os.FileInfo) bool {
	if set == nil || info == nil {
		return false
	}
	for _, existing := range set.buckets[set.signature(info)] {
		if os.SameFile(existing, info) {
			return true
		}
	}
	return false
}

func (set *fileIdentitySet) add(info os.FileInfo) {
	if set == nil || info == nil {
		return
	}
	signature := set.signature(info)
	set.buckets[signature] = append(set.buckets[signature], info)
}

func classify(name string) string {
	lower := strings.ToLower(filepath.ToSlash(name))
	base := path.Base(lower)
	switch {
	case strings.HasPrefix(lower, "knowledge/") || lower == "agents.md":
		return "knowledge"
	case testPathPattern.MatchString(lower):
		return "test"
	case base == "package.json" || base == "go.mod" || base == "cargo.toml" ||
		base == "pyproject.toml" || base == "pom.xml" || filepath.Ext(lower) == ".yaml" ||
		filepath.Ext(lower) == ".yml" || filepath.Ext(lower) == ".json" ||
		filepath.Ext(lower) == ".toml" || filepath.Ext(lower) == ".ini":
		return "config"
	case filepath.Ext(lower) == ".md" || filepath.Ext(lower) == ".txt":
		return "doc"
	default:
		return "code"
	}
}

func cleanRelative(raw string) (string, error) {
	text := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if text == "" || strings.IndexByte(text, 0) >= 0 {
		return "", contracts.Errorf("路径无效")
	}
	native := filepath.FromSlash(text)
	if filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", contracts.Errorf("路径必须位于业务仓内")
	}
	clean := filepath.ToSlash(filepath.Clean(native))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", contracts.Errorf("路径越界")
	}
	return clean, nil
}

func contextRef(index int, name string) string {
	base := filepath.Base(name)
	var slug strings.Builder
	for _, character := range strings.ToLower(base) {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' {
			slug.WriteRune(character)
		} else if slug.Len() > 0 {
			slug.WriteByte('-')
		}
		if slug.Len() >= 32 {
			break
		}
	}
	value := strings.Trim(slug.String(), "-")
	if value == "" {
		value = "file"
	}
	return fmt.Sprintf("evidence/context/%02d-%s-%s.txt",
		index+1, value, hashBytes([]byte(name))[:8])
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func truncateUTF8(text string, limit int64) string {
	if int64(len(text)) <= limit {
		return text
	}
	data := []byte(text[:limit])
	for len(data) > 0 && !utf8.Valid(data) {
		data = data[:len(data)-1]
	}
	return string(data)
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func nonNilInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}

func allDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return value != ""
}
