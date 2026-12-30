package main

import (
	"fmt"
	"io"

	"tayamaagent.local/platform/observability"
)

func runObservability(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "status" {
		fmt.Fprintln(stderr, "用法：tayama-workflow observability status [--repo-root <目录>] [--limit <数量>]")
		return 2
	}
	flags := newFlagSet("observability status", stderr)
	repo := flags.String("repo-root", "", "")
	limit := flags.Int("limit", observability.DefaultStatusLimit, "")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *limit < 1 || *limit > observability.MaxStatusLimit {
		fmt.Fprintf(stderr, "--limit 必须在 1 到 %d 之间，或存在多余参数\n", observability.MaxStatusLimit)
		return 2
	}
	result, err := observability.Status(*repo, *limit)
	if err != nil {
		fmt.Fprintln(stderr, "错误："+err.Error())
		return 2
	}
	return writeJSONValue(result, "", stdout, stderr)
}
