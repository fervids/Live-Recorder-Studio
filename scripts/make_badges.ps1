<#
.SYNOPSIS
  Regenerates the README badges in assets/badges/ (custom SVGs, no shields.io).

.DESCRIPTION
  One dark pill per fact: line icon, gray letterspaced label, value in a
  muted accent color. Widths are fixed by textLength so padding stays even
  regardless of the viewer's fonts. The release badge version is read from
  internal/state/state.go (the version source of truth), so rerunning this
  after a version bump keeps the badges current.

  Run:  pwsh scripts/make_badges.ps1    (or powershell -File scripts\make_badges.ps1)
#>
$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot
$outDir = Join-Path $root 'assets/badges'
New-Item -ItemType Directory -Force -Path $outDir | Out-Null

# Version from the source of truth.
$stateGo = Get-Content (Join-Path $root 'internal/state/state.go') -Raw
if ($stateGo -notmatch 'var Version = "([^"]+)"') { throw 'Version not found in internal/state/state.go' }
$version = $Matches[1]

# Tuned text widths (px) for the badge fonts at their sizes; textLength in
# the SVG forces glyphs to exactly these widths.
$badges = @(
    @{ File = 'release.svg';  Icon = 'tag';     Label = 'RELEASE';    LabelW = 56; Value = "v$version"; ValueW = 40; Color = '#3FB950' }
    @{ File = 'license.svg';  Icon = 'doc';     Label = 'LICENSE';    LabelW = 56; Value = 'MIT';       ValueW = 24; Color = '#58A6FF' }
    @{ File = 'windows.svg';  Icon = 'window';  Label = 'WINDOWS';    LabelW = 58; Value = '10 / 11';   ValueW = 42; Color = '#79B8FF' }
    @{ File = 'go.svg';       Icon = 'orbit';   Label = 'GO';         LabelW = 20; Value = '1.27+';     ValueW = 34; Color = '#53C1DE' }
    @{ File = 'mygo.svg';     Icon = 'layers';  Label = 'BUILT WITH'; LabelW = 76; Value = 'MYGO';      ValueW = 32; Color = '#A371F7' }
)

$icons = @{
    tag    = '<path d="M2.8 2.8h4.4L12 7.6l-4.8 4.8-4.4-4.4Z"/><circle cx="5.2" cy="5.2" r="1" fill="ACCENT" stroke="none"/>'
    doc    = '<path d="M3.4 1.8h4.6l2.6 2.6v7.8H3.4Z"/><path d="M8 1.8v2.6h2.6M5.6 7h2.8M5.6 9.4h2.8"/>'
    window = '<rect x="2.2" y="2.2" width="4.4" height="4.4" fill="ACCENT" stroke="none"/><rect x="7.4" y="2.2" width="4.4" height="4.4" fill="ACCENT" stroke="none"/><rect x="2.2" y="7.4" width="4.4" height="4.4" fill="ACCENT" stroke="none"/><rect x="7.4" y="7.4" width="4.4" height="4.4" fill="ACCENT" stroke="none"/>'
    orbit  = '<circle cx="7" cy="7" r="4.4"/><circle cx="7" cy="7" r="1.2" fill="ACCENT" stroke="none"/><circle cx="11" cy="3" r="1.1" fill="ACCENT" stroke="none"/>'
    layers = '<path d="M7 2.2 12.6 5 7 7.8 1.4 5Z"/><path d="m1.8 8.4 5.2 2.6 5.2-2.6"/>'
}

$font = 'font-family="Segoe UI, Helvetica Neue, Arial, sans-serif"'
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)

foreach ($b in $badges) {
    $labelX = 34                      # 13 pad + 14 icon + 7 gap
    $valueX = $labelX + $b.LabelW + 10
    $w = $valueX + $b.ValueW + 13
    $icon = $icons[$b.Icon].Replace('ACCENT', $b.Color)
    $svg = @"
<svg xmlns="http://www.w3.org/2000/svg" width="$w" height="32" viewBox="0 0 $w 32" role="img" aria-label="$($b.Label) $($b.Value)">
  <rect x="0.5" y="0.5" width="$($w - 1)" height="31" rx="15.5" fill="#131720" stroke="#262D38"/>
  <g transform="translate(13 9)" fill="none" stroke="$($b.Color)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">$icon</g>
  <text x="$labelX" y="16" dominant-baseline="central" $font font-size="10" font-weight="600" letter-spacing="1.6" fill="#8B949E" textLength="$($b.LabelW)" lengthAdjust="spacingAndGlyphs">$($b.Label)</text>
  <text x="$valueX" y="16" dominant-baseline="central" $font font-size="12" font-weight="700" letter-spacing="0.3" fill="$($b.Color)" textLength="$($b.ValueW)" lengthAdjust="spacingAndGlyphs">$($b.Value)</text>
</svg>
"@
    [System.IO.File]::WriteAllText((Join-Path $outDir $b.File), $svg, $utf8NoBom)
    "wrote $($b.File) (${w}x32)"
}

# Download pill: green gradient, arrow icon, white text.
$dlText = 'DOWNLOAD FOR WINDOWS'
$dlTextW = 196
$dlW = 18 + 14 + 11 + $dlTextW + 18
$dl = @"
<svg xmlns="http://www.w3.org/2000/svg" width="$dlW" height="40" viewBox="0 0 $dlW 40" role="img" aria-label="Download for Windows">
  <defs>
    <linearGradient id="g" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="#34B34B"/>
      <stop offset="1" stop-color="#1F883D"/>
    </linearGradient>
  </defs>
  <rect x="0.5" y="0.5" width="$($dlW - 1)" height="39" rx="19.5" fill="url(#g)" stroke="#1B7A38"/>
  <g transform="translate(18 13)" fill="none" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
    <path d="M7 1.8v7.4M4.2 6.4 7 9.2l2.8-2.8M2.4 12.2h9.2"/>
  </g>
  <text x="43" y="20.5" dominant-baseline="central" $font font-size="12.5" font-weight="700" letter-spacing="1.8" fill="#FFFFFF" textLength="$dlTextW" lengthAdjust="spacingAndGlyphs">$dlText</text>
</svg>
"@
[System.IO.File]::WriteAllText((Join-Path $outDir 'download.svg'), $dl, $utf8NoBom)
"wrote download.svg (${dlW}x40)"
