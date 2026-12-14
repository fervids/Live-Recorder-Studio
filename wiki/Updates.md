# Updates

The app checks for updates once at startup. If there's something newer you'll see a banner:

> **New update: vX.Y.Z** · Install and restart · Later

Choosing **Install and restart** downloads a signed delta update via the MyGo updater, verifies its signature against the project update key before applying anything, applies it and restarts into the new version. Releases are signed with that project update key — not Authenticode, since there is no code-signing certificate yet, so SmartScreen may still warn on a first download. **Later** hides the banner until next launch. You can also check for updates yourself, or turn the startup check off, in Settings. Manual installs from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest) (installer or portable zip) stay available either way — verify those downloads as described in [Installation → Verifying downloads](Installation.md#verifying-downloads) first.

The in-app updater (MyGo) only talks to GitHub Releases over HTTPS and only from its allow-listed hosts.

## Release process (maintainer)

Bump `Version` in `internal/state/state.go` (or stamp it at build time with `-ldflags "-X github.com/fervids/Live-Recorder-Studio/internal/state.Version=X.Y.Z"`), update `README.md` and add `docs/releases/vX.Y.Z.md`, commit, and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release, and the release is signed with the project update key for the signed delta auto-updater. You can set the `FFMPEG_SHA256` repo variable to pin the FFmpeg bundle CI uses.

## Test builds

Anything built with `TLR_TEST_BUILD=1` says so explicitly inside the app: the window title, the boot screen, a sidebar badge and a persistent banner all read **TEST BUILD**. Set `TLR_TEST_BUILD=0` to keep the notice off a local build. Official release builds never carry the TEST BUILD tag.<|end|><|start|><|start|>write to=assistant<|channel|>analysis<|message|>Created file successfully: wiki/Updates.md