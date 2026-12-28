package gate

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/knowledge"
	agentruntime "tayamaagent.local/platform/runtime"
)

const maxKnowledgePolicyFileBytes = 2 * 1024 * 1024

type knowledgePolicyCheck struct {
	Policy          string   `json:"policy"`
	Status          string   `json:"status"`
	Detail          string   `json:"detail"`
	SyncRunID       string   `json:"sync_run_id,omitempty"`
	ApplyRunID      string   `json:"apply_run_id,omitempty"`
	CodeFingerprint string   `json:"code_fingerprint,omitempty"`
	AffectedDocs    []string `json:"affected_docs"`
}

func evaluateKnowledgePolicy(repo string) knowledgePolicyCheck {
	result := knowledgePolicyCheck{
		Policy: "block", Status: "NOT_RUN", AffectedDocs: []string{},
	}
	if err := requireKnowledgeFiles(repo); err != nil {
		result.Detail = "知识策略已启用，但知识库入口不可用：" + err.Error()
		return result
	}
	syncRun, candidate, found, err := latestKnowledgeSync(repo)
	if err != nil {
		result.Detail = "无法读取知识同步记录：" + err.Error()
		return result
	}
	if !found {
		result.Status = "BLOCKED"
		result.Detail = "当前代码快照没有已验证的知识同步记录；请运行 tayama-workflow knowledge sync"
		return result
	}
	result.SyncRunID = syncRun.RunID
	result.CodeFingerprint = candidate.CodeFingerprint
	result.AffectedDocs = append([]string(nil), candidate.AffectedDocs...)
	if candidate.Status == "PASS" && candidate.Decision == knowledge.DecisionNoChange &&
		len(candidate.Conflicts) == 0 {
		result.Status = "PASS"
		result.Detail = syncRun.RunID + " 已明确确认当前快照无需更新知识"
		return result
	}
	if candidate.Status != "NEEDS_HUMAN" || candidate.Decision != knowledge.DecisionUpdate ||
		len(candidate.Conflicts) != 0 || len(candidate.Changes) == 0 {
		result.Status = "BLOCKED"
		result.Detail = "最新知识同步结果尚未形成可应用的候选：" + candidate.HumanAction
		return result
	}
	applyRunID, applied, err := appliedKnowledgeSync(repo, syncRun, candidate)
	if err != nil {
		result.Status = "NOT_RUN"
		result.Detail = "无法核对知识写回记录：" + err.Error()
		return result
	}
	if !applied {
		result.Status = "BLOCKED"
		result.Detail = "当前代码快照的知识候选尚未完整应用；请审核并执行 knowledge apply"
		return result
	}
	result.ApplyRunID = applyRunID
	result.Status = "PASS"
	result.Detail = syncRun.RunID + " 的候选已由 " + applyRunID + " 完整应用"
	return result
}

func requireKnowledgeFiles(repo string) error {
	for _, name := range []string{"knowledge/README.md", "knowledge/map.yml"} {
		file, info, err := contracts.InspectFileWithin(repo, name)
		if file != nil {
			_ = file.Close()
		}
		if err != nil {
			return contracts.Errorf("%s 不可用：%v", name, err)
		}
		if info == nil || !info.Mode().IsRegular() {
			return contracts.Errorf("%s 不是普通文件", name)
		}
	}
	return nil
}

func latestKnowledgeSync(repo string) (*agentruntime.Run, knowledge.Result, bool, error) {
	names, err := knowledgeRunNames(repo)
	if err != nil {
		return nil, knowledge.Result{}, false, err
	}
	for _, name := range names {
		run, err := agentruntime.OpenRun(repo, name)
		if err != nil {
			return nil, knowledge.Result{}, false, err
		}
		snapshot, err := run.Snapshot()
		if err != nil {
			return nil, knowledge.Result{}, false, err
		}
		if contracts.String(snapshot.Input, "knowledge_action") != knowledge.ActionSync {
			continue
		}
		candidate, err := knowledgeResultFromMap(snapshot.Result)
		if err != nil || candidate.BaselineCommit == "" || candidate.CodeFingerprint == "" {
			continue
		}
		current, err := agentruntime.CodeFingerprint(repo, candidate.BaselineCommit)
		if err != nil || current != candidate.CodeFingerprint {
			continue
		}
		return run, candidate, true, nil
	}
	return nil, knowledge.Result{}, false, nil
}

func knowledgeResultFromMap(value map[string]any) (knowledge.Result, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return knowledge.Result{}, err
	}
	var result knowledge.Result
	if err := json.Unmarshal(body, &result); err != nil {
		return knowledge.Result{}, err
	}
	if result.SchemaVersion != knowledge.SchemaVersion || result.Action != knowledge.ActionSync {
		return knowledge.Result{}, contracts.Errorf("知识同步结果字段无效")
	}
	return result, nil
}

func appliedKnowledgeSync(repo string, syncRun *agentruntime.Run,
	candidate knowledge.Result) (string, bool, error) {
	proposalSHA256, err := contracts.FileSHA256(filepath.Join(syncRun.Evidence, "proposal.json"))
	if err != nil {
		return "", false, err
	}
	names, err := knowledgeRunNames(repo)
	if err != nil {
		return "", false, err
	}
	for _, name := range names {
		run, err := agentruntime.OpenRun(repo, name)
		if err != nil {
			return "", false, err
		}
		snapshot, err := run.Snapshot()
		if err != nil {
			return "", false, err
		}
		if contracts.String(snapshot.Input, "knowledge_action") != "apply" ||
			!strings.EqualFold(contracts.String(snapshot.Input, "proposal_sha256"), proposalSHA256) ||
			contracts.String(snapshot.Result, "status") != "PASS" ||
			contracts.String(snapshot.Result, "prev_run_id") != syncRun.RunID {
			continue
		}
		applied := map[string]bool{}
		for _, path := range contracts.StringSlice(snapshot.Result["applied"]) {
			applied[path] = true
		}
		complete := true
		for _, change := range candidate.Changes {
			if !applied[change.Path] {
				complete = false
				break
			}
			digest, err := normalizedKnowledgeFileSHA256(repo, change.Path)
			if err != nil || digest != change.AfterSHA256 {
				complete = false
				break
			}
		}
		if complete {
			return run.RunID, true, nil
		}
	}
	return "", false, nil
}

func normalizedKnowledgeFileSHA256(repo, relative string) (string, error) {
	data, truncated, err := contracts.ReadRegularFileWithin(
		repo, relative, maxKnowledgePolicyFileBytes,
	)
	if err != nil {
		return "", err
	}
	if truncated {
		return "", contracts.Errorf("知识文件超过大小上限：%s", relative)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return contracts.SHA256Bytes([]byte(text)), nil
}

func knowledgeRunNames(repo string) ([]string, error) {
	directory, err := contracts.OpenDirectoryRoot(repo, false)
	if err != nil {
		return nil, contracts.Errorf("无法打开业务仓：%v", err)
	}
	defer directory.Close()
	entries, err := fs.ReadDir(directory.FS(), "runs")
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, contracts.Errorf("无法读取运行记录：%v", err)
	}
	names := []string{}
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), "-knowledge-") {
			names = append(names, entry.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	return names, nil
}
