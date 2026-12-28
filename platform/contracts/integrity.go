package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const IntegrityFileName = "tayama-integrity.json"

type IntegrityManifest struct {
	SchemaVersion int               `json:"schema_version"`
	Algorithm     string            `json:"algorithm"`
	CreatedAt     string            `json:"created_at"`
	Files         map[string]string `json:"files"`
	Excluded      []string          `json:"excluded,omitempty"`
}

type IntegrityError struct {
	Message string
}

func (err *IntegrityError) Error() string {
	return err.Message
}

func IntegrityErrorf(format string, args ...any) error {
	return &IntegrityError{Message: fmt.Sprintf(format, args...)}
}

func IsIntegrityError(err error) bool {
	var target *IntegrityError
	return errors.As(err, &target)
}

func WriteIntegrityManifest(root string, excluded ...string) error {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return Errorf("无法定位完整性校验目录：%v", err)
	}
	directory, err := OpenDirectoryRoot(absolute, false)
	if err != nil {
		return Errorf("无法读取完整性校验目录：%v", err)
	}
	defer directory.Close()
	excludedFiles := map[string]bool{
		IntegrityFileName: true,
		".run.lock":       true,
		".trace.lock":     true,
	}
	for _, name := range excluded {
		name = cleanIntegrityPath(name)
		if name != "" {
			excludedFiles[name] = true
		}
	}
	excludedNames := make([]string, 0, len(excludedFiles)-1)
	for name := range excludedFiles {
		if name != IntegrityFileName {
			excludedNames = append(excludedNames, name)
		}
	}
	sort.Strings(excludedNames)
	files := map[string]string{}
	err = fs.WalkDir(directory.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == "." || entry.IsDir() {
			return nil
		}
		name := filepath.ToSlash(path)
		if excludedFiles[name] || strings.HasPrefix(filepath.Base(name), ".tayama-") {
			return nil
		}
		digest, err := FileSHA256AtRoot(directory, name)
		if err != nil {
			return Errorf("完整性清单不支持非普通文件或无法读取 %s：%v", name, err)
		}
		files[name] = digest
		return nil
	})
	if err != nil {
		return Errorf("无法生成完整性清单：%v", err)
	}
	if len(files) == 0 {
		return Errorf("完整性清单为空：%s", absolute)
	}
	manifest := IntegrityManifest{
		SchemaVersion: 1, Algorithm: "sha256", CreatedAt: NowISO(), Files: files, Excluded: excludedNames,
	}
	return WriteJSON(filepath.Join(absolute, IntegrityFileName), manifest)
}

func VerifyIntegrityManifest(root string) error {
	return verifyIntegrityManifest(root, nil)
}

// VerifyIntegrityManifestAllowing verifies the manifest while allowing a
// missing, changed, or unregistered file when the callback accepts its path.
func VerifyIntegrityManifestAllowing(root string, allow func(string) bool) error {
	return verifyIntegrityManifest(root, allow)
}

func verifyIntegrityManifest(root string, allow func(string) bool) error {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return Errorf("无法定位完整性校验目录：%v", err)
	}
	directory, err := OpenDirectoryRoot(absolute, false)
	if err != nil {
		return IntegrityErrorf("无法读取完整性校验目录 %s：%v", absolute, err)
	}
	defer directory.Close()
	const maxManifestBytes = int64(^uint64(0) >> 1)
	data, truncated, err := ReadRegularFileAtRoot(directory, IntegrityFileName, maxManifestBytes)
	if err != nil {
		return IntegrityErrorf("缺少完整性清单 %s：%v", filepath.Join(absolute, IntegrityFileName), err)
	}
	if truncated {
		return IntegrityErrorf("完整性清单超过大小上限：%s", absolute)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var manifest IntegrityManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return IntegrityErrorf("完整性清单无效 %s：%v", filepath.Join(absolute, IntegrityFileName), err)
	}
	if manifest.SchemaVersion != 1 || manifest.Algorithm != "sha256" || len(manifest.Files) == 0 {
		return IntegrityErrorf("完整性清单格式无效：%s", filepath.Join(absolute, IntegrityFileName))
	}
	excluded := map[string]bool{IntegrityFileName: true}
	for _, name := range manifest.Excluded {
		clean := cleanIntegrityPath(name)
		if clean == "" || clean != name || clean == IntegrityFileName {
			return IntegrityErrorf("完整性清单包含非法排除路径：%s", name)
		}
		excluded[name] = true
	}
	names := make([]string, 0, len(manifest.Files))
	for name := range manifest.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		clean := cleanIntegrityPath(name)
		if clean == "" || clean != name || clean == IntegrityFileName {
			return IntegrityErrorf("完整性清单包含非法路径：%s", name)
		}
		digest, err := FileSHA256AtRoot(directory, filepath.FromSlash(clean))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && allow != nil && allow(name) {
				continue
			}
			if errors.Is(err, os.ErrNotExist) {
				return IntegrityErrorf("完整性校验失败，证据缺失 %s：%v", name, err)
			}
			return IntegrityErrorf("完整性校验失败，无法读取 %s：%v", name, err)
		}
		if digest != manifest.Files[name] {
			if allow != nil && allow(name) {
				continue
			}
			return IntegrityErrorf("完整性校验失败，证据内容已变化：%s", name)
		}
	}
	err = fs.WalkDir(directory.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == "." || entry.IsDir() {
			return nil
		}
		name := filepath.ToSlash(path)
		if excluded[name] || strings.HasPrefix(filepath.Base(name), ".tayama-") {
			return nil
		}
		if _, ok := manifest.Files[name]; !ok {
			if allow != nil && allow(name) {
				return nil
			}
			return IntegrityErrorf("完整性校验失败，发现未登记文件：%s", name)
		}
		return nil
	})
	if err != nil {
		if IsIntegrityError(err) {
			return err
		}
		return IntegrityErrorf("完整性校验失败：%v", err)
	}
	return nil
}

func cleanIntegrityPath(name string) string {
	name = strings.TrimSpace(name)
	native := filepath.FromSlash(name)
	if name == "" || filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(native))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return ""
	}
	return clean
}
