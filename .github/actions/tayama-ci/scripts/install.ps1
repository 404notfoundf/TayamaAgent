$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

function Fail([string]$Message) {
    Write-Error "Tayama Actions: $Message"
    exit 1
}

function Write-GitHubOutput([string]$Name, [string]$Value) {
    $utf8 = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::AppendAllText($env:GITHUB_OUTPUT, "$Name=$Value`n", $utf8)
}

$version = $env:TAYAMA_VERSION_INPUT
if ([string]::IsNullOrWhiteSpace($version)) {
    $actionRef = $env:TAYAMA_ACTION_REF
    if ($actionRef -match '^v?([A-Za-z0-9][A-Za-z0-9._-]*)$') {
        $version = $Matches[1]
    }
}
if ([string]::IsNullOrWhiteSpace($version)) {
    Fail "未提供 version，且当前 action ref 不是版本标签"
}
if ($version -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]*$') {
    Fail "version 格式无效"
}
if ($env:RUNNER_ARCH -and $env:RUNNER_ARCH -ne "X64") {
    Fail "Windows Actions 当前只支持 X64"
}

$asset = "tayama-agent-$version-windows-amd64.zip"
$runnerTemp = if ($env:RUNNER_TEMP) { $env:RUNNER_TEMP } else { [System.IO.Path]::GetTempPath() }
$work = Join-Path $runnerTemp ("tayama-agent-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $work | Out-Null
$archive = Join-Path $work $asset
$checksum = "$archive.sha256"

if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_ARCHIVE_PATH)) {
    $source = $env:TAYAMA_ARCHIVE_PATH
    if (-not [System.IO.Path]::IsPathRooted($source)) {
        $source = Join-Path $env:GITHUB_WORKSPACE $source
    }
    $source = (Resolve-Path -LiteralPath $source).Path
    $sourceChecksum = "$source.sha256"
    if (-not (Test-Path -LiteralPath $sourceChecksum -PathType Leaf)) {
        Fail "本地发布归档缺少 .sha256：$sourceChecksum"
    }
    Copy-Item -LiteralPath $source -Destination $archive
    Copy-Item -LiteralPath $sourceChecksum -Destination $checksum
} else {
    $baseUrl = $env:TAYAMA_RELEASE_BASE_URL
    if ([string]::IsNullOrWhiteSpace($baseUrl)) {
        if ([string]::IsNullOrWhiteSpace($env:TAYAMA_SERVER_URL) -or
            [string]::IsNullOrWhiteSpace($env:TAYAMA_REPOSITORY)) {
            Fail "缺少发布仓库或 release-base-url"
        }
        $baseUrl = "$($env:TAYAMA_SERVER_URL.TrimEnd('/'))/$($env:TAYAMA_REPOSITORY)/releases/download/v$version"
    }
    $headers = @{}
    if (-not [string]::IsNullOrWhiteSpace($env:TAYAMA_GITHUB_TOKEN)) {
        $headers["Authorization"] = "Bearer $($env:TAYAMA_GITHUB_TOKEN)"
    }
    Invoke-WebRequest -UseBasicParsing -Uri "$($baseUrl.TrimEnd('/'))/$asset" -OutFile $archive -Headers $headers
    Invoke-WebRequest -UseBasicParsing -Uri "$($baseUrl.TrimEnd('/'))/$asset.sha256" -OutFile $checksum -Headers $headers
}

$line = (Get-Content -LiteralPath $checksum -TotalCount 1 -Encoding ASCII).Trim()
$match = [regex]::Match($line, '^(?i)[0-9a-f]{64}(?=\s|$)')
if (-not $match.Success) {
    Fail "发布归档的 SHA-256 文件格式无效"
}
$expected = $match.Value.ToLowerInvariant()
$actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash.ToLowerInvariant()
if ($actual -ne $expected) {
    Fail "发布归档 SHA-256 不一致"
}

$extract = Join-Path $work "package"
Expand-Archive -LiteralPath $archive -DestinationPath $extract
foreach ($binary in @("tayama-diagnose.exe", "tayama-gate.exe", "tayama-workflow.exe")) {
    $path = Join-Path $extract $binary
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
        Fail "发布归档缺少普通文件 $binary"
    }
    $item = Get-Item -LiteralPath $path
    if (($item.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) {
        Fail "发布归档中的 $binary 不能是符号链接或重解析点"
    }
}
foreach ($runnerName in @("runner-codex.ps1", "runner-claude.ps1")) {
    $runner = Join-Path $extract $runnerName
    if (-not (Test-Path -LiteralPath $runner -PathType Leaf)) {
        Fail "发布归档缺少普通文件 $runnerName"
    }
    $runnerItem = Get-Item -LiteralPath $runner
    if (($runnerItem.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) {
        Fail "发布归档中的 $runnerName 不能是符号链接或重解析点"
    }
}

Write-GitHubOutput "bin_dir" $extract
Write-GitHubOutput "version" $version
