package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

type GitCommandResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

const MaxGitOutputBytes = 4 << 20
const gitCommandTimeout = time.Minute

func Git(repo string, args ...string) (GitCommandResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer cancel()
	return GitContext(ctx, repo, args...)
}

func GitContext(ctx context.Context, repo string, args ...string) (GitCommandResult, error) {
	commandArgs := []string{"-c", "core.quotepath=false", "--no-optional-locks"}
	commandArgs = append(commandArgs, args...)
	command := CommandContext(ctx, "git", commandArgs...)
	command.Dir = repo
	stdout := NewTailBuffer(MaxGitOutputBytes)
	stderr := NewTailBuffer(MaxGitOutputBytes)
	command.Stdout = stdout
	command.Stderr = stderr
	result := func(exitCode int) GitCommandResult {
		return GitCommandResult{
			Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exitCode,
		}
	}
	truncated := func(value GitCommandResult) (GitCommandResult, error) {
		if stdout.Truncated() || stderr.Truncated() {
			return value, contracts.Errorf("git 输出超过 %d 字节上限", MaxGitOutputBytes)
		}
		return value, nil
	}
	err := command.Run()
	exitCode := 0
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		exitCode = exitError.ExitCode()
	}
	value, outputErr := truncated(result(exitCode))
	if outputErr != nil {
		return value, outputErr
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return value, contracts.Errorf("git 命令超时")
		}
		return value, contracts.Errorf("git 命令已取消")
	}
	if err == nil || errors.As(err, &exitError) {
		return value, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return GitCommandResult{}, contracts.Errorf("找不到 git 命令")
	}
	return GitCommandResult{}, contracts.Errorf("无法运行 git：%v", err)
}

func MustGit(repo string, args ...string) (string, error) {
	result, err := Git(repo, args...)
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		name := "git"
		if len(args) > 0 {
			name = args[0]
		}
		return "", contracts.Errorf("git %s 失败：%s", name, strings.TrimSpace(result.Stderr))
	}
	return result.Stdout, nil
}

func Toplevel(repo string) (string, bool, error) {
	result, err := Git(repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false, err
	}
	if result.ExitCode != 0 {
		return "", false, nil
	}
	path := strings.TrimSpace(result.Stdout)
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false, contracts.Errorf("无法解析业务仓根目录：%v", err)
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	return absolute, true, nil
}

func refExists(repo, ref string) (bool, error) {
	result, err := Git(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return result.ExitCode == 0, err
}

func ResolveBaseline(repo, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	result, err := Git(repo, "rev-parse", "--abbrev-ref", "origin/HEAD")
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(result.Stdout)
	if result.ExitCode == 0 && strings.HasPrefix(name, "origin/") {
		return strings.TrimPrefix(name, "origin/"), nil
	}
	for _, candidate := range []string{"main", "master"} {
		exists, err := refExists(repo, "refs/heads/"+candidate)
		if err != nil {
			return "", err
		}
		if exists {
			return candidate, nil
		}
	}
	return "", contracts.Errorf("无法解析默认分支")
}

func BaselineRef(repo, baseline string, explicit bool) (string, error) {
	order := []string{"origin/" + baseline, baseline}
	if explicit {
		order = []string{baseline, "origin/" + baseline}
	}
	for _, ref := range order {
		exists, err := refExists(repo, ref)
		if err != nil {
			return "", err
		}
		if exists {
			return ref, nil
		}
	}
	return "", contracts.Errorf("基线不存在：%s", baseline)
}

var ignoredDirectories = []string{"runs", "__pycache__", ".pytest_cache", ".ruff_cache", ".mypy_cache"}

func pathSpecs() []string {
	items := []string{".", ":(exclude,glob)runs/**"}
	for _, name := range ignoredDirectories[1:] {
		items = append(items, fmt.Sprintf(":(exclude,glob)**/%s/**", name))
	}
	return items
}

func diffArgs(refs ...string) []string {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames"}
	args = append(args, refs...)
	args = append(args, "--")
	return append(args, pathSpecs()...)
}

func Diff(repo string, refs ...string) (string, error) {
	return MustGit(repo, diffArgs(refs...)...)
}

func splitNUL(text string) []string {
	raw := strings.Split(text, "\x00")
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		if item != "" {
			result = append(result, item)
		}
	}
	return result
}

func Untracked(repo string) ([]string, error) {
	args := []string{"ls-files", "--others", "--exclude-standard", "-z", "--"}
	args = append(args, pathSpecs()...)
	text, err := MustGit(repo, args...)
	if err != nil {
		return nil, err
	}
	return splitNUL(text), nil
}

func ChangedFiles(repo, base string) ([]string, error) {
	text, err := Diff(repo, "--name-only", "-z", base)
	if err != nil {
		return nil, err
	}
	untracked, err := Untracked(repo)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, item := range append(splitNUL(text), untracked...) {
		seen[item] = true
	}
	result := make([]string, 0, len(seen))
	for item := range seen {
		result = append(result, item)
	}
	sort.Strings(result)
	return result, nil
}

func Fingerprint(repo, base string) (string, error) {
	return fingerprint(repo, base, nil)
}

// CodeFingerprint hashes changed code and configuration while excluding
// knowledge files, so a sync candidate still matches after its own patch is
// applied.
func CodeFingerprint(repo, base string) (string, error) {
	return fingerprint(repo, base, func(name string) bool {
		return name != "AGENTS.md" && !strings.HasPrefix(name, "knowledge/")
	})
}

func fingerprint(repo, base string, include func(string) bool) (string, error) {
	files, err := ChangedFiles(repo, base)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte(base))
	for _, name := range files {
		if include != nil && !include(name) {
			continue
		}
		file, info, err := contracts.InspectFileWithin(repo, name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", contracts.Errorf("无法检查 %s：%v", name, err)
		}
		var fileDigest []byte
		if err == nil && file != nil && info.Mode().IsRegular() {
			fileHash := sha256.New()
			hashErr := hashNormalizedCRLF(fileHash, file)
			closeErr := file.Close()
			if hashErr != nil {
				return "", contracts.Errorf("无法读取 %s：%v", name, hashErr)
			}
			if closeErr != nil {
				return "", contracts.Errorf("无法关闭 %s：%v", name, closeErr)
			}
			fileDigest = fileHash.Sum(nil)
		} else {
			sum := sha256.Sum256([]byte("<deleted>"))
			fileDigest = sum[:]
		}
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write([]byte(name))
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write(fileDigest)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func hashNormalizedCRLF(target io.Writer, source io.Reader) error {
	buffer := make([]byte, 32*1024)
	pendingCR := false
	for {
		count, readErr := source.Read(buffer)
		if count > 0 {
			start := 0
			if pendingCR {
				if buffer[0] == '\n' {
					if _, err := target.Write([]byte{'\n'}); err != nil {
						return err
					}
					start = 1
				} else if _, err := target.Write([]byte{'\r'}); err != nil {
					return err
				}
				pendingCR = false
			}
			for start < count {
				relative := bytes.IndexByte(buffer[start:count], '\r')
				if relative < 0 {
					if _, err := target.Write(buffer[start:count]); err != nil {
						return err
					}
					break
				}
				end := start + relative
				if end > start {
					if _, err := target.Write(buffer[start:end]); err != nil {
						return err
					}
				}
				if end+1 == count {
					pendingCR = true
					start = count
					continue
				}
				if buffer[end+1] == '\n' {
					if _, err := target.Write([]byte{'\n'}); err != nil {
						return err
					}
					start = end + 2
					continue
				}
				if _, err := target.Write([]byte{'\r'}); err != nil {
					return err
				}
				start = end + 1
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return readErr
		}
	}
	if pendingCR {
		_, err := target.Write([]byte{'\r'})
		return err
	}
	return nil
}
