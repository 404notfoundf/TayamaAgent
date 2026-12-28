package contracts

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OpenRegularFileAtRoot opens a regular file without following a final
// symbolic link. O_CREATE, O_EXCL and O_TRUNC are applied only after the
// checked entry identity has been established.
func OpenRegularFileAtRoot(root *os.Root, relative string, flags int, mode os.FileMode) (*os.File, error) {
	if root == nil {
		return nil, Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, false)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(clean)
	if parent != "." {
		if err := MkdirAllAtRoot(root, parent, 0o755); err != nil {
			return nil, err
		}
	}

	info, statErr := root.Lstat(clean)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	openFlags := flags &^ (os.O_CREATE | os.O_EXCL | os.O_TRUNC)
	if exists {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, Errorf("目标文件不是普通文件：%s", relative)
		}
		if flags&os.O_EXCL != 0 {
			return nil, fs.ErrExist
		}
		file, err := root.OpenFile(clean, openFlags, mode)
		if err != nil {
			return nil, err
		}
		opened, err := file.Stat()
		if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
			_ = file.Close()
			if err != nil {
				return nil, err
			}
			return nil, Errorf("文件在检查期间发生变化：%s", relative)
		}
		if flags&os.O_TRUNC != 0 {
			if err := file.Truncate(0); err != nil {
				_ = file.Close()
				return nil, err
			}
			if _, err := file.Seek(0, 0); err != nil {
				_ = file.Close()
				return nil, err
			}
		}
		return file, nil
	}
	if flags&os.O_CREATE == 0 {
		return nil, os.ErrNotExist
	}
	file, err := root.OpenFile(clean, openFlags|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, Errorf("目标文件不是普通文件：%s", relative)
	}
	return file, nil
}

// CreateTempAtRoot creates a uniquely named file inside a directory confined
// to root. The returned name is relative to root.
func CreateTempAtRoot(root *os.Root, directory, prefix string) (*os.File, string, error) {
	if root == nil {
		return nil, "", Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(directory, true)
	if err != nil {
		return nil, "", err
	}
	if err := MkdirAllAtRoot(root, clean, 0o755); err != nil {
		return nil, "", err
	}
	if prefix == "" || prefix != filepath.Base(prefix) || strings.ContainsAny(prefix, `/\`) {
		return nil, "", Errorf("临时文件名前缀无效：%s", prefix)
	}
	for attempt := 0; attempt < 16; attempt++ {
		var suffix [8]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, "", err
		}
		name := prefix + hex.EncodeToString(suffix[:])
		relative := name
		if clean != "." {
			relative = filepath.Join(clean, name)
		}
		file, err := root.OpenFile(relative, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return file, relative, nil
	}
	return nil, "", Errorf("无法生成唯一的临时文件")
}

// MkdirTempAtRoot creates a uniquely named directory inside root. The
// returned name is relative to root.
func MkdirTempAtRoot(root *os.Root, directory, prefix string) (string, error) {
	if root == nil {
		return "", Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(directory, true)
	if err != nil {
		return "", err
	}
	if err := MkdirAllAtRoot(root, clean, 0o755); err != nil {
		return "", err
	}
	if prefix == "" || prefix != filepath.Base(prefix) || strings.ContainsAny(prefix, `/\`) {
		return "", Errorf("临时目录名前缀无效：%s", prefix)
	}
	for attempt := 0; attempt < 16; attempt++ {
		var suffix [8]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", err
		}
		name := prefix + hex.EncodeToString(suffix[:])
		relative := name
		if clean != "." {
			relative = filepath.Join(clean, name)
		}
		if err := root.Mkdir(relative, 0o700); err == nil {
			return relative, nil
		} else if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", Errorf("无法生成唯一的临时目录")
}

// WriteFileAtomicAtRoot writes through a temporary file created relative to
// root, then commits it by name after rechecking the root identity.
func WriteFileAtomicAtRoot(root *os.Root, relative string, data []byte, mode os.FileMode) error {
	if root == nil {
		return Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, false)
	if err != nil {
		return err
	}
	file, temp, err := CreateTempAtRoot(root, filepath.Dir(clean), ".tayama-")
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = root.Remove(temp)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := ReplaceFileAtRoot(root, temp, clean); err != nil {
		return err
	}
	committed = true
	return nil
}

// ReplaceFileAtRoot commits a rename inside root after rechecking root and
// parent identities.
//
// shortcut: os.Root has no rename operation, so the final rename is path based.
// Upgrade when Root exposes a rename operation.
func ReplaceFileAtRoot(root *os.Root, source, target string) error {
	if root == nil {
		return Errorf("目录根句柄为空")
	}
	cleanSource, err := cleanRelativePath(source, false)
	if err != nil {
		return err
	}
	cleanTarget, err := cleanRelativePath(target, false)
	if err != nil {
		return err
	}
	rootPath, err := filepath.Abs(root.Name())
	if err != nil {
		return err
	}
	before, err := os.Lstat(rootPath)
	if err != nil {
		return err
	}
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.IsDir() || !os.SameFile(before, opened) {
		return Errorf("目录根在重命名期间发生变化：%s", rootPath)
	}
	if err := validateParentAtRoot(root, cleanSource); err != nil {
		return err
	}
	if err := validateParentAtRoot(root, cleanTarget); err != nil {
		return err
	}
	return os.Rename(
		filepath.Join(rootPath, cleanSource),
		filepath.Join(rootPath, cleanTarget),
	)
}

func validateParentAtRoot(root *os.Root, clean string) error {
	parent := filepath.Dir(clean)
	if parent == "." {
		return nil
	}
	current := ""
	for _, part := range strings.Split(parent, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return Errorf("路径不能包含符号链接：%s", clean)
		}
		if !info.IsDir() {
			return Errorf("路径的上级不是目录：%s", clean)
		}
	}
	return nil
}

// RemoveAllAtRoot recursively removes a path without following links.
func RemoveAllAtRoot(root *os.Root, relative string) error {
	if root == nil {
		return Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, false)
	if err != nil {
		return err
	}
	info, err := root.Lstat(clean)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return root.Remove(clean)
	}

	child, err := root.OpenRoot(clean)
	if err != nil {
		return err
	}
	opened, err := child.Stat(".")
	if err != nil {
		_ = child.Close()
		return err
	}
	if !os.SameFile(info, opened) {
		_ = child.Close()
		return Errorf("目录在清理期间发生变化：%s", relative)
	}
	entries, err := fs.ReadDir(child.FS(), ".")
	if err != nil {
		_ = child.Close()
		return err
	}
	for _, entry := range entries {
		if err := RemoveAllAtRoot(child, entry.Name()); err != nil {
			_ = child.Close()
			return err
		}
	}
	if err := child.Close(); err != nil {
		return err
	}
	return root.Remove(clean)
}
