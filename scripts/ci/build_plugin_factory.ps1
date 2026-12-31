<#
.SYNOPSIS
Builds the standalone Factory plugin binary and installs its factory.d manifest.

.DESCRIPTION
Compiles plugins/factory in its isolated Go sub-module without modifying the root go.mod,
places the binary under <pluginsRoot>/factory/, and renders <pluginsRoot>/factory.d/factory.json.

.PARAMETER DataDir
Target NeoWarp data directory; writes into <DataDir>/plugins/factory and <DataDir>/plugins/factory.d.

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
$pluginDir = Join-Path $repoRoot 'plugins\factory'
$templatePath = Join-Path $pluginDir 'factory.json'

if (-not (Test-Path -LiteralPath (Join-Path $pluginDir 'go.mod'))) {
    throw "Factory plugin module not found at $pluginDir"
}
if (-not (Test-Path -LiteralPath $templatePath)) {
    throw "Factory manifest template not found at $templatePath"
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

$factoryBinDir = Join-Path $pluginsRoot 'factory'
$factoryManifestDir = Join-Path $pluginsRoot 'factory.d'
New-Item -ItemType Directory -Path $factoryBinDir -Force | Out-Null
New-Item -ItemType Directory -Path $factoryManifestDir -Force | Out-Null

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

$binName = 'neowarp-plugin-factory'
if ($targetOS -eq 'windows') {
    $binName = 'neowarp-plugin-factory.exe'
}
$binOutPath = Join-Path $factoryBinDir $binName
$manifestOutPath = Join-Path $factoryManifestDir 'factory.json'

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

$skillsSrcDir = Join-Path $pluginDir 'skills'
$skillsDstDir = Join-Path $factoryBinDir 'skills'
if (Test-Path -LiteralPath $skillsSrcDir) {
    if (Test-Path -LiteralPath $skillsDstDir) {
        foreach ($f in @(Get-ChildItem -LiteralPath $skillsDstDir -Recurse -File)) {
            Remove-Item -LiteralPath $f.FullName -Force
        }
        foreach ($d in @(Get-ChildItem -LiteralPath $skillsDstDir -Recurse -Directory | Sort-Object { $_.FullName.Length } -Descending)) {
            Remove-Item -LiteralPath $d.FullName -Force
        }
        Remove-Item -LiteralPath $skillsDstDir -Force
    }
    Copy-Item -LiteralPath $skillsSrcDir -Destination $skillsDstDir -Recurse -Force
    Write-Output "Copied Factory skills: $skillsDstDir"
}

Write-Output "Built Factory plugin binary: $binOutPath"
Write-Output "Wrote Factory plugin manifest: $manifestOutPath"
