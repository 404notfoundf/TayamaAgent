package gate

import (
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
)

var (
	sourceExtensions = map[string]bool{
		".go": true, ".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
		".java": true, ".kt": true, ".kts": true, ".cs": true, ".rb": true, ".php": true,
		".rs": true, ".c": true, ".cc": true, ".cpp": true, ".h": true, ".hpp": true,
		".swift": true, ".vue": true, ".svelte": true,
	}
	inlineTests = regexp.MustCompile(`(?m)^\s*#\[(?:test|cfg\s*\(\s*test\s*\))\]`)
)

func relatedTestGap(workspace string, files []string) string {
	testFiles := map[string][]string{}
	_ = filepath.WalkDir(workspace, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".venv", "node_modules", "vendor", "runs":
				return filepath.SkipDir
			}
			return nil
		}
		relative, err := filepath.Rel(workspace, current)
		if err != nil {
			return nil
		}
		name := filepath.ToSlash(relative)
		if testPath.MatchString(name) {
			testFiles[strings.ToLower(path.Base(name))] = append(
				testFiles[strings.ToLower(path.Base(name))], name,
			)
		}
		return nil
	})
	gaps := []string{}
	for _, name := range files {
		name = path.Clean(filepath.ToSlash(name))
		extension := strings.ToLower(path.Ext(name))
		if !sourceExtensions[extension] || testPath.MatchString(name) {
			continue
		}
		stem := strings.TrimSuffix(path.Base(name), path.Ext(name))
		candidates := testNameCandidates(stem, extension)
		matched := false
		for _, candidate := range candidates {
			paths := testFiles[strings.ToLower(candidate)]
			if extension == ".go" {
				for _, testPath := range paths {
					if path.Dir(testPath) == path.Dir(name) {
						matched = true
						break
					}
				}
			} else if len(paths) > 0 {
				matched = true
			}
			if matched {
				break
			}
		}
		if !matched && extension == ".rs" {
			body, truncated, err := contracts.ReadRegularFileWithin(
				workspace, filepath.ToSlash(name), maxSourceFileBytes,
			)
			matched = err == nil && !truncated && inlineTests.Match(body)
		}
		if !matched {
			if len(candidates) == 0 {
				gaps = append(gaps, "无法自动确定 "+name+" 的对应测试")
			} else {
				gaps = append(gaps, "未找到 "+name+" 的对应测试")
			}
		}
	}
	sort.Strings(gaps)
	return strings.Join(gaps, "；")
}

func testNameCandidates(stem, extension string) []string {
	switch extension {
	case ".go":
		return []string{stem + "_test.go"}
	case ".py":
		return []string{"test_" + stem + ".py", stem + "_test.py"}
	case ".js", ".jsx", ".ts", ".tsx", ".vue", ".svelte":
		return []string{
			stem + ".test" + extension, stem + ".spec" + extension,
			stem + ".test.ts", stem + ".test.js", stem + ".spec.ts", stem + ".spec.js",
			stem + "Test" + extension, stem + "Spec" + extension,
		}
	case ".java":
		return []string{stem + "Test.java", stem + "Tests.java", stem + "IT.java"}
	case ".kt", ".kts":
		return []string{stem + "Test.kt", stem + "Test.kts"}
	case ".cs":
		return []string{stem + "Tests.cs", stem + "Test.cs"}
	case ".rb":
		return []string{stem + "_spec.rb", "test_" + stem + ".rb"}
	case ".php":
		return []string{stem + "Test.php", "Test" + stem + ".php"}
	case ".c", ".cc", ".cpp", ".h", ".hpp":
		return []string{"test_" + stem + extension, stem + "_test" + extension, stem + "Test" + extension}
	case ".swift":
		return []string{stem + "Tests.swift", stem + "Test.swift"}
	default:
		return nil
	}
}
