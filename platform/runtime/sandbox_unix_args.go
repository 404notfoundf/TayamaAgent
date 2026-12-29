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
	arguments := []string{
		"--die-with-parent",
		"--new-session",
		"--unshare-all",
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
	for _, name := range unixSandboxTempDirs {
		directory := path.Join(tempRoot, name)
		arguments = append(arguments, "--dir", directory)
	}
	for _, root := range readRoots {
		if root != "" && root != "/" && path.Clean(root) == root {
			for _, directory := range append(missingPathParents(root), root) {
				arguments = append(arguments, "--dir", directory)
			}
			arguments = append(arguments, "--ro-bind", root, root)
		}
	}
	for _, file := range readFiles {
		if file == "" || file == "/" || path.Clean(file) != file {
			continue
		}
		for _, directory := range missingPathParents(file) {
			arguments = append(arguments, "--dir", directory)
		}
		arguments = append(arguments, "--ro-bind", file, file)
	}
	arguments = append(arguments, "--proc", "/proc", "--dev", "/dev")
	for _, directory := range missingPathParents(workspace) {
		arguments = append(arguments, "--dir", directory)
	}
	arguments = append(arguments, "--bind", workspace, workspace, "--chdir", workspace, "--", "/bin/sh", "-c", "")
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
