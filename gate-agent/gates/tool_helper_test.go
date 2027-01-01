package gate

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

var constantReturn = regexp.MustCompile(`(?m)^\s*return\s+(-?\d+)\s*$`)

func TestGateToolHelper(t *testing.T) {
	arguments := helperArguments()
	if len(arguments) == 0 {
		return
	}
	fail := func() {
		os.Exit(1)
	}
	switch arguments[0] {
	case "adapter":
		if len(arguments) != 4 {
			fail()
		}
		if _, present := os.LookupEnv("TAYAMA_ADAPTER_OUTPUT"); present {
			fail()
		}
		var prompt []byte
		var err error
		if promptPath := os.Getenv("TAYAMA_ADAPTER_PROMPT"); promptPath != "" {
			prompt, err = os.ReadFile(promptPath)
		} else {
			prompt, err = io.ReadAll(os.Stdin)
		}
		if err != nil {
			fail()
		}
		if strings.Contains(string(prompt), "平台 Harness Skill 独立执行") {
			body := []byte(`{
  "conclusion": {
    "summary": "平台独立核对完成",
    "artifact": "## Spec\n百分比字段按 0-100 语义换算。\n## Standards\n实现必须除以 100 且保留现有测试约束。"
  },
  "evidence_refs": ["evidence/diff.patch"],
  "model": {"provider": "test", "name": "gate-primary-harness", "version": "1", "parameters": {}},
  "cost": {"amount": 0.05, "currency": "USD", "source": "runner-telemetry"}
}`)
			if writeGateRunnerFixture(os.Getenv("TAYAMA_ADAPTER_OUTPUT"), body) != nil {
				fail()
			}
			os.Exit(0)
		}
		grader := strings.Contains(string(prompt), "门禁结论质量评分器")
		advisor := strings.Contains(string(prompt), "门禁 Agent 独立 Advisor")
		if !grader && !advisor && !strings.Contains(string(prompt), arguments[3]) {
			fail()
		}
		encoded := arguments[1]
		if grader {
			encoded = arguments[2]
		}
		body, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || writeGateRunnerFixture(os.Getenv("TAYAMA_ADAPTER_OUTPUT"), body) != nil {
			fail()
		}
		os.Exit(0)
	case "python":
		if len(arguments) < 2 {
			fail()
		}
		// The case backtests exercise gate aggregation, not Python itself.
		// Real production runs still use the discovered Python executable.
		test, _ := os.ReadFile(filepath.Join("tests", "test_price.py"))
		source, _ := os.ReadFile(filepath.Join("src", "price.py"))
		if strings.Contains(string(test), "discount(100, 15), 15") &&
			strings.Contains(string(source), "return amount * percent\n") {
			fmt.Fprintln(os.Stderr, `File "tests/test_price.py", line 7`)
			fail()
		}
		return
	case "npm":
		fmt.Fprintln(os.Stderr, "'vitest' is not recognized as an internal or external command,")
		fmt.Fprintln(os.Stderr, "operable program or batch file.")
		fail()
	case "lint":
		paths, err := filepath.Glob(filepath.Join("src", "*.py"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			fail()
		}
		sort.Strings(paths)
		found := false
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				fail()
			}
			for index, line := range strings.Split(string(data), "\n") {
				if strings.Contains(line, "TODO") {
					fmt.Printf("%s:%d:1: X001 禁止 TODO\n", filepath.ToSlash(path), index+1)
					found = true
				}
			}
		}
		if found {
			fail()
		}
	case "unittest", "unittest-slow":
		if arguments[0] == "unittest-slow" && len(arguments) > 1 {
			delay, _ := strconv.ParseFloat(arguments[1], 64)
			time.Sleep(time.Duration(delay * float64(time.Second)))
		}
		data, _ := os.ReadFile(filepath.Join("src", "price.py"))
		match := constantReturn.FindSubmatch(data)
		if len(match) == 2 && string(match[1]) != "0" {
			fmt.Fprintln(os.Stderr, `File "tests/test_price.py", line 4`)
			fail()
		}
	case "sleep":
		if len(arguments) < 2 {
			fail()
		}
		delay, _ := strconv.ParseFloat(arguments[1], 64)
		time.Sleep(time.Duration(delay * float64(time.Second)))
	case "print":
		fmt.Println(strings.Join(arguments[1:], " "))
	case "write":
		if len(arguments) < 3 || os.WriteFile(arguments[1], []byte(arguments[2]), 0o644) != nil {
			fail()
		}
	case "write-fail":
		if len(arguments) < 3 || os.WriteFile(arguments[1], []byte(arguments[2]), 0o644) != nil {
			fail()
		}
		os.Exit(7)
	case "cache-env":
		if len(arguments) != 1 {
			fail()
		}
		for _, name := range []string{
			"NPM_CONFIG_CACHE", "PIP_CACHE_DIR", "UV_CACHE_DIR",
			"MAVEN_OPTS", "GRADLE_USER_HOME", "GRADLE_RO_DEP_CACHE",
		} {
			fmt.Printf("%s=%s\n", name, os.Getenv(name))
		}
		if _, present := os.LookupEnv("TAYAMA_DEPENDENCY_CACHE_DIR"); present {
			fmt.Println("configuration-leaked")
			fail()
		}
		gradleCache := os.Getenv("GRADLE_RO_DEP_CACHE")
		if gradleCache == "" {
			fail()
		}
		data, err := os.ReadFile(filepath.Join(gradleCache, "marker.txt"))
		if err != nil {
			fail()
		}
		fmt.Printf("gradle-marker=%s\n", strings.TrimSpace(string(data)))
		gradleWritable := os.WriteFile(filepath.Join(gradleCache, "write-probe"), []byte("x"), 0o644) == nil
		fmt.Printf("gradle-cache-writable=%t\n", gradleWritable)
		if gradleWritable {
			fmt.Println("cache-was-writable")
			fail()
		}
		decoy, err := os.ReadFile(filepath.Join(filepath.Dir(gradleCache), "decoy.txt"))
		if err == nil {
			fmt.Printf("cache-root-decoy-visible=%s\n", strings.TrimSpace(string(decoy)))
			fail()
		}
		fmt.Println("cache-root-decoy=blocked")
		npmCache := os.Getenv("NPM_CONFIG_CACHE")
		npmMarker, err := os.ReadFile(filepath.Join(npmCache, "marker.txt"))
		if err != nil {
			fail()
		}
		fmt.Printf("npm-marker=%s\n", strings.TrimSpace(string(npmMarker)))
		writable := os.WriteFile(filepath.Join(npmCache, "write-probe"), []byte("x"), 0o644) == nil
		fmt.Printf("npm-cache-writable=%t\n", writable)
		if !writable {
			fail()
		}
		gradleHome := os.Getenv("GRADLE_USER_HOME")
		if err := os.MkdirAll(gradleHome, 0o755); err != nil {
			fail()
		}
		if err := os.WriteFile(filepath.Join(gradleHome, "write-probe"), []byte("x"), 0o644); err != nil {
			fail()
		}
		fmt.Println("gradle-user-home-writable=true")
	case "-m":
		module := ""
		if len(arguments) > 1 {
			module = arguments[1]
		}
		fmt.Fprintf(os.Stderr, "No module named '%s'\n", module)
		fail()
	default:
		fmt.Fprintln(os.Stderr, "unsupported helper command")
		fail()
	}
}

func writeGateRunnerFixture(path string, response []byte) error {
	value := map[string]any{}
	if err := json.Unmarshal(response, &value); err != nil {
		return err
	}
	model, _ := value["model"].(map[string]any)
	text := func(key, fallback string) string {
		if item, ok := model[key].(string); ok && strings.TrimSpace(item) != "" {
			return item
		}
		return fallback
	}
	modelName := text("name", "gate-test-model")
	modelVersion := text("version", "1")
	modelProvider := text("provider", "runner")
	modelParameters := map[string]any{}
	if parameters, ok := model["parameters"].(map[string]any); ok {
		for key, item := range parameters {
			modelParameters[key] = item
		}
	}
	payload := map[string]any{}
	for key, item := range value {
		if key != "model" && key != "cost" {
			payload[key] = item
		}
	}
	envelope := map[string]any{
		"protocol": "tayama-runner/v1", "status": "success", "payload": payload,
		"telemetry": map[string]any{
			"adapter": "test-runner", "session_id": "gate-adapter-session",
			"request_id": "gate-adapter-request", "duration_ms": 12, "turns": 1,
			"model": map[string]any{
				"provider": modelProvider, "name": modelName,
				"version": modelVersion, "parameters": modelParameters,
			},
			"usage": map[string]any{
				"input_tokens": 8, "output_tokens": 2, "cache_read_tokens": 0,
				"cache_write_tokens": 0, "reasoning_tokens": 0, "total_tokens": 10,
			},
			"tool_calls": []any{},
			"cost":       map[string]any{"amount": 0, "currency": "USD", "known": false},
		},
	}
	if _, exists := value["cost"]; !exists {
		delete(envelope["telemetry"].(map[string]any), "cost")
	}
	output, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	if path == "" {
		_, err = os.Stdout.Write(output)
		return err
	}
	return os.WriteFile(path, output, 0o644)
}

func helperArguments() []string {
	for index, argument := range os.Args {
		if argument == "--" {
			return os.Args[index+1:]
		}
	}
	return nil
}
