# Spike S1a runner (Windows). From this directory:
#   .\run.ps1 parity     # Kotlin header-parity tests vs Python goldens (no network)
#   .\run.ps1 headers    # print default XHR header map (no network)
#   .\run.ps1 probe      # indicative OkHttp probe; needs env vars, see README
# Requires JDK 17+ on PATH (java -version). Never pass cookie values as args.
param([Parameter(Mandatory=$true)][ValidateSet('parity','headers','probe')][string]$Mode)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

if (-not (Get-Command java -ErrorAction SilentlyContinue)) {
    Write-Host "BLOCKED-compile-JDK: 'java' not on PATH. Install OpenJDK 17+ (or Android Studio JBR) and retry."
    exit 2
}
java -version 2>&1 | Select-Object -First 1

if ($Mode -eq 'parity') {
    & .\gradlew.bat test --tests "spike.HeaderParityTest" --tests "spike.TikTokSupportTest"
} elseif ($Mode -eq 'headers') {
    & .\gradlew.bat run --args="headers"
} elseif ($Mode -eq 'probe') {
    if (-not $env:S1_COOKIE_FILE) { Write-Host "BLOCKED-no-cookie-file-env: set S1_COOKIE_FILE to one cookies*.json path (value never printed)"; exit 2 }
    if (-not $env:S1_ROOM_IDS) { Write-Host "BLOCKED-no-room-ids: set S1_ROOM_IDS (comma-separated; never printed)"; exit 2 }
    & .\gradlew.bat run --args="probe"
}
