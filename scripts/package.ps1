param(
    [string]$Version = "0.1.3",
    [string]$OutputDir = "dist",
    [string[]]$Targets = @(
        "windows/amd64",
        "linux/amd64",
        "linux/arm64"
    ),
    [ValidateSet("auto", "true", "false")]
    [string]$BuildVcs = "false"
)

$ErrorActionPreference = "Stop"
$root = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$output = Join-Path $root $OutputDir
New-Item -ItemType Directory -Force -Path $output | Out-Null
$publish = Join-Path ([System.IO.Path]::GetTempPath()) "tayama-agent-publish-$([guid]::NewGuid().ToString('N'))"
New-Item -ItemType Directory -Force -Path $publish | Out-Null
$diagnoseSkillHash = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $root "diagnose-agent\skills\diagnose-agent\SKILL.md")).Hash.ToLowerInvariant()
$gateSkillHash = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $root "gate-agent\skills\gate-agent\SKILL.md")).Hash.ToLowerInvariant()

function Assert-StagedFile([string]$Stage, [string]$Relative, [string]$Target) {
    if (-not (Test-Path -LiteralPath (Join-Path $Stage $Relative) -PathType Leaf)) {
        throw "发布包缺少 $Relative：$Target"
    }
}

$oldOS = $env:GOOS
$oldArch = $env:GOARCH
$oldCGO = $env:CGO_ENABLED
$oldGoWork = $env:GOWORK
try {
    $env:CGO_ENABLED = "0"
    $env:GOWORK = "off"
    foreach ($target in $Targets) {
        $parts = $target.Split("/")
        if ($parts.Length -ne 2) {
            throw "目标格式必须是 os/arch：$target"
        }
        $env:GOOS = $parts[0]
        $env:GOARCH = $parts[1]
        if ($env:GOOS -eq "darwin") {
            throw "macOS 尚未提供受支持的 Gate 隔离执行器，不生成 macOS 发布包"
        }
        $suffix = if ($env:GOOS -eq "windows") { ".exe" } else { "" }
        $name = "tayama-agent-$Version-$($env:GOOS)-$($env:GOARCH)"
        $stage = Join-Path ([System.IO.Path]::GetTempPath()) "$name-$([guid]::NewGuid().ToString('N'))"
        New-Item -ItemType Directory -Force -Path $stage | Out-Null
        try {
            $commonFlags = "-s -w -X main.version=$Version -X main.rulesVersion=1"
            Push-Location (Join-Path $root "diagnose-agent")
            try {
                go build -trimpath "-buildvcs=$BuildVcs" `
                    -ldflags "$commonFlags -X main.skillHash=$diagnoseSkillHash" `
                    -o (Join-Path $stage "tayama-diagnose$suffix") .
                if ($LASTEXITCODE -ne 0) { throw "tayama-diagnose 构建失败：$target" }
            } finally {
                Pop-Location
            }
            Push-Location (Join-Path $root "gate-agent")
            try {
                go build -trimpath "-buildvcs=$BuildVcs" `
                    -ldflags "$commonFlags -X main.skillHash=$gateSkillHash" `
                    -o (Join-Path $stage "tayama-gate$suffix") .
                if ($LASTEXITCODE -ne 0) { throw "tayama-gate 构建失败：$target" }
            } finally {
                Pop-Location
            }
            Push-Location (Join-Path $root "platform")
            try {
                go build -trimpath "-buildvcs=$BuildVcs" `
                    -ldflags "-s -w -X main.version=$Version" `
                    -o (Join-Path $stage "tayama-workflow$suffix") ./cmd/tayama-workflow
                if ($LASTEXITCODE -ne 0) { throw "tayama-workflow 构建失败：$target" }
            } finally {
                Pop-Location
            }
            New-Item -ItemType Directory -Force -Path (Join-Path $stage "skills") | Out-Null
            Copy-Item -Recurse -Force -LiteralPath (Join-Path $root "diagnose-agent\skills\diagnose-agent") `
                -Destination (Join-Path $stage "skills\diagnose-agent")
            Copy-Item -Recurse -Force -LiteralPath (Join-Path $root "gate-agent\skills\gate-agent") `
                -Destination (Join-Path $stage "skills\gate-agent")
            Copy-Item -LiteralPath (Join-Path $root "docs\install.md") -Destination (Join-Path $stage "INSTALL.md")
            New-Item -ItemType Directory -Force -Path (Join-Path $stage "docs"), (Join-Path $stage "github-actions") | Out-Null
            Copy-Item -LiteralPath (Join-Path $root "docs\github-actions.md") -Destination (Join-Path $stage "docs\github-actions.md")
            Copy-Item -LiteralPath (Join-Path $root "platform\templates\github-actions\tayama-ci.yml") `
                -Destination (Join-Path $stage "github-actions\tayama-ci.example.yml")
            Copy-Item -LiteralPath (Join-Path $root "platform\templates\github-actions\tayama-review.yml") `
                -Destination (Join-Path $stage "github-actions\tayama-review.example.yml")
            Copy-Item -LiteralPath (Join-Path $root "platform\templates\github-actions\tayama-release.yml") `
                -Destination (Join-Path $stage "github-actions\tayama-release.example.yml")
            Copy-Item -LiteralPath (Join-Path $root "platform\templates\github-actions\tayama-quality.yml") `
                -Destination (Join-Path $stage "github-actions\tayama-quality.example.yml")
            Copy-Item -Recurse -Force -LiteralPath (Join-Path $root ".github\actions\tayama-ci") `
                -Destination (Join-Path $stage "github-actions\tayama-ci")
            if ($env:GOOS -eq "windows") {
                Copy-Item -LiteralPath (Join-Path $root "scripts\install.ps1") -Destination $stage
                Copy-Item -LiteralPath (Join-Path $root "scripts\runner-codex.ps1") -Destination $stage
                Copy-Item -LiteralPath (Join-Path $root "scripts\runner-claude.ps1") -Destination $stage
                foreach ($relative in @(
                    "tayama-diagnose.exe",
                    "tayama-gate.exe",
                    "tayama-workflow.exe",
                    "runner-codex.ps1",
                    "runner-claude.ps1",
                    "install.ps1",
                    "skills\diagnose-agent\SKILL.md",
                    "skills\gate-agent\SKILL.md",
                    "docs\github-actions.md",
                    "github-actions\tayama-ci.example.yml",
                    "github-actions\tayama-review.example.yml",
                    "github-actions\tayama-release.example.yml",
                    "github-actions\tayama-quality.example.yml",
                    "github-actions\tayama-ci\action.yml"
                )) {
                    Assert-StagedFile $stage $relative $target
                }
                $archive = Join-Path $publish "$name.zip"
                Compress-Archive -Force -Path (Join-Path $stage "*") -DestinationPath $archive
            } else {
                Copy-Item -LiteralPath (Join-Path $root "scripts\install.sh") -Destination $stage
                Copy-Item -LiteralPath (Join-Path $root "scripts\runner-codex.sh") -Destination $stage
                Copy-Item -LiteralPath (Join-Path $root "scripts\runner-claude.sh") -Destination $stage
                foreach ($relative in @(
                    "tayama-diagnose",
                    "tayama-gate",
                    "tayama-workflow",
                    "runner-codex.sh",
                    "runner-claude.sh",
                    "install.sh",
                    "skills/diagnose-agent/SKILL.md",
                    "skills/gate-agent/SKILL.md",
                    "docs/github-actions.md",
                    "github-actions/tayama-ci.example.yml",
                    "github-actions/tayama-review.example.yml",
                    "github-actions/tayama-release.example.yml",
                    "github-actions/tayama-quality.example.yml",
                    "github-actions/tayama-ci/action.yml"
                )) {
                    Assert-StagedFile $stage $relative $target
                }
                $archive = Join-Path $publish "$name.tar.gz"
                tar -czf $archive -C $stage .
                if ($LASTEXITCODE -ne 0) { throw "归档失败：$target" }
            }
            $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash.ToLowerInvariant()
            "$hash  $(Split-Path -Leaf $archive)" | Set-Content -LiteralPath "$archive.sha256" -Encoding ASCII
            Write-Output (Split-Path -Leaf $archive)
        } finally {
            if (Test-Path -LiteralPath $stage) {
                Remove-Item -LiteralPath $stage -Recurse -Force
            }
        }
    }
    Get-ChildItem -LiteralPath $output -File -ErrorAction SilentlyContinue |
        Where-Object {
            $_.Name -like "tayama-agent-$Version-*.zip" -or
            $_.Name -like "tayama-agent-$Version-*.zip.sha256" -or
            $_.Name -like "tayama-agent-$Version-*.tar.gz" -or
            $_.Name -like "tayama-agent-$Version-*.tar.gz.sha256" -or
            $_.Name -like "tayama-agent-*-darwin-*"
        } |
        ForEach-Object { Remove-Item -LiteralPath $_.FullName -Force }
    Get-ChildItem -LiteralPath $publish -File |
        Copy-Item -Destination $output -Force
} finally {
    $env:GOOS = $oldOS
    $env:GOARCH = $oldArch
    $env:CGO_ENABLED = $oldCGO
    $env:GOWORK = $oldGoWork
    if (Test-Path -LiteralPath $publish) {
        Remove-Item -LiteralPath $publish -Recurse -Force
    }
}
