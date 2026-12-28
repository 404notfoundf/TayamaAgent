#!/usr/bin/env sh
set -eu

agent_bin=${CURSOR_AGENT_BIN:-agent}
export NO_COLOR=1
prompt=$(cat)
output=$("$agent_bin" -p --output-format text --mode plan "$prompt")
printf '%s\n' "$output" > "$TAYAMA_ADAPTER_OUTPUT"
