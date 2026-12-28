package contracts

import (
	"os"
	"path/filepath"
	"strings"
)

// MkdirAllAtRoot creates a directory tree without following symbolic links.
func MkdirAllAtRoot(root *os.Root, relative string, mode os.FileMode) error {
	if root == nil {
		return Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, true)
	if err != nil {
		return err
	}
	if clean == "." {
		return nil
	}
	current := ""
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if os.IsNotExist(err) {
			if err := root.Mkdir(current, mode); err != nil && !os.IsExist(err) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return Errorf("路径不能包含符号链接：%s", relative)
		}
		if !info.IsDir() {
			return Errorf("路径的上级不是目录：%s", relative)
		}
	}
	return nil
}

// WriteFileAtRoot writes a regular file without following symbolic links. The
// file is truncated only after its opened identity matches the checked entry.
func WriteFileAtRoot(root *os.Root, relative string, data []byte, mode os.FileMode) error {
	if root == nil {
		return Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, false)
	if err != nil {
		return err
	}
	parent := filepath.Dir(clean)
	if parent != "." {
		if err := MkdirAllAtRoot(root, parent, 0o755); err != nil {
			return err
		}
	}

	info, err := root.Lstat(clean)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if exists {
		if info.Mode()&os.ModeSymlink != 0 {
			return Errorf("目标文件不能是符号链接：%s", relative)
		}
		if !info.Mode().IsRegular() {
			return Errorf("目标文件不是普通文件：%s", relative)
		}
	}

	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if exists {
		flags = os.O_WRONLY
	}
	file, err := root.OpenFile(clean, flags, mode)
	if err != nil {
		return err
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	if !opened.Mode().IsRegular() || (exists && !os.SameFile(info, opened)) {
		_ = file.Close()
		return Errorf("文件在检查期间发生变化：%s", relative)
	}
	if exists {
		if err := file.Truncate(0); err != nil {
			_ = file.Close()
			return err
		}
		if _, err := file.Seek(0, 0); err != nil {
			_ = file.Close()
			return err
		}
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// RemoveFileAtRoot removes a regular file without following symbolic links.
func RemoveFileAtRoot(root *os.Root, relative string) error {
	if root == nil {
		return Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, false)
	if err != nil {
		return err
	}
	parent := filepath.Dir(clean)
	if parent != "." {
		if err := MkdirAllAtRoot(root, parent, 0o755); err != nil {
			return err
		}
	}
	info, err := root.Lstat(clean)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Errorf("目标文件不能是符号链接：%s", relative)
	}
	if !info.Mode().IsRegular() {
		return Errorf("目标文件不是普通文件：%s", relative)
	}
	return root.Remove(clean)
}
