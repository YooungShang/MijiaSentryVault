<#
emit-metrics.ps1 - turn run-once state into a Prometheus textfile (gauge set).
ASCII-only, PowerShell 5.1+ compatible. Reads only non-sensitive wrapper state:
  <StateDir>\last-run.json       written by run-once.ps1 on every owned run
  <StateDir>\last-success.json   written ONLY on a strictly verified success
                                 (verification=strict, events_total>0, failed=0,
                                 success+skipped==events_total)
  <StateDir>\last-failure.json   last failure summary (status, reason, exit_code)
  <StateDir>\last-no-events.json last zero-event observation (NOT a success)

Semantics:
  * mijia_evidence_last_capture_success_timestamp_seconds comes ONLY from a
    last-success.json that passes strict validation. A legacy (pre-strict) or
    malformed last-success.json is reported as invalid (valid=0, timestamp=0)
    and never advances the success timestamp.
  * A zero-event window (status empty / no_events) is NOT a capture success:
    it only updates last-no-events.json.
  * A failed run never advances the success timestamp; it updates
    last-failure.json and leaves last-success.json as the last genuine success.

Output: <TextfileDir>\mijia_evidence.prom (written atomically). Copy/symlink
it into node_exporter's --collector.textfile.directory on Linux, or scrape it
from any textfile-compatible collector.

Usage:
  powershell -NoProfile -ExecutionPolicy Bypass -File probe\cs2\deploy\emit-metrics.ps1
  powershell -NoProfile -ExecutionPolicy Bypass -File probe\cs2\deploy\emit-metrics.ps1 -StateDir C:\state -TextfileDir C:\textfile
Exit codes: 0 metrics written (including "state missing/invalid" markers), 1 write error.
#>
[CmdletBinding()]
param(
    [string]$StateDir = '',
    [string]$TextfileDir = '',
    [string]$OutFile = 'mijia_evidence.prom'
)

$ErrorActionPreference = 'Stop'
function Write-Err([string]$m) { [Console]::Error.WriteLine('emit-metrics: ' + $m) }

try {
    $here = $PSScriptRoot
    if ([string]::IsNullOrWhiteSpace($StateDir)) {
        $StateDir = Join-Path (Split-Path -Parent (Split-Path -Parent (Split-Path -Parent $here))) 'probe\cs2\deploy\state'
    }
    if ([string]::IsNullOrWhiteSpace($TextfileDir)) {
        $TextfileDir = Join-Path (Split-Path -Parent (Split-Path -Parent (Split-Path -Parent $here))) 'probe\cs2\deploy\state\textfile'
    }
    if (-not [System.IO.Path]::IsPathRooted($StateDir)) { $StateDir = Join-Path (Get-Location).Path $StateDir }
    if (-not [System.IO.Path]::IsPathRooted($TextfileDir)) { $TextfileDir = Join-Path (Get-Location).Path $TextfileDir }
    if (-not (Test-Path -LiteralPath $TextfileDir)) { New-Item -ItemType Directory -Path $TextfileDir -Force | Out-Null }

    $inv = [System.Globalization.CultureInfo]::InvariantCulture
    $lines = New-Object System.Collections.ArrayList

    function Add-Metric {
        param([string]$Name, [string]$Help, [double]$Value, [string]$Labels = '')
        $v = [string]::Format($inv, '{0}', $Value)
        [void]$lines.Add(('{0}{1} {2}' -f $Name, $Labels, $v))
    }
    function Add-Header([string]$Name, [string]$Help, [string]$Type = 'gauge') {
        [void]$lines.Add(('# HELP ' + $Name + ' ' + $Help))
        [void]$lines.Add(('# TYPE ' + $Name + ' ' + $Type))
    }
    function Get-UnixSeconds([string]$Iso) {
        if ([string]::IsNullOrWhiteSpace($Iso)) { return 0 }
        $dto = [DateTimeOffset]::MinValue
        if ([DateTimeOffset]::TryParse($Iso, $inv, [System.Globalization.DateTimeStyles]::RoundtripKind, [ref]$dto)) {
            return [long]$dto.ToUnixTimeSeconds()
        }
        return 0
    }
    function Read-JsonFile([string]$Path) {
        if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return $null }
        try { return ((Get-Content -LiteralPath $Path -Raw -Encoding UTF8) | ConvertFrom-Json) }
        catch { Write-Err ('cannot parse ' + $Path + ': ' + $_.Exception.Message); return $null }
    }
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
    # Safe numeric conversion for metric values: never emits NaN / Infinity.
    function To-Double {
        param($Value)
        if ($null -eq $Value) { return 0.0 }
        if ($Value -is [bool]) { return 0.0 }
        try {
            $d = [double]$Value
            if ([double]::IsNaN($d) -or [double]::IsInfinity($d)) { return 0.0 }
            return $d
        } catch { return 0.0 }
    }
    function Get-SafeLabel {
        param([string]$Value)
        $t = ([string]$Value) -replace '[^a-zA-Z0-9_]', '_'
        if ($t.Length -gt 64) { $t = $t.Substring(0, 64) }
        if ($t -eq '') { $t = 'unknown' }
        return $t
    }

    $lastRunPath = Join-Path $StateDir 'last-run.json'
    $lastSuccessPath = Join-Path $StateDir 'last-success.json'
    $lastFailurePath = Join-Path $StateDir 'last-failure.json'
    $lastNoEventsPath = Join-Path $StateDir 'last-no-events.json'
    $lr = Read-JsonFile $lastRunPath
    $ls = Read-JsonFile $lastSuccessPath
    $lf = Read-JsonFile $lastFailurePath
    $lne = Read-JsonFile $lastNoEventsPath

    # Strict validation of last-success.json. Legacy files (no verification=strict)
    # or inconsistent counts are NOT counted as capture success.
    $lsValid = $false
    if ($null -ne $ls) {
        $vEv = Get-JsonIntField $ls 'events_total'
        $vSucc = Get-JsonIntField $ls 'success'
        $vSkip = Get-JsonIntField $ls 'skipped'
        $vFail = Get-JsonIntField $ls 'failed'
        $ver = ''
        if ($null -ne $ls.PSObject.Properties['verification']) { $ver = [string]$ls.verification }
        if (($ver -eq 'strict') -and ($null -ne $vEv) -and ($vEv -gt 0) -and ($null -ne $vFail) -and ($vFail -eq 0) -and ($null -ne $vSucc) -and ($null -ne $vSkip) -and (($vSucc + $vSkip) -eq $vEv)) {
            $lsValid = $true
        } else {
            Write-Err 'WARNING: last-success.json is not a strictly verified success record (legacy or malformed); not counted as capture success'
        }
    }
    $lsTs = 0
    if ($lsValid) { $lsTs = Get-UnixSeconds ([string]$ls.timestamp) }

    # --- wrapper / scheduler state -----------------------------------------
    Add-Header 'mijia_evidence_state_present' '1 if run-once state (last-run.json) exists and parsed'
    Add-Metric 'mijia_evidence_state_present' '' $(if ($null -ne $lr) { 1 } else { 0 })

    Add-Header 'mijia_evidence_last_run_timestamp_seconds' 'Unix time of the last run-once invocation (any status)'
    Add-Metric 'mijia_evidence_last_run_timestamp_seconds' '' $(if ($null -ne $lr) { Get-UnixSeconds ([string]$lr.timestamp) } else { 0 })

    Add-Header 'mijia_evidence_last_capture_success_timestamp_seconds' 'Unix time of the last STRICTLY verified capture success (last-success.json with verification=strict and consistent counts); 0 if none or invalid. Zero-event windows and failed runs never advance it.'
    Add-Metric 'mijia_evidence_last_capture_success_timestamp_seconds' '' $lsTs

    Add-Header 'mijia_evidence_last_success_file_valid' '1 if last-success.json exists and passes strict validation, 0 otherwise (missing, legacy format or inconsistent counts)'
    Add-Metric 'mijia_evidence_last_success_file_valid' '' $(if ($lsValid) { 1 } else { 0 })

    Add-Header 'mijia_evidence_last_no_events_timestamp_seconds' 'Unix time of the last zero-event observation (last-no-events.json: events.json empty or agent reported events_total=0). NOT a capture success; 0 if none.'
    Add-Metric 'mijia_evidence_last_no_events_timestamp_seconds' '' $(if ($null -ne $lne) { Get-UnixSeconds ([string]$lne.timestamp) } else { 0 })

    Add-Header 'mijia_evidence_last_failure_timestamp_seconds' 'Unix time of the last recorded failure (last-failure.json). Does not clear last-success; 0 if no failure recorded.'
    Add-Metric 'mijia_evidence_last_failure_timestamp_seconds' '' $(if ($null -ne $lf) { Get-UnixSeconds ([string]$lf.timestamp) } else { 0 })

    if ($null -ne $lf) {
        $lfStatus = 'unknown'
        $lfReason = 'unknown'
        if ($null -ne $lf.PSObject.Properties['status']) { $lfStatus = [string]$lf.status }
        if ($null -ne $lf.PSObject.Properties['reason']) { $lfReason = [string]$lf.reason }
        Add-Header 'mijia_evidence_last_failure_info' 'One-hot descriptor of the last recorded failure: status and reason code from last-failure.json'
        Add-Metric 'mijia_evidence_last_failure_info' '' 1 ('{status="' + (Get-SafeLabel $lfStatus) + '",reason="' + (Get-SafeLabel $lfReason) + '"}')
    }

    if ($null -ne $lr) {
        $status = ''
        if ($null -ne $lr.PSObject.Properties['status']) { $status = [string]$lr.status }
        $safeStatus = Get-SafeLabel $status
        Add-Header 'mijia_evidence_last_run_status_info' 'One-hot status of the last run (success, empty, no_events, failed, report_inconsistent, agent_fatal, export_failed, preflight_failed, preflight_ok, report_error, wrapper_error, running, lock_failed)'
        Add-Header 'mijia_evidence_last_run_exit_code' 'Wrapper exit code of the last run (0 verified success or zero-event no-op, 1 failed events, 2 fatal/preflight/lock, 3 export, 4 report/wrapper error)'
        Add-Header 'mijia_evidence_last_run_events_observed' 'Events returned by events-export in the last run window'
        Add-Header 'mijia_evidence_last_run_events_pending' 'Events not previously recorded in captured state (informational only; agent always re-verifies)'
        Add-Header 'mijia_evidence_last_run_quarantine_new' 'Quarantine files created during the last run'
        Add-Header 'mijia_evidence_last_run_quarantine_total' 'Quarantine files present in the evidence-run dir after the last run'
        Add-Header 'mijia_evidence_last_run_acl_failures' 'Number of paths whose Windows ACL could not be hardened by run-once.ps1 during the last run (ICACLS failures; non-fatal but needs review)'
        Add-Metric 'mijia_evidence_last_run_status_info' '' 1 ('{status="' + $safeStatus + '"}')
        Add-Metric 'mijia_evidence_last_run_exit_code' '' (To-Double $lr.exit_code)
        Add-Metric 'mijia_evidence_last_run_events_observed' '' (To-Double $lr.events_count)
        Add-Metric 'mijia_evidence_last_run_events_pending' '' (To-Double $lr.pending_count)
        Add-Metric 'mijia_evidence_last_run_quarantine_new' '' (To-Double $lr.quarantine_new)
        Add-Metric 'mijia_evidence_last_run_quarantine_total' '' (To-Double $lr.quarantine_total)
        $aclFailures = 0.0
        if ($null -ne $lr.PSObject.Properties['acl_failures']) { $aclFailures = To-Double $lr.acl_failures }
        Add-Metric 'mijia_evidence_last_run_acl_failures' '' $aclFailures

        if ($null -ne $lr.PSObject.Properties['agent_exit'] -and $null -ne $lr.agent_exit) {
            Add-Header 'mijia_evidence_last_agent_exit_code' 'Exit code of evidence-agent in the last run (0 all success/skipped, 1 failed>0, 2 fatal)'
            Add-Metric 'mijia_evidence_last_agent_exit_code' '' (To-Double $lr.agent_exit)
        }
        if ($null -ne $lr.PSObject.Properties['report_consistent']) {
            Add-Header 'mijia_evidence_last_run_report_consistent' '1 if the last run-report passed strict consistency checks (rows match totals, failed=0, events_total>0), else 0'
            Add-Metric 'mijia_evidence_last_run_report_consistent' '' $(if ([bool]$lr.report_consistent) { 1 } else { 0 })
        }
        # Report metrics only when this run actually produced a parsed run-report summary.
        if ($null -ne $lr.report) {
            Add-Header 'mijia_evidence_report_events_total' 'run-report events_total of the last run'
            Add-Header 'mijia_evidence_report_success' 'run-report success count of the last run'
            Add-Header 'mijia_evidence_report_failed' 'run-report failed count of the last run (includes failed_no_clip)'
            Add-Header 'mijia_evidence_report_skipped' 'run-report skipped count of the last run (re-verified existing evidence, idempotent)'
            Add-Header 'mijia_evidence_report_retries' 'run-report retries count of the last run (extra fetch attempts)'
            Add-Metric 'mijia_evidence_report_events_total' '' (To-Double $lr.report.events_total)
            Add-Metric 'mijia_evidence_report_success' '' (To-Double $lr.report.success)
            Add-Metric 'mijia_evidence_report_failed' '' (To-Double $lr.report.failed)
            Add-Metric 'mijia_evidence_report_skipped' '' (To-Double $lr.report.skipped)
            Add-Metric 'mijia_evidence_report_retries' '' (To-Double $lr.report.retries)
        }
    }

    $outPath = Join-Path $TextfileDir $OutFile
    $tmp = $outPath + '.tmp'
    $utf8 = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($tmp, (($lines -join "`n") + "`n"), $utf8)
    Move-Item -LiteralPath $tmp -Destination $outPath -Force
    Write-Host ('emit-metrics: wrote ' + $outPath)
    exit 0
}
catch {
    Write-Err $_.Exception.Message
    exit 1
}
