package gate

import (
	"encoding/base64"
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
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil {
			fail()
		}
		grader := strings.Contains(string(prompt), "门禁结论质量评分器")
		if !grader && !strings.Contains(string(prompt), arguments[3]) {
			fail()
		}
		encoded := arguments[1]
		if grader {
			encoded = arguments[2]
		}
		body, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || os.WriteFile(os.Getenv("TAYAMA_ADAPTER_OUTPUT"), body, 0o644) != nil {
			fail()
		}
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

func helperArguments() []string {
	for index, argument := range os.Args {
		if argument == "--" {
			return os.Args[index+1:]
		}
	}
	return nil
}
