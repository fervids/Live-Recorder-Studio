# Installation

You need Windows 10/11 and the WebView2 Runtime (most machines already have it because Edge ships with it).

## Download a release

1. Grab `TikTokLiveRecorder-vX.Y.Z-win64.zip` from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest).
2. Unzip it. You get one `TikTokLiveRecorder-vX.Y.Z-win64` folder; move or keep it anywhere, e.g. `C:\Tools\TikTokLiveRecorder`. No Python needed.
3. Run `TikTokLiveRecorder.exe`.

Keep the folder together: the exe needs `_internal`, and `licenses` holds the app, FFmpeg and third-party notices. `README.txt` inside the folder is a compact quick start. To uninstall, delete the folder.

FFmpeg is bundled in the release zips. If yours is missing it, install [FFmpeg](https://ffmpeg.org/download.html) yourself or point to it in **Settings → ffmpeg_path** (spaces in the path are fine).

> **Only download from this repo's Releases page.** Lookalike sites and "mirror" download buttons are a common way to spread malware. See [Verifying downloads](#verifying-downloads).

## Verifying downloads

The exe isn't code-signed (no certificate), so Windows SmartScreen shows "Unknown publisher".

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

The in-app updater only talks to GitHub Releases over HTTPS and only from its allow-listed hosts, to check whether a newer release exists. It announces the update in a banner with an **Open release** link; it does not download or install anything.

## Running from source

```powershell
python -m venv .venv
.venv\Scripts\python.exe -m pip install -r requirements.txt
.venv\Scripts\python.exe gui.py
```

Needs Python 3.11 or newer. See [Development](Development.md).