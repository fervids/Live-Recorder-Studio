<#
.SYNOPSIS
  Generate polished GitHub release notes and the MyGo update changelog.

.DESCRIPTION
  The curated highlights for each version live in docs/releases/vX.Y.Z.md.
  This script wraps them in a consistent, friendly release page layout:
    - a short "Download" table naming the only two files people need
    - a collapsible explanation of the technical update/verification assets
    - the curated "What's new" highlights
  It also writes CHANGELOG.md (## <version> sections) so MyGo embeds clean
  release notes in signed updates for the in-app "See what's new" window.

.EXAMPLE
  pwsh -File scripts/release-notes.ps1 -Version 8.2.8 -BodyOut $env:RUNNER_TEMP\release-body.md
#>
[CmdletBinding()]
param(
  [string]$Version = '',
  [string]$BodyOut = ''
)

$ErrorActionPreference = 'Stop'
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Set-Location $RepoRoot

if ([string]::IsNullOrWhiteSpace($Version)) {
  $config = Get-Content -LiteralPath (Join-Path $RepoRoot 'mygo.json') -Raw -Encoding UTF8 | ConvertFrom-Json
  $Version = [string]$config.version
}
$Version = $Version.Trim().TrimStart('v')
if ($Version -notmatch '^\d+\.\d+\.\d+$') {
  throw "Invalid version '$Version' (expected X.Y.Z)."
}

# Curated highlights: docs/releases/vX.Y.Z.md. Strip the old title/Updating
# boilerplate so both the release page and the in-app notes stay focused.
function Get-Highlights([string]$v) {
  $path = Join-Path $RepoRoot "docs/releases/v$v.md"
  if (-not (Test-Path -LiteralPath $path)) { return '' }
  $lines = Get-Content -LiteralPath $path -Encoding UTF8
  $out = New-Object System.Collections.Generic.List[string]
  $skipUpdating = $false
  foreach ($line in $lines) {
    if ($line -match '^##\s' -or $line -match '^###\s+Highlights\s*$') { continue }
    if ($line -match '^###\s+Updating\b') { $skipUpdating = $true; continue }
    if ($skipUpdating) {
      if ($line -match '^###\s' -or $line -match '^##\s') { $skipUpdating = $false }
      else { continue }
    }
    $out.Add($line)
  }
  return ($out -join "`n").Trim()
}

$highlights = Get-Highlights $Version
if (-not $highlights) {
  throw "No curated highlights found in docs/releases/v$Version.md."
}

$installer = "tiktok-live-recorder-studio-setup-$Version-amd64.exe"
$zip = "TikTokLiveRecorder-v$Version-win64.zip"

$body = @"
# TikTok Live Recorder Studio v$Version

## Download

Pick one file from Assets:

| Pick | File | What it does |
|---|---|---|
| Recommended | ``$installer`` | Installer for Windows 10/11. Sets up the app and turns on automatic updates. |
| Portable | ``$zip`` | Unzip anywhere and run the app beside ``ffmpeg.exe``. Keep the folder together. |

If you already have the app, you don't need to download anything. It finds this update on its own, or you can use Settings -> Check for updates.

<details>
<summary>What are the other files in Assets?</summary>

The other files are for the in-app updater and for checking your download. You can ignore them.

- ``$zip.sha256``: SHA-256 checksum for the portable zip.
- ``release-attestation.sigstore.json``: signed build provenance tying the zip to this repository.
- ``update-windows-amd64.json``: signed update feed the app reads.
- ``tiktok-live-recorder-studio-$Version-windows-amd64.tar.gz``: full signed update package for the in-app updater.
- ``tiktok-live-recorder-studio-X.Y.Z-to-$Version-windows-amd64.delta``: a small patch for a specific older version. The app picks the right one.
- ``Source code (zip)`` and ``Source code (tar.gz)``: GitHub's automatic source snapshots.

Download only from this repository's Releases page. Verification steps are in the [Installation guide](https://github.com/fervids/Live-Recorder-Studio/wiki/Installation#verifying-downloads).

</details>

## What's new

$highlights

## Help

Setup, cookies and troubleshooting are in the [wiki](https://github.com/fervids/Live-Recorder-Studio/wiki). Bugs and ideas go to [Issues](https://github.com/fervids/Live-Recorder-Studio/issues).
"@

if (-not [string]::IsNullOrWhiteSpace($BodyOut)) {
  $dir = Split-Path -Parent $BodyOut
  if ($dir -and -not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
  [System.IO.File]::WriteAllText($BodyOut, $body + "`n", (New-Object System.Text.UTF8Encoding $false))
  Write-Host "[i] Release body: $BodyOut"
}

# MyGo changelog: newest first, "## <version>" sections parsed by update.ReleaseNotes.
$versions = Get-ChildItem -LiteralPath (Join-Path $RepoRoot 'docs/releases') -Filter 'v*.md' |
  ForEach-Object {
    $v = $_.BaseName.TrimStart('v')
    if ($v -match '^\d+\.\d+\.\d+$') { $v }
  } | Sort-Object { [version]$_ } -Descending

$changelog = New-Object System.Collections.Generic.List[string]
$changelog.Add('# Changelog')
$changelog.Add('')
foreach ($v in $versions) {
  $notes = Get-Highlights $v
  if (-not $notes) { continue }
  $changelog.Add("## $v")
  $changelog.Add('')
  $changelog.Add($notes)
  $changelog.Add('')
}
$changelogPath = Join-Path $RepoRoot 'CHANGELOG.md'
[System.IO.File]::WriteAllText($changelogPath, ($changelog -join "`n"), (New-Object System.Text.UTF8Encoding $false))
Write-Host "[i] MyGo changelog: $changelogPath ($($versions.Count) versions)"
