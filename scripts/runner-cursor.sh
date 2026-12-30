#!/usr/bin/env sh
set -eu

agent_bin=${CURSOR_AGENT_BIN:-agent}
export NO_COLOR=1
if [ -z "${CURSOR_API_KEY:-}" ] && [ -n "${TAYAMA_RUNNER_API_KEY:-}" ]; then
    export CURSOR_API_KEY=$TAYAMA_RUNNER_API_KEY
fi
unset TAYAMA_RUNNER_API_KEY

run_agent() {
    model=${TAYAMA_AGENT_MODEL:-}
    case "${TAYAMA_ADAPTER_AGENT:-}" in
        *-advisor)
            if [ -n "${TAYAMA_ADVISOR_MODEL:-}" ]; then
                model=$TAYAMA_ADVISOR_MODEL
            fi
            ;;
    esac
    if [ -n "$model" ]; then
        "$agent_bin" -p --trust --output-format stream-json --mode plan --model "$model"
    else
        "$agent_bin" -p --trust --output-format stream-json --mode plan
    fi
}

if [ -n "${TAYAMA_ADAPTER_PROMPT:-}" ]; then
    run_agent < "$TAYAMA_ADAPTER_PROMPT"
else
    run_agent
fi
