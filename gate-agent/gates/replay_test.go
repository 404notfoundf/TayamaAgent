package gate

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type replayTestFile struct {
	name string
	body string
}

func writeReplayZip(t *testing.T, path string, files []replayTestFile) {
	t.Helper()
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(output)
	for _, item := range files {
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: item.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(item.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCopyReplayFileIsBoundedAndCredentialChecked(t *testing.T) {
	root := t.TempDir()
	clean := filepath.Join(root, "clean.txt")
	if err := os.WriteFile(clean, []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "copy", "clean.txt")
	if err := copyReplayFile(clean, target); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "hello\nworld\n" {
		t.Fatalf("流式复制内容不一致：%q", body)
	}

	credential := filepath.Join(root, "credential.txt")
	if err := os.WriteFile(credential, []byte("password = super-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyReplayFile(credential, filepath.Join(root, "copy-credential.txt")); err == nil {
		t.Fatal("包含凭据的文件必须被拒绝")
	}

	overlong := filepath.Join(root, "overlong.txt")
	if err := os.WriteFile(overlong,
		[]byte(strings.Repeat("x", int(maxReplayCredentialLineBytes)+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyReplayFile(overlong, filepath.Join(root, "copy-overlong.txt")); err == nil {
		t.Fatal("超长单行必须在有界扫描时被拒绝")
	}
}

func TestReplayMetadataReadsAreBounded(t *testing.T) {
	oversizedChecksums := t.TempDir()
	path := filepath.Join(oversizedChecksums, "checksums.json")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxReplayMetadataBytes+1); err != nil {
		t.Fatal(err)
	}
	if err := verifyReplay(oversizedChecksums); err == nil || !strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限校验清单应被拒绝：%v", err)
	}

	replay := t.TempDir()
	manifest := filepath.Join(replay, "manifest.json")
	if err := os.WriteFile(manifest, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(manifest, maxReplayMetadataBytes+1); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replay, "checksums.json"),
		[]byte(fmt.Sprintf(`{"manifest.json":%q}`, digest)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MaterializeReplay(replay, filepath.Join(t.TempDir(), "target")); err == nil ||
		!strings.Contains(err.Error(), "大小上限") {
		t.Fatalf("超限回放清单应被拒绝：%v", err)
	}
}

func TestReplayArchiveValidationIsBounded(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "clean.zip")
	writeReplayZip(t, archive, []replayTestFile{
		{name: "a.txt", body: "clean\n"},
	})
	if err := validateReplayArchive(archive); err != nil {
		t.Fatal(err)
	}

	credential := filepath.Join(root, "credential.zip")
	writeReplayZip(t, credential, []replayTestFile{
		{name: "secret.txt", body: "password = super-secret\n"},
	})
	if err := validateReplayArchive(credential); err == nil {
		t.Fatal("归档中的凭据必须被流式扫描拒绝")
	}

	total := filepath.Join(root, "total.zip")
	writeReplayZip(t, total, []replayTestFile{
		{name: "a.txt", body: "12345678"},
		{name: "b.txt", body: "12345678"},
	})
	if err := validateReplayArchiveWithLimits(total, 10, 15); err == nil {
		t.Fatal("归档总展开大小超过限制时必须被拒绝")
	}
}

func TestReplayArchiveRejectsOversizedEntryMetadata(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "oversized.zip")
	writeReplayZip(t, path, []replayTestFile{
		{name: "a.txt", body: "clean"},
	})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	central := bytes.Index(data, []byte{'P', 'K', 1, 2})
	if central < 0 {
		t.Fatal("测试归档缺少中央目录")
	}
	binary.LittleEndian.PutUint32(data[central+24:], uint32(maxReplayFileBytes+1))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateReplayArchive(path); err == nil {
		t.Fatal("单文件展开大小超过限制时必须被拒绝")
	}
}

func TestExtractReplayArchiveIsBounded(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "archive.zip")
	writeReplayZip(t, path, []replayTestFile{
		{name: "a.txt", body: "12345678"},
		{name: "b.txt", body: "12345678"},
	})
	target := filepath.Join(root, "target")
	if err := extractArchiveWithLimits(path, target, 10, 15); err == nil {
		t.Fatal("解压总展开大小超过限制时必须被拒绝")
	}
	if _, err := os.Stat(filepath.Join(target, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("超限归档不应留下已解压文件：%v", err)
	}
}
