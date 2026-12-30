$ErrorActionPreference = "Stop"

$agent = if ($env:CURSOR_AGENT_BIN) { $env:CURSOR_AGENT_BIN } else { "agent" }
$env:NO_COLOR = "1"
if (-not $env:CURSOR_API_KEY -and $env:TAYAMA_RUNNER_API_KEY) {
    $env:CURSOR_API_KEY = $env:TAYAMA_RUNNER_API_KEY
}
Remove-Item Env:TAYAMA_RUNNER_API_KEY -ErrorAction SilentlyContinue
$utf8 = [Text.UTF8Encoding]::new($false)
[Console]::OutputEncoding = $utf8
$OutputEncoding = $utf8
$prompt = if ($env:TAYAMA_ADAPTER_PROMPT) {
    Get-Content -LiteralPath $env:TAYAMA_ADAPTER_PROMPT -Raw -Encoding UTF8
} else {
    [Console]::In.ReadToEnd()
}

$arguments = @("-p", "--trust", "--output-format", "stream-json", "--mode", "plan")
$model = if ($env:TAYAMA_ADAPTER_AGENT -like "*-advisor" -and $env:TAYAMA_ADVISOR_MODEL) {
    $env:TAYAMA_ADVISOR_MODEL
} else {
    $env:TAYAMA_AGENT_MODEL
}
if ($model) {
    $arguments += @("--model", $model)
}

$prompt | & $agent @arguments
exit $LASTEXITCODE
