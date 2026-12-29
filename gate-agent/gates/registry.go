package gate

import (
	"bytes"
	"os"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
)

var runnerByGate = map[string]string{
	"scope": "script", "lint": "script", "review": "skill", "unit-test": "script", "human-signoff": "human",
}

var allowedModes = map[string]bool{"admission": true, "release": true}

const maxRegistryBytes int64 = 1 << 20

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
		repo, "gates/registry.yml", maxRegistryBytes,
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
