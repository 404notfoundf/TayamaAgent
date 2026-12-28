package knowledge

import (
	"strings"

	"tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func Sync(root, baseline string, proposal *Proposal) (Result, error) {
	root, err := repositoryRoot(root)
	if err != nil {
		return Result{}, err
	}
	result := baseResult(ActionSync)
	explicit := strings.TrimSpace(baseline) != ""
	base, err := agentruntime.ResolveBaseline(root, strings.TrimSpace(baseline))
	if err != nil {
		return result, err
	}
	ref, err := agentruntime.BaselineRef(root, base, explicit)
	if err != nil {
		return result, err
	}
	baseCommit, err := agentruntime.MustGit(root, "rev-parse", ref+"^{commit}")
	if err != nil {
		return result, err
	}
	baseCommit = strings.TrimSpace(baseCommit)
	fingerprint, err := agentruntime.CodeFingerprint(root, baseCommit)
	if err != nil {
		return result, err
	}
	result.BaselineCommit = baseCommit
	result.CodeFingerprint = fingerprint
	files, err := agentruntime.ChangedFiles(root, ref)
	if err != nil {
		return result, err
	}
	result.ChangedFiles = files
	result.Evidence = []string{"knowledge/map.yml", "git:" + ref + "..worktree"}
	sourceChanged := false
	for _, name := range files {
		if name != "AGENTS.md" && !strings.HasPrefix(name, "knowledge/") {
			sourceChanged = true
			break
		}
	}
	if !sourceChanged {
		result.Status = "PASS"
		result.Decision = DecisionNoChange
		return result, nil
	}
	docs, unmapped, mapErr := AffectedDocs(root, files)
	if mapErr != nil {
		result.Status = "NEEDS_HUMAN"
		result.Decision = DecisionNeedsHuman
		result.Conflicts = []Conflict{{
			Code: "invalid_map", Path: "knowledge/map.yml", Message: mapErr.Error(),
		}}
		result.HumanAction = "fix_knowledge_map"
		return result, nil
	}
	result.AffectedDocs = docs
	for _, name := range unmapped {
		result.Conflicts = append(result.Conflicts, Conflict{
			Code: "unmapped_code", Path: name, Message: "代码路径没有对应知识文档",
		})
	}
	if proposal == nil {
		result.Status = "NEEDS_HUMAN"
		result.Decision = DecisionNeedsHuman
		if len(docs) > 0 {
			result.HumanAction = "update_affected_docs"
		} else {
			result.HumanAction = "add_knowledge_mapping"
		}
		return result, nil
	}
	if proposal.Action != "" && proposal.Action != ActionSync {
		return result, contracts.Errorf("同步候选的 action 必须是 sync")
	}
	allowed := map[string]bool{"AGENTS.md": true}
	for _, doc := range docs {
		allowed[doc] = true
	}
	inputs := []Change{}
	for _, change := range proposal.Changes {
		clean, pathErr := normalizeKnowledgePath(change.Path, true)
		if pathErr != nil {
			return result, pathErr
		}
		if !allowed[clean] {
			result.Conflicts = append(result.Conflicts, Conflict{
				Code: "out_of_scope", Path: clean, Message: "同步候选只能修改受影响文档或 AGENTS.md",
			})
			continue
		}
		inputs = append(inputs, change)
	}
	changes, patch, changeConflicts, err := prepareChanges(root, inputs, true)
	if err != nil {
		return result, err
	}
	result.Changes = changes
	result.ProposedPatch = patch
	result.Conflicts = append(result.Conflicts, changeConflicts...)
	if len(result.Conflicts) > 0 {
		result.Status = "NEEDS_HUMAN"
		result.Decision = DecisionNeedsHuman
		result.HumanAction = "resolve_sync_conflicts"
		return result, nil
	}
	if len(changes) == 0 {
		result.Status = "PASS"
		result.Decision = DecisionNoChange
		return result, nil
	}
	result.Status = "NEEDS_HUMAN"
	result.Decision = DecisionUpdate
	result.HumanAction = "review_knowledge_patch"
	return result, nil
}
