package gate

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

const replaySchemaVersion = 2

const (
	maxReplayFileBytes           int64 = 128 << 20
	maxReplayExpandedBytes       int64 = 2 << 30
	maxReplayCredentialLineBytes int64 = 1 << 20
	maxReplayMetadataBytes       int64 = 4 << 20
	gitArchiveTimeout                  = 10 * time.Minute
)

type replayFile struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Mode   string `json:"mode,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type replayManifest struct {
	SchemaVersion  int          `json:"schema_version"`
	CreatedAt      string       `json:"created_at"`
	Baseline       string       `json:"baseline"`
	Head           string       `json:"head"`
	Input          string       `json:"input"`
	BaseArchive    string       `json:"base_archive"`
	Diff           string       `json:"diff"`
	Registry       string       `json:"registry"`
	RegistrySource string       `json:"registry_source,omitempty"`
	RegistryRef    string       `json:"registry_ref,omitempty"`
	RegistryCommit string       `json:"registry_commit,omitempty"`
	RegistryBlob   string       `json:"registry_blob,omitempty"`
	RegistrySHA256 string       `json:"registry_sha256,omitempty"`
	Files          []replayFile `json:"files"`
}

func safeReplayPath(root, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || filepath.IsAbs(clean) {
		return "", contracts.Errorf("回放路径无效：%s", name)
	}
	target := filepath.Join(root, clean)
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", contracts.Errorf("回放路径越界：%s", name)
	}
	return target, nil
}

func gitArchive(ctx context.Context, repo, ref, target string) error {
	archive, err := os.Create(target)
	if err != nil {
		return contracts.Errorf("无法创建基线归档临时文件：%v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, gitArchiveTimeout)
	defer cancel()
	command := agentruntime.CommandContext(
		ctx, "git", "-c", "core.quotepath=false", "--no-optional-locks",
		"archive", "--format=zip", ref,
	)
	command.Dir = repo
	stderr := agentruntime.NewTailBuffer(64 * 1024)
	command.Stdout = archive
	command.Stderr = stderr
	runErr := command.Run()
	closeErr := archive.Close()
	if runErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return contracts.Errorf("归档基线 %s 超时", ref)
		}
		if ctx.Err() != nil {
			return contracts.Errorf("归档基线 %s 已取消", ref)
		}
		return contracts.Errorf("无法归档基线 %s：%s", ref, strings.TrimSpace(stderr.String()))
	}
	if closeErr != nil {
		return contracts.Errorf("无法关闭基线归档：%v", closeErr)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func containsReplayCredential(line, label string) bool {
	upper := strings.ToUpper(line)
	if strings.Contains(upper, "-----BEGIN ") && strings.Contains(upper, "PRIVATE KEY") {
		return true
	}
	if contracts.ContainsUnambiguousCredential(line) {
		return true
	}
	if isReplayFixture(label) {
		return false
	}
	return contracts.ContainsCredential(line)
}

func isReplayFixture(label string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(label, `\`, "/"))
	base := normalized[strings.LastIndex(normalized, "/")+1:]
	if strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, ".test.go") ||
		strings.HasSuffix(base, ".pb.go") {
		return true
	}
	for _, segment := range strings.Split(normalized, "/") {
		switch segment {
		case "test", "tests", "testdata", "fixtures":
			return true
		}
	}
	return false
}

func scanReplayCredentialStream(reader io.Reader, label string, maxFileBytes, maxLineBytes int64) (int64, error) {
	limited := &io.LimitedReader{R: reader, N: maxFileBytes + 1}
	buffered := bufio.NewReaderSize(limited, 64*1024)
	line := make([]byte, 0, 4096)
	for {
		fragment, prefix, err := buffered.ReadLine()
		if int64(len(line)+len(fragment)) > maxLineBytes {
			return 0, contracts.Errorf("回放文件单行超过上限，拒绝读取：%s", label)
		}
		line = append(line, fragment...)
		if !prefix && len(line) > 0 && containsReplayCredential(string(line), label) {
			return 0, contracts.Errorf("拒绝复制疑似包含凭据的回放文件：%s", label)
		}
		if !prefix {
			line = line[:0]
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, contracts.Errorf("无法扫描回放文件 %s：%v", label, err)
		}
	}
	if limited.N == 0 {
		return 0, contracts.Errorf("回放文件超过大小上限，拒绝读取：%s", label)
	}
	return maxFileBytes + 1 - limited.N, nil
}

func copyReplayFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	label := filepath.Base(source)
	consumed, err := scanReplayCredentialStream(
		input, label, maxReplayFileBytes, maxReplayCredentialLineBytes,
	)
	if err != nil {
		return err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	limited := &io.LimitedReader{R: input, N: maxReplayFileBytes + 1}
	copied, copyErr := io.Copy(output, limited)
	closeErr := output.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(target)
		return closeErr
	}
	if copied > maxReplayFileBytes || copied != consumed {
		_ = os.Remove(target)
		return contracts.Errorf("回放文件在复制期间发生变化或超过大小上限：%s", label)
	}
	return nil
}

func sourceWithinRepo(repo, source string) error {
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return contracts.Errorf("变更文件通过符号链接越出业务仓：%s", source)
	}
	return nil
}

func snapshotFiles(repo, base, target string) ([]replayFile, error) {
	names, err := agentruntime.ChangedFiles(repo, base)
	if err != nil {
		return nil, err
	}
	result := make([]replayFile, 0, len(names))
	for _, name := range names {
		source, err := safeReplayPath(repo, name)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(source)
		if os.IsNotExist(err) {
			result = append(result, replayFile{Path: filepath.ToSlash(name), Kind: "deleted"})
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, contracts.Errorf("回放包暂不支持非普通文件：%s", name)
		}
		if err := sourceWithinRepo(repo, source); err != nil {
			return nil, err
		}
		destination, err := safeReplayPath(filepath.Join(target, "change"), name)
		if err != nil {
			return nil, err
		}
		if err := copyReplayFile(source, destination); err != nil {
			return nil, err
		}
		digest, err := fileSHA256(destination)
		if err != nil {
			return nil, err
		}
		result = append(result, replayFile{
			Path: filepath.ToSlash(name), Kind: "present",
			Mode: fmt.Sprintf("%04o", info.Mode().Perm()), SHA256: digest,
		})
	}
	return result, nil
}

func writeChecksums(root string) error {
	names := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if name != "checksums.json" {
			names = append(names, name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(names)
	checksums := map[string]string{}
	for _, name := range names {
		path := filepath.Join(root, filepath.FromSlash(name))
		digest, err := fileSHA256(path)
		if err != nil {
			return err
		}
		checksums[name] = digest
	}
	return contracts.WriteJSON(filepath.Join(root, "checksums.json"), checksums)
}

func saveReplay(
	ctx context.Context,
	repo, target, base, patch string,
	input map[string]any,
	registry registrySnapshot,
) error {
	if _, err := os.Stat(target); err == nil {
		return contracts.Errorf("回放包已存在：%s", target)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return contracts.Errorf("无法创建回放包父目录：%v", err)
	}
	archiveFile, err := os.CreateTemp(filepath.Dir(target), ".base-*.zip")
	if err != nil {
		return contracts.Errorf("无法创建基线归档临时文件：%v", err)
	}
	archivePath := archiveFile.Name()
	if err := archiveFile.Close(); err != nil {
		_ = os.Remove(archivePath)
		return contracts.Errorf("无法准备基线归档临时文件：%v", err)
	}
	defer os.Remove(archivePath)
	if err := gitArchive(ctx, repo, base, archivePath); err != nil {
		return err
	}
	if err := validateReplayArchive(archivePath); err != nil {
		return err
	}
	if contracts.ContainsCredential(patch) {
		return contracts.Errorf("拒绝保存包含疑似凭据的增量 diff")
	}
	if contracts.ContainsCredential(string(registry.Data)) {
		return contracts.Errorf("拒绝复制包含疑似凭据的注册表")
	}
	if err := validateSnapshotFiles(repo, base); err != nil {
		return err
	}
	inputBody, err := json.Marshal(input)
	if err != nil {
		return contracts.Errorf("无法编码回放输入：%v", err)
	}
	if contracts.ContainsCredential(string(inputBody)) {
		return contracts.Errorf("拒绝保存包含疑似凭据的回放输入")
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return contracts.Errorf("无法创建回放包：%v", err)
	}
	if err := os.Rename(archivePath, filepath.Join(target, "base.zip")); err != nil {
		return contracts.Errorf("无法保存基线归档：%v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "diff.patch"), []byte(patch), 0o644); err != nil {
		return contracts.Errorf("无法保存增量 diff：%v", err)
	}
	if err := contracts.WriteRedactedJSON(filepath.Join(target, "input.json"), input); err != nil {
		return err
	}
	if err := writeReplayBytes(filepath.Join(target, "registry.yml"), registry.Data); err != nil {
		return contracts.Errorf("无法保存注册表：%v", err)
	}
	files, err := snapshotFiles(repo, base, target)
	if err != nil {
		return err
	}
	head, err := agentruntime.MustGit(repo, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	manifest := replayManifest{
		SchemaVersion: replaySchemaVersion, CreatedAt: contracts.NowISO(),
		Baseline: base, Head: strings.TrimSpace(head), Input: "input.json",
		BaseArchive: "base.zip", Diff: "diff.patch", Registry: "registry.yml", Files: files,
		RegistrySource: registry.Source, RegistryRef: registry.Ref,
		RegistryCommit: registry.Commit, RegistryBlob: registry.Blob,
		RegistrySHA256: registry.SHA256,
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(target, "manifest.json"), append(encoded, '\n'), 0o644); err != nil {
		return err
	}
	return writeChecksums(target)
}

func validateReplayArchive(path string) error {
	return validateReplayArchiveWithLimits(path, maxReplayFileBytes, maxReplayExpandedBytes)
}

func validateReplayArchiveWithLimits(path string, maxFileBytes, maxTotalBytes int64) error {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return contracts.Errorf("无法检查基线归档：%v", err)
	}
	defer archive.Close()
	var declaredTotal, actualTotal int64
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if entry.UncompressedSize64 > uint64(maxFileBytes) ||
			declaredTotal > maxTotalBytes ||
			entry.UncompressedSize64 > uint64(maxTotalBytes-declaredTotal) {
			return contracts.Errorf("基线归档展开大小超过上限：%s", entry.Name)
		}
		declaredTotal += int64(entry.UncompressedSize64)
		file, err := entry.Open()
		if err != nil {
			return contracts.Errorf("无法检查基线文件 %s：%v", entry.Name, err)
		}
		consumed, scanErr := scanReplayCredentialStream(
			file, entry.Name, maxFileBytes, maxReplayCredentialLineBytes,
		)
		closeErr := file.Close()
		if scanErr != nil {
			return scanErr
		}
		if closeErr != nil {
			return contracts.Errorf("无法关闭基线文件 %s：%v", entry.Name, closeErr)
		}
		actualTotal += consumed
		if actualTotal > maxTotalBytes {
			return contracts.Errorf("基线归档实际展开大小超过上限：%s", entry.Name)
		}
	}
	return nil
}

func validateSnapshotFiles(repo, base string) error {
	names, err := agentruntime.ChangedFiles(repo, base)
	if err != nil {
		return err
	}
	for _, name := range names {
		source, err := safeReplayPath(repo, name)
		if err != nil {
			return err
		}
		info, err := os.Lstat(source)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return contracts.Errorf("回放包暂不支持非普通文件：%s", name)
		}
		if err := sourceWithinRepo(repo, source); err != nil {
			return err
		}
		file, err := os.Open(source)
		if err != nil {
			return err
		}
		_, scanErr := scanReplayCredentialStream(
			file, name, maxReplayFileBytes, maxReplayCredentialLineBytes,
		)
		closeErr := file.Close()
		if scanErr != nil {
			return scanErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func writeReplayBytes(target string, data []byte) error {
	if contracts.ContainsCredential(string(data)) {
		return contracts.Errorf("拒绝保存包含疑似凭据的回放文件：%s", filepath.Base(target))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o644)
}

func verifyReplay(root string) error {
	path := filepath.Join(root, "checksums.json")
	data, truncated, err := contracts.ReadRegularFile(path, maxReplayMetadataBytes)
	if err != nil {
		return contracts.Errorf("回放包缺少校验清单：%v", err)
	}
	if truncated {
		return contracts.Errorf("回放包校验清单超过 %d 字节大小上限", maxReplayMetadataBytes)
	}
	checksums := map[string]string{}
	if err := json.Unmarshal(data, &checksums); err != nil {
		return contracts.Errorf("回放包校验清单无效：%v", err)
	}
	if len(checksums) == 0 {
		return contracts.Errorf("回放包校验清单为空")
	}
	for name, expected := range checksums {
		file, err := safeReplayPath(root, name)
		if err != nil {
			return err
		}
		actual, err := fileSHA256(file)
		if err != nil {
			return contracts.Errorf("回放包文件不可读 %s：%v", name, err)
		}
		if actual != expected {
			return contracts.Errorf("回放包文件已变化：%s", name)
		}
	}
	return nil
}

func extractArchive(archivePath, target string) error {
	return extractArchiveWithLimits(
		archivePath, target, maxReplayFileBytes, maxReplayExpandedBytes,
	)
}

func extractArchiveWithLimits(archivePath, target string, maxFileBytes, maxTotalBytes int64) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return contracts.Errorf("无法读取基线归档：%v", err)
	}
	defer reader.Close()
	var declaredTotal int64
	for _, entry := range reader.File {
		if _, err := safeReplayPath(target, entry.Name); err != nil {
			return err
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return contracts.Errorf("回放包暂不支持符号链接：%s", entry.Name)
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		if entry.UncompressedSize64 > uint64(maxFileBytes) ||
			declaredTotal > maxTotalBytes ||
			entry.UncompressedSize64 > uint64(maxTotalBytes-declaredTotal) {
			return contracts.Errorf("基线归档展开大小超过上限：%s", entry.Name)
		}
		declaredTotal += int64(entry.UncompressedSize64)
	}
	var extractedTotal int64
	for _, entry := range reader.File {
		destination, err := safeReplayPath(target, entry.Name)
		if err != nil {
			return err
		}
		mode := entry.Mode()
		if mode&os.ModeSymlink != 0 {
			return contracts.Errorf("回放包暂不支持符号链接：%s", entry.Name)
		}
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(destination, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		source, err := entry.Open()
		if err != nil {
			return err
		}
		permissions := mode.Perm()
		if permissions == 0 {
			permissions = 0o644
		}
		output, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, permissions)
		if err != nil {
			_ = source.Close()
			return err
		}
		remaining := maxTotalBytes - extractedTotal
		allowed := min(maxFileBytes, remaining)
		limited := &io.LimitedReader{R: source, N: allowed + 1}
		written, copyErr := io.Copy(output, limited)
		sourceErr := source.Close()
		outputErr := output.Close()
		if copyErr != nil {
			_ = os.Remove(destination)
			return copyErr
		}
		if sourceErr != nil {
			_ = os.Remove(destination)
			return sourceErr
		}
		if outputErr != nil {
			_ = os.Remove(destination)
			return outputErr
		}
		if written > allowed {
			_ = os.Remove(destination)
			if remaining < maxFileBytes {
				return contracts.Errorf("基线归档实际展开总量超过上限：%s", entry.Name)
			}
			return contracts.Errorf("基线归档实际展开大小超过上限：%s", entry.Name)
		}
		extractedTotal += written
	}
	return nil
}

func removeWithin(root, target string) error {
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return contracts.Errorf("拒绝删除工作区外路径：%s", target)
	}
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return err
	}
	defer directory.Close()
	return contracts.RemoveAllAtRoot(directory, relative)
}

func MaterializeReplay(replayDir, target string) error {
	if err := verifyReplay(replayDir); err != nil {
		return err
	}
	data, truncated, err := contracts.ReadRegularFile(
		filepath.Join(replayDir, "manifest.json"), maxReplayMetadataBytes,
	)
	if err != nil {
		return err
	}
	if truncated {
		return contracts.Errorf("回放清单超过 %d 字节大小上限", maxReplayMetadataBytes)
	}
	var manifest replayManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return contracts.Errorf("回放清单无效：%v", err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	if err := extractArchive(filepath.Join(replayDir, manifest.BaseArchive), target); err != nil {
		return err
	}
	for _, item := range manifest.Files {
		destination, err := safeReplayPath(target, item.Path)
		if err != nil {
			return err
		}
		if err := removeWithin(target, destination); err != nil {
			return err
		}
		if item.Kind == "deleted" {
			continue
		}
		if item.Kind != "present" {
			return contracts.Errorf("回放文件类型无效：%s", item.Path)
		}
		source, err := safeReplayPath(filepath.Join(replayDir, "change"), item.Path)
		if err != nil {
			return err
		}
		if err := copyReplayFile(source, destination); err != nil {
			return err
		}
		permissions, _ := strconv.ParseUint(item.Mode, 8, 32)
		if permissions != 0 {
			if err := os.Chmod(destination, os.FileMode(permissions)); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadReplayRegistry(replayDir string) (registrySnapshot, error) {
	if err := verifyReplay(replayDir); err != nil {
		return registrySnapshot{}, err
	}
	manifestData, truncated, err := contracts.ReadRegularFile(
		filepath.Join(replayDir, "manifest.json"), maxReplayMetadataBytes,
	)
	if err != nil {
		return registrySnapshot{}, err
	}
	if truncated {
		return registrySnapshot{}, contracts.Errorf(
			"回放清单超过 %d 字节大小上限", maxReplayMetadataBytes,
		)
	}
	var manifest replayManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return registrySnapshot{}, contracts.Errorf("回放清单无效：%v", err)
	}
	if manifest.SchemaVersion != replaySchemaVersion || manifest.Registry != "registry.yml" ||
		manifest.RegistryCommit == "" || manifest.RegistryBlob == "" ||
		manifest.RegistrySHA256 == "" ||
		(manifest.RegistrySource != "baseline" && manifest.RegistrySource != "explicit") {
		return registrySnapshot{}, contracts.Errorf("准入回放缺少可信注册表来源")
	}
	data, truncated, err := contracts.ReadRegularFile(
		filepath.Join(replayDir, "registry.yml"), maxRegistryBytes,
	)
	if err != nil {
		return registrySnapshot{}, contracts.Errorf("无法读取回放注册表：%v", err)
	}
	if truncated {
		return registrySnapshot{}, contracts.Errorf(
			"回放注册表超过 %d 字节大小上限", maxRegistryBytes,
		)
	}
	if contracts.SHA256Bytes(data) != manifest.RegistrySHA256 {
		return registrySnapshot{}, contracts.Errorf("回放注册表摘要与可信来源不一致")
	}
	config, err := parseRegistry(data)
	if err != nil {
		return registrySnapshot{}, err
	}
	return registrySnapshot{
		Config: config, Data: data, Source: manifest.RegistrySource,
		Ref: manifest.RegistryRef, Commit: manifest.RegistryCommit,
		Blob: manifest.RegistryBlob, SHA256: manifest.RegistrySHA256,
	}, nil
}

func workspaceFromReplay(replayDir string) (*agentruntime.CacheDirectoryLease, error) {
	workspace, err := agentruntime.CreateCacheDirectory("gate-replay", "sandbox-")
	if err != nil {
		return nil, err
	}
	if err := MaterializeReplay(replayDir, workspace.Path); err != nil {
		_ = workspace.Close()
		return nil, err
	}
	return workspace, nil
}

func workspaceFromRepo(
	ctx context.Context,
	repo, base, patch string,
	input map[string]any,
	registry registrySnapshot,
) (*agentruntime.CacheDirectoryLease, error) {
	parent, err := agentruntime.CreateCacheDirectory("gate-replay", "snapshot-")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	replayDir := filepath.Join(parent.Path, "replay")
	if err := saveReplay(ctx, repo, replayDir, base, patch, input, registry); err != nil {
		return nil, err
	}
	return workspaceFromReplay(replayDir)
}

func currentPatch(repo, base string) (string, error) {
	patch, err := agentruntime.Diff(repo, base)
	if err != nil {
		return "", err
	}
	untracked, err := agentruntime.Untracked(repo)
	if err != nil {
		return "", err
	}
	var untrackedPatchBody strings.Builder
	remaining := agentruntime.MaxGitOutputBytes - len(patch)
	for _, name := range untracked {
		text, _, err := untrackedPatch(repo, name, remaining)
		if err != nil {
			return "", err
		}
		untrackedPatchBody.WriteString(text)
		remaining -= len(text)
	}
	patch += untrackedPatchBody.String()
	return patch, nil
}
