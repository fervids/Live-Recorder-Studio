<p align="center">
  <img src="assets/live-recorder-studio-banner.gif" alt="Live Recorder Studio" width="720">
</p>

<h1 align="center">TikTok Live Recorder Studio</h1>

<p align="center">
  A Windows desktop app for recording TikTok lives. Runs locally, no account needed.
</p>

<p align="center">
  <a href="https://github.com/fervids/Live-Recorder-Studio/releases/latest"><img src="https://img.shields.io/github/v/release/fervids/Live-Recorder-Studio?style=flat" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-green?style=flat" alt="MIT license"></a>
  <img src="https://img.shields.io/badge/windows-10%2F11-0078D4?style=flat" alt="Windows 10/11">
  <img src="https://img.shields.io/badge/go-1.27%2B-00ADD8?style=flat" alt="Go 1.27+">
  <a href="https://github.com/egoist/mygo"><img src="https://img.shields.io/badge/built%20with-MyGo-6C3CE9?style=flat" alt="Built with MyGo"></a>
  <a href="#android"><img src="https://img.shields.io/badge/android-paused-lightgrey?style=flat&logo=android&logoColor=white" alt="Android port paused"></a>
</p>

<p align="center">
  <a href="https://github.com/fervids/Live-Recorder-Studio/releases/latest"><img src="https://img.shields.io/badge/Download-Latest%20release-2ea043?style=for-the-badge&logo=github&logoColor=white" alt="Download the latest release"></a>
</p>

<p align="center"><sub>Windows 10/11 · Android port paused (no testers) · <a href="#android">details</a></sub></p>

<p align="center"><img src="assets/screenshots/01-studio.png" alt="Studio dashboard" width="720"></p>

I wanted to save streams without signing up for a service or sending my viewing habits to someone's server, so I wrote this. You add the creators you follow, it watches for them to go live, and you can preview the stream and record it to a normal MP4. Afterwards you can play it back, trim it, or just leave it alone.

The app is written in Go and built with [MyGo](https://github.com/egoist/mygo), the desktop framework that provides the window, the system tray, the installer packaging and the signed updater. We are proud to ship on MyGo: one `go tool mygo build` produces the exe, the installer and the signed update files, and the updater handles delta updates from GitHub Releases. Everything else (recording, preview, trimming, telemetry) is our own Go code in `internal/`.

It's a one-person project, so things get added when I have time and bug reports come straight to me.

## What it does

- Preview a live before recording (low latency, portrait player, multiview grid, HLS playlist rewriting through the local proxy)
- Auto-record tracked creators when they go live (~60 s detection window, per-account toggles)
- Record several streams at once, up to a limit you set, into per-creator folders that keep themselves organized
- Built-in one-click cookie helper so live detection works reliably
- Handles reconnects, timestamp jumps, and 250 ms network blips while recording, so you don't get a frozen "six hour" video or visible gaps
- Frame-by-frame scrubbing with a proxy-backed, near-native-quality preview; trim clips without touching the original file
- Tracks viewers, sessions and recording time; account avatars cached so the Accounts page renders instantly
- All outbound requests behave like one coherent human browser session
- Your recordings, accounts and cookies stay on your PC. The built-in server only listens on `127.0.0.1`
- Anonymous telemetry (on by default, one checkbox to turn off, see [Privacy](#privacy)) feeding a private monitoring dashboard, so breakage gets spotted from real installs instead of waiting for bug reports
- Checks for updates at startup and, when a newer signed release exists, offers a one-click install-and-restart in the banner (signed delta updates via the MyGo updater)

It opens in its own window like any other app. No browser tab.

## Install

You need Windows 10/11 and the WebView2 Runtime (most machines already have it because Edge ships with it).

Each release ships two artifacts. Pick either one, both only from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest):

- **The Windows installer** (`tiktok-live-recorder-studio-setup-<version>-amd64.exe`): run it and follow the prompts. It installs the app, and the app then offers signed auto-updates (see [Updates](#updates)).
- **Portable zip**: `TikTokLiveRecorder-vX.Y.Z-win64.zip`, with a matching `.zip.sha256` next to it. Unzip it and you get one `TikTokLiveRecorder-vX.Y.Z-win64` folder; move or keep it anywhere, e.g. `C:\Tools\TikTokLiveRecorder`. No Python needed. Run `TikTokLiveRecorder.exe` from the folder.

Keep the portable folder together: `TikTokLiveRecorder.exe` (a Go binary) sits at the folder root next to the bundled `ffmpeg.exe`, `licenses\` holds the app, FFmpeg and third-party notices, and `README.txt` inside the folder is a compact quick start. To uninstall the portable build, delete the folder; the installer build uninstalls like any other Windows app.

FFmpeg is bundled in the release zips and installed by the installer. If yours is missing it, install [FFmpeg](https://ffmpeg.org/download.html) yourself or point to it in **Settings → ffmpeg_path** (spaces in the path are fine).

> **Only download from this repo's Releases page.** Lookalike sites and "mirror" download buttons are a common way to spread malware. See [Verifying downloads](#verifying-downloads) below, it takes about a minute.

### Running from source

Needs Go 1.27.5 or newer:

```powershell
go run .
```

Set `TLR_HEADLESS=1` to run without a window (tests, scripting). See [Development](#development) for tests and builds.

## Verifying downloads

The exe isn't code-signed (no certificate yet). It's a Go binary now, but unsigned is unsigned, so Windows SmartScreen will show "Unknown publisher". That doesn't mean it's malware, and it doesn't prove it's safe either. Three checks tell you whether you have the real file:

**1. Check the URL.** It should start with `github.com/fervids/Live-Recorder-Studio/releases`. If you got here from an ad or a forum post, go to the repo directly.

**2. Compare the SHA-256.** Each zip has a `.sha256` file next to it. In PowerShell, from the folder with both:

```powershell
$zip = "TikTokLiveRecorder-vX.Y.Z-win64.zip"
(Get-FileHash $zip -Algorithm SHA256).Hash.ToLowerInvariant()
Get-Content "$zip.sha256"
```

The two outputs must match exactly. If they don't, delete the file and download it again.

**3. Check the build attestation.** Releases are built by GitHub Actions and attested with Sigstore, which ties the zip to this repo, commit and workflow. With the [GitHub CLI](https://cli.github.com/) installed:

```powershell
gh attestation verify TikTokLiveRecorder-vX.Y.Z-win64.zip --repo fervids/Live-Recorder-Studio
```

It should say verified and name this repository. If it fails, don't run the file. The raw bundle is also attached to each release as `release-attestation.sigstore.json`.

If you ever get a build that is Authenticode-signed, you can also check **Properties → Digital Signatures** on the exe. Unsigned builds won't have that tab, which is why step 3 exists.

Don't click "Run anyway" unless steps 1 to 3 check out. If you can't verify it, run from source instead.

The in-app updater (MyGo) only talks to GitHub Releases over HTTPS and only from its allow-listed hosts. When a newer release exists it offers an install-and-restart in the banner: it downloads a signed delta update, verifies the signature against the project update key before applying anything, and restarts into the new version. Those signatures are the project's update key, not Authenticode. There is no code-signing certificate yet, so SmartScreen may still warn on a first download. Updates you install yourself (installer or portable zip) should still pass the verification checks above first.

## Cookies (required for reliable live detection)

TikTok serves a challenge page to requests that have no cookies. Without a cookie profile, live checks will usually report accounts as **offline even while they are streaming**, and some streams cannot be previewed or recorded at all. The app warns you on first launch and shows a banner until every tracked account has a profile assigned. You can continue without cookies, but some live streams may be unavailable.

Easiest way (no technical steps): on the Cookies page (`Alt+3`), press **Start cookie helper**. A private TikTok window opens. Log in as usual, come back and press **I'm logged in**, then **Save cookies**. The app saves the cookies and applies the profile to every tracked account automatically.

Manual way: if you prefer, install the **Cookie-Editor** extension, log in to [tiktok.com](https://www.tiktok.com), click the extension, **Export → JSON**, then paste that JSON into the form on the **Cookies** page.

The JSON contains your login session: **never share it**. Profiles stay on this PC, values are never shown in the app, and backups leave them out. Cookies expire, so repeat the export if checks start failing again.

## Quick start

1. Open the app. Studio starts with an empty player.
2. Type `@username` (or paste a profile/live URL, short links work) in the box at the top and hit Enter.
3. Click the creator's tile or **Check live**. If they're live, the preview starts.
4. Hit **Record**. The Activity page shows what's going on.
5. Hit **Stop** when you're done. The file gets converted to MP4, gets a thumbnail, and shows up under **Recordings**.

Adding lots of accounts? Paste one per line and use **Add account**. The Accounts page also lets you add notes, tags and a priority.

Settings is where you change the save folder, turn on auto-record, or change quality.

## The pages

| Page | Key | What it does |
|---|---|---|
| Studio | `Alt+1` | Preview, quality, audio, record/stop, live strip, multiview |
| Accounts | `Alt+2` | Add/remove creators, live status, last checked, notes, tags, priority, cookie profile, per-account auto-record |
| Cookies | `Alt+3` | One-click cookie helper & profiles (effectively required for live detection; values are never displayed) |
| Recordings | `Alt+4` | Play, search, trim, optimize, repair, export, delete |
| Stats | `Alt+5` | Viewer charts, sessions, CSV export |
| Activity | `Alt+6` | Live log of checks, recordings, reconnects, errors |
| Settings | `Alt+7` | Folders, notifications, rate-limit saver, updates, theme, limits |

<p align="center"><img src="assets/screenshots/03-recordings.png" alt="Recordings page" width="720"></p>

## Player and trimming

The player has a filmstrip timeline with hover previews and steps frame by frame at the recording's real frame rate. Scroll to zoom (100 to 800%), double-click to toggle 200%, drag to pan.

To cut a clip, go to **Recordings** and hit **Edit**. Drag the in/out handles, or use **Mark in** / **Mark out** while playing. The range has to be at least 0.1 s.

- **Precise** re-encodes, so cuts are frame-accurate.
- **Fast** copies the stream and snaps to the nearest keyframe.

The result is saved as `<name>_trim.mp4` next to the original, which is never modified.

Also on that page:

- **Optimize** makes an MP4 seekable right away
- **Repair** fixes old frozen files with timestamp jumps
- **Retention** deletes recordings older than N days
- **Export CSV** gives you a list of your recordings

### Shortcuts

| Key | Action |
|---|---|
| `Space` | Play / pause |
| `,` / `.` | Previous / next frame |
| `J` / `L` or `Shift+←` / `Shift+→` | Back / forward 1 s |
| `K` | Pause |
| `Home` / `End` | Start / end |
| `+` / `-` | Zoom in / out |
| `0` | Reset zoom |
| `F` | Toggle fill frame |
| `Esc` | Close player |

## Settings you'll probably touch

| Setting | Default | Notes |
|---|---|---|
| Output folder | `Videos\TikTokRecorder` | MP4s, thumbnails and sidecars go here |
| Poll interval | 90 s | How often regular accounts are checked (auto-record accounts check every ~60 s) |
| Auto-record | Off | Master switch; records live accounts whose per-account toggle is also on |
| Rate-limit saver | On | Backs off offline regular accounts; auto-record accounts still run full checks |
| Max concurrent | 9 | Simultaneous recordings |
| Quality / encoder | Best / Auto | GPU encoder is detected automatically |
| Min free disk | 5 GB | Stops recording before the disk fills |
| Retention | Off | Delete recordings older than N days |
| Notifications | go-live / finish / error | Desktop alerts, optional sound and a Discord-compatible webhook |
| Discord Rich Presence | Off | Optional "now playing" Discord status (recording/previewing + elapsed timer + GitHub button), using the built-in app. See [Discord Rich Presence](#discord-rich-presence) |
| Theme | Dark | Dark or light |
| Window material | Flat | Flat (default), Liquid Glass (translucent blur with a pointer highlight), or Mica (calm Windows 11-style tinted material with flat layered surfaces). One material at a time; applies in the native window and the browser fallback alike |
| Update check on startup | On | |
| Anonymous telemetry | On | App version, launches/heartbeats, tracked creator usernames, recording counts & durations, coarse error types with a short error code (never the error text). Never stream URLs, filenames, cookies or content. Turn off in Settings or with `TLR_TELEMETRY=0` |

**Settings → Backup** exports your settings as JSON. Be careful sharing it, it can contain proxy or webhook URLs.

## Discord Rich Presence

With **Settings → Discord Rich Presence status** on, the app publishes a Discord "now playing" activity through the desktop client's local IPC socket. No Discord token, no bot, and nothing leaves the PC except what Discord itself sends to its own servers. Friends see what you're doing in the Studio: browsing, watching a live preview (`Watching @creator`), or recording (`Recording @creator`, with an elapsed timer and a small LIVE-style badge), plus a **GitHub repository** button linking to this repo (and a TikTok profile button while recording or previewing one creator). It auto-connects whenever Discord is running and reconnects if Discord restarts. The Settings page shows whether Discord accepted it (`Connected to Discord`, `Waiting for Discord`, or `Discord rejected that Application ID`).

No per-user setup: Discord only accepts statuses from a registered application, so the project ships with its own. Builds carry the maintainer's Application ID in `SharedDiscordClientID` (`internal/state/state.go`; an Application ID is a public identifier, not a secret), and users just tick the box. Power users who registered their own Discord app can paste its Application ID into Settings instead, and the status then appears under their app's name and artwork.

Maintainer setup (once): create the application at the [Discord Developer Portal](https://discord.com/developers/applications) (its name becomes the "Playing …" title), upload `assets/live-recorder-studio-logo.png` from this repo as an artwork asset named **`logo`** plus a small red-dot image named **`live`** for the recording badge, then paste the Application ID into `SharedDiscordClientID`.

The status only ever contains public TikTok handles, never stream URLs, filenames, paths, or cookies, and turning the setting off (or closing the app) clears it immediately. One quirk worth knowing: Discord shows the activity buttons to other people viewing your profile, not on your own profile, so check the status from a friend's account (or a second account) to see the GitHub button. The status text and artwork link to the repository as well, and the member-list line shows the status details. Background and sources: [`docs/research-discord-rich-presence-buttons.md`](docs/research-discord-rich-presence-buttons.md).

## Updates

The app checks for updates once at startup. If there's something newer you'll see a banner:

> **New update: vX.Y.Z** · Install and restart · Later

Choosing **Install and restart** downloads a signed delta update via the MyGo updater, verifies its signature against the project update key before applying anything, applies it and restarts into the new version. Releases are signed with that update key, not Authenticode, since there is no code-signing certificate yet, so SmartScreen may still warn on a first download. **Later** hides the banner until next launch. You can also check for updates yourself, or turn the startup check off, in Settings. Manual installs from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest) (installer or portable zip) stay available either way. Verify those downloads as described in [Verifying downloads](#verifying-downloads) first.

## Privacy

Your recordings, accounts and cookies stay on your PC. The local server only binds to `127.0.0.1` and shuts down when you close the window. Nothing gets uploaded unless you set that up yourself (a webhook, for example).

### Anonymous telemetry

The app sends a small amount of anonymous usage telemetry to the maintainer's monitoring service (Cloudflare Worker + D1; the admin dashboard lives in [`admin/`](admin/README.md)) so crashes, broken updates and recording failures are visible without waiting for bug reports. **Settings → Send anonymous telemetry** (on by default) or `TLR_TELEMETRY=0` turns it off at any time. Turning it off also deletes the queued events on this PC and asks the server to erase this installation's data.

Sent: a random installation ID (generated once, stored only on this PC), a per-launch session ID, app version, OS/architecture, launch/shutdown/heartbeat times, session length, recording start/completion/failure counts with durations and file sizes, the TikTok usernames (public handles) of tracked creators plus which creator each recording belongs to, aggregate heartbeat snapshots (settings mix, account/library/disk totals, request metrics, and coarse hardware: CPU model/cores, RAM total/available, GPU model/VRAM, OS version, uptime, timezone offset), and coarse error categories with a short detail code (e.g. "ffmpeg missing during conversion · winerror 2": exception type and HTTP/OS error numbers only, never the error text).

The app itself never sends an IP address, but the collector server necessarily sees your public IP when the app connects. It stores the last-seen public IP and country code on that installation's row, visible only in the maintainer's authenticated admin dashboard, and erases them with everything else when you turn telemetry off. (Rate-limit counters separately keep only a salted hash of the IP, transiently.)

**Never sent:** stream/profile URLs, room IDs, recording filenames or paths, cookies or credentials, account notes/tags, dialog/message text, your hostname or OS account name, local/LAN IP or MAC address, or any recording content. The exact field allowlist is enforced in `internal/telemetry/` and re-validated server-side in `admin/worker/src/validate.ts`. The snapshot's `python_version` field now carries the Go runtime version, keeping the same field name for collector compatibility. Events are queued on disk when offline and retried later. Telemetry runs on a background thread with short timeouts and can never block a recording. If the collector is down, nothing happens. Events are kept for 90 days, then deleted.

| Where | What |
|---|---|
| `%LOCALAPPDATA%\TikTokLiveRecorder\gui_state.sqlite3` | Accounts, settings, session history |
| `%LOCALAPPDATA%\TikTokLiveRecorder\cookies*.json` | Cookie profiles |
| `%LOCALAPPDATA%\TikTokLiveRecorder\runtime\` | Boot screen and Edge/WebView2 runtime profiles |
| `%LOCALAPPDATA%\TikTokLiveRecorder\telemetry_state.json` | Random telemetry installation ID + unsent event queue |
| `Videos\TikTokRecorder\` | Recordings, thumbnails, sidecars |

Cookie profiles contain login secrets, so don't share them. The app never displays them and backups leave them out on purpose.

## Troubleshooting

<details>
<summary><b>"WinError 2" / "ffmpeg was not found"</b></summary>

Preview still works, but recordings stay as raw `.flv` until FFmpeg is available. Install it and add its `bin` folder to `PATH`, or set the full path to `ffmpeg.exe` in **Settings → ffmpeg_path**, then restart.

</details>

<details>
<summary><b>The window won't open</b></summary>

The native window needs the WebView2 Runtime. Install it from Microsoft if you don't have it. If the native window still fails, the app falls back to an Edge/Chrome app window. Set `TLR_ALLOW_BROWSER_FALLBACK=0` if you don't want that.

If nothing happens after extracting the zip, Windows may have blocked the extracted files (downloaded files carry a mark). Once you've [verified the zip](#verifying-downloads), unblock the folder:

```powershell
Get-ChildItem "C:\Path\To\TikTokLiveRecorder-vX.Y.Z-win64" -Recurse -File | Unblock-File
```

With the browser fallback this is optional.

</details>

<details>
<summary><b>"127.0.0.1 refused to connect" on startup</b></summary>

v7.7.7 and newer show a "Starting Studio…" screen and wait for the local API before opening Studio, and v7.7.8 keeps the boot files in `%LOCALAPPDATA%\TikTokLiveRecorder\runtime` with a UI heartbeat so handed-off Edge windows don't shut the server down mid-launch. v8 binds the listener before the window opens, which removes most of this class of failure. If you still see it, you're running an older build: download the latest release from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest) and install it over your existing folder.

</details>

<details>
<summary><b>A recording froze or claims to be hours long</b></summary>

That's the old timestamp-jump bug. Use **Recordings → Repair** on the file. New recordings are fixed as they're written.

</details>

<details>
<summary><b>A recording is shorter than the stream</b></summary>

Check **Activity** for reconnects or timestamp jumps. Dead time from a disconnect is cut, so the video can be shorter than the real stream. Anything sent during a hard disconnect can't be recovered.

</details>

<details>
<summary><b>Preview freezes</b></summary>

Try switching quality (FLV ↔ HLS) and check **Activity** for network errors. If the CDN connection stalls, the player reconnects after about 2.5 s.

</details>

<details>
<summary><b>"Captcha required" / country blocked / private stream</b></summary>

The usual cause is missing cookies. See [Cookies (required for reliable live detection)](#cookies-required-for-reliable-live-detection). Also try a VPN, a room ID, or a cookie profile from an account that can see the stream. Activity will tell you the exact reason.

</details>

<details>
<summary><b>Rate limit warnings or no stream info</b></summary>

Raise the poll interval, keep the rate-limit saver on, and lower concurrent checks. Try not to spam **Check all**, it has a 65 s cooldown on purpose.

</details>

## Android

**Android development is paused until further notice.** The maintainer does not have an Android device to test on, and the port cannot move forward without one: the make-or-break questions (whether TikTok accepts an Android TLS identity, whether a phone survives a 3-hour background recording, whether on-device FLV to MP4 conversion works) all need a real device, and there are zero testers available right now.

The work done so far is not being thrown away. If you want to pick it up, everything you need is in the repo:

- **`docs/research-android-version.md`**: the full plan, including goals and non-goals, a current-state inventory of the Windows app, a feature-parity matrix, an architecture comparison (Native Kotlin vs Flutter vs Capacitor vs Python-reuse) with a single recommended stack, a module-by-module port map, a phased plan, a testing strategy, risks, and an open-questions list.
- **`docs/android-spike-results.md`**: what the spikes proved and what they did not. The timestamp normaliser logic (the part most likely to be wrong) is verified on desktop; before v8 it was verified in both Python and Kotlin. The TLS-identity, background-recording, and on-device conversion questions are still open and need a real phone.
- **`android/spikes/`**: three throwaway spike projects with their own READMEs and pass/fail criteria: `s1-okhttp/` (TLS identity, runnable on a phone today), `s2-s4-fgs-saf/` (foreground-service recording plus scoped storage, builds to an APK), and `s3-flv/` (FLV demux and timestamp normalisation).

If you have an Android phone and want to continue, open an [issue](https://github.com/fervids/Live-Recorder-Studio/issues) with your phone model and Android version, and the maintainer will point you at the spikes. You do not need to be a developer; running a spike and reporting "I expected X, got Y" with a screenshot is enough. A weekend with one device unblocks the whole port.

## Development

Needs Go 1.27.5 or newer (see `go.mod`).

```powershell
go run .
```

Set `TLR_HEADLESS=1` to serve the loopback API without opening a window. Handy for tests and scripting:

```powershell
$env:TLR_HEADLESS = "1"
go run .
```

Tests (from the repo root):

```powershell
go test ./...
```

Building: `go build -o TikTokLiveRecorder.exe .` produces the single Go binary with the web UI embedded. Release packaging is done by MyGo: `scripts\build-go.ps1` runs `go tool mygo build`, which produces the exe, the Windows installer and the signed update files from `mygo.json`, then stages the portable zip (exe, `ffmpeg.exe`, `licenses\`, `README.txt`) into `dist\`. A build gains the test-build marker only from an explicit `TLR_TEST_BUILD=1` (or a `test_build` marker file beside the exe), so an official release can never pick the notice up by accident.

Test builds: anything built with `TLR_TEST_BUILD=1` says so explicitly inside the app: the window title, the boot screen, a sidebar badge and a persistent banner all read **TEST BUILD**. Set `TLR_TEST_BUILD=0` to keep the notice off a local build. Official release builds never carry the TEST BUILD tag.

Releasing: bump `Version` in `internal/state/state.go` and the matching `version` in `mygo.json` (the build script fails if they disagree), update `README.md` and add `docs/releases/vX.Y.Z.md`, commit, and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release, and the release is signed with the project update key for the signed delta auto-updater. You can set the `FFMPEG_SHA256` repo variable to pin the FFmpeg bundle CI uses.

Code signing (optional): there is no Authenticode certificate yet, so release exes stay unsigned (SmartScreen warns on first download) while still getting Sigstore attestations and update-key signatures. If a certificate is added later, the `SIGNING_CERTIFICATE_BASE64` / `SIGNING_CERT_PASSWORD` repo-secrets flow (`scripts\set-signing-secrets.ps1`) can Authenticode-sign the exe.

Layout: `main.go` is the entry point. It embeds the web UI from `web/`, opens the SQLite state store and serves the loopback API in a MyGo window. Go packages live under `internal/`: `server/` (loopback HTTP API), `state/` + `store/` (state and SQLite persistence), `tiktok/`, `recorder/`, `scheduler/` and `liveinfo/` (TikTok API, capture and auto-record), `stream/` (stream/proxy helpers, HLS rewriting), `videoedit/` (trimming, optimize, repair), `cookiehelper/`, `updater/` (signed MyGo auto-updates), `telemetry/`, `discordrpc/`, plus `paths/`, `ffconv/`, `recordings/`, `httpclient/`, `fingerprint/`, `pacing/` and `metrics/`. The private monitoring dashboard, telemetry Worker and D1 schema live in `admin/` (see `admin/README.md` for deployment).

Dependencies: the Go modules in `go.mod`. MyGo provides the window, tray and updater (and the release build); `modernc.org/sqlite` handles state; `utls` / `golang.org/x/net` cover the browser-identity HTTP layer. FFmpeg runs as a bundled subprocess (`ffmpeg.exe`).

The Python implementation was removed in v8.0.0. Older Python releases remain available on the Releases page and in git history if you ever need them for comparison.

FFmpeg lookup order: `ffmpeg_path` in settings, then `ffmpeg` on `PATH`, then a bundled or standard install. An explicit setting always wins.

Preview pipeline: the preview plays the CDN rendition directly in WebView2 using HLS/mpegts.js. Recording writes the stream to disk and normalizes timestamps before FFmpeg converts to MP4. If no encoder is available only conversion breaks; preview keeps working.

## Changelog

**8.0.1** (current)
- Recordings now end when the creator ends their live. The recorder re-checks the room every 30 seconds while capturing and finishes the session after two consecutive checks report the live ended, instead of running on while the CDN kept sending. A failed check never ends a recording. Also fixed: `/api/stop-all` actually stops running recordings (it returned success and did nothing), and optimize/repair/scrub job polling no longer loses just-finished jobs to history pruning. The telemetry admin dashboard's activity chart was fixed separately and is already deployed. Read the full [v8.0.1 release notes](docs/releases/v8.0.1.md).

**8.0.0**
- The Go release. The Python backend, the pywebview launcher and the PyInstaller packaging are gone, replaced by one Go binary with the web UI embedded in it. The database, settings, cookie profiles and recordings folder keep their shape, so 7.9.11 installs upgrade in place. One exe (about 18 MB) starts instantly, the tray is framework-managed, double-clicking the icon brings the running window forward instead of opening a second copy, and the tray icon finally shows in the overflow tray. Updates are signed delta updates through the MyGo updater: the banner offers Install and restart, the signature is verified against the update key before anything is applied, and the app relaunches into the new version by itself. Recording reconnects in place when the CDN lags or closes the connection mid-live instead of converting a chopped-up file. Telegram upload did not make the port and is dropped (the setting remains and does nothing). The Go test suite passes the full ported Python regression suite. Read the full [v8.0.0 release notes](docs/releases/v8.0.0.md).

**7.9.11**
- A Mica window material joins Liquid Glass in Settings (Window material: Flat, Liquid Glass, or Mica), and the app can publish a Discord Rich Presence status showing whether you are browsing, watching, or recording, with a GitHub button linking to this repo. The status uses the project's built-in Discord app, so there is nothing for users to register. The new banner artwork heads the README, fills the startup screen, and sits behind the empty Studio player. This release also rolls in the audit fixes prepared for 7.9.10, which never shipped on their own. Read the full [v7.9.11 release notes](docs/releases/v7.9.11.md).

**7.9.10**
- A round of fixes from a full audit of the recorder, the local server and the UI. CDN rotation now works after a usable segment has been captured (an expired signature used to end the recording after the first second of footage), the timestamp normalizer stops pushing equal audio/video timestamps apart, failed conversions keep raw footage as a plain `.flv` instead of an `_flv.mp4`, cookie profile edits and additions no longer disturb the other profiles, a blocked live check is no longer reported as offline, and the browser fallback window survives a WebView2 failure instead of closing at once. Read the full [v7.9.10 release notes](docs/releases/v7.9.10.md).

**7.9.9**
- Recording delete no longer fails with "Could not delete recording" when the file is still in use. Playback, scrub and thumbnail streams are opened with delete sharing and shut down by the server before a delete, read-only files are handled, and a file held open by another program (an external player, an ffmpeg job) leaves the library at once and is removed by a background cleanup as soon as the lock clears. Read the full [v7.9.9 release notes](docs/releases/v7.9.9.md).

**7.9.8**
- The admin dashboard's Installations list now shows each install's last public IP and country, CPU model and cores, RAM, and GPU, with a Details view covering disk space, tracked accounts, settings, and session counters. Desktop heartbeats include coarse hardware info now (CPU/GPU model, core counts, RAM total and available, OS version, uptime, timezone offset). The app never sends an IP address itself; the server stores the public IP from the connection on the installation record only, and turning telemetry off erases it. Recordings also end sooner when a live has ended but TikTok stops answering room checks, instead of trying every remaining CDN candidate at about 30 seconds each. Session rows update their status label past "starting" now, and the engine bars settle back to idle as soon as nothing is recording or live. Read the full [v7.9.8 release notes](docs/releases/v7.9.8.md).

**7.9.7**
- In-app updating removed again. The banner announces a new release and links out to GitHub; it no longer downloads, stages or installs anything. The brand mark in the sidebar also got a new filled icon. Read the full [v7.9.7 release notes](docs/releases/v7.9.7.md).

**7.9.6**
- Optional Liquid Glass look for the Studio window, off by default. Settings → Automation → "Liquid Glass UI (translucent, optional)" adds blurred, tinted surfaces with a pointer highlight on top of the flat theme from 7.9.3. Dark and light themes get their own colours, reduced motion is respected, and switching the setting back puts the flat theme back right away. The sidebar has a new set of icons. Read the full [v7.9.6 release notes](docs/releases/v7.9.6.md).

**7.9.5**
- Restored automatic app updates (removed in 7.7.6, adapted from the 7.7.5 implementation): the "New update" banner again offers **Update now**, which streams the release zip, verifies its SHA-256 against the published `.zip.sha256` checksum, validates and stages the package under `%LOCALAPPDATA%`, and offers **Restart to finish** to copy it over the install folder and relaunch. Releases without a checksum are never installable, active recordings block install/restart, and source checkouts keep using **Open release**. Testing the updater end to end on Windows caught a restart helper that would never have copied anything, along with a robocopy case that could skip an exe; both are fixed. Read the full [v7.9.5 release notes](docs/releases/v7.9.5.md).

**7.9.4**
- The sidebar engine bars keep moving between live samples: each bar has its own silhouette with a travelling wave scaled by the activity level, so the row no longer flatlines at a steady recording. Taller bars with lit tips, a soft glow in each hue, a pulse and shine that pass across the row, a gentler halo in light theme, and reduced-motion support. Read the full [v7.9.4 release notes](docs/releases/v7.9.4.md).

**7.9.3**
- The sidebar engine bars now follow recording throughput and live viewer counts, animating between samples and cycling through the spectrum while something is recording or being watched. The main window also lost its glassy and shadowed chrome: the top bar is solid, cards are flat, controls share one corner radius, and the empty-state and banner icons sit plainly in the text color. Nothing moved; navigation and controls stay where they were. Read the full [v7.9.3 release notes](docs/releases/v7.9.3.md).

**7.9.2**
- **Abrupt-end recordings and delete fixes.** When a creator ends their live abruptly, the CDN drops the stream URL (HTTP 404 on reconnect), so those recordings now finish and convert to MP4 instead of being stranded as unlisted `.flv` files; HTTP 403/429/5xx rotate CDNs and still convert whatever was captured if every candidate fails. Recording delete is reliable: transient Windows file locks (stalled thumbnail streams) are retried server-side, thumbnails are aborted before deleting, and bulk delete reports honest per-file results instead of clearing your selection and claiming success when nothing was deleted. Telemetry errors now carry a short detail code (exception type, HTTP/OS/curl error numbers, never raw message text), so the admin dashboard shows e.g. "file in use · winerror 32" instead of "other". The admin dashboard itself was restyled flatter and quieter. Read the full [v7.9.2 release notes](docs/releases/v7.9.2.md).

**7.9.1**
- **Cookie profiles crash fixed.** Opening the Cookies page with a profile saved crashed the list with "Cannot read properties of undefined (reading 'length')". The v7.8.0 security hardening stopped sending cookie names to the UI, but the page still counted them. The profile list now reports a server-provided cookie count instead, with cookie names and values still never leaving the machine. Read the full [v7.9.1 release notes](docs/releases/v7.9.1.md).

**7.9.0**
- **The Watchtower release.** Live Recorder Studio grows eyes: opted-in installs send anonymous telemetry (5-minute heartbeat snapshots, recording outcomes, tracked creator handles; allowlisted fields only, never URLs, filenames, cookies or content) to a private Cloudflare dashboard, so crashes, failed recordings and broken updates show up in minutes instead of waiting for bug reports. Plus the merged testing-branch haul: proxy-backed frame-by-frame scrubbing at near-native quality, per-creator recording folders, stream-blip resilience with exponential reconnect backoff and CDN refresh, phantom-STARTING fixes, cached account avatars, HLS playlist rewriting with proxy fallback, one-coherent-human-session outbound requests, and a tidier portable layout. Includes everything from 7.8.1. Read the full [v7.9.0 release notes](docs/releases/v7.9.0.md).

**7.8.1**
- **Build reliability.** Explicitly selected encoders no longer make health checks fail on machines without runnable FFmpeg, and Telegram session copying/cleanup handles real on-disk sources and partial artifacts reliably. Read the full [v7.8.1 release notes](docs/releases/v7.8.1.md).

**7.8.0**
- **The Lockdown.** A large security and recording-reliability pass: exclusive output-path reservations (no more same-second overwrites), partial captures can no longer masquerade as finished MP4s, resilient transient-failure handling with live URL refresh, HLS/RTMP rejection in FLV pipelines, a strict request-body / keep-alive / Host validation suite, RFC-strict range handling, strict numerical validation (no silent truncation), single-source tray integration, OAuth-friendly Telegram session/config management, and multiview preview-cap discipline. Read the full [v7.8.0 release notes](docs/releases/v7.8.0.md). (703 tests passing, up from ~655.)

**7.7.12** (testing build)
- HLS previews now rewrite master and variant playlists through the local proxy, so streams that return a nested `.m3u8` play instead of exposing raw relative URLs.
- Relative segment URLs resolve against the final redirected playlist URL.
- Preview media requests retry without the configured proxy when it fails at the transport layer, matching account discovery's fallback.
- Added `realcrius.com` to the allowed TikTok CDN hosts.
- The hero player rejects malformed preview responses, handles unsupported modes, cleans up partial players after errors, and filters invalid quality entries.
- Non-test builds restore the normal window title, and the TEST BUILD badge hides correctly when inactive.

**7.7.11**
- Cookie import now assigns the profile the importer actually filled, so imports stop "succeeding" while every account keeps its old cookies.
- Editing accounts parses string booleans properly (`"false"` really turns auto-record off), reorders reject malformed payloads with 400, and patching a nonexistent account 404s instead of returning 200 with a null account.
- A fresh window no longer inherits the "quitting" flag left by a previous tray Quit, so closing it hides to the tray again instead of quitting the app.
- Retention cleanup ignores unrelated `.json` sidecars instead of deleting a fresh video because of an ancient timestamp next to it.
- Auto-record survives transient API refusals (e.g. rate limits) instead of the whole job dying, and an explicit stop (Ctrl+C, duration limit, fatal stream error) ends the job instead of silently hopping to the next CDN and carrying on recording.
- Missing/private account lookups and null follower-list bodies no longer crash room resolution and followers pagination.
- Telegram upload reports oversized files as a failure (`False`) instead of `None`.
- Official builds can no longer carry the TEST BUILD tag, boot notice, or window-title suffix: fixing a build now requires an explicit `TLR_TEST_BUILD=1` or the `testing` branch, junk shell values clear to OFF (they used to force a test build), test builds are staged under a distinct `TikTokLiveRecorder-TESTING-vX.Y.Z-win64` name, and the build aborts if the marker disagrees with the build kind.

**7.7.10**
- Closing the app window now minimizes to the system tray instead of quitting: the tray icon restores the window and is the only way to fully exit (X no longer kills the app), and the notice balloon tells you the app is still running.
- Multiview autoplay is capped by a new `grid_max_tiles` setting (default 4, clamped 1 to 9) so six simultaneous live decoders can't crash the WebView2 window; extra live feeds stay click-to-play, and playing/paused tiles stay stable.
- Account avatars are cached on disk so the Accounts panel renders without waiting for each image.
- Recording status is pushed when capture actually starts, and batch/quick-add state changes flow through the same paths.

**7.7.9**
- Recording downloads route through the browser identity now. Every FLV/HLS pull used to announce `python-requests`; media requests also carry Chrome's fetch metadata (`Sec-Fetch-Dest: video`, `no-cors`, origin-only `Referer`).
- Browser profiles are constrained to the majors the installed `curl_cffi` can impersonate natively (136, 142, 145, 146, 150, 151, 152), with per-major OS truthfulness: the User-Agent, client hints and identity query fields no longer contradict the TLS handshake's platform.
- The followers/msToken flow is rebuilt on live data: per-request timestamps, per-instance `odinId`, per-user `verifyFp` from cookies, per-page msToken rotation, and the stale static signature block removed.
- A persistent 403 is now reported as a block instead of silently presenting a creator as "not live".
- Auto-record reuses freshly checked stream URLs (≤ 30 s) instead of re-resolving; the batch gate releases its HTTP client after every sweep; previews stop promptly on exit.
- State backup/restore: clean shutdown snapshots state to a `.bak` sidecar, empty or quarantined databases recover from it, saves retry on `SQLITE_BUSY`, WAL hardening, and storage health is shown in the bootstrap payload.

**7.7.8**
- Added a one-click cookie helper: open a private TikTok window, log in, and the app saves the cookies and applies them to every account automatically.
- First-run cookie warning and a plain-language tutorial for anyone who prefers to add cookies manually.
- Hardened startup reliability: moved boot/browser runtime files out of `%TEMP%`, removed `file://` query-string hangs, and added a UI heartbeat so Edge app windows keep the local server alive.
- Fixed Settings save hanging on notification permission prompts and ensured cookie prompts stay dismissed once configured or acknowledged.
- Hardened auto-record monitoring (60 s detection cadence, cookie-less gate bypass, scheduler reconciliation, and in-flight/cooldown guards) and added a **Last checked** column on the Accounts page.

**7.7.7**
- Fixed the "127.0.0.1 refused to connect" startup page: the window now opens on a local startup screen and navigates to Studio only once the API answers from inside the window, so Chromium's own error page can't appear.

**7.7.6**
- Update checks are now just a "New update" notice with an Open release link. The app no longer downloads or installs updates itself.

**7.7.5**
- Added a "Starting Studio…" screen and a server readiness check, so a slow first launch no longer shows "127.0.0.1 refused to connect".

**7.7.4**
- Fixed auto-update. GitHub serves release assets from a different CDN host now and the updater was rejecting it during checksum verification.

**7.7.3**
- Fixed the console window flashing whenever FFmpeg/FFprobe ran.
- Added a browser-window fallback for machines where WebView2 can't open.

**7.7.2**
- Added one-click updates from GitHub Releases (later removed in 7.7.6), SHA-256 verification, and Sigstore build attestations.
- Replaced the old "Run anyway" advice with proper download verification steps.

**7.7.1**
- Fixed FLV timestamp jumps from CDN reconnects and mid-stream headers, and frozen previews.
- Added automatic GPU encoder detection and repair reports in the activity log.

**Earlier:** multiview, filmstrip scrubber, in-app cookie profiles, webhooks, retention cleanup, alternate-CDN failover.

## Documentation

A full wiki lives in the [`wiki/`](wiki/) folder (start at [`wiki/Home.md`](wiki/Home.md)): installation, quick start, the UI pages, recording, player and trimming, cookies, settings, Discord Rich Presence, updates, privacy and telemetry, troubleshooting, development, architecture, the paused Android port, and contributing.

## Contributing

Bug reports, ideas and PRs all go in [Issues](https://github.com/fervids/Live-Recorder-Studio/issues). See [CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) and [SECURITY.md](SECURITY.md).

## Credits and license

Built with [MyGo](https://github.com/egoist/mygo) (`github.com/egoist/mygo` in `go.mod`): the desktop framework behind the window, tray, installer packaging and signed updater. Thank you to the MyGo project for making a single-exe Go release practical.

Based on [Michele0303/tiktok-live-recorder](https://github.com/Michele0303/tiktok-live-recorder). MIT licensed, see [LICENSE](LICENSE). Copyright (c) 2023 Michele.

Not affiliated with or endorsed by TikTok. Use it at your own risk and follow the terms of the platforms you use it with.
