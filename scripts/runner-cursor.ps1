$ErrorActionPreference = "Stop"

$agent = if ($env:CURSOR_AGENT_BIN) { $env:CURSOR_AGENT_BIN } else { "agent" }
$env:NO_COLOR = "1"
$prompt = [Console]::In.ReadToEnd()
$output = & $agent -p --output-format text --mode plan $prompt
if ($LASTEXITCODE -ne 0) {
    exit $LASTEXITCODE
}

$text = ($output | Out-String).TrimStart([char]0xFEFF)
[IO.File]::WriteAllText(
    $env:TAYAMA_ADAPTER_OUTPUT,
    $text,
    [Text.UTF8Encoding]::new($false)
)
