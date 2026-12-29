package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

const maxObjectBytes int64 = 16 << 20

func ToSlash(path string) string {
	return filepath.ToSlash(path)
}

func WriteJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Errorf("无法创建目录 %s：%v", filepath.Dir(path), err)
	}
	body, err := marshalJSON(value)
	if err != nil {
		return Errorf("无法写入 JSON %s：%v", path, err)
	}
	if err := WriteFileAtomic(path, body, 0o644); err != nil {
		return Errorf("无法写入 %s：%v", path, err)
	}
	return nil
}

func marshalJSON(value any) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

// WriteRedactedJSON sanitizes string values recursively before persisting a record.
func WriteRedactedJSON(path string, value any) error {
	body, err := MarshalRedactedJSON(value)
	if err != nil {
		return Errorf("无法脱敏 JSON %s：%v", path, err)
	}
	if err := WriteFileAtomic(path, body, 0o644); err != nil {
		return Errorf("无法写入 %s：%v", path, err)
	}
	return nil
}

// MarshalRedactedJSON returns the same formatted bytes used for persisted records.
func MarshalRedactedJSON(value any) ([]byte, error) {
	safe, err := RedactedJSONValue(value)
	if err != nil {
		return nil, err
	}
	return marshalJSON(safe)
}

func RedactedJSONValue(value any) (any, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var generic any
	if err := decoder.Decode(&generic); err != nil {
		return nil, err
	}
	return RedactObject(generic), nil
}

func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(directory, ".tayama-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tempPath)
		}
	}()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := replaceFile(tempPath, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func ReadObject(path string) (map[string]any, error) {
	data, truncated, err := ReadRegularFile(path, maxObjectBytes)
	if err != nil {
		return nil, Errorf("无法读取 %s：%v", path, err)
	}
	if truncated {
		return nil, Errorf("无法读取 %s：文件超过 %d 字节大小上限", path, maxObjectBytes)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	value, err := DecodeStrictObject(data)
	if err != nil {
		return nil, Errorf("无法读取 %s：%v", path, err)
	}
	return value, nil
}

// DecodeStrictObject decodes exactly one JSON object and rejects trailing data.
func DecodeStrictObject(data []byte) (map[string]any, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, Errorf("JSON 后存在多余内容")
		}
		return nil, Errorf("JSON 后存在多余内容：%v", err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, Errorf("顶层必须是对象")
	}
	return object, nil
}

// RedactObject removes credential values from a JSON-like object before persistence.
func RedactObject(value any) any {
	switch item := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(item))
		for key, child := range item {
			if credentialFieldName(key) {
				if secret, ok := child.(string); ok {
					if credentialReference(secret) || credentialPlaceholder(secret) ||
						authorizationSchemeValue(key, secret) {
						result[key] = RedactObject(child)
						continue
					}
					result[key] = "[REDACTED]"
					continue
				}
				if _, ok := child.(bool); ok {
					result[key] = child
					continue
				}
				if child != nil {
					result[key] = "[REDACTED]"
					continue
				}
			}
			result[key] = RedactObject(child)
		}
		return result
	case []any:
		result := make([]any, len(item))
		for index, child := range item {
			result[index] = RedactObject(child)
		}
		return result
	case string:
		return RedactText(item)
	default:
		return value
	}
}

func FileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return fileSHA256(file)
}

func fileSHA256(file *os.File) (string, error) {
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func FileSHA256AtRoot(directory *os.Root, relative string) (string, error) {
	file, info, err := InspectFileAtRoot(directory, relative)
	if err != nil {
		return "", err
	}
	if file == nil || !info.Mode().IsRegular() {
		return "", Errorf("目标不是普通文件：%s", relative)
	}
	defer file.Close()
	return fileSHA256(file)
}

func SHA256Bytes(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func ReplaceFile(source, target string) error {
	return replaceFile(source, target)
}
