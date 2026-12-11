<#
.SYNOPSIS
Verifies a Windows NeoWarp binary (and optional runtime process/module list)
contains zero WebView2 imports, strings, loaded modules, or child processes.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true, Position = 0)]
    [string]$BinaryPath,

    [int]$ProcessId = 0,

    [string]$ModulesFile = ''
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$forbiddenBinaryPatterns = @(
    'WebView2Loader',
    'EmbeddedBrowserWebView',
    'msedgewebview2',
    'CreateCoreWebView2EnvironmentWithOptions',
    'WEBVIEW2_USER_DATA_FOLDER',
    'internal/webview2'
)

$forbiddenRuntimePatterns = @(
    'WebView2Loader',
    'EmbeddedBrowserWebView',
    'msedgewebview2'
)

function Read-AsciiZ {
    param(
        [byte[]]$Bytes,
        [int]$Offset
    )
    if ($Offset -lt 0 -or $Offset -ge $Bytes.Length) {
        return ''
    }
    $end = $Offset
    $max = [Math]::Min($Bytes.Length, $Offset + 512)
    while ($end -lt $max -and $Bytes[$end] -ne 0) {
        $end++
    }
    if ($end -le $Offset) {
        return ''
    }
    return [System.Text.Encoding]::ASCII.GetString($Bytes, $Offset, $end - $Offset)
}

function Convert-RvaToOffset {
    param(
        [uint32]$Rva,
        [object[]]$Sections
    )
    foreach ($sec in $Sections) {
        $span = [Math]::Max([uint32]$sec.VirtualSize, [uint32]$sec.RawSize)
        if ($Rva -ge $sec.VirtualAddress -and $Rva -lt ($sec.VirtualAddress + $span)) {
            $delta = $Rva - $sec.VirtualAddress
            if ($delta -lt $sec.RawSize) {
                return [int]($sec.RawPointer + $delta)
            }
        }
    }
    return -1
}

function Get-PeImportedDlls {
    param(
        [byte[]]$Bytes
    )
    if ($Bytes.Length -lt 0x40) {
        return @{ Valid = $false; Dlls = @(); Reason = 'file smaller than DOS header' }
    }
    if ($Bytes[0] -ne 0x4D -or $Bytes[1] -ne 0x5A) {
        return @{ Valid = $false; Dlls = @(); Reason = 'missing MZ header' }
    }
    $peOffset = [BitConverter]::ToInt32($Bytes, 0x3C)
    if ($peOffset -lt 0 -or ($peOffset + 24) -gt $Bytes.Length) {
        return @{ Valid = $false; Dlls = @(); Reason = 'invalid PE header offset' }
    }
    if ([BitConverter]::ToUInt32($Bytes, $peOffset) -ne 0x00004550) {
        return @{ Valid = $false; Dlls = @(); Reason = 'missing PE signature' }
    }

    $coffOffset = $peOffset + 4
    $numSections = [BitConverter]::ToUInt16($Bytes, $coffOffset + 2)
    $optSize = [BitConverter]::ToUInt16($Bytes, $coffOffset + 16)
    $optOffset = $coffOffset + 20
    if (($optOffset + $optSize) -gt $Bytes.Length -or $optSize -lt 96) {
        return @{ Valid = $false; Dlls = @(); Reason = 'truncated optional header' }
    }

    $magic = [BitConverter]::ToUInt16($Bytes, $optOffset)
    if ($magic -eq 0x10B) {
        $ddBase = $optOffset + 96
        $numRvaOffset = $optOffset + 92
    } elseif ($magic -eq 0x20B) {
        $ddBase = $optOffset + 112
        $numRvaOffset = $optOffset + 108
    } else {
        return @{ Valid = $false; Dlls = @(); Reason = ('unknown PE magic 0x{0:X}' -f $magic) }
    }

    $numDataDirs = [BitConverter]::ToUInt32($Bytes, $numRvaOffset)
    $secTable = $optOffset + $optSize
    $sections = New-Object System.Collections.Generic.List[object]
    for ($i = 0; $i -lt $numSections; $i++) {
        $off = $secTable + ($i * 40)
        if (($off + 40) -gt $Bytes.Length) {
            break
        }
        $sections.Add([pscustomobject]@{
            VirtualSize    = [BitConverter]::ToUInt32($Bytes, $off + 8)
            VirtualAddress = [BitConverter]::ToUInt32($Bytes, $off + 12)
            RawSize        = [BitConverter]::ToUInt32($Bytes, $off + 16)
            RawPointer     = [BitConverter]::ToUInt32($Bytes, $off + 20)
        })
    }

    $dllSet = New-Object System.Collections.Generic.HashSet[string](
        [System.StringComparer]::OrdinalIgnoreCase
    )
    $secArr = $sections.ToArray()

    # DataDirectory[1]: standard import table (20-byte IMAGE_IMPORT_DESCRIPTOR).
    if ($numDataDirs -gt 1 -and ($ddBase + 16) -le $Bytes.Length) {
        $impRva = [BitConverter]::ToUInt32($Bytes, $ddBase + 8)
        $impSize = [BitConverter]::ToUInt32($Bytes, $ddBase + 12)
        if ($impRva -ne 0 -and $impSize -gt 0) {
            $impOff = Convert-RvaToOffset -Rva $impRva -Sections $secArr
            if ($impOff -ge 0) {
                for ($pos = $impOff; ($pos + 20) -le $Bytes.Length; $pos += 20) {
                    $origFirst = [BitConverter]::ToUInt32($Bytes, $pos)
                    $nameRva = [BitConverter]::ToUInt32($Bytes, $pos + 12)
                    $firstThunk = [BitConverter]::ToUInt32($Bytes, $pos + 16)
                    if ($origFirst -eq 0 -and $nameRva -eq 0 -and $firstThunk -eq 0) {
                        break
                    }
                    $nameOff = Convert-RvaToOffset -Rva $nameRva -Sections $secArr
                    $dll = Read-AsciiZ -Bytes $Bytes -Offset $nameOff
                    if ($dll) {
                        [void]$dllSet.Add($dll)
                    }
                }
            }
        }
    }

    # DataDirectory[13]: delay-load import table (32-byte IMAGE_DELAYLOAD_DESCRIPTOR).
    if ($numDataDirs -gt 13 -and ($ddBase + 112) -le $Bytes.Length) {
        $delayRva = [BitConverter]::ToUInt32($Bytes, $ddBase + 104)
        $delaySize = [BitConverter]::ToUInt32($Bytes, $ddBase + 108)
        if ($delayRva -ne 0 -and $delaySize -gt 0) {
            $delayOff = Convert-RvaToOffset -Rva $delayRva -Sections $secArr
            if ($delayOff -ge 0) {
                for ($pos = $delayOff; ($pos + 32) -le $Bytes.Length; $pos += 32) {
                    $nameRva = [BitConverter]::ToUInt32($Bytes, $pos + 4)
                    if ($nameRva -eq 0) {
                        break
                    }
                    $nameOff = Convert-RvaToOffset -Rva $nameRva -Sections $secArr
                    $dll = Read-AsciiZ -Bytes $Bytes -Offset $nameOff
                    if ($dll) {
                        [void]$dllSet.Add($dll)
                    }
                }
            }
        }
    }

    $sortedDlls = @(@($dllSet) | Sort-Object)
    return @{ Valid = $true; Dlls = $sortedDlls; Reason = '' }
}

if (-not (Test-Path -LiteralPath $BinaryPath -PathType Leaf)) {
    [Console]::Error.WriteLine("check_no_webview: FAIL: binary not found: $BinaryPath")
    exit 1
}

$resolvedBinary = (Resolve-Path -LiteralPath $BinaryPath).ProviderPath
$rawBytes = [System.IO.File]::ReadAllBytes($resolvedBinary)
if ($rawBytes.Length -eq 0) {
    [Console]::Error.WriteLine("check_no_webview: FAIL: binary is empty: $resolvedBinary")
    exit 1
}

$violations = New-Object System.Collections.Generic.List[string]

# 1. Static binary string scan (both ASCII/UTF-8 and UTF-16LE).
$asciiText = [System.Text.Encoding]::ASCII.GetString($rawBytes)
$utf16Text = [System.Text.Encoding]::Unicode.GetString($rawBytes)
foreach ($pattern in $forbiddenBinaryPatterns) {
    if ($asciiText.IndexOf($pattern, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
        $violations.Add("binary ASCII string match: $pattern")
    }
    if ($utf16Text.IndexOf($pattern, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
        $violations.Add("binary UTF-16LE string match: $pattern")
    }
}

# 2. PE import directory check (standard + delay-load).
$peInfo = Get-PeImportedDlls -Bytes $rawBytes
if (-not $peInfo.Valid) {
    $violations.Add("invalid Windows PE binary ($($peInfo.Reason)): $resolvedBinary")
} else {
    foreach ($dll in @($peInfo.Dlls)) {
        foreach ($pattern in $forbiddenRuntimePatterns) {
            if ($dll.IndexOf($pattern, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
                $violations.Add("PE import table references forbidden DLL: $dll")
            }
        }
    }
}

$runtimeChecked = 'skipped'

# 3. Optional live process module & descendant process tree check.
if ($ProcessId -gt 0) {
    $runtimeChecked = "pid:$ProcessId"
    $proc = Get-Process -Id $ProcessId -ErrorAction Stop
    foreach ($mod in $proc.Modules) {
        $modDesc = "$($mod.ModuleName) ($($mod.FileName))"
        foreach ($pattern in $forbiddenRuntimePatterns) {
            if ($modDesc.IndexOf($pattern, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
                $violations.Add("runtime loaded module matches ${pattern}: $modDesc")
            }
        }
    }

    $allProcs = Get-CimInstance -ClassName Win32_Process
    $queue = New-Object System.Collections.Generic.Queue[int]
    $seen = New-Object System.Collections.Generic.HashSet[int]
    $queue.Enqueue($ProcessId)
    [void]$seen.Add($ProcessId)
    while ($queue.Count -gt 0) {
        $parentId = $queue.Dequeue()
        foreach ($child in @($allProcs | Where-Object { $_.ParentProcessId -eq $parentId })) {
            $cid = [int]$child.ProcessId
            if ($seen.Add($cid)) {
                $queue.Enqueue($cid)
                $desc = "$($child.Name) $($child.CommandLine)"
                foreach ($pattern in $forbiddenRuntimePatterns) {
                    if ($desc.IndexOf($pattern, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
                        $violations.Add("child process PID $cid matches ${pattern}: $($child.Name)")
                    }
                }
            }
        }
    }
}

# 4. Optional offline runtime module list file check.
if (-not [string]::IsNullOrWhiteSpace($ModulesFile)) {
    if (-not (Test-Path -LiteralPath $ModulesFile -PathType Leaf)) {
        [Console]::Error.WriteLine("check_no_webview: FAIL: modules file not found: $ModulesFile")
        exit 1
    }
    $runtimeChecked = if ($runtimeChecked -eq 'skipped') { 'file' } else { "$runtimeChecked+file" }
    $lineNum = 0
    foreach ($line in (Get-Content -LiteralPath $ModulesFile)) {
        $lineNum++
        foreach ($pattern in $forbiddenRuntimePatterns) {
            if ($line.IndexOf($pattern, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
                $violations.Add("modules file line $lineNum matches ${pattern}: $($line.Trim())")
            }
        }
    }
}

if ($violations.Count -gt 0) {
    [Console]::Error.WriteLine(
        "check_no_webview: FAIL ($($violations.Count) violation(s)) for $resolvedBinary"
    )
    foreach ($v in $violations) {
        [Console]::Error.WriteLine("  - $v")
    }
    exit 1
}

$importCount = if ($peInfo.Valid) { @($peInfo.Dlls).Count } else { 0 }
Write-Output (
    "check_no_webview: PASS (binary=$(Split-Path -Leaf $resolvedBinary), " +
    "pe_imports=$importCount, string_hits=0, runtime=$runtimeChecked)"
)
exit 0
