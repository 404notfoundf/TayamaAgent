#!/usr/bin/env sh
set -eu

agent_bin=${CODEX_AGENT_BIN:-codex}
export NO_COLOR=1
codex_home=
cleanup() {
    if [ -n "$codex_home" ]; then
        rm -rf "$codex_home"
    fi
}
trap cleanup EXIT HUP INT TERM

model=${TAYAMA_AGENT_MODEL:-}
case "${TAYAMA_ADAPTER_AGENT:-}" in
    *-advisor)
        if [ -n "${TAYAMA_ADVISOR_MODEL:-}" ]; then
            model=$TAYAMA_ADVISOR_MODEL
        fi
        ;;
esac
if [ -z "$model" ]; then
    printf 'Codex Runner 需要固定模型：请设置 TAYAMA_AGENT_MODEL 或 TAYAMA_ADVISOR_MODEL\n' >&2
    exit 2
fi
if [ -z "${TAYAMA_RUNNER_API_KEY:-}" ] && [ -z "${TAYAMA_RUNNER_AUTH_FILE:-}" ]; then
    printf 'Codex Runner 需要 TAYAMA_RUNNER_API_KEY 或 TAYAMA_RUNNER_AUTH_FILE\n' >&2
    exit 2
fi

codex_home=$(mktemp -d "${TMPDIR:-/tmp}/tayama-codex.XXXXXX")
chmod 700 "$codex_home"
if [ -n "${TAYAMA_RUNNER_AUTH_FILE:-}" ]; then
    if [ ! -f "$TAYAMA_RUNNER_AUTH_FILE" ] || [ -L "$TAYAMA_RUNNER_AUTH_FILE" ]; then
        printf 'Codex Runner AUTH_FILE 必须是普通文件\n' >&2
        exit 2
    fi
    cp -- "$TAYAMA_RUNNER_AUTH_FILE" "$codex_home/auth.json"
    chmod 600 "$codex_home/auth.json"
    unset TAYAMA_RUNNER_AUTH_FILE
elif ! printf '%s' "$TAYAMA_RUNNER_API_KEY" |
    CODEX_HOME="$codex_home" "$agent_bin" login --with-api-key >/dev/null; then
    printf 'Codex Runner 无法用受控 API Key 建立临时登录态\n' >&2
    exit 2
fi
export CODEX_HOME="$codex_home"
unset TAYAMA_RUNNER_API_KEY

provider=${TAYAMA_RUNNER_PROVIDER:-codex}
provider=$(printf '%s' "$provider" | tr -c 'A-Za-z0-9._:/-' '_')
version=$("$agent_bin" --version | head -n 1 | tr -c 'A-Za-z0-9._:/-' '_')
printf '{"type":"tayama_runner","protocol":"codex-cli-jsonl","model":{"provider":"%s","name":"%s","version":"%s","parameters":{}}}\n' \
    "$provider" "$model" "$version"

run_agent() {
    "$agent_bin" exec --json --ephemeral --sandbox read-only \
        --skip-git-repo-check --color never --ignore-user-config \
        --no-read-memories --no-subagents \
        --ignore-rules --model "$model" -
}

if [ -n "${TAYAMA_ADAPTER_PROMPT:-}" ]; then
    run_agent < "$TAYAMA_ADAPTER_PROMPT"
else
    run_agent
fi
