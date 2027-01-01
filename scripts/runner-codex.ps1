$ErrorActionPreference = "Stop"

$agent = if ($env:CODEX_AGENT_BIN) { $env:CODEX_AGENT_BIN } else { "codex" }
$env:NO_COLOR = "1"
$utf8 = [Text.UTF8Encoding]::new($false)
[Console]::OutputEncoding = $utf8
$OutputEncoding = $utf8

$model = if ($env:TAYAMA_ADAPTER_AGENT -like "*-advisor" -and $env:TAYAMA_ADVISOR_MODEL) {
    $env:TAYAMA_ADVISOR_MODEL
} else {
    $env:TAYAMA_AGENT_MODEL
}
if (-not $model) {
    throw "Codex Runner 需要固定模型：请设置 TAYAMA_AGENT_MODEL 或 TAYAMA_ADVISOR_MODEL"
}
if (-not $env:TAYAMA_RUNNER_API_KEY -and -not $env:TAYAMA_RUNNER_AUTH_FILE) {
    throw "Codex Runner 需要 TAYAMA_RUNNER_API_KEY 或 TAYAMA_RUNNER_AUTH_FILE"
}

$codexHome = Join-Path ([IO.Path]::GetTempPath()) ("tayama-codex-" + [Guid]::NewGuid().ToString("N"))
[IO.Directory]::CreateDirectory($codexHome) | Out-Null
try {
    $env:CODEX_HOME = $codexHome
    if ($env:TAYAMA_RUNNER_AUTH_FILE) {
        $authInfo = Get-Item -LiteralPath $env:TAYAMA_RUNNER_AUTH_FILE -Force
        if (-not $authInfo -or $authInfo.PSIsContainer -or ($authInfo.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Codex Runner AUTH_FILE 必须是普通文件"
        }
        Copy-Item -LiteralPath $authInfo.FullName -Destination (Join-Path $codexHome "auth.json")
        Remove-Item Env:TAYAMA_RUNNER_AUTH_FILE -ErrorAction Stop
    } else {
        $env:TAYAMA_RUNNER_API_KEY | & $agent login --with-api-key | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "Codex Runner 无法用受控 API Key 建立临时登录态"
        }
    }
    Remove-Item Env:TAYAMA_RUNNER_API_KEY -ErrorAction Stop

    $provider = if ($env:TAYAMA_RUNNER_PROVIDER) { $env:TAYAMA_RUNNER_PROVIDER } else { "codex" }
    $provider = ($provider -replace '[^A-Za-z0-9._:/-]', '_')
    $version = ((& $agent --version | Select-Object -First 1) -replace '[^A-Za-z0-9._:/-]', '_')
    $metadata = @{
        type = "tayama_runner"
        protocol = "codex-cli-jsonl"
        model = @{
            provider = $provider
            name = $model
            version = "$version"
            parameters = @{}
        }
    } | ConvertTo-Json -Depth 5 -Compress
    Write-Output $metadata

    $arguments = @(
        "exec", "--json", "--ephemeral", "--sandbox", "read-only",
        "--skip-git-repo-check", "--color", "never", "--ignore-user-config",
        "--no-read-memories", "--no-subagents", "--ignore-rules", "--model", $model, "-"
    )
    if ($env:TAYAMA_ADAPTER_PROMPT) {
        Get-Content -LiteralPath $env:TAYAMA_ADAPTER_PROMPT -Raw -Encoding UTF8 | & $agent @arguments
    } else {
        $input | & $agent @arguments
    }
    $exitCode = $LASTEXITCODE
} finally {
    if (Test-Path -LiteralPath $codexHome) {
        Remove-Item -LiteralPath $codexHome -Recurse -Force
    }
}
exit $exitCode
