package main

import (
	"fmt"
	"io"
	"strings"

	"tayamaagent.local/platform/insights"
)

func runInsights(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：tayama-workflow insights <archive|report> [options]")
		return 2
	}
	action := args[0]
	flags := newFlagSet("insights "+action, stderr)
	repo := flags.String("repo-root", "", "")
	outputFile := flags.String("output", "", "")
	switch action {
	case insights.ActionArchive:
		sessionFile := flags.String("session", "", "")
		sessionFormat := flags.String("format", insights.SessionFormatAuto, "")
		consent := flags.Bool("consent", false, "")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 || *sessionFile == "" || !*consent {
			fmt.Fprintln(stderr, "缺少 --session 或 --consent，或存在多余参数")
			return 2
		}
		session, err := insights.LoadSessionWithFormat(*sessionFile, *sessionFormat)
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		result, err := insights.Archive(*repo, session, *consent)
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		return writeJSONValue(result, *outputFile, stdout, stderr)
	case insights.ActionReport:
		trends := []insights.TrendRequest{}
		historyDir := flags.String("history-dir", "", "")
		maxArchives := flags.Int("max-archives", insights.DefaultMaxArchives, "")
		flags.Func("case", "", func(value string) error {
			agent, caseName, ok := strings.Cut(value, ":")
			if !ok || strings.TrimSpace(agent) == "" || strings.TrimSpace(caseName) == "" {
				return fmt.Errorf("必须是 diagnose:<Case> 或 gate:<Case>")
			}
			trends = append(trends, insights.TrendRequest{Agent: agent, Case: caseName})
			return nil
		})
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 0 {
			return 2
		}
		if *maxArchives < 1 || *maxArchives > insights.MaxArchiveScanLimit {
			fmt.Fprintf(stderr, "--max-archives 必须在 1 到 %d 之间\n", insights.MaxArchiveScanLimit)
			return 2
		}
		result, err := insights.Report(*repo, insights.ReportOptions{
			Trends: trends, HistoryDir: *historyDir, MaxArchives: *maxArchives,
		})
		if err != nil {
			fmt.Fprintln(stderr, "错误："+err.Error())
			return 2
		}
		return writeJSONValue(result, *outputFile, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "未知洞察命令："+action)
		return 2
	}
}
