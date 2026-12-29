package contracts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadObjectRejectsTrailingJSONAndText(t *testing.T) {
	root := t.TempDir()
	cases := []string{
		"{\"ok\":true} {\"extra\":true}",
		"{\"ok\":true} trailing",
	}
	for index, body := range cases {
		path := filepath.Join(root, "trailing-"+string(rune('a'+index))+".json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadObject(path); err == nil || !strings.Contains(err.Error(), "多余") {
			t.Fatalf("尾随内容未被拒绝：%q，错误=%v", body, err)
		}
	}
}

func TestReadObjectAcceptsBOMAndWhitespace(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "object.json")
	body := append([]byte{0xef, 0xbb, 0xbf}, []byte("  {\"value\":1}  ")...)
	body = append(body, '\n')
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	value, err := ReadObject(path)
	if err != nil || IntValue(value["value"]) != 1 {
		t.Fatalf("BOM 或空白处理错误：%v，值=%v", err, value)
	}
}

func TestReadObjectRejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "object.json")
	if err := os.WriteFile(path, []byte(`{"value":"`+strings.Repeat("x", int(maxObjectBytes))+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadObject(path); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限 JSON 应被拒绝：%v", err)
	}
}

func TestWriteRedactedJSONRedactsNestedStringValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record.json")
	if err := WriteRedactedJSON(path, map[string]any{
		"token":  "abcdefghijklmnop",
		"nested": map[string]any{"authorization": "Bearer abc.def-123"},
		"items":  []any{"password=super-secret"},
	}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, secret := range []string{"abcdefghijklmnop", "abc.def-123", "super-secret"} {
		if strings.Contains(text, secret) {
			t.Fatalf("JSON 中仍有明文凭据 %q：%s", secret, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("JSON 未留下脱敏标记：%s", text)
	}
}
