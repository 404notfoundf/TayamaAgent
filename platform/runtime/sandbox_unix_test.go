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

func TestUnixSandboxReadRootsCreateParentsOnceAndBindReadOnly(t *testing.T) {
	roots := []string{"/cache/npm", "/cache/pip", "/tmp/runner/deps"}
	arguments := unixSandboxArgumentsForCommand(
		"/workspace", "/workspace", unixSandboxTempRoot, roots, nil, false,
		[]string{"/bin/true"},
	)
	directories := map[string]bool{}
	for index := 0; index+1 < len(arguments); index++ {
		if arguments[index] != "--dir" {
			continue
		}
		directory := arguments[index+1]
		if directories[directory] {
			t.Fatalf("bwrap --dir 重复：%s：%v", directory, arguments)
		}
		directories[directory] = true
	}
	for _, root := range roots {
		parents := append(missingPathParents(root), root)
		rootDirectory := -1
		rootBind := -1
		for _, parent := range parents {
			found := -1
			for index := 0; index+1 < len(arguments); index++ {
				if arguments[index] == "--dir" && arguments[index+1] == parent {
					found = index
					break
				}
			}
			if found < 0 {
				t.Fatalf("只读目录缺少父目录 %s：%v", parent, arguments)
			}
			if parent == root {
				rootDirectory = found
			}
		}
		for index := 0; index+2 < len(arguments); index++ {
			if arguments[index] == "--ro-bind" &&
				arguments[index+1] == root && arguments[index+2] == root {
				rootBind = index
				break
			}
		}
		if rootBind < 0 || rootBind < rootDirectory {
			t.Fatalf("只读目录 %s 未在创建挂载点后绑定：%v", root, arguments)
		}
	}
}

func TestUnixSandboxSeparatesWritableRootAndWorkingDirectory(t *testing.T) {
	root := "/workspace/run"
	cwd := "/workspace/run/repo"
	arguments := unixSandboxArgumentsForCommand(
		root, cwd, unixSandboxTempRoot, nil, nil, false,
		[]string{"/bin/true"},
	)
	boundRoot := false
	chdir := ""
	for index := 0; index+2 < len(arguments); index++ {
		if arguments[index] == "--bind" {
			if arguments[index+1] != root || arguments[index+2] != root {
				t.Fatalf("可写挂载错误：%v", arguments[index:index+3])
			}
			boundRoot = true
		}
		if arguments[index] == "--chdir" {
			chdir = arguments[index+1]
		}
	}
	if !boundRoot || chdir != cwd {
		t.Fatalf("可写根与进程 cwd 未分离：%v", arguments)
	}
}

func TestUnixSandboxNetworkModeKeepsHostNetworkNamespace(t *testing.T) {
	network := unixSandboxArgumentsForCommand(
		"/workspace", "/workspace", unixSandboxTempRoot, nil, nil, true,
		[]string{"/bin/true"},
	)
	if !slices.Contains(network, "--unshare-user") ||
		!slices.Contains(network, "--unshare-pid") ||
		slices.Contains(network, "--unshare-all") {
		t.Fatalf("联网沙箱应保留网络命名空间并隔离其他命名空间：%v", network)
	}
	for _, expected := range []string{"/etc/resolv.conf", "/etc/hosts", "/etc/ssl"} {
		found := false
		for index := 0; index+2 < len(network); index++ {
			if network[index] == "--ro-bind-try" &&
				network[index+1] == expected && network[index+2] == expected {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("联网沙箱缺少 %s 只读挂载：%v", expected, network)
		}
	}
	offline := unixSandboxArgumentsForCommand(
		"/workspace", "/workspace", unixSandboxTempRoot, nil, nil, false,
		[]string{"/bin/true"},
	)
	if !slices.Contains(offline, "--unshare-all") {
		t.Fatalf("断网沙箱必须隔离网络：%v", offline)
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
