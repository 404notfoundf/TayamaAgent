package gate

import (
	"strings"

	contracts "tayamaagent.local/platform/contracts"
)

// ParseExpectedFinding accepts severity|file|keyword1,keyword2.
func ParseExpectedFinding(spec string) (map[string]any, error) {
	parts := strings.SplitN(spec, "|", 3)
	if len(parts) < 2 {
		return nil, contracts.Errorf("--expected-finding 格式应为 severity|file|keyword1,keyword2")
	}
	severity := strings.ToUpper(strings.TrimSpace(parts[0]))
	file := strings.TrimSpace(parts[1])
	if severity == "" || file == "" {
		return nil, contracts.Errorf("--expected-finding 必须包含 severity 和 file")
	}
	contains := []string{}
	if len(parts) == 3 {
		for _, item := range strings.Split(parts[2], ",") {
			if item = strings.TrimSpace(item); item != "" {
				contains = append(contains, item)
			}
		}
	}
	return map[string]any{
		"severity": severity,
		"file":     file,
		"contains": contains,
	}, nil
}
