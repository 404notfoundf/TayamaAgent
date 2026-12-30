package contracts

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const SkillHomeEnv = "TAYAMA_SKILL_HOME"

// SkillHome returns the provider-neutral installation root for local Skills.
func SkillHome() (string, error) {
	if configured := strings.TrimSpace(os.Getenv(SkillHomeEnv)); configured != "" {
		return filepath.Abs(configured)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "windows":
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			return filepath.Join(local, "TayamaAgent", "skills"), nil
		}
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "TayamaAgent", "skills"), nil
	default:
		if data := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); data != "" {
			return filepath.Join(data, "tayama", "skills"), nil
		}
		return filepath.Join(home, ".local", "share", "tayama", "skills"), nil
	}
	return filepath.Join(home, ".tayama", "skills"), nil
}
