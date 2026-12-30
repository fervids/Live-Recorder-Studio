<#
.SYNOPSIS
  Build the Go port with MyGo and assemble the portable release zip.

.DESCRIPTION
  Go-era counterpart of scripts/build.bat. Produces:
    build\windows-amd64\                                  MyGo exe + installer + signed update files
    dist\TikTokLiveRecorder-vX.Y.Z-win64\                 portable folder (exe, ffmpeg.exe, licenses\, README.txt)
    dist\TikTokLiveRecorder-vX.Y.Z-win64.zip (+ .sha256)  the folder itself, archived

  The portable zip contains the folder itself, so extracting it never
  scatters files - same semantics as the Python release layout.

  VERSION SYNC: internal/state/state.go `Version` is the source of
  truth. mygo.json carries the same version for MyGo packaging/updates;
  this script fails if the two disagree - bump both together.

  CONFIG CHOICE: this app has no MyGo frontend (the UI is served from
  go:embed assets by our own loopback server), so it uses mygo.json, the
  configuration native/no-frontend projects use. mygo.config.ts would
  need a Bun/Node runtime to evaluate; mygo.json needs no JavaScript
  toolchain and `go tool mygo build` accepts it (verified).

  UPDATE SIGNING KEY: local builds sign with .mygo/update-keys/mygo-update.key
  (path named in mygo.json; the whole .mygo\ folder is gitignored - never
  commit it). CI must instead provide the key via the
  MYGO_UPDATER_PRIVATE_KEY repository secret (environment variable contents
  take precedence over the file). Generate a pair with:
    go tool mygo keygen -o .mygo/update-keys

  FFMPEG: resolved from $env:FFMPEG_PATH (a path to ffmpeg.exe, or to its
  bin folder), else $env:TIKTOK_BUILD_FFMPEG_DIR (the CI workflow's pinned
  download; same shapes), else `ffmpeg` on PATH. There is no download
  fallback: if none resolves, the script fails loudly. Install Gyan FFmpeg
  with winget (`winget install Gyan.FFmpeg`) or set FFMPEG_PATH.

  TEST BUILD: when $env:TLR_TEST_BUILD is 1/true/yes/on (the Go workflow
  sets it unless building a version tag), a `test_build` marker is staged beside
  the exe - as a MyGo resource (installer/update archive) and in the
  portable folder - so the app announces itself as a test build. The
  marker is removed from resources on official builds. CI test artifacts
  are never published as a Release.

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File scripts\build-go.ps1
#>
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Set-Location $RepoRoot

function Fail([string]$Message) {
    Write-Host "[FAILED] $Message" -ForegroundColor Red
    exit 1
}

# --- Go toolchain -----------------------------------------------------------
$Go = $null
$goCandidate = 'C:\Users\sales\AppData\Local\Programs\go\bin\go.exe'
if (Test-Path -LiteralPath $goCandidate) {
    $Go = $goCandidate
} else {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { $Go = $cmd.Source }
}
if (-not $Go) {
    Fail 'Go was not found. Install Go (https://go.dev/dl/) or put go.exe on PATH.'
}
Write-Host "[i] Go: $Go"

# --- Version: mygo.json vs internal/state Version const (source of truth) ---
$configPath = Join-Path $RepoRoot 'mygo.json'
if (-not (Test-Path -LiteralPath $configPath)) {
    Fail "mygo.json not found at $configPath - cannot determine the packaging version."
}
$config = Get-Content -LiteralPath $configPath -Raw | ConvertFrom-Json
$Version = [string]$config.version
if ([string]::IsNullOrWhiteSpace($Version)) {
    Fail 'mygo.json has no version.'
}

$statePath = Join-Path $RepoRoot 'internal\state\state.go'
$stateText = Get-Content -LiteralPath $statePath -Raw
if ($stateText -notmatch '(?m)^\s*(?:const|var)\s+Version\s*=\s*"([^"]+)"') {
    Fail "Could not find the Version declaration in $statePath."
}
$SourceVersion = $Matches[1]
if ($Version -ne $SourceVersion) {
    Fail ("Version mismatch: mygo.json says {0}, internal/state/state.go says {1}. " +
          'internal/state/state.go Version is the source of truth - ' +
          'update mygo.json "version" to match, then rebuild.') -f $Version, $SourceVersion
}
Write-Host "[i] Version: $Version (matches internal/state Version)"

# --- ffmpeg resolution: FFMPEG_PATH, else TIKTOK_BUILD_FFMPEG_DIR (CI), ---
# --- else PATH; fail loudly otherwise.                                    ---
$Ffmpeg = $null
foreach ($cand in @($env:FFMPEG_PATH, $env:TIKTOK_BUILD_FFMPEG_DIR)) {
    if ([string]::IsNullOrWhiteSpace($cand)) { continue }
    if (Test-Path -LiteralPath $cand -PathType Leaf) {
        $Ffmpeg = (Resolve-Path -LiteralPath $cand).Path
    } elseif (Test-Path -LiteralPath (Join-Path $cand 'ffmpeg.exe') -PathType Leaf) {
        $Ffmpeg = (Resolve-Path -LiteralPath (Join-Path $cand 'ffmpeg.exe')).Path
    } else {
        Fail ("An FFmpeg location env var is set ('$cand') but no ffmpeg.exe was " +
              'found there (expected the exe itself or a bin folder containing it).')
    }
    break
}
if (-not $Ffmpeg) {
    $cmd = Get-Command ffmpeg -ErrorAction SilentlyContinue
    if ($cmd) { $Ffmpeg = $cmd.Source }
}
if (-not $Ffmpeg) {
    Fail ('ffmpeg.exe was not found. Install FFmpeg (winget install Gyan.FFmpeg), ' +
          'put its bin folder on PATH, or set FFMPEG_PATH to the ffmpeg.exe path / bin folder.')
}
Write-Host "[i] ffmpeg: $Ffmpeg"

# FFmpeg license lives beside its bin folder in the Gyan layout; shipping
# FFmpeg without its GPL text is not acceptable (mirrors scripts/build.bat).
$FfmpegBinDir = Split-Path -Parent $Ffmpeg
$FfmpegParent = Split-Path -Parent $FfmpegBinDir
$FfmpegLicense = Join-Path $FfmpegParent 'LICENSE'
if (-not (Test-Path -LiteralPath $FfmpegLicense -PathType Leaf)) {
    Fail ("ffmpeg.exe was resolved but its LICENSE was not found next to its bin folder " +
          "(looked for '$FfmpegLicense'). Point FFMPEG_PATH at a standard FFmpeg install " +
          '(e.g. the Gyan build) so the GPL text ships in licenses\.')
}

# --- Update signing key: env (CI secret) wins, else local gitignored file ---
if ([string]::IsNullOrWhiteSpace($env:MYGO_UPDATER_PRIVATE_KEY)) {
    $keyPath = Join-Path $RepoRoot '.mygo\update-keys\mygo-update.key'
    if (-not (Test-Path -LiteralPath $keyPath -PathType Leaf)) {
        Fail ("No update signing key found: MYGO_UPDATER_PRIVATE_KEY is unset and " +
              "'$keyPath' does not exist. Generate one with: " +
              'go tool mygo keygen -o .mygo/update-keys ' +
              '(the public key goes in mygo.json updates.publicKey; keep the secret ' +
              'key gitignored locally and store it as the MYGO_UPDATER_PRIVATE_KEY ' +
              'GitHub secret for CI).')
    }
    Write-Host "[i] Update signing key: $keyPath (MYGO_UPDATER_PRIVATE_KEY not set)"
} else {
    Write-Host "[i] Update signing key: MYGO_UPDATER_PRIVATE_KEY environment variable"
}

# --- Stage ffmpeg as a MyGo windows/amd64 resource so the installer and ---
# --- the update archive bundle it beside the exe (the app's first        ---
# --- bundled ffmpeg candidate is <exedir>\ffmpeg.exe).                   ---
$resourcesDir = Join-Path $RepoRoot 'resources\windows-amd64'
New-Item -ItemType Directory -Force -Path $resourcesDir | Out-Null
Copy-Item -LiteralPath $Ffmpeg -Destination (Join-Path $resourcesDir 'ffmpeg.exe') -Force
Write-Host "[i] Staged ffmpeg.exe into resources\windows-amd64\ (gitignored)"

# Test-build marker (mirrors testBuild() in main.go): staged as a resource
# so the installer/update archive carry it beside the exe; removed again
# on official builds so a stale marker can never leak into a release.
$envTestBuild = $env:TLR_TEST_BUILD
if ($null -eq $envTestBuild) { $envTestBuild = '' }
$IsTestBuild = '1', 'true', 'yes', 'on' -contains ($envTestBuild.ToLowerInvariant().Trim())
$testMarker = Join-Path $resourcesDir 'test_build'
if ($IsTestBuild) {
    New-Item -ItemType File -Force -Path $testMarker | Out-Null
    Write-Host '[i] TEST BUILD: staged test_build marker (TLR_TEST_BUILD set)'
} elseif (Test-Path -LiteralPath $testMarker) {
    Remove-Item -LiteralPath $testMarker -Force
    Write-Host '[i] Removed stale test_build marker from resources'
}

# Refresh CHANGELOG.md from docs/releases so MyGo embeds clean, curated
# release notes in the signed update manifest ("See what's new" in the app).
# Calling a .ps1 script does not set $LASTEXITCODE in pwsh 7, so rely on
# exceptions from the script and check that the file was written.
try {
    & (Join-Path $PSScriptRoot 'release-notes.ps1') -Version $Version
} catch {
    Fail "Generating CHANGELOG.md failed: $($_.Exception.Message)"
}
if (-not (Test-Path -LiteralPath (Join-Path $RepoRoot 'CHANGELOG.md') -PathType Leaf)) {
    Fail 'Generating CHANGELOG.md did not produce CHANGELOG.md.'
}

# --- MyGo build: exe + NSIS installer + signed update files in build\ -------
Write-Host '[1/2] Building with MyGo (go tool mygo build -platform windows/amd64)...'
& $Go tool mygo build -platform windows/amd64
if ($LASTEXITCODE -ne 0) {
    Fail "mygo build failed with exit code $LASTEXITCODE."
}

$buildDir = Join-Path $RepoRoot 'build\windows-amd64'
$installer = Get-ChildItem -LiteralPath $buildDir -Filter '*-setup-*-amd64.exe' -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $installer) {
    Fail "MyGo build did not produce an installer in $buildDir."
}
$exe = Get-ChildItem -LiteralPath $buildDir -Filter '*.exe' |
    Where-Object { $_.Name -notlike '*-setup-*-amd64.exe' -and $_.Name -ne 'ffmpeg.exe' } |
    Select-Object -First 1
if (-not $exe) {
    Fail "MyGo build did not produce the app exe in $buildDir."
}
Write-Host "[i] Built exe:      $($exe.Name)"
Write-Host "[i] Built installer: $($installer.Name)"

# --- Portable staging: exe + ffmpeg.exe + licenses\ + README.txt ------------
Write-Host '[2/2] Staging the portable package...'
$stageLeaf = "TikTokLiveRecorder-v$Version-win64"
$stage = Join-Path $RepoRoot "dist\$stageLeaf"
if (Test-Path -LiteralPath $stage) {
    Remove-Item -LiteralPath $stage -Recurse -Force
}
New-Item -ItemType Directory -Force -Path $stage | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $stage 'licenses') | Out-Null

Copy-Item -LiteralPath $exe.FullName -Destination (Join-Path $stage $exe.Name)
Copy-Item -LiteralPath $Ffmpeg -Destination (Join-Path $stage 'ffmpeg.exe')
if ($IsTestBuild) {
    Copy-Item -LiteralPath $testMarker -Destination (Join-Path $stage 'test_build')
}
Copy-Item -LiteralPath (Join-Path $RepoRoot 'LICENSE') -Destination (Join-Path $stage 'licenses\LICENSE.txt')
Copy-Item -LiteralPath (Join-Path $RepoRoot 'docs\distribution\THIRD-PARTY-NOTICES.txt') -Destination (Join-Path $stage 'licenses\THIRD-PARTY-NOTICES.txt')
Copy-Item -LiteralPath $FfmpegLicense -Destination (Join-Path $stage 'licenses\FFMPEG-LICENSE.txt')

# Quick-start README for the Go layout (no _internal folder in the Go build;
# ffmpeg.exe sits beside the exe). Adapted from docs\distribution\README.txt.
$readme = @'
TikTok Live Recorder Studio
===========================

A local Windows app for previewing and recording TikTok live streams.
No app account needed. Recordings are saved on this PC and never uploaded.
Usage telemetry is on by default and includes the creators you track. Turn it
off in Settings > Privacy > Send usage telemetry.

QUICK START
-----------
1. Keep this folder together. __EXENAME__ needs ffmpeg.exe beside it.
2. Run __EXENAME__.
3. Type @username (or paste a live/profile link) in the box at the top.
4. Press Enter, preview the stream, then click Record.

Windows 10/11 and the WebView2 Runtime are required. WebView2 ships with
Microsoft Edge on almost every PC. If the window does not open, install the
WebView2 Runtime from Microsoft.

COOKIES
-------
TikTok usually hides live status from requests without cookies. Open the
Cookies page (Alt+3) and use "Start cookie helper" once. Live detection and
recording are much more reliable after that.

FILES IN THIS FOLDER
--------------------
__EXENAME__   the app
ffmpeg.exe               recording conversion (bundled)
licenses\                app, FFmpeg and third-party license information
README.txt               this file

YOUR DATA
---------
Settings/database:  %LOCALAPPDATA%\TikTokLiveRecorder\
Recordings:         %USERPROFILE%\Videos\TikTokRecorder\  (configurable)

To uninstall this portable copy, delete this folder. Your settings and
recordings live in the two locations above; remove those too only if you
want to erase them. If you installed with the MyGo installer instead,
uninstall from Settings > Apps.

VERIFYING A DOWNLOAD
--------------------
Only download releases from:
https://github.com/fervids/Live-Recorder-Studio/releases

Each release zip has a .sha256 checksum beside it. To verify in PowerShell:

  (Get-FileHash .\TikTokLiveRecorder-vX.Y.Z-win64.zip -Algorithm SHA256).Hash
  Get-Content .\TikTokLiveRecorder-vX.Y.Z-win64.zip.sha256

The hash must match the first value in the checksum file.

HELP
----
Documentation, issues and new releases:
https://github.com/fervids/Live-Recorder-Studio

FFmpeg is bundled and distributed under the GNU General Public License;
see licenses\FFMPEG-LICENSE.txt.
'@
$readme = $readme -replace '__EXENAME__', $exe.Name
Set-Content -LiteralPath (Join-Path $stage 'README.txt') -Value $readme -Encoding ascii

$required = @($exe.Name, 'ffmpeg.exe', 'README.txt', 'licenses\LICENSE.txt',
              'licenses\THIRD-PARTY-NOTICES.txt', 'licenses\FFMPEG-LICENSE.txt')
if ($IsTestBuild) { $required += 'test_build' }
foreach ($f in $required) {
    if (-not (Test-Path -LiteralPath (Join-Path $stage $f) -PathType Leaf)) {
        Fail "Staged package is missing $f."
    }
}

# --- Zip the folder itself + SHA-256 (format matches `sha256sum`) -----------
$zip = "$stage.zip"
if (Test-Path -LiteralPath $zip) { Remove-Item -LiteralPath $zip -Force }
Compress-Archive -Path $stage -DestinationPath $zip -Force

$hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToLowerInvariant()
$line = $hash + '  ' + (Split-Path -Leaf $zip)
Set-Content -LiteralPath ($zip + '.sha256') -Value $line -Encoding ascii -NoNewline
if (-not (Test-Path -LiteralPath ($zip + '.sha256') -PathType Leaf)) {
    Fail 'Failed to create the release checksum file.'
}

Write-Host ''
Write-Host '[OK] Build complete.'
Write-Host "     Folder:    $stage\"
Write-Host "     Archive:   $zip"
Write-Host "     Checksum:  $zip.sha256"
Write-Host "     Installer: $($installer.FullName)"
Write-Host '     Signed update files (archive + manifest) are in build\windows-amd64\. Publish them with the GitHub release so installed apps can update.'
