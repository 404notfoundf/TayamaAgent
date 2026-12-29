package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"tayamaagent.local/platform/contracts"
)

type PruneOptions struct {
	Agent         string
	Keep          int
	MaxAge        time.Duration
	MaxSizeBytes  int64
	DryRun        bool
	ReferenceDirs []string
	Now           time.Time
}

type PruneResult struct {
	Agent          string         `json:"agent"`
	Keep           int            `json:"keep"`
	MaxAgeSeconds  int64          `json:"max_age_seconds,omitempty"`
	MaxSizeBytes   int64          `json:"max_size_bytes,omitempty"`
	DryRun         bool           `json:"dry_run"`
	Removed        []string       `json:"removed"`
	Protected      []ProtectedRun `json:"protected"`
	RemovedBytes   int64          `json:"removed_bytes"`
	RemainingBytes int64          `json:"remaining_bytes"`
	KeptCount      int            `json:"kept"`
}

type ProtectedRun struct {
	RunID  string `json:"run_id"`
	Reason string `json:"reason"`
}

type pruneRun struct {
	ID        string
	StartedAt time.Time
	Size      int64
	Protected bool
}

func PruneRuns(repoRoot, agent string, keep int, dryRun bool) (PruneResult, error) {
	return PruneRunsWithOptions(repoRoot, PruneOptions{
		Agent: agent, Keep: keep, DryRun: dryRun,
	})
}

func PruneRunsWithOptions(repoRoot string, options PruneOptions) (PruneResult, error) {
	return WithRunReferenceLock(func() (PruneResult, error) {
		return pruneRunsWithOptions(repoRoot, options)
	})
}

func pruneRunsWithOptions(repoRoot string, options PruneOptions) (PruneResult, error) {
	if !validRunAgent(options.Agent) {
		return emptyPruneResult(options), contracts.Errorf("不支持的 Agent：%s", options.Agent)
	}
	if options.Keep < 0 {
		return emptyPruneResult(options), contracts.Errorf("keep 不能小于 0")
	}
	if options.MaxAge < 0 {
		return emptyPruneResult(options), contracts.Errorf("max-age 不能小于 0")
	}
	if options.MaxSizeBytes < 0 {
		return emptyPruneResult(options), contracts.Errorf("max-size 不能小于 0")
	}
	if options.Now.IsZero() {
		options.Now = time.Now()
	}
	result := emptyPruneResult(options)
	root, err := runDirectory(repoRoot, false)
	if err != nil {
		return result, err
	}
	runRoot, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return result, contracts.Errorf("无法打开运行目录：%v", err)
	}
	defer runRoot.Close()
	names, err := agentRunNamesAtRoot(runRoot, options.Agent)
	if err != nil {
		return result, err
	}
	if len(names) == 0 {
		return result, nil
	}
	referenceDirs := append([]string{filepath.Join(root, "workflows")}, options.ReferenceDirs...)
	protected, err := referencedRunsAtRoot(runRoot, referenceDirs)
	if err != nil {
		return result, err
	}
	if options.Agent == "gate" {
		if latest := latestAdmissionAtRoot(runRoot, names); latest != "" {
			protected[latest] = appendReason(protected[latest], "latest_admission")
		}
	}
	runs := make([]pruneRun, 0, len(names))
	for _, name := range names {
		resultInfo, resultErr := runRoot.Lstat(filepath.Join(name, "result.json"))
		if os.IsNotExist(resultErr) {
			protected[name] = appendReason(protected[name], "run_in_progress")
		} else if resultErr != nil {
			return result, contracts.Errorf("无法检查运行结果 %s：%v", name, resultErr)
		} else if resultInfo.Mode()&os.ModeSymlink != 0 || !resultInfo.Mode().IsRegular() {
			return result, contracts.Errorf("运行结果不是普通文件：%s", name)
		}
		item, err := inspectPruneRunAtRoot(runRoot, name, protected[name] != "")
		if err != nil {
			return result, err
		}
		runs = append(runs, item)
	}
	sort.Slice(runs, func(i, j int) bool {
		if !runs[i].StartedAt.Equal(runs[j].StartedAt) {
			return runs[i].StartedAt.Before(runs[j].StartedAt)
		}
		return runs[i].ID < runs[j].ID
	})
	removed := map[string]bool{}
	if options.MaxAge > 0 {
		for _, item := range runs {
			if !item.Protected && options.Now.Sub(item.StartedAt) > options.MaxAge {
				removed[item.ID] = true
			}
		}
	}
	unprotectedCount := 0
	for _, item := range runs {
		if !item.Protected && !removed[item.ID] {
			unprotectedCount++
		}
	}
	for _, item := range runs {
		if unprotectedCount <= options.Keep {
			break
		}
		if item.Protected || removed[item.ID] {
			continue
		}
		removed[item.ID] = true
		unprotectedCount--
	}
	if options.MaxSizeBytes > 0 {
		remainingBytes := int64(0)
		for _, item := range runs {
			if !removed[item.ID] {
				remainingBytes += item.Size
			}
		}
		for _, item := range runs {
			if remainingBytes <= options.MaxSizeBytes {
				break
			}
			if item.Protected || removed[item.ID] {
				continue
			}
			removed[item.ID] = true
			remainingBytes -= item.Size
		}
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return result, contracts.Errorf("无法定位运行目录：%v", err)
	}
	for _, item := range runs {
		if reason := protected[item.ID]; reason != "" {
			result.Protected = append(result.Protected, ProtectedRun{RunID: item.ID, Reason: reason})
		}
		if !removed[item.ID] {
			result.RemainingBytes += item.Size
			continue
		}
		target := filepath.Join(root, item.ID)
		absoluteTarget, err := filepath.Abs(target)
		if err != nil {
			return result, contracts.Errorf("无法定位待清理运行目录：%s", item.ID)
		}
		relative, err := filepath.Rel(absoluteRoot, absoluteTarget)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) ||
			filepath.Base(absoluteTarget) != item.ID {
			return result, contracts.Errorf("拒绝清理越界运行目录：%s", item.ID)
		}
		lock, acquired, lockErr := contracts.TryAcquireFileLock(runRecordLockPath(absoluteTarget))
		if lockErr != nil {
			return result, contracts.Errorf("无法检查运行锁 %s：%v", item.ID, lockErr)
		}
		if !acquired {
			result.Protected = append(result.Protected, ProtectedRun{
				RunID: item.ID, Reason: "run_locked",
			})
			result.RemainingBytes += item.Size
			continue
		}
		var removeErr error
		if !options.DryRun {
			removeErr = contracts.RemoveAllAtRoot(runRoot, item.ID)
		}
		releaseErr := lock.Release()
		if removeErr != nil {
			return result, contracts.Errorf("无法清理运行目录 %s：%v", item.ID, removeErr)
		}
		if releaseErr != nil {
			return result, contracts.Errorf("无法释放运行锁 %s：%v", item.ID, releaseErr)
		}
		result.Removed = append(result.Removed, item.ID)
		result.RemovedBytes += item.Size
	}
	result.KeptCount = len(runs) - len(result.Removed)
	return result, nil
}

func emptyPruneResult(options PruneOptions) PruneResult {
	return PruneResult{
		Agent: options.Agent, Keep: options.Keep, MaxAgeSeconds: int64(options.MaxAge / time.Second),
		MaxSizeBytes: options.MaxSizeBytes, DryRun: options.DryRun,
		Removed: []string{}, Protected: []ProtectedRun{},
	}
}

func agentRunNamesAtRoot(root *os.Root, agent string) ([]string, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, contracts.Errorf("无法读取运行目录：%v", err)
	}
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		parts := strings.Split(entry.Name(), "-")
		if len(parts) == 4 && runIDPattern.MatchString(entry.Name()) && parts[2] == agent {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func referencedRunsAtRoot(root *os.Root, referenceDirs []string) (map[string]string, error) {
	result := map[string]string{}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return result, contracts.Errorf("无法读取运行引用：%v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		current := entry.Name()
		for _, filename := range []string{"input.json", "result.json"} {
			value, err := readPruneObject(root, filepath.Join(current, filename))
			if err != nil {
				if filename == "input.json" && !os.IsNotExist(err) {
					result[current] = appendReason(result[current], "unreadable_input")
				}
				continue
			}
			for _, key := range []string{"prev_run_id", "admission_run_id"} {
				addReference(result, contracts.String(value, key), filename)
			}
			collectRunIDs(value["reference_run_ids"], result, filename)
		}
		if _, err := root.Lstat(filepath.Join(current, "feedback.json")); err == nil {
			result[current] = appendReason(result[current], "feedback")
		}
	}
	for _, directory := range referenceDirs {
		directory = strings.TrimSpace(directory)
		if directory == "" {
			continue
		}
		if err := scanRunReferences(directory, result); err != nil {
			return result, err
		}
	}
	return result, nil
}

func scanRunReferences(root string, result map[string]string) error {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if os.IsNotExist(err) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return contracts.Errorf("无法读取引用目录 %s：%v", root, err)
	}
	defer directory.Close()
	return fs.WalkDir(directory.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return contracts.Errorf("无法扫描引用目录 %s：%v", path, walkErr)
		}
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			return nil
		}
		data, err := readPruneBytes(directory, path)
		if err != nil {
			return contracts.Errorf("无法读取引用记录 %s：%v", path, err)
		}
		data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return contracts.Errorf("引用记录无效 %s：%v", path, err)
		}
		collectRunIDs(value, result, filepath.Base(path))
		return nil
	})
}

func readPruneBytes(root *os.Root, relative string) ([]byte, error) {
	const maxPruneRecordBytes = int64(64 << 20)
	data, truncated, err := contracts.ReadRegularFileAtRoot(root, filepath.FromSlash(relative), maxPruneRecordBytes)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, contracts.Errorf("记录超过大小上限：%s", relative)
	}
	return data, nil
}

func readPruneObject(root *os.Root, relative string) (map[string]any, error) {
	data, err := readPruneBytes(root, relative)
	if err != nil {
		return nil, err
	}
	return contracts.DecodeStrictObject(data)
}

func collectRunIDs(value any, result map[string]string, reason string) {
	switch item := value.(type) {
	case string:
		if runIDPattern.MatchString(item) {
			addReference(result, item, reason)
		}
	case []any:
		for _, child := range item {
			collectRunIDs(child, result, reason)
		}
	case map[string]any:
		for _, child := range item {
			collectRunIDs(child, result, reason)
		}
	}
}

func addReference(result map[string]string, runID, reason string) {
	runID = strings.TrimSpace(runID)
	if runID == "" || !runIDPattern.MatchString(runID) {
		return
	}
	result[runID] = appendReason(result[runID], reason)
}

func appendReason(current, next string) string {
	for _, item := range strings.Split(current, ",") {
		if item == next {
			return current
		}
	}
	if current == "" {
		return next
	}
	return current + "," + next
}

func latestAdmissionAtRoot(root *os.Root, names []string) string {
	for index := len(names) - 1; index >= 0; index-- {
		input, err := readPruneObject(root, filepath.Join(names[index], "input.json"))
		if err == nil && contracts.String(input, "mode") == "admission" {
			return names[index]
		}
	}
	return ""
}

func inspectPruneRunAtRoot(root *os.Root, name string, protected bool) (pruneRun, error) {
	started, err := readPruneObject(root, filepath.Join(name, "input.json"))
	startedAt := time.Time{}
	if err == nil {
		startedAt, _ = time.Parse(time.RFC3339Nano, contracts.String(started, "started_at"))
	}
	if startedAt.IsZero() {
		info, statErr := root.Lstat(name)
		if statErr != nil {
			return pruneRun{}, contracts.Errorf("无法读取运行时间 %s：%v", name, statErr)
		}
		startedAt = info.ModTime()
	}
	size, err := directorySizeAtRoot(root, name)
	if err != nil {
		return pruneRun{}, contracts.Errorf("无法计算运行大小 %s：%v", name, err)
	}
	return pruneRun{ID: name, StartedAt: startedAt, Size: size, Protected: protected}, nil
}

func directorySize(root string) (int64, error) {
	directory, err := contracts.OpenDirectoryRoot(root, false)
	if err != nil {
		return 0, err
	}
	defer directory.Close()
	return directorySizeAtRoot(directory, ".")
}

func directorySizeAtRoot(root *os.Root, relative string) (int64, error) {
	var total int64
	start := filepath.FromSlash(relative)
	err := fs.WalkDir(root.FS(), start, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}
