package contracts

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

// InspectFileWithin opens a regular file confined to root. Existing non-regular
// entries are returned as metadata without opening them.
func InspectFileWithin(root, relative string) (*os.File, os.FileInfo, error) {
	directory, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	defer directory.Close()

	return InspectFileAtRoot(directory, relative)
}

// InspectFileAtRoot opens a regular file confined to an already opened root.
func InspectFileAtRoot(directory *os.Root, relative string) (*os.File, os.FileInfo, error) {
	if directory == nil {
		return nil, nil, Errorf("目录根句柄为空")
	}
	clean, err := cleanRelativePath(relative, false)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(clean, string(filepath.Separator))
	current := ""
	var info os.FileInfo
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, err = directory.Lstat(current)
		if err != nil {
			return nil, nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, Errorf("路径不能包含符号链接：%s", relative)
		}
		if index < len(parts)-1 && !info.IsDir() {
			return nil, nil, Errorf("路径的上级不是目录：%s", relative)
		}
	}
	if !info.Mode().IsRegular() {
		return nil, info, nil
	}

	file, err := directory.Open(clean)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, nil, Errorf("文件在检查期间发生变化：%s", relative)
	}
	return file, opened, nil
}

// ReadRegularFileWithin reads at most maxBytes from a regular file confined to
// root. truncated reports that additional bytes remain.
func ReadRegularFileWithin(root, relative string, maxBytes int64) (data []byte, truncated bool, err error) {
	if maxBytes < 0 {
		return nil, false, Errorf("文件读取上限不能为负数")
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return nil, false, err
	}
	defer directory.Close()
	return ReadRegularFileAtRoot(directory, relative, maxBytes)
}

// ReadRegularFile reads at most maxBytes from a regular file without following
// a symbolic link at the target path.
func ReadRegularFile(path string, maxBytes int64) (data []byte, truncated bool, err error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, false, err
	}
	directory, err := OpenDirectoryRoot(filepath.Dir(absolute), false)
	if err != nil {
		return nil, false, err
	}
	defer directory.Close()
	return ReadRegularFileAtRoot(directory, filepath.Base(absolute), maxBytes)
}

// ReadRegularFileAtRoot reads at most maxBytes from a regular file confined to
// an already opened root.
func ReadRegularFileAtRoot(directory *os.Root, relative string, maxBytes int64) (data []byte, truncated bool, err error) {
	data, truncated, _, err = ReadRegularFileAtRootWithInfo(directory, relative, maxBytes)
	return data, truncated, err
}

// ReadRegularFileAtRootWithInfo is ReadRegularFileAtRoot plus the opened file
// identity used for deduplication.
func ReadRegularFileAtRootWithInfo(
	directory *os.Root,
	relative string,
	maxBytes int64,
) (data []byte, truncated bool, info os.FileInfo, err error) {
	if maxBytes < 0 {
		return nil, false, nil, Errorf("文件读取上限不能为负数")
	}
	file, fileInfo, err := InspectFileAtRoot(directory, relative)
	if err != nil {
		return nil, false, nil, err
	}
	if file == nil || !fileInfo.Mode().IsRegular() {
		return nil, false, fileInfo, Errorf("目标不是普通文件：%s", relative)
	}
	defer file.Close()

	reader := io.Reader(file)
	if maxBytes < int64(^uint64(0)>>1) {
		reader = io.LimitReader(file, maxBytes+1)
	}
	data, err = io.ReadAll(reader)
	if err != nil {
		return nil, false, fileInfo, err
	}
	if int64(len(data)) > maxBytes {
		return data[:int(maxBytes)], true, fileInfo, nil
	}
	return data, false, fileInfo, nil
}

func cleanRelativePath(relative string, allowCurrent bool) (string, error) {
	if relative == "" || strings.IndexByte(relative, 0) >= 0 {
		return "", Errorf("路径无效")
	}
	native := filepath.FromSlash(relative)
	if filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", Errorf("路径必须位于指定目录内：%s", relative)
	}
	clean := filepath.Clean(native)
	if clean != native ||
		(!allowCurrent && clean == ".") ||
		clean == ".." ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", Errorf("路径越界：%s", relative)
	}
	return clean, nil
}
