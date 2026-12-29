package runtime

import (
	"fmt"
	"os"
	"path"
	"strconv"
)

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

type unixSandboxFileMount struct {
	Path       string
	Descriptor int
	Mode       os.FileMode
}

func unixSandboxArgumentsWithFiles(
	workspace, tempRoot string,
	readRoots []string,
	readFiles []unixSandboxFileMount,
) []string {
	arguments := []string{
		"--die-with-parent",
		"--new-session",
		"--unshare-all",
	}
	for _, root := range readRoots {
		if root != "" && root != "/" && path.Clean(root) == root {
			for _, directory := range append(missingPathParents(root), root) {
				arguments = append(arguments, "--dir", directory)
			}
			arguments = append(arguments, "--ro-bind", root, root)
		}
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
	for _, file := range readFiles {
		if file.Path == "" || file.Path == "/" || path.Clean(file.Path) != file.Path {
			continue
		}
		for _, directory := range missingPathParents(file.Path) {
			arguments = append(arguments, "--dir", directory)
		}
		if file.Mode.Perm() == 0 {
			file.Mode = 0o500
		}
		arguments = append(
			arguments,
			"--perms", fmt.Sprintf("%04o", file.Mode.Perm()),
			"--ro-bind-data", strconv.Itoa(file.Descriptor), file.Path,
		)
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
