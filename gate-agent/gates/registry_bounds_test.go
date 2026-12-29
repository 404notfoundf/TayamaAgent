package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRegistryRejectsOversizedFile(t *testing.T) {
	repo := t.TempDir()
	path := filepath.Join(repo, "gates", "registry.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxRegistryBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(repo); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限注册表应被拒绝：%v", err)
	}
}
