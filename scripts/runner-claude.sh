#!/usr/bin/env sh
set -eu

agent_bin=${CLAUDE_AGENT_BIN:-claude}
export NO_COLOR=1
claude_home=
cleanup() {
    if [ -n "$claude_home" ]; then rm -rf -- "$claude_home"; fi
}
trap cleanup EXIT HUP INT TERM

model=${TAYAMA_AGENT_MODEL:-}
case "${TAYAMA_ADAPTER_AGENT:-}" in
    *-advisor) if [ -n "${TAYAMA_ADVISOR_MODEL:-}" ]; then model=$TAYAMA_ADVISOR_MODEL; fi ;;
esac
if [ -z "$model" ]; then
    printf 'Claude Runner 需要固定模型：请设置 TAYAMA_AGENT_MODEL 或 TAYAMA_ADVISOR_MODEL\n' >&2
    exit 2
fi
if [ -z "${TAYAMA_RUNNER_API_KEY:-}" ] && [ -z "${TAYAMA_RUNNER_AUTH_FILE:-}" ]; then
    printf 'Claude Runner 需要 TAYAMA_RUNNER_API_KEY 或 TAYAMA_RUNNER_AUTH_FILE\n' >&2
    exit 2
fi

claude_home=$(mktemp -d "${TMPDIR:-/tmp}/tayama-claude.XXXXXX")
chmod 700 "$claude_home"
export CLAUDE_CONFIG_DIR="$claude_home"
if [ -n "${TAYAMA_RUNNER_AUTH_FILE:-}" ]; then
    if [ ! -f "$TAYAMA_RUNNER_AUTH_FILE" ] || [ -L "$TAYAMA_RUNNER_AUTH_FILE" ]; then
        printf 'Claude Runner AUTH_FILE 必须是普通文件\n' >&2
        exit 2
    fi
    cp -- "$TAYAMA_RUNNER_AUTH_FILE" "$claude_home/.credentials.json"
    chmod 600 "$claude_home/.credentials.json"
    unset TAYAMA_RUNNER_AUTH_FILE
elif [ -n "${TAYAMA_RUNNER_API_KEY:-}" ]; then
    export ANTHROPIC_API_KEY=$TAYAMA_RUNNER_API_KEY
fi
unset TAYAMA_RUNNER_API_KEY

provider=${TAYAMA_RUNNER_PROVIDER:-anthropic}
provider=$(printf '%s' "$provider" | tr -c 'A-Za-z0-9._:/-' '_')
version=$("$agent_bin" --version | head -n 1 | tr -c 'A-Za-z0-9._:/-' '_')
printf '{"type":"tayama_runner","protocol":"claude-code-stream-json","model":{"provider":"%s","name":"%s","version":"%s","parameters":{}}}\n' \
    "$provider" "$model" "$version"

run_agent() {
    "$agent_bin" --print --output-format stream-json --verbose \
        --permission-mode plan --tools Read,Grep,Glob --no-session-persistence \
        --model "$model"
}
if [ -n "${TAYAMA_ADAPTER_PROMPT:-}" ]; then run_agent < "$TAYAMA_ADAPTER_PROMPT"; else run_agent; fi
