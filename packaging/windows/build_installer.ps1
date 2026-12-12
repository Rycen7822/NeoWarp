<#
.SYNOPSIS
Builds and stages all NeoWarp ADE Windows binaries, verifies the pinned
ghostty-vt.dll SHA-256 against third_party/mygo/UPSTREAM.json, enforces the
zero-WebView binary gate, writes SHA256SUMS.txt and current.json, and compiles
the Windows coexistence Inno Setup installer into OutputDir.
#>
[CmdletBinding()]
param(
    [string]$Version = '1.0.0-alpha.1',

    [ValidateSet('dev', 'alpha', 'beta', 'stable', 'oss', 'integration')]
    [string]$Channel = 'alpha',

    [ValidateSet('x64', 'arm64')]
    [string]$Arch = 'x64',

    [Parameter(Mandatory = $true)]
    [string]$OutputDir,

    [string]$StageDir = '',

    [string]$GhosttyDllPath = '',

    [string]$IsccPath = '',

    [string]$SignTool = '',

    [string]$OutputName = 'NeoWarp-ADE-Setup',

    [switch]$SkipCompile
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Assert-SafeVersion {
    param([string]$Value)
    if ([string]::IsNullOrWhiteSpace($Value)) {
        throw 'Version must not be empty.'
    }
    if ($Value -ieq 'latest' -or $Value -ieq '@latest') {
        throw "Forbidden floating version '$Value': pinned explicit versions are required."
    }
    if ($Value.Length -gt 64 -or $Value -notmatch '^[0-9A-Za-z][0-9A-Za-z._+-]*$') {
        throw "Invalid Version '$Value': use 1..64 ASCII version characters."
    }
    if ($Value.Contains('..') -or $Value.EndsWith('.')) {
        throw "Invalid Version '$Value': traversal sequences or trailing dots are forbidden."
    }
}

function Get-LowerSha256 {
    param([string]$FilePath)
    return (Get-FileHash -LiteralPath $FilePath -Algorithm SHA256).Hash.ToLowerInvariant()
}

function Write-Utf8NoBomLF {
    param(
        [string]$FilePath,
        [string]$Text
    )
    $normalized = $Text -replace "`r`n", "`n"
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($FilePath, $normalized, $utf8NoBom)
}

function Invoke-GoBuild {
    param(
        [string]$RepoRoot,
        [string]$Package,
        [string]$OutFile,
        [string]$TargetGOOS,
        [string]$TargetGOARCH,
        [string]$BuildTags,
        [switch]$GuiSubsystem
    )
    $prevCgo = $env:CGO_ENABLED
    $prevGoos = $env:GOOS
    $prevGoarch = $env:GOARCH
    try {
        $env:CGO_ENABLED = '0'
        $env:GOOS = $TargetGOOS
        $env:GOARCH = $TargetGOARCH
        $argsList = @('build', '-trimpath')
        $ldFlags = @("-X github.com/Rycen7822/NeoWarp/internal/buildinfo.Version=$Version")
        if ($GuiSubsystem -and $TargetGOOS -eq 'windows') {
            $ldFlags += '-H=windowsgui'
        }
        $argsList += @('-ldflags', ($ldFlags -join ' '))
        if (-not [string]::IsNullOrWhiteSpace($BuildTags)) {
            $argsList += @('-tags', $BuildTags)
        }
        $argsList += @('-o', $OutFile, $Package)
        Write-Host ("Building {0} ({1}/{2}, tags={3}) -> {4}" -f `
            $Package, $TargetGOOS, $TargetGOARCH, $BuildTags, $OutFile)
        Push-Location -LiteralPath $RepoRoot
        try {
            & go @argsList
            if ($LASTEXITCODE -ne 0) {
                throw "go build $Package failed with exit code $LASTEXITCODE"
            }
        } finally {
            Pop-Location
        }
    } finally {
        $env:CGO_ENABLED = $prevCgo
        $env:GOOS = $prevGoos
        $env:GOARCH = $prevGoarch
    }
}

function Assert-StaticLinuxElf {
    param([string]$ElfPath)
    $bytes = [System.IO.File]::ReadAllBytes($ElfPath)
    if ($bytes.Length -lt 64) {
        throw "Linux runner binary too small: $ElfPath"
    }
    if ($bytes[0] -ne 0x7F -or $bytes[1] -ne 0x45 -or $bytes[2] -ne 0x4C -or $bytes[3] -ne 0x46) {
        throw "Linux runner is not a valid ELF binary: $ElfPath"
    }
    # ELF64 little-endian: e_phoff at 32 (uint64), e_phentsize at 54 (uint16), e_phnum at 56 (uint16).
    $phOff = [BitConverter]::ToInt64($bytes, 32)
    $phEntSize = [BitConverter]::ToUInt16($bytes, 54)
    $phNum = [BitConverter]::ToUInt16($bytes, 56)
    for ($i = 0; $i -lt $phNum; $i++) {
        $off = [int]($phOff + ($i * $phEntSize))
        if (($off + 4) -gt $bytes.Length) {
            break
        }
        $pType = [BitConverter]::ToUInt32($bytes, $off)
        # PT_INTERP = 3, PT_DYNAMIC = 2 -> static Go binary must have neither.
        if ($pType -eq 3 -or $pType -eq 2) {
            throw "Linux runner must be statically linked (found ELF p_type=$pType): $ElfPath"
        }
    }
}

function Resolve-PinnedGhosttyDll {
    param(
        [string]$RepoRoot,
        [string]$GoArch,
        [string]$ExplicitPath
    )
    $upstreamPath = Join-Path $RepoRoot 'third_party\mygo\UPSTREAM.json'
    if (-not (Test-Path -LiteralPath $upstreamPath -PathType Leaf)) {
        throw "Missing UPSTREAM.json at $upstreamPath"
    }
    $upstream = Get-Content -LiteralPath $upstreamPath -Raw | ConvertFrom-Json
    $targetKey = "windows-$GoArch"
    $artifact = $upstream.ghostty.artifacts.$targetKey
    if ($null -eq $artifact) {
        throw "UPSTREAM.json missing ghostty.artifacts.$targetKey"
    }
    $wantHash = ([string]$artifact.sha256).ToLowerInvariant()
    $wantSize = [int64]$artifact.size_bytes
    $wantName = [string]$artifact.name
    if ($wantHash.Length -ne 64 -or [string]::IsNullOrWhiteSpace($wantName)) {
        throw "UPSTREAM.json has incomplete artifact metadata for $targetKey"
    }

    $candidates = New-Object System.Collections.Generic.List[string]
    if (-not [string]::IsNullOrWhiteSpace($ExplicitPath)) {
        $candidates.Add($ExplicitPath)
    } else {
        if (-not [string]::IsNullOrWhiteSpace($env:MYGO_GHOSTTY_VT)) {
            $candidates.Add($env:MYGO_GHOSTTY_VT)
        }
        $candidates.Add((Join-Path $RepoRoot ".work\tools\ghostty-vt\$wantName"))
        $workGhostty = Join-Path $RepoRoot ".work\stages\p0a-mygo-spike\ghostty-bin\$targetKey\$wantName"
        $candidates.Add($workGhostty)
    }

    $chosen = ''
    foreach ($cand in $candidates) {
        if (-not [string]::IsNullOrWhiteSpace($cand) -and (Test-Path -LiteralPath $cand -PathType Leaf)) {
            $chosen = (Resolve-Path -LiteralPath $cand).ProviderPath
            break
        }
    }
    if ([string]::IsNullOrWhiteSpace($chosen)) {
        throw ("Verified {0} not found locally (checked: {1}). " +
            "Supply -GhosttyDllPath or set MYGO_GHOSTTY_VT; silent runtime download is forbidden.") -f `
            $wantName, ($candidates -join ', ')
    }

    $gotSize = (Get-Item -LiteralPath $chosen).Length
    $gotHash = Get-LowerSha256 -FilePath $chosen
    if ($gotHash -ne $wantHash) {
        throw ("Refusing build: {0} SHA-256 mismatch at {1} (got {2}, want {3} per UPSTREAM.json)" -f `
            $wantName, $chosen, $gotHash, $wantHash)
    }
    if ($wantSize -gt 0 -and $gotSize -ne $wantSize) {
        throw ("Refusing build: {0} byte size mismatch at {1} (got {2}, want {3} per UPSTREAM.json)" -f `
            $wantName, $chosen, $gotSize, $wantSize)
    }
    Write-Host ("Verified {0}: {1} (sha256={2})" -f $wantName, $chosen, $gotHash)
    return @{
        Path   = $chosen
        Name   = $wantName
        Sha256 = $gotHash
    }
}

function Resolve-IsccExecutable {
    param(
        [string]$RepoRoot,
        [string]$ExplicitIscc
    )
    if (-not [string]::IsNullOrWhiteSpace($ExplicitIscc)) {
        if (-not (Test-Path -LiteralPath $ExplicitIscc -PathType Leaf)) {
            throw "Specified ISCC.exe not found: $ExplicitIscc"
        }
        return (Resolve-Path -LiteralPath $ExplicitIscc).ProviderPath
    }
    $cmd = Get-Command 'ISCC.exe' -ErrorAction SilentlyContinue
    if ($null -ne $cmd) {
        return $cmd.Source
    }
    $localTool = Join-Path $RepoRoot '.work\tools\inno-setup-6.7.3\ISCC.exe'
    if (Test-Path -LiteralPath $localTool -PathType Leaf) {
        return $localTool
    }
    throw "ISCC.exe not found on PATH or at $localTool"
}

Assert-SafeVersion -Value $Version

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$repoRoot = (Resolve-Path -LiteralPath (Join-Path $scriptDir '..\..')).ProviderPath
$goArch = if ($Arch -eq 'arm64') { 'arm64' } else { 'amd64' }

# Verify UPSTREAM.json and mygo-plugin.json agree on pinned Ghostty hashes.
Push-Location -LiteralPath $repoRoot
try {
    & go run ./scripts/ci/check_ghostty_manifest.go
    if ($LASTEXITCODE -ne 0) {
        throw "check_ghostty_manifest.go failed with exit code $LASTEXITCODE"
    }
} finally {
    Pop-Location
}

$ghostty = Resolve-PinnedGhosttyDll -RepoRoot $repoRoot -GoArch $goArch -ExplicitPath $GhosttyDllPath

New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null
$resolvedOutputDir = (Resolve-Path -LiteralPath $OutputDir).ProviderPath

if ([string]::IsNullOrWhiteSpace($StageDir)) {
    $StageDir = Join-Path $resolvedOutputDir ("stage-" + $Version + "-" + $Arch)
}
if (Test-Path -LiteralPath $StageDir) {
    Remove-Item -LiteralPath $StageDir -Recurse -Force
}
New-Item -ItemType Directory -Path $StageDir -Force | Out-Null
$resolvedStageDir = (Resolve-Path -LiteralPath $StageDir).ProviderPath

$verDir = Join-Path $resolvedStageDir (Join-Path 'versions' $Version)
$archSubDir = Join-Path $verDir $Arch
$bootstrapOutDir = Join-Path $verDir 'assets\bootstrap'
New-Item -ItemType Directory -Path $verDir -Force | Out-Null
New-Item -ItemType Directory -Path $archSubDir -Force | Out-Null
New-Item -ItemType Directory -Path $bootstrapOutDir -Force | Out-Null

# Build shim + 4 Windows Go binaries + embedded static Linux neowarp-runner.
$shimExe = Join-Path $resolvedStageDir 'neowarp.exe'
$appExe = Join-Path $verDir 'neowarp.exe'
$daemonExe = Join-Path $verDir 'neowarpd.exe'
$runnerExe = Join-Path $verDir 'neowarp-runner.exe'
$ptyRunnerExe = Join-Path $verDir 'neowarp-pty-runner.exe'
$linuxRunnerBin = Join-Path $verDir 'neowarp-runner-linux-amd64'

Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-shim' `
    -OutFile $shimExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview' -GuiSubsystem
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp' `
    -OutFile $appExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview,mygo_noinspector' -GuiSubsystem
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarpd' `
    -OutFile $daemonExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview'
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-runner' `
    -OutFile $runnerExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview'
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-pty-runner' `
    -OutFile $ptyRunnerExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview'
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-runner' `
    -OutFile $linuxRunnerBin -TargetGOOS 'linux' -TargetGOARCH 'amd64' -BuildTags 'mygo_nowebview'

Assert-StaticLinuxElf -ElfPath $linuxRunnerBin

# Run zero-WebView gate on all built Windows executables.
$noWebViewScript = Join-Path $repoRoot 'scripts\ci\check_no_webview.ps1'
foreach ($winBin in @($shimExe, $appExe, $daemonExe, $runnerExe, $ptyRunnerExe)) {
    & $noWebViewScript -BinaryPath $winBin
    if ($LASTEXITCODE -ne 0) {
        throw "check_no_webview.ps1 failed for $winBin"
    }
}

# Stage verified ghostty-vt.dll, MIT ConPTY runtime, icon, bootstrap scripts, and licenses.
$stagedGhostty = Join-Path $verDir $ghostty.Name
Copy-Item -LiteralPath $ghostty.Path -Destination $stagedGhostty -Force

$conptySrc = Join-Path $repoRoot "assets\windows\$Arch\conpty.dll"
$openConsoleSrc = Join-Path $repoRoot "assets\windows\$Arch\OpenConsole.exe"
$iconSrc = Join-Path $repoRoot 'assets\icons\icon.ico'
foreach ($reqFile in @($conptySrc, $openConsoleSrc, $iconSrc)) {
    if (-not (Test-Path -LiteralPath $reqFile -PathType Leaf)) {
        throw "Missing required asset: $reqFile"
    }
}
$stagedConPTY = Join-Path $verDir 'conpty.dll'
Copy-Item -LiteralPath $conptySrc -Destination $stagedConPTY -Force
Copy-Item -LiteralPath $openConsoleSrc -Destination (Join-Path $archSubDir 'OpenConsole.exe') -Force
Copy-Item -LiteralPath $iconSrc -Destination (Join-Path $resolvedStageDir 'icon.ico') -Force

$bootstrapSrcDir = Join-Path $repoRoot 'assets\bootstrap'
$bootstrapFiles = Get-ChildItem -LiteralPath $bootstrapSrcDir -File | Where-Object {
    $_.Extension -ne '.go'
}
if (@($bootstrapFiles).Count -eq 0) {
    throw "No shell bootstrap scripts found in $bootstrapSrcDir"
}
foreach ($bf in $bootstrapFiles) {
    Copy-Item -LiteralPath $bf.FullName -Destination (Join-Path $bootstrapOutDir $bf.Name) -Force
}

$licenseMap = @(
    @{ Src = (Join-Path $repoRoot 'LICENSE-AGPL'); Dst = (Join-Path $verDir 'LICENSE-AGPL') },
    @{ Src = (Join-Path $repoRoot 'LICENSE-MIT'); Dst = (Join-Path $verDir 'LICENSE-MIT') },
    @{ Src = (Join-Path $repoRoot 'assets\windows\LICENSE-WINDOWS-TERMINAL');
       Dst = (Join-Path $verDir 'LICENSE-WINDOWS-TERMINAL') },
    @{ Src = (Join-Path $repoRoot 'THIRD_PARTY_LICENSES.md');
       Dst = (Join-Path $verDir 'THIRD_PARTY_LICENSES.md') }
)
foreach ($entry in $licenseMap) {
    if (-not (Test-Path -LiteralPath $entry.Src -PathType Leaf)) {
        throw "Missing required license file: $($entry.Src)"
    }
    Copy-Item -LiteralPath $entry.Src -Destination $entry.Dst -Force
}

# Re-verify staged ghostty-vt.dll digest after copy and write deterministic SHA256SUMS.txt.
$stagedGhosttyHash = Get-LowerSha256 -FilePath $stagedGhostty
if ($stagedGhosttyHash -ne $ghostty.Sha256) {
    throw "Staged ghostty-vt.dll hash mismatch after copy!"
}

$verPrefix = $verDir.TrimEnd('\') + '\'
$payloadFiles = Get-ChildItem -LiteralPath $verDir -Recurse -File | Sort-Object {
    $_.FullName.Substring($verPrefix.Length).Replace('\', '/')
}
$sumLines = New-Object System.Collections.Generic.List[string]
foreach ($pf in $payloadFiles) {
    $rel = $pf.FullName.Substring($verPrefix.Length).Replace('\', '/')
    $hash = Get-LowerSha256 -FilePath $pf.FullName
    $sumLines.Add("$hash  $rel")
}
$sumsPath = Join-Path $verDir 'SHA256SUMS.txt'
Write-Utf8NoBomLF -FilePath $sumsPath -Text (($sumLines -join "`n") + "`n")

# Write {StageDir}\current.json with verified digests.
$appExeHash = Get-LowerSha256 -FilePath $appExe
$conptyHash = Get-LowerSha256 -FilePath $stagedConPTY
$pointerObj = [ordered]@{
    schema_version    = 1
    version           = $Version
    target_exe        = 'neowarp.exe'
    target_exe_sha256 = $appExeHash
    ghostty_vt_dll    = $ghostty.Name
    ghostty_vt_sha256 = $stagedGhosttyHash
    conpty_dll        = 'conpty.dll'
    conpty_dll_sha256 = $conptyHash
    previous_version  = ''
    updated_at        = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')
}
$currentJsonPath = Join-Path $resolvedStageDir 'current.json'
Write-Utf8NoBomLF -FilePath $currentJsonPath -Text (($pointerObj | ConvertTo-Json -Depth 4) + "`n")

# Smoke-test staged shim verification & version pass-through on native x64 host.
if ($Arch -eq 'x64') {
    $shimInfo = (& $shimExe --shim-info --app-root $resolvedStageDir | Out-String).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($shimInfo)) {
        throw "Staged shim --shim-info check failed: $shimInfo"
    }
    Write-Host "Shim verification: $shimInfo"
    $shimVer = (& $shimExe -version | Out-String).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($shimVer)) {
        throw "Staged shim -version pass-through failed: $shimVer"
    }
    Write-Host "Shim pass-through (-version): $shimVer"
    $shimCheck = (& $shimExe -check | Out-String).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($shimCheck)) {
        throw "Staged shim -check pass-through failed: $shimCheck"
    }
    Write-Host "Shim pass-through (-check): $shimCheck"
}

if ($SkipCompile) {
    Write-Host "SkipCompile set; staged payload ready at: $resolvedStageDir"
    exit 0
}

$isccExe = Resolve-IsccExecutable -RepoRoot $repoRoot -ExplicitIscc $IsccPath
$issScript = Join-Path $scriptDir 'neowarp-ade.iss'
$outputBase = if ([string]::IsNullOrWhiteSpace($OutputName)) {
    "NeoWarp-ADE-Setup"
} else {
    $OutputName
}

$isccArgs = @(
    '/Qp',
    "/DMyAppVersion=$Version",
    "/DReleaseChannel=$Channel",
    "/DArch=$Arch",
    "/DStageDir=$resolvedStageDir",
    "/DRepoRoot=$repoRoot",
    "/DOutputName=$outputBase",
    "/O$resolvedOutputDir"
)
if (-not [string]::IsNullOrWhiteSpace($SignTool)) {
    $isccArgs += "/Scodesign=$SignTool"
    $isccArgs += '/DSIGN_TOOL=1'
}
$isccArgs += $issScript

Write-Host ("Compiling Inno Setup installer via {0}..." -f $isccExe)
& $isccExe @isccArgs
if ($LASTEXITCODE -ne 0) {
    throw "ISCC.exe failed with exit code $LASTEXITCODE"
}

$installerExe = Join-Path $resolvedOutputDir ($outputBase + '.exe')
if (-not (Test-Path -LiteralPath $installerExe -PathType Leaf)) {
    throw "Expected compiled installer not found: $installerExe"
}
$installerHash = Get-LowerSha256 -FilePath $installerExe
Write-Host ("Installer built successfully: {0} (sha256={1})" -f $installerExe, $installerHash)
