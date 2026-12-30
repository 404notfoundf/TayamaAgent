package gate

import (
	"bytes"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

var runnerByGate = map[string]string{
	"scope": "script", "lint": "script", "review": "skill", "unit-test": "script", "human-signoff": "human",
}

var allowedModes = map[string]bool{"admission": true, "release": true}

const maxRegistryBytes int64 = 1 << 20
const registryPath = "gates/registry.yml"

type GateConfig struct {
	ID       string
	Modes    []string
	Runner   string
	Required bool
}

type Registry struct {
	Baseline        string
	BranchPolicy    string
	KnowledgePolicy string
	GateSeconds     float64
	RunSeconds      float64
	Commands        map[string]string
	Gates           []GateConfig
}

type registrySnapshot struct {
	Config Registry
	Data   []byte
	Source string
	Ref    string
	Commit string
	Blob   string
	SHA256 string
}

func (registry Registry) Select(mode string) []GateConfig {
	result := []GateConfig{}
	for _, item := range registry.Gates {
		for _, candidate := range item.Modes {
			if candidate == mode {
				result = append(result, item)
				break
			}
		}
	}
	return result
}

func mapping(value any, name string) (map[string]any, error) {
	if value == nil {
		return map[string]any{}, nil
	}
	item, ok := value.(map[string]any)
	if !ok {
		return nil, contracts.Errorf("注册表 %s 必须是对象", name)
	}
	return item, nil
}

func seconds(values map[string]any, name string, fallback float64) (float64, error) {
	value, exists := values[name]
	if !exists {
		return fallback, nil
	}
	if _, isBool := value.(bool); isBool {
		return 0, contracts.Errorf("注册表 timeouts.%s 必须是正数", name)
	}
	number, ok := contracts.Float(value)
	if !ok || number <= 0 {
		return 0, contracts.Errorf("注册表 timeouts.%s 必须是正数", name)
	}
	return number, nil
}

func LoadRegistry(repo string) (Registry, error) {
	data, truncated, err := contracts.ReadRegularFileWithin(
		repo, registryPath, maxRegistryBytes,
	)
	if err != nil {
		if os.IsNotExist(err) {
			return Registry{}, contracts.Errorf("业务仓缺少 gates/registry.yml")
		}
		return Registry{}, contracts.Errorf("注册表无法读取：%v", err)
	}
	if truncated {
		return Registry{}, contracts.Errorf("注册表超过 %d 字节大小上限", maxRegistryBytes)
	}
	return parseRegistry(data)
}

func parseRegistry(data []byte) (Registry, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return Registry{}, contracts.Errorf("注册表无法解析：%v", err)
	}
	gatesRaw, ok := raw["gates"].([]any)
	if !ok || len(gatesRaw) == 0 {
		return Registry{}, contracts.Errorf("注册表缺少 gates 列表")
	}
	gates := []GateConfig{}
	seen := map[string]bool{}
	for _, rawGate := range gatesRaw {
		item, ok := rawGate.(map[string]any)
		if !ok {
			return Registry{}, contracts.Errorf("注册表 Gate 未知或重复：nil")
		}
		id, _ := item["id"].(string)
		if id == "" || runnerByGate[id] == "" || seen[id] {
			display := any(nil)
			if item["id"] != nil {
				display = item["id"]
			}
			return Registry{}, contracts.Errorf("注册表 Gate 未知或重复：%v", display)
		}
		seen[id] = true
		modesRaw, ok := item["modes"].([]any)
		if !ok || len(modesRaw) == 0 {
			return Registry{}, contracts.Errorf("Gate %s 的 modes 不正确", id)
		}
		modes := []string{}
		for _, mode := range modesRaw {
			text, ok := mode.(string)
			if !ok || !allowedModes[text] {
				return Registry{}, contracts.Errorf("Gate %s 的 modes 不正确", id)
			}
			modes = append(modes, text)
		}
		runner, _ := item["runner"].(string)
		if runner != runnerByGate[id] {
			return Registry{}, contracts.Errorf("Gate %s 的 runner 应为 %s", id, runnerByGate[id])
		}
		required := true
		if value, exists := item["required"]; exists {
			required, ok = value.(bool)
			if !ok {
				return Registry{}, contracts.Errorf("Gate %s 的 required 必须是布尔值", id)
			}
		}
		gates = append(gates, GateConfig{ID: id, Modes: modes, Runner: runner, Required: required})
	}
	hasScope := false
	for _, item := range gates {
		for _, mode := range item.Modes {
			if item.ID == "scope" && mode == "admission" {
				hasScope = true
			}
		}
	}
	if !hasScope {
		return Registry{}, contracts.Errorf("注册表的 admission 必须包含 scope")
	}
	commandsRaw, err := mapping(raw["commands"], "commands")
	if err != nil {
		return Registry{}, err
	}
	commands := map[string]string{}
	for key, value := range commandsRaw {
		text, ok := value.(string)
		if !ok {
			return Registry{}, contracts.Errorf("注册表 commands 的值必须是字符串")
		}
		commands[key] = text
	}
	baseline := "default_branch"
	if value, exists := raw["baseline"]; exists {
		var ok bool
		baseline, ok = value.(string)
		if !ok {
			return Registry{}, contracts.Errorf("注册表 baseline 必须是字符串")
		}
	}
	timeouts, err := mapping(raw["timeouts"], "timeouts")
	if err != nil {
		return Registry{}, err
	}
	gateSeconds, err := seconds(timeouts, "gate_seconds", 300)
	if err != nil {
		return Registry{}, err
	}
	runSeconds, err := seconds(timeouts, "run_seconds", 600)
	if err != nil {
		return Registry{}, err
	}
	baselineValue := ""
	if baseline != "default_branch" {
		baselineValue = baseline
	}
	branchPolicy := "prompt"
	if value, exists := raw["branch_policy"]; exists {
		var ok bool
		branchPolicy, ok = value.(string)
		if !ok || (branchPolicy != "prompt" && branchPolicy != "block" && branchPolicy != "sync") {
			return Registry{}, contracts.Errorf("注册表 branch_policy 必须是 prompt、block 或 sync")
		}
	}
	knowledgePolicy := "off"
	if value, exists := raw["knowledge_policy"]; exists {
		var ok bool
		knowledgePolicy, ok = value.(string)
		if !ok || (knowledgePolicy != "off" && knowledgePolicy != "block") {
			return Registry{}, contracts.Errorf("注册表 knowledge_policy 必须是 off 或 block")
		}
	}
	return Registry{
		Baseline: baselineValue, BranchPolicy: branchPolicy, KnowledgePolicy: knowledgePolicy,
		GateSeconds: gateSeconds, RunSeconds: runSeconds,
		Commands: commands, Gates: gates,
	}, nil
}

func resolveCommit(repo, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", contracts.Errorf("可信注册表引用不能为空")
	}
	result, err := agentruntime.Git(
		repo, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}",
	)
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", contracts.Errorf("可信注册表引用不是有效提交：%s", ref)
	}
	commit := strings.TrimSpace(result.Stdout)
	if commit == "" {
		return "", contracts.Errorf("可信注册表引用没有解析为提交：%s", ref)
	}
	return commit, nil
}

func loadRegistryAtRef(repo, ref, source string) (registrySnapshot, error) {
	commit, err := resolveCommit(repo, ref)
	if err != nil {
		return registrySnapshot{}, err
	}
	return loadRegistryAtCommit(repo, commit, ref, source)
}

func loadRegistryAtCommit(repo, commit, ref, source string) (registrySnapshot, error) {
	tree, err := agentruntime.Git(
		repo, "ls-tree", "-z", commit, "--", registryPath,
	)
	if err != nil {
		return registrySnapshot{}, err
	}
	if tree.ExitCode != 0 {
		return registrySnapshot{}, contracts.Errorf(
			"无法读取提交 %s 的注册表：%s", commit, strings.TrimSpace(tree.Stderr),
		)
	}
	entries := strings.Split(strings.TrimSuffix(tree.Stdout, "\x00"), "\x00")
	if len(entries) != 1 || entries[0] == "" {
		return registrySnapshot{}, contracts.Errorf(
			"可信基线提交 %s 缺少普通文件 %s", commit, registryPath,
		)
	}
	metadata, path, ok := strings.Cut(entries[0], "\t")
	fields := strings.Fields(metadata)
	if !ok || path != registryPath || len(fields) != 3 ||
		(fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
		return registrySnapshot{}, contracts.Errorf(
			"可信基线提交 %s 的 %s 不是普通文件", commit, registryPath,
		)
	}
	blob := fields[2]
	result, err := agentruntime.Git(repo, "cat-file", "blob", blob)
	if err != nil {
		return registrySnapshot{}, err
	}
	if result.ExitCode != 0 {
		return registrySnapshot{}, contracts.Errorf(
			"无法读取可信注册表 blob %s：%s", blob, strings.TrimSpace(result.Stderr),
		)
	}
	data := []byte(result.Stdout)
	if int64(len(data)) > maxRegistryBytes {
		return registrySnapshot{}, contracts.Errorf(
			"可信注册表超过 %d 字节大小上限", maxRegistryBytes,
		)
	}
	config, err := parseRegistry(data)
	if err != nil {
		return registrySnapshot{}, err
	}
	return registrySnapshot{
		Config: config, Data: data, Source: source, Ref: ref, Commit: commit,
		Blob: blob, SHA256: contracts.SHA256Bytes(data),
	}, nil
}

func registryCommitIsAncestor(repo, registryCommit, baselineCommit string) error {
	result, err := agentruntime.Git(
		repo, "merge-base", "--is-ancestor", registryCommit, baselineCommit,
	)
	if err != nil {
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	if result.ExitCode == 1 {
		return contracts.Errorf(
			"可信注册表提交 %s 不在基线提交 %s 的历史中", registryCommit, baselineCommit,
		)
	}
	return contracts.Errorf(
		"无法校验可信注册表历史关系：%s", strings.TrimSpace(result.Stderr),
	)
}
