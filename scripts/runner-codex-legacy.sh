#!/usr/bin/env bash
set -euo pipefail

# Compatibility path for pre-tayama-runner/v1 protocol releases only.
# New candidate binaries must use runner-codex.sh and trusted telemetry.
agent_bin=${CODEX_AGENT_BIN:-${CURSOR_AGENT_BIN:-codex}}
api_key=${TAYAMA_RUNNER_API_KEY:-${CURSOR_API_KEY:-}}
model=${TAYAMA_AGENT_MODEL:-}
if [[ "${TAYAMA_ADAPTER_AGENT:-}" == *-advisor ]] && [[ -n "${2:-}" ]]; then
    model=$2
elif [[ -n "${1:-}" ]]; then
    model=$1
fi

if [[ -z "$model" ]]; then
    printf 'Codex legacy Runner 需要固定模型\n' >&2
    exit 2
fi
if [[ -z "$api_key" ]]; then
    printf 'Codex legacy Runner 需要受控 API Key\n' >&2
    exit 2
fi

scratch=$(mktemp -d "${TMPDIR:-/tmp}/tayama-codex-legacy.XXXXXX")
codex_home="$scratch/codex-home"
events="$scratch/events.jsonl"
cleanup() {
    rm -rf -- "$scratch"
}
trap cleanup EXIT HUP INT TERM
mkdir -m 700 "$codex_home"

if ! printf '%s' "$api_key" |
    CODEX_HOME="$codex_home" "$agent_bin" login --with-api-key >/dev/null; then
    printf 'Codex legacy Runner 无法用受控 API Key 建立临时登录态\n' >&2
    exit 2
fi
export CODEX_HOME="$codex_home"
export NO_COLOR=1
unset TAYAMA_RUNNER_API_KEY CURSOR_API_KEY

version=$("$agent_bin" --version | head -n 1 | tr -d '\r')
if [[ -z "${version//[[:space:]]/}" ]]; then
    printf 'Codex legacy Runner 无法读取 CLI 版本\n' >&2
    exit 2
fi

run_agent() {
    "$agent_bin" exec --json --ephemeral --sandbox read-only \
        --skip-git-repo-check --color never --ignore-user-config \
        --no-read-memories --no-subagents --ignore-rules \
        --model "$model" - >"$events"
}

if [[ -n "${TAYAMA_ADAPTER_PROMPT:-}" ]]; then
    run_agent <"$TAYAMA_ADAPTER_PROMPT"
else
    run_agent
fi

if [[ -z "${TAYAMA_ADAPTER_OUTPUT:-}" ]]; then
    printf 'Codex legacy Runner 缺少旧版响应输出路径\n' >&2
    exit 2
fi

node - "$events" "$TAYAMA_ADAPTER_OUTPUT" "$model" "$version" <<'NODE'
"use strict";

const fs = require("fs");

const [eventsPath, outputPath, model, version] = process.argv.slice(2);
const maxInputBytes = 16 * 1024 * 1024;
const maxOutputBytes = 4 * 1024 * 1024;
const maxLineBytes = 4 * 1024 * 1024;

function fail(message) {
  throw new Error(message);
}

function object(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

let streamSize;
try {
  streamSize = fs.statSync(eventsPath).size;
} catch (error) {
  fail(`cannot read Codex JSONL output: ${error.message}`);
}
if (streamSize <= 0 || streamSize > maxInputBytes) {
  fail("Codex JSONL output is empty or exceeds 16 MiB");
}

let finalText = "";
let turnCompleted = false;
let lineNumber = 0;
for (const line of fs.readFileSync(eventsPath, "utf8").split(/\r?\n/)) {
  lineNumber += 1;
  if (Buffer.byteLength(line, "utf8") > maxLineBytes) {
    fail(`Codex JSONL line ${lineNumber} exceeds 4 MiB`);
  }
  if (line.trim() === "") {
    continue;
  }
  let event;
  try {
    event = JSON.parse(line);
  } catch (error) {
    fail(`Codex JSONL line ${lineNumber} is invalid: ${error.message}`);
  }
  if (!object(event)) {
    fail(`Codex JSONL line ${lineNumber} must be an object`);
  }
  if (event.type === "error" || event.type === "turn.failed") {
    fail(typeof event.message === "string" && event.message.trim() !== ""
      ? event.message
      : "Codex CLI reported a failed turn");
  }
  if (event.type === "item.completed" &&
      object(event.item) &&
      event.item.type === "agent_message") {
    if (typeof event.item.text !== "string") {
      fail("Codex agent_message is missing text");
    }
    finalText = event.item.text;
  }
  if (event.type === "turn.completed") {
    turnCompleted = true;
  }
}
if (!turnCompleted) {
  fail("Codex JSONL is missing turn.completed");
}
if (finalText.trim() === "") {
  fail("Codex JSONL is missing the final agent_message");
}

let response;
try {
  response = JSON.parse(finalText);
} catch (error) {
  fail(`final Codex agent_message is not strict JSON: ${error.message}`);
}
if (!object(response)) {
  fail("final Codex agent_message must be a JSON object");
}

const hasConclusion = Object.hasOwn(response, "conclusion");
const hasCriteria = Object.hasOwn(response, "criteria");
if (hasConclusion === hasCriteria) {
  fail("final response must contain exactly one of conclusion or criteria");
}
const allowed = new Set([
  hasConclusion ? "conclusion" : "criteria",
  "evidence_refs",
  "model",
  "cost",
]);
for (const key of Object.keys(response)) {
  if (!allowed.has(key)) {
    fail(`final response contains unexpected field ${key}`);
  }
}
if (hasConclusion) {
  if (!object(response.conclusion) || Object.keys(response.conclusion).length === 0) {
    fail("final response conclusion must be a non-empty object");
  }
} else if (!Array.isArray(response.criteria) || response.criteria.length === 0) {
  fail("final response criteria must be a non-empty array");
}
if (!Array.isArray(response.evidence_refs) ||
    response.evidence_refs.length === 0 ||
    response.evidence_refs.some((item) => typeof item !== "string" || item.trim() === "")) {
  fail("final response evidence_refs must be a non-empty string array");
}

response.model = {
  provider: "codex",
  name: model,
  version,
  parameters: {},
};
response.cost = {
  amount: 0,
  currency: "USD",
};
const body = `${JSON.stringify(response, null, 2)}\n`;
if (Buffer.byteLength(body, "utf8") > maxOutputBytes) {
  fail("legacy Runner response exceeds 4 MiB");
}
fs.writeFileSync(outputPath, body, { encoding: "utf8", flag: "wx", mode: 0o644 });
NODE
