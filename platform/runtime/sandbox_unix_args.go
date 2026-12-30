package runtime

import "path"

const unixSandboxTempRoot = "/tmp/tayama-sandbox"

var unixSandboxTempDirs = []string{
	"home",
	"tmp",
	"cache",
	"config",
	"go-cache",
}

func unixSandboxArguments(workspace, tempRoot string, readRoots []string) []string {
	return unixSandboxArgumentsWithFiles(workspace, tempRoot, readRoots, nil)
}

func unixSandboxArgumentsWithFiles(
	workspace, tempRoot string,
	readRoots []string,
	readFiles []string,
) []string {
	return unixSandboxArgumentsForCommand(
		workspace, workspace, tempRoot, readRoots, readFiles, false,
		[]string{"/bin/sh", "-c", ""},
	)
}

func unixSandboxArgumentsForProcess(
	writableRoot, cwd, tempRoot string,
	readRoots, readFiles []string,
	network bool,
	program string,
	args []string,
) []string {
	command := append([]string{program}, args...)
	return unixSandboxArgumentsForCommand(
		writableRoot, cwd, tempRoot, readRoots, readFiles, network, command,
	)
}

func unixSandboxArgumentsForCommand(
	writableRoot, cwd, tempRoot string,
	readRoots, readFiles []string,
	network bool,
	command []string,
) []string {
	arguments := []string{"--die-with-parent", "--new-session"}
	if network {
		arguments = append(arguments,
			"--unshare-user",
			"--unshare-pid",
			"--unshare-ipc",
			"--unshare-uts",
		)
	} else {
		arguments = append(arguments, "--unshare-all")
	}
	arguments = append(arguments,
		"--dir", "/etc",
		"--ro-bind-try", "/etc/ld.so.cache", "/etc/ld.so.cache",
		"--ro-bind-try", "/etc/passwd", "/etc/passwd",
		"--ro-bind-try", "/etc/group", "/etc/group",
		"--ro-bind-try", "/etc/alternatives", "/etc/alternatives",
		"--dir", "/tmp",
		"--tmpfs", "/tmp",
		"--dir", tempRoot,
	)
	if network {
		arguments = append(arguments,
			"--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf",
			"--ro-bind-try", "/etc/hosts", "/etc/hosts",
			"--ro-bind-try", "/etc/nsswitch.conf", "/etc/nsswitch.conf",
			"--ro-bind-try", "/etc/gai.conf", "/etc/gai.conf",
			"--ro-bind-try", "/etc/ssl", "/etc/ssl",
			"--ro-bind-try", "/etc/ca-certificates", "/etc/ca-certificates",
			"--ro-bind-try", "/etc/pki", "/etc/pki",
		)
	}
	createdDirectories := map[string]bool{
		"/etc":   true,
		"/tmp":   true,
		tempRoot: true,
	}
	addDirectory := func(directory string) {
		directory = path.Clean(directory)
		if directory == "/" || directory == "." || createdDirectories[directory] {
			return
		}
		createdDirectories[directory] = true
		arguments = append(arguments, "--dir", directory)
	}
	for _, name := range unixSandboxTempDirs {
		directory := path.Join(tempRoot, name)
		addDirectory(directory)
	}
	for _, root := range readRoots {
		if root != "" && root != "/" && path.Clean(root) == root {
			for _, directory := range append(missingPathParents(root), root) {
				addDirectory(directory)
			}
			arguments = append(arguments, "--ro-bind", root, root)
		}
	}
	for _, file := range readFiles {
		if file == "" || file == "/" || path.Clean(file) != file {
			continue
		}
		for _, directory := range missingPathParents(file) {
			addDirectory(directory)
		}
		arguments = append(arguments, "--ro-bind", file, file)
	}
	arguments = append(arguments, "--proc", "/proc", "--dev", "/dev")
	for _, directory := range missingPathParents(writableRoot) {
		addDirectory(directory)
	}
	arguments = append(arguments,
		"--bind", writableRoot, writableRoot,
		"--chdir", cwd,
		"--",
	)
	arguments = append(arguments, command...)
	return arguments
}

func missingPathParents(target string) []string {
	parents := []string{}
	for directory := path.Dir(path.Clean(target)); directory != "/" && directory != "."; directory = path.Dir(directory) {
		parents = append(parents, directory)
	}
	for left, right := 0, len(parents)-1; left < right; left, right = left+1, right-1 {
		parents[left], parents[right] = parents[right], parents[left]
	}
	return parents
}
