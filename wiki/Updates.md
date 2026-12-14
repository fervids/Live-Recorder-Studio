# Updates

The app checks GitHub Releases once at startup. If there's something newer you'll see a banner:

> **New update: vX.Y.Z** · Open release · Later

The app does not download or install updates itself — there is no in-app installer. **Open release** opens the release page in your browser; download the zip there, verify its SHA-256 against the published `.zip.sha256` checksum (and the build attestation) as described in [Installation → Verifying downloads](Installation.md#verifying-downloads), then extract it over your existing folder and relaunch. **Later** hides the banner until next launch. You can also check manually, or turn the startup check off, in Settings.

The in-app updater only talks to GitHub Releases over HTTPS and only from its allow-listed hosts. It announces the update in a banner with an **Open release** link; it does not download, verify, stage, or install anything. Downloading and installing are manual.

## Release process (maintainer)

Bump the version in `pyproject.toml`, `version_info.txt`, `src/utils/enums.py`, `scripts/build.bat`, `src/gui/webapp/web/index.html`, and `src/gui/webapp/web/app.js`, update `README.md` and add `docs/releases/vX.Y.Z.md`, commit, and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release. You can set the `FFMPEG_SHA256` repo variable to pin the FFmpeg bundle CI uses.

## Test builds

Builds made from the `testing` branch, and anything built with `TLR_TEST_BUILD=1`, say so explicitly inside the app: the window title, the boot screen, a sidebar badge and a persistent banner all read **TEST BUILD**. They are staged under `dist\TikTokLiveRecorder-TESTING-vX.Y.Z-win64\` and CI ships `testing`-branch output as download artifacts only; those builds never reach Releases. Set `TLR_TEST_BUILD=0` to keep the notice off a `testing`-branch build. Official builds can never carry the TEST BUILD tag.<|end|><|start|><|start|>write to=assistant<|channel|>analysis<|message|>Created file successfully: wiki/Updates.md