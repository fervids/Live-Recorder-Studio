# Development

## Running from source

```powershell
python -m venv .venv
.venv\Scripts\python.exe -m pip install -r requirements.txt
.venv\Scripts\python.exe gui.py
```

Needs Python 3.11 or newer.

## Tests

From the repo root:

```powershell
.venv\Scripts\python.exe -m unittest discover -s tests -t .
```

## Building

`scripts\build.bat` makes `dist\TikTokLiveRecorder-vX.Y.Z-win64\`, a matching zip and a `.zip.sha256`. The folder is deliberately minimal: `TikTokLiveRecorder.exe`, `README.txt`, `licenses\` and `_internal\`. The zip contains that folder itself, so extracting it never scatters files. It's a one-folder PyInstaller build, so ship the whole folder. A build gains the test-build marker only from the `testing` branch or an explicit `TLR_TEST_BUILD=1`, and between staging the bundle the script verifies the marker agrees with the build kind, so an official release can never pick the notice up by accident.

## Releasing

Bump the version in `pyproject.toml`, `version_info.txt`, `src/utils/enums.py`, `scripts/build.bat`, `src/gui/webapp/web/index.html`, and `src/gui/webapp/web/app.js`, update `README.md` and add `docs/releases/vX.Y.Z.md`, commit, and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release. You can set the `FFMPEG_SHA256` repo variable to pin the FFmpeg bundle CI uses.

## Code signing (optional)

Add the base64 PFX and password as the `SIGNING_CERTIFICATE_BASE64` and `SIGNING_CERT_PASSWORD` repo secrets and CI will Authenticode-sign the exe. `scripts\set-signing-secrets.ps1` can set them from a local PFX if you have the GitHub CLI signed in. Without a cert, builds stay unsigned but still get Sigstore attestations.

## Layout

- `src/gui/webapp/` — loopback API (`server.py`), state (`state.py`, `storage.py`), paths (`paths.py`), launcher (`launcher.py`), guided cookie helper (`cookie_import.py`), update checker/updater (`updater.py`), anonymous telemetry (`telemetry.py`) and the web UI (`web/`).
- Trimming lives in `video_editor.py`.
- The private monitoring dashboard, telemetry Worker and D1 schema live in `admin/` (see `admin/README.md` for deployment).

## Dependencies

`curl_cffi` and `requests` for HTTP, `pywebview` for the WebView2 window, `telethon` for optional Telegram upload, `ffmpeg-python` for some legacy conversion helpers.

## FFmpeg lookup order

`ffmpeg_path` in settings, then `ffmpeg` on `PATH`, then a bundled or standard install (including `imageio-ffmpeg` if present). An explicit setting always wins.

## Preview pipeline

The preview plays the CDN rendition directly in WebView2 using HLS/mpegts.js. Recording writes the stream to disk and normalizes timestamps before FFmpeg converts to MP4. If no encoder is available only conversion breaks, preview keeps working.<|end|><|start|><|start|>write to=assistant<|channel|>analysis<|message|>Created file successfully: wiki/Development.md