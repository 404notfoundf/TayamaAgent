package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

var (
	builtins       = map[string]bool{"cd": true, "set": true, "call": true, "echo": true, "exit": true, "export": true, "if": true, "for": true, "type": true, "test": true, ".": true}
	notFoundOutput = regexp.MustCompile(`(?i)is not recognized as an internal or external command|不是内部或外部命令|command not found`)
	firstToken     = regexp.MustCompile(`^\s*(?:"([^"]+)"|(\S+))`)
	moduleArgument = regexp.MustCompile(`\s-m\s+([\w.]+)`)
)

const maxCommandOutputBytes = 4 << 20

type CommandResult struct {
	ExitCode        *int
	Output          string
	Stdout          []byte
	StdoutTruncated bool
	TimedOut        bool
	NotStarted      string
}

func decodeOutput(data []byte) string {
	if utf8.Valid(data) {
		return strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	if runtime.GOOS == "windows" {
		decoded, _, err := transform.Bytes(simplifiedchinese.GBK.NewDecoder(), data)
		if err == nil {
			return strings.ReplaceAll(string(decoded), "\r\n", "\n")
		}
	}
	return strings.ReplaceAll(strings.ToValidUTF8(string(data), "\uFFFD"), "\r\n", "\n")
}

func commandToken(command string) string {
	match := firstToken.FindStringSubmatch(command)
	if len(match) == 0 {
		return ""
	}
	if match[1] != "" {
		return match[1]
	}
	return match[2]
}

func missingProgram(command, cwd string) string {
	token := commandToken(command)
	if token == "" {
		return "命令为空"
	}
	if builtins[strings.ToLower(token)] || strings.ContainsAny(token, "=$%&|<>();") {
		return ""
	}
	if _, err := exec.LookPath(token); err == nil {
		return ""
	}
	direct := token
	if !filepath.IsAbs(direct) {
		direct = filepath.Join(cwd, direct)
	}
	if info, err := os.Stat(direct); err == nil && !info.IsDir() {
		return ""
	}
	return "找不到命令：" + token
}

func toolFailure(command string, code int, output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	start := 0
	if len(lines) > 3 {
		start = len(lines) - 3
	}
	tail := strings.Join(lines[start:], "\n")
	if code == 126 || code == 127 || code == 9009 || (code != 0 && notFoundOutput.MatchString(tail)) {
		return "命令链中有程序无法启动"
	}
	for _, match := range moduleArgument.FindAllStringSubmatch(command, -1) {
		module := match[1]
		root := strings.Split(module, ".")[0]
		pattern := regexp.MustCompile(`(?m)No module named '?` + regexp.QuoteMeta(root) + `\b`)
		if pattern.MatchString(output) {
			return "Python 模块未安装：" + module
		}
	}
	if regexp.MustCompile(`\bpytest\b`).MatchString(command) {
		switch code {
		case 3:
			return "pytest 内部错误"
		case 4:
			return "pytest 用法错误"
		case 5:
			return "没有收集到任何测试"
		}
	}
	if regexp.MustCompile(`\bunittest\b`).MatchString(command) && (code == 5 || regexp.MustCompile(`(?m)^Ran 0 tests`).MatchString(output)) {
		return "没有收集到任何测试"
	}
	if regexp.MustCompile(`\bruff\b`).MatchString(command) && code == 2 {
		return "ruff 异常退出"
	}
	return ""
}

func withPythonEnvironment(environment []string) []string {
	result := make([]string, 0, len(environment)+2)
	for _, item := range environment {
		if !strings.HasPrefix(strings.ToUpper(item), "PYTHONIOENCODING=") &&
			!strings.HasPrefix(strings.ToUpper(item), "PYTHONDONTWRITEBYTECODE=") {
			result = append(result, item)
		}
	}
	return append(result, "PYTHONIOENCODING=utf-8", "PYTHONDONTWRITEBYTECODE=1")
}

// ToolEnvironment keeps only environment variables needed to run local tools.
func ToolEnvironment(parent []string) []string {
	filtered := make([]string, 0, len(safeEnvironmentKeys)+2)
	for _, item := range parent {
		name, _, found := strings.Cut(item, "=")
		if found && safeEnvironmentKeys[strings.ToUpper(name)] {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func diagnosticEnvironment(parent []string) []string {
	filtered := ToolEnvironment(parent)
	return withPythonEnvironment(filtered)
}

// TailBuffer keeps only the last limit bytes written to it.
type TailBuffer struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

// NewTailBuffer creates a bounded writer that drains all input and retains its tail.
func NewTailBuffer(limit int) *TailBuffer {
	if limit < 0 {
		limit = 0
	}
	return &TailBuffer{limit: limit}
}

func (buffer *TailBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	written := len(data)
	if written >= buffer.limit {
		buffer.data = append(buffer.data[:0], data[len(data)-buffer.limit:]...)
		buffer.truncated = true
		return written, nil
	}
	overflow := len(buffer.data) + written - buffer.limit
	if overflow > 0 {
		copy(buffer.data, buffer.data[overflow:])
		buffer.data = buffer.data[:len(buffer.data)-overflow]
		buffer.truncated = true
	}
	buffer.data = append(buffer.data, data...)
	return written, nil
}

// Truncated reports whether input exceeded the configured limit.
func (buffer *TailBuffer) Truncated() bool {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.truncated
}

// String returns the retained tail, with a truncation marker when needed.
func (buffer *TailBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	data := append([]byte(nil), buffer.data...)
	if buffer.truncated {
		data = append([]byte("[输出过长，已保留末尾内容]\n"), data...)
	}
	return decodeOutput(data)
}

// PrefixBuffer drains all input while retaining only the first limit bytes.
type PrefixBuffer struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

// NewPrefixBuffer creates a bounded writer that preserves the prefix verbatim.
func NewPrefixBuffer(limit int) *PrefixBuffer {
	if limit < 0 {
		limit = 0
	}
	return &PrefixBuffer{limit: limit}
}

func (buffer *PrefixBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	written := len(data)
	remaining := buffer.limit - len(buffer.data)
	if remaining > 0 {
		take := len(data)
		if take > remaining {
			take = remaining
		}
		buffer.data = append(buffer.data, data[:take]...)
	}
	if written > remaining {
		buffer.truncated = true
	}
	return written, nil
}

// Truncated reports whether input exceeded the configured limit.
func (buffer *PrefixBuffer) Truncated() bool {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.truncated
}

// Bytes returns a copy of the retained prefix.
func (buffer *PrefixBuffer) Bytes() []byte {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return append([]byte(nil), buffer.data...)
}

func commandResult(command string, timeout float64, waitErr error, output string, timedOut bool) CommandResult {
	if timedOut {
		return commandTimeout(command, timeout, output)
	}
	code := 0
	if waitErr != nil {
		var exitError *exec.ExitError
		if errors.As(waitErr, &exitError) {
			code = exitError.ExitCode()
		} else {
			return CommandResult{NotStarted: waitErr.Error(), Output: output}
		}
	}
	return commandExitResult(command, code, output)
}

func commandTimeout(command string, timeout float64, output string) CommandResult {
	return CommandResult{
		Output: output, TimedOut: true,
		NotStarted: "超时（" + strconv.FormatFloat(timeout, 'f', 0, 64) + " 秒）",
	}
}

func commandExitResult(command string, code int, output string) CommandResult {
	value := code
	result := CommandResult{ExitCode: &value, Output: output}
	if code != 0 {
		result.NotStarted = toolFailure(command, code, output)
	}
	return result
}

func RunCommand(command, cwd string, timeout float64) CommandResult {
	if missing := missingProgram(command, cwd); missing != "" {
		return CommandResult{NotStarted: missing, Output: missing + "\n"}
	}

	var process *exec.Cmd
	shell := ""
	ctx, cancel := context.WithTimeout(
		context.Background(), time.Duration(timeout*float64(time.Second)),
	)
	defer cancel()
	if runtime.GOOS == "windows" {
		shell = os.Getenv("ComSpec")
		if shell == "" {
			shell = "cmd.exe"
		}
		process = CommandContext(ctx, shell)
	} else {
		process = CommandContext(ctx, "/bin/sh", "-c", command)
	}
	process.Dir = cwd
	process.Env = diagnosticEnvironment(os.Environ())
	outputBuffer := NewTailBuffer(maxCommandOutputBytes)
	process.Stdout = outputBuffer
	process.Stderr = outputBuffer
	configureShell(process, shell, command)
	if err := process.Start(); err != nil {
		return CommandResult{NotStarted: err.Error(), Output: err.Error() + "\n"}
	}
	waitErr := process.Wait()
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	return commandResult(command, timeout, waitErr, outputBuffer.String(), timedOut)
}

func RunCommandIsolated(command, cwd string, timeout float64) CommandResult {
	if missing := missingProgram(command, cwd); missing != "" {
		return CommandResult{NotStarted: missing, Output: missing + "\n"}
	}
	return runIsolatedCommand(command, cwd, timeout)
}
