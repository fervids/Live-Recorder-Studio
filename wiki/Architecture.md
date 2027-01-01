# Architecture

## Overview

TikTok Live Recorder Studio is a Go desktop app (MyGo/WebView2). A single Go binary embeds the web UI and serves a local loopback HTTP API (`127.0.0.1`); the window renders the UI in WebView2 (with an Edge/Chrome app-window fallback). SQLite holds accounts/settings/session history, and FFmpeg runs as a bundled subprocess (`ffmpeg.exe`) for conversion. The backend handles TikTok API calls, recording, storage and FFmpeg conversion.

## Backend components

- `main.go` — entry point: embeds the web UI, opens the SQLite store, serves the loopback API, shows the MyGo window/tray.
- `internal/tiktok/` — TikTok API access, room resolution, live checks, followers pagination, msToken/odinId/verifyFp handling.
- `internal/recorder/` — stream capture, reconnects, timestamp normalization, CDN rotation.
- `internal/scheduler/` — recording orchestration, concurrency, auto-record monitoring.
- `internal/liveinfo/` — live status helpers.
- `internal/server/` — loopback API routes, plus `phone.go`: the opt-in LAN listener (port 47800). A paired phone gets the desktop interface through an allowlist of routes, with secrets hidden; `web/phone.html` only pairs, and `web/mobile.css`/`mobile.js` lay the app out for phones ([parity map](../docs/mobile-parity.md)). It is on while `phone.token` exists in the app-data folder. A new route the interface calls must be added to `phoneRoutes`.
- `internal/state/` + `internal/store/` — state and SQLite persistence (WAL hardening, backup/restore).
- `internal/paths/` — paths and data locations.
- `internal/cookiehelper/` — guided cookie helper.
- `internal/updater/` — signed MyGo auto-updates against GitHub Releases.
- `internal/telemetry/` — usage telemetry queue and send.
- `internal/videoedit/` — trimming, optimize, repair.
- `internal/stream/` — stream/proxy helpers, HLS playlist rewriting.
- `internal/discordrpc/` — Discord Rich Presence IPC.

## HTTP layer

- `internal/httpclient/` — HTTP client with browser identity.
- `internal/fingerprint/` — per-major browser profiles (136, 142, 145, 146, 150, 151, 152), OS-truthful UA/client hints.
- `internal/pacing/` — request pacing.

All outbound requests behave like one coherent human browser session: media requests carry Chrome's fetch metadata (`Sec-Fetch-Dest: video`, `no-cors`, origin-only `Referer`), and recording downloads route through the browser identity.

## Utilities

- `internal/ffconv/` — FFmpeg lookup and encoder detection (bundled subprocess).
- `internal/recordings/` — recording file management, thumbnails, retention.
- `internal/metrics/` — request metrics.

## Upload

Telegram upload was dropped in the Go port; its setting and UI control were removed.

## Frontend

`web/` — `index.html`, `app.js`, `styles.css`, plus `glass.css`/`glass.js`, `mica.css`, vendor `hls.js`/`mpegts.js`, `loading.html`. The UI is embedded into the Go binary (`//go:embed` in `main.go`) and served by the loopback API. Single-page app with pages for Studio, Accounts, Cookies, Recordings, Stats, Activity, Settings.

## Admin / telemetry backend

`admin/` — private monitoring dashboard (Cloudflare Worker + Turso/libSQL, with a D1 fallback). See `admin/README.md`.

## Android (paused)

`android/` — paused port with spikes. See [Android](Android.md).
