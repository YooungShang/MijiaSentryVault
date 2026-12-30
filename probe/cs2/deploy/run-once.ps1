<#
run-once.ps1 - Windows one-shot orchestrator for the CS2 evidence pipeline.
Probe / operations helper, PowerShell 5.1+ compatible, ASCII-only on purpose.

Pipeline (defaults, all relative to -Root):
  1) probe\bin\events-export.exe  -config probe\g1\camwatch-g1.yaml
       -out probe\cs2\events.json -hours 72 -limit 50
  2) probe\bin\evidence-agent.exe -events probe\cs2\events.json
       -out probe\cs2\evidence-run -sdprobe probe\bin\sdprobe.exe
       -validate probe\bin\clip-validate.exe -max-retries 3 -channel 0
       -call-timeout 180s
  3) Validate run-report.json strictly and update state\last-*.json.

Design notes (see README.md for the full rationale):
  * The script NEVER reads, prints or stores session.json / cookies / tokens. The
    session file path is resolved from the camwatch config (xiaomi.session_file)
    only to check that the file exists; its content is never opened here.
  * When events.json has 0 events the agent is NOT invoked (no P2P dial). This is
    the ONLY remaining short-circuit.
  * When events.json has events, evidence-agent is ALWAYS invoked, even if every
    event_id is already recorded in state\captured-events.json. That state is now
    report-only (metrics / logs): it is never used to declare success or to skip
    the agent, because clips/manifests can be deleted or changed after the fact.
    The agent re-verifies existing evidence (hash + validator) on every run.
  * Default -OutDir is STABLE and points at the FORMAL evidence directory
    probe\cs2\evidence-run (the same directory used when evidence-agent is run
    directly), so that the agent's own manifest + sha256 idempotency
    re-verifies clips that already exist. LogDir/StateDir stay under
    probe\cs2\deploy (logs\ and state\). A copy of every run-report / events
    snapshot is archived under logs\snapshots.
  * Refused -OutDir values (checked before any directory/log/state is created,
    exit 2, nothing executed): the retired probe\cs2\deploy\evidence-run path
    and anything inside probe\cs2\incidents (archive only, never live
    evidence). The 2026-12-29 accidental selftest run was archived under
    probe\cs2\incidents\20261229-selftest-accidental-run.
  * state\last-success.json is written ONLY when evidence-agent exited 0 AND the
    run-report is structurally consistent AND failed == 0 AND
    success + skipped == events_total AND results.Count == events_total AND
    events_total > 0. Anything else writes state\last-failure.json (with a
    reason code) and leaves last-success.json untouched.
  * events_total == 0 is NOT a success: it is recorded in
    state\last-no-events.json (separate status no_events / empty).
  * On Windows, directories/files created or touched by this run are hardened
    with icacls to Administrators + SYSTEM + the current run account
    (/inheritance:r, /grant:r). Failures are logged as ACL_WARN and counted in
    last-run.json (acl_failures); they never turn an evidence result into a
    failure. Use -SkipAclHardening to opt out. Pre-existing directories outside
    probe\cs2\deploy (including the default formal probe\cs2\evidence-run) are
    not re-ACLed themselves; only pipeline-owned subdirectories and files
    created/modified by this run are.
  * status of the last run is written to state\last-run.json (non-sensitive)
    for the metrics/alert skeleton (emit-metrics.ps1 / metrics-alert.md).

Wrapper exit codes:
  0  success (strictly verified capture), or a normal no-event no-op
     (status empty / no_events; no last-success written)
  1  evidence failed: agent exit 1, or agent exit 0 but report failed > 0
     (includes failed_no_clip)
  2  preflight/config error, lock held, or evidence-agent exit 2 (fatal)
  3  events-export failed, or events.json missing/unparseable
  4  agent exit 0/1 but run-report.json missing/invalid/inconsistent, or
     wrapper error (status report_error / report_inconsistent / wrapper_error)

Status values (last-run.json status):
  running, success, empty, no_events, failed, report_inconsistent,
  agent_fatal, export_failed, preflight_failed, preflight_ok, report_error,
  wrapper_error.  (no_new_events is retired: captured state no longer skips.)

Usage:
  powershell -NoProfile -ExecutionPolicy Bypass -File probe\cs2\deploy\run-once.ps1
  powershell -NoProfile -ExecutionPolicy Bypass -File probe\cs2\deploy\run-once.ps1 -Hours 24 -PreflightOnly
#>
[CmdletBinding()]
param(
    [string]$Root = '',
    [int]$Hours = 72,
    [int]$EventsLimit = 50,
    [int]$Channel = 0,
    [int]$MaxRetries = 3,
    [string]$CallTimeout = '180s',
    [string]$Config = '',
    [string]$EventsJson = '',
    [string]$OutDir = '',
    [string]$BinDir = '',
    [string]$Sdprobe = '',
    [string]$ClipValidate = '',
    [string]$LogDir = '',
    [string]$StateDir = '',
    [switch]$UniqueOutDir,
    [switch]$IgnoreCapturedState,
    [switch]$RunAgentOnEmptyEvents,
    [switch]$PreflightOnly,
    [switch]$SkipAclHardening
)

$ErrorActionPreference = 'Stop'
# NOTE: do not reset $Root / $OutDir / $LogDir / $StateDir here. At script scope
# $script:X and the -X parameter are the SAME variable; assigning '' would
# silently discard the parameter value (this exact bug once discarded -Root
# and caused an accidental real run; the same pattern also discarded explicit
# -OutDir / -LogDir / -StateDir overrides). They stay bound to the parameters
# until the resolved values are stored at "Resolve parameters" below.
$script:LogFile = ''
$script:LockStream = $null
$script:LastRunPath = ''
$script:RunId = ''
$script:StartedAt = Get-Date
$script:IsWindows = $false
$script:SkipAcl = [bool]$SkipAclHardening
$script:AclTool = $false
$script:CreatedDirs = New-Object System.Collections.ArrayList
$script:AclFailures = New-Object System.Collections.ArrayList
$script:AclWarnings = New-Object System.Collections.ArrayList
$script:AclAppliedDirs = 0
$script:AclAppliedFiles = 0
$script:DeployDir = ''
$script:StateOwned = $false
$script:LastRun = $null

function Resolve-UnderRoot {
    param([string]$Path, [string]$RootPath)
    if ([string]::IsNullOrWhiteSpace($Path)) { return '' }
    if (-not [System.IO.Path]::IsPathRooted($Path)) { $Path = Join-Path $RootPath $Path }
    $full = [System.IO.Path]::GetFullPath($Path)
    if ($full.Length -gt 3) { $full = $full.TrimEnd('\', '/') }
    return $full
}

function Write-Log {
    param([string]$Level, [string]$Message)
    $line = '{0} [{1}] {2}' -f (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz'), $Level, $Message
    if ($script:LogFile) { Add-Content -LiteralPath $script:LogFile -Value $line -Encoding UTF8 }
    Write-Host $line
}

# Atomic JSON state write. Returns $true on success.
function Write-JsonState {
    param([string]$Path, [hashtable]$Data)
    try {
        $tmp = $Path + '.tmp'
        ($Data | ConvertTo-Json -Depth 8) | Set-Content -LiteralPath $tmp -Encoding UTF8
        Move-Item -LiteralPath $tmp -Destination $Path -Force
        return $true
    } catch {
        Write-Log 'WARN' ('could not write ' + (Split-Path -Leaf $Path) + ': ' + $_.Exception.Message)
        return $false
    }
}

# Writes state\last-run.json atomically. Only non-sensitive run metadata.
function Write-LastRun {
    param([hashtable]$Data)
    if (-not $script:LastRunPath) { return }
    try {
        $Data['timestamp'] = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
        $Data['run_id'] = $script:RunId
        $Data['log_file'] = $script:LogFile
        $tmp = $script:LastRunPath + '.tmp'
        ($Data | ConvertTo-Json -Depth 6) | Set-Content -LiteralPath $tmp -Encoding UTF8
        Move-Item -LiteralPath $tmp -Destination $script:LastRunPath -Force
    }
    catch {
        Write-Log 'WARN' ('could not write last-run.json: ' + $_.Exception.Message)
    }
}

# Strict success record. Only called after the report passed every check.
function Write-LastSuccess {
    param([int]$EventsTotal, [int]$Success, [int]$Skipped, [int]$ResultsCount, [string]$ReportRunId = '')
    if (-not $script:StateDir) { return }
    $d = @{
        schema        = 2
        verification  = 'strict'
        timestamp     = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
        run_id        = $script:RunId
        events_total  = $EventsTotal
        success       = $Success
        skipped       = $Skipped
        failed        = 0
        results_count = $ResultsCount
        agent_exit    = 0
        report_run_id = $ReportRunId
    }
    $p = Join-Path $script:StateDir 'last-success.json'
    if (Write-JsonState -Path $p -Data $d) {
        Write-Log 'INFO' ('LAST_SUCCESS_RECORDED run_id={0} events_total={1} success={2} skipped={3}' -f $script:RunId, $EventsTotal, $Success, $Skipped)
    } else {
        Write-Log 'WARN' 'LAST_SUCCESS_NOT_RECORDED: could not write last-success.json (evidence still verified; state write failed)'
    }
}

# Records a failure reason without touching last-success.json (last genuine success stays).
function Write-LastFailure {
    param([string]$Status, [int]$ExitCode, [string]$Reason, [int]$AgentExit = -1, [int]$EventsTotal = -1, [int]$Failed = -1)
    if (-not $script:StateDir) { return }
    $d = @{
        schema      = 1
        timestamp   = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
        run_id      = $script:RunId
        status      = $Status
        exit_code   = $ExitCode
        reason      = $Reason
        agent_exit  = $(if ($AgentExit -ge 0) { $AgentExit } else { $null })
        events_total = $(if ($EventsTotal -ge 0) { $EventsTotal } else { $null })
        failed      = $(if ($Failed -ge 0) { $Failed } else { $null })
        log_file    = $script:LogFile
    }
    $p = Join-Path $script:StateDir 'last-failure.json'
    if (Write-JsonState -Path $p -Data $d) {
        Write-Log 'WARN' ('LAST_FAILURE_RECORDED status={0} exit={1} reason={2}' -f $Status, $ExitCode, $Reason)
    }
}

# Zero-event observation. NOT a success. last-success.json is not touched.
function Write-LastNoEvents {
    param([string]$Reason, [string]$ReportRunId = '')
    if (-not $script:StateDir) { return }
    $d = @{
        schema        = 1
        timestamp     = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
        run_id        = $script:RunId
        reason        = $Reason
        events_total  = 0
        exit_code     = 0
        report_run_id = $ReportRunId
    }
    $p = Join-Path $script:StateDir 'last-no-events.json'
    if (Write-JsonState -Path $p -Data $d) {
        Write-Log 'INFO' ('LAST_NO_EVENTS_RECORDED reason={0}' -f $Reason)
    }
}

function Copy-Snapshot {
    param([string]$Source, [string]$NamePrefix)
    if (-not (Test-Path -LiteralPath $Source -PathType Leaf)) { return $null }
    $dir = Join-Path $script:LogDir 'snapshots'
    if (-not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Path $dir -Force | Out-Null }
    $dst = Join-Path $dir ($NamePrefix + '-' + $script:RunId + '.json')
    Copy-Item -LiteralPath $Source -Destination $dst -Force
    return $dst
}

function Show-ChildLog {
    param([string]$Label, [string]$Path, [int]$MaxLines = 25)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return }
    $lines = @(Get-Content -LiteralPath $Path -Encoding UTF8 -Tail $MaxLines -ErrorAction SilentlyContinue)
    foreach ($l in $lines) {
        $t = [string]$l
        if ($t.Length -gt 500) { $t = $t.Substring(0, 500) + '...(truncated)' }
        Write-Log 'CHILD' ('{0}: {1}' -f $Label, $t)
    }
}

# Runs a native exe with stdout/stderr redirected to files and returns its exit code.
# Arguments are quoted for the Windows command line when they contain spaces/quotes.
function Invoke-Native {
    param([string]$Exe, [string[]]$Arguments, [string]$OutFile, [string]$ErrFile)
    $quoted = @()
    foreach ($a in $Arguments) {
        $s = [string]$a
        if ($s -match '[\s"]') { $quoted += ('"' + ($s -replace '"', '\"') + '"') } else { $quoted += $s }
    }
    $argLine = $quoted -join ' '
    $p = Start-Process -FilePath $Exe -ArgumentList $argLine -WorkingDirectory $script:Root `
        -NoNewWindow -Wait -PassThru -RedirectStandardOutput $OutFile -RedirectStandardError $ErrFile
    return [int]$p.ExitCode
}

function Add-Missing {
    param([System.Collections.ArrayList]$List, [string]$Label, [string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        [void]$List.Add(('{0}: {1}' -f $Label, $Path))
    }
}

# ---------------------------------------------------------------------------
# YAML mini-parser: read only xiaomi.session_file from the camwatch config.
# No third-party YAML module. Handles block style (real config shape) and a
# simple flow-style xiaomi: {...} mapping. Anything else => ok=false, and the
# caller degrades to "config file exists" with a warning (never fatal).
# ---------------------------------------------------------------------------
function ConvertFrom-YamlScalar {
    param([string]$Text)
    if ($null -eq $Text) { return '' }
    $v = ([string]$Text).Trim()
    if ($v.Length -eq 0) { return '' }
    $c = $v[0]
    if ($c -eq '"') {
        $m = [regex]::Match($v, '^"((?:[^"\\]|\\.)*)"')
        if (-not $m.Success) { return '' }
        $s = $m.Groups[1].Value
        $s = $s.Replace('\"', '"').Replace('\\', '\')
        return $s
    }
    if ($c -eq "'") {
        $m = [regex]::Match($v, "^'((?:[^']|'')*)'")
        if (-not $m.Success) { return '' }
        return ($m.Groups[1].Value.Replace("''", "'"))
    }
    $v = [regex]::Replace($v, '\s+#.*$', '')
    return $v.Trim()
}

function Get-SessionFileFromConfig {
    param([string]$ConfigPath)
    $r = @{ ok = $false; value = ''; reason = '' }
    if (-not (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) { $r.reason = 'config file not found'; return $r }
    try { $lines = @(Get-Content -LiteralPath $ConfigPath -Encoding UTF8 -ErrorAction Stop) }
    catch { $r.reason = ('cannot read config: ' + $_.Exception.Message); return $r }
    $inXiaomi = $false
    $xi = 0
    foreach ($raw in $lines) {
        $line = [string]$raw
        if ($xi -eq 0) { $line = $line.TrimStart([char]0xFEFF) }
        $xi++
        if ($line -match '^\s*$') { continue }
        $line = $line -replace '\s+$', ''
        if ($line -match '^\s*#') { continue }
        $indent = ($line -replace '^(\s*).*$', '$1').Length
        $trim = $line.Trim()
        if ($indent -eq 0) {
            $m = [regex]::Match($trim, '^([A-Za-z_][A-Za-z0-9_-]*)\s*:\s*(.*)$')
            if (-not $m.Success) { continue }
            $key = $m.Groups[1].Value
            $rest = $m.Groups[2].Value
            if ($key -eq 'xiaomi') {
                $restTrim = ([regex]::Replace($rest, '(^|\s)#.*$', '')).Trim()
                if ($restTrim -eq '') { $inXiaomi = $true; continue }
                if ($restTrim.StartsWith('{')) {
                    $m2 = [regex]::Match($restTrim, 'session_file\s*:\s*("(?:[^"\\]|\\.)*"|''(?:[^'']|'''')*''|[^,}\s]+)')
                    if ($m2.Success) {
                        $val = ConvertFrom-YamlScalar $m2.Groups[1].Value
                        if ($val -ne '') { $r.ok = $true; $r.value = $val; return $r }
                    }
                    $r.reason = 'flow-style xiaomi mapping has no usable session_file';
                    return $r
                }
                $inXiaomi = $false
                continue
            }
            $inXiaomi = $false
            continue
        }
        if ($inXiaomi) {
            $m3 = [regex]::Match($trim, '^session_file\s*:\s*(.*)$')
            if ($m3.Success) {
                $val = ConvertFrom-YamlScalar $m3.Groups[1].Value
                if ($val -ne '') { $r.ok = $true; $r.value = $val; return $r }
                $r.reason = 'session_file is empty or not a plain scalar'
                return $r
            }
        }
    }
    if (-not $r.reason) { $r.reason = 'session_file key under xiaomi not found' }
    return $r
}

# ---------------------------------------------------------------------------
# Windows ACL hardening (icacls). Idempotent; never fatal.
# ---------------------------------------------------------------------------
function Test-IsWindowsPlatform {
    try { return ([System.Environment]::OSVersion.Platform -eq [System.PlatformID]::Win32NT) } catch { return $false }
}

function Get-AllowedSids {
    $list = New-Object System.Collections.ArrayList
    [void]$list.Add('S-1-5-32-544')   # BUILTIN\Administrators
    [void]$list.Add('S-1-5-18')       # NT AUTHORITY\SYSTEM
    try {
        $sid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value
        if ($sid -and -not $list.Contains($sid)) { [void]$list.Add($sid) }
    } catch { }
    return $list
}

function Invoke-IcaclsHardening {
    param([string]$Path, [bool]$IsDirectory)
    if (-not $script:IsWindows -or $script:SkipAcl) { return $true }
    $item = Get-Item -LiteralPath $Path -Force -ErrorAction SilentlyContinue
    if ($null -eq $item) { return $true }
    if (($item.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) {
        Write-Log 'WARN' ('ACL_SKIP reparse point not followed: ' + $Path)
        return $true
    }
    $sids = Get-AllowedSids
    if ($sids.Count -lt 2) {
        [void]$script:AclFailures.Add($Path)
        Write-Log 'WARN' ('ACL_HARDEN_FAILED path=' + $Path + ' detail=cannot determine current user SID')
        return $false
    }
    $icArgs = @($Path, '/inheritance:r', '/grant:r')
    foreach ($sid in $sids) {
        if ($IsDirectory) { $icArgs += ('*' + $sid + ':(OI)(CI)F') } else { $icArgs += ('*' + $sid + ':F') }
    }
    $icArgs += '/Q'
    $out = @()
    $code = -1
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $out = @(& icacls.exe @icArgs 2>&1)
        $code = $LASTEXITCODE
    } catch {
        $out = @($_.Exception.Message)
        $code = -1
    } finally {
        $ErrorActionPreference = $prevEap
    }
    if ($code -ne 0) {
        $msg = (($out | ForEach-Object { [string]$_ }) -join ' ').Trim()
        if ($msg.Length -gt 240) { $msg = $msg.Substring(0, 240) + '...' }
        [void]$script:AclFailures.Add($Path)
        Write-Log 'WARN' ('ACL_HARDEN_FAILED path=' + $Path + ' icacls_exit=' + $code + ' detail=' + $msg)
        return $false
    }
    # Verification: DACL protected and only the allowed principals remain.
    try {
        $acl = Get-Acl -LiteralPath $Path -ErrorAction Stop
        if (-not $acl.AreAccessRulesProtected) {
            [void]$script:AclWarnings.Add($Path)
            Write-Log 'WARN' ('ACL_NOT_PROTECTED path=' + $Path)
        }
        foreach ($rule in $acl.Access) {
            $id = ''
            try { $id = $rule.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value } catch { $id = [string]$rule.IdentityReference }
            if (-not $sids.Contains($id)) {
                [void]$script:AclWarnings.Add($Path)
                Write-Log 'WARN' ('ACL_RESIDUAL_ACE path=' + $Path + ' principal=' + $id + ' detail=explicit residual ACE not removed by icacls; review manually')
            }
        }
    } catch {
        Write-Log 'WARN' ('ACL_VERIFY_FAILED path=' + $Path + ': ' + $_.Exception.Message)
    }
    return $true
}

function Ensure-OutputDir {
    param([string]$Path)
    if (Test-Path -LiteralPath $Path -PathType Container) { return }
    $missing = New-Object System.Collections.ArrayList
    $p = $Path
    while ($p -and -not (Test-Path -LiteralPath $p)) {
        [void]$missing.Add($p)
        $parent = Split-Path -Parent $p
        if ([string]::IsNullOrEmpty($parent) -or $parent -eq $p) { break }
        $p = $parent
    }
    New-Item -ItemType Directory -Path $Path -Force | Out-Null
    for ($i = $missing.Count - 1; $i -ge 0; $i--) {
        try { [void]$script:CreatedDirs.Add([System.IO.Path]::GetFullPath([string]$missing[$i])) } catch { }
    }
}

# Runs at the end of every invocation (finally). Hardens:
#   * directories created by this run (including missing parents),
#   * pipeline-owned dirs: LogDir / StateDir / OutDir when created by this run
#     or located under <root>\probe\cs2\deploy, plus the agent's own subdirs
#     clips/manifests/quarantine/index/staging/reports/runs inside OutDir,
#   * files/dirs under LogDir, StateDir and OutDir modified since run start
#     (minus a 2s margin), and the well-known state files if written this run.
# Pre-existing directories outside probe\cs2\deploy are NOT re-ACLed themselves.
# With the default -OutDir (formal probe\cs2\evidence-run, outside deploy) the
# out dir itself is left as-is; its pipeline subdirs (if present) and every
# file under it modified since run start ARE hardened / re-hardened.
function Invoke-AclPass {
    if (-not $script:IsWindows) { Write-Log 'INFO' 'ACL hardening skipped: not Windows'; return }
    if ($script:SkipAcl) { Write-Log 'INFO' 'ACL hardening skipped: -SkipAclHardening'; return }
    if (-not $script:AclTool) {
        [void]$script:AclFailures.Add('icacls.exe')
        Write-Log 'ERROR' 'ACL_HARDEN_UNAVAILABLE: icacls.exe not found in PATH; evidence/state files keep inherited ACLs'
        return
    }
    $since = $script:StartedAt.AddSeconds(-2)
    $dirSet = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $fileSet = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($d in $script:CreatedDirs) {
        if ([string]::IsNullOrWhiteSpace($d)) { continue }
        if (Test-Path -LiteralPath $d -PathType Container) {
            try { [void]$dirSet.Add([System.IO.Path]::GetFullPath([string]$d)) } catch { }
        }
    }
    $deploy = $script:DeployDir
    foreach ($d in @($script:LogDir, $script:StateDir, $script:OutDir)) {
        if ([string]::IsNullOrWhiteSpace($d)) { continue }
        if (-not (Test-Path -LiteralPath $d -PathType Container)) { continue }
        $full = [System.IO.Path]::GetFullPath($d)
        $owned = $false
        if ($deploy -and ($full.Equals($deploy, [System.StringComparison]::OrdinalIgnoreCase) -or $full.StartsWith($deploy + '\', [System.StringComparison]::OrdinalIgnoreCase))) { $owned = $true }
        if ($dirSet.Contains($full)) { $owned = $true }
        if ($owned) { [void]$dirSet.Add($full) }
        else { Write-Log 'INFO' ('ACL_SKIP dir itself not modified (pre-existing user-specified dir outside deploy; only pipeline files inside are restricted): ' + $full) }
    }
    if ($script:OutDir -and (Test-Path -LiteralPath $script:OutDir -PathType Container)) {
        foreach ($n in @('clips', 'manifests', 'quarantine', 'index', 'staging', '.staging', 'reports', 'runs')) {
            $p = Join-Path $script:OutDir $n
            if (Test-Path -LiteralPath $p -PathType Container) {
                try { [void]$dirSet.Add([System.IO.Path]::GetFullPath($p)) } catch { }
            }
        }
    }
    foreach ($root in @($script:LogDir, $script:StateDir, $script:OutDir)) {
        if ([string]::IsNullOrWhiteSpace($root)) { continue }
        if (-not (Test-Path -LiteralPath $root -PathType Container)) { continue }
        $items = @(Get-ChildItem -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue)
        foreach ($it in $items) {
            if (($it.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { continue }
            if ($it.LastWriteTime -lt $since) { continue }
            $full = [System.IO.Path]::GetFullPath($it.FullName)
            if ($it.PSIsContainer) { [void]$dirSet.Add($full) } else { [void]$fileSet.Add($full) }
        }
    }
    if ($script:StateDir) {
        foreach ($n in @('last-run.json', 'last-success.json', 'last-failure.json', 'last-no-events.json', 'captured-events.json', 'run.lock')) {
            $p = Join-Path $script:StateDir $n
            if (Test-Path -LiteralPath $p -PathType Leaf) {
                $fi = Get-Item -LiteralPath $p -Force -ErrorAction SilentlyContinue
                if ($fi -and $fi.LastWriteTime -ge $since) {
                    try { [void]$fileSet.Add([System.IO.Path]::GetFullPath($fi.FullName)) } catch { }
                }
            }
        }
    }
    foreach ($d in $dirSet) {
        if (Invoke-IcaclsHardening -Path $d -IsDirectory $true) { $script:AclAppliedDirs++ }
    }
    foreach ($f in $fileSet) {
        if (Invoke-IcaclsHardening -Path $f -IsDirectory $false) { $script:AclAppliedFiles++ }
    }
    Write-Log 'INFO' ('ACL_PASS dirs_ok={0} files_ok={1} failures={2} warnings={3}' -f $script:AclAppliedDirs, $script:AclAppliedFiles, $script:AclFailures.Count, $script:AclWarnings.Count)
    if ($script:AclFailures.Count -gt 0) {
        Write-Log 'WARN' ('ACL_WARN: {0} path(s) could not be hardened; evidence/state may still inherit broad ACLs - review ACL_HARDEN_FAILED lines; run icacls manually or rerun with an account that owns the paths' -f $script:AclFailures.Count)
    }
}

# ---------------------------------------------------------------------------
# run-report field helpers
# ---------------------------------------------------------------------------
function Get-JsonIntField {
    param($Obj, [string]$Name)
    if ($null -eq $Obj) { return $null }
    $prop = $Obj.PSObject.Properties[$Name]
    if ($null -eq $prop) { return $null }
    $v = $prop.Value
    if ($null -eq $v) { return $null }
    if ($v -is [bool]) { return $null }
    try {
        $d = [double]$v
        if ([double]::IsNaN($d) -or [double]::IsInfinity($d)) { return $null }
        if ([math]::Floor($d) -ne $d) { return $null }
        if ($d -lt -2147483648 -or $d -gt 2147483647) { return $null }
        return [int]$d
    } catch { return $null }
}

# ---------------------------------------------------------------------------
# 0. Resolve parameters
# ---------------------------------------------------------------------------
try {
    if ([string]::IsNullOrWhiteSpace($Root)) {
        $Root = Split-Path -Parent (Split-Path -Parent (Split-Path -Parent $PSScriptRoot))
    }
    if (-not (Test-Path -LiteralPath $Root -PathType Container)) {
        Write-Host ('run-once: ERROR: -Root directory not found: ' + $Root)
        exit 2
    }
    $script:Root = (Resolve-Path -LiteralPath $Root).Path
} catch {
    Write-Host ('run-once: ERROR: cannot resolve -Root: ' + $_.Exception.Message)
    exit 2
}

$deployDir = Join-Path $script:Root 'probe\cs2\deploy'
if ([string]::IsNullOrWhiteSpace($BinDir)) { $BinDir = Join-Path $script:Root 'probe\bin' }
if ([string]::IsNullOrWhiteSpace($Config)) { $Config = Join-Path $script:Root 'probe\g1\camwatch-g1.yaml' }
if ([string]::IsNullOrWhiteSpace($EventsJson)) { $EventsJson = Join-Path $script:Root 'probe\cs2\events.json' }
if ([string]::IsNullOrWhiteSpace($OutDir)) { $OutDir = Join-Path $script:Root 'probe\cs2\evidence-run' }
if ([string]::IsNullOrWhiteSpace($LogDir)) { $LogDir = Join-Path $deployDir 'logs' }
if ([string]::IsNullOrWhiteSpace($StateDir)) { $StateDir = Join-Path $deployDir 'state' }

$script:RunId = (Get-Date).ToString('yyyyMMdd-HHmmssfff')
$BinDir = Resolve-UnderRoot $BinDir $script:Root
$Config = Resolve-UnderRoot $Config $script:Root
$EventsJson = Resolve-UnderRoot $EventsJson $script:Root
$OutDir = Resolve-UnderRoot $OutDir $script:Root
$LogDir = Resolve-UnderRoot $LogDir $script:Root
$StateDir = Resolve-UnderRoot $StateDir $script:Root

# Refuse evidence output locations that must never be treated as evidence,
# before anything (log/state/out dir, lock, child process) is created:
#   * the retired probe\cs2\deploy\evidence-run path (accidental-run artefacts
#     were archived to probe\cs2\incidents\20261229-selftest-accidental-run),
#   * probe\cs2\incidents and anything below it (archive only).
$legacyOutDir = [System.IO.Path]::GetFullPath((Join-Path $script:Root 'probe\cs2\deploy\evidence-run'))
$incidentsRoot = [System.IO.Path]::GetFullPath((Join-Path $script:Root 'probe\cs2\incidents'))
$outDirFull = [System.IO.Path]::GetFullPath($OutDir)
if ($outDirFull.Equals($legacyOutDir, [System.StringComparison]::OrdinalIgnoreCase)) {
    Write-Host ('run-once: ERROR: refusing -OutDir ' + $OutDir + ': the retired probe\cs2\deploy\evidence-run path is not an evidence directory. Default is probe\cs2\evidence-run (formal evidence dir); the 2026-12-29 accidental-run artefacts were archived under probe\cs2\incidents\20261229-selftest-accidental-run. Nothing was created or executed.')
    exit 2
}
if ($outDirFull.Equals($incidentsRoot, [System.StringComparison]::OrdinalIgnoreCase) -or $outDirFull.StartsWith($incidentsRoot + '\', [System.StringComparison]::OrdinalIgnoreCase)) {
    Write-Host ('run-once: ERROR: refusing -OutDir ' + $OutDir + ': probe\cs2\incidents is an archive area and is never a live evidence output directory. Use the default probe\cs2\evidence-run or another directory outside incidents. Nothing was created or executed.')
    exit 2
}
$script:DeployDir = [System.IO.Path]::GetFullPath($deployDir)
$script:LogDir = $LogDir
$script:StateDir = $StateDir
$script:OutDir = $OutDir
if ([string]::IsNullOrWhiteSpace($Sdprobe)) { $Sdprobe = Join-Path $BinDir 'sdprobe.exe' }
if ([string]::IsNullOrWhiteSpace($ClipValidate)) { $ClipValidate = Join-Path $BinDir 'clip-validate.exe' }
$Sdprobe = Resolve-UnderRoot $Sdprobe $script:Root
$ClipValidate = Resolve-UnderRoot $ClipValidate $script:Root
$eventsExportExe = Join-Path $BinDir 'events-export.exe'
$agentExe = Join-Path $BinDir 'evidence-agent.exe'
if ($UniqueOutDir) { $OutDir = Join-Path $OutDir $script:RunId; $script:OutDir = $OutDir }
$runReportPath = Join-Path $OutDir 'run-report.json'

$script:IsWindows = Test-IsWindowsPlatform
$script:AclTool = $false
if ($script:IsWindows) {
    try { $script:AclTool = $null -ne (Get-Command 'icacls.exe' -ErrorAction SilentlyContinue) } catch { $script:AclTool = $false }
}

try {
    foreach ($d in @($LogDir, $StateDir, $OutDir)) { Ensure-OutputDir -Path $d }
    $script:LogFile = Join-Path $LogDir ('run-' + $script:RunId + '.log')
    $script:LastRunPath = Join-Path $StateDir 'last-run.json'
    Set-Content -LiteralPath $script:LogFile -Value ('# run-once log ' + $script:RunId) -Encoding UTF8
} catch {
    Write-Host ('run-once: ERROR: cannot initialise log/state directories: ' + $_.Exception.Message)
    exit 2
}

$lastRun = @{
    status             = 'running'
    exit_code          = -1
    hours              = $Hours
    events_limit       = $EventsLimit
    channel            = $Channel
    max_retries        = $MaxRetries
    call_timeout       = $CallTimeout
    out_dir            = $OutDir
    events_json        = $EventsJson
    run_report         = $runReportPath
    session_file       = $null
    events_count       = 0
    pending_count      = 0
    events_export_exit = $null
    agent_exit         = $null
    report             = $null
    report_consistent  = $false
    quarantine_new     = 0
    quarantine_total   = 0
    acl_failures       = 0
    acl_warnings       = 0
}
$script:LastRun = $lastRun

Write-Log 'INFO' ('run-once start run_id={0} root={1}' -f $script:RunId, $script:Root)
Write-Log 'INFO' ('params hours={0} limit={1} channel={2} max_retries={3} call_timeout={4} unique_out={5} acl={6}' -f $Hours, $EventsLimit, $Channel, $MaxRetries, $CallTimeout, [bool]$UniqueOutDir, $(if ($script:SkipAcl) { 'disabled' } elseif ($script:IsWindows) { 'icacls' } else { 'non-windows-skip' }))

try {
    # Exclusive wrapper lock: one evidence run at a time. NOTE: this lock does NOT
    # detect other P2P consumers (Mi Home app live view, go2rtc, manual sdprobe).
    # A refused second instance does not modify last-run.json / last-failure.json.
    try {
        $script:LockStream = [System.IO.File]::Open((Join-Path $StateDir 'run.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
    } catch {
        Write-Log 'ERROR' 'another run-once instance holds the lock (state\run.lock); refusing to start a second P2P consumer'
        exit 2
    }
    $script:StateOwned = $true

    # -----------------------------------------------------------------------
    # 1. Preflight
    # -----------------------------------------------------------------------
    $missing = New-Object System.Collections.ArrayList
    Add-Missing $missing 'events-export.exe' $eventsExportExe
    Add-Missing $missing 'evidence-agent.exe' $agentExe
    Add-Missing $missing 'sdprobe.exe' $Sdprobe
    Add-Missing $missing 'clip-validate.exe' $ClipValidate
    Add-Missing $missing 'camwatch config' $Config

    # Session file path comes from the config (xiaomi.session_file), resolved
    # relative to the project root. Only existence is checked; content is never read.
    $sessionInfo = Get-SessionFileFromConfig -ConfigPath $Config
    if ($sessionInfo.ok) {
        $sessionPath = Resolve-UnderRoot $sessionInfo.value $script:Root
        $lastRun['session_file'] = $sessionPath
        Write-Log 'INFO' ('session_file resolved from config xiaomi.session_file: ' + $sessionPath)
        if (-not (Test-Path -LiteralPath $sessionPath -PathType Leaf)) {
            [void]$missing.Add(('session file (from config xiaomi.session_file): ' + $sessionPath))
        }
    } else {
        Write-Log 'WARN' ('SESSION_FILE_UNRESOLVED: ' + $sessionInfo.reason + '; degraded preflight: only checking that the config file exists. events-export will read xiaomi.session_file itself at runtime.')
    }

    $ffmpeg = Join-Path $script:Root '.tools\ffbin\node_modules\@ffmpeg-installer\win32-x64\ffmpeg.exe'
    $ffprobe = Join-Path $script:Root '.tools\ffbin\node_modules\@ffprobe-installer\win32-x64\ffprobe.exe'
    Add-Missing $missing 'ffmpeg.exe (clip-validate default location)' $ffmpeg
    Add-Missing $missing 'ffprobe.exe (clip-validate default location)' $ffprobe

    $paramErrors = New-Object System.Collections.ArrayList
    if ($Hours -le 0) { [void]$paramErrors.Add('-Hours must be > 0') }
    if ($EventsLimit -le 0) { [void]$paramErrors.Add('-EventsLimit must be > 0') }
    if ($MaxRetries -lt 1) { [void]$paramErrors.Add('-MaxRetries must be >= 1 (it is the max fetch attempts per clip)') }
    if ($Channel -lt 0) { [void]$paramErrors.Add('-Channel must be >= 0') }
    if ($CallTimeout -notmatch '^[0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h)$') { [void]$paramErrors.Add("-CallTimeout must be a single Go duration such as 180s (got '$CallTimeout')") }

    if ($paramErrors.Count -gt 0 -or $missing.Count -gt 0) {
        foreach ($e in $paramErrors) { Write-Log 'ERROR' ('parameter: ' + $e) }
        foreach ($m in $missing) { Write-Log 'ERROR' ('preflight missing: ' + $m) }
        Write-Log 'ERROR' ('PREFLIGHT FAILED missing={0} param_errors={1}; nothing was executed. Build the probe binaries first (see README.md "Preflight / status"), then retry.' -f $missing.Count, $paramErrors.Count)
        $lastRun['status'] = 'preflight_failed'
        $lastRun['exit_code'] = 2
        Write-LastFailure -Status 'preflight_failed' -ExitCode 2 -Reason 'preflight'
        Write-LastRun $lastRun
        exit 2
    }
    if ($sessionInfo.ok) {
        Write-Log 'INFO' 'preflight ok: binaries, config, session file present; ffmpeg/ffprobe at default tool paths'
    } else {
        Write-Log 'WARN' 'preflight ok (degraded): binaries and config present; session file path could not be resolved from config (see SESSION_FILE_UNRESOLVED above); ffmpeg/ffprobe at default tool paths'
    }
    if ($PreflightOnly) {
        Write-Log 'INFO' 'PREFLIGHT ONLY requested; no events-export/evidence-agent executed'
        $lastRun['status'] = 'preflight_ok'
        $lastRun['exit_code'] = 0
        Write-LastRun $lastRun
        exit 0
    }

    # -----------------------------------------------------------------------
    # 2. events-export (cloud eventlist -> events.json)
    # -----------------------------------------------------------------------
    $expOut = Join-Path $LogDir ('events-export-' + $script:RunId + '.out.log')
    $expErr = Join-Path $LogDir ('events-export-' + $script:RunId + '.err.log')
    $expArgs = @('-config', $Config, '-out', $EventsJson, '-hours', [string]$Hours, '-limit', [string]$EventsLimit)
    Write-Log 'INFO' ('events-export: {0} {1}' -f $eventsExportExe, ($expArgs -join ' '))
    $expExit = Invoke-Native -Exe $eventsExportExe -Arguments $expArgs -OutFile $expOut -ErrFile $expErr
    $lastRun['events_export_exit'] = $expExit
    Write-Log 'INFO' ('events-export exit_code={0}' -f $expExit)
    Show-ChildLog -Label 'events-export.stdout' -Path $expOut
    Show-ChildLog -Label 'events-export.stderr' -Path $expErr
    if ($expExit -ne 0) {
        Write-Log 'ERROR' ('EVENTS_EXPORT_FAILED exit_code={0}; likely causes: QR session expired/invalid, camwatch config wrong, cloud network/API failure. See {1}' -f $expExit, $expErr)
        $lastRun['status'] = 'export_failed'
        $lastRun['exit_code'] = 3
        Write-LastFailure -Status 'export_failed' -ExitCode 3 -Reason ('events_export_exit_' + $expExit)
        Write-LastRun $lastRun
        exit 3
    }

    # 3. Parse events.json
    if (-not (Test-Path -LiteralPath $EventsJson -PathType Leaf)) {
        Write-Log 'ERROR' ('events.json missing after events-export exit 0: ' + $EventsJson)
        $lastRun['status'] = 'export_failed'
        $lastRun['exit_code'] = 3
        Write-LastFailure -Status 'export_failed' -ExitCode 3 -Reason 'events_json_missing'
        Write-LastRun $lastRun
        exit 3
    }
    $evDoc = $null
    try {
        $evDoc = (Get-Content -LiteralPath $EventsJson -Raw -Encoding UTF8) | ConvertFrom-Json
    } catch {
        Write-Log 'ERROR' ('events.json is not valid JSON: ' + $_.Exception.Message)
        $lastRun['status'] = 'export_failed'
        $lastRun['exit_code'] = 3
        Write-LastFailure -Status 'export_failed' -ExitCode 3 -Reason 'events_json_invalid'
        Write-LastRun $lastRun
        exit 3
    }
    $events = @()
    if ($null -ne $evDoc -and $null -ne $evDoc.PSObject.Properties['events'] -and $null -ne $evDoc.events) {
        $events = @($evDoc.events)
    }
    $eventsCount = $events.Count
    $lastRun['events_count'] = $eventsCount
    $snapr = Copy-Snapshot -Source $EventsJson -NamePrefix 'events'
    Write-Log 'INFO' ('events.json parsed: count={0} fetched_at={1} window_hours={2} snapshot={3}' -f $eventsCount, [string]$evDoc.fetched_at, [string]$evDoc.window_hours, [string]$snapr)

    # 4. Empty window: normal for a low-frequency camera. Do not dial P2P.
    #    This is the ONLY short-circuit. Captured state is never used to skip.
    if ($eventsCount -eq 0 -and -not $RunAgentOnEmptyEvents) {
        Write-Log 'WARN' ('EVENTS_EMPTY: events.json has 0 events in the last {0}h. This is a normal no-event window, NOT a camera or evidence failure. evidence-agent skipped, no P2P dial was made. last-success is NOT updated (see last-no-events.json).' -f $Hours)
        $lastRun['status'] = 'empty'
        $lastRun['exit_code'] = 0
        Write-LastNoEvents -Reason 'events_empty'
        Write-LastRun $lastRun
        exit 0
    }

    # 5. Captured-event state: INFORMATIONAL ONLY. It feeds pending_count and is
    #    updated after the agent run; it never decides success or skipping.
    $stateFile = Join-Path $StateDir 'captured-events.json'
    $useState = (-not $UniqueOutDir) -and (-not $IgnoreCapturedState)
    $captured = @{}
    $capturedMeta = @{}
    if ($useState -and (Test-Path -LiteralPath $stateFile -PathType Leaf)) {
        try {
            $st = (Get-Content -LiteralPath $stateFile -Raw -Encoding UTF8) | ConvertFrom-Json
            if ($null -ne $st -and $st.version -eq 1 -and ([string]$st.out_dir) -eq $OutDir -and $null -ne $st.captured) {
                foreach ($p in $st.captured.PSObject.Properties) {
                    $captured[$p.Name] = $true
                    $capturedMeta[$p.Name] = $p.Value
                }
            } else {
                Write-Log 'WARN' ('captured-events state ignored (out_dir/version mismatch): ' + $stateFile)
            }
        } catch {
            Write-Log 'WARN' ('captured-events state unreadable, treating as empty: ' + $_.Exception.Message)
        }
    } elseif (-not $useState) {
        Write-Log 'INFO' 'captured-event state disabled (unique out dir or -IgnoreCapturedState); informational only'
    }

    $pending = @()
    foreach ($ev in $events) {
        $id = [string]$ev.event_id
        if ([string]::IsNullOrWhiteSpace($id) -or -not $captured.ContainsKey($id)) { $pending += $ev }
    }
    $lastRun['pending_count'] = $pending.Count
    Write-Log 'INFO' ('captured state: {0} of {1} event(s) previously recorded as captured; informational only - evidence-agent is ALWAYS invoked to re-verify existing evidence (hash + validator)' -f ($eventsCount - $pending.Count), $eventsCount)

    # -----------------------------------------------------------------------
    # 6. evidence-agent (SD index -> serial sdprobe fetch -> clip-validate)
    # -----------------------------------------------------------------------
    Write-Log 'INFO' 'P2P reminder: exactly one consumer. Close Mi Home live view, go2rtc live streams and manual sdprobe before this runs.'
    $beforeQ = @()
    $qDir = Join-Path $OutDir 'quarantine'
    if (Test-Path -LiteralPath $qDir -PathType Container) {
        $beforeQ = @(Get-ChildItem -LiteralPath $qDir -File -ErrorAction SilentlyContinue | ForEach-Object { $_.Name })
    }
    # Never read a stale top-level run-report as this run's report. Agent history
    # under runs\<run_id>\ is preserved; a fresh archive there is used as fallback.
    if (Test-Path -LiteralPath $runReportPath -PathType Leaf) {
        $prev = Copy-Snapshot -Source $runReportPath -NamePrefix 'run-report-prev'
        Remove-Item -LiteralPath $runReportPath -Force
        Write-Log 'INFO' ('previous run-report.json archived to ' + [string]$prev + ' and removed before this run')
    }

    $agOut = Join-Path $LogDir ('evidence-agent-' + $script:RunId + '.out.log')
    $agErr = Join-Path $LogDir ('evidence-agent-' + $script:RunId + '.err.log')
    $agArgs = @(
        '-events', $EventsJson,
        '-out', $OutDir,
        '-sdprobe', $Sdprobe,
        '-validate', $ClipValidate,
        '-max-retries', [string]$MaxRetries,
        '-channel', [string]$Channel,
        '-call-timeout', $CallTimeout
    )
    Write-Log 'INFO' ('evidence-agent: {0} {1}' -f $agentExe, ($agArgs -join ' '))
    $agentStart = Get-Date
    $agExit = Invoke-Native -Exe $agentExe -Arguments $agArgs -OutFile $agOut -ErrFile $agErr
    $lastRun['agent_exit'] = $agExit
    Write-Log 'INFO' ('evidence-agent exit_code={0}' -f $agExit)
    Show-ChildLog -Label 'evidence-agent.stdout' -Path $agOut
    Show-ChildLog -Label 'evidence-agent.stderr' -Path $agErr

    # Quarantine accounting (stable out dir keeps old files; report NEW files too)
    $afterQ = @()
    if (Test-Path -LiteralPath $qDir -PathType Container) {
        $afterQ = @(Get-ChildItem -LiteralPath $qDir -File -ErrorAction SilentlyContinue | ForEach-Object { $_.Name })
    }
    $newQ = @($afterQ | Where-Object { $beforeQ -notcontains $_ })
    $lastRun['quarantine_new'] = $newQ.Count
    $lastRun['quarantine_total'] = $afterQ.Count
    if ($newQ.Count -gt 0) {
        Write-Log 'WARN' ('QUARANTINE_NEW: {0} new quarantined file(s) in this run (total {1}): {2}' -f $newQ.Count, $afterQ.Count, ($newQ -join ', '))
    }

    # 7. run-report discovery + summary
    #    Preferred: <OutDir>\run-report.json. Fallback (agent writes history only):
    #    newest <OutDir>\runs\<run_id>\run-report.json written during this run.
    $report = $null
    $reportLoadError = ''
    $reportPathUsed = ''
    if (Test-Path -LiteralPath $runReportPath -PathType Leaf) {
        $reportPathUsed = $runReportPath
    } else {
        $runsDir = Join-Path $OutDir 'runs'
        if (Test-Path -LiteralPath $runsDir -PathType Container) {
            $cands = @()
            foreach ($rd in @(Get-ChildItem -LiteralPath $runsDir -Directory -Force -ErrorAction SilentlyContinue)) {
                $rf = Join-Path $rd.FullName 'run-report.json'
                if (Test-Path -LiteralPath $rf -PathType Leaf) {
                    $fi = Get-Item -LiteralPath $rf -Force -ErrorAction SilentlyContinue
                    if ($fi -and $fi.LastWriteTime -ge $agentStart.AddSeconds(-2)) { $cands += $fi }
                }
            }
            if ($cands.Count -gt 0) {
                $cands = @($cands | Sort-Object LastWriteTime -Descending)
                $reportPathUsed = $cands[0].FullName
                Write-Log 'INFO' ('run-report.json not present at out dir top level; using run archive written by this run: ' + $reportPathUsed)
            }
        }
    }
    if ($reportPathUsed) {
        $lastRun['run_report'] = $reportPathUsed
        try {
            $report = (Get-Content -LiteralPath $reportPathUsed -Raw -Encoding UTF8) | ConvertFrom-Json
        } catch {
            $report = $null
            $reportLoadError = 'invalid JSON: ' + $_.Exception.Message
        }
    } else {
        $reportLoadError = 'run-report.json missing (not at out dir top level, nor under runs\<run_id>\ written by this run)'
    }

    if ($null -eq $report) {
        if ($agExit -eq 2) {
            Write-Log 'ERROR' ('AGENT_FATAL exit_code=2 (bad args, missing tool, events/index/report error, lock held, or timeout). No usable run-report.json. See ' + $agErr)
            $lastRun['status'] = 'agent_fatal'
            $lastRun['exit_code'] = 2
            Write-LastFailure -Status 'agent_fatal' -ExitCode 2 -Reason 'agent_exit_2_no_report' -AgentExit 2
            Write-LastRun $lastRun
            exit 2
        }
        if ($agExit -eq 0 -or $agExit -eq 1) {
            $reason = 'report_missing'
            if ($reportPathUsed) { $reason = 'report_invalid_json' }
            Write-Log 'ERROR' ('run-report.json missing or invalid although evidence-agent exited {0}; cannot verify evidence ({1}). See {2}' -f $agExit, $reportLoadError, $agErr)
            $lastRun['status'] = 'report_error'
            $lastRun['exit_code'] = 4
            Write-LastFailure -Status 'report_error' -ExitCode 4 -Reason $reason -AgentExit $agExit
            Write-LastRun $lastRun
            exit 4
        }
        Write-Log 'ERROR' ('AGENT_FATAL unexpected exit_code={0} with no usable run-report.json; see {1}' -f $agExit, $agErr)
        $lastRun['status'] = 'agent_fatal'
        $lastRun['exit_code'] = 2
        Write-LastFailure -Status 'agent_fatal' -ExitCode 2 -Reason ('agent_exit_' + $agExit) -AgentExit $agExit
        Write-LastRun $lastRun
        exit 2
    }

    $rEventsTotal = Get-JsonIntField $report 'events_total'
    $rSuccess = Get-JsonIntField $report 'success'
    $rFailed = Get-JsonIntField $report 'failed'
    $rSkipped = Get-JsonIntField $report 'skipped'
    $rRetries = Get-JsonIntField $report 'retries'
    if ($null -eq $rRetries) { $rRetries = 0 }
    $hasResultsProp = ($null -ne $report.PSObject.Properties['results'])
    $shapeOk = (($null -ne $rEventsTotal) -and ($null -ne $rSuccess) -and ($null -ne $rFailed) -and ($null -ne $rSkipped) -and $hasResultsProp)
    $results = @()
    if ($hasResultsProp -and $null -ne $report.results) { $results = @($report.results) }
    $rowSuccess = 0
    $rowSkipped = 0
    $rowFailed = 0
    foreach ($r in $results) {
        $stt = ''
        if ($null -ne $r -and $null -ne $r.PSObject.Properties['status']) { $stt = [string]$r.status }
        if ($stt -eq 'success') { $rowSuccess++ }
        elseif ($stt -eq 'skipped') { $rowSkipped++ }
        else { $rowFailed++ }
    }
    $reportRunId = ''
    if ($null -ne $report.PSObject.Properties['run_id']) { $reportRunId = [string]$report.run_id }

    if ($shapeOk) {
        $lastRun['report'] = @{
            started_at    = [string]$report.started_at
            finished_at   = [string]$report.finished_at
            events_total  = $rEventsTotal
            success       = $rSuccess
            failed        = $rFailed
            skipped       = $rSkipped
            retries       = $rRetries
            results_count = $results.Count
            run_id        = $reportRunId
        }
        Write-Log 'INFO' ('RUN_REPORT started_at={0} finished_at={1} events_total={2} success={3} failed={4} skipped={5} retries={6} results={7} report_ok={8}' -f `
            [string]$report.started_at, [string]$report.finished_at, $rEventsTotal, $rSuccess, $rFailed, $rSkipped, $rRetries, $results.Count, $true)
    } else {
        Write-Log 'ERROR' 'run-report.json is missing required integer fields or the results array (events_total/success/failed/skipped/results); report is not usable for success accounting'
    }
    foreach ($r in $results) {
        if ($null -eq $r) { continue }
        $errText = [string]$r.error
        if ($errText.Length -gt 300) { $errText = $errText.Substring(0, 300) + '...(truncated)' }
        Write-Log 'RESULT' ('event_id={0} type={1} status={2} attempts={3} clip_start={4} error={5}' -f $r.event_id, $r.type, $r.status, $r.attempts, $r.clip_start, $errText)
    }
    $repSnap = Copy-Snapshot -Source $reportPathUsed -NamePrefix 'run-report'
    Write-Log 'INFO' ('run-report archived to ' + [string]$repSnap)

    # 8. Update captured-event state (informational cache; success/skipped rows only).
    if ($useState -and $shapeOk -and ($agExit -eq 0 -or $agExit -eq 1)) {
        $changed = $false
        foreach ($r in $results) {
            if ($null -eq $r) { continue }
            $stt = ''
            if ($null -ne $r.PSObject.Properties['status']) { $stt = [string]$r.status }
            if ($stt -eq 'success' -or $stt -eq 'skipped') {
                $id = ''
                if ($null -ne $r.PSObject.Properties['event_id']) { $id = [string]$r.event_id }
                if (-not [string]::IsNullOrWhiteSpace($id)) {
                    if (-not $captured.ContainsKey($id)) {
                        $captured[$id] = $true
                        $meta = @{ status = $stt; event_unix = 0; clip_start = 0; captured_at = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz'); run_id = $script:RunId }
                        try { $meta['event_unix'] = [long]$r.event_unix } catch { }
                        try { $meta['clip_start'] = [long]$r.clip_start } catch { }
                        if ($stt -eq 'skipped' -and $capturedMeta.ContainsKey($id)) { $meta = $capturedMeta[$id] }
                        $capturedMeta[$id] = $meta
                        $changed = $true
                    }
                }
            }
        }
        if ($changed) {
            try {
                $stateObj = @{ version = 1; out_dir = $OutDir; updated_at = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz'); captured = $capturedMeta }
                $tmpState = $stateFile + '.tmp'
                ($stateObj | ConvertTo-Json -Depth 8) | Set-Content -LiteralPath $tmpState -Encoding UTF8
                Move-Item -LiteralPath $tmpState -Destination $stateFile -Force
                Write-Log 'INFO' ('captured-events state updated (informational): total_captured={0}' -f $capturedMeta.Count)
            } catch {
                Write-Log 'WARN' ('could not write captured-events state: ' + $_.Exception.Message)
            }
        }
    }

    # 9. Strict verification + final status / wrapper exit code
    $finalStatus = ''
    $finalExit = 0
    $failReason = ''
    $writeSuccess = $false
    $writeNoEvents = $false
    $noEventsReason = ''
    $sumOk = $false
    $rowsOk = $false
    $rowMatch = $false
    $cleanZero = $false
    if ($shapeOk) {
        $sumOk = (($rSuccess + $rSkipped) -eq $rEventsTotal)
        $rowsOk = ($results.Count -eq $rEventsTotal)
        $rowMatch = (($rowSuccess -eq $rSuccess) -and ($rowSkipped -eq $rSkipped) -and ($rowFailed -eq 0))
        $cleanZero = (($rEventsTotal -eq 0) -and ($results.Count -eq 0) -and ($rSuccess -eq 0) -and ($rSkipped -eq 0) -and ($rFailed -eq 0))
    }
    if ($agExit -eq 0) {
        if (-not $shapeOk) {
            $finalStatus = 'report_inconsistent'
            $finalExit = 4
            $failReason = 'report_shape_invalid'
            Write-Log 'ERROR' 'REPORT_INCONSISTENT: run-report.json lacks required fields; refusing to mark success'
        } elseif ($cleanZero) {
            if ($eventsCount -eq 0) {
                $finalStatus = 'no_events'
                $finalExit = 0
                $writeNoEvents = $true
                $noEventsReason = 'agent_zero_events'
                Write-Log 'INFO' 'NO_EVENTS: evidence-agent ran on an empty event window and reported events_total=0; no evidence was expected. last-success is NOT updated (see last-no-events.json).'
            } else {
                $finalStatus = 'report_inconsistent'
                $finalExit = 4
                $failReason = 'report_zero_but_events_present'
                Write-Log 'ERROR' ('REPORT_INCONSISTENT: events.json had {0} event(s) but run-report events_total=0; refusing to mark success' -f $eventsCount)
            }
        } elseif (($rEventsTotal -gt 0) -and ($rFailed -eq 0) -and $sumOk -and $rowsOk -and $rowMatch) {
            $finalStatus = 'success'
            $finalExit = 0
            $writeSuccess = $true
            Write-Log 'INFO' ('EVIDENCE_VERIFIED: events_total={0} success={1} skipped={2} failed=0 results={3} (all rows success/skipped)' -f $rEventsTotal, $rSuccess, $rSkipped, $results.Count)
        } elseif ($rFailed -gt 0) {
            $finalStatus = 'failed'
            $finalExit = 1
            $failReason = 'agent_exit_0_but_failed_gt_0'
            Write-Log 'WARN' ('inconsistent report: exit 0 but failed={0}>0; trusting failed>0 -> exit 1 (last-success NOT updated)' -f $rFailed)
        } else {
            $finalStatus = 'report_inconsistent'
            $finalExit = 4
            if (-not $sumOk) { $failReason = 'report_counts_do_not_add_up' }
            elseif (-not $rowsOk) { $failReason = 'report_results_count_mismatch' }
            elseif (-not $rowMatch) { $failReason = 'report_rows_status_mismatch' }
            else { $failReason = 'report_not_verifiable' }
            Write-Log 'ERROR' ('REPORT_INCONSISTENT: exit 0 but report failed={0} events_total={1} success={2} skipped={3} results={4} row_success={5} row_skipped={6} row_failed={7}; refusing to mark success' -f $rFailed, $rEventsTotal, $rSuccess, $rSkipped, $results.Count, $rowSuccess, $rowSkipped, $rowFailed)
        }
    } elseif ($agExit -eq 1) {
        $finalStatus = 'failed'
        $finalExit = 1
        $failReason = 'agent_exit_1'
        Write-Log 'ERROR' ('EVIDENCE_FAILED: agent exit 1; report events_total={0} success={1} skipped={2} failed={3} (includes failed_no_clip); see run-report results above and quarantine_new={4}' -f [string]$rEventsTotal, [string]$rSuccess, [string]$rSkipped, [string]$rFailed, $newQ.Count)
    } else {
        $finalStatus = 'agent_fatal'
        $finalExit = 2
        $failReason = ('agent_exit_' + $agExit)
        Write-Log 'ERROR' ('AGENT_FATAL exit_code={0}; see {1}' -f $agExit, $agErr)
    }
    $verified = ($shapeOk -and ($rFailed -eq 0) -and $sumOk -and $rowsOk -and $rowMatch)
    $lastRun['report_consistent'] = [bool]$verified
    $hasCounts = [bool]$shapeOk
    if ($writeSuccess) {
        Write-LastSuccess -EventsTotal $rEventsTotal -Success $rSuccess -Skipped $rSkipped -ResultsCount $results.Count -ReportRunId $reportRunId
    } elseif ($writeNoEvents) {
        Write-LastNoEvents -Reason $noEventsReason -ReportRunId $reportRunId
    } else {
        Write-LastFailure -Status $finalStatus -ExitCode $finalExit -Reason $failReason -AgentExit $agExit -EventsTotal $(if ($hasCounts) { $rEventsTotal } else { -1 }) -Failed $(if ($hasCounts) { $rFailed } else { -1 })
    }

    $lastRun['status'] = $finalStatus
    $lastRun['exit_code'] = $finalExit
    if ($newQ.Count -gt 0) { $lastRun['quarantine_new_files'] = $newQ }
    Write-LastRun $lastRun
    Write-Log 'INFO' ('run-once finished status={0} exit={1} out_dir={2}' -f $finalStatus, $finalExit, $OutDir)
    exit $finalExit
}
catch {
    Write-Log 'ERROR' ('unexpected wrapper error: ' + $_.Exception.Message)
    try {
        $lastRun['status'] = 'wrapper_error'
        $lastRun['exit_code'] = 4
        if ($script:StateOwned) {
            Write-LastFailure -Status 'wrapper_error' -ExitCode 4 -Reason 'wrapper_exception'
            Write-LastRun $lastRun
        }
    } catch { }
    exit 4
}
finally {
    if ($null -ne $script:LockStream) {
        try { $script:LockStream.Close() } catch { }
        $script:LockStream = $null
    }
    try { Invoke-AclPass } catch { Write-Log 'WARN' ('ACL pass error: ' + $_.Exception.Message) }
    if ($script:StateOwned -and $null -ne $script:LastRun) {
        try {
            $script:LastRun['acl_failures'] = $script:AclFailures.Count
            $script:LastRun['acl_warnings'] = $script:AclWarnings.Count
            Write-LastRun $script:LastRun
            if ($script:IsWindows -and (-not $script:SkipAcl) -and $script:LastRunPath -and (Test-Path -LiteralPath $script:LastRunPath -PathType Leaf)) {
                [void](Invoke-IcaclsHardening -Path $script:LastRunPath -IsDirectory $false)
            }
        } catch { }
    }
}
