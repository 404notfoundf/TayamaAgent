package gate

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	contracts "tayamaagent.local/platform/contracts"
)

func customGateDefinition(id string) map[string]any {
	return map[string]any{
		"id": id, "modes": []any{"admission"}, "runner": "script",
		"required": true, "command": "echo custom gate passed",
	}
}

func customGateDocument(gate map[string]any) map[string]any {
	return map[string]any{
		"commands": map[string]any{"lint": "echo lint", "test": "echo test"},
		"gates": []any{
			map[string]any{
				"id": "scope", "modes": []any{"admission"}, "runner": "script", "required": true,
			},
			gate,
		},
	}
}

func marshalRegistry(t *testing.T, value map[string]any) []byte {
	t.Helper()
	body, err := yaml.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestParseRegistryCustomScriptGate(t *testing.T) {
	gate := customGateDefinition("type-check")
	gate["required"] = false
	gate["timeout_seconds"] = 12.5
	gate["areas"] = []any{"code", "tests"}
	config, err := parseRegistry(marshalRegistry(t, customGateDocument(gate)))
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Gates) != 2 {
		t.Fatalf("Gate 数量不正确：%+v", config.Gates)
	}
	custom := config.Gates[1]
	if !custom.Custom || custom.ID != "type-check" || custom.Runner != "script" ||
		custom.Required || custom.Command != "echo custom gate passed" ||
		custom.TimeoutSeconds != 12.5 ||
		!reflect.DeepEqual(custom.Areas, []string{"code", "tests"}) {
		t.Fatalf("自定义 Gate 解析结果不正确：%+v", custom)
	}

	defaults, err := parseRegistry(
		marshalRegistry(t, customGateDocument(customGateDefinition("security-audit"))),
	)
	if err != nil {
		t.Fatal(err)
	}
	fallback := defaults.Gates[1]
	if !fallback.Required || fallback.TimeoutSeconds != 0 ||
		!reflect.DeepEqual(fallback.Areas, []string{"any"}) {
		t.Fatalf("自定义 Gate 默认配置不正确：%+v", fallback)
	}
}

func TestParseRegistryRejectsUnsafeGateDefinitions(t *testing.T) {
	longID := strings.Repeat("a", maxGateIDLength+1)
	longCommand := strings.Repeat("x", maxCustomCommandBytes+1)
	tests := []struct {
		name string
		doc  func() map[string]any
		want string
	}{
		{
			name: "reserved id",
			doc:  func() map[string]any { return customGateDocument(customGateDefinition("registry")) },
			want: "保留 id",
		},
		{
			name: "invalid id",
			doc:  func() map[string]any { return customGateDocument(customGateDefinition("Type_Check")) },
			want: "kebab-case",
		},
		{
			name: "id too long",
			doc:  func() map[string]any { return customGateDocument(customGateDefinition(longID)) },
			want: "kebab-case",
		},
		{
			name: "missing id",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				delete(gate, "id")
				return customGateDocument(gate)
			},
			want: "id 必须是非空字符串",
		},
		{
			name: "duplicate custom id",
			doc: func() map[string]any {
				doc := customGateDocument(customGateDefinition("type-check"))
				doc["gates"] = append(doc["gates"].([]any), customGateDefinition("type-check"))
				return doc
			},
			want: "重复",
		},
		{
			name: "duplicate builtin id",
			doc: func() map[string]any {
				scope := map[string]any{
					"id": "scope", "modes": []any{"admission"}, "runner": "script",
				}
				doc := customGateDocument(customGateDefinition("type-check"))
				doc["gates"] = append(doc["gates"].([]any), scope)
				return doc
			},
			want: "重复",
		},
		{
			name: "builtin cannot be overridden",
			doc: func() map[string]any {
				return customGateDocument(map[string]any{
					"id": "lint", "modes": []any{"admission"}, "runner": "script",
					"command": "echo override",
				})
			},
			want: "不支持字段 command",
		},
		{
			name: "builtin runner is fixed",
			doc: func() map[string]any {
				return customGateDocument(map[string]any{
					"id": "lint", "modes": []any{"admission"}, "runner": "human",
				})
			},
			want: "runner 应为 script",
		},
		{
			name: "builtin mode is fixed",
			doc: func() map[string]any {
				return customGateDocument(map[string]any{
					"id": "lint", "modes": []any{"release"}, "runner": "script",
				})
			},
			want: "modes 不正确",
		},
		{
			name: "custom runner must be script",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["runner"] = "skill"
				return customGateDocument(gate)
			},
			want: "只能是 script",
		},
		{
			name: "custom invalid mode",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["modes"] = []any{"manual"}
				return customGateDocument(gate)
			},
			want: "modes 不正确",
		},
		{
			name: "custom duplicate mode",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["modes"] = []any{"admission", "admission"}
				return customGateDocument(gate)
			},
			want: "modes 不正确",
		},
		{
			name: "custom invalid required",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["required"] = "yes"
				return customGateDocument(gate)
			},
			want: "required 必须是布尔值",
		},
		{
			name: "missing command",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				delete(gate, "command")
				return customGateDocument(gate)
			},
			want: "非空字符串 command",
		},
		{
			name: "command cannot borrow commands entry",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				delete(gate, "command")
				doc := customGateDocument(gate)
				doc["commands"].(map[string]any)["type-check"] = "echo borrowed"
				return doc
			},
			want: "非空字符串 command",
		},
		{
			name: "blank command",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["command"] = " \t "
				return customGateDocument(gate)
			},
			want: "非空字符串 command",
		},
		{
			name: "non-string command",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["command"] = []any{"echo", "no"}
				return customGateDocument(gate)
			},
			want: "非空字符串 command",
		},
		{
			name: "NUL command",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["command"] = "echo ok\x00bad"
				return customGateDocument(gate)
			},
			want: "NUL",
		},
		{
			name: "oversized command",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["command"] = longCommand
				return customGateDocument(gate)
			},
			want: "大小上限",
		},
		{
			name: "zero timeout",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["timeout_seconds"] = 0
				return customGateDocument(gate)
			},
			want: "timeout_seconds 必须是正数",
		},
		{
			name: "boolean timeout",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["timeout_seconds"] = true
				return customGateDocument(gate)
			},
			want: "timeout_seconds 必须是正数",
		},
		{
			name: "timeout beyond run budget",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["timeout_seconds"] = 601
				return customGateDocument(gate)
			},
			want: "不能超过 timeouts.run_seconds",
		},
		{
			name: "empty areas",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["areas"] = []any{}
				return customGateDocument(gate)
			},
			want: "非空列表",
		},
		{
			name: "areas must be list",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["areas"] = "code"
				return customGateDocument(gate)
			},
			want: "非空列表",
		},
		{
			name: "unknown area",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["areas"] = []any{"backend"}
				return customGateDocument(gate)
			},
			want: "any、code、tests 或 docs",
		},
		{
			name: "duplicate area",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["areas"] = []any{"code", "code"}
				return customGateDocument(gate)
			},
			want: "不能重复",
		},
		{
			name: "any combined with area",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["areas"] = []any{"any", "code"}
				return customGateDocument(gate)
			},
			want: "any 不能与其他区域组合",
		},
		{
			name: "unknown field",
			doc: func() map[string]any {
				gate := customGateDefinition("type-check")
				gate["description"] = "not part of the contract"
				return customGateDocument(gate)
			},
			want: "不支持字段 description",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseRegistry(marshalRegistry(t, test.doc()))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("注册表应被拒绝并包含 %q，实际：%v", test.want, err)
			}
		})
	}
}

func TestParseRegistryCommandBounds(t *testing.T) {
	for _, test := range []struct {
		name string
		key  string
		val  any
		want string
	}{
		{name: "empty key", key: "", val: "echo ok", want: "键必须非空"},
		{name: "padded key", key: " lint ", val: "echo ok", want: "首尾空白"},
		{name: "NUL key", key: "bad\x00key", val: "echo ok", want: "无 NUL"},
		{
			name: "oversized key", key: strings.Repeat("k", maxCustomCommandBytes+1),
			val: "echo ok", want: "大小上限",
		},
		{name: "NUL value", key: "lint", val: "echo ok\x00bad", want: "NUL"},
		{
			name: "oversized value", key: "lint",
			val: strings.Repeat("v", maxCustomCommandBytes+1), want: "大小上限",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := customGateDocument(customGateDefinition("type-check"))
			doc["commands"].(map[string]any)[test.key] = test.val
			_, err := parseRegistry(marshalRegistry(t, doc))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("commands 边界应被拒绝：%v", err)
			}
		})
	}
	for _, value := range []any{math.NaN(), math.Inf(1), true, 0, -1.0, "10"} {
		if _, ok := positiveSeconds(value); ok {
			t.Fatalf("非法秒数不应通过：%#v", value)
		}
	}
}

func registryGatesWithCustom(custom ...map[string]any) []any {
	gates := []any{
		map[string]any{
			"id": "scope", "modes": []any{"admission"}, "runner": "script", "required": true,
		},
		map[string]any{
			"id": "lint", "modes": []any{"admission"}, "runner": "script", "required": true,
		},
		map[string]any{
			"id": "review", "modes": []any{"admission"}, "runner": "skill", "required": true,
		},
		map[string]any{
			"id": "unit-test", "modes": []any{"admission", "release"},
			"runner": "script", "required": true,
		},
		map[string]any{
			"id": "human-signoff", "modes": []any{"release"}, "runner": "human", "required": true,
		},
	}
	for _, gate := range custom {
		gates = append(gates, gate)
	}
	return gates
}

func TestCustomGatesRunInAdmissionWithIndependentEvidence(t *testing.T) {
	t.Run("success records metadata and logs", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			gate := map[string]any{
				"id": "type-check", "modes": []any{"admission"}, "runner": "script",
				"required": true, "command": item.command("print", "type-check passed"),
				"areas": []any{"code"},
			}
			item.registry(item.command("lint"), item.command("unittest"), map[string]any{
				"gates": registryGatesWithCustom(gate),
			})
		})
		fixture.goodChange()
		result := fixture.admission("")
		if gateStatus(result, "type-check") != "PASS" {
			t.Fatalf("自定义 Gate 应通过：%v", result["gates"])
		}
		evidence := gateEvidence(t, fixture, contracts.String(result, "run_id"), "type-check")
		if evidence["custom"] != true || evidence["required"] != true ||
			contracts.String(evidence, "observed_area") != "code" ||
			!reflect.DeepEqual(contracts.StringSlice(evidence["areas"]), []string{"code"}) {
			t.Fatalf("自定义 Gate 元数据不正确：%v", evidence)
		}
		refs := contracts.StringSlice(evidence["evidence_refs"])
		if len(refs) != 1 || refs[0] != "evidence/type-check.log" {
			t.Fatalf("自定义 Gate 日志引用不正确：%v", refs)
		}
		logPath := filepath.Join(fixture.repo, "runs", contracts.String(result, "run_id"), refs[0])
		body, err := os.ReadFile(logPath)
		if err != nil || !strings.Contains(string(body), "type-check passed") {
			t.Fatalf("自定义 Gate 日志缺失：%q %v", body, err)
		}
	})

	t.Run("failure blocks independently from lint", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			gate := map[string]any{
				"id": "security-scan", "modes": []any{"admission"}, "runner": "script",
				"required": true, "command": item.command("write-fail", "scan.txt", "unsafe"),
			}
			item.registry(item.command("lint"), item.command("unittest"), map[string]any{
				"gates": registryGatesWithCustom(gate),
			})
		})
		fixture.goodChange()
		first := fixture.admission("")
		if gateStatus(first, "security-scan") != "BLOCKED" ||
			gateStatus(first, "lint") != "PASS" {
			t.Fatalf("自定义 Gate 失败应独立阻断：%v", first)
		}
		result := fixture.submit(first, cleanReview(nil))
		if resultStatus(result) != "BLOCKED" ||
			gateStatus(result, "security-scan") != "BLOCKED" ||
			gateStatus(result, "lint") != "PASS" {
			t.Fatalf("自定义 Gate 失败应独立阻断：%v", result)
		}
		findings := contracts.Objects(result["findings"])
		if len(findings) != 1 {
			t.Fatalf("失败结果应只有自定义 Gate finding：%v", findings)
		}
		item := findings[0]
		if contracts.String(item, "id") != "security-scan-1" ||
			contracts.String(item, "severity") != "HIGH" ||
			!reflect.DeepEqual(contracts.StringSlice(item["sources"]), []string{"security-scan"}) {
			t.Fatalf("自定义 Gate finding 混入或缺少归属：%v", item)
		}
		if _, err := os.Stat(filepath.Join(fixture.repo, "scan.txt")); !os.IsNotExist(err) {
			t.Fatal("自定义 Gate 修改了业务仓")
		}
	})

	t.Run("area mismatch skips without running command", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			gate := map[string]any{
				"id": "docs-only", "modes": []any{"admission"}, "runner": "script",
				"required": true, "command": item.command("write-fail", "docs.txt", "unexpected"),
				"areas": []any{"docs"},
			}
			item.registry(item.command("lint"), item.command("unittest"), map[string]any{
				"gates": registryGatesWithCustom(gate),
			})
		})
		fixture.goodChange()
		result := fixture.admission("")
		if gateStatus(result, "docs-only") != "SKIPPED" {
			t.Fatalf("area 不匹配时应跳过：%v", result["gates"])
		}
		evidence := gateEvidence(t, fixture, contracts.String(result, "run_id"), "docs-only")
		if contracts.String(evidence, "observed_area") != "code" ||
			!strings.Contains(contracts.String(evidence, "reason"), "不在 Gate docs-only 的 areas 中") {
			t.Fatalf("跳过原因未记录实际 area：%v", evidence)
		}
	})

	t.Run("per-gate timeout is honored", func(t *testing.T) {
		fixture := newGateFixtureWith(t, func(item *gateFixture) {
			gate := map[string]any{
				"id": "slow-scan", "modes": []any{"admission"}, "runner": "script",
				"required": true, "command": item.command("sleep", "30"),
				"timeout_seconds": 0.5,
			}
			item.registry(item.command("lint"), item.command("unittest"), map[string]any{
				"gates": registryGatesWithCustom(gate),
			})
		})
		fixture.goodChange()
		result := fixture.admission("")
		if gateStatus(result, "slow-scan") != "NOT_RUN" ||
			!strings.Contains(gateReason(t, fixture.repo, result, "slow-scan"), "超时") {
			t.Fatalf("自定义 Gate 超时限制未生效：%v", result["gates"])
		}
	})
}

func TestCustomGatesRunInReleaseAndRespectRequired(t *testing.T) {
	fixture := newGateFixtureWith(t, func(item *gateFixture) {
		required := map[string]any{
			"id": "release-check", "modes": []any{"release"}, "runner": "script",
			"required": true, "command": item.command("print", "release check passed"),
			"areas": []any{"code"},
		}
		optional := map[string]any{
			"id": "optional-audit", "modes": []any{"release"}, "runner": "script",
			"required": false, "command": item.command("write-fail", "audit.txt", "issue"),
			"areas": []any{"code"},
		}
		item.registry(item.command("lint"), item.command("unittest"), map[string]any{
			"gates": registryGatesWithCustom(required, optional),
		})
	})
	fixture.goodChange()
	admitted := fixture.submit(fixture.admission(""), cleanReview(nil))
	if resultStatus(admitted) != "PASS" {
		t.Fatalf("前置准入应通过：%v", admitted)
	}
	result := fixture.release("张三")
	if resultStatus(result) != "PASS" {
		t.Fatalf("非必需自定义 Gate 失败不应阻断准出：%v", result)
	}
	if checkStatus(result, "gate:release-check") != "PASS" ||
		checkStatus(result, "gate:optional-audit") != "BLOCKED" {
		t.Fatalf("准出自定义 Gate 检查项不正确：%v", result["checks"])
	}
	for _, name := range []string{"release-check", "optional-audit"} {
		evidence := gateEvidence(t, fixture, contracts.String(result, "run_id"), name)
		if evidence["custom"] != true || contracts.String(evidence, "observed_area") != "code" {
			t.Fatalf("准出自定义 Gate 证据不完整 %s：%v", name, evidence)
		}
	}
	findings := contracts.Objects(result["findings"])
	if len(findings) != 1 ||
		contracts.String(findings[0], "severity") != "MEDIUM" ||
		!reflect.DeepEqual(contracts.StringSlice(findings[0]["sources"]), []string{"optional-audit"}) {
		t.Fatalf("非必需 Gate finding 归属不正确：%v", findings)
	}
	if _, err := os.Stat(filepath.Join(fixture.repo, "audit.txt")); !os.IsNotExist(err) {
		t.Fatal("准出自定义 Gate 修改了业务仓")
	}
}

func TestCustomGateSkipAndAreaHelpers(t *testing.T) {
	gate := GateConfig{ID: "docs-only", Custom: true, Areas: []string{"docs"}}
	if !gateAllowsArea(gate, "docs") || gateAllowsArea(gate, "code") {
		t.Fatal("area 匹配逻辑反向")
	}
	if got := scriptGateSkipReason(gate, map[string]any{"kind": "code"}); !strings.Contains(got, "code") {
		t.Fatalf("skip reason 缺少 observed area：%s", got)
	}
}
