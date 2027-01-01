$ErrorActionPreference = "Stop"

$agent = if ($env:CLAUDE_AGENT_BIN) { $env:CLAUDE_AGENT_BIN } else { "claude" }
$env:NO_COLOR = "1"
$utf8 = [Text.UTF8Encoding]::new($false)
[Console]::OutputEncoding = $utf8
$OutputEncoding = $utf8
$model = if ($env:TAYAMA_ADAPTER_AGENT -like "*-advisor" -and $env:TAYAMA_ADVISOR_MODEL) {
    $env:TAYAMA_ADVISOR_MODEL
} else { $env:TAYAMA_AGENT_MODEL }
if (-not $model) { throw "Claude Runner 需要固定模型：请设置 TAYAMA_AGENT_MODEL 或 TAYAMA_ADVISOR_MODEL" }
if (-not $env:TAYAMA_RUNNER_API_KEY -and -not $env:TAYAMA_RUNNER_AUTH_FILE) {
    throw "Claude Runner 需要 TAYAMA_RUNNER_API_KEY 或 TAYAMA_RUNNER_AUTH_FILE"
}

$claudeHome = Join-Path ([IO.Path]::GetTempPath()) ("tayama-claude-" + [Guid]::NewGuid().ToString("N"))
[IO.Directory]::CreateDirectory($claudeHome) | Out-Null
try {
    $env:CLAUDE_CONFIG_DIR = $claudeHome
    if ($env:TAYAMA_RUNNER_AUTH_FILE) {
        $authInfo = Get-Item -LiteralPath $env:TAYAMA_RUNNER_AUTH_FILE -Force
        if (-not $authInfo -or $authInfo.PSIsContainer -or ($authInfo.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Claude Runner AUTH_FILE 必须是普通文件"
        }
        Copy-Item -LiteralPath $authInfo.FullName -Destination (Join-Path $claudeHome ".credentials.json")
        Remove-Item Env:TAYAMA_RUNNER_AUTH_FILE -ErrorAction Stop
    } elseif ($env:TAYAMA_RUNNER_API_KEY) {
        $env:ANTHROPIC_API_KEY = $env:TAYAMA_RUNNER_API_KEY
    }
    Remove-Item Env:TAYAMA_RUNNER_API_KEY -ErrorAction SilentlyContinue

    $provider = if ($env:TAYAMA_RUNNER_PROVIDER) { $env:TAYAMA_RUNNER_PROVIDER } else { "anthropic" }
    $provider = $provider -replace '[^A-Za-z0-9._:/-]', '_'
    $version = ((& $agent --version | Select-Object -First 1) -replace '[^A-Za-z0-9._:/-]', '_')
    @{ type="tayama_runner"; protocol="claude-code-stream-json"; model=@{ provider=$provider; name=$model; version="$version"; parameters=@{} } } |
        ConvertTo-Json -Depth 5 -Compress | Write-Output
    $arguments = @(
        "--print", "--output-format", "stream-json", "--verbose",
        "--permission-mode", "plan", "--tools", "Read,Grep,Glob",
        "--no-session-persistence", "--model", $model
    )
    if ($env:TAYAMA_ADAPTER_PROMPT) {
        Get-Content -LiteralPath $env:TAYAMA_ADAPTER_PROMPT -Raw -Encoding UTF8 | & $agent @arguments
    } else { $input | & $agent @arguments }
    $exitCode = $LASTEXITCODE
} finally {
    Remove-Item Env:ANTHROPIC_API_KEY -ErrorAction SilentlyContinue
    Remove-Item Env:CLAUDE_CONFIG_DIR -ErrorAction SilentlyContinue
    if (Test-Path -LiteralPath $claudeHome) { Remove-Item -LiteralPath $claudeHome -Recurse -Force }
}
exit $exitCode
