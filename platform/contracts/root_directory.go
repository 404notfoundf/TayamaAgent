package contracts

import (
	"os"
	"path/filepath"
	"strings"
)

// OpenDirectoryRoot opens a regular directory and anchors later operations to
// that directory identity.
func OpenDirectoryRoot(path string, create bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return nil, err
		}
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.IsDir() {
		return nil, Errorf("目录根必须是普通目录：%s", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !opened.IsDir() || !os.SameFile(before, opened) {
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		return nil, Errorf("目录根在检查期间发生变化：%s", path)
	}
	return root, nil
}

// OpenChildDirectoryAtRoot opens a child directory without following symbolic
// links and verifies that the opened directory matches the checked entry.
func OpenChildDirectoryAtRoot(root *os.Root, relative string) (*os.Root, error) {
	if root == nil {
		return nil, Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, true)
	if err != nil {
		return nil, err
	}
	current := ""
	var info os.FileInfo
	if clean != "." {
		for _, part := range strings.Split(clean, string(filepath.Separator)) {
			current = filepath.Join(current, part)
			info, err = root.Lstat(current)
			if err != nil {
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, Errorf("目录不能包含符号链接：%s", relative)
			}
			if !info.IsDir() {
				return nil, Errorf("路径不是目录：%s", relative)
			}
		}
	} else {
		info, err = root.Stat(".")
		if err != nil {
			return nil, err
		}
	}
	child, err := root.OpenRoot(clean)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !opened.IsDir() || !os.SameFile(info, opened) {
		_ = child.Close()
		if err != nil {
			return nil, err
		}
		return nil, Errorf("目录在检查期间发生变化：%s", relative)
	}
	return child, nil
}
