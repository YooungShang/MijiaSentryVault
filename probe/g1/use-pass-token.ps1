# G1 fallback: use the browser session's passToken instead of password login.
# Values are entered locally (passToken hidden) and written to .\token.env
# (gitignored) with restrictive ACL. They are not sent to the assistant.
$ErrorActionPreference = 'Stop'
$g1 = Split-Path -Parent $MyInvocation.MyCommand.Path
$root = Resolve-Path (Join-Path $g1 '..\..')

Write-Host ''
Write-Host '--- G1 passToken login ---'
Write-Host 'Log in to https://account.xiaomi.com with the SAME dedicated account (complete SMS check).'
Write-Host 'Press F12 -> Application/Storage -> Cookies -> https://account.xiaomi.com'
Write-Host 'Copy the FULL values of cookies userId, passToken and deviceId. Do not paste them into chat.'
Write-Host 'For passToken/deviceId: double-click the Value cell, Ctrl+A, Ctrl+C to avoid truncation.'
Write-Host ''
$userId = (Read-Host 'userId').Trim()
if ([string]::IsNullOrWhiteSpace($userId)) { Write-Host 'userId empty; cancelled'; exit 1 }
$secure = Read-Host 'passToken (hidden input; paste and press Enter)' -AsSecureString
$bstr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secure)
try { $passToken = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($bstr) } finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($bstr) }
$passToken = $passToken.Trim()
if ([string]::IsNullOrWhiteSpace($passToken)) { Write-Host 'passToken empty; cancelled'; exit 1 }
$deviceId = (Read-Host 'deviceId (cookie value)').Trim()
if ([string]::IsNullOrWhiteSpace($deviceId)) { Write-Host 'deviceId empty; cancelled'; exit 1 }
Write-Host ("Input lengths (not values): userId={0} passToken={1} deviceId={2}" -f $userId.Length, $passToken.Length, $deviceId.Length)

$tokenFile = Join-Path $g1 'token.env'
$envFileLines = @(
  '# local only - do not commit or share',
  "G1_USER_ID=$userId",
  "G1_PASS_TOKEN=$passToken",
  "G1_DEVICE_ID=$deviceId"
)
Set-Content -Path $tokenFile -Value $envFileLines -Encoding UTF8
try {
  $me = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
  & icacls $tokenFile /inheritance:r /grant:r ($me + ':(R,W)') | Out-Null
} catch { }

$env:G1_USER_ID = $userId
$env:G1_PASS_TOKEN = $passToken
$env:G1_DEVICE_ID = $deviceId
Write-Host ''
Write-Host 'Saved to local token.env. Exchanging passToken for a session and listing devices...'
Write-Host ''
& (Join-Path $root 'probe\bin\listdevices.exe') -config (Join-Path $g1 'camwatch-token.yaml')
$code = $LASTEXITCODE
Write-Host ''
Write-Host "listdevices exit=$code"
if ($code -eq 0) {
  Write-Host 'Send me the device line (model, did, online). The session should now be in probe\g1\data\session.json.'
} else {
  Write-Host 'passToken flow failed. Send me the error line only; do not send token.env contents.'
}
