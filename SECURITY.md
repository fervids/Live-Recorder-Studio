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
gh attestation verify TikTokLiveRecorder-vX.Y.Z-win64.zip --repo fervids/Live-Recorder-Studio
```

See [Verifying downloads](README.md#verifying-downloads) for the full checklist,
including how to read the SmartScreen "Unknown publisher" warning and how to
check a digital signature when one is present. The in-app updater downloads
signed delta updates from GitHub Releases, verifies the signature against
the project update key before applying anything, and refuses updates that
fail verification. Manual downloads (installer or portable zip) are not
covered by that signature check, so verify any manually downloaded release
as described above before running it. Unsigned builds keep the
SmartScreen warning until a paid Authenticode certificate is configured.

## If your antivirus flags the app

Behavioral sandboxes and heuristic antivirus engines regularly flag this app (for example a high Triage score with `TROJAN`/`SPYWARE` tags). The flagged behaviors are documented features: a signature-verified self-updater that downloads and relaunches updated binaries, a bundled `ffmpeg.exe`, a WebView2-hosted window whose browser child processes probe the registry, an opt-in cookie helper that reads TikTok cookies from a private Edge window over loopback-only remote debugging, and an update check at startup. Telemetry is on by default and can be turned off in Settings. There is no persistence mechanism, process injection, or credential collection beyond the user-started cookie helper; the local server binds `127.0.0.1` only. The one exception is opt-in Phone access, which listens on port 47800 for the local network, requires pairing and serves the app through an allowlist of routes that never returns saved secrets. It is plain HTTP.

If a product quarantines the app anyway:

1. Verify your download as described above (SHA-256 + Sigstore attestation). If the hashes don't match the release, delete the file — you may have a lookalike.
2. Submit the exact file as a false positive to the vendor (Microsoft: <https://www.microsoft.com/en-us/wdsi/filesubmission>; VirusTotal detections link to each vendor's submission page). Unsigned binaries take longer to clear, so include that the build provenance is attested and point at this repo.
3. Sandbox analysts: the `Downloads MZ/PE`, `Executes dropped EXE`, and `Loads dropped DLL` signatures match the signed updater relaunch and WebView2 runtime; the registry/network discovery signatures come from the `msedgewebview2.exe` child tree. See `wiki/Troubleshooting.md`.

## Reporting a vulnerability

If you find a security issue, please open a private report using GitHub's
"Report a vulnerability" button on the repository's Security tab, or contact the
maintainers through GitHub directly. Do not post exploit details in a public
issue. Include the affected version, reproduction steps, and impact.
