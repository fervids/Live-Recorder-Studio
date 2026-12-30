<#
.SYNOPSIS
Publishes the code-signing secrets used by .github/workflows/build.yml.

.DESCRIPTION
Prompts for a local Authenticode PFX and its password, base64-encodes the PFX,
and sets SIGNING_CERTIFICATE_BASE64 / SIGNING_CERT_PASSWORD on the GitHub repo
with the GitHub CLI. Nothing is echoed to the console.

REQUIREMENTS
  1. An OV/EV Authenticode code-signing certificate exported as .pfx
     (EV gives immediate SmartScreen reputation; OV builds it over time).
  2. GitHub CLI installed (https://cli.github.com/) and authenticated with
     permissions to manage repository secrets: gh auth login
#>
$ErrorActionPreference = 'Stop'

$repo = 'fervids/TikTokLiveRecorderStudio'

if (-not (Get-Command gh -ErrorAction SilentlyContinue)) {
    throw 'GitHub CLI (gh) was not found. Install https://cli.github.com/ then run "gh auth login".'
}

# Redirect stderr so an unauthenticated state does not trip ErrorActionPreference.
gh auth status 2>$null | Out-Null
if ($LASTEXITCODE -ne 0) {
    throw 'gh is not authenticated. Run "gh auth login" and try again.'
}

$pfxPath = Read-Host 'Path to the code-signing PFX'
if (-not (Test-Path -LiteralPath $pfxPath)) {
    throw "PFX not found: $pfxPath"
}

$securePassword = Read-Host 'PFX password' -AsSecureString
$password = [Runtime.InteropServices.Marshal]::PtrToStringAuto(
    [Runtime.InteropServices.Marshal]::SecureStringToBSTR($securePassword)
)

try {
    $bytes = [IO.File]::ReadAllBytes((Resolve-Path -LiteralPath $pfxPath).Path)
    $base64 = [Convert]::ToBase64String($bytes)

    Write-Host '[i] Setting SIGNING_CERTIFICATE_BASE64...'
    $base64 | gh secret set SIGNING_CERTIFICATE_BASE64 --repo $repo 2>$null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to set SIGNING_CERTIFICATE_BASE64' }

    Write-Host '[i] Setting SIGNING_CERT_PASSWORD...'
    $password | gh secret set SIGNING_CERT_PASSWORD --repo $repo 2>$null
    if ($LASTEXITCODE -ne 0) { throw 'Failed to set SIGNING_CERT_PASSWORD' }
}
finally {
    $password = $null
    $base64 = $null
    $securePassword.Dispose()
}

Write-Host '[OK] Secrets configured.'
Write-Host '[i] Push a version tag (for example v7.7.2) to trigger a signed release build.'
Write-Host '[i] Leave the old unsigned dist/TikTokLiveRecorder-v7.7.1-win64.zip unpublished.'
