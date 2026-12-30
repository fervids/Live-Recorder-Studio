# Development

## Running from source

Needs Go 1.27.3 or newer (see `go.mod`).

```powershell
go run .
```

Set `TLR_HEADLESS=1` to serve the loopback API without opening a window — handy for tests, the parity oracle and scripting:

```powershell
$env:TLR_HEADLESS = "1"
go run .
```

## Tests

From the repo root:

```powershell
go vet ./...
go test ./...
```

## Building

`go build -o TikTokLiveRecorder.exe .` produces the single Go binary (the web UI in `web/` is embedded). Official releases are packaged with `scripts\build-go.ps1` (`go tool mygo build`), which bundles the exe with `ffmpeg.exe`, `licenses\` and `README.txt` into the portable zip and builds the Windows installer plus signed update files from the same exe. A build gains the test-build marker only from an explicit `TLR_TEST_BUILD=1` (or a `test_build` marker file beside the exe), so an official release can never pick the notice up by accident.

Anything built with `TLR_TEST_BUILD=1` says so explicitly inside the app: the window title, the boot screen, a sidebar badge and a persistent banner all read **TEST BUILD**. Set `TLR_TEST_BUILD=0` to keep the notice off a local build. Official release builds never carry the TEST BUILD tag.

Test builds never send telemetry, even with the setting on: the app checks `TLR_TEST_BUILD` and the `test_build` marker beside the exe before creating a telemetry client, and the collector drops any batch carrying `X-TLR-Test-Build: 1`.

## Releasing

`.github/workflows/release.yml` prepares releases. Each push to `main` updates one release pull request (branch `release/next`) with the next version, every file that shows it, and notes drafted from the `feat`, `fix` and `perf` commits since the last tag. Edit `docs/releases/vX.Y.Z.md` in that pull request before merging; edits are kept when more changes arrive. Merging it creates the tag and starts the release build, which publishes to users. The `admin`, `site`, `ci` and `release` commit scopes are left out because they do not ship in the app.

To release by hand instead, bump `Version` in `internal/state/state.go` and `version` in `mygo.json` (they must match; `scripts\build-go.ps1` checks), update `README.md` and `assets/badges/release.svg`, and add `docs/releases/vX.Y.Z.md` with just the highlights (see `docs/releases/TEMPLATE.md`). `scripts/release-notes.ps1` turns those highlights into the published GitHub release notes (with a clear download table and an explanation of the technical assets) and into `CHANGELOG.md`, which MyGo embeds for the in-app release notes window. Commit and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release, and the release is signed with the project update key for the signed delta auto-updater. CI bundles one pinned FFmpeg build and fails if its SHA-256 does not match; see "Updating the bundled FFmpeg" in `CONTRIBUTING.md` to change it.

## Code signing (optional)

There is no Authenticode certificate yet, so release exes stay unsigned (SmartScreen warns on first download) while still getting Sigstore attestations and update-key signatures. If a certificate is added later, the `SIGNING_CERTIFICATE_BASE64` / `SIGNING_CERT_PASSWORD` repo-secrets flow (`scripts\set-signing-secrets.ps1`) can Authenticode-sign the exe.

## Layout

- `main.go` — entry point: embeds the web UI (`web/`), opens the SQLite state store and serves the loopback API in a MyGo window.
- `internal/server/` — loopback HTTP API routes.
- `internal/state/` + `internal/store/` — state and SQLite persistence (WAL hardening, backup/restore).
- `internal/paths/` — paths and data locations.
- `internal/tiktok/`, `internal/recorder/`, `internal/scheduler/`, `internal/liveinfo/` — TikTok API, capture, auto-record, live status.
- `internal/cookiehelper/` — guided cookie helper.
- `internal/updater/` — signed MyGo auto-updates.
- `internal/telemetry/` — usage telemetry queue and send.
- `internal/videoedit/` — trimming, optimize, repair.
- `internal/stream/` — stream/proxy helpers, HLS playlist rewriting.
- `internal/discordrpc/` — Discord Rich Presence IPC.
- `internal/ffconv/`, `internal/recordings/`, `internal/httpclient/`, `internal/fingerprint/`, `internal/pacing/`, `internal/metrics/` — FFmpeg subprocess, recording files, browser-identity HTTP, pacing, request metrics.
- The private monitoring dashboard, telemetry Worker and D1 schema live in `admin/` (see `admin/README.md` for deployment).

## Dependencies

The Go modules in `go.mod` — MyGo for the window, tray and updater, `modernc.org/sqlite` for state, `utls` / `golang.org/x/net` for the browser-identity HTTP layer. FFmpeg runs as a bundled subprocess (`ffmpeg.exe`).

## FFmpeg lookup order

`ffmpeg_path` in settings (a name on PATH such as `ffmpeg` / `ffmpeg.exe`, or a binary inside the app folder), then `ffmpeg` on `PATH`, then a bundled or standard install. An explicit setting always wins.

## Preview pipeline

The preview plays the CDN rendition directly in WebView2 using HLS/mpegts.js. Recording writes the stream to disk and normalizes timestamps before FFmpeg converts to MP4. If no encoder is available only conversion breaks, preview keeps working.
