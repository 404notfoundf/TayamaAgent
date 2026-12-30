param(
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "TayamaAgent\bin"),
    [string]$SkillsDir = ""
)

$ErrorActionPreference = "Stop"
if (-not $SkillsDir) {
    $SkillsDir = if ($env:TAYAMA_SKILL_HOME) {
        $env:TAYAMA_SKILL_HOME
    } else {
        Join-Path $env:LOCALAPPDATA "TayamaAgent\skills"
    }
}
$RuntimeDir = Join-Path $InstallDir "runtime"
New-Item -ItemType Directory -Force -Path $InstallDir, $RuntimeDir, $SkillsDir | Out-Null

Copy-Item -Force -LiteralPath (Join-Path $PSScriptRoot "tayama-diagnose.exe") -Destination $RuntimeDir
Copy-Item -Force -LiteralPath (Join-Path $PSScriptRoot "tayama-gate.exe") -Destination $RuntimeDir
Copy-Item -Force -LiteralPath (Join-Path $PSScriptRoot "tayama-workflow.exe") -Destination $RuntimeDir
Copy-Item -Force -LiteralPath (Join-Path $PSScriptRoot "runner-cursor.ps1") `
    -Destination (Join-Path $InstallDir "tayama-cursor-runner.ps1")
Copy-Item -Force -LiteralPath (Join-Path $PSScriptRoot "runner-codex.ps1") `
    -Destination (Join-Path $InstallDir "tayama-codex-runner.ps1")

$launcherTemplate = @'
@echo off
setlocal EnableDelayedExpansion
set "RELEASE_ROOT=%TAYAMA_RELEASE_DIR%"
if not defined RELEASE_ROOT set "RELEASE_ROOT=%APPDATA%\TayamaAgent\releases\__AGENT__"
if exist "%RELEASE_ROOT%\active\tayama-__AGENT__.cmd" (
    call "%RELEASE_ROOT%\active\tayama-__AGENT__.cmd" %*
    exit /b !ERRORLEVEL!
)
"%~dp0runtime\tayama-__AGENT__.exe" %*
'@
foreach ($agent in @("diagnose", "gate")) {
    $oldBinary = Join-Path $InstallDir "tayama-$agent.exe"
    if (Test-Path -LiteralPath $oldBinary) {
        Remove-Item -LiteralPath $oldBinary -Force
    }
    $launcher = Join-Path $InstallDir "tayama-$agent.cmd"
    $launcherTemplate.Replace("__AGENT__", $agent) |
        Set-Content -LiteralPath $launcher -Encoding ASCII
}
@'
@echo off
"%~dp0runtime\tayama-workflow.exe" %*
'@ | Set-Content -LiteralPath (Join-Path $InstallDir "tayama-workflow.cmd") -Encoding ASCII

foreach ($name in @("diagnose-agent", "gate-agent")) {
    $target = Join-Path $SkillsDir $name
    New-Item -ItemType Directory -Force -Path $target | Out-Null
    Copy-Item -Recurse -Force -Path (Join-Path $PSScriptRoot "skills\$name\*") -Destination $target
}

$pathEntries = $env:Path -split [System.IO.Path]::PathSeparator
$inPath = $pathEntries -contains $InstallDir
Write-Output "已安装二进制：$InstallDir"
Write-Output "稳定启动器：$InstallDir\tayama-diagnose.cmd、$InstallDir\tayama-gate.cmd、$InstallDir\tayama-workflow.cmd"
Write-Output "已安装 Skill：$SkillsDir"
if (-not $inPath) {
    Write-Output "当前 PATH 未包含 $InstallDir，请将其加入用户 PATH 后重开终端。"
}
