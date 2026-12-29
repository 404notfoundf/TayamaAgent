package diagnose

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
)

const (
	maxLogScanBytes = 256 << 20
	maxLogLineBytes = 64 << 10
)

type logCapture struct {
	Text     string
	Evidence string
	Streamed bool
}

func loadLogCapture(path string) (logCapture, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return logCapture{}, err
	}
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(absolute), false)
	if err != nil {
		return logCapture{}, err
	}
	defer directory.Close()
	file, info, err := contracts.InspectFileAtRoot(directory, filepath.Base(absolute))
	if err != nil {
		return logCapture{}, err
	}
	if file == nil || !info.Mode().IsRegular() {
		return logCapture{}, contracts.Errorf("目标不是普通文件：%s", path)
	}
	defer file.Close()
	if info.Size() > maxLogScanBytes {
		return logCapture{}, contracts.Errorf(
			"日志超过 %d 字节扫描上限", maxLogScanBytes,
		)
	}
	if info.Size() > maxLogFileBytes {
		evidence, text, err := streamLogCapture(file)
		if err != nil {
			return logCapture{}, err
		}
		return logCapture{Text: text, Evidence: evidence, Streamed: true}, nil
	}

	data, err := io.ReadAll(io.LimitReader(file, maxLogFileBytes+1))
	if err != nil {
		return logCapture{}, err
	}
	if int64(len(data)) <= maxLogFileBytes {
		return logCapture{Text: normalizeText(data)}, nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return logCapture{}, err
	}
	evidence, text, err := streamLogCapture(file)
	if err != nil {
		return logCapture{}, err
	}
	return logCapture{Text: text, Evidence: evidence, Streamed: true}, nil
}

func streamLogCapture(file *os.File) (string, string, error) {
	total, point, err := scanLogLines(file)
	if err != nil {
		return "", "", err
	}
	if total == 0 {
		return "", "", nil
	}
	if point == 0 {
		point = total
	}
	low := max(1, point-aroundLines)
	high := min(total, point+aroundLines)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}

	scanner, limited := newLogScanner(file)
	var evidence, text strings.Builder
	evidence.WriteString(fmt.Sprintf(
		"[共 %d 行，流式截取 %d-%d 行]\n", total, low, high,
	))
	current := 0
	for scanner.Scan() {
		current++
		if current < low {
			continue
		}
		if current > high {
			break
		}
		line := strings.ToValidUTF8(scanner.Text(), "\uFFFD")
		evidence.WriteString(strconv.Itoa(current))
		evidence.WriteByte('|')
		evidence.WriteString(line)
		evidence.WriteByte('\n')
		text.WriteString(line)
		text.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return "", "", err
	}
	if consumed := maxLogScanBytes + 1 - limited.N; consumed > maxLogScanBytes {
		return "", "", contracts.Errorf("日志超过 %d 字节扫描上限", maxLogScanBytes)
	}
	if current < high {
		return "", "", contracts.Errorf("日志在读取期间发生变化")
	}
	return evidence.String(), text.String(), nil
}

func scanLogLines(file *os.File) (int, int, error) {
	scanner, limited := newLogScanner(file)
	total := 0
	point := 0
	for scanner.Scan() {
		total++
		if failureLine.MatchString(scanner.Text()) {
			point = total
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, err
	}
	if consumed := maxLogScanBytes + 1 - limited.N; consumed > maxLogScanBytes {
		return 0, 0, contracts.Errorf("日志超过 %d 字节扫描上限", maxLogScanBytes)
	}
	return total, point, nil
}

func newLogScanner(file *os.File) (*bufio.Scanner, *io.LimitedReader) {
	limited := &io.LimitedReader{R: file, N: maxLogScanBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64*1024), maxLogLineBytes)
	scanner.Split(splitLogLines)
	return scanner, limited
}

func splitLogLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if index := bytes.IndexAny(data, "\r\n"); index >= 0 {
		advance = index + 1
		if data[index] == '\r' && index+1 < len(data) && data[index+1] == '\n' {
			advance++
		}
		if data[index] == '\r' && index+1 == len(data) && !atEOF {
			return 0, nil, nil
		}
		return advance, data[:index], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}
