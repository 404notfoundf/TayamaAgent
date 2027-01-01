package gate

import (
	"bytes"
	"math"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

type builtinGateSpec struct {
	Runner string
	Modes  map[string]bool
	Areas  []string
}

var builtinGateSpecs = map[string]builtinGateSpec{
	"scope": {
		Runner: "script", Modes: map[string]bool{"admission": true}, Areas: []string{"any"},
	},
	"lint": {
		Runner: "script", Modes: map[string]bool{"admission": true}, Areas: []string{"code", "tests"},
	},
	"review": {
		Runner: "skill", Modes: map[string]bool{"admission": true}, Areas: []string{"any"},
	},
	"unit-test": {
		Runner: "script", Modes: map[string]bool{"admission": true, "release": true},
		Areas: []string{"code", "tests"},
	},
	"human-signoff": {
		Runner: "human", Modes: map[string]bool{"release": true}, Areas: []string{"any"},
	},
}

var allowedModes = map[string]bool{"admission": true, "release": true}
var allowedGateAreas = map[string]bool{"any": true, "code": true, "tests": true, "docs": true}
var customGateIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)

const (
	maxRegistryBytes      int64 = 1 << 20
	maxCustomCommandBytes       = 8 << 10
	maxGateIDLength             = 40
	registryPath                = "gates/registry.yml"
)

type GateConfig struct {
	ID             string
	Modes          []string
	Runner         string
	Required       bool
	Custom         bool
	Command        string
	TimeoutSeconds float64
	Areas          []string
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
	number, ok := positiveSeconds(value)
	if !ok {
		return 0, contracts.Errorf("注册表 timeouts.%s 必须是正数", name)
	}
	return number, nil
}

func positiveSeconds(value any) (float64, bool) {
	if _, isBool := value.(bool); isBool {
		return 0, false
	}
	number, ok := contracts.Float(value)
	if !ok || number <= 0 || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func validateGateFields(id string, item map[string]any, custom bool) error {
	for key := range item {
		switch key {
		case "id", "modes", "runner", "required":
			continue
		case "command", "timeout_seconds", "areas":
			if !custom {
				return contracts.Errorf("内置 Gate %s 不支持字段 %s", id, key)
			}
		default:
			return contracts.Errorf("Gate %s 不支持字段 %s", id, key)
		}
	}
	return nil
}

func parseGateAreas(id string, value any) ([]string, error) {
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return nil, contracts.Errorf("Gate %s 的 areas 必须是非空列表", id)
	}
	result := []string{}
	seen := map[string]bool{}
	for _, raw := range items {
		area, ok := raw.(string)
		if !ok || !allowedGateAreas[area] || seen[area] {
			return nil, contracts.Errorf("Gate %s 的 areas 只能是 any、code、tests 或 docs，且不能重复", id)
		}
		seen[area] = true
		result = append(result, area)
	}
	if seen["any"] && len(result) != 1 {
		return nil, contracts.Errorf("Gate %s 的 areas 中 any 不能与其他区域组合", id)
	}
	return result, nil
}

func parseGateCommand(id string, value any) (string, error) {
	command, ok := value.(string)
	if !ok || strings.TrimSpace(command) == "" {
		return "", contracts.Errorf("Gate %s 必须声明非空字符串 command", id)
	}
	if strings.ContainsRune(command, '\x00') {
		return "", contracts.Errorf("Gate %s 的 command 不能包含 NUL", id)
	}
	if len([]byte(command)) > maxCustomCommandBytes {
		return "", contracts.Errorf("Gate %s 的 command 超过 %d 字节大小上限", id, maxCustomCommandBytes)
	}
	return command, nil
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
		id, idOK := item["id"].(string)
		if !idOK || id == "" {
			return Registry{}, contracts.Errorf("注册表 Gate id 必须是非空字符串")
		}
		if seen[id] {
			return Registry{}, contracts.Errorf("注册表 Gate 重复：%s", id)
		}
		seen[id] = true
		spec, builtin := builtinGateSpecs[id]
		custom := !builtin
		if custom {
			if id == "registry" {
				return Registry{}, contracts.Errorf("自定义 Gate 不能使用保留 id：%s", id)
			}
			if len(id) > maxGateIDLength || !customGateIDPattern.MatchString(id) {
				return Registry{}, contracts.Errorf(
					"自定义 Gate id 必须是 1-%d 位小写 kebab-case：%s", maxGateIDLength, id,
				)
			}
		}
		if err := validateGateFields(id, item, custom); err != nil {
			return Registry{}, err
		}
		modesRaw, ok := item["modes"].([]any)
		if !ok || len(modesRaw) == 0 {
			return Registry{}, contracts.Errorf("Gate %s 的 modes 不正确", id)
		}
		modes := []string{}
		seenModes := map[string]bool{}
		for _, mode := range modesRaw {
			text, ok := mode.(string)
			if !ok || !allowedModes[text] || seenModes[text] || (builtin && !spec.Modes[text]) {
				return Registry{}, contracts.Errorf("Gate %s 的 modes 不正确", id)
			}
			seenModes[text] = true
			modes = append(modes, text)
		}
		runner, _ := item["runner"].(string)
		if builtin && runner != spec.Runner {
			return Registry{}, contracts.Errorf("Gate %s 的 runner 应为 %s", id, spec.Runner)
		}
		if custom && runner != "script" {
			return Registry{}, contracts.Errorf("自定义 Gate %s 的 runner 只能是 script", id)
		}
		required := true
		if value, exists := item["required"]; exists {
			required, ok = value.(bool)
			if !ok {
				return Registry{}, contracts.Errorf("Gate %s 的 required 必须是布尔值", id)
			}
		}
		config := GateConfig{
			ID: id, Modes: modes, Runner: runner, Required: required, Custom: custom,
		}
		if custom {
			command, err := parseGateCommand(id, item["command"])
			if err != nil {
				return Registry{}, err
			}
			config.Command = command
			if value, exists := item["timeout_seconds"]; exists {
				timeout, ok := positiveSeconds(value)
				if !ok {
					return Registry{}, contracts.Errorf("Gate %s 的 timeout_seconds 必须是正数", id)
				}
				config.TimeoutSeconds = timeout
			}
			config.Areas = []string{"any"}
			if value, exists := item["areas"]; exists {
				areas, err := parseGateAreas(id, value)
				if err != nil {
					return Registry{}, err
				}
				config.Areas = areas
			}
		} else {
			config.Areas = append([]string(nil), spec.Areas...)
		}
		gates = append(gates, config)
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
		if strings.TrimSpace(key) == "" || strings.TrimSpace(key) != key ||
			strings.ContainsRune(key, '\x00') || len([]byte(key)) > maxCustomCommandBytes {
			return Registry{}, contracts.Errorf(
				"注册表 commands 的键必须非空、无 NUL、无首尾空白且不超过 %d 字节大小上限",
				maxCustomCommandBytes,
			)
		}
		text, ok := value.(string)
		if !ok {
			return Registry{}, contracts.Errorf("注册表 commands 的值必须是字符串")
		}
		if strings.ContainsRune(text, '\x00') || len([]byte(text)) > maxCustomCommandBytes {
			return Registry{}, contracts.Errorf(
				"注册表 commands.%s 不能包含 NUL 或超过 %d 字节大小上限", key, maxCustomCommandBytes,
			)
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
	for _, gate := range gates {
		if gate.Custom && gate.TimeoutSeconds > runSeconds {
			return Registry{}, contracts.Errorf(
				"Gate %s 的 timeout_seconds 不能超过 timeouts.run_seconds", gate.ID,
			)
		}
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
