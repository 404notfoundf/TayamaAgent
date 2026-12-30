#!/usr/bin/env bash
set -euo pipefail

output=${RUNNER_TEMP:?RUNNER_TEMP 未设置}/tayama-ci-output.json
stderr_file=${RUNNER_TEMP:?RUNNER_TEMP 未设置}/tayama-ci-stderr.log
: > "$output"
: > "$stderr_file"

workflow_bin="$TAYAMA_BIN_DIR/tayama-workflow"
[[ -x "$workflow_bin" ]] || {
    printf 'Tayama Actions: 找不到可执行文件 %s\n' "$workflow_bin" >&2
    exit 2
}
export TAYAMA_GATE_BIN="$TAYAMA_BIN_DIR/tayama-gate"

args=(ci --repo-root "$TAYAMA_REPO_ROOT")
[[ -z "${TAYAMA_TASK:-}" ]] || args+=(--task "$TAYAMA_TASK")
[[ -z "${TAYAMA_REFERENCE:-}" ]] || args+=(--reference "$TAYAMA_REFERENCE")
[[ -z "${TAYAMA_BASELINE:-}" ]] || args+=(--baseline "$TAYAMA_BASELINE")
[[ -z "${TAYAMA_REGISTRY_REF:-}" ]] || args+=(--registry-ref "$TAYAMA_REGISTRY_REF")
[[ -z "${TAYAMA_WORKFLOW:-}" ]] || args+=(--workflow "$TAYAMA_WORKFLOW")
[[ -z "${TAYAMA_TIMEOUT_SECONDS:-}" ]] || args+=(--timeout-seconds "$TAYAMA_TIMEOUT_SECONDS")

set +e
"$workflow_bin" "${args[@]}" > "$output" 2> "$stderr_file"
code=$?
set -e

cat "$output"
if [[ -s "$stderr_file" ]]; then
    cat "$stderr_file" >&2
fi
{
    printf 'stdout_path=%s\n' "$output"
    printf 'stderr_path=%s\n' "$stderr_file"
    printf 'exit_code=%s\n' "$code"
} >> "${GITHUB_OUTPUT:?GITHUB_OUTPUT 未设置}"
exit "$code"
