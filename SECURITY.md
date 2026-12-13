# Security policy

## Downloading safely

Only download releases from the official
[GitHub Releases page](https://github.com/fervids/TikTokLiveRecorderStudio/releases).
Never use mirrors, ads, or third-party "Download" buttons. Every release archive
has a matching `.sha256` checksum file; verify it before running the executable:

```powershell
$zip = "TikTokLiveRecorder-vX.Y.Z-win64.zip"
(Get-FileHash $zip -Algorithm SHA256).Hash.ToLowerInvariant()
Get-Content "$zip.sha256"
```

Every release also carries a free Sigstore build-provenance attestation. Verify
it with the GitHub CLI:

```powershell
gh attestation verify TikTokLiveRecorder-vX.Y.Z-win64.zip --repo fervids/TikTokLiveRecorderStudio
```

See [Verifying downloads](README.md#verifying-downloads) for the full checklist,
including how to read the SmartScreen "Unknown publisher" warning and how to
check a digital signature when one is present. The in-app updater only
announces a newer release and links to it; it does not download or install
packages, so verify any manually downloaded release as described above
before running it. Unsigned builds keep the
SmartScreen warning until a paid Authenticode certificate is configured.

## Reporting a vulnerability

If you find a security issue, please open a private report using GitHub's
"Report a vulnerability" button on the repository's Security tab, or contact the
maintainers through GitHub directly. Do not post exploit details in a public
issue. Include the affected version, reproduction steps, and impact.
