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

	"tayamaagent.local/platform/contracts"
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
	state, err := readRunFileStateAtRoot(root, "trace.jsonl")
	if err != nil {
		return nil, contracts.Errorf("无法读取 Trace：%v", err)
	}
	var existing []byte
	if state.exists {
		existing = state.data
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
	state, err := readRunFileStateAtRoot(directory, filepath.Base(path))
	if err != nil {
		return "", err
	}
	if !state.exists {
		return traceHeadData(nil)
	}
	return traceHeadData(state.data)
}

func traceHeadData(data []byte) (string, error) {
	reader := bufio.NewReader(bytes.NewReader(data))
	prefix := sha256.New()
	lineNumber := 0
	seenHash := false
	for {
		raw, readErr := reader.ReadBytes('\n')
		if len(raw) > 0 {
			lineNumber++
			if raw[len(raw)-1] != '\n' {
				return "", fmt.Errorf("第 %d 行缺少换行，Trace 可能被截断", lineNumber)
			}
			line := bytes.TrimSpace(raw)
			if len(line) > 0 {
				var value map[string]any
				decoder := json.NewDecoder(bytes.NewReader(line))
				decoder.UseNumber()
				if err := decoder.Decode(&value); err != nil {
					return "", fmt.Errorf("第 %d 行不是有效对象：%v", lineNumber, err)
				}
				hashValue, hashed := value["hash"].(string)
				if hashed {
					previous := hex.EncodeToString(prefix.Sum(nil))
					if value["prev_sha256"] != previous {
						return "", fmt.Errorf("第 %d 行的前序摘要不匹配", lineNumber)
					}
					delete(value, "hash")
					payload, err := encodeTraceValue(value)
					if err != nil {
						return "", err
					}
					digest := sha256.New()
					_, _ = digest.Write([]byte(previous))
					_, _ = digest.Write([]byte{'\n'})
					_, _ = digest.Write(payload)
					if !strings.EqualFold(hashValue, hex.EncodeToString(digest.Sum(nil))) {
						return "", fmt.Errorf("第 %d 行的内容摘要不匹配", lineNumber)
					}
					seenHash = true
				} else if seenHash {
					return "", fmt.Errorf("第 %d 行缺少摘要", lineNumber)
				}
			}
			_, _ = prefix.Write(raw)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", readErr
		}
	}
	return hex.EncodeToString(prefix.Sum(nil)), nil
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
