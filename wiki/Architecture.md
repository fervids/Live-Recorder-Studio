# Architecture

## Overview

TikTok Live Recorder Studio is a Python desktop app. A local loopback HTTP API (`127.0.0.1`) serves a web UI rendered in a WebView2 window (with an Edge/Chrome app-window fallback). The backend handles TikTok API calls, recording, storage and FFmpeg conversion.

## Backend components

- `src/core/tiktok_api.py` — TikTok API access, room resolution, live checks, followers pagination, msToken/odinId/verifyFp handling.
- `src/core/tiktok_recorder.py` — stream capture, reconnects, timestamp normalization, CDN rotation.
- `src/gui/recorder_service.py` — orchestrates recording jobs, concurrency, auto-record monitoring.
- `src/gui/live_info.py` — live status helpers.
- `src/gui/webapp/server.py` — loopback API routes.
- `src/gui/webapp/state.py` / `storage.py` — state persistence (SQLite, WAL hardening, backup/restore).
- `src/gui/webapp/paths.py` — paths and data locations.
- `src/gui/webapp/launcher.py` — window launch, boot screen, WebView2.
- `src/gui/webapp/cookie_import.py` — guided cookie helper.
- `src/gui/webapp/updater.py` — update checks against GitHub Releases.
- `src/gui/webapp/telemetry.py` — anonymous telemetry queue and send.
- `src/gui/webapp/video_editor.py` — trimming, optimize, repair.
- `src/gui/webapp/stream.py` — stream/proxy helpers, HLS playlist rewriting.
- `src/gui/webapp/discord_rpc.py` — Discord Rich Presence IPC.

## HTTP layer

- `src/http_utils/http_client.py` — HTTP client with browser identity.
- `src/http_utils/fingerprint.py` — per-major browser profiles (136, 142, 145, 146, 150, 151, 152), OS-truthful UA/client hints.
- `src/http_utils/pacing.py` — request pacing.

All outbound requests behave like one coherent human browser session: media requests carry Chrome's fetch metadata (`Sec-Fetch-Dest: video`, `no-cors`, origin-only `Referer`), and recording downloads route through the browser identity (no `python-requests` user agent).

## Utilities

- `src/utils/ffmpeg.py`, `encoder.py` — FFmpeg lookup and encoder detection.
- `src/utils/video_management.py` — recording file management, thumbnails, retention.
- `src/utils/notifier.py` — desktop notifications and webhooks.
- `src/utils/recorder_config.py`, `enums.py` — config and enums.
- `src/utils/request_metrics.py` — request metrics.
- `src/utils/no_window.py` — console window suppression.
- `src/utils/logger_manager.py` — logging.

## Upload

- `src/upload/telegram.py` — optional Telegram upload.

## Frontend

`src/gui/webapp/web/` — `index.html`, `app.js`, `styles.css`, plus `glass.css`/`glass.js`, `mica.css`, vendor `hls.js`/`mpegts.js`, `loading.html`. Single-page app with pages for Studio, Accounts, Cookies, Recordings, Stats, Activity, Settings.

## Admin / telemetry backend

`admin/` — private monitoring dashboard (Cloudflare Worker + D1). See `admin/README.md`.

## Android (paused)

`android/` — paused port with spikes. See [Android](Android.md).