<#
.SYNOPSIS
  Prepare the next release: pick the version, draft its notes, sync every
  file that shows the version.

.DESCRIPTION
  Used by .github/workflows/release.yml to maintain the release pull request;
  it only edits files and never commits, tags or publishes.

  The version comes from the Conventional Commits since the last tag. feat,
  fix and perf are all a patch release. For a bigger step, put a
  "Release: minor" or "Release: major" line in a commit body; a breaking
  change is always major. Other types, and the admin, site, ci and release
  scopes, do not ship in the app and are ignored. Notes already on -PreviousRef are kept as they are, so edits made
  in the pull request survive; only newer commits are added below them.

  Writes "version=X.Y.Z" (blank when there is nothing to release) to
  GITHUB_OUTPUT when that is set.

.EXAMPLE
  pwsh -File scripts/prepare-release.ps1 -PreviousRef origin/release/next
#>
[CmdletBinding()]
param([string]$PreviousRef = '')

$ErrorActionPreference = 'Stop'
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Set-Location $RepoRoot
$Utf8 = New-Object System.Text.UTF8Encoding $false
[Console]::OutputEncoding = $Utf8

function Invoke-Git {
  $out = & git @args
  if ($LASTEXITCODE -ne 0) { throw "git $($args -join ' ') failed with exit code $LASTEXITCODE" }
  return ($out -join "`n")
}
function Test-Ancestor([string]$commit, [string]$of) {
  & git merge-base --is-ancestor $commit $of
  return $LASTEXITCODE -eq 0
}
function Get-AppVersion([string]$source) {
  if ($source -notmatch '(?m)^var Version = "(\d+\.\d+\.\d+)"') { throw 'No Version found in internal/state/state.go.' }
  return $Matches[1]
}
function Write-Result([string]$version) {
  if ($env:GITHUB_OUTPUT) { [IO.File]::AppendAllText($env:GITHUB_OUTPUT, "version=$version`n", $Utf8) }
}

$old = Get-AppVersion ([IO.File]::ReadAllText((Join-Path $RepoRoot 'internal/state/state.go')))
$tag = Invoke-Git describe --tags --abbrev=0 --match 'v[0-9]*' HEAD
if ($tag -ne "v$old") {
  Write-Host "[i] v$old is not tagged yet (last tag: $tag), so its release is still in progress."
  Write-Result ''
  exit 0
}

# --- Commits since the last release -------------------------------------------
$level = 0
$changes = @()
$log = Invoke-Git log --no-merges --reverse '--format=%H' "$tag..HEAD"
foreach ($sha in ($log -split "`n" | Where-Object { $_ })) {
  $subject = Invoke-Git log -1 '--format=%s' $sha
  $body = Invoke-Git log -1 '--format=%b' $sha
  if ($subject -cnotmatch '^(feat|fix|perf)(?:\(([^)]*)\))?(!)?:\s*(.+)$') { continue }
  $type, $scope, $bang, $summary = $Matches[1], $Matches[2], $Matches[3], $Matches[4]
  if (@('admin', 'site', 'ci', 'release') -contains $scope) { continue }
  $rank = 1
  if ($body -cmatch '(?m)^Release: minor\s*$') { $rank = 2 }
  if ($bang -or $body -cmatch '(?m)^(BREAKING[ -]CHANGE:|Release: major\s*$)') { $rank = 3 }
  $level = [Math]::Max($level, $rank)

  # "**Summary.** First paragraph of the body", without trailers.
  $summary = ($summary -replace '\s*\(#\d+\)$', '').Trim().TrimEnd('.')
  $summary = $summary.Substring(0, 1).ToUpperInvariant() + $summary.Substring(1)
  $text = ($body -split "`n" | Where-Object { $_ -notmatch '^[A-Za-z][A-Za-z-]*-[A-Za-z-]+: ' }) -join "`n"
  $first = (($text.Trim() -split "\n\s*\n")[0] -replace '\s+', ' ').Trim()
  $changes += @{ Sha = $sha; Note = "- **$summary.** $first".TrimEnd() }
}
if ($changes.Count -eq 0) {
  Write-Host "[i] Nothing to release since $tag."
  Write-Result ''
  exit 0
}

$v = [version]$old
$next = switch ($level) {
  3 { [version]::new($v.Major + 1, 0, 0) }
  2 { [version]::new($v.Major, $v.Minor + 1, 0) }
  default { [version]::new($v.Major, $v.Minor, $v.Build + 1) }
}

# --- Keep notes already in the pull request -------------------------------------
$notes = ''
if ($PreviousRef) {
  $draft = [version](Get-AppVersion (Invoke-Git show "${PreviousRef}:internal/state/state.go"))
  if ($draft -gt $v) { # otherwise the branch is left over from an earlier release
    $marker = Invoke-Git log -1 '--grep=^Release-Base: ' '--format=%B' $PreviousRef
    if ($marker -match '(?m)^Release-Base: ([0-9a-f]{40})\s*$' -and (Test-Ancestor $Matches[1] 'HEAD')) {
      $since = $Matches[1]
      $notes = (Invoke-Git show "${PreviousRef}:docs/releases/v$draft.md").TrimEnd()
      $changes = @($changes | Where-Object { -not (Test-Ancestor $_.Sha $since) })
      if ($draft -gt $next) { $next = $draft }
    }
  }
}
if (-not $notes) { $notes = '### Highlights' }
foreach ($change in $changes) { $notes += "`n" + $change.Note }
[IO.File]::WriteAllText((Join-Path $RepoRoot "docs/releases/v$next.md"), $notes + "`n", $Utf8)

# --- Sync the version -------------------------------------------------------------
# Each entry must match exactly, so a moved or reworded line fails loudly.
$sync = @(
  @{ File = 'internal/state/state.go'; Text = 'var Version = "{0}"'; Count = 1 }
  @{ File = 'mygo.json'; Text = '"version": "{0}"'; Count = 1 }
  @{ File = 'README.md'; Text = 'v{0}'; Count = 2 }
  @{ File = 'assets/badges/release.svg'; Text = 'v{0}'; Count = 2 }
  @{ File = 'index.html'; Text = '"softwareVersion": "{0}"'; Count = 1 }
  @{ File = 'site/pages/tiktok-live-recorder/index.html'; Text = '"softwareVersion": "{0}"'; Count = 1 }
  @{ File = 'web/app.js'; Text = 'data.version || "{0}"'; Count = 1 }
  @{ File = 'web/index.html'; Text = '<span id="version">{0}</span>'; Count = 1 }
)
foreach ($entry in $sync) {
  $path = Join-Path $RepoRoot $entry.File
  $content = [IO.File]::ReadAllText($path)
  $from = $entry.Text.Replace('{0}', $old)
  $found = [regex]::Matches($content, [regex]::Escape($from) + '(?![\d.]*\d)').Count
  if ($found -ne $entry.Count) { throw "$($entry.File): expected $($entry.Count) of '$from', found $found." }
  [IO.File]::WriteAllText($path, $content.Replace($from, $entry.Text.Replace('{0}', "$next")), $Utf8)
}
& (Join-Path $PSScriptRoot 'release-notes.ps1') -Version "$next"

Write-Host "[i] Prepared v$next (from $tag)."
Write-Result "$next"
# GitHub fails the step on a leftover $LASTEXITCODE from the ancestor checks.
exit 0
