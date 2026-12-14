# Development

## Running from source

Needs Go 1.27.5 or newer (see `go.mod`).

```powershell
go run .
```

Set `TLR_HEADLESS=1` to serve the loopback API without opening a window — handy for tests, the parity oracle and scripting:

```powershell
$env:TLR_HEADLESS = "1"
go run .
```

**Python fallback:** the previous Python implementation remains in-tree as a fallback until one release after Go parity is confirmed in the wild, and will then be removed. Until then, `scripts\build.bat` still builds the Python app for comparison/oracle use.

## Tests

From the repo root:

```powershell
go test ./...
```

**Parity checks:** the cross-backend parity oracle and live gate scripts live under `scripts/` — `mygo-parity-oracle.py`, plus `mygo-live-gate.py`, `mygo-preview-gate.py`, `mygo-autorecord-gate.py` and `mygo-check-user.py`. They run the Go build headless, compare it against the Python implementation, and exercise live checks, preview, recording and auto-record.

## Building

`go build -o TikTokLiveRecorder.exe .` produces the single Go binary (the web UI is embedded). Release packaging bundles that exe with `ffmpeg.exe`, `licenses\` and `README.txt` at the folder root into the portable zip, and builds the Windows installer from the same exe. A build gains the test-build marker only from an explicit `TLR_TEST_BUILD=1` (or a `test_build` marker file beside the exe), so an official release can never pick the notice up by accident.

Anything built with `TLR_TEST_BUILD=1` says so explicitly inside the app: the window title, the boot screen, a sidebar badge and a persistent banner all read **TEST BUILD**. Set `TLR_TEST_BUILD=0` to keep the notice off a local build. Official release builds never carry the TEST BUILD tag.

## Releasing

Bump `Version` in `internal/state/state.go` (or stamp it at build time with `-ldflags "-X github.com/fervids/Live-Recorder-Studio/internal/state.Version=X.Y.Z"`), update `README.md` and add `docs/releases/vX.Y.Z.md`, commit, and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release, and the release is signed with the project update key for the signed delta auto-updater. You can set the `FFMPEG_SHA256` repo variable to pin the FFmpeg bundle CI uses.

## Code signing (optional)

There is no Authenticode certificate yet, so release exes stay unsigned (SmartScreen warns on first download) while still getting Sigstore attestations and update-key signatures. If a certificate is added later, the `SIGNING_CERTIFICATE_BASE64` / `SIGNING_CERT_PASSWORD` repo-secrets flow (`scripts\set-signing-secrets.ps1`) can Authenticode-sign the exe.

## Layout

- `main.go` — entry point: embeds the web UI (`src/gui/webapp/web/`), opens the SQLite state store and serves the loopback API in a MyGo window.
- `internal/server/` — loopback HTTP API routes.
- `internal/state/` + `internal/store/` — state and SQLite persistence (WAL hardening, backup/restore).
- `internal/paths/` — paths and data locations.
- `internal/tiktok/`, `internal/recorder/`, `internal/scheduler/`, `internal/liveinfo/` — TikTok API, capture, auto-record, live status.
- `internal/cookiehelper/` — guided cookie helper.
- `internal/updater/` — signed MyGo auto-updates.
- `internal/telemetry/` — anonymous telemetry queue and send.
- `internal/videoedit/` — trimming, optimize, repair.
- `internal/stream/` — stream/proxy helpers, HLS playlist rewriting.
- `internal/discordrpc/` — Discord Rich Presence IPC.
- `internal/ffconv/`, `internal/recordings/`, `internal/httpclient/`, `internal/fingerprint/`, `internal/pacing/`, `internal/metrics/` — FFmpeg subprocess, recording files, browser-identity HTTP, pacing, request metrics.
- The private monitoring dashboard, telemetry Worker and D1 schema live in `admin/` (see `admin/README.md` for deployment).

## Dependencies

The Go modules in `go.mod` — MyGo for the window, tray and updater, `modernc.org/sqlite` for state, `utls` / `golang.org/x/net` for the browser-identity HTTP layer. FFmpeg runs as a bundled subprocess (`ffmpeg.exe`).

## FFmpeg lookup order

`ffmpeg_path` in settings, then `ffmpeg` on `PATH`, then a bundled or standard install. An explicit setting always wins.

## Preview pipeline

The preview plays the CDN rendition directly in WebView2 using HLS/mpegts.js. Recording writes the stream to disk and normalizes timestamps before FFmpeg converts to MP4. If no encoder is available only conversion breaks, preview keeps working.
