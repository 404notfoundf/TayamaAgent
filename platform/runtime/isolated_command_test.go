package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunIsolatedCommandValidatesOptions(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name    string
		options IsolatedCommandOptions
		want    string
	}{
		{
			name:    "empty command",
			options: IsolatedCommandOptions{Workspace: root, TimeoutSeconds: 1},
			want:    "命令内容为空",
		},
		{
			name:    "invalid timeout",
			options: IsolatedCommandOptions{Command: "true", Workspace: root},
			want:    "超时必须大于 0",
		},
		{
			name:    "missing workspace",
			options: IsolatedCommandOptions{Command: "true", TimeoutSeconds: 1},
			want:    "缺少 Workspace",
		},
		{
			name: "broad workspace",
			options: IsolatedCommandOptions{
				Command: "true", Workspace: os.TempDir(), TimeoutSeconds: 1,
			},
			want: "拒绝对系统根目录",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result := RunIsolatedCommand(test.options)
			if result.NotStarted == "" || !strings.Contains(result.NotStarted, test.want) {
				t.Fatalf("错误不符合预期：%+v", result)
			}
		})
	}
}

func TestResolveIsolatedCommandWorkspaceRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveIsolatedCommandWorkspace(workspace)
	if err != nil {
		if strings.Contains(err.Error(), "符号链接") || strings.Contains(err.Error(), "重解析点") {
			t.Skipf("测试临时目录本身经过符号链接：%v", err)
		}
		t.Fatal(err)
	}
	if !sameFile(t, resolved, workspace) {
		t.Fatalf("Workspace 未解析为原目录：%s", resolved)
	}

	link := filepath.Join(base, "workspace-link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if _, err := resolveIsolatedCommandWorkspace(link); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("Workspace 符号链接未被拒绝：%v", err)
	}
}

func TestResolveIsolatedReadRootsValidatesBoundaries(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	readA := filepath.Join(base, "read-a")
	readB := filepath.Join(base, "read-b")
	for _, directory := range []string{workspace, readA, readB} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	roots, err := resolveIsolatedReadRoots(workspace, []string{readA, readB})
	if err != nil {
		if strings.Contains(err.Error(), "符号链接") || strings.Contains(err.Error(), "重解析点") {
			t.Skipf("测试临时目录本身经过符号链接：%v", err)
		}
		t.Fatal(err)
	}
	if len(roots) != 2 || !sameFile(t, roots[0], readA) || !sameFile(t, roots[1], readB) {
		t.Fatalf("只读目录解析结果不正确：%v", roots)
	}

	nested := filepath.Join(readA, "nested")
	insideWorkspace := filepath.Join(workspace, "inside")
	for _, directory := range []string{nested, insideWorkspace} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	inputFile := filepath.Join(base, "file.txt")
	if err := os.WriteFile(inputFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	unclean := readA + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(readA)
	cases := []struct {
		name      string
		roots     []string
		workspace string
		want      string
	}{
		{name: "duplicate", roots: []string{readA, readA}, workspace: workspace, want: "重复"},
		{name: "nested", roots: []string{readA, nested}, workspace: workspace, want: "互相包含"},
		{name: "unclean", roots: []string{unclean}, workspace: workspace, want: "绝对清理路径"},
		{name: "relative", roots: []string{filepath.Base(readA)}, workspace: workspace, want: "绝对清理路径"},
		{name: "inside workspace", roots: []string{insideWorkspace}, workspace: workspace, want: "位于 Workspace 内"},
		{name: "contains workspace", roots: []string{base}, workspace: workspace, want: "覆盖 Workspace"},
		{name: "broad", roots: []string{os.TempDir()}, workspace: workspace, want: "拒绝对"},
		{name: "file", roots: []string{inputFile}, workspace: workspace, want: "不是目录"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := resolveIsolatedReadRoots(test.workspace, test.roots); err == nil ||
				!strings.Contains(err.Error(), test.want) {
				t.Fatalf("错误不符合预期：%v", err)
			}
		})
	}

	target := filepath.Join(base, "target")
	child := filepath.Join(target, "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(base, "root-link")
	if err := os.Symlink(target, rootLink); err == nil {
		t.Run("symlink root", func(t *testing.T) {
			if _, err := resolveIsolatedReadRoots(workspace, []string{rootLink}); err == nil ||
				!strings.Contains(err.Error(), "符号链接") {
				t.Fatalf("符号链接只读目录未被拒绝：%v", err)
			}
		})
		parentLink := filepath.Join(base, "parent-link")
		if err := os.Symlink(target, parentLink); err == nil {
			t.Run("symlink component", func(t *testing.T) {
				if _, err := resolveIsolatedReadRoots(
					workspace,
					[]string{filepath.Join(parentLink, "child")},
				); err == nil || !strings.Contains(err.Error(), "符号链接") {
					t.Fatalf("符号链接路径组件未被拒绝：%v", err)
				}
			})
		}
	}
}
