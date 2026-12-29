package runtime

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

const (
	maxRunTraceBytes     int64 = 64 << 20
	maxRunTraceLineBytes       = 1 << 20
)

func nextTraceData(runPath string, line map[string]any) ([]byte, error) {
	redacted, ok := contracts.RedactObject(line).(map[string]any)
	if !ok {
		return nil, contracts.Errorf("Trace 内容必须是对象")
	}
	line = redacted
	root, err := contracts.OpenDirectoryRoot(runPath, false)
	if err != nil {
		return nil, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	content, err := readRunFileAtRoot(root, "trace.jsonl", maxRunTraceBytes)
	if err != nil {
		return nil, contracts.Errorf("无法读取 Trace：%v", err)
	}
	var existing []byte
	if content.state.exists {
		existing = content.data
	}
	head, err := traceHeadData(existing)
	if err != nil {
		return nil, contracts.Errorf("Trace 完整性检查失败：%v", err)
	}
	line["prev_sha256"] = head
	payload, err := encodeTraceValue(line)
	if err != nil {
		return nil, contracts.Errorf("无法写入 Trace：%v", err)
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte(head))
	_, _ = digest.Write([]byte{'\n'})
	_, _ = digest.Write(payload)
	line["hash"] = hex.EncodeToString(digest.Sum(nil))
	body, err := encodeTraceValue(line)
	if err != nil {
		return nil, contracts.Errorf("无法写入 Trace：%v", err)
	}
	if len(body) > maxRunTraceLineBytes {
		return nil, contracts.Errorf(
			"Trace 单行超过大小上限 %d 字节", maxRunTraceLineBytes,
		)
	}
	if int64(len(existing)+len(body)) > maxRunTraceBytes {
		return nil, contracts.Errorf(
			"Trace 超过大小上限 %d 字节", maxRunTraceBytes,
		)
	}
	result := make([]byte, 0, len(existing)+len(body))
	result = append(result, existing...)
	return append(result, body...), nil
}

func traceHead(path string) (string, error) {
	directory, err := contracts.OpenDirectoryRoot(filepath.Dir(path), false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return traceHeadData(nil)
		}
		return "", err
	}
	defer directory.Close()
	file, _, err := openRunRegularFileAtRoot(directory, filepath.Base(path))
	if os.IsNotExist(err) {
		return traceHeadReader(bytes.NewReader(nil))
	}
	if err != nil {
		return "", contracts.Errorf("无法读取 Trace：%v", err)
	}
	defer file.Close()
	return traceHeadReader(file)
}

func traceHeadData(data []byte) (string, error) {
	return traceHeadReader(bytes.NewReader(data))
}

func traceHeadReader(input io.Reader) (string, error) {
	prefix := sha256.New()
	seenHash := false
	err := walkTraceLines(input, func(lineNumber int, raw []byte) error {
		line := bytes.TrimSpace(raw)
		if len(line) > 0 {
			var value map[string]any
			decoder := json.NewDecoder(bytes.NewReader(line))
			decoder.UseNumber()
			if err := decoder.Decode(&value); err != nil {
				return fmt.Errorf("第 %d 行不是有效对象：%v", lineNumber, err)
			}
			hashValue, hashed := value["hash"].(string)
			if hashed {
				previous := hex.EncodeToString(prefix.Sum(nil))
				if value["prev_sha256"] != previous {
					return fmt.Errorf("第 %d 行的前序摘要不匹配", lineNumber)
				}
				delete(value, "hash")
				payload, err := encodeTraceValue(value)
				if err != nil {
					return err
				}
				digest := sha256.New()
				_, _ = digest.Write([]byte(previous))
				_, _ = digest.Write([]byte{'\n'})
				_, _ = digest.Write(payload)
				if !strings.EqualFold(hashValue, hex.EncodeToString(digest.Sum(nil))) {
					return fmt.Errorf("第 %d 行的内容摘要不匹配", lineNumber)
				}
				seenHash = true
			} else if seenHash {
				return fmt.Errorf("第 %d 行缺少摘要", lineNumber)
			}
		}
		_, _ = prefix.Write(raw)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(prefix.Sum(nil)), nil
}

func walkTraceLines(input io.Reader, visit func(int, []byte) error) error {
	reader := bufio.NewReaderSize(input, 64<<10)
	var total int64
	for lineNumber := 1; ; lineNumber++ {
		raw, readErr := readBoundedTraceLine(reader, lineNumber)
		if len(raw) > 0 {
			total += int64(len(raw))
			if total > maxRunTraceBytes {
				return fmt.Errorf("Trace 超过大小上限 %d 字节", maxRunTraceBytes)
			}
			if raw[len(raw)-1] != '\n' {
				return fmt.Errorf("第 %d 行缺少换行，Trace 可能被截断", lineNumber)
			}
			if err := visit(lineNumber, raw); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func readBoundedTraceLine(reader *bufio.Reader, lineNumber int) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > maxRunTraceLineBytes {
			return nil, fmt.Errorf(
				"第 %d 行超过大小上限 %d 字节", lineNumber, maxRunTraceLineBytes,
			)
		}
		line = append(line, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

// TraceRecords returns the integrity-checked Trace records for one run.
func (run *Run) TraceRecords() ([]map[string]any, error) {
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), 10*time.Second)
	if err != nil {
		return nil, contracts.Errorf("无法锁定运行记录：%v", err)
	}
	defer lock.Release()
	if err := run.verifyIntegrityLocked(); err != nil {
		return nil, err
	}
	root, err := contracts.OpenDirectoryRoot(run.Path, false)
	if err != nil {
		return nil, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer root.Close()
	file, _, err := openRunRegularFileAtRoot(root, "trace.jsonl")
	if os.IsNotExist(err) {
		return nil, contracts.Errorf("找不到 Trace：%s", run.RunID)
	}
	if err != nil {
		return nil, contracts.Errorf("无法读取 Trace：%v", err)
	}
	defer file.Close()
	records := []map[string]any{}
	err = walkTraceLines(file, func(lineNumber int, raw []byte) error {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			return nil
		}
		value, err := contracts.DecodeStrictObject(line)
		if err != nil {
			return contracts.Errorf("第 %d 行不是有效对象：%v", lineNumber, err)
		}
		records = append(records, value)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

func encodeTraceValue(value any) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}
