<#
selftest.ps1 - offline mock self-test for run-once.ps1 / emit-metrics.ps1.
ASCII-only, PowerShell 5.1 compatible. NEVER touches the real camera, the real
cloud API, P2P, or the real session file: every case runs in a throw-away root
under $env:TEMP with mock events-export / evidence-agent binaries compiled from
the embedded C# source below (csc.exe from .NET Framework 4.x).

Coverage (see README.md section "Verification"):
  * AST parse (0 errors) and ASCII-only checks for run-once.ps1 / emit-metrics.ps1
  * script DEFAULTS without -OutDir/-LogDir/-StateDir: OutDir resolves to
    probe\cs2\evidence-run (formal evidence dir, outside deploy), LogDir/StateDir
    stay under probe\cs2\deploy, a pre-existing out dir outside deploy is not
    re-ACLed itself, and an incidents\* archive tree is never used as evidence
  * refused -OutDir values (retired probe\cs2\deploy\evidence-run, anything under
    probe\cs2\incidents, including ..-normalised forms): exit 2 before any dir,
    log, state or child process is created
  * explicit -OutDir / -LogDir / -StateDir overrides are honoured (they were
    silently discarded by script-scope resets at the top of run-once.ps1)
  * all-success, all-skipped, partial failure (agent exit 1), failed>0 with agent
    exit 0, empty report, agent exit 2, events-export failure, missing binary,
    invalid/missing run-report, archive-only run-report (runs\<id>\), row/count
    mismatch, zero-event window, zero events with -RunAgentOnEmptyEvents,
    zero report while events.json had events
  * captured-events.json is informational only: the agent is still invoked and a
    later failure is not turned into NO_NEW_EVENTS
  * session_file resolution from config xiaomi.session_file (relative to root,
    quoted + inline comment, missing file, key absent -> degraded, missing config)
  * Windows ACL hardening on temp dirs (protected DACL, only Administrators +
    SYSTEM + current user; parent dir / session file ACL untouched; idempotent)
  * emit-metrics.ps1 Prometheus textfile validity and success/zero-event/failure
    semantics, including legacy last-success.json not counted as success

Usage: powershell -NoProfile -ExecutionPolicy Bypass -File probe\cs2\deploy\selftest.ps1
       (add -KeepTemp to keep the temporary root for inspection)
Exit: 0 all assertions passed, 1 assertion/compile failure, 2 setup error.
#>
[CmdletBinding()]
param(
    [switch]$KeepTemp
)

$ErrorActionPreference = 'Stop'
$script:Pass = 0
$script:Fail = 0
$script:FailList = New-Object System.Collections.ArrayList
$script:RealDeployDir = $PSScriptRoot
$script:RealCs2Dir = Split-Path -Parent $PSScriptRoot
$script:RealFormalDir = Join-Path $script:RealCs2Dir 'evidence-run'
$script:RealIncidentsDir = Join-Path $script:RealCs2Dir 'incidents'
$script:RunOncePath = Join-Path $PSScriptRoot 'run-once.ps1'
$script:EmitPath = Join-Path $PSScriptRoot 'emit-metrics.ps1'
$script:TempDir = Join-Path $env:TEMP ('mijia-selftest-' + [guid]::NewGuid().ToString('N'))
$script:MockExe = Join-Path $script:TempDir 'mock.exe'
$script:ScenarioFile = Join-Path $script:TempDir 'scenario.ini'
$script:UserSid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value

function Assert-True {
    param([bool]$Condition, [string]$Name)
    if ($Condition) { $script:Pass++; Write-Host ('PASS: ' + $Name) }
    else { $script:Fail++; [void]$script:FailList.Add($Name); Write-Host ('FAIL: ' + $Name) }
}
function Assert-Equal {
    param($Expected, $Actual, [string]$Name)
    $ok = $false
    if ($null -eq $Expected -and $null -eq $Actual) { $ok = $true }
    elseif ($null -ne $Expected -and $null -ne $Actual) { $ok = ([string]$Expected -eq [string]$Actual) }
    Assert-True $ok ($Name + ' [expected=' + [string]$Expected + ' actual=' + [string]$Actual + ']')
}
function Read-JsonFile {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return $null }
    try { return ((Get-Content -LiteralPath $Path -Raw -Encoding UTF8) | ConvertFrom-Json) } catch { return $null }
}
function New-CaseRoot {
    param([string]$Name)
    $case = Join-Path $script:TempDir $Name
    $root = Join-Path $case 'root'
    foreach ($d in @('probe\bin', 'probe\g1\data', 'probe\cs2\deploy', 'probe\custom', '.tools\ffbin\node_modules\@ffmpeg-installer\win32-x64', '.tools\ffbin\node_modules\@ffprobe-installer\win32-x64')) {
        New-Item -ItemType Directory -Path (Join-Path $root $d) -Force | Out-Null
    }
    foreach ($n in @('events-export.exe', 'evidence-agent.exe', 'sdprobe.exe', 'clip-validate.exe')) {
        Copy-Item -LiteralPath $script:MockExe -Destination (Join-Path $root ('probe\bin\' + $n)) -Force
    }
    Set-Content -LiteralPath (Join-Path $root '.tools\ffbin\node_modules\@ffmpeg-installer\win32-x64\ffmpeg.exe') -Value 'mock' -Encoding ASCII
    Set-Content -LiteralPath (Join-Path $root '.tools\ffbin\node_modules\@ffprobe-installer\win32-x64\ffprobe.exe') -Value 'mock' -Encoding ASCII
    Set-Content -LiteralPath (Join-Path $root 'probe\custom\session.json') -Value '{"mock":"not-a-real-session"}' -Encoding ASCII
    Set-Content -LiteralPath (Join-Path $root 'probe\g1\camwatch-g1.yaml') -Encoding ASCII -Value @(
        'poll_interval: 5'
        'devices:'
        '  - did: mock'
        '    model: mock'
        '    region: cn'
        'xiaomi:'
        '  sid: mock-sid'
        '  session_file: ./probe/custom/session.json'
        'clip:'
        '  out_dir: mock')
    return $root
}
function Set-Scenario {
    param([string[]]$Lines)
    Set-Content -LiteralPath $script:ScenarioFile -Value $Lines -Encoding ASCII
}
function Get-MarkerPath {
    param([string]$Name)
    $dir = Join-Path $script:TempDir 'markers'
    if (-not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Path $dir -Force | Out-Null }
    return (Join-Path $dir ($Name + '.txt'))
}
function Reset-Marker {
    param([string]$Path)
    if (Test-Path -LiteralPath $Path) { Remove-Item -LiteralPath $Path -Force }
}
function Get-MarkerLines {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return @() }
    return @(Get-Content -LiteralPath $Path -Encoding UTF8 | ForEach-Object { [string]$_ })
}
function Invoke-RunOnce {
    param([string]$Root, [string[]]$ExtraArgs = @())
    # Safety: pin EVERY path under the throw-away root explicitly (not only -Root),
    # so a -Root binding regression can never make a mock case touch the real repo.
    $base = @(
        '-Root', $Root,
        '-BinDir', (Join-Path $Root 'probe\bin'),
        '-Config', (Join-Path $Root 'probe\g1\camwatch-g1.yaml'),
        '-EventsJson', (Join-Path $Root 'probe\cs2\events.json'),
        '-OutDir', (Join-Path $Root 'probe\cs2\evidence-run'),
        '-LogDir', (Join-Path $Root 'probe\cs2\deploy\logs'),
        '-StateDir', (Join-Path $Root 'probe\cs2\deploy\state')
    )
    $pinned = @()
    for ($i = 0; $i -lt $base.Count; $i += 2) {
        if ($ExtraArgs -notcontains $base[$i]) { $pinned += $base[$i]; $pinned += $base[$i + 1] }
    }
    $a = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $script:RunOncePath) + $pinned + $ExtraArgs
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try { & powershell.exe @a 2>&1 | Out-Null; $code = $LASTEXITCODE } finally { $ErrorActionPreference = $prev }
    return [int]$code
}
function Invoke-RunOnceDefaults {
    param([string]$Root, [string[]]$ExtraArgs = @())
    # Safety: run a COPY of run-once.ps1 placed inside the throw-away root, with
    # NO path arguments, so every default (Root, OutDir, LogDir, StateDir,
    # BinDir, Config, EventsJson) is exercised and any PSScriptRoot-derived
    # default still lands under %TEMP% (never in the real repository).
    $copy = Join-Path $Root 'probe\cs2\deploy\run-once.ps1'
    Copy-Item -LiteralPath $script:RunOncePath -Destination $copy -Force
    $a = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $copy) + $ExtraArgs
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try { & powershell.exe @a 2>&1 | Out-Null; $code = $LASTEXITCODE } finally { $ErrorActionPreference = $prev }
    return [int]$code
}
function Get-TreeSnapshot {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return '<missing>' }
    return (@(Get-ChildItem -LiteralPath $Path -Recurse -Force -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName + '|' + $_.Length + '|' + $_.LastWriteTimeUtc.Ticks }) -join "`n")
}
function Get-RealGuardSnapshot {
    return (@($script:RealDeployDir, $script:RealFormalDir, $script:RealIncidentsDir) | ForEach-Object { $_ + '#' + (Get-TreeSnapshot $_) }) -join "`n###`n"
}
function Get-LatestLogPath {
    param([string]$Root)
    $dir = Join-Path $Root 'probe\cs2\deploy\logs'
    if (-not (Test-Path -LiteralPath $dir)) { return '' }
    $f = @(Get-ChildItem -LiteralPath $dir -Filter 'run-*.log' -File -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending)
    if ($f.Count -eq 0) { return '' }
    return [string]$f[0].FullName
}
function Get-LatestLog {
    param([string]$Root)
    $p = Get-LatestLogPath $Root
    if (-not $p) { return '' }
    return (Get-Content -LiteralPath $p -Raw -Encoding UTF8 -ErrorAction SilentlyContinue)
}
function Get-StateFile {
    param([string]$Root, [string]$Name)
    return (Join-Path $Root ('probe\cs2\deploy\state\' + $Name))
}
function Get-AclIdentityList {
    param([string]$Path)
    $acl = Get-Acl -LiteralPath $Path
    $ids = @()
    foreach ($r in $acl.Access) {
        try { $ids += $r.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value } catch { $ids += [string]$r.IdentityReference }
    }
    return (($ids | Sort-Object -Unique) -join ',')
}
function Test-RestrictedAcl {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return $false }
    try { $acl = Get-Acl -LiteralPath $Path } catch { return $false }
    if (-not $acl.AreAccessRulesProtected) { return $false }
    $allowed = @('S-1-5-32-544', 'S-1-5-18', $script:UserSid)
    foreach ($r in $acl.Access) {
        $id = ''
        try { $id = $r.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value } catch { return $false }
        if ($allowed -notcontains $id) { return $false }
    }
    return $true
}

# ---------------------------------------------------------------------------
# Embedded C# mock. Role = exe file name (events-export / evidence-agent /
# sdprobe / clip-validate). Behaviour comes from the scenario .ini file named
# by env MIJIA_MOCK_SCENARIO; evidence-agent writes a run-report shaped like
# the real one. No network, no P2P, no real session content.
# ---------------------------------------------------------------------------
$mockSource = @'
using System;
using System.Collections.Generic;
using System.Globalization;
using System.IO;
using System.Text;

static class Mock
{
    static Dictionary<string, string> cfg = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);

    static string Get(string k, string d)
    {
        string v;
        if (cfg.TryGetValue(k, out v)) return v;
        return d;
    }
    static bool GetBool(string k, bool d)
    {
        string v = Get(k, "");
        if (v == "") return d;
        return v == "1" || v.Equals("true", StringComparison.OrdinalIgnoreCase);
    }
    static int GetInt(string k, int d)
    {
        string v = Get(k, "");
        int x;
        if (int.TryParse(v, NumberStyles.Integer, CultureInfo.InvariantCulture, out x)) return x;
        return d;
    }
    static string Arg(string[] a, string name)
    {
        for (int i = 0; i + 1 < a.Length; i++) if (a[i] == name) return a[i + 1];
        return null;
    }
    static void Mark(string label)
    {
        string p = Get("marker", "");
        if (p == "") return;
        string dir = Path.GetDirectoryName(p);
        if (!string.IsNullOrEmpty(dir)) Directory.CreateDirectory(dir);
        File.AppendAllText(p, label + "\n");
    }
    static string Q(string s)
    {
        return "\"" + s.Replace("\\", "\\\\").Replace("\"", "\\\"").Replace("\n", "\\n") + "\"";
    }
    static string Row(string id, string status, string err)
    {
        return "{\"event_id\":" + Q(id) + ",\"type\":\"motion\",\"event_unix\":1700000000,\"clip_start\":1700000000,\"status\":" + Q(status) + ",\"attempts\":1,\"file\":\"\",\"manifest\":\"\",\"error\":" + Q(err) + "}";
    }
    static int Main(string[] args)
    {
        string scen = Environment.GetEnvironmentVariable("MIJIA_MOCK_SCENARIO");
        if (scen != null && File.Exists(scen))
        {
            foreach (string ln in File.ReadAllLines(scen))
            {
                string l = ln.Trim();
                if (l == "" || l.StartsWith("#")) continue;
                int eq = l.IndexOf('=');
                if (eq <= 0) continue;
                cfg[l.Substring(0, eq).Trim()] = l.Substring(eq + 1).Trim();
            }
        }
        string role = Path.GetFileNameWithoutExtension(System.Reflection.Assembly.GetExecutingAssembly().Location).ToLowerInvariant();
        if (role == "events-export") return RunExport(args);
        if (role == "evidence-agent") return RunAgent(args);
        Mark(role);
        if (role == "sdprobe") return GetInt("sdprobe.exit", 0);
        if (role == "clip-validate") return GetInt("validate.exit", 0);
        return 0;
    }
    static int RunExport(string[] args)
    {
        Mark("events-export");
        string outp = Arg(args, "-out");
        bool badjson = GetBool("export.badjson", false);
        bool write = GetBool("export.write", true);
        int n = GetInt("export.events", 0);
        if (outp != null && write)
        {
            string dir = Path.GetDirectoryName(outp);
            if (!string.IsNullOrEmpty(dir)) Directory.CreateDirectory(dir);
            if (badjson) File.WriteAllText(outp, "{ this is not json");
            else
            {
                StringBuilder sb = new StringBuilder();
                sb.Append("{\"fetched_at\":\"2026-01-01T00:00:00Z\",\"device\":{\"did\":\"mock-did\",\"model\":\"mock\",\"region\":\"cn\"},\"window_hours\":72,\"events\":[");
                for (int i = 0; i < n; i++)
                {
                    if (i > 0) sb.Append(",");
                    sb.Append("{\"event_id\":\"evt-" + (i + 1).ToString(CultureInfo.InvariantCulture) + "\",\"type\":\"motion\",\"unix\":" + (1700000000 + i * 100).ToString(CultureInfo.InvariantCulture) + ",\"time\":\"2026-01-01T00:00:00Z\",\"file_id\":\"f" + i.ToString(CultureInfo.InvariantCulture) + "\"}");
                }
                sb.Append("]}");
                File.WriteAllText(outp, sb.ToString());
            }
        }
        return GetInt("export.exit", 0);
    }
    static int RunAgent(string[] args)
    {
        Mark("evidence-agent");
        string outp = Arg(args, "-out");
        string evp = Arg(args, "-events");
        int evCount = 0;
        if (evp != null && File.Exists(evp))
        {
            string txt = File.ReadAllText(evp);
            int idx = 0;
            while ((idx = txt.IndexOf("\"event_id\"", idx, StringComparison.Ordinal)) >= 0) { evCount++; idx += 10; }
        }
        if (outp == null) return 2;
        Directory.CreateDirectory(outp);
        string mode = Get("agent.report", "success_all");
        int n = GetInt("agent.events_total", evCount);
        if (GetBool("agent.artifacts", false))
        {
            string[] subs = new string[] { "clips", "manifests", "quarantine", "index", "staging", "reports" };
            foreach (string s in subs) Directory.CreateDirectory(Path.Combine(outp, s));
            File.WriteAllText(Path.Combine(outp, Path.Combine("clips", "mock-clip.mp4")), "MOCKCLIP");
            File.WriteAllText(Path.Combine(outp, Path.Combine("manifests", "evt-1_1700000000.json")), "{}");
            if (GetBool("agent.quarantine", false)) File.WriteAllText(Path.Combine(outp, Path.Combine("quarantine", "evt-x_1700000000_attempt-1.mp4")), "BAD");
        }
        string runId = "mockrun-001";
        if (mode == "missing") return GetInt("agent.exit", 0);
        string target = Path.Combine(outp, "run-report.json");
        if (mode == "archive_only")
        {
            string rd = Path.Combine(outp, "runs");
            rd = Path.Combine(rd, runId);
            Directory.CreateDirectory(rd);
            target = Path.Combine(rd, "run-report.json");
        }
        if (mode == "invalid_json")
        {
            File.WriteAllText(target, "{ broken json !!");
            return GetInt("agent.exit", 0);
        }
        int success = 0, skipped = 0, failed = 0;
        List<string> rows = new List<string>();
        if (mode == "success_all" || mode == "archive_only")
        {
            success = n;
            for (int i = 0; i < n; i++) rows.Add(Row("evt-" + (i + 1).ToString(CultureInfo.InvariantCulture), "success", ""));
        }
        else if (mode == "skip_all")
        {
            skipped = n;
            for (int i = 0; i < n; i++) rows.Add(Row("evt-" + (i + 1).ToString(CultureInfo.InvariantCulture), "skipped", ""));
        }
        else if (mode == "partial_failed" || mode == "failed_gt0_exit0")
        {
            if (n >= 1) { success = n - 1; failed = 1; }
            for (int i = 0; i < n; i++)
            {
                if (i == n - 1) rows.Add(Row("evt-" + (i + 1).ToString(CultureInfo.InvariantCulture), "failed", "mock failure"));
                else rows.Add(Row("evt-" + (i + 1).ToString(CultureInfo.InvariantCulture), "success", ""));
            }
        }
        else if (mode == "empty_report")
        {
            success = 0; skipped = 0; failed = 0; rows.Clear();
        }
        else if (mode == "zero_events")
        {
            n = 0; success = 0; skipped = 0; failed = 0; rows.Clear();
        }
        else if (mode == "rows_mismatch")
        {
            n = 2; success = 2; failed = 0; skipped = 0;
            rows.Add(Row("evt-1", "success", ""));
            rows.Add(Row("evt-2", "failed", "mock row failure"));
        }
        else if (mode == "counts_mismatch")
        {
            success = n; skipped = 1; failed = 0;
            for (int i = 0; i < n; i++) rows.Add(Row("evt-" + (i + 1).ToString(CultureInfo.InvariantCulture), "success", ""));
        }
        StringBuilder sb = new StringBuilder();
        sb.Append("{\"run_id\":" + Q(runId) + ",\"started_at\":\"2026-01-01T00:00:00Z\",\"finished_at\":\"2026-01-01T00:00:01Z\",\"device\":{\"did\":\"mock-did\",\"model\":\"mock\",\"region\":\"cn\"},");
        sb.Append("\"events_total\":" + n.ToString(CultureInfo.InvariantCulture) + ",\"success\":" + success.ToString(CultureInfo.InvariantCulture) + ",\"failed\":" + failed.ToString(CultureInfo.InvariantCulture) + ",\"skipped\":" + skipped.ToString(CultureInfo.InvariantCulture) + ",\"retries\":0,\"results\":[");
        sb.Append(string.Join(",", rows.ToArray()));
        sb.Append("]}");
        File.WriteAllText(target, sb.ToString());
        return GetInt("agent.exit", 0);
    }
}
'@

# ---------------------------------------------------------------------------
# Prometheus textfile validation (syntax-level; no Prometheus server here)
# ---------------------------------------------------------------------------
function Test-PromText {
    param([string]$Content)
    if ([string]::IsNullOrWhiteSpace($Content)) { return 'empty output' }
    $text = $Content -replace "`r", ''
    $lines = @($text -split "`n")
    $types = @{}
    $helps = @{}
    $reSample = '^[a-zA-Z_:][a-zA-Z0-9_:]*(\{([a-zA-Z_][a-zA-Z0-9_]*="[a-zA-Z0-9_]*")(,[a-zA-Z_][a-zA-Z0-9_]*="[a-zA-Z0-9_]*")*\})? -?([0-9]+(\.[0-9]+)?|\.[0-9]+)([eE][+-]?[0-9]+)?$'
    foreach ($ln in $lines) {
        if ($ln -eq '') { continue }
        if ($ln.StartsWith('#')) {
            if ($ln -match '^# TYPE ([a-zA-Z_:][a-zA-Z0-9_:]*) (gauge|counter)$') {
                $n1 = $matches[1]
                if ($types.ContainsKey($n1)) { return ('duplicate TYPE for ' + $n1) }
                $types[$n1] = $true
                continue
            }
            if ($ln -match '^# HELP ([a-zA-Z_:][a-zA-Z0-9_:]*) .+$') {
                $n2 = $matches[1]
                if ($helps.ContainsKey($n2)) { return ('duplicate HELP for ' + $n2) }
                $helps[$n2] = $true
                continue
            }
            return ('bad comment line: ' + $ln)
        }
        if ($ln -notmatch $reSample) { return ('bad sample line: ' + $ln) }
        $name = ($ln -split '[ {]')[0]
        if (-not $types.ContainsKey($name)) { return ('TYPE missing for ' + $name) }
        if ($ln -cmatch ' (NaN|\+Inf|-Inf)$') { return ('non-finite value: ' + $ln) }
    }
    if ($types.Count -eq 0) { return 'no TYPE lines' }
    return ''
}
function Invoke-Emit {
    param([string]$StateDir, [string]$TextDir)
    $a = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $script:EmitPath, '-StateDir', $StateDir, '-TextfileDir', $TextDir)
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try { $out = @(& powershell.exe @a 2>&1 | ForEach-Object { [string]$_ }); $code = $LASTEXITCODE } finally { $ErrorActionPreference = $prev }
    $content = ''
    $p = Join-Path $TextDir 'mijia_evidence.prom'
    if (Test-Path -LiteralPath $p) { $content = Get-Content -LiteralPath $p -Raw -Encoding UTF8 }
    return @{ Code = [int]$code; Output = ($out -join "`n"); Content = [string]$content }
}
function Test-MetricLine {
    param([string]$Content, [string]$Prefix, [string]$Name)
    foreach ($ln in ($Content -split "`n")) {
        if ($ln.StartsWith($Prefix)) {
            Assert-True $true $Name
            return $ln
        }
    }
    Assert-True $false $Name
    return ''
}

try {
    Write-Host ('selftest temp root: ' + $script:TempDir)
    New-Item -ItemType Directory -Path $script:TempDir -Force | Out-Null
    # Safety: every mock case must run under the throw-away %TEMP% root.
    Assert-True ([System.IO.Path]::GetFullPath($script:TempDir).StartsWith([System.IO.Path]::GetFullPath($env:TEMP), [System.StringComparison]::OrdinalIgnoreCase)) 'setup: temp root is under %TEMP%'
    Assert-True (-not [System.IO.Path]::GetFullPath($script:TempDir).StartsWith([System.IO.Path]::GetFullPath($script:RealCs2Dir), [System.StringComparison]::OrdinalIgnoreCase)) 'setup: temp root is outside the real probe\cs2 tree'
    # Guard: real deploy, formal evidence-run and incidents trees must not change
    # during the self-test (read-only listing; nothing is written there).
    $realBefore = Get-RealGuardSnapshot

    # ---- 0. static checks (AST + ASCII) -----------------------------------
    foreach ($f in @($script:RunOncePath, $script:EmitPath)) {
        $tokens = $null
        $errs = $null
        [void][System.Management.Automation.Language.Parser]::ParseFile($f, [ref]$tokens, [ref]$errs)
        Assert-Equal 0 @($errs).Count ('AST parse errors = 0: ' + (Split-Path -Leaf $f))
        $bytes = [System.IO.File]::ReadAllBytes($f)
        $nonAscii = @($bytes | Where-Object { $_ -gt 127 }).Count
        Assert-Equal 0 $nonAscii ('ASCII-only: ' + (Split-Path -Leaf $f))
    }

    # ---- 1. compile mock ---------------------------------------------------
    $csc = Join-Path $env:WINDIR 'Microsoft.NET\Framework64\v4.0.30319\csc.exe'
    if (-not (Test-Path -LiteralPath $csc)) { $csc = Join-Path $env:WINDIR 'Microsoft.NET\Framework\v4.0.30319\csc.exe' }
    if (-not (Test-Path -LiteralPath $csc)) { Write-Host 'ERROR: csc.exe (dotnet 4.x) not found'; exit 2 }
    $mockCs = Join-Path $script:TempDir 'mock.cs'
    Set-Content -LiteralPath $mockCs -Value $mockSource -Encoding ASCII
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $cscOut = @(& $csc /nologo /target:exe ('/out:' + $script:MockExe) $mockCs 2>&1 | ForEach-Object { [string]$_ })
    $cscCode = $LASTEXITCODE
    $ErrorActionPreference = $prev
    if ($cscCode -ne 0 -or -not (Test-Path -LiteralPath $script:MockExe)) {
        Write-Host ('ERROR: mock compile failed: ' + ($cscOut -join ' '))
        exit 2
    }
    $env:MIJIA_MOCK_SCENARIO = $script:ScenarioFile

    # ==== CASE: script defaults (no arguments at all) ========================
    $m = Get-MarkerPath 'defaults'
    Reset-Marker $m
    $root = New-CaseRoot 'c00-defaults'
    $dfltOut = Join-Path $root 'probe\cs2\evidence-run'
    $dfltOutFull = [System.IO.Path]::GetFullPath($dfltOut)
    $legacyOut = Join-Path $root 'probe\cs2\deploy\evidence-run'
    New-Item -ItemType Directory -Path $dfltOut -Force | Out-Null
    $dfltOutAclBefore = Get-AclIdentityList $dfltOut
    $decoyDir = Join-Path $root 'probe\cs2\incidents\20261229-fixture\evidence-run\clips'
    New-Item -ItemType Directory -Path $decoyDir -Force | Out-Null
    $decoyClip = Join-Path $decoyDir 'decoy.mp4'
    Set-Content -LiteralPath $decoyClip -Value 'DECOY' -Encoding ASCII -NoNewline
    Set-Scenario @('export.events=2', 'export.exit=0', 'agent.report=success_all', 'agent.exit=0', 'agent.artifacts=true', ('marker=' + $m))
    $code = Invoke-RunOnceDefaults -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $log = Get-LatestLog $root
    Assert-Equal 0 $code 'defaults: wrapper exit 0'
    Assert-Equal 'success' $lr.status 'defaults: status success'
    Assert-True ($log -match ('root=' + [regex]::Escape($root))) 'defaults: default Root derived from the temp copy'
    Assert-Equal $dfltOutFull ([string]$lr.out_dir) 'defaults: OutDir defaults to probe\cs2\evidence-run (formal evidence dir)'
    Assert-True (Test-Path -LiteralPath (Join-Path $dfltOut 'run-report.json')) 'defaults: agent report landed in default formal out dir'
    Assert-True (-not (Test-Path -LiteralPath $legacyOut)) 'defaults: legacy probe\cs2\deploy\evidence-run NOT created'
    $lp = Get-LatestLogPath $root
    Assert-True (($lp -ne '') -and $lp.StartsWith([System.IO.Path]::GetFullPath((Join-Path $root 'probe\cs2\deploy\logs')) + '\', [System.StringComparison]::OrdinalIgnoreCase)) 'defaults: LogDir still probe\cs2\deploy\logs'
    Assert-True (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json')) 'defaults: StateDir still probe\cs2\deploy\state'
    Assert-True ($log -match ('run-once finished status=success exit=0 out_dir=' + [regex]::Escape($dfltOutFull))) 'defaults: log records default out_dir'
    Assert-True ((Get-Content -LiteralPath $decoyClip -Raw -Encoding UTF8) -eq 'DECOY') 'defaults: incidents decoy clip untouched'
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $root 'probe\cs2\incidents\20261229-fixture\evidence-run\run-report.json'))) 'defaults: incidents tree not used as evidence output'
    if ((Get-Command icacls.exe -ErrorAction SilentlyContinue)) {
        Assert-True ($log -match 'ACL_SKIP dir itself not modified') 'ACL: pre-existing default out dir outside deploy is not re-ACLed itself'
        Assert-Equal $dfltOutAclBefore (Get-AclIdentityList $dfltOut) 'ACL: pre-existing default out dir ACL list unchanged'
        Assert-True (Test-RestrictedAcl (Join-Path $dfltOut 'clips')) 'ACL: default out dir clips subdir hardened'
        Assert-True (Test-RestrictedAcl (Join-Path $dfltOut 'clips\mock-clip.mp4')) 'ACL: default out dir clip file hardened'
        Assert-True (Test-RestrictedAcl (Join-Path $dfltOut 'run-report.json')) 'ACL: default out dir run-report hardened'
        Assert-True ($log -notmatch 'ACL_HARDEN_FAILED') 'ACL: defaults run has no hardening failures'
    }
    $code2 = Invoke-RunOnceDefaults -Root $root -ExtraArgs @('-PreflightOnly')
    $log2 = Get-LatestLog $root
    Assert-Equal 0 $code2 'defaults: second -PreflightOnly run exit 0'
    Assert-True ($log2 -match 'PREFLIGHT ONLY requested') 'defaults: PreflightOnly logged'
    Assert-True ($log2 -match 'ACL_SKIP dir itself not modified') 'ACL: pre-existing out dir still skipped on later run'
    Assert-True ($log2 -notmatch 'ACL_HARDEN_FAILED') 'ACL: second defaults run has no hardening failures'
    Assert-Equal 1 @(Get-MarkerLines $m | Where-Object { $_ -eq 'evidence-agent' }).Count 'defaults: PreflightOnly did not invoke evidence-agent again'

    # ==== CASE: refused -OutDir (retired deploy\evidence-run / incidents) ====
    $m = Get-MarkerPath 'refuse-outdir'
    Reset-Marker $m
    Set-Scenario @('export.events=2', 'export.exit=0', 'agent.report=success_all', 'agent.exit=0', ('marker=' + $m))
    $root = New-CaseRoot 'c00b-refuse-legacy'
    $legacyOut = Join-Path $root 'probe\cs2\deploy\evidence-run'
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-OutDir', $legacyOut)
    Assert-Equal 2 $code 'refuse legacy outdir: wrapper exit 2'
    Assert-True (-not (Test-Path -LiteralPath $legacyOut)) 'refuse legacy outdir: directory not created'
    Assert-True (@(Get-MarkerLines $m).Count -eq 0) 'refuse legacy outdir: no child process invoked'
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $root 'probe\cs2\deploy\logs'))) 'refuse legacy outdir: no log dir created'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-run.json'))) 'refuse legacy outdir: no state written'

    $root = New-CaseRoot 'c00c-refuse-incidents'
    $badOut = Join-Path $root 'probe\cs2\incidents\20261229-fixture\evidence-run'
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-OutDir', $badOut)
    Assert-Equal 2 $code 'refuse incidents outdir: wrapper exit 2'
    Assert-True (-not (Test-Path -LiteralPath $badOut)) 'refuse incidents outdir: directory not created'
    Assert-True (@(Get-MarkerLines $m).Count -eq 0) 'refuse incidents outdir: no child process invoked'
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $root 'probe\cs2\deploy\logs'))) 'refuse incidents outdir: no log dir created'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-run.json'))) 'refuse incidents outdir: no state written'

    $root = New-CaseRoot 'c00d-refuse-dotdot'
    $dotOut = Join-Path $root 'probe\cs2\evidence-run\..\incidents\evil'
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-OutDir', $dotOut)
    Assert-Equal 2 $code 'refuse ..-normalised incidents outdir: wrapper exit 2'
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $root 'probe\cs2\incidents'))) 'refuse ..-normalised incidents outdir: nothing created'
    Assert-True (@(Get-MarkerLines $m).Count -eq 0) 'refuse ..-normalised incidents outdir: no child process invoked'

    # ==== CASE: explicit -OutDir/-LogDir/-StateDir overrides are honoured =====
    $m = Get-MarkerPath 'overrides'
    Reset-Marker $m
    $root = New-CaseRoot 'c00e-overrides'
    $ovOut = Join-Path $root 'probe\cs2\custom-evidence'
    $ovLogs = Join-Path $root 'probe\cs2\custom-logs'
    $ovState = Join-Path $root 'probe\cs2\custom-state'
    Set-Scenario @('export.events=1', 'export.exit=0', 'agent.report=success_all', 'agent.exit=0', 'agent.artifacts=true', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-OutDir', $ovOut, '-LogDir', $ovLogs, '-StateDir', $ovState)
    $lr = Read-JsonFile (Join-Path $ovState 'last-run.json')
    Assert-Equal 0 $code 'overrides: wrapper exit 0'
    Assert-Equal 'success' $lr.status 'overrides: status success'
    Assert-Equal ([System.IO.Path]::GetFullPath($ovOut)) ([string]$lr.out_dir) 'overrides: -OutDir honoured (not reset to default)'
    Assert-True (Test-Path -LiteralPath (Join-Path $ovOut 'run-report.json')) 'overrides: agent report in custom out dir'
    Assert-True (Test-Path -LiteralPath (Join-Path $ovState 'last-success.json')) 'overrides: state written to custom StateDir'
    Assert-True (@(Get-ChildItem -LiteralPath $ovLogs -Filter 'run-*.log' -File -ErrorAction SilentlyContinue).Count -eq 1) 'overrides: run log written to custom LogDir'
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $root 'probe\cs2\evidence-run'))) 'overrides: default formal out dir not created when -OutDir overridden'
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $root 'probe\cs2\deploy\state'))) 'overrides: default StateDir not written when -StateDir overridden'

    # ==== CASE: success (all success) + ACL hardening =======================
    $m = Get-MarkerPath 'success'
    Reset-Marker $m
    $root = New-CaseRoot 'c01-success'
    $deployDir = Join-Path $root 'probe\cs2\deploy'
    $parentAclBefore = Get-AclIdentityList $deployDir
    $cfgAclBefore = Get-AclIdentityList (Join-Path $root 'probe\g1\camwatch-g1.yaml')
    $sessAclBefore = Get-AclIdentityList (Join-Path $root 'probe\custom\session.json')
    Set-Scenario @('export.events=2', 'export.exit=0', 'agent.report=success_all', 'agent.exit=0', 'agent.artifacts=true', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $stateDir = Get-StateFile $root ''
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    Assert-Equal 0 $code 'success: wrapper exit 0'
    Assert-Equal 'success' $lr.status 'success: status'
    Assert-Equal 2 $lr.report.success 'success: report.success=2'
    Assert-Equal 0 $lr.report.failed 'success: report.failed=0'
    Assert-True ([bool]$lr.report_consistent) 'success: report_consistent true'
    Assert-True (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json')) 'success: last-success.json written'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-failure.json'))) 'success: no last-failure.json'
    $ls = Read-JsonFile (Get-StateFile $root 'last-success.json')
    Assert-Equal 'strict' $ls.verification 'success: last-success verification=strict'
    Assert-Equal 2 $ls.events_total 'success: last-success events_total=2'
    Assert-Equal 0 $ls.failed 'success: last-success failed=0'
    Assert-Equal 2 $ls.success 'success: last-success success=2'
    Assert-True ((@(Get-MarkerLines $m) -contains 'evidence-agent')) 'success: agent invoked once'
    Copy-Item -LiteralPath (Join-Path $deployDir 'state') -Destination (Join-Path $script:TempDir 'c01-state-copy') -Recurse -Force
    $log = Get-LatestLog $root
    Assert-True ($log -match ('root=' + [regex]::Escape($root))) 'success: wrapper ran against the throw-away temp root'
    Assert-True ($log -match 'EVIDENCE_VERIFIED') 'success: log has EVIDENCE_VERIFIED'
    # ACL assertions
    if ((Get-Command icacls.exe -ErrorAction SilentlyContinue)) {
        Assert-True (Test-RestrictedAcl (Join-Path $deployDir 'logs')) 'ACL: logs dir protected + only allowed principals'
        Assert-True (Test-RestrictedAcl (Join-Path $deployDir 'state')) 'ACL: state dir protected + only allowed principals'
        Assert-True (Test-RestrictedAcl (Join-Path $root 'probe\cs2\evidence-run')) 'ACL: default evidence-run dir (created by this run) protected + only allowed principals'
        Assert-True (Test-RestrictedAcl (Join-Path $root 'probe\cs2\evidence-run\clips')) 'ACL: evidence-run\clips dir protected + only allowed principals'
        Assert-True (Test-RestrictedAcl (Join-Path $root 'probe\cs2\evidence-run\clips\mock-clip.mp4')) 'ACL: clip file restricted'
        Assert-True (Test-RestrictedAcl (Get-StateFile $root 'last-run.json')) 'ACL: last-run.json restricted'
        Assert-True (Test-RestrictedAcl (Get-StateFile $root 'last-success.json')) 'ACL: last-success.json restricted'
        Assert-True (Test-RestrictedAcl (Join-Path $root 'probe\cs2\evidence-run\run-report.json')) 'ACL: run-report.json restricted'
        $logFile = Get-LatestLogPath $root
        Assert-True (($logFile -ne '') -and (Test-RestrictedAcl $logFile)) 'ACL: run log restricted'
        Assert-Equal $parentAclBefore (Get-AclIdentityList $deployDir) 'ACL: parent deploy dir ACL unchanged'
        Assert-Equal $cfgAclBefore (Get-AclIdentityList (Join-Path $root 'probe\g1\camwatch-g1.yaml')) 'ACL: camwatch config ACL unchanged'
        Assert-Equal $sessAclBefore (Get-AclIdentityList (Join-Path $root 'probe\custom\session.json')) 'ACL: mock session file ACL unchanged'
        Assert-True ($log -notmatch 'ACL_HARDEN_FAILED') 'ACL: no hardening failures in log'
        Assert-True ($log -match 'ACL_PASS') 'ACL: log has ACL_PASS'
        # idempotent preflight run on the now-existing dirs
        Set-Scenario @('export.events=2', 'marker=' + $m)
        $code2 = Invoke-RunOnce -Root $root -ExtraArgs @('-PreflightOnly')
        $log2 = Get-LatestLog $root
        Assert-Equal 0 $code2 'ACL: second (preflight) run exit 0'
        Assert-True ($log2 -notmatch 'ACL_HARDEN_FAILED') 'ACL: second run has no hardening failures (idempotent)'
        Assert-True (Test-RestrictedAcl (Join-Path $deployDir 'logs')) 'ACL: logs dir still restricted after second run'
        # -SkipAclHardening opt-out
        $rootSkip = New-CaseRoot 'c01b-skipacl'
        Set-Scenario @('export.events=0')
        $code3 = Invoke-RunOnce -Root $rootSkip -ExtraArgs @('-PreflightOnly', '-SkipAclHardening')
        $log3 = Get-LatestLog $rootSkip
        Assert-Equal 0 $code3 'ACL: -SkipAclHardening preflight exit 0'
        Assert-True ($log3 -match 'ACL hardening skipped') 'ACL: -SkipAclHardening logged'
    } else {
        Write-Host 'SKIP: icacls.exe not available; ACL assertions skipped'
    }

    # ==== CASE: all skipped (re-verified existing evidence counts as success) ==
    $m = Get-MarkerPath 'skip'
    Reset-Marker $m
    $root = New-CaseRoot 'c02-skip'
    Set-Scenario @('export.events=2', 'agent.report=skip_all', 'agent.exit=0', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $ls = Read-JsonFile (Get-StateFile $root 'last-success.json')
    Assert-Equal 0 $code 'skip_all: exit 0'
    Assert-Equal 'success' $lr.status 'skip_all: status success'
    Assert-Equal 2 $ls.skipped 'skip_all: last-success skipped=2'
    Assert-Equal 0 $ls.success 'skip_all: last-success success=0'
    Assert-True ((@(Get-MarkerLines $m) -contains 'evidence-agent')) 'skip_all: agent invoked'

    # ==== CASE: success then failure -> last-success retained ===============
    $m = Get-MarkerPath 'fail_after_success'
    Reset-Marker $m
    $root = New-CaseRoot 'c03-failure-after-success'
    Set-Scenario @('export.events=2', 'agent.report=success_all', 'agent.exit=0', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    Assert-Equal 0 $code 'fail_after_success: first run exit 0'
    $lsBefore = Get-Content -LiteralPath (Get-StateFile $root 'last-success.json') -Raw -Encoding UTF8
    Set-Scenario @('export.events=2', 'agent.report=partial_failed', 'agent.exit=1', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    $lsAfter = Get-Content -LiteralPath (Get-StateFile $root 'last-success.json') -Raw -Encoding UTF8
    Assert-Equal 1 $code 'partial_failed(exit1): wrapper exit 1'
    Assert-Equal 'failed' $lr.status 'partial_failed: status failed'
    Assert-Equal 1 $lr.report.failed 'partial_failed: report.failed=1'
    Assert-Equal 'agent_exit_1' $lf.reason 'partial_failed: last-failure reason=agent_exit_1'
    Assert-Equal 'failed' $lf.status 'partial_failed: last-failure status=failed'
    Assert-Equal $lsBefore $lsAfter 'partial_failed: previous last-success.json unchanged'
    Assert-True (-not [bool]$lr.report_consistent) 'partial_failed: report_consistent false'
    Assert-Equal 2 @(Get-MarkerLines $m | Where-Object { $_ -eq 'evidence-agent' }).Count 'partial_failed: agent invoked again (no captured short-circuit)'

    # ==== CASE: failed>0 but agent exit 0 -> exit 1, no last-success ========
    $root = New-CaseRoot 'c04-failed-gt0-exit0'
    Set-Scenario @('export.events=2', 'agent.report=failed_gt0_exit0', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 1 $code 'failed_gt0_exit0: wrapper exit 1'
    Assert-Equal 'failed' $lr.status 'failed_gt0_exit0: status failed'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'failed_gt0_exit0: no last-success'
    Assert-Equal 'agent_exit_0_but_failed_gt_0' $lf.reason 'failed_gt0_exit0: reason'

    # ==== CASE: empty report (events_total=2, no rows) -> exit 4, no success ==
    $root = New-CaseRoot 'c05-empty-report'
    Set-Scenario @('export.events=2', 'agent.report=empty_report', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 4 $code 'empty_report: wrapper exit 4'
    Assert-Equal 'report_inconsistent' $lr.status 'empty_report: status report_inconsistent'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'empty_report: no last-success'
    Assert-Equal 'report_counts_do_not_add_up' $lf.reason 'empty_report: reason report_counts_do_not_add_up'

    # ==== CASE: agent exit 2 (fatal) ========================================
    $m = Get-MarkerPath 'agent2'
    Reset-Marker $m
    $root = New-CaseRoot 'c06-agent-exit2'
    Set-Scenario @('export.events=2', 'agent.report=missing', 'agent.exit=2', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 2 $code 'agent exit2: wrapper exit 2'
    Assert-Equal 'agent_fatal' $lr.status 'agent exit2: status agent_fatal'
    Assert-Equal 'agent_exit_2_no_report' $lf.reason 'agent exit2: reason'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'agent exit2: no last-success'

    # ==== CASE: events-export failure =======================================
    $m = Get-MarkerPath 'exportfail'
    Reset-Marker $m
    $root = New-CaseRoot 'c07-export-fail'
    Set-Scenario @('export.events=2', 'export.exit=3', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 3 $code 'export_failed: wrapper exit 3'
    Assert-Equal 'export_failed' $lr.status 'export_failed: status'
    Assert-Equal 'events_export_exit_3' $lf.reason 'export_failed: reason'
    Assert-True (@(Get-MarkerLines $m).Count -eq 1 -and @(Get-MarkerLines $m)[0] -eq 'events-export') 'export_failed: events-export ran, agent NOT invoked'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'export_failed: no last-success'

    # ==== CASE: missing binary ==============================================
    $m = Get-MarkerPath 'missingbin'
    Reset-Marker $m
    $root = New-CaseRoot 'c08-missing-bin'
    Remove-Item -LiteralPath (Join-Path $root 'probe\bin\sdprobe.exe') -Force
    Set-Scenario @('export.events=2', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    $log = Get-LatestLog $root
    Assert-Equal 2 $code 'missing binary: wrapper exit 2'
    Assert-Equal 'preflight_failed' $lr.status 'missing binary: status preflight_failed'
    Assert-Equal 'preflight' $lf.reason 'missing binary: last-failure reason preflight'
    Assert-True ($log -match 'PREFLIGHT FAILED') 'missing binary: log has PREFLIGHT FAILED'
    Assert-True (@(Get-MarkerLines $m).Count -eq 0) 'missing binary: no child invoked'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'missing binary: no last-success'

    # ==== CASE: session_file resolution =====================================
    $root = New-CaseRoot 'c09-session'
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-PreflightOnly')
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $log = Get-LatestLog $root
    Assert-Equal 0 $code 'session: relative session_file present -> preflight ok'
    Assert-Equal 'preflight_ok' $lr.status 'session: status preflight_ok'
    Assert-Equal ([System.IO.Path]::GetFullPath((Join-Path $root 'probe\custom\session.json'))) $lr.session_file 'session: resolved relative to project root'
    Assert-True ($log -match 'session_file resolved from config xiaomi.session_file') 'session: resolution logged'
    # quoted value + inline comment
    Set-Content -LiteralPath (Join-Path $root 'probe\g1\camwatch-g1.yaml') -Encoding ASCII -Value @('poll_interval: 5', 'xiaomi:', '  session_file: "./probe/custom/session.json" # comment', 'clip:', '  out_dir: mock')
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-PreflightOnly')
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    Assert-Equal 0 $code 'session: quoted value + inline comment parsed'
    Assert-Equal ([System.IO.Path]::GetFullPath((Join-Path $root 'probe\custom\session.json'))) $lr.session_file 'session: quoted value path'
    # alternate config given with -Config; relative session path still resolves against root, not config dir
    $altCfg = Join-Path $root 'probe\g1\alt.yaml'
    Set-Content -LiteralPath $altCfg -Encoding ASCII -Value @('xiaomi:', '  session_file: ./probe/custom/session.json')
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-PreflightOnly', '-Config', $altCfg)
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    Assert-Equal 0 $code 'session: -Config alternate config preflight ok'
    Assert-Equal ([System.IO.Path]::GetFullPath((Join-Path $root 'probe\custom\session.json'))) $lr.session_file 'session: -Config session_file resolved against root'
    # session file missing -> preflight failed with resolved path
    Remove-Item -LiteralPath (Join-Path $root 'probe\custom\session.json') -Force
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-PreflightOnly')
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $log = Get-LatestLog $root
    Assert-Equal 2 $code 'session: missing session file -> preflight exit 2'
    Assert-Equal 'preflight_failed' $lr.status 'session: missing file status preflight_failed'
    Assert-True ($log -match 'session file \(from config xiaomi\.session_file\)') 'session: missing file path listed'
    # key absent -> degraded warning, not blocking
    $rootD = New-CaseRoot 'c09b-degraded'
    Set-Content -LiteralPath (Join-Path $rootD 'probe\g1\camwatch-g1.yaml') -Encoding ASCII -Value @('poll_interval: 5', 'xiaomi:', '  sid: mock-sid', 'clip:', '  out_dir: mock')
    $code = Invoke-RunOnce -Root $rootD -ExtraArgs @('-PreflightOnly')
    $lr = Read-JsonFile (Get-StateFile $rootD 'last-run.json')
    $log = Get-LatestLog $rootD
    Assert-Equal 0 $code 'session: key absent -> degraded preflight still exit 0'
    Assert-Equal 'preflight_ok' $lr.status 'session: key absent status preflight_ok'
    Assert-True ($log -match 'SESSION_FILE_UNRESOLVED') 'session: key absent warns SESSION_FILE_UNRESOLVED'
    Assert-True ($null -eq $lr.session_file) 'session: key absent session_file null in last-run'
    # config missing altogether -> preflight failed
    $code = Invoke-RunOnce -Root $rootD -ExtraArgs @('-PreflightOnly', '-Config', (Join-Path $rootD 'probe\g1\nope.yaml'))
    $lr = Read-JsonFile (Get-StateFile $rootD 'last-run.json')
    $log = Get-LatestLog $rootD
    Assert-Equal 2 $code 'session: missing config -> preflight exit 2'
    Assert-Equal 'preflight_failed' $lr.status 'session: missing config status'
    Assert-True ($log -match 'camwatch config') 'session: missing config listed'

    # ==== CASE: captured state is informational only ========================
    $m = Get-MarkerPath 'captured'
    Reset-Marker $m
    $root = New-CaseRoot 'c10-captured'
    $stateDir = Join-Path $root 'probe\cs2\deploy\state'
    New-Item -ItemType Directory -Path $stateDir -Force | Out-Null
    $outDirFull = [System.IO.Path]::GetFullPath((Join-Path $root 'probe\cs2\evidence-run'))
    $capObj = @{ version = 1; out_dir = $outDirFull; updated_at = '2026-01-01T00:00:00Z'; captured = @{ 'evt-1' = @{ status = 'success' }; 'evt-2' = @{ status = 'success' } } }
    ($capObj | ConvertTo-Json -Depth 6) | Set-Content -LiteralPath (Join-Path $stateDir 'captured-events.json') -Encoding UTF8
    # Run 1: state says all captured, agent re-verifies (skipped) -> success
    Set-Scenario @('export.events=2', 'agent.report=skip_all', 'agent.exit=0', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    Assert-Equal 0 $code 'captured: run1 (agent all skipped) exit 0'
    Assert-Equal 'success' $lr.status 'captured: run1 status success (NO_NEW_EVENTS retired)'
    Assert-Equal 0 $lr.pending_count 'captured: pending_count=0 informational'
    Assert-True (@(Get-MarkerLines $m) -contains 'evidence-agent') 'captured: agent invoked despite all events captured'
    Assert-True (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json')) 'captured: last-success written after re-verified skip'
    # Run 2: state still says all captured, but files were "lost" -> agent fails -> must NOT be skipped as success
    Set-Scenario @('export.events=2', 'agent.report=partial_failed', 'agent.exit=1', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    Assert-Equal 1 $code 'captured: run2 (failure after captured state) exit 1'
    Assert-Equal 'failed' $lr.status 'captured: run2 status failed, not no_new_events'
    Assert-Equal 2 @(Get-MarkerLines $m | Where-Object { $_ -eq 'evidence-agent' }).Count 'captured: agent invoked on both runs'

    # ==== CASE: invalid / missing report ====================================
    $root = New-CaseRoot 'c11-invalid-report'
    Set-Scenario @('export.events=2', 'agent.report=invalid_json', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 4 $code 'invalid report JSON: wrapper exit 4'
    Assert-Equal 'report_error' $lr.status 'invalid report JSON: status report_error'
    Assert-Equal 'report_invalid_json' $lf.reason 'invalid report JSON: reason'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'invalid report JSON: no last-success'

    $root = New-CaseRoot 'c12-missing-report'
    Set-Scenario @('export.events=2', 'agent.report=missing', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 4 $code 'missing report (agent exit 0): wrapper exit 4'
    Assert-Equal 'report_error' $lr.status 'missing report: status report_error'
    Assert-Equal 'report_missing' $lf.reason 'missing report: reason'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'missing report: no last-success'

    # ==== CASE: archive-only run-report under runs\<run_id>\ ================
    $root = New-CaseRoot 'c13-archive-only'
    Set-Scenario @('export.events=2', 'agent.report=archive_only', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    Assert-Equal 0 $code 'archive-only report: wrapper exit 0'
    Assert-Equal 'success' $lr.status 'archive-only report: status success'
    Assert-True (([string]$lr.run_report).EndsWith('runs\mockrun-001\run-report.json')) 'archive-only report: last-run.run_report points to runs archive'
    $snap = @(Get-ChildItem -LiteralPath (Join-Path $root 'probe\cs2\deploy\logs\snapshots') -Filter 'run-report-*.json' -File)
    Assert-True ($snap.Count -ge 1) 'archive-only report: snapshot archived'
    Assert-True (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json')) 'archive-only report: last-success written'

    # ==== CASE: inconsistent rows / counts ==================================
    $root = New-CaseRoot 'c14-rows-mismatch'
    Set-Scenario @('export.events=2', 'agent.report=rows_mismatch', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 4 $code 'rows mismatch: wrapper exit 4'
    Assert-Equal 'report_inconsistent' $lr.status 'rows mismatch: status report_inconsistent'
    Assert-Equal 'report_rows_status_mismatch' $lf.reason 'rows mismatch: reason report_rows_status_mismatch'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'rows mismatch: no last-success'

    $root = New-CaseRoot 'c15-counts-mismatch'
    Set-Scenario @('export.events=2', 'agent.report=counts_mismatch', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 4 $code 'counts mismatch: wrapper exit 4'
    Assert-Equal 'report_inconsistent' $lr.status 'counts mismatch: status report_inconsistent'
    Assert-Equal 'report_counts_do_not_add_up' $lf.reason 'counts mismatch: reason report_counts_do_not_add_up'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'counts mismatch: no last-success'

    # ==== CASE: zero-event window (no P2P dial, no last-success) ============
    $m = Get-MarkerPath 'empty'
    Reset-Marker $m
    $root = New-CaseRoot 'c16-empty'
    Set-Scenario @('export.events=0', 'export.exit=0', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lne = Read-JsonFile (Get-StateFile $root 'last-no-events.json')
    Assert-Equal 0 $code 'empty window: wrapper exit 0'
    Assert-Equal 'empty' $lr.status 'empty window: status empty'
    Assert-True (@(Get-MarkerLines $m) -notcontains 'evidence-agent') 'empty window: agent NOT invoked (no P2P dial)'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'empty window: no last-success'
    Assert-Equal 'events_empty' $lne.reason 'empty window: last-no-events reason events_empty'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-failure.json'))) 'empty window: no last-failure'

    # ==== CASE: zero events + -RunAgentOnEmptyEvents ========================
    $m = Get-MarkerPath 'runonempty'
    Reset-Marker $m
    $root = New-CaseRoot 'c17-run-agent-on-empty'
    Set-Scenario @('export.events=0', 'agent.report=zero_events', 'agent.exit=0', ('marker=' + $m))
    $code = Invoke-RunOnce -Root $root -ExtraArgs @('-RunAgentOnEmptyEvents')
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lne = Read-JsonFile (Get-StateFile $root 'last-no-events.json')
    Assert-Equal 0 $code 'agent zero events: wrapper exit 0'
    Assert-Equal 'no_events' $lr.status 'agent zero events: status no_events'
    Assert-True (@(Get-MarkerLines $m) -contains 'evidence-agent') 'agent zero events: agent invoked'
    Assert-Equal 'agent_zero_events' $lne.reason 'agent zero events: last-no-events reason agent_zero_events'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'agent zero events: no last-success'

    # ==== CASE: agent reports zero events although events.json had events ===
    $root = New-CaseRoot 'c18-zero-report-with-events'
    Set-Scenario @('export.events=2', 'agent.report=zero_events', 'agent.exit=0')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 4 $code 'zero report with events: wrapper exit 4'
    Assert-Equal 'report_inconsistent' $lr.status 'zero report with events: status report_inconsistent'
    Assert-Equal 'report_zero_but_events_present' $lf.reason 'zero report with events: reason'
    Assert-True (-not (Test-Path -LiteralPath (Get-StateFile $root 'last-success.json'))) 'zero report with events: no last-success'

    # ==== CASE: events.json invalid JSON ====================================
    $root = New-CaseRoot 'c19-bad-events-json'
    Set-Scenario @('export.events=2', 'export.badjson=true')
    $code = Invoke-RunOnce -Root $root
    $lr = Read-JsonFile (Get-StateFile $root 'last-run.json')
    $lf = Read-JsonFile (Get-StateFile $root 'last-failure.json')
    Assert-Equal 3 $code 'bad events.json: wrapper exit 3'
    Assert-Equal 'export_failed' $lr.status 'bad events.json: status export_failed'
    Assert-Equal 'events_json_invalid' $lf.reason 'bad events.json: reason events_json_invalid'

    # ==== emit-metrics.ps1 ==================================================
    # (a) success state (c01)
    $sd = Join-Path $script:TempDir 'c01-state-copy'
    $td = Join-Path $script:TempDir 'emit-success'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(success): exit 0'
    $fmt = Test-PromText $r.Content
    Assert-Equal '' $fmt 'metrics(success): valid Prometheus textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_run_status_info\{status="success"\} 1$') 'metrics(success): status_info success'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_success_file_valid 1$') 'metrics(success): last_success_file_valid=1'
    $mLine = Test-MetricLine $r.Content 'mijia_evidence_last_capture_success_timestamp_seconds ' 'metrics(success): capture success timestamp present'
    $tsVal = 0.0
    if ($mLine) { $tsVal = [double](($mLine -split ' ')[1]) }
    Assert-True ($tsVal -gt 1500000000) 'metrics(success): capture success timestamp is a real epoch'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_report_failed 0$') 'metrics(success): report_failed 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_run_acl_failures 0$') 'metrics(success): acl_failures 0'

    # (b) failure-after-success state: success retained, failure recorded
    $sd = Join-Path $script:TempDir 'c03-failure-after-success\root\probe\cs2\deploy\state'
    $td = Join-Path $script:TempDir 'emit-failure-after-success'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(failure-after-success): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(failure-after-success): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_run_status_info\{status="failed"\} 1$') 'metrics(failure-after-success): status failed'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds [1-9][0-9]+$') 'metrics(failure-after-success): last genuine success timestamp retained'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_success_file_valid 1$') 'metrics(failure-after-success): success file still valid'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_failure_timestamp_seconds [1-9][0-9]+$') 'metrics(failure-after-success): failure timestamp set'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_failure_info\{status="failed",reason="agent_exit_1"\} 1$') 'metrics(failure-after-success): failure info labels'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_report_failed 1$') 'metrics(failure-after-success): report_failed 1'

    # (c) failed>0 exit0 with no success
    $sd = Join-Path $script:TempDir 'c04-failed-gt0-exit0\root\probe\cs2\deploy\state'
    $td = Join-Path $script:TempDir 'emit-failed-gt0'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(failed_gt0_exit0): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(failed_gt0_exit0): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds 0$') 'metrics(failed_gt0_exit0): capture success timestamp 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_success_file_valid 0$') 'metrics(failed_gt0_exit0): valid flag 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_failure_info\{status="failed",reason="agent_exit_0_but_failed_gt_0"\} 1$') 'metrics(failed_gt0_exit0): failure info labels'

    # (d) no-events state: not counted as success
    $sd = Join-Path $script:TempDir 'c16-empty\root\probe\cs2\deploy\state'
    $td = Join-Path $script:TempDir 'emit-empty'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(empty): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(empty): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_run_status_info\{status="empty"\} 1$') 'metrics(empty): status empty'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds 0$') 'metrics(empty): capture success timestamp 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_success_file_valid 0$') 'metrics(empty): valid flag 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_no_events_timestamp_seconds [1-9][0-9]+$') 'metrics(empty): last no-events timestamp set'
    Assert-True ($r.Content -notmatch 'mijia_evidence_last_failure_info') 'metrics(empty): no failure info line'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_failure_timestamp_seconds 0$') 'metrics(empty): failure timestamp 0'

    # (e) agent zero-events state (no_events)
    $sd = Join-Path $script:TempDir 'c17-run-agent-on-empty\root\probe\cs2\deploy\state'
    $td = Join-Path $script:TempDir 'emit-no-events'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(no_events): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(no_events): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_run_status_info\{status="no_events"\} 1$') 'metrics(no_events): status no_events'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds 0$') 'metrics(no_events): capture success timestamp 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_no_events_timestamp_seconds [1-9][0-9]+$') 'metrics(no_events): last no-events timestamp set'

    # (f) legacy last-success (no verification=strict) is NOT counted as success
    $sd = Join-Path $script:TempDir 'legacy-state'
    New-Item -ItemType Directory -Path $sd -Force | Out-Null
    Set-Content -LiteralPath (Join-Path $sd 'last-run.json') -Encoding UTF8 -Value '{"timestamp":"2026-01-01T00:00:00Z","run_id":"legacy","status":"success","exit_code":0,"events_count":2,"pending_count":0,"quarantine_new":0,"quarantine_total":0,"agent_exit":0}'
    Set-Content -LiteralPath (Join-Path $sd 'last-success.json') -Encoding UTF8 -Value '{"timestamp":"2026-01-01T00:00:00Z","run_id":"legacy","events_total":2,"success":2,"skipped":0}'
    $td = Join-Path $script:TempDir 'emit-legacy'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(legacy last-success): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(legacy last-success): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds 0$') 'metrics(legacy last-success): timestamp not counted (0)'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_success_file_valid 0$') 'metrics(legacy last-success): valid flag 0'
    Assert-True ($r.Output -match 'not a strictly verified success record') 'metrics(legacy last-success): warning emitted'
    # malformed last-success
    Set-Content -LiteralPath (Join-Path $sd 'last-success.json') -Encoding UTF8 -Value '{ not json'
    $td = Join-Path $script:TempDir 'emit-malformed'
    $r = Invoke-Emit -StateDir $sd -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(malformed last-success): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(malformed last-success): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds 0$') 'metrics(malformed last-success): timestamp 0'

    # (g) missing state directory
    $td = Join-Path $script:TempDir 'emit-missing'
    $r = Invoke-Emit -StateDir (Join-Path $script:TempDir 'no-such-state') -TextDir $td
    Assert-Equal 0 $r.Code 'metrics(missing state): exit 0'
    Assert-Equal '' (Test-PromText $r.Content) 'metrics(missing state): valid textfile'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_state_present 0$') 'metrics(missing state): state_present 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_capture_success_timestamp_seconds 0$') 'metrics(missing state): capture success 0'
    Assert-True ($r.Content -match '(?m)^mijia_evidence_last_run_timestamp_seconds 0$') 'metrics(missing state): last run 0'
    Assert-True ($r.Content -notmatch 'mijia_evidence_last_run_status_info') 'metrics(missing state): no status info'

    # ---- guard: real deploy / formal evidence-run / incidents untouched ----
    $realAfter = Get-RealGuardSnapshot
    if ($realBefore -ne $realAfter) { $d = Compare-Object ($realBefore -split "`n") ($realAfter -split "`n"); foreach ($x in @($d | Select-Object -First 6)) { Write-Host ('GUARD DIFF: ' + $x.SideIndicator + ' ' + $x.InputObject) } }
    Assert-True ($realBefore -eq $realAfter) 'guard: real probe\cs2 deploy + formal evidence-run + incidents trees unchanged by selftest'

    # ---- summary -----------------------------------------------------------
    Write-Host ''
    Write-Host ('SELFTEST SUMMARY: passed={0} failed={1}' -f $script:Pass, $script:Fail)
    if ($script:Fail -gt 0) {
        foreach ($f in $script:FailList) { Write-Host ('  FAILED: ' + $f) }
        exit 1
    }
    exit 0
}
finally {
    Remove-Item Env:MIJIA_MOCK_SCENARIO -ErrorAction SilentlyContinue
    if (-not $KeepTemp) {
        try { if (Test-Path -LiteralPath $script:TempDir) { Remove-Item -LiteralPath $script:TempDir -Recurse -Force -ErrorAction Stop } } catch { Write-Host ('WARN: could not remove temp dir ' + $script:TempDir + ': ' + $_.Exception.Message) }
    } else {
        Write-Host ('kept temp dir: ' + $script:TempDir)
    }
}
