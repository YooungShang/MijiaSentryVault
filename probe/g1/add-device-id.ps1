# Adds the browser 'deviceId' cookie to the existing local token.env and
# retries the passToken flow. Does not print or transmit existing tokens.
$ErrorActionPreference = 'Stop'
$g1 = Split-Path -Parent $MyInvocation.MyCommand.Path
$root = Resolve-Path (Join-Path $g1 '..\..')
$tokenFile = Join-Path $g1 'token.env'
if (-not (Test-Path $tokenFile)) { Write-Host 'token.env missing; run use-pass-token.ps1 first'; exit 1 }
$lines = Get-Content -Path $tokenFile -Encoding UTF8
$userId = ($lines | Where-Object { $_ -like 'G1_USER_ID=*' } | Select-Object -First 1)
$passToken = ($lines | Where-Object { $_ -like 'G1_PASS_TOKEN=*' } | Select-Object -First 1)
if (-not $userId -or -not $passToken) { Write-Host 'token.env incomplete; rerun use-pass-token.ps1'; exit 1 }
$userId = ($userId -split '=', 2)[1].Trim()
$passToken = ($passToken -split '=', 2)[1].Trim()

Write-Host ''
Write-Host '--- add browser deviceId ---'
Write-Host 'In the SAME browser where you logged in: F12 -> Application/Storage -> Cookies -> https://account.xiaomi.com'
Write-Host 'Copy the VALUE of cookie deviceId (if missing, look for PassportDeviceId). Do not send it to chat.'
Write-Host ''
$deviceId = (Read-Host 'deviceId').Trim()
if ([string]::IsNullOrWhiteSpace($deviceId)) { Write-Host 'deviceId empty; cancelled'; exit 1 }

$newLines = @('# local only - do not commit or share', "G1_USER_ID=$userId", "G1_PASS_TOKEN=$passToken", "G1_DEVICE_ID=$deviceId")
Set-Content -Path $tokenFile -Value $newLines -Encoding UTF8
$env:G1_USER_ID = $userId
$env:G1_PASS_TOKEN = $passToken
$env:G1_DEVICE_ID = $deviceId
Write-Host ''
Write-Host 'Retrying passToken exchange with browser deviceId...'
Write-Host ''
& (Join-Path $root 'probe\bin\listdevices.exe') -config (Join-Path $g1 'camwatch-token.yaml')
$code = $LASTEXITCODE
Write-Host ''
Write-Host "listdevices exit=$code"
if ($code -eq 0) {
  Write-Host 'Send me the device line (model, did, online). Session should be in probe\g1\data\session.json.'
} else {
  Write-Host 'Still failed. Send me only the error line; do not send token.env.'
}
