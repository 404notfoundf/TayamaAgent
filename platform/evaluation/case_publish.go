package evaluation

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

const (
	caseWorkDirName    = ".tayama-case-work"
	casePublishTimeout = 10 * time.Second
)

// PublishCaseDirectory builds a complete Case out of sight and atomically
// publishes it only after its integrity manifest verifies.
func PublishCaseDirectory(root, name string, build func(stage string) error) (string, error) {
	if !validCaseDirectoryName(name) {
		return "", contracts.Errorf("Case 名称无效：%s", name)
	}
	if build == nil {
		return "", contracts.Errorf("缺少 Case 构建步骤")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", contracts.Errorf("Case 目录无效：%v", err)
	}
	if err := os.MkdirAll(absolute, 0o755); err != nil {
		return "", contracts.Errorf("无法创建 Case 目录：%v", err)
	}
	directory, err := contracts.OpenDirectoryRoot(absolute, false)
	if err != nil {
		return "", contracts.Errorf("无法打开 Case 目录：%v", err)
	}
	defer directory.Close()

	workRoot := filepath.Join(absolute, caseWorkDirName)
	lockRoot := filepath.Join(workRoot, "locks")
	for _, relative := range []string{
		caseWorkDirName,
		filepath.Join(caseWorkDirName, "staging"),
		filepath.Join(caseWorkDirName, "locks"),
	} {
		if err := contracts.MkdirAllAtRoot(directory, relative, 0o755); err != nil {
			return "", contracts.Errorf("无法创建 Case 暂存目录：%v", err)
		}
	}

	lock, err := contracts.AcquireFileLock(filepath.Join(lockRoot, name+".lock"), casePublishTimeout)
	if err != nil {
		return "", contracts.Errorf("无法锁定待固化 Case：%v", err)
	}
	defer lock.Release()

	if _, err := directory.Lstat(name); err == nil {
		return "", contracts.Errorf("Case 已存在：%s", filepath.Join(absolute, name))
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	nameStagesRelative := filepath.Join(caseWorkDirName, "staging", name)
	if err := contracts.MkdirAllAtRoot(directory, nameStagesRelative, 0o755); err != nil {
		return "", contracts.Errorf("无法创建 Case 构建目录：%v", err)
	}
	previous, err := fs.ReadDir(directory.FS(), filepath.ToSlash(nameStagesRelative))
	if err != nil {
		return "", contracts.Errorf("无法检查历史 Case 构建目录：%v", err)
	}
	for _, entry := range previous {
		if err := contracts.RemoveAllAtRoot(
			directory,
			filepath.Join(nameStagesRelative, entry.Name()),
		); err != nil {
			return "", contracts.Errorf("无法清理历史 Case 构建目录：%v", err)
		}
	}
	stageRelative, err := contracts.MkdirTempAtRoot(directory, nameStagesRelative, "build-")
	if err != nil {
		return "", contracts.Errorf("无法创建 Case 构建目录：%v", err)
	}
	stage := filepath.Join(absolute, stageRelative)
	committed := false
	defer func() {
		if !committed {
			_ = contracts.RemoveAllAtRoot(directory, stageRelative)
		}
		_ = directory.Remove(nameStagesRelative)
	}()

	if err := build(stage); err != nil {
		return "", err
	}
	if err := contracts.VerifyIntegrityManifest(stage); err != nil {
		return "", contracts.Errorf("待发布 Case 完整性校验失败：%v", err)
	}
	if _, err := directory.Lstat(name); err == nil {
		return "", contracts.Errorf("Case 已存在：%s", filepath.Join(absolute, name))
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := contracts.ReplaceFileAtRoot(directory, stageRelative, name); err != nil {
		return "", contracts.Errorf("无法原子提交 Case：%v", err)
	}
	committed = true
	return filepath.Join(absolute, name), nil
}

func validCaseDirectoryName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") ||
		strings.ContainsAny(name, `/\`) || filepath.VolumeName(name) != "" {
		return false
	}
	return filepath.Base(name) == name
}

func isCaseWorkDirectory(root, path string) bool {
	return filepath.Clean(path) == filepath.Clean(filepath.Join(root, caseWorkDirName))
}
