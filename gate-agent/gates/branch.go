package gate

import (
	"strconv"
	"strings"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

func SyncBranch(repoRoot, strategy string) (map[string]any, error) {
	if strategy != "merge" && strategy != "rebase" {
		return nil, contracts.Errorf("--strategy 必须是 merge 或 rebase")
	}
	root, err := agentruntime.BusinessRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	repo := root
	if top, ok, topErr := agentruntime.Toplevel(root); topErr != nil {
		return nil, topErr
	} else if ok {
		repo = top
	} else {
		return nil, contracts.Errorf("业务仓不是 git 仓库")
	}
	config, err := LoadRegistry(repo)
	if err != nil {
		return nil, err
	}
	status, err := agentruntime.MustGit(repo, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(status) != "" {
		return nil, contracts.Errorf("同步前工作区必须干净；请先提交或清理改动")
	}
	branch, err := agentruntime.MustGit(repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return nil, contracts.Errorf("当前处于 detached HEAD，不能同步分支")
	}
	_, ref, _, err := MergeBase(repo, config.Baseline)
	if err != nil {
		return nil, err
	}
	countText, err := agentruntime.MustGit(repo, "rev-list", "--count", "HEAD.."+ref)
	if err != nil {
		return nil, err
	}
	behind, _ := strconv.Atoi(strings.TrimSpace(countText))
	if behind == 0 {
		return map[string]any{
			"status": "SKIPPED", "branch": strings.TrimSpace(branch), "baseline_ref": ref,
			"strategy": strategy, "behind": 0,
		}, nil
	}
	args := []string{"merge", "--no-edit", ref}
	abort := []string{"merge", "--abort"}
	if strategy == "rebase" {
		args = []string{"rebase", ref}
		abort = []string{"rebase", "--abort"}
	}
	result, err := agentruntime.Git(repo, args...)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		detail := strings.TrimSpace(result.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(result.Stdout)
		}
		_, _ = agentruntime.Git(repo, abort...)
		return nil, contracts.Errorf("%s 同步失败，已中止并恢复同步前状态：%s", strategy, detail)
	}
	head, err := agentruntime.MustGit(repo, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status": "PASS", "branch": strings.TrimSpace(branch), "baseline_ref": ref,
		"strategy": strategy, "behind": behind, "head": strings.TrimSpace(head),
	}, nil
}
