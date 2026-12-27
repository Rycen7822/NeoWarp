if ($global:NeoWarpShellIntegrationLoaded -and -not $global:__NeoWarpReloading) {
    return
}
$__nwFirstLoad = -not [bool]$global:NeoWarpShellIntegrationLoaded
$global:NeoWarpShellIntegrationLoaded = $true
$global:__NeoWarpScriptVersion = '__NEOWARP_SCRIPT_VER__'
$__nwScriptPath = $PSCommandPath
if ([string]::IsNullOrWhiteSpace($__nwScriptPath)) {
    $__nwScriptPath = $MyInvocation.MyCommand.Path
}
if (-not [string]::IsNullOrWhiteSpace($__nwScriptPath)) {
    $global:__NeoWarpScriptPath = $__nwScriptPath
}
if ($__nwFirstLoad) {
    $global:__NeoWarpCommandExecuted = $false
    $global:__NeoWarpBlockCount = 0
}
$global:__NeoWarpEnvLastPayload = ''
$global:__NeoWarpEnvKeys = @(
    'CONDA_DEFAULT_ENV', 'CONDA_PREFIX', 'CONDA_SHLVL', 'CONDA_PROMPT_MODIFIER',
    'VIRTUAL_ENV', 'UV_PROJECT_ENVIRONMENT', 'UV_PYTHON',
    'NVM_BIN', 'NVM_DIR', 'NODE_ENV', 'NPM_CONFIG_PREFIX', 'NPM_CONFIG_CACHE',
    'PNPM_HOME', 'FNM_MULTISHELL_PATH', 'VOLTA_HOME',
    'PYENV_VERSION', 'GOROOT', 'GOPATH', 'RUSTUP_TOOLCHAIN'
)

$global:__NeoWarpHostName = $env:COMPUTERNAME
if ([string]::IsNullOrWhiteSpace($global:__NeoWarpHostName)) {
    $global:__NeoWarpHostName = [System.Environment]::MachineName
}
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

function global:__NeoWarpFastGitBranch {
    $loc = $ExecutionContext.SessionState.Path.CurrentLocation
    if ($null -eq $loc -or $loc.Provider.Name -ne 'FileSystem') {
        return ''
    }
    $dir = $loc.ProviderPath
    while (-not [string]::IsNullOrEmpty($dir)) {
        $dotGit = [System.IO.Path]::Combine($dir, '.git')
        $headPath = ''
        if ([System.IO.Directory]::Exists($dotGit)) {
            $cand = [System.IO.Path]::Combine($dotGit, 'HEAD')
            if ([System.IO.File]::Exists($cand)) {
                $headPath = $cand
            }
        } elseif ([System.IO.File]::Exists($dotGit)) {
            try {
                $first = [System.IO.File]::ReadLines($dotGit) | Select-Object -First 1
                if ($null -ne $first -and $first.StartsWith('gitdir:')) {
                    $gd = $first.Substring(7).Trim()
                    if (-not [System.IO.Path]::IsPathRooted($gd)) {
                        $gd = [System.IO.Path]::GetFullPath([System.IO.Path]::Combine($dir, $gd))
                    }
                    $cand = [System.IO.Path]::Combine($gd, 'HEAD')
                    if ([System.IO.File]::Exists($cand)) {
                        $headPath = $cand
                    }
                }
            } catch {}
        }
        if (-not [string]::IsNullOrEmpty($headPath)) {
            try {
                $ref = ([System.IO.File]::ReadAllText($headPath)).Trim()
                if ($ref.StartsWith('ref: refs/heads/')) {
                    return $ref.Substring(16)
                }
                if ($ref.Length -ge 7) {
                    return $ref.Substring(0, 7)
                }
            } catch {}
            return ''
        }
        $parent = [System.IO.Path]::GetDirectoryName($dir)
        if ($parent -eq $dir) {
            break
        }
        $dir = $parent
    }
    return ''
}

function global:__NeoWarpCompactPath {
    param([string]$Path)
    if ([string]::IsNullOrEmpty($Path)) {
        return ''
    }
    if (-not [string]::IsNullOrEmpty($HOME)) {
        if ($Path.Equals($HOME, [System.StringComparison]::OrdinalIgnoreCase)) {
            return '~'
        }
        $sep = [System.IO.Path]::DirectorySeparatorChar
        $pref = if ($HOME.EndsWith($sep)) { $HOME } else { $HOME + $sep }
        if ($Path.Length -gt $pref.Length -and $Path.StartsWith($pref, [System.StringComparison]::OrdinalIgnoreCase)) {
            return '~' + $sep + $Path.Substring($pref.Length)
        }
    }
    return $Path
}

function global:__NeoWarpEmitEnv {
    $sb = New-Object System.Text.StringBuilder
    [void]$sb.Append("NEOWARP_SHELL=pwsh`n")
    if (-not [string]::IsNullOrWhiteSpace($global:__NeoWarpScriptVersion)) {
        [void]$sb.Append('NEOWARP_SHELL_INTEGRATION_VER=').Append($global:__NeoWarpScriptVersion).Append("`n")
    }
    if (-not [string]::IsNullOrEmpty($HOME)) {
        [void]$sb.Append('HOME=').Append($HOME).Append("`n")
    }
    $gitBranch = __NeoWarpFastGitBranch
    if (-not [string]::IsNullOrEmpty($gitBranch)) {
        [void]$sb.Append('NEOWARP_GIT_BRANCH=').Append($gitBranch).Append("`n")
    }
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
    $payload = $sb.ToString()
    if ($payload -eq $global:__NeoWarpEnvLastPayload) {
        return ''
    }
    $global:__NeoWarpEnvLastPayload = $payload
    if ($payload.Length -gt 0) {
        $b64 = [System.Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($payload))
        return "$esc]1337;NeoWarpEnv=$b64$bel"
    }
    return "$esc]1337;NeoWarpEnv=$bel"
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
        $cwd = __NeoWarpCompactPath -Path $loc.ProviderPath
    }
    if ([string]::IsNullOrWhiteSpace($Branch)) {
        $Branch = __NeoWarpFastGitBranch
    }
    $parts = New-Object System.Collections.Generic.List[string]
    $condaEnv = [System.Environment]::GetEnvironmentVariable('CONDA_DEFAULT_ENV')
    if (-not [string]::IsNullOrWhiteSpace($condaEnv)) {
        $parts.Add($condaEnv.Trim())
    } else {
        $venv = [System.Environment]::GetEnvironmentVariable('VIRTUAL_ENV')
        if (-not [string]::IsNullOrWhiteSpace($venv)) {
            $parts.Add([System.IO.Path]::GetFileName($venv.TrimEnd('\', '/')))
        }
    }
    $nvmBin = [System.Environment]::GetEnvironmentVariable('NVM_BIN')
    if (-not [string]::IsNullOrWhiteSpace($nvmBin)) {
        foreach ($seg in ($nvmBin -split '[/\\]')) {
            if ($seg -match '^v[0-9]+\.') {
                $parts.Add($seg)
                break
            }
        }
    }
    if (-not [string]::IsNullOrWhiteSpace($cwd)) {
        $parts.Add($cwd)
    }
    if (-not [string]::IsNullOrWhiteSpace($Branch)) {
        $parts.Add("git:($Branch)")
    }
    $meta = ($parts -join ' ')
    $cmdText = $Command -replace "`r`n", "`n" -replace "`r", "`n" -replace "`n", "`r`n"
    if ($global:__NeoWarpBlockCount -gt 0) {
        $cols = 80
        try {
            if ([Console]::WindowWidth -ge 20) {
                $cols = [Console]::WindowWidth
            }
        } catch {}
        $rule = ([string][char]0x2500) * $cols
        [Console]::Write("`r`n$esc[38;5;238m$rule$esc[0m`r`n")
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

if ($__nwFirstLoad) {
    $global:__NeoWarpOriginalPrompt = $function:prompt
    if ($null -eq $global:__NeoWarpOriginalPrompt) {
        $global:__NeoWarpOriginalPrompt = { "PS $($ExecutionContext.SessionState.Path.CurrentLocation)> " }
    }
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

if ($__nwFirstLoad) {
    $global:__NeoWarpOriginalReadLine = $function:PSConsoleHostReadLine
}

function global:__NeoWarpReloadIntegration {
    $p = $global:__NeoWarpScriptPath
    if (-not [string]::IsNullOrWhiteSpace($p) -and (Test-Path -LiteralPath $p -PathType Leaf)) {
        $global:__NeoWarpReloading = $true
        try {
            . $p
        } finally {
            $global:__NeoWarpReloading = $false
        }
    }
}

function global:NW_RELOAD {
    __NeoWarpReloadIntegration
}

function global:__NeoWarpCompKind {
    param([string]$ResultType)
    switch ($ResultType) {
        'ProviderContainer' { return 'dir' }
        'ProviderItem' { return 'file' }
        'Command' { return 'cmd' }
        'ParameterName' { return 'flag' }
        'ParameterValue' { return 'arg' }
        'Variable' { return 'var' }
        'Property' { return 'sym' }
        'Method' { return 'sym' }
        'Namespace' { return 'sym' }
        'Type' { return 'sym' }
        default { return 'sh' }
    }
}

function global:__NeoWarpSanitizeField {
    param([string]$Value, [int]$MaxLen)
    if ([string]::IsNullOrEmpty($Value)) {
        return ''
    }
    $clean = ($Value -replace "`r`n|`r|`n|`t", ' ').Trim()
    if ($MaxLen -gt 0 -and $clean.Length -gt $MaxLen) {
        $clean = $clean.Substring(0, $MaxLen - 1) + '...'
    }
    return $clean
}

function global:__NeoWarpHandleNativeCompletion {
    param([string]$Raw)
    $nwLastExit = $global:LASTEXITCODE
    $rest = $Raw.Substring(8)
    $sepIdx = $rest.IndexOf(':')
    if ($sepIdx -le 0) {
        return
    }
    $reqId = $rest.Substring(0, $sepIdx).Trim()
    $line = __NeoWarpDecodeUtf8B64 -Value $rest.Substring($sepIdx + 1)

    $startBytes = -1
    $lenBytes = 0
    $rows = New-Object System.Collections.Generic.List[string]
    if (-not [string]::IsNullOrWhiteSpace($line)) {
        try {
            $comp = [System.Management.Automation.CommandCompletion]::CompleteInput($line, $line.Length, $null)
            if ($null -ne $comp) {
                if ($comp.ReplacementIndex -ge 0) {
                    $utf8 = [System.Text.Encoding]::UTF8
                    $sIdx = [Math]::Max(0, [Math]::Min($comp.ReplacementIndex, $line.Length))
                    $eIdx = [Math]::Max($sIdx, [Math]::Min($comp.ReplacementIndex + $comp.ReplacementLength, $line.Length))
                    $startBytes = $utf8.GetByteCount($line.Substring(0, $sIdx))
                    $lenBytes = $utf8.GetByteCount($line.Substring($sIdx, $eIdx - $sIdx))
                }
                $count = 0
                foreach ($m in $comp.CompletionMatches) {
                    if ($count -ge 100) {
                        break
                    }
                    $ins = __NeoWarpSanitizeField -Value $m.CompletionText -MaxLen 0
                    if ([string]::IsNullOrEmpty($ins)) {
                        continue
                    }
                    $lbl = __NeoWarpSanitizeField -Value $m.ListItemText -MaxLen 0
                    if ([string]::IsNullOrEmpty($lbl)) {
                        $lbl = $ins
                    }
                    $tip = __NeoWarpSanitizeField -Value $m.ToolTip -MaxLen 72
                    if ($tip -eq $ins -or $tip -eq $lbl) {
                        $tip = ''
                    }
                    $kind = __NeoWarpCompKind -ResultType $m.ResultType.ToString()
                    $rows.Add("C`t$ins`t$lbl`t$tip`t$kind")
                    $count++
                }
            }
        } catch {}
    }

    $sb = New-Object System.Text.StringBuilder
    [void]$sb.Append("ID=$reqId`tSTART=$startBytes`tLEN=$lenBytes`n")
    foreach ($r in $rows) {
        [void]$sb.Append($r).Append("`n")
    }
    $b64 = [System.Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($sb.ToString()))
    $esc = [char]0x1b
    $bel = [char]0x07
    [Console]::Write("$esc]1337;NeoWarpComp=$b64$bel")
    $global:LASTEXITCODE = $nwLastExit
}

function global:PSConsoleHostReadLine {
    if (__NeoWarpIsWarpMode) {
        while (__NeoWarpIsWarpMode) {
            $raw = __NeoWarpReadLineSilent
            if ($null -eq $raw) {
                return ''
            }
            if ($raw.StartsWith('NW_COMP:')) {
                __NeoWarpHandleNativeCompletion -Raw $raw
                continue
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
                continue
            }
            if ($trimmedRaw -eq 'NW_RELOAD') {
                __NeoWarpReloadIntegration
                $envOut = __NeoWarpEmitEnv
                if (-not [string]::IsNullOrEmpty($envOut)) {
                    [Console]::Write($envOut)
                }
                continue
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
        return ''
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
        if ($trimmedLine -eq 'NW_RELOAD') {
            __NeoWarpReloadIntegration
            $esc = [char]0x1b
            [Console]::Write("$esc[1A$esc[2K`r")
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
