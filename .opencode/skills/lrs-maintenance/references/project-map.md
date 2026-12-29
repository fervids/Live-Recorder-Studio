# Project map and commands (Live Recorder Studio)

## Identity and architecture

- Module: `github.com/fervids/Live-Recorder-Studio` (`go.mod`, `go 1.27.3`).
- Single Go binary, MyGo/WebView2 window, embedded `web/` UI served by a loopback HTTP API on `127.0.0.1`.
- SQLite state via `modernc.org/sqlite`; bundled `ffmpeg.exe` subprocess for conversion.
- Recording and preview are TikTok-only. Android port is paused. Python backend is gone.
- User-facing human-readable docs live in `README.md`, `wiki/`, `CONTRIBUTING.md`, `SECURITY.md`, `docs/releases/`; historical release notes in `CHANGELOG.md`.

## File map

| Path | Responsibility |
|---|---|
| `main.go`, `instance*.go` | Entry point, `//go:embed web`, loopback server, MyGo window/tray, single-instance guard |
| `internal/server/` | Loopback HTTP API routes (`server.go`, `heavy.go`, etc.) |
| `internal/state/`, `internal/store/` | Runtime state (`Version` const in `internal/state/state.go`) and SQLite persistence |
| `internal/recorder/`, `internal/scheduler/`, `internal/liveinfo/` | Capture, reconnects, timestamp normalization, auto-record orchestration |
| `internal/tiktok/`, `internal/httpclient/`, `internal/fingerprint/`, `internal/pacing/`, `internal/metrics/` | TikTok API, browser-identity HTTP, Chrome profiles, pacing, request metrics |
| `internal/stream/`, `internal/rangefile/`, `internal/ffconv/`, `internal/recordings/`, `internal/videoedit/` | HLS/proxy, byte ranges, FFmpeg lookup/encoding, recording files/thumbnails/filmstrips, trim/optimize/repair |
| `internal/cookiehelper/` | Guided cookie helper (loopback-only remote debugging Origin) |
| `internal/updater/`, `internal/telemetry/` | Signed MyGo auto-updates; anonymous telemetry queue and allowlisted payload |
| `internal/discordrpc/`, `internal/paths/`, `internal/platform/`, `internal/platforms/tiktok/` | Discord IPC, data paths, platform helpers |
| `web/` | `index.html`, `app.js`, `styles.css`, `glass.css`/`glass.js`, `mica.css`, `vendor/` |
| `admin/` | Private telemetry Worker (Cloudflare Worker + D1) and dashboard; `admin/worker/src/validate.ts` mirrors the client telemetry allowlist |
| `scripts/` | `build-go.ps1`, `release-notes.ps1`, `make_badges.ps1`, `set-signing-secrets.ps1` |
| `.github/workflows/go-build.yml` | CI: vet, test, MyGo build, checksum/attestation, Release upload |
| `mygo.json` | MyGo packaging config (`version` must match `internal/state/state.go`) |
| `docs/releases/` | Per-version highlights (`vX.Y.Z.md`, `TEMPLATE.md`); source for `CHANGELOG.md` |
| `assets/badges/release.svg` | README version badge |
| `android/`, `spikes/`, `docs/research-*.md` | Paused port and historical research; do not treat as current architecture |

## Environment and commands

Go may not be on `PATH` in the agent shell. In PowerShell:

```powershell
$env:PATH = "C:\Users\sales\AppData\Local\Programs\Go\bin;$env:PATH"
$env:TLR_TELEMETRY = "0"
go version
go vet ./...
go test ./...
go build -o "$env:TEMP\tlr-check.exe" .
```

For a loopback-only run: `$env:TLR_HEADLESS = "1"; go run .` — use a temporary app-data directory so real accounts, cookies, and recordings are untouched.

Release packaging (only if the user asks for a build): `powershell -ExecutionPolicy Bypass -File scripts\build-go.ps1`. It checks `state.go` `Version` == `mygo.json` `version`, regenerates `CHANGELOG.md` via `scripts/release-notes.ps1`, needs FFmpeg with its `LICENSE` beside `bin`, and needs either `MYGO_UPDATER_PRIVATE_KEY` or the gitignored `.mygo/update-keys/mygo-update.key`.

## Version sync checklist

When bumping the version, all of these must agree:

1. `internal/state/state.go` — `Version` (source of truth)
2. `mygo.json` — `"version"`
3. `README.md` — current release mentions and badge alt text
4. `assets/badges/release.svg` — displayed version
5. `docs/releases/vX.Y.Z.md` — new highlights file
6. `CHANGELOG.md` — regenerate with `scripts/release-notes.ps1 -Version X.Y.Z`

## Invariants to preserve

- Server binds loopback only (`127.0.0.1`); no public listener.
- Telemetry allowlist (`internal/telemetry/` and `admin/worker/src/validate.ts`): no stream/profile URLs, filenames/paths, cookies/tokens, IP/MAC, hostname, OS account name, or recording content. Tests set `TLR_TELEMETRY=0`.
- Cookie helper restricts remote debugging to `127.0.0.1` and this app's own loopback Origin.
- FFmpeg lookup: `ffmpeg_path` setting → `ffmpeg` on `PATH` → bundled/standard install; an explicit setting wins. Missing encoder breaks conversion, not preview.
- `TLR_TEST_BUILD=1` adds the TEST BUILD marker to test builds; official builds must not carry it.
- `scripts/build-go.ps1` currently has a machine-specific Go fallback path (`C:\Users\sales\AppData\Local\Programs\go\bin\go.exe`). It may be intentional on this developer's machine; flag it rather than silently deleting it.

## Known historical leads (verify before acting)

- `.bug-hunter/report.md` listed `/api/stop-all` returning `ok:true` without stopping, and arbitrary heavy-job pruning. Both were fixed in earlier releases (see `CHANGELOG.md`); do not re-fix blindly.
- `docs/research-dependencies.md` audits Python-era pins (`curl_cffi`, `pywebview`, `pyinstaller`). Useful background, not a dependency list for the Go app.
