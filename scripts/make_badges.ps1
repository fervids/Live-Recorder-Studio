<#
.SYNOPSIS
  Regenerates the README badges in assets/badges/ (custom SVGs, no shields.io).

.DESCRIPTION
  One dark pill per fact, drawn on a single shared system:

    - surface #161B22 with a #30363D hairline, full-pill corners
    - uppercase muted label (10px / 600), bright neutral value (12px / 650)
    - one soft accent per badge, carried by the leading icon only
    - text is measured and placed at its NATURAL width - no textLength,
      so glyphs are never stretched and padding stays even

  Widths come from a small Helvetica/Segoe advance table, so the layout is
  stable across viewers instead of depending on which fonts are installed.
  The release version is read from internal/state/state.go (source of truth).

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

# --- Shared visual system -------------------------------------------------
$surface = '#161B22'
$border  = '#30363D'
$label   = '#8B949E'
$value   = '#E6EDF3'
$font    = 'font-family="Inter, -apple-system, Segoe UI, Helvetica Neue, Arial, sans-serif"'

# Glyph advances in em (Helvetica / Segoe UI). Keeps text natural and even.
$adv = @{
    'A'=0.72; 'B'=0.67; 'C'=0.72; 'D'=0.72; 'E'=0.67; 'F'=0.61; 'G'=0.78
    'I'=0.28; 'L'=0.56; 'M'=0.83; 'N'=0.72; 'O'=0.78; 'R'=0.72; 'S'=0.67
    'T'=0.61; 'U'=0.72; 'V'=0.67; 'W'=0.94; 'Y'=0.67; 'Z'=0.61
    '0'=0.56; '1'=0.56; '2'=0.56; '4'=0.56; '7'=0.56; '8'=0.56
    '.'=0.28; '/'=0.28; '+'=0.58; ' '=0.28
}
function Measure-Text([string]$text, [double]$size, [double]$spacing) {
    $w = 0.0
    foreach ($ch in $text.ToCharArray()) {
        $k = [string]$ch
        # PowerShell hashtables are case-insensitive, so lowercase v is special-cased.
        $a = if ($k -ceq 'v') { 0.50 }
             elseif ($adv.ContainsKey($k)) { $adv[$k] }
             else { 0.60 }
        $w += $a * $size + $spacing
    }
    return [math]::Round($w, 1)
}

$padL = 12; $icon = 14; $iconGap = 8; $labelGap = 12; $padR = 14
$labelX = $padL + $icon + $iconGap   # 34

$badges = @(
    @{ File = 'release.svg'; Icon = 'tag';     Text = 'RELEASE';    Value = "v$version"; Color = '#4AC26B' }
    @{ File = 'license.svg'; Icon = 'doc';     Text = 'LICENSE';    Value = 'MIT';       Color = '#6CB6FF' }
    @{ File = 'windows.svg'; Icon = 'window';  Text = 'WINDOWS';    Value = '10 / 11';   Color = '#8AB4F8' }
    @{ File = 'go.svg';      Icon = 'orbit';   Text = 'GO';         Value = '1.27+';     Color = '#5DD0DB' }
    @{ File = 'mygo.svg';    Icon = 'layers';  Text = 'BUILT WITH'; Value = 'MYGO';      Color = '#B692F6' }
)

$icons = @{
    tag    = '<path d="M2.2 2.2h4.4L12 7.6 6.6 13H2.2Z"/><circle cx="4.7" cy="4.7" r="0.95" fill="ACCENT" stroke="none"/>'
    doc    = '<path d="M3.2 1.8h4.8l2.8 2.8v7.6H3.2Z"/><path d="M8 1.8v2.8h2.8M5.4 7.4h3.2M5.4 9.8h3.2"/>'
    window = '<rect x="2.2" y="2.2" width="4.2" height="4.2" rx="0.7" fill="ACCENT" stroke="none"/><rect x="7.6" y="2.2" width="4.2" height="4.2" rx="0.7" fill="ACCENT" stroke="none"/><rect x="2.2" y="7.6" width="4.2" height="4.2" rx="0.7" fill="ACCENT" stroke="none"/><rect x="7.6" y="7.6" width="4.2" height="4.2" rx="0.7" fill="ACCENT" stroke="none"/>'
    orbit  = '<circle cx="7" cy="7" r="4.5"/><circle cx="7" cy="7" r="1.25" fill="ACCENT" stroke="none"/><circle cx="11.2" cy="2.8" r="1.05" fill="ACCENT" stroke="none"/>'
    layers = '<path d="M7 2.2 12.6 5 7 7.8 1.4 5Z"/><path d="m1.8 8.4 5.2 2.6 5.2-2.6"/>'
}

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)

foreach ($b in $badges) {
    $labelW = Measure-Text $b.Text 10 1.1
    $valueW = Measure-Text $b.Value 12 0.2
    $valueX = $labelX + $labelW + $labelGap
    $w = $valueX + $valueW + $padR
    $ic = $icons[$b.Icon].Replace('ACCENT', $b.Color)
    $svg = @"
<svg xmlns="http://www.w3.org/2000/svg" width="$([math]::Ceiling($w))" height="32" viewBox="0 0 $([math]::Ceiling($w)) 32" role="img" aria-label="$($b.Text) $($b.Value)">
  <rect x="0.5" y="0.5" width="$([math]::Ceiling($w) - 1)" height="31" rx="15.5" fill="$surface" stroke="$border"/>
  <g transform="translate($padL 9)" fill="none" stroke="$($b.Color)" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">$ic</g>
  <text x="$labelX" y="16" dominant-baseline="central" $font font-size="10" font-weight="600" letter-spacing="1.1" fill="$label">$($b.Text)</text>
  <text x="$valueX" y="16" dominant-baseline="central" $font font-size="12" font-weight="650" letter-spacing="0.2" fill="$value">$($b.Value)</text>
</svg>
"@
    [System.IO.File]::WriteAllText((Join-Path $outDir $b.File), $svg, $utf8NoBom)
    "wrote $($b.File) ($([math]::Ceiling($w))x32)"
}

# Download pill: flat, confident green with a soft top highlight.
$dlText = 'DOWNLOAD FOR WINDOWS'
$dlTextW = Measure-Text $dlText 12.5 0.8
$dlPadL = 18; $dlIcon = 14; $dlGap = 12; $dlPadR = 18
$dlTextX = $dlPadL + $dlIcon + $dlGap
$dlW = $dlTextX + $dlTextW + $dlPadR
$dlWc = [math]::Ceiling($dlW)
$dl = @"
<svg xmlns="http://www.w3.org/2000/svg" width="$dlWc" height="40" viewBox="0 0 $dlWc 40" role="img" aria-label="Download for Windows">
  <defs>
    <linearGradient id="sheen" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="#ffffff" stop-opacity="0.10"/>
      <stop offset="1" stop-color="#ffffff" stop-opacity="0"/>
    </linearGradient>
  </defs>
  <rect x="0.5" y="0.5" width="$($dlWc - 1)" height="39" rx="19.5" fill="#238636" stroke="#1A7F37"/>
  <rect x="1" y="1" width="$($dlWc - 2)" height="19" rx="19" fill="url(#sheen)"/>
  <g transform="translate($dlPadL 13)" fill="none" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
    <path d="M7 1.6v7.6M4.2 6.6 7 9.4l2.8-2.8M2.4 12.2h9.2"/>
  </g>
  <text x="$dlTextX" y="20.5" dominant-baseline="central" $font font-size="12.5" font-weight="650" letter-spacing="0.8" fill="#FFFFFF">$dlText</text>
</svg>
"@
[System.IO.File]::WriteAllText((Join-Path $outDir 'download.svg'), $dl, $utf8NoBom)
"wrote download.svg (${dlWc}x40)"
