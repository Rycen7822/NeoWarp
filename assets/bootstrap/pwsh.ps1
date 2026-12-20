if ($global:NeoWarpShellIntegrationLoaded) {
    return
}
$global:NeoWarpShellIntegrationLoaded = $true
$global:__NeoWarpCommandExecuted = $false
$global:__NeoWarpBlockCount = 0
$global:__NeoWarpEnvHadValues = $false
$global:__NeoWarpEnvKeys = @(
    'CONDA_DEFAULT_ENV', 'CONDA_PREFIX', 'CONDA_SHLVL', 'CONDA_PROMPT_MODIFIER',
    'VIRTUAL_ENV', 'UV_PROJECT_ENVIRONMENT', 'UV_PYTHON',
    'NVM_BIN', 'NVM_DIR', 'NODE_ENV', 'NPM_CONFIG_PREFIX', 'NPM_CONFIG_CACHE',
    'PNPM_HOME', 'FNM_MULTISHELL_PATH', 'VOLTA_HOME',
    'PYENV_VERSION', 'GOROOT', 'GOPATH', 'RUSTUP_TOOLCHAIN'
)

$global:__NeoWarpHostName = [System.Net.Dns]::GetHostName()
if ([string]::IsNullOrWhiteSpace($global:__NeoWarpHostName)) {
    $global:__NeoWarpHostName = 'localhost'
}

function global:__NeoWarpIsWarpMode {
    return ($env:NEOWARP_INPUT_MODE -eq 'warp')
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

function global:__NeoWarpEmitEnv {
    $sb = New-Object System.Text.StringBuilder
    foreach ($k in $global:__NeoWarpEnvKeys) {
        $v = [System.Environment]::GetEnvironmentVariable($k)
        if (-not [string]::IsNullOrEmpty($v)) {
            if ($v.IndexOf("`n") -ge 0 -or $v.IndexOf("`r") -ge 0) {
                $v = $v -replace "`r`n|`r|`n", ' '
            }
            [void]$sb.Append($k).Append('=').Append($v).Append("`n")
        }
    }
    $esc = [char]0x1b
    $bel = [char]0x07
    if ($sb.Length -gt 0) {
        $global:__NeoWarpEnvHadValues = $true
        $b64 = [System.Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($sb.ToString()))
        return "$esc]1337;NeoWarpEnv=$b64$bel"
    }
    if ($global:__NeoWarpEnvHadValues) {
        $global:__NeoWarpEnvHadValues = $false
        return "$esc]1337;NeoWarpEnv=$bel"
    }
    return ''
}

function global:__NeoWarpDecodeUtf8B64 {
    param([string]$Value)
    if ([string]::IsNullOrEmpty($Value)) {
        return ''
    }
    try {
        $bytes = [System.Convert]::FromBase64String($Value)
        return [System.Text.Encoding]::UTF8.GetString($bytes)
    } catch {
        return ''
    }
}

function global:__NeoWarpWriteBlockHeader {
    param([string]$Command, [string]$Branch)
    $trimmed = $Command.Trim().ToLowerInvariant()
    if ($trimmed -eq 'cls' -or $trimmed -eq 'clear' -or $trimmed -eq 'clear-host') {
        $global:__NeoWarpBlockCount = 0
        return
    }
    $esc = [char]0x1b
    $loc = $ExecutionContext.SessionState.Path.CurrentLocation
    $cwd = ''
    if ($null -ne $loc) {
        $cwd = $loc.ProviderPath
    }
    $meta = $cwd
    if (-not [string]::IsNullOrWhiteSpace($Branch)) {
        $meta = "$cwd git:($Branch)"
    }
    $cmdText = $Command -replace "`r`n", "`n" -replace "`r", "`n" -replace "`n", "`r`n"
    if ($global:__NeoWarpBlockCount -gt 0) {
        [Console]::Write("`r`n")
    }
    $global:__NeoWarpBlockCount++
    if (-not [string]::IsNullOrWhiteSpace($meta)) {
        [Console]::Write("$esc[2m$meta$esc[0m`r`n")
    }
    [Console]::Write("$esc[1m$cmdText$esc[0m`r`n")
}

function global:__NeoWarpReadLineSilent {
    if ([Console]::IsInputRedirected) {
        return [Console]::In.ReadLine()
    }
    $sb = New-Object System.Text.StringBuilder
    $prevTreat = [Console]::TreatControlCAsInput
    [Console]::TreatControlCAsInput = $true
    try {
        while ($true) {
            $k = [Console]::ReadKey($true)
            if (($k.Modifiers -band [ConsoleModifiers]::Control) -ne 0 -and $k.Key -eq [ConsoleKey]::C) {
                return ''
            }
            if ($k.Key -eq [ConsoleKey]::Enter) {
                break
            }
            if ($k.Key -eq [ConsoleKey]::Backspace) {
                if ($sb.Length -gt 0) {
                    [void]$sb.Remove($sb.Length - 1, 1)
                }
                continue
            }
            if ($k.KeyChar -ne [char]0) {
                [void]$sb.Append($k.KeyChar)
            }
        }
    } finally {
        [Console]::TreatControlCAsInput = $prevTreat
    }
    return $sb.ToString()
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
    $prefix += (__NeoWarpEmitEnv)

    if (__NeoWarpIsWarpMode) {
        $global:LASTEXITCODE = $nwLastExit
        return "$prefix$esc[?25l$esc]133;A$bel$esc]133;B$bel"
    }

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
} else {
    $global:__NeoWarpOriginalReadLine = $null
}

function global:PSConsoleHostReadLine {
    if (__NeoWarpIsWarpMode) {
        $raw = __NeoWarpReadLineSilent
        if ($null -eq $raw) {
            return ''
        }
        $trimmedRaw = $raw.Trim()
        if ($trimmedRaw -eq 'NW_MODE:shell') {
            $env:NEOWARP_INPUT_MODE = 'shell'
            [Console]::Write("$([char]0x1b)[?25h")
            return ''
        }
        if ($trimmedRaw -eq 'NW_MODE:warp') {
            $env:NEOWARP_INPUT_MODE = 'warp'
            [Console]::Write("$([char]0x1b)[?25l")
            return ''
        }
        $cmd = $raw
        $branch = ''
        if ($raw.StartsWith('NW_V1:')) {
            $rest = $raw.Substring(6)
            $sepIdx = $rest.IndexOf(':')
            if ($sepIdx -ge 0) {
                $branch = __NeoWarpDecodeUtf8B64 -Value $rest.Substring(0, $sepIdx)
                $cmd = __NeoWarpDecodeUtf8B64 -Value $rest.Substring($sepIdx + 1)
            }
        }
        if (-not [string]::IsNullOrWhiteSpace($cmd)) {
            $esc = [char]0x1b
            $bel = [char]0x07
            $global:__NeoWarpCommandExecuted = $true
            __NeoWarpWriteBlockHeader -Command $cmd -Branch $branch
            [Console]::Write("$esc[?25h$esc]133;C$bel")
        }
        return $cmd
    }

    if ($null -ne $global:__NeoWarpOriginalReadLine) {
        $line = & $global:__NeoWarpOriginalReadLine
    } else {
        $line = [Console]::In.ReadLine()
    }
    if ($null -ne $line) {
        $trimmedLine = $line.Trim()
        if ($trimmedLine -eq 'NW_MODE:warp') {
            $env:NEOWARP_INPUT_MODE = 'warp'
            $esc = [char]0x1b
            [Console]::Write("$esc[1A$esc[2K`r$esc[?25l")
            return ''
        }
        if ($trimmedLine -eq 'NW_MODE:shell') {
            $env:NEOWARP_INPUT_MODE = 'shell'
            $esc = [char]0x1b
            [Console]::Write("$esc[1A$esc[2K`r$esc[?25h")
            return ''
        }
    }
    if (-not [string]::IsNullOrWhiteSpace($line)) {
        $esc = [char]0x1b
        $bel = [char]0x07
        $global:__NeoWarpCommandExecuted = $true
        [Console]::Write("$esc]133;C$bel")
    }
    return $line
}

if (__NeoWarpIsWarpMode) {
    [Console]::Write("$([char]0x1b)[?25l")
}
