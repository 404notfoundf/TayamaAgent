package contracts

import (
	"path/filepath"
	"testing"
)

func TestSkillHomeUsesExplicitAbsoluteOverride(t *testing.T) {
	root := filepath.Join(t.TempDir(), "skills")
	t.Setenv(SkillHomeEnv, root)
	got, err := SkillHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != root {
		t.Fatalf("SkillHome = %q, want %q", got, root)
	}
}
