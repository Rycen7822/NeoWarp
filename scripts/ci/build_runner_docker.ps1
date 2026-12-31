<#
.SYNOPSIS
Builds the standalone Docker runner plugin binary and installs its factory-runners.d manifest.

.DESCRIPTION
Compiles plugins/runners/docker in its isolated Go sub-module without modifying the root go.mod,
places the binary under <pluginsRoot>/factory-runners/, and renders <pluginsRoot>/factory-runners.d/docker.json.

.PARAMETER DataDir
Target NeoWarp data directory; writes into <DataDir>/plugins/factory-runners and <DataDir>/plugins/factory-runners.d.

.PARAMETER OutDir
Explicit plugins root directory (used when DataDir is omitted). Defaults to .work/portable/data/plugins.

.PARAMETER GoOS
Optional target GOOS override (defaults to host GOOS).

.PARAMETER GoArch
Optional target GOARCH override (defaults to host GOARCH).
#>
param(
    [string]$DataDir = '',
    [string]$OutDir = '',
    [string]$GoOS = '',
    [string]$GoArch = ''
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).ProviderPath
$pluginDir = Join-Path $repoRoot 'plugins\runners\docker'
$templatePath = Join-Path $pluginDir 'docker.json'

if (-not (Test-Path -LiteralPath (Join-Path $pluginDir 'go.mod'))) {
    throw "Docker runner plugin module not found at $pluginDir"
}
if (-not (Test-Path -LiteralPath $templatePath)) {
    throw "Docker runner manifest template not found at $templatePath"
}

$pluginsRoot = ''
if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
    $pluginsRoot = Join-Path $DataDir 'plugins'
} elseif (-not [string]::IsNullOrWhiteSpace($OutDir)) {
    $pluginsRoot = $OutDir
} else {
    $pluginsRoot = Join-Path $repoRoot '.work\portable\data\plugins'
}
if (-not [System.IO.Path]::IsPathRooted($pluginsRoot)) {
    $pluginsRoot = Join-Path (Get-Location).ProviderPath $pluginsRoot
}
$pluginsRoot = [System.IO.Path]::GetFullPath($pluginsRoot)

$runnerBinDir = Join-Path $pluginsRoot 'factory-runners'
$runnerManifestDir = Join-Path $pluginsRoot 'factory-runners.d'
New-Item -ItemType Directory -Path $runnerBinDir -Force | Out-Null
New-Item -ItemType Directory -Path $runnerManifestDir -Force | Out-Null

$targetOS = $GoOS
if ([string]::IsNullOrWhiteSpace($targetOS)) {
    $targetOS = (& go env GOOS).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($targetOS)) {
        $targetOS = 'windows'
    }
}
$targetArch = $GoArch
if ([string]::IsNullOrWhiteSpace($targetArch)) {
    $targetArch = (& go env GOARCH).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($targetArch)) {
        $targetArch = 'amd64'
    }
}

$binName = 'neowarp-runner-docker'
if ($targetOS -eq 'windows') {
    $binName = 'neowarp-runner-docker.exe'
}
$binOutPath = Join-Path $runnerBinDir $binName
$manifestOutPath = Join-Path $runnerManifestDir 'docker.json'

$prevGOOS = $env:GOOS
$prevGOARCH = $env:GOARCH
$prevCGO = $env:CGO_ENABLED
$prevToolchain = $env:GOTOOLCHAIN

try {
    $env:GOOS = $targetOS
    $env:GOARCH = $targetArch
    $env:CGO_ENABLED = '0'
    $env:GOTOOLCHAIN = 'local'

    Push-Location $pluginDir
    try {
        & go build -trimpath -o $binOutPath .
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed with exit code $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }
} finally {
    if ($null -eq $prevGOOS) { Remove-Item Env:GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $prevGOOS }
    if ($null -eq $prevGOARCH) { Remove-Item Env:GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $prevGOARCH }
    if ($null -eq $prevCGO) { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue } else { $env:CGO_ENABLED = $prevCGO }
    if ($null -eq $prevToolchain) { Remove-Item Env:GOTOOLCHAIN -ErrorAction SilentlyContinue } else { $env:GOTOOLCHAIN = $prevToolchain }
}

$manifestObj = Get-Content -LiteralPath $templatePath -Raw -Encoding UTF8 | ConvertFrom-Json
$manifestObj.command = (Resolve-Path -LiteralPath $binOutPath).ProviderPath
$manifestJSON = $manifestObj | ConvertTo-Json -Depth 10
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($manifestOutPath, $manifestJSON + "`n", $utf8NoBom)

Write-Output "Built Docker runner binary: $binOutPath"
Write-Output "Wrote Docker runner manifest: $manifestOutPath"
