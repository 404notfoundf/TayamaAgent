package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"tayamaagent.local/platform/contracts"
)

const (
	maxKnowledgeFileBytes      = 2 * 1024 * 1024
	maxKnowledgeCandidateBytes = 16 << 20
	maxApplyTransactionBytes   = 64 << 20
)

func normalizeRelativePath(raw string) (string, error) {
	text := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if text == "" {
		return "", contracts.Errorf("知识文件路径不能为空")
	}
	native := filepath.FromSlash(text)
	if filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", contracts.Errorf("知识文件路径不能是绝对路径：%s", raw)
	}
	clean := filepath.ToSlash(filepath.Clean(native))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", contracts.Errorf("知识文件路径越界：%s", raw)
	}
	return clean, nil
}

func normalizeKnowledgePath(raw string, allowAgents bool) (string, error) {
	clean, err := normalizeRelativePath(raw)
	if err != nil {
		return "", err
	}
	if allowAgents && clean == "AGENTS.md" {
		return clean, nil
	}
	if clean == "knowledge" || !strings.HasPrefix(clean, "knowledge/") {
		return "", contracts.Errorf("只能修改 AGENTS.md 或 knowledge/：%s", raw)
	}
	extension := strings.ToLower(filepath.Ext(clean))
	if extension != ".md" && extension != ".yml" && extension != ".yaml" {
		return "", contracts.Errorf("知识文件只接受 Markdown 或 YAML：%s", raw)
	}
	return clean, nil
}

func safeTarget(root, relative string) (string, error) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return "", contracts.Errorf("无法定位业务仓：%v", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(absoluteRoot); resolveErr == nil {
		absoluteRoot = resolved
	}
	directory, err := contracts.OpenDirectoryRoot(absoluteRoot, false)
	if err != nil {
		return "", contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	clean, err := safeTargetAtRoot(directory, relative)
	if err != nil {
		return "", err
	}
	return filepath.Join(absoluteRoot, filepath.FromSlash(clean)), nil
}

func safeTargetAtRoot(root *os.Root, relative string) (string, error) {
	if root == nil {
		return "", contracts.Errorf("业务仓目录根为空")
	}
	clean, err := normalizeRelativePath(relative)
	if err != nil {
		return "", err
	}
	parts := strings.Split(filepath.FromSlash(clean), string(filepath.Separator))
	current := ""
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, statErr := root.Lstat(current)
		if os.IsNotExist(statErr) {
			break
		}
		if statErr != nil {
			return "", contracts.Errorf("无法检查知识路径 %s：%v", relative, statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", contracts.Errorf("知识路径不能包含符号链接：%s", relative)
		}
		if index < len(parts)-1 {
			if !info.IsDir() {
				return "", contracts.Errorf("知识路径的上级不是目录：%s", relative)
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return "", contracts.Errorf("知识文件不能是特殊文件：%s", relative)
		}
	}
	return clean, nil
}

func readKnowledgeFile(root, relative string) (string, bool, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", false, contracts.Errorf("无法定位业务仓：%v", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
		absolute = resolved
	}
	directory, err := contracts.OpenDirectoryRoot(absolute, false)
	if err != nil {
		return "", false, contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	clean, err := safeTargetAtRoot(directory, relative)
	if err != nil {
		return "", false, err
	}
	data, truncated, err := contracts.ReadRegularFileAtRoot(
		directory, filepath.FromSlash(clean), maxKnowledgeFileBytes,
	)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, contracts.Errorf("无法读取知识文件 %s：%v", relative, err)
	}
	if truncated {
		return "", false, contracts.Errorf("知识文件过大：%s", relative)
	}
	return normalizeNewlines(string(data)), true, nil
}

func normalizeNewlines(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

func digestBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func digestText(text string) string {
	return digestBytes([]byte(text))
}
