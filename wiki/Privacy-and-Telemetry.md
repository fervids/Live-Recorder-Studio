# Privacy and telemetry

Your recordings, accounts and cookies stay on your PC. The local server only binds to `127.0.0.1` and shuts down when you close the window. Nothing gets uploaded unless you set that up yourself (for example, a webhook URL).

## Data locations

| Where | What |
|---|---|
| `%LOCALAPPDATA%\TikTokLiveRecorder\gui_state.sqlite3` | Accounts, settings, session history |
| `%LOCALAPPDATA%\TikTokLiveRecorder\cookies*.json` | Cookie profiles |
| `%LOCALAPPDATA%\TikTokLiveRecorder\runtime\` | Boot screen and Edge/WebView2 runtime profiles |
| `%LOCALAPPDATA%\TikTokLiveRecorder\telemetry_state.json` | Random telemetry installation ID + unsent event queue |
| `Videos\TikTokRecorder\` | Recordings, thumbnails, sidecars |

Cookie profiles contain login secrets, so don't share them. The app never displays them and backups leave them out on purpose.

## Anonymous telemetry

The app can send a small amount of anonymous usage telemetry to the maintainer's monitoring service (Cloudflare Worker + Turso/libSQL, with a D1 fallback; the admin dashboard lives in [`admin/`](../admin/README.md)) so crashes, broken updates and recording failures are visible without waiting for bug reports. Telemetry is **on by default**: it collects and sends the data described below unless you turn off **Settings → Send anonymous telemetry**. `TLR_TELEMETRY=0` turns it off at any time regardless of the setting; turning it off also deletes the queued events on this PC and asks the server to erase this installation's data. Test builds never send telemetry at all, even with the setting on.

Sent: a random installation ID (generated once, stored only on this PC), a per-launch session ID, app version, OS/architecture, launch/shutdown/heartbeat times, session length, recording start/completion/failure counts with durations and file sizes, the TikTok usernames (public handles) of tracked creators plus which creator each recording belongs to, aggregate heartbeat snapshots (settings mix, account/library/disk totals, request metrics, and coarse hardware: CPU model/cores, RAM total/available, GPU model/VRAM, OS version, uptime, timezone offset), and coarse error categories with a short detail code (e.g. "ffmpeg missing during conversion · winerror 2" — exception type and HTTP/OS error numbers only, never the error text).

The app itself never sends an IP address, but the collector server necessarily sees your public IP when the app connects. It uses that address only transiently in memory to determine your country from Cloudflare's edge header and to compute a short-lived, salted rate-limit hash; the raw IP address is never stored. Only the country code (ISO 3166-1 alpha-2) is stored alongside the installation ID for country-level analytics (shown in the maintainer's authenticated admin dashboard as a full country name, flag, and map blob). No city or precise location is collected. The country code is erased with everything else when you turn telemetry off. Rate-limit counters keep only a per-window salted hash, never an IP, and are deleted after two hours.

**Never sent:** stream/profile URLs, room IDs, recording filenames or paths, cookies or credentials, account notes/tags, dialog/message text, your hostname or OS account name, local/LAN IP or MAC address, or any recording content. The exact field allowlist is enforced in `internal/telemetry/` and re-validated server-side in `admin/worker/src/validate.ts`; the snapshot's `python_version` field now carries the Go runtime version, keeping the same field name for collector compatibility. Events are queued on disk when offline and retried later. Telemetry runs on a background thread with short timeouts and can never block a recording — if the collector is down, nothing happens. Events are kept for 90 days, then deleted.