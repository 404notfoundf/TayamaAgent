package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnixSandboxArgumentsUsePrivateRootAndCreateTempDirectories(t *testing.T) {
	workspace := "/home/alice/project"
	arguments := unixSandboxArguments(workspace, unixSandboxTempRoot, []string{"/usr", "/lib"})

	for index := 0; index+2 < len(arguments); index++ {
		if arguments[index] == "--ro-bind" && arguments[index+1] == "/" && arguments[index+2] == "/" {
			t.Fatal("sandbox must not bind the host root filesystem")
		}
	}
	for _, expected := range []string{
		unixSandboxTempRoot + "/home",
		unixSandboxTempRoot + "/tmp",
		unixSandboxTempRoot + "/go-cache",
	} {
		if !slices.Contains(arguments, expected) {
			t.Fatalf("sandbox does not create %s: %v", expected, arguments)
		}
	}
	if !slices.Contains(arguments, workspace) {
		t.Fatalf("sandbox does not bind the isolated workspace: %v", arguments)
	}
}

func TestUnixSandboxArgumentsRejectUncleanReadRoots(t *testing.T) {
	arguments := unixSandboxArguments("/workspace", unixSandboxTempRoot, []string{"/", "/usr/../var"})
	for index := 0; index+2 < len(arguments); index++ {
		if arguments[index] == "--ro-bind" && arguments[index+1] != "/etc/ld.so.cache" &&
			arguments[index+1] != "/etc/passwd" && arguments[index+1] != "/etc/group" &&
			arguments[index+1] != "/etc/alternatives" {
			t.Fatalf("unsafe read root was mounted: %v", arguments[index:index+3])
		}
	}
}

func TestUnixSandboxBindsOnlyRequestedBroadRootExecutable(t *testing.T) {
	tool := "/tmp/runner/gate-test-tool"
	arguments := unixSandboxArgumentsWithFiles(
		"/workspace", unixSandboxTempRoot, []string{"/usr"}, []string{tool},
	)
	found := false
	for index := 0; index+2 < len(arguments); index++ {
		if arguments[index] == "--ro-bind" && arguments[index+1] == "/tmp" {
			t.Fatalf("sandbox mounted all of /tmp: %v", arguments[index:index+3])
		}
		if arguments[index] == "--ro-bind" && arguments[index+1] == tool && arguments[index+2] == tool {
			found = true
		}
	}
	if !found {
		t.Fatalf("sandbox did not bind the requested executable: %v", arguments)
	}
}

func TestUnixSandboxMountsToolsAfterReplacingTempRoot(t *testing.T) {
	root := "/tmp/runner/tools"
	arguments := unixSandboxArguments("/workspace", unixSandboxTempRoot, []string{root})
	tmpfs, bind := -1, -1
	for index := 0; index+2 < len(arguments); index++ {
		if arguments[index] == "--tmpfs" && arguments[index+1] == "/tmp" {
			tmpfs = index
		}
		if arguments[index] == "--ro-bind" && arguments[index+1] == root && arguments[index+2] == root {
			bind = index
		}
	}
	if tmpfs < 0 || bind < tmpfs {
		t.Fatalf("工具挂载必须在 /tmp tmpfs 之后：%v", arguments)
	}
}

func TestPrependSandboxPathKeepsExistingPath(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "tool")
	environment := prependSandboxPath([]string{"PATH=existing"}, []string{tool})
	got := ""
	for _, item := range environment {
		if name, value, found := strings.Cut(item, "="); found && strings.EqualFold(name, "PATH") {
			got = value
		}
	}
	want := tool + string(os.PathListSeparator) + "existing"
	if got != want {
		t.Fatalf("sandbox PATH is %q, want %q", got, want)
	}
}
