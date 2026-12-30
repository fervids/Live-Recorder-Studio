<#
.SYNOPSIS
  Regenerates the README badges in assets/badges/ (custom SVGs, no shields.io).

.DESCRIPTION
  Badges: a dark tile with an icon and label, and a tinted value.
  Buttons: Download is filled in the app's cyan; Ko-fi is outlined, so there
  is one obvious thing to click.

  Text is pinned to its measured width with textLength, so a badge looks the
  same whichever font the viewer has. The release version is read from
  internal/state/state.go (source of truth).

  Run:  pwsh scripts/make_badges.ps1    (or powershell -File scripts\make_badges.ps1)
#>
$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot
$outDir = Join-Path $root 'assets/badges'

$stateGo = Get-Content (Join-Path $root 'internal/state/state.go') -Raw
if ($stateGo -notmatch 'var Version = "([^"]+)"') { throw 'Version not found in internal/state/state.go' }
$version = $Matches[1]

$font = 'font-family="Segoe UI, -apple-system, Helvetica Neue, Arial, sans-serif"'

# Text y is a baseline: tile middle + 0.35 x font size centres the capitals.
# Average advance in em for semibold sans text; textLength absorbs the rest.
function Measure-Text([string]$text, [double]$size) {
    $em = 0.0
    foreach ($ch in $text.ToCharArray()) {
        $em += if (' .-/ilI'.Contains([string]$ch)) { 0.31 } elseif ('mwMW'.Contains([string]$ch)) { 0.88 }
               elseif ([char]::IsUpper($ch)) { 0.68 } else { 0.53 }
    }
    return [math]::Round($em * $size, 1)
}
function Write-Svg([string]$file, [int]$w, [int]$h, [string]$aria, [string]$body) {
    $svg = "<svg xmlns=`"http://www.w3.org/2000/svg`" width=`"$w`" height=`"$h`" viewBox=`"0 0 $w $h`" role=`"img`" aria-label=`"$aria`">`n$body`n</svg>`n"
    [IO.File]::WriteAllText((Join-Path $outDir $file), $svg, (New-Object Text.UTF8Encoding $false))
    "wrote $file (${w}x$h)"
}

# --- Badges (icons on a 14px grid) ----------------------------------------------
$badges = @(
    @{ File = 'release.svg'; Label = 'Release'; Value = "v$version"; Color = '#62D8EF'; Icon = '<path d="M2 2h4.6L12 7.4 7.4 12 2 6.6Z"/><path d="M4.6 4.6h.01"/>' }
    @{ File = 'platform.svg'; Label = 'Windows'; Value = '10 / 11'; Color = '#6CB6FF'; Icon = '<path d="M1.8 2.4h10.4v7.2H1.8ZM4.6 12.2h4.8M7 9.6v2.6"/>' }
    @{ File = 'license.svg'; Label = 'License'; Value = 'MIT'; Color = '#7EE2A8'; Icon = '<path d="M3 1.6h5l3 3v7.8H3ZM5.4 7h3.2M5.4 9.6h3.2"/>' }
    @{ File = 'nks-hub.svg'; Label = 'Listed in'; Value = 'NKS Hub'; Color = '#F2C14E'; Icon = '<path d="M3.6 1.8h6.8v10.4L7 9.6l-3.4 2.6Z"/>' }
    @{ File = 'mygo.svg'; Label = 'Listed in'; Value = 'MyGo Showcase'; Color = '#C4A7FF'; Icon = '<path d="M1.8 2.6h10.4v8.8H1.8ZM1.8 5.4h10.4M3.8 4h.01"/>' }
    @{ File = 'awesome-local-first.svg'; Label = 'Listed in'; Value = 'Awesome Local-First'; Color = '#FF9EC7'; Icon = '<path d="M7 1.8l1.6 3.4 3.7.5-2.7 2.6.7 3.7L7 10.2 3.7 12l.7-3.7L1.7 5.7l3.7-.5Z"/>' }
)
foreach ($b in $badges) {
    $lw = Measure-Text $b.Label 12
    $vw = Measure-Text $b.Value 12
    $split = 32 + $lw + 10
    $w = [math]::Ceiling($split + 10 + $vw + 12)
    Write-Svg $b.File $w 28 "$($b.Label) $($b.Value)" @"
  <clipPath id="c"><rect width="$w" height="28" rx="7"/></clipPath>
  <g clip-path="url(#c)"><rect width="$w" height="28" fill="#161B22"/><rect x="$split" width="$w" height="28" fill="$($b.Color)" fill-opacity="0.16"/></g>
  <rect x="0.5" y="0.5" width="$($w - 1)" height="27" rx="6.5" fill="none" stroke="$($b.Color)" stroke-opacity="0.4"/>
  <g transform="translate(11 7)" fill="none" stroke="$($b.Color)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">$($b.Icon)</g>
  <text x="32" y="18.2" $font font-size="12" font-weight="500" fill="#B4BDC8" textLength="$lw">$($b.Label)</text>
  <text x="$($split + 10)" y="18.2" $font font-size="12" font-weight="700" fill="$($b.Color)" textLength="$vw">$($b.Value)</text>
"@
}

# --- Buttons (icons on a 20px grid) -----------------------------------------------
$buttons = @(
    @{ File = 'download.svg'; Text = 'Download for Windows'; Fill = '#62D8EF'; Stroke = '#62D8EF'; Ink = '#06222A'; Icon = '<path d="M10 3v9.5M6 9l4 4 4-4M3.5 16.5h13"/>' }
    @{ File = 'kofi-button.svg'; Text = 'Support on Ko-fi'; Fill = '#161B22'; Stroke = '#FF7A78'; Ink = '#FF9C9A'; Icon = '<path d="M10 16.5S3 12.4 3 7.7A3.7 3.7 0 0 1 10 6a3.7 3.7 0 0 1 7 1.7c0 4.7-7 8.8-7 8.8Z"/>' }
)
foreach ($b in $buttons) {
    $tw = Measure-Text $b.Text 15
    $w = [math]::Ceiling(48 + $tw + 20)
    Write-Svg $b.File $w 44 $b.Text @"
  <rect x="0.75" y="0.75" width="$($w - 1.5)" height="42.5" rx="10" fill="$($b.Fill)" stroke="$($b.Stroke)" stroke-width="1.5"/>
  <g transform="translate(18 12)" fill="none" stroke="$($b.Ink)" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">$($b.Icon)</g>
  <text x="48" y="27.25" $font font-size="15" font-weight="700" fill="$($b.Ink)" textLength="$tw">$($b.Text)</text>
"@
}
