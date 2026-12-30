$ErrorActionPreference = "Continue"

$temp = $env:RUNNER_TEMP
if ([string]::IsNullOrWhiteSpace($temp)) {
    $temp = [System.IO.Path]::GetTempPath()
}
$outputPath = Join-Path $temp "tayama-ci-output.json"
$stderrPath = Join-Path $temp "tayama-ci-stderr.log"
[System.IO.File]::WriteAllText($outputPath, "", (New-Object System.Text.UTF8Encoding($false)))
[System.IO.File]::WriteAllText($stderrPath, "", (New-Object System.Text.UTF8Encoding($false)))

$workflow = Join-Path $env:TAYAMA_BIN_DIR "tayama-workflow.exe"
if (-not (Test-Path -LiteralPath $workflow -PathType Leaf)) {
    Write-Error "Tayama Actions: 找不到可执行文件 $workflow"
    exit 2
}
$env:TAYAMA_GATE_BIN = Join-Path $env:TAYAMA_BIN_DIR "tayama-gate.exe"

$arguments = @("ci", "--repo-root", $env:TAYAMA_REPO_ROOT)
if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_TASK)) {
    $arguments += @("--task", $env:TAYAMA_TASK)
}
if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_REFERENCE)) {
    $arguments += @("--reference", $env:TAYAMA_REFERENCE)
}
if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_BASELINE)) {
    $arguments += @("--baseline", $env:TAYAMA_BASELINE)
}
if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_REGISTRY_REF)) {
    $arguments += @("--registry-ref", $env:TAYAMA_REGISTRY_REF)
}
if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_WORKFLOW)) {
    $arguments += @("--workflow", $env:TAYAMA_WORKFLOW)
}
if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_TIMEOUT_SECONDS)) {
    $arguments += @("--timeout-seconds", $env:TAYAMA_TIMEOUT_SECONDS)
}

$previousOutputEncoding = [Console]::OutputEncoding
try {
    [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
    $captured = & $workflow @arguments 2> $stderrPath
    $code = $LASTEXITCODE
} finally {
    [Console]::OutputEncoding = $previousOutputEncoding
}
$text = ($captured -join "`n")
if ($text.Length -gt 0 -and -not $text.EndsWith("`n")) {
    $text += "`n"
}
$utf8 = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($outputPath, $text, $utf8)
[Console]::Out.Write($text)
if ((Get-Item -LiteralPath $stderrPath).Length -gt 0) {
    [Console]::Error.Write([System.IO.File]::ReadAllText($stderrPath, $utf8))
}

[System.IO.File]::AppendAllText(
    $env:GITHUB_OUTPUT,
    "stdout_path=$outputPath`nstderr_path=$stderrPath`nexit_code=$code`n",
    $utf8
)
exit $code
