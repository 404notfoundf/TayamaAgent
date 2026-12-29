package diagnose

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentruntime "tayamaagent.local/platform/runtime"
)

func TestCopyLogsRejectsFileOverStreamingScanLimit(t *testing.T) {
	repo := t.TempDir()
	record, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "oversized.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxLogScanBytes+1); err != nil {
		t.Fatal(err)
	}

	texts, warnings, err := copyLogs(repo, record, []string{"oversized.log"})
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "扫描上限") {
		t.Fatalf("超限日志应被拒绝并记录警告：texts=%d warnings=%v", len(texts), warnings)
	}
}

func TestCopyLogsStreamsFailureWindowFromLargeFile(t *testing.T) {
	repo := t.TempDir()
	record, err := agentruntime.CreateRun(repo, "diagnose", map[string]any{"symptom": "test"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "large.log")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := bufio.NewWriterSize(file, 64*1024)
	block := strings.Repeat("progress line\n", 4096)
	written := 0
	for written <= int(maxLogFileBytes) {
		if _, err := writer.WriteString(block); err != nil {
			t.Fatal(err)
		}
		written += len(block)
	}
	if _, err := writer.WriteString("src/app.py:42 failed\nError: boom\n"); err != nil {
		t.Fatal(err)
	}
	for range aroundLines + 10 {
		if _, err := writer.WriteString("tail line\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	texts, warnings, err := copyLogs(repo, record, []string{"large.log"})
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 || len(texts) != 1 ||
		!strings.Contains(texts[0].Text, "src/app.py:42") ||
		!strings.Contains(texts[0].Text, "Error: boom") {
		t.Fatalf("大日志未保留失败窗口：texts=%+v warnings=%v", texts, warnings)
	}
	evidence, err := os.ReadFile(filepath.Join(record.Path, filepath.FromSlash(texts[0].Ref)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(evidence), "流式截取") ||
		!strings.Contains(string(evidence), "src/app.py:42") ||
		len(evidence) > 128*1024 {
		t.Fatalf("流式证据过大或缺少失败上下文：长度=%d", len(evidence))
	}
}

func TestStreamLogCaptureHandlesMixedLineEndings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mixed.log")
	if err := os.WriteFile(path, []byte("progress\r2|Error: old\r\nnext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	evidence, text, err := streamLogCapture(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(evidence, "2|Error: old\n") ||
		!strings.Contains(text, "Error: old\n") ||
		strings.Contains(text, "\r") {
		t.Fatalf("混合行尾没有统一处理：evidence=%q text=%q", evidence, text)
	}
}
