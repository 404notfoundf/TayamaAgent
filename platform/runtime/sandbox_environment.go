package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

var safeEnvironmentKeys = map[string]bool{
	"PATH":                    true,
	"PATHEXT":                 true,
	"TAYAMA_CACHE_DIR":        true,
	"SYSTEMROOT":              true,
	"WINDIR":                  true,
	"COMSPEC":                 true,
	"OS":                      true,
	"SYSTEMDRIVE":             true,
	"PROGRAMDATA":             true,
	"PROGRAMFILES":            true,
	"PROGRAMFILES(X86)":       true,
	"COMMONPROGRAMFILES":      true,
	"COMMONPROGRAMFILES(X86)": true,
	"ALLUSERSPROFILE":         true,
	"PUBLIC":                  true,
	"VIRTUAL_ENV":             true,
	"GOROOT":                  true,
	"HOME":                    true,
	"USERPROFILE":             true,
	"LOCALAPPDATA":            true,
	"APPDATA":                 true,
	"TEMP":                    true,
	"TMP":                     true,
	"TMPDIR":                  true,
	"XDG_CACHE_HOME":          true,
	"XDG_CONFIG_HOME":         true,
	"JAVA_HOME":               true,
	"MAVEN_HOME":              true,
	"GRADLE_HOME":             true,
	"NODE_PATH":               true,
	"LANG":                    true,
	"LC_ALL":                  true,
	"LC_CTYPE":                true,
	"NO_COLOR":                true,
	"TERM":                    true,
}

func sandboxEnvironment(parent []string, tempRoot string) []string {
	environment := make([]string, 0, len(safeEnvironmentKeys)+10)
	for _, item := range parent {
		name, _, found := strings.Cut(item, "=")
		if found && safeEnvironmentKeys[strings.ToUpper(name)] {
			environment = append(environment, item)
		}
	}
	return overrideSandboxEnvironment(environment, tempRoot)
}

func isolatedProcessEnvironment(explicit []string, tempRoot string) []string {
	environment := explicit
	if explicit == nil {
		environment = sandboxEnvironment(os.Environ(), tempRoot)
	} else {
		environment = append([]string(nil), explicit...)
	}
	return overrideSandboxEnvironment(environment, tempRoot)
}

func overrideSandboxEnvironment(environment []string, tempRoot string) []string {
	override := map[string]string{
		"HOME":                    filepath.Join(tempRoot, "home"),
		"USERPROFILE":             filepath.Join(tempRoot, "home"),
		"LOCALAPPDATA":            filepath.Join(tempRoot, "home"),
		"APPDATA":                 filepath.Join(tempRoot, "config"),
		"TEMP":                    filepath.Join(tempRoot, "tmp"),
		"TMP":                     filepath.Join(tempRoot, "tmp"),
		"TMPDIR":                  filepath.Join(tempRoot, "tmp"),
		"XDG_CACHE_HOME":          filepath.Join(tempRoot, "cache"),
		"XDG_CONFIG_HOME":         filepath.Join(tempRoot, "config"),
		"GOCACHE":                 filepath.Join(tempRoot, "go-cache"),
		"PYTHONIOENCODING":        "utf-8",
		"PYTHONDONTWRITEBYTECODE": "1",
	}
	for name, value := range override {
		environment = removeEnvironment(environment, name)
		environment = append(environment, name+"="+value)
	}
	return environment
}

func removeEnvironment(environment []string, target string) []string {
	result := environment[:0]
	for _, item := range environment {
		name, _, _ := strings.Cut(item, "=")
		if !strings.EqualFold(name, target) {
			result = append(result, item)
		}
	}
	return result
}

func prependSandboxPath(environment []string, directories []string) []string {
	if len(directories) == 0 {
		return environment
	}
	current := ""
	result := make([]string, 0, len(environment)+1)
	for _, item := range environment {
		name, value, found := strings.Cut(item, "=")
		if found && strings.EqualFold(name, "PATH") {
			current = value
			continue
		}
		result = append(result, item)
	}
	prefixes := []string{}
	seen := map[string]bool{}
	for _, directory := range directories {
		directory = filepath.Clean(strings.TrimSpace(directory))
		if directory == "." || directory == "" || seen[strings.ToLower(directory)] {
			continue
		}
		seen[strings.ToLower(directory)] = true
		prefixes = append(prefixes, directory)
	}
	if current != "" {
		prefixes = append(prefixes, current)
	}
	return append(result, "PATH="+strings.Join(prefixes, string(os.PathListSeparator)))
}
