package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"tayamaagent.local/platform/contracts"
	"tayamaagent.local/platform/observability"
	"tayamaagent.local/platform/workflow"
)

var version = "dev"

func main() {
	observability.EnableTraceExport()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet("tayama-workflow "+name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	return flags
}

func output(view workflow.View, err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(view); err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	return 0
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：tayama-workflow <start|status|resume|finish|attach|signoff|ci|quality|knowledge|cache|insights|observability|version> [options]")
		return 2
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Fprintf(stdout, "tayama-workflow %s\n", version)
		return 0
	}
	switch args[0] {
	case "start":
		flags := newFlagSet("start", stderr)
		repo := flags.String("repo-root", "", "")
		task := flags.String("task", "", "")
		reference := flags.String("reference", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *task == "" {
			fmt.Fprintln(stderr, "缺少 --task，或存在多余参数")
			return 2
		}
		view, err := workflow.Start(*repo, *task, *reference)
		return output(view, err, stdout, stderr)

	case "status", "resume":
		flags := newFlagSet(args[0], stderr)
		repo := flags.String("repo-root", "", "")
		workflowID := flags.String("workflow", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *workflowID == "" {
			fmt.Fprintln(stderr, "缺少 --workflow，或存在多余参数")
			return 2
		}
		view, err := workflow.Open(*repo, *workflowID)
		return output(view, err, stdout, stderr)

	case "finish":
		flags := newFlagSet("finish", stderr)
		repo := flags.String("repo-root", "", "")
		workflowID := flags.String("workflow", "", "")
		step := flags.String("step", "", "")
		outcome := flags.String("outcome", "", "")
		outputFile := flags.String("output", "", "")
		detail := flags.String("detail", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *workflowID == "" || *step == "" || *outcome == "" || *outputFile == "" {
			fmt.Fprintln(stderr, "缺少 --workflow、--step、--outcome 或 --output，或存在多余参数")
			return 2
		}
		view, err := workflow.Finish(*repo, *workflowID, *step, *outcome, *outputFile, *detail)
		return output(view, err, stdout, stderr)

	case "attach":
		flags := newFlagSet("attach", stderr)
		repo := flags.String("repo-root", "", "")
		workflowID := flags.String("workflow", "", "")
		runID := flags.String("run-id", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *workflowID == "" || *runID == "" {
			fmt.Fprintln(stderr, "缺少 --workflow 或 --run-id，或存在多余参数")
			return 2
		}
		view, err := workflow.Attach(*repo, *workflowID, *runID)
		return output(view, err, stdout, stderr)

	case "signoff":
		flags := newFlagSet("signoff", stderr)
		repo := flags.String("repo-root", "", "")
		workflowID := flags.String("workflow", "", "")
		by := flags.String("by", "", "")
		comment := flags.String("comment", "", "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *workflowID == "" || *by == "" {
			fmt.Fprintln(stderr, "缺少 --workflow 或 --by，或存在多余参数")
			return 2
		}
		view, err := workflow.Signoff(*repo, *workflowID, *by, *comment)
		return output(view, err, stdout, stderr)

	case "ci":
		return runCI(args[1:], stdout, stderr)

	case "quality":
		return runQuality(args[1:], stdout, stderr)

	case "knowledge":
		return runKnowledge(args[1:], stdout, stderr)

	case "cache":
		return runCache(args[1:], stdout, stderr)

	case "insights":
		return runInsights(args[1:], stdout, stderr)

	case "observability":
		return runObservability(args[1:], stdout, stderr)

	default:
		fmt.Fprintln(stderr, "未知命令："+args[0])
		return 2
	}
}

func writeJSONValue(value any, path string, stdout, stderr io.Writer) int {
	if path != "" {
		if err := contracts.WriteRedactedJSON(path, value); err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		return 0
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	return 0
}
