<#
.SYNOPSIS
  Bulk-add or remove the live stress-test accounts against the running app.

.DESCRIPTION
  Reads docs\stress-test-live-accounts.txt (Tier A first) and posts accounts to the
  local Live Recorder Studio loopback API. Each added account triggers a live check
  immediately, so accounts are spaced by -DelayMs. Back up state first
  (Settings -> Tools -> Backup state). Use -Remove to clean up after testing.

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -Limit 30
  powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -Remove -Limit 0
  powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -DryRun -Limit 10
#>
[CmdletBinding()]
param(
  [string]$File = '',
  [int]$Limit = 30,
  [int]$DelayMs = 900,
  [switch]$Remove,
  [switch]$DryRun
)

$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($File)) {
  $repoRoot = Split-Path -Parent $PSScriptRoot
  $File = Join-Path $repoRoot 'docs\stress-test-live-accounts.txt'
}
if (-not (Test-Path -LiteralPath $File)) { throw "Account list not found: $File" }

$handles = New-Object System.Collections.Generic.List[string]
foreach ($line in Get-Content -LiteralPath $File -Encoding UTF8) {
  $h = $line.Trim().TrimStart('@')
  if (-not $h -or $h.StartsWith('#')) { continue }
  if ($h -notmatch '^[A-Za-z0-9._-]{1,64}$') { continue }
  if (-not $handles.Contains($h)) { $handles.Add($h) }
}
if ($Limit -gt 0 -and $handles.Count -gt $Limit) { $handles = $handles.GetRange(0, $Limit) }
if ($handles.Count -eq 0) { throw 'No valid usernames found.' }

if ($DryRun) {
  Write-Host ("[i] {0} account(s) would be {1}:" -f $handles.Count, $(if ($Remove) { 'removed' } else { 'added' }))
  $handles | ForEach-Object { Write-Host "  $_" }
  return
}

$dataDir = if ($env:TIKTOK_RECORDER_DATA_DIR) { $env:TIKTOK_RECORDER_DATA_DIR } else { Join-Path $env:LOCALAPPDATA 'TikTokLiveRecorder' }
$instancePath = Join-Path $dataDir 'instance.json'
if (-not (Test-Path -LiteralPath $instancePath)) {
  throw "App instance file not found: $instancePath (is Live Recorder Studio running?)"
}
$info = Get-Content -LiteralPath $instancePath -Raw | ConvertFrom-Json
$port = [int]$info.port
if ($port -le 0) { throw "Could not read the port from $instancePath" }
$base = "http://127.0.0.1:$port"
try { $null = Invoke-RestMethod -Uri "$base/api/health" -Method Get -TimeoutSec 8 }
catch { throw "Cannot reach Live Recorder Studio on port ${port}: $($_.Exception.Message)" }

$action = if ($Remove) { 'remove' } else { 'add' }
Write-Host "[i] App: $base  Action: $action  Accounts: $($handles.Count)"
$ok = 0; $failed = 0; $i = 0
foreach ($h in $handles) {
  $i++
  try {
    if ($Remove) {
      $escaped = [System.Uri]::EscapeDataString($h)
      $null = Invoke-RestMethod -Uri "$base/api/accounts/$escaped" -Method Delete -TimeoutSec 30
    } else {
      $body = @{ username = $h } | ConvertTo-Json -Compress
      $null = Invoke-RestMethod -Uri "$base/api/accounts" -Method Post -ContentType 'application/json' -Body $body -TimeoutSec 30
    }
    $ok++
    Write-Host ("[{0}/{1}] {2} @{3}" -f $i, $handles.Count, $action, $h)
  } catch {
    $failed++
    Write-Warning ("[{0}/{1}] {2} @{3} failed: {4}" -f $i, $handles.Count, $action, $h, $_.Exception.Message)
  }
  if (-not $Remove -and $i -lt $handles.Count -and $DelayMs -gt 0) { Start-Sleep -Milliseconds $DelayMs }
}
Write-Host "[i] Done. OK=$ok Failed=$failed"
