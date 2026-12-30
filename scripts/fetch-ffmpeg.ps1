<#
.SYNOPSIS
  Download the pinned FFmpeg build for CI and verify its SHA-256.

.DESCRIPTION
  Fetches Gyan's FFmpeg "essentials" zip (GPL) for one exact version from
  its versioned GitHub release, checks the SHA-256 and only then extracts it.
  An empty or malformed checksum, or a mismatch, stops the build. There is
  deliberately no unverified fallback source.

  The version and checksum are set in .github/workflows/go-build.yml
  (FFMPEG_VERSION / FFMPEG_SHA256). See "Updating the bundled FFmpeg" in
  CONTRIBUTING.md.

.EXAMPLE
  pwsh -File scripts/fetch-ffmpeg.ps1 -Version 9.1 -Sha256 <64 hex> -WorkDir $env:RUNNER_TEMP
#>
[CmdletBinding()]
param(
  [string]$Version = $env:FFMPEG_VERSION,
  [string]$Sha256 = $env:FFMPEG_SHA256,
  # Receives ffmpeg-essentials.zip and the extracted ffmpeg folder.
  [string]$WorkDir = $env:RUNNER_TEMP
)
$ErrorActionPreference = 'Stop'

$expected = "$Sha256".Trim().ToLowerInvariant()
if (-not $expected) {
  throw 'FFMPEG_SHA256 is empty; refusing to bundle an unverified FFmpeg'
}
if ($expected -notmatch '^[0-9a-f]{64}$') {
  throw "FFMPEG_SHA256 must be exactly 64 hex characters (got '$expected')"
}
if ("$Version" -notmatch '^\d+(\.\d+)+$') {
  throw "FFMPEG_VERSION must be a release number such as 9.1 (got '$Version')"
}
if (-not $WorkDir) { throw 'No work directory: pass -WorkDir or set RUNNER_TEMP' }

$uri = "https://github.com/GyanD/codexffmpeg/releases/download/$Version/ffmpeg-$Version-essentials_build.zip"
$zip = Join-Path $WorkDir 'ffmpeg-essentials.zip'

if (Test-Path -LiteralPath $zip) {
  Write-Host 'Found an FFmpeg zip from the cache; skipping download (hash verified below).'
} else {
  for ($attempt = 1; ; $attempt++) {
    try {
      Write-Host "Downloading FFmpeg $Version from $uri (attempt $attempt/3)..."
      Invoke-WebRequest -Uri $uri -OutFile $zip
      break
    } catch {
      # Never leave a partial file behind for the next attempt or the cache.
      if (Test-Path -LiteralPath $zip) { Remove-Item -LiteralPath $zip -Force }
      Write-Host "Attempt $attempt failed: $(($_.Exception.Message -split "`n")[0])"
      if ($attempt -ge 3) { throw "FFmpeg $Version download failed after $attempt attempts" }
      Start-Sleep -Seconds (20 * $attempt)
    }
  }
}

$actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToLowerInvariant()
if ($actual -ne $expected) {
  Remove-Item -LiteralPath $zip -Force
  throw "FFmpeg $Version failed SHA-256 verification: expected $expected, got $actual"
}
Write-Host "Verified FFmpeg $Version SHA-256: $actual"

$dest = Join-Path $WorkDir 'ffmpeg'
Expand-Archive -LiteralPath $zip -DestinationPath $dest -Force
# Exact path, so a checksum updated without its version (or the reverse)
# fails here instead of bundling something other than what is declared.
$bin = Join-Path $dest "ffmpeg-$Version-essentials_build" 'bin'
foreach ($exe in 'ffmpeg.exe', 'ffprobe.exe') {
  if (-not (Test-Path -LiteralPath (Join-Path $bin $exe) -PathType Leaf)) {
    throw "$exe was not found in $bin"
  }
}

# Same variable scripts/build-go.ps1 consumes, plus aliases, plus PATH so
# `go test` LookPath("ffmpeg") runs the integration tests instead of
# skipping them.
if ($env:GITHUB_ENV) {
  foreach ($name in 'TIKTOK_BUILD_FFMPEG_DIR', 'FFMPEG_DIR', 'TLR_FFMPEG_DIR') {
    "$name=$bin" | Out-File -FilePath $env:GITHUB_ENV -Append -Encoding utf8
  }
}
if ($env:GITHUB_PATH) {
  $bin | Out-File -FilePath $env:GITHUB_PATH -Append -Encoding utf8
}
Write-Host "FFmpeg ready: $bin"
