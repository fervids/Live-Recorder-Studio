# Privacy and telemetry

Your recordings are saved on your PC and the app never uploads them. The local server only binds to `127.0.0.1`. [Phone access](Phone-Access.md), off by default, adds a second listener for your local network through which paired phones use the app. Saved cookie values, keys, proxy and webhook addresses are not sent to them, but the connection is not encrypted. Closing the window hides the app in the tray, where it keeps running (and sending telemetry, if that is on) until you quit it from the tray icon. Some other data does leave the PC, and part of that is on by default.

## What leaves your PC

| Sent to | What | Default | How to stop it |
|---|---|---|---|
| TikTok | Requests for the creators you track, with your cookie profile if you set one up | On | Needed for the app to work |
| The maintainer's telemetry server | Usage telemetry, including the handles of the creators you track ([details below](#usage-telemetry)) | On | **Settings → Privacy → Send usage telemetry** |
| `tikrec.com` | A creator's handle, when TikTok's own lookup doesn't return a room ID | On | **Settings → Integrations → Use third-party room-ID service (tikrec)** |
| `api.eulerstream.com` | Your Euler Stream key, to check it and read its usage | Off | **Settings → Integrations → Save live chat and gifts** |
| `ws.eulerstream.com` | Your Euler Stream key and a creator's handle, while recording creators with chat turned on | Off | **Accounts → Chat** |
| `tiktok.eulerstream.com` | A creator's handle, when the lookups above don't return a room ID | On | No setting |
| GitHub | Update checks and downloads | On | **Settings → Automatically check for updates while the app is running** |
| Your webhook URL | Notification text: creator handle, live title, recording filename, cookie profile name, error text | Off | Leave the webhook URL blank |
| Discord, through its desktop app | The creator you are watching or recording ([details](Discord-Rich-Presence.md)) | Off | **Settings → Discord Rich Presence status** |
| `ifconfig.me` | A test request through your proxy, only if you set a proxy | Off | Leave the proxy URL blank |

Cookies are only ever sent to TikTok. Like any server, each of these services sees the IP address the request comes from.

## Data locations

| Where | What |
|---|---|
| `%LOCALAPPDATA%\TikTokLiveRecorder\gui_state.sqlite3` | Accounts, settings, session history |
| `%LOCALAPPDATA%\TikTokLiveRecorder\cookies*.json` | Cookie profiles |
| `%LOCALAPPDATA%\TikTokLiveRecorder\runtime\` | Boot screen and Edge/WebView2 runtime profiles |
| `%LOCALAPPDATA%\TikTokLiveRecorder\telemetry_state.json` | Telemetry installation ID + unsent event queue |
| `Videos\TikTokRecorder\` | Recordings; each creator folder also has a hidden `.recorder-data` with thumbnails and recording details |

Cookie profiles contain login secrets, so don't share them. The app never displays them and backups leave them out on purpose.

## Usage telemetry

The app sends usage telemetry to the maintainer's monitoring service (Cloudflare Worker + Turso/libSQL, with a D1 fallback; the admin dashboard lives in [`admin/`](../admin/README.md)) so crashes, broken updates and recording failures are visible without waiting for bug reports. Telemetry is **on by default**: it collects and sends the data described below, from the first launch, unless you turn it off. Test builds never send telemetry at all, even with the setting on.

### When it is sent

- When the app starts and when it closes.
- Every 5 minutes while the app is running, including in the tray.
- When a recording starts, finishes or fails, and when the app logs an error.

Events normally go out within seconds. If the server can't be reached, up to 500 are kept on disk and retried later. While telemetry is on, the app also asks the server every 2 minutes for replies to your feedback, using the installation ID.

### How to turn it off

Turn off **Settings → Privacy → Send usage telemetry** and save, or set the environment variable `TLR_TELEMETRY=0` before starting the app, which overrides the setting. Either way the app deletes the queued events on this PC and asks the server to erase this installation's data, including feedback. If the server can't be reached, the app tries again each time it starts until the server confirms. **Reset** in Settings turns telemetry back on, because on is the default.

### Is it anonymous?

Not fully. No name, email or TikTok login is sent, and the installation ID is random. But the ID stays the same between launches, so all reports from one install are linked to each other and to the list of creators that install tracks. The server also compares hardware details (CPU, cores, RAM, Windows version, language) to recognise the same PC after a reinstall and merge the two records.

### What it contains

Sent: a random installation ID (generated once, kept on this PC and sent with every event), a per-launch session ID, app version, OS/architecture, launch/shutdown/heartbeat times, session length, recording start/completion/failure counts with durations and file sizes, the TikTok usernames (public handles) of up to 200 tracked creators plus which creator each recording belongs to, snapshots at launch and every 5 minutes (some settings including language, account/library/disk totals, request metrics, and hardware: CPU model/cores, RAM total/available, OS version, uptime, timezone offset), and coarse error categories with a short detail code (e.g. "ffmpeg missing during conversion · winerror 2" — exception type and HTTP/OS error numbers only, never the error text).

The app itself never sends an IP address, but the collector server necessarily sees your public IP when the app connects. Cloudflare derives your country from it, and the collector uses it to compute a temporary, salted rate-limit hash; the raw IP address is never stored. Only the country code (ISO 3166-1 alpha-2) is stored alongside the installation ID for country-level analytics (shown in the maintainer's authenticated admin dashboard as a full country name, flag, and map blob). No city or precise location is collected. The country code is erased with everything else when you turn telemetry off. Rate-limit counters keep only a per-window salted hash, never an IP, and are deleted by a daily cleanup once they are two hours old.

**Never in telemetry:** stream/profile URLs, room IDs, recording filenames or paths, cookies or credentials, account notes/tags, dialog/message text, your hostname or OS account name, local/LAN IP or MAC address, or any recording content. The exact field allowlist is enforced in `internal/telemetry/` and re-validated server-side in `admin/worker/src/validate.ts`; the snapshot's `python_version` field now carries the Go runtime version, keeping the same field name for collector compatibility. Events are queued on disk when offline and retried later. Telemetry runs on a background thread with short timeouts and can never block a recording — if the collector is down, recording carries on.

### How long it is kept

Events and feedback are deleted after 90 days. The record for each installation is not: its latest snapshot (including tracked handles), app version, country code and first/last seen times stay until you turn telemetry off.