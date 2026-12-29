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

    [string]$OutputDir = '',

    [string]$StageDir = '',

    [string]$GhosttyDllPath = '',

    [string]$IsccPath = '',

    [string]$SignTool = '',

    [string]$OutputName = 'NeoWarp-ADE-Setup',

    [string]$PortableDir = '',

    [switch]$PortableZip,

    [switch]$HotStage,

    [switch]$SkipCompile
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

if ([string]::IsNullOrWhiteSpace($OutputDir)) {
    throw (
        'Missing required -OutputDir. Example: ' +
        '.\packaging\windows\build_installer.ps1 -Version <ver> -OutputDir .work\build-out ' +
        '[-StageDir .work\build-stage -PortableDir D:\app\neowarp -HotStage -SkipCompile]'
    )
}

$ps51UtilityModule = 'C:\Windows\System32\WindowsPowerShell\v1.0\Modules\Microsoft.PowerShell.Utility\Microsoft.PowerShell.Utility.psm1'
if ($PSVersionTable.PSVersion.Major -le 5 -and (Test-Path -LiteralPath $ps51UtilityModule -PathType Leaf)) {
    Import-Module $ps51UtilityModule -Force -ErrorAction Stop
}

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
        [switch]$GuiSubsystem,
        [switch]$SkipVersionLdflag
    )
    $prevCgo = $env:CGO_ENABLED
    $prevGoos = $env:GOOS
    $prevGoarch = $env:GOARCH
    try {
        $env:CGO_ENABLED = '0'
        $env:GOOS = $TargetGOOS
        $env:GOARCH = $TargetGOARCH
        $argsList = @('build', '-trimpath', '-buildvcs=false')
        $ldFlags = @('-s', '-w')
        if (-not $SkipVersionLdflag) {
            $ldFlags += "-X github.com/Rycen7822/NeoWarp/platform/buildinfo.Version=$Version"
        }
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

function Resolve-HotStageVersion {
    param(
        [string]$RequestedVersion,
        [string]$TargetDir
    )
    if ([string]::IsNullOrWhiteSpace($TargetDir)) {
        return $RequestedVersion
    }
    $runningVer = ''
    $ptrPath = Join-Path $TargetDir 'current.json'
    if (Test-Path -LiteralPath $ptrPath -PathType Leaf) {
        try {
            $ptrDoc = Get-Content -LiteralPath $ptrPath -Raw | ConvertFrom-Json
            if ($null -ne $ptrDoc -and $null -ne $ptrDoc.version) {
                $runningVer = [string]$ptrDoc.version
            }
        } catch {
            $runningVer = ''
        }
    }
    $versionsRoot = Join-Path $TargetDir 'versions'
    $dstDir = Join-Path $versionsRoot $RequestedVersion
    if (($RequestedVersion -ine $runningVer) -and -not (Test-Path -LiteralPath $dstDir)) {
        return $RequestedVersion
    }

    $baseVer = $RequestedVersion
    $plusIdx = $baseVer.IndexOf('+')
    if ($plusIdx -gt 0) {
        $baseVer = $baseVer.Substring(0, $plusIdx)
    }
    $stamp = [DateTime]::UtcNow.ToString('yyyyMMddHHmmss')
    $candidate = "$baseVer+$stamp"
    $suffix = 0
    while (($candidate -ieq $runningVer) -or (Test-Path -LiteralPath (Join-Path $versionsRoot $candidate))) {
        $suffix++
        $candidate = "$baseVer+$stamp.$suffix"
    }
    Write-Host ("HotStage: target version '{0}' is active/existing; staging unique version '{1}'." -f `
        $RequestedVersion, $candidate)
    return $candidate
}

if ($HotStage -and -not [string]::IsNullOrWhiteSpace($PortableDir)) {
    $Version = Resolve-HotStageVersion -RequestedVersion $Version -TargetDir $PortableDir
}

Assert-SafeVersion -Value $Version

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$repoRoot = (Resolve-Path -LiteralPath (Join-Path $scriptDir '..\..')).ProviderPath
$goArch = if ($Arch -eq 'arm64') { 'arm64' } else { 'amd64' }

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
$systemSkillsOutDir = Join-Path $verDir 'assets\skills\.system'
New-Item -ItemType Directory -Path $verDir -Force | Out-Null
New-Item -ItemType Directory -Path $archSubDir -Force | Out-Null
New-Item -ItemType Directory -Path $bootstrapOutDir -Force | Out-Null
New-Item -ItemType Directory -Path $systemSkillsOutDir -Force | Out-Null

$shimExe = Join-Path $resolvedStageDir 'neowarp.exe'
$appExe = Join-Path $verDir 'neowarp.exe'
$ptyExe = Join-Path $verDir 'neowarp-pty.exe'
$daemonExe = Join-Path $verDir 'neowarpd.exe'
$edgeExe = Join-Path $verDir 'neowarp-edge.exe'
$agentExe = Join-Path $verDir 'neowarp-agent.exe'

Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-shim' `
    -OutFile $shimExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview' -GuiSubsystem -SkipVersionLdflag
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp' `
    -OutFile $appExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview,mygo_noinspector' -GuiSubsystem
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-pty' `
    -OutFile $ptyExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview' -SkipVersionLdflag
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarpd' `
    -OutFile $daemonExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview' -SkipVersionLdflag
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-edge' `
    -OutFile $edgeExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview' -SkipVersionLdflag
Invoke-GoBuild -RepoRoot $repoRoot -Package './cmd/neowarp-agent' `
    -OutFile $agentExe -TargetGOOS 'windows' -TargetGOARCH $goArch -BuildTags 'mygo_nowebview' -SkipVersionLdflag

$noWebViewScript = Join-Path $repoRoot 'scripts\ci\check_no_webview.ps1'
foreach ($winBin in @($shimExe, $appExe, $ptyExe, $daemonExe, $edgeExe, $agentExe)) {
    & $noWebViewScript -BinaryPath $winBin
    if ($LASTEXITCODE -ne 0) {
        throw "check_no_webview.ps1 failed for $winBin"
    }
}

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

$builtinSkillsSrcDir = Join-Path $repoRoot 'core\bots\home\skills'
$skillDirs = @(Get-ChildItem -LiteralPath $builtinSkillsSrcDir -Directory | Where-Object {
    -not $_.Name.StartsWith('.') -and (Test-Path -LiteralPath (Join-Path $_.FullName 'SKILL.md') -PathType Leaf)
})
[string[]]$skillNames = @($skillDirs | ForEach-Object { $_.Name })
[System.Array]::Sort($skillNames, [System.StringComparer]::Ordinal)
foreach ($reqSkill in @('bot-collaboration', 'declarative-generative-ui')) {
    if ($skillNames -notcontains $reqSkill) {
        throw "Missing required built-in system skill '$reqSkill' in $builtinSkillsSrcDir"
    }
}
$sha256 = [System.Security.Cryptography.SHA256]::Create()
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$nulByte = [byte[]]@(0)
$stagedSkillFileCount = 0
try {
    foreach ($skillName in $skillNames) {
        $skillRoot = Join-Path $builtinSkillsSrcDir $skillName
        $skillRootPrefix = $skillRoot.TrimEnd('\') + '\'
        [string[]]$relInSkillList = @(Get-ChildItem -LiteralPath $skillRoot -Recurse -File | ForEach-Object {
            $_.FullName.Substring($skillRootPrefix.Length).Replace('\', '/')
        })
        [System.Array]::Sort($relInSkillList, [System.StringComparer]::Ordinal)
        foreach ($relInSkill in $relInSkillList) {
            $srcPath = Join-Path $skillRoot ($relInSkill.Replace('/', '\'))
            $rel = "$skillName/$relInSkill"
            $dst = Join-Path $systemSkillsOutDir ($rel.Replace('/', '\'))
            New-Item -ItemType Directory -Path (Split-Path -Parent $dst) -Force | Out-Null
            $normBody = ([System.IO.File]::ReadAllText($srcPath) -replace "`r`n", "`n")
            [System.IO.File]::WriteAllText($dst, $normBody, $utf8NoBom)
            $relBytes = $utf8NoBom.GetBytes($rel)
            $bodyBytes = $utf8NoBom.GetBytes($normBody)
            [void]$sha256.TransformBlock($relBytes, 0, $relBytes.Length, $relBytes, 0)
            [void]$sha256.TransformBlock($nulByte, 0, 1, $nulByte, 0)
            [void]$sha256.TransformBlock($bodyBytes, 0, $bodyBytes.Length, $bodyBytes, 0)
            [void]$sha256.TransformBlock($nulByte, 0, 1, $nulByte, 0)
            $stagedSkillFileCount++
        }
    }
    [void]$sha256.TransformFinalBlock([byte[]]@(), 0, 0)
    $sysSkillsMarker = ([System.BitConverter]::ToString($sha256.Hash) -replace '-', '').ToLowerInvariant()
} finally {
    $sha256.Dispose()
}
Write-Utf8NoBomLF -FilePath (Join-Path $systemSkillsOutDir '.neowarp-system-skills.marker') -Text ($sysSkillsMarker + "`n")
Write-Host ("Staged built-in system skills: {0} (files={1}, marker={2})" -f ($skillNames -join ', '), $stagedSkillFileCount, $sysSkillsMarker)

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

$appExeHash = Get-LowerSha256 -FilePath $appExe
$conptyHash = Get-LowerSha256 -FilePath $stagedConPTY
$pointerObj = [ordered]@{
    schema_version    = 1
    version           = $Version
    target_exe        = 'neowarp.exe'
    target_exe_sha256 = $appExeHash
    ghostty_vt_dll    = $ghostty.Name
    ghostty_vt_sha256 = $stagedGhosttyHash
    conpty_dll             = 'conpty.dll'
    conpty_dll_sha256      = $conptyHash
    pty_protocol_version   = 1
    agent_protocol_version = 1
    previous_version       = ''
    updated_at             = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')
}
$currentJsonPath = Join-Path $resolvedStageDir 'current.json'
Write-Utf8NoBomLF -FilePath $currentJsonPath -Text (($pointerObj | ConvertTo-Json -Depth 4) + "`n")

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
    $edgeCheck = (& $edgeExe -check | Out-String).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($edgeCheck)) {
        throw "Staged neowarp-edge -check failed: $edgeCheck"
    }
    Write-Host "Staged neowarp-edge -check: $edgeCheck"
    $agentCheck = (& $agentExe -check | Out-String).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($agentCheck)) {
        throw "Staged neowarp-agent -check failed: $agentCheck"
    }
    Write-Host "Staged neowarp-agent -check: $agentCheck"
}

function Remove-TreeSafe {
    param([string]$Root)
    if (-not (Test-Path -LiteralPath $Root)) { return }
    Get-ChildItem -LiteralPath $Root -File -Recurse -Force | ForEach-Object {
        Remove-Item -LiteralPath $_.FullName -Force
    }
    Get-ChildItem -LiteralPath $Root -Directory -Recurse -Force |
        Sort-Object { $_.FullName.Length } -Descending |
        ForEach-Object { Remove-Item -LiteralPath $_.FullName -Force }
    Remove-Item -LiteralPath $Root -Force
}

function Write-PortableLauncherCmd {
    param([string]$TargetDir)
    $cmdPath = Join-Path $TargetDir 'neowarp-portable.cmd'
    if (Test-Path -LiteralPath $cmdPath -PathType Leaf) {
        return
    }
    $cmdLines = @(
        '@echo off',
        'setlocal',
        'set "PORTABLE_ROOT=%~dp0"',
        'if "%PORTABLE_ROOT:~-1%"=="\" set "PORTABLE_ROOT=%PORTABLE_ROOT:~0,-1%"',
        'set "NEOWARP_ADE_DATA_DIR=%PORTABLE_ROOT%\data"',
        'if "%~1"=="" (',
        '    start "" "%PORTABLE_ROOT%\neowarp.exe" --shim-detach -data-dir "%PORTABLE_ROOT%\data"',
        ') else (',
        '    "%PORTABLE_ROOT%\neowarp.exe" -data-dir "%PORTABLE_ROOT%\data" %*',
        ')'
    )
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($cmdPath, (($cmdLines -join "`r`n") + "`r`n"), $utf8NoBom)
}

function Remove-StaleOldFiles {
    param([string]$DestPath)
    $parentDir = Split-Path -Parent $DestPath
    $leafName = Split-Path -Leaf $DestPath
    if ([string]::IsNullOrWhiteSpace($parentDir) -or -not (Test-Path -LiteralPath $parentDir -PathType Container)) {
        return
    }
    foreach ($pat in @("$leafName.old", "$leafName.old.*")) {
        Get-ChildItem -LiteralPath $parentDir -Filter $pat -File -Force -ErrorAction SilentlyContinue | ForEach-Object {
            try {
                Remove-Item -LiteralPath $_.FullName -Force -ErrorAction Stop
            } catch {
            }
        }
    }
}

function Get-LiveLeaseVersions {
    param([string]$DataDir)
    $result = New-Object System.Collections.Generic.List[string]
    if ([string]::IsNullOrWhiteSpace($DataDir)) {
        return $result
    }
    $leaseDir = Join-Path $DataDir 'run\active-hosts'
    if (-not (Test-Path -LiteralPath $leaseDir -PathType Container)) {
        return $result
    }
    $files = Get-ChildItem -LiteralPath $leaseDir -Filter '*.json' -File -ErrorAction SilentlyContinue
    foreach ($f in $files) {
        try {
            $doc = Get-Content -LiteralPath $f.FullName -Raw -ErrorAction Stop | ConvertFrom-Json
        } catch {
            continue
        }
        if ($null -eq $doc) { continue }
        $pidProp = $doc.PSObject.Properties['pid']
        if ($null -eq $pidProp) { continue }
        $leasePid = [int]$pidProp.Value
        if ($leasePid -le 0) { continue }
        $proc = Get-Process -Id $leasePid -ErrorAction SilentlyContinue
        if ($null -eq $proc) { continue }

        $startProp = $doc.PSObject.Properties['started_at_unix']
        if ($null -ne $startProp -and [int64]$startProp.Value -gt 0) {
            try {
                $actualStart = (New-Object DateTimeOffset($proc.StartTime.ToUniversalTime())).ToUnixTimeSeconds()
                if ([Math]::Abs($actualStart - [int64]$startProp.Value) -gt 5) {
                    continue
                }
            } catch {
            }
        }
        $exePath = ''
        $exeProp = $doc.PSObject.Properties['exe_path']
        if ($null -ne $exeProp -and -not [string]::IsNullOrWhiteSpace([string]$exeProp.Value)) {
            $exePath = [string]$exeProp.Value
            try {
                $actualPath = [string]$proc.Path
                if (-not [string]::IsNullOrWhiteSpace($actualPath)) {
                    $normWant = [System.IO.Path]::GetFullPath($exePath).TrimEnd('\').ToLowerInvariant()
                    $normActual = [System.IO.Path]::GetFullPath($actualPath).TrimEnd('\').ToLowerInvariant()
                    if ($normWant -ne $normActual) {
                        continue
                    }
                }
            } catch {
            }
        }
        $ver = ''
        $verProp = $doc.PSObject.Properties['version']
        if ($null -ne $verProp) {
            $ver = ([string]$verProp.Value).Trim()
        }
        if (([string]::IsNullOrWhiteSpace($ver) -or $ver -eq '1.0.0-dev') -and -not [string]::IsNullOrWhiteSpace($exePath)) {
            $verMatches = [regex]::Matches($exePath.Replace('\', '/'), '(?i)(?:^|/)versions/([^/]+)/[^/]+')
            if ($verMatches.Count -gt 0) {
                $cand = $verMatches[$verMatches.Count - 1].Groups[1].Value.Trim()
                if (-not [string]::IsNullOrWhiteSpace($cand) -and -not $cand.StartsWith('.') -and -not $cand.Contains('..')) {
                    $ver = $cand
                }
            }
        }
        if (-not [string]::IsNullOrWhiteSpace($ver)) {
            $result.Add($ver)
        }
    }
    return $result
}

function Sync-FileHotSafe {
    param(
        [string]$SourcePath,
        [string]$DestPath
    )
    Remove-StaleOldFiles -DestPath $DestPath
    $srcHash = Get-LowerSha256 -FilePath $SourcePath
    if (Test-Path -LiteralPath $DestPath -PathType Leaf) {
        $dstHash = Get-LowerSha256 -FilePath $DestPath
        if ($srcHash -eq $dstHash) {
            return $false
        }
        $oldPath = $DestPath + '.old'
        if (Test-Path -LiteralPath $oldPath -PathType Leaf) {
            try {
                Remove-Item -LiteralPath $oldPath -Force -ErrorAction Stop
            } catch {
                $oldPath = "{0}.old.{1}" -f $DestPath, $PID
            }
        }
        Move-Item -LiteralPath $DestPath -Destination $oldPath -Force
    }
    Copy-Item -LiteralPath $SourcePath -Destination $DestPath -Force
    Remove-StaleOldFiles -DestPath $DestPath
    return $true
}

function Assert-StagedVersionHashes {
    param([string]$VersionDir)
    $sumsFile = Join-Path $VersionDir 'SHA256SUMS.txt'
    if (-not (Test-Path -LiteralPath $sumsFile -PathType Leaf)) {
        throw "HotStage verification failed: missing SHA256SUMS.txt in $VersionDir"
    }
    $lines = [System.IO.File]::ReadAllLines($sumsFile)
    $verified = 0
    foreach ($rawLine in $lines) {
        $line = $rawLine.Trim()
        if ([string]::IsNullOrWhiteSpace($line) -or $line.StartsWith('#')) {
            continue
        }
        if ($line -notmatch '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
            throw "HotStage verification failed: malformed SHA256SUMS.txt entry: $line"
        }
        $wantHash = $Matches[1].ToLowerInvariant()
        $relPath = $Matches[2].Trim()
        $fullPath = Join-Path $VersionDir ($relPath.Replace('/', '\'))
        if (-not (Test-Path -LiteralPath $fullPath -PathType Leaf)) {
            throw "HotStage verification failed: missing staged file $relPath"
        }
        $gotHash = Get-LowerSha256 -FilePath $fullPath
        if ($gotHash -ne $wantHash) {
            throw ("HotStage verification failed: hash mismatch for {0} (got {1}, want {2})" -f `
                $relPath, $gotHash, $wantHash)
        }
        $verified++
    }
    if ($verified -eq 0) {
        throw "HotStage verification failed: SHA256SUMS.txt contained zero entries"
    }
}

function Sync-SystemSkillsSafe {
    param(
        [string]$DataDir,
        [string]$SystemSkillsSrc,
        [switch]$HotMode
    )
    $skillsRoot = Join-Path $DataDir 'skills'
    $portableSysDir = Join-Path $skillsRoot '.system'
    $srcMarkerPath = Join-Path $SystemSkillsSrc '.neowarp-system-skills.marker'
    $dstMarkerPath = Join-Path $portableSysDir '.neowarp-system-skills.marker'

    if ($HotMode -and (Test-Path -LiteralPath $srcMarkerPath -PathType Leaf) -and
        (Test-Path -LiteralPath $dstMarkerPath -PathType Leaf)) {
        $srcMarker = ([System.IO.File]::ReadAllText($srcMarkerPath)).Trim()
        $dstMarker = ([System.IO.File]::ReadAllText($dstMarkerPath)).Trim()
        if ($srcMarker -eq $dstMarker -and -not [string]::IsNullOrWhiteSpace($srcMarker)) {
            Write-Host ("HotStage: system skills marker unchanged ({0}); skipping update." -f $srcMarker)
            return
        }
    }

    if (-not $HotMode) {
        Remove-TreeSafe -Root $portableSysDir
        New-Item -ItemType Directory -Path $portableSysDir -Force | Out-Null
        Copy-Item -Path (Join-Path $SystemSkillsSrc '*') -Destination $portableSysDir -Recurse -Force
        return
    }

    New-Item -ItemType Directory -Path $skillsRoot -Force | Out-Null
    $tmpSysDir = Join-Path $skillsRoot ".system.tmp-$PID"
    $bakSysDir = Join-Path $skillsRoot ".system.old-$PID"
    Remove-TreeSafe -Root $tmpSysDir
    Remove-TreeSafe -Root $bakSysDir
    New-Item -ItemType Directory -Path $tmpSysDir -Force | Out-Null
    try {
        Copy-Item -Path (Join-Path $SystemSkillsSrc '*') -Destination $tmpSysDir -Recurse -Force
        $hadExisting = Test-Path -LiteralPath $portableSysDir -PathType Container
        if ($hadExisting) {
            Move-Item -LiteralPath $portableSysDir -Destination $bakSysDir -Force
        }
        try {
            Move-Item -LiteralPath $tmpSysDir -Destination $portableSysDir -Force
        } catch {
            if ($hadExisting -and (Test-Path -LiteralPath $bakSysDir -PathType Container) -and
                -not (Test-Path -LiteralPath $portableSysDir)) {
                Move-Item -LiteralPath $bakSysDir -Destination $portableSysDir -Force
            }
            throw
        }
        if (Test-Path -LiteralPath $bakSysDir -PathType Container) {
            try {
                Remove-TreeSafe -Root $bakSysDir
            } catch {
                Write-Host ("HotStage: deferred cleanup of {0} ({1})" -f $bakSysDir, $_.Exception.Message)
            }
        }
    } finally {
        if (Test-Path -LiteralPath $tmpSysDir) {
            Remove-TreeSafe -Root $tmpSysDir
        }
    }
}

function Sync-PortableTarget {
    param(
        [string]$TargetDir,
        [string]$StageRoot,
        [string]$Ver,
        [string]$SystemSkillsSrc,
        [switch]$HotMode
    )
    New-Item -ItemType Directory -Path $TargetDir -Force | Out-Null
    $resolvedTarget = (Resolve-Path -LiteralPath $TargetDir).ProviderPath
    $versionsRoot = Join-Path $resolvedTarget 'versions'
    New-Item -ItemType Directory -Path $versionsRoot -Force | Out-Null
    $dstVerDir = Join-Path $versionsRoot $Ver
    $targetShim = Join-Path $resolvedTarget 'neowarp.exe'
    $dataDir = Join-Path $resolvedTarget 'data'

    if ($HotMode) {
        if (Test-Path -LiteralPath $dstVerDir) {
            throw "HotStage refuses to overwrite existing version directory: $dstVerDir"
        }
        $shimUpdated = Sync-FileHotSafe -SourcePath (Join-Path $StageRoot 'neowarp.exe') -DestPath $targetShim
        if (-not $shimUpdated) {
            Write-Host "HotStage: shim neowarp.exe SHA-256 unchanged; skipping replacement."
        }
        [void](Sync-FileHotSafe -SourcePath (Join-Path $StageRoot 'icon.ico') `
            -DestPath (Join-Path $resolvedTarget 'icon.ico'))

        $stageVerDir = Join-Path $versionsRoot ".stage-$Ver-$PID"
        Remove-TreeSafe -Root $stageVerDir
        New-Item -ItemType Directory -Path $stageVerDir -Force | Out-Null
        try {
            Copy-Item -Path (Join-Path $StageRoot "versions\$Ver\*") -Destination $stageVerDir -Recurse -Force
            Assert-StagedVersionHashes -VersionDir $stageVerDir
            Rename-Item -LiteralPath $stageVerDir -NewName $Ver
        } catch {
            if (Test-Path -LiteralPath $stageVerDir) {
                Remove-TreeSafe -Root $stageVerDir
            }
            throw
        }

        Write-PortableLauncherCmd -TargetDir $resolvedTarget
        Sync-SystemSkillsSafe -DataDir $dataDir -SystemSkillsSrc $SystemSkillsSrc -HotMode

        $switchOut = (& $targetShim "--shim-switch-version=$Ver" --app-root $resolvedTarget `
            -pty-protocol-version 1 -agent-protocol-version 1 | Out-String).Trim()
        if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($switchOut)) {
            throw "HotStage --shim-switch-version failed (exit=$LASTEXITCODE): $switchOut"
        }
        Write-Host "HotStage switched version: $switchOut"

        $gcOut = (& $targetShim --shim-gc --app-root $resolvedTarget | Out-String).Trim()
        if ($LASTEXITCODE -ne 0) {
            throw "HotStage --shim-gc failed (exit=$LASTEXITCODE): $gcOut"
        }
        if (-not [string]::IsNullOrWhiteSpace($gcOut)) {
            Write-Host "HotStage GC: $gcOut"
        }
        return $resolvedTarget
    }

    New-Item -ItemType Directory -Path $dstVerDir -Force | Out-Null
    Copy-Item -LiteralPath (Join-Path $StageRoot 'neowarp.exe') -Destination $targetShim -Force
    Copy-Item -LiteralPath (Join-Path $StageRoot 'icon.ico') -Destination (Join-Path $resolvedTarget 'icon.ico') -Force
    Copy-Item -Path (Join-Path $StageRoot "versions\$Ver\*") -Destination $dstVerDir -Recurse -Force
    Copy-Item -LiteralPath (Join-Path $StageRoot 'current.json') -Destination (Join-Path $resolvedTarget 'current.json') -Force
    Write-PortableLauncherCmd -TargetDir $resolvedTarget
    Sync-SystemSkillsSafe -DataDir $dataDir -SystemSkillsSrc $SystemSkillsSrc

    $protectedVersions = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    [void]$protectedVersions.Add($Ver)
    foreach ($leaseDataDir in @($dataDir, $env:NEOWARP_ADE_DATA_DIR)) {
        if (-not [string]::IsNullOrWhiteSpace($leaseDataDir)) {
            foreach ($lv in @(Get-LiveLeaseVersions -DataDir $leaseDataDir)) {
                if (-not [string]::IsNullOrWhiteSpace($lv)) {
                    [void]$protectedVersions.Add($lv)
                }
            }
        }
    }
    if (Test-Path -LiteralPath $versionsRoot -PathType Container) {
        Get-ChildItem -LiteralPath $versionsRoot -Directory | Where-Object { -not $protectedVersions.Contains($_.Name) } | ForEach-Object {
            Remove-TreeSafe -Root $_.FullName
        }
    }
    return $resolvedTarget
}

if (-not [string]::IsNullOrWhiteSpace($PortableDir)) {
    $deployedPortable = Sync-PortableTarget -TargetDir $PortableDir -StageRoot $resolvedStageDir `
        -Ver $Version -SystemSkillsSrc $systemSkillsOutDir -HotMode:$HotStage
    if ($Arch -eq 'x64') {
        $prevDataDir = $env:NEOWARP_ADE_DATA_DIR
        $prevActiveVer = $env:NEOWARP_ADE_ACTIVE_VERSION
        try {
            $env:NEOWARP_ADE_DATA_DIR = Join-Path $deployedPortable 'data'
            $env:NEOWARP_ADE_ACTIVE_VERSION = $Version
            $pShim = (& (Join-Path $deployedPortable 'neowarp.exe') --shim-info --app-root $deployedPortable | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pShim)) {
                throw "Portable --shim-info failed: $pShim"
            }
            $pVer = (& (Join-Path $deployedPortable 'neowarp.exe') -version | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pVer)) {
                throw "Portable -version failed: $pVer"
            }
            $pChk = (& (Join-Path $deployedPortable 'neowarp.exe') -check | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pChk)) {
                throw "Portable -check failed: $pChk"
            }
            $pPty = (& (Join-Path $deployedPortable "versions\$Version\neowarp-pty.exe") -check | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pPty)) {
                throw "Portable neowarp-pty -check failed: $pPty"
            }
            $pDaemon = (& (Join-Path $deployedPortable "versions\$Version\neowarpd.exe") -check | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pDaemon)) {
                throw "Portable neowarpd -check failed: $pDaemon"
            }
            $pEdge = (& (Join-Path $deployedPortable "versions\$Version\neowarp-edge.exe") -check | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pEdge)) {
                throw "Portable neowarp-edge -check failed: $pEdge"
            }
            $pAgent = (& (Join-Path $deployedPortable "versions\$Version\neowarp-agent.exe") -check | Out-String).Trim()
            if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($pAgent)) {
                throw "Portable neowarp-agent -check failed: $pAgent"
            }
            Write-Host "Portable verified ($deployedPortable): $pVer"
            Write-Host "Portable neowarp-pty -check: $pPty"
            Write-Host "Portable neowarpd -check: $pDaemon"
            Write-Host "Portable neowarp-edge -check: $pEdge"
            Write-Host "Portable neowarp-agent -check: $pAgent"
        } finally {
            $env:NEOWARP_ADE_DATA_DIR = $prevDataDir
            $env:NEOWARP_ADE_ACTIVE_VERSION = $prevActiveVer
        }
    }
}

if ($PortableZip) {
    $zipStage = Join-Path $resolvedOutputDir ("portable-zip-stage-" + $Version + "-" + $Arch)
    Remove-TreeSafe -Root $zipStage
    [void](Sync-PortableTarget -TargetDir $zipStage -StageRoot $resolvedStageDir `
        -Ver $Version -SystemSkillsSrc $systemSkillsOutDir)
    $zipName = "NeoWarp-ADE-$Version-$Channel-windows-$Arch-portable.zip"
    $zipPath = Join-Path $resolvedOutputDir $zipName
    if (Test-Path -LiteralPath $zipPath) {
        Remove-Item -LiteralPath $zipPath -Force
    }
    Compress-Archive -Path (Join-Path $zipStage '*') -DestinationPath $zipPath -CompressionLevel Optimal
    Remove-TreeSafe -Root $zipStage
    $zipHash = Get-LowerSha256 -FilePath $zipPath
    Write-Host ("Portable zip built successfully: {0} (sha256={1})" -f $zipPath, $zipHash)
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
