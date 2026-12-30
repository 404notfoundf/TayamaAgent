#!/usr/bin/env sh
set -eu

agent_bin=${CURSOR_AGENT_BIN:-agent}
export NO_COLOR=1
model=${TAYAMA_AGENT_MODEL:-}
prompt=$(cat)

if [ -n "$model" ]; then
    output=$("$agent_bin" -p --trust --output-format text --mode plan --model "$model" "$prompt")
else
    output=$("$agent_bin" -p --trust --output-format text --mode plan "$prompt")
fi
printf '%s\n' "$output" > "$TAYAMA_ADAPTER_OUTPUT"
