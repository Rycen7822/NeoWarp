# NeoWarp lightweight non-intrusive PowerShell integration (PS 5.1 + pwsh 7+).
# Emits standard OSC 7 (cwd) and OSC 133 (A/B/C/D) without breaking themes or PSReadLine.

if ($global:NeoWarpShellIntegrationLoaded) {
    return
}
$global:NeoWarpShellIntegrationLoaded = $true
$global:__NeoWarpCommandExecuted = $false

$global:__NeoWarpHostName = [System.Net.Dns]::GetHostName()
if ([string]::IsNullOrWhiteSpace($global:__NeoWarpHostName)) {
    $global:__NeoWarpHostName = 'localhost'
}

function global:__NeoWarpEncodePath {
    param([string]$Path)
    if ([string]::IsNullOrEmpty($Path)) {
        return '/'
    }
    $normalized = $Path -replace '\\', '/'
    if (-not $normalized.StartsWith('/')) {
        $normalized = '/' + $normalized
    }
    $segments = $normalized.Split('/')
    $encoded = New-Object System.Collections.Generic.List[string]
    for ($i = 0; $i -lt $segments.Length; $i++) {
        $seg = $segments[$i]
        if ($i -eq 1 -and $seg -match '^[A-Za-z]:$') {
            $encoded.Add($seg)
        } else {
            $encoded.Add([System.Uri]::EscapeDataString($seg))
        }
    }
    return ($encoded -join '/')
}

function global:__NeoWarpEmitOsc7 {
    $loc = $ExecutionContext.SessionState.Path.CurrentLocation
    if ($null -eq $loc -or $loc.Provider.Name -ne 'FileSystem') {
        return ''
    }
    $esc = [char]0x1b
    $bel = [char]0x07
    $encoded = __NeoWarpEncodePath -Path $loc.ProviderPath
    return "$esc]7;file://$($global:__NeoWarpHostName)$encoded$bel"
}

if (Test-Path Function:\prompt) {
    $global:__NeoWarpOriginalPrompt = $function:prompt
} else {
    $global:__NeoWarpOriginalPrompt = { "PS $($ExecutionContext.SessionState.Path.CurrentLocation)> " }
}

function global:prompt {
    $nwOk = $?
    $nwLastExit = $global:LASTEXITCODE
    $nwCode = 0
    if (-not $nwOk) {
        if ($null -ne $nwLastExit -and $nwLastExit -is [int] -and $nwLastExit -ne 0) {
            $nwCode = $nwLastExit
        } else {
            $nwCode = 1
        }
    }

    $esc = [char]0x1b
    $bel = [char]0x07
    $prefix = ''
    if ($global:__NeoWarpCommandExecuted) {
        $prefix += "$esc]133;D;$nwCode$bel"
        $global:__NeoWarpCommandExecuted = $false
    }
    $prefix += (__NeoWarpEmitOsc7)

    $global:LASTEXITCODE = $nwLastExit
    $inner = ''
    if ($null -ne $global:__NeoWarpOriginalPrompt) {
        $inner = & $global:__NeoWarpOriginalPrompt
    }
    $global:LASTEXITCODE = $nwLastExit

    if ($null -eq $inner) {
        $inner = ''
    }
    return "$prefix$esc]133;A$bel$inner$esc]133;B$bel"
}

if (Test-Path Function:\PSConsoleHostReadLine) {
    $global:__NeoWarpOriginalReadLine = $function:PSConsoleHostReadLine
    function global:PSConsoleHostReadLine {
        $line = & $global:__NeoWarpOriginalReadLine
        if (-not [string]::IsNullOrWhiteSpace($line)) {
            $esc = [char]0x1b
            $bel = [char]0x07
            $global:__NeoWarpCommandExecuted = $true
            [Console]::Write("$esc]133;C$bel")
        }
        return $line
    }
}
