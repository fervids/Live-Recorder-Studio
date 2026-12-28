# Installation

You need Windows 10/11 and the WebView2 Runtime (most machines already have it because Edge ships with it).

## Download a release

Each release ships two artifacts — pick either one, both only from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest):

1. **The Windows installer** (`tiktok-live-recorder-studio-setup-<version>-amd64.exe`) — run it and follow the prompts. It installs the app, and the app then offers signed auto-updates (see [Updates](Updates.md)).
2. **Portable zip** — `TikTokLiveRecorder-vX.Y.Z-win64.zip` (with a matching `.zip.sha256`). Unzip it and you get one `TikTokLiveRecorder-vX.Y.Z-win64` folder; move or keep it anywhere, e.g. `C:\Tools\TikTokLiveRecorder`. No Python needed. Run `TikTokLiveRecorder.exe` from the folder.

Keep the portable folder together: `TikTokLiveRecorder.exe` (a Go binary) sits at the folder root next to the bundled `ffmpeg.exe`, `licenses\` holds the app, FFmpeg and third-party notices, and `README.txt` inside the folder is a compact quick start. To uninstall the portable build, delete the folder; the installer build uninstalls like any other Windows app.

FFmpeg is bundled in the release zip and installed by the installer. If yours is missing it, install [FFmpeg](https://ffmpeg.org/download.html) yourself and add its `bin` folder to `PATH`, or set **Settings → ffmpeg_path** to a name on PATH (`ffmpeg` / `ffmpeg.exe`) or a binary inside the app folder (relative paths with spaces are fine).

> **Only download from this repo's Releases page.** Lookalike sites and "mirror" download buttons are a common way to spread malware. See [Verifying downloads](#verifying-downloads).

## Verifying downloads

The exe isn't code-signed (no certificate yet) — it's now a Go binary, but unsigned is unsigned — so Windows SmartScreen shows "Unknown publisher".

1. **Check the URL.** It should start with `github.com/fervids/Live-Recorder-Studio/releases`.
2. **Compare the SHA-256.** Each zip has a `.sha256` file next to it:

   ```powershell
   $zip = "TikTokLiveRecorder-vX.Y.Z-win64.zip"
   (Get-FileHash $zip -Algorithm SHA256).Hash.ToLowerInvariant()
   Get-Content "$zip.sha256"
   ```

   The two outputs must match exactly.
3. **Check the build attestation.** With the [GitHub CLI](https://cli.github.com/):

   ```powershell
   gh attestation verify TikTokLiveRecorder-vX.Y.Z-win64.zip --repo fervids/Live-Recorder-Studio
   ```

   It should say verified and name this repository. The raw bundle is also attached to each release as `release-attestation.sigstore.json`.

If you ever get a build that is Authenticode-signed, you can also check **Properties → Digital Signatures** on the exe.

Don't click "Run anyway" unless steps 1 to 3 check out. If you can't verify it, run from source instead.

The in-app updater (MyGo) only talks to GitHub Releases over HTTPS and only from its allow-listed hosts. When a newer release exists it offers an install-and-restart in the banner: it downloads a signed delta update, verifies the signature against the project update key before applying anything, and restarts into the new version. Those signatures are the project's update key, not Authenticode — there is no code-signing certificate yet, so SmartScreen may still warn on a first download.

## Running from source

Needs Go 1.27.5 or newer:

```powershell
go run .
```

See [Development](Development.md). Set `TLR_HEADLESS=1` for headless/API-only runs.