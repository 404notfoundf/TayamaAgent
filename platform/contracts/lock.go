package contracts

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

type FileLock struct {
	file *os.File
}

func AcquireFileLock(path string, timeout time.Duration) (*FileLock, error) {
	file, err := openLockFile(path)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		acquired, lockErr := tryFileLock(file)
		if lockErr != nil {
			_ = file.Close()
			return nil, lockErr
		}
		if acquired {
			return &FileLock{file: file}, nil
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, Errorf("等待文件锁超时：%s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TryAcquireFileLock(path string) (*FileLock, bool, error) {
	file, err := openLockFile(path)
	if err != nil {
		return nil, false, err
	}
	acquired, lockErr := tryFileLock(file)
	if lockErr != nil || !acquired {
		_ = file.Close()
		return nil, false, lockErr
	}
	return &FileLock{file: file}, true, nil
}

func openLockFile(path string) (*os.File, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	directory, err := OpenDirectoryRoot(filepath.Dir(absolute), true)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	var openErr error
	for range 8 {
		var file *os.File
		file, openErr = OpenRegularFileAtRoot(
			directory,
			filepath.Base(absolute),
			os.O_CREATE|os.O_RDWR,
			0o600,
		)
		if !errors.Is(openErr, fs.ErrExist) {
			return file, openErr
		}
	}
	return nil, openErr
}

func (lock *FileLock) Release() error {
	if lock == nil || lock.file == nil {
		return nil
	}
	unlockErr := unlockFile(lock.file)
	closeErr := lock.file.Close()
	lock.file = nil
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
