package main

import (
	"encoding/json"
	"fmt"
	"os"

	agentruntime "tayamaagent.local/platform/runtime"
)

func main() {
	repo := ""
	jsonRequested := false
	registryRef := ""
	baseline := ""
	for index := 1; index < len(os.Args); index++ {
		if os.Args[index] == "--repo-root" && index+1 < len(os.Args) {
			repo = os.Args[index+1]
		}
		if os.Args[index] == "--registry-ref" && index+1 < len(os.Args) {
			registryRef = os.Args[index+1]
		}
		if os.Args[index] == "--baseline" && index+1 < len(os.Args) {
			baseline = os.Args[index+1]
		}
		if os.Args[index] == "--json" {
			jsonRequested = true
		}
	}
	if repo == "" {
		fmt.Fprintln(os.Stderr, "缺少 --repo-root")
		os.Exit(2)
	}
	if !jsonRequested {
		fmt.Fprintln(os.Stderr, "缺少 --json")
		os.Exit(2)
	}
	payload := map[string]any{"mode": "admission"}
	if baseline != "" {
		payload["baseline"] = baseline
	}
	if registryRef != "" {
		payload["registry_ref"] = registryRef
	}
	run, err := agentruntime.CreateRun(repo, "gate", payload)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	result := map[string]any{
		"run_id": run.RunID, "mode": "admission", "status": "PARTIAL",
		"human_action": "submit_review",
	}
	if _, err := run.Finish(result, ""); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(3)
}
