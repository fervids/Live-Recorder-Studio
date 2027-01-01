<p align="center">
  <img src="assets/live-recorder-studio-logo.svg" alt="" width="112" height="112">
</p>

<h1 align="center">TikTok Live Recorder Studio</h1>

<p align="center">
  <strong>Record TikTok LIVE streams on your own PC.</strong><br>
  Auto-record the creators you follow, replay the chat with the video, and trim the MP4s.
</p>

<p align="center">
  <a href="https://github.com/fervids/Live-Recorder-Studio/releases/latest"><img src="assets/badges/download.svg" width="232" height="44" alt="Download for Windows"></a>
  <a href="https://ko-fi.com/jvfrxn"><img src="assets/badges/kofi-button.svg" width="187" height="44" alt="Support on Ko-fi"></a>
</p>

<p align="center">
  <a href="https://github.com/fervids/Live-Recorder-Studio/releases/latest"><img src="assets/badges/release.svg" width="141" height="28" alt="Latest release v9.8.0"></a>
  <a href="#download"><img src="assets/badges/platform.svg" width="151" height="28" alt="Runs on Windows 10 and 11"></a>
  <a href="LICENSE"><img src="assets/badges/license.svg" width="131" height="28" alt="MIT license"></a>
</p>

<p align="center">
  Listed in
  <a href="https://katalog.nks-hub.cz/en/entries/live-recorder-studio"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/badges/nks-hub-dark.svg"><img src="assets/badges/nks-hub-light.svg" width="98" height="28" align="absmiddle" alt="NKS Hub"></picture></a>
  <a href="https://mygo.run/showcase"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/badges/mygo-dark.svg"><img src="assets/badges/mygo-light.svg" width="148" height="28" align="absmiddle" alt="MyGo Showcase"></picture></a>
  <a href="https://github.com/alantriesagain/awesome-local-first"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/badges/awesome-local-first-dark.svg"><img src="assets/badges/awesome-local-first-light.svg" width="193" height="28" align="absmiddle" alt="Awesome Local-First"></picture></a>
  <a href="https://github.com/fithisux/awesome-windows-foss"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/badges/awesome-windows-foss-dark.svg"><img src="assets/badges/awesome-windows-foss-light.svg" width="210" height="28" align="absmiddle" alt="Awesome Windows FOSS"></picture></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#privacy">Privacy</a> ·
  <a href="wiki/Home.md">Manual</a> ·
  <a href="https://studio.ianlab.net.eu.org/">Website and live demo</a>
</p>

<p align="center">
  <a href="https://studio.ianlab.net.eu.org/demo/"><img src="assets/demo/tour.webp" width="960" alt="A tour of the app: starting a recording, watching four lives in Multiview, replaying a recording with its chat, and dragging the trim handles"></a>
</p>

<p align="center">
  This is the app itself, with made-up streams. <a href="https://studio.ianlab.net.eu.org/demo/"><strong>Try it in your browser</strong></a>, no install needed.
</p>

Live Recorder Studio is a free, open-source **TikTok LIVE recorder** for Windows 10/11. It saves original-quality MP4s to your own disk, with no subscription, watermark or cloud uploads.

I built it to save streams without a paid service or handing my recordings to someone's server. The built-in server only listens on `127.0.0.1`, unless you turn on [Phone access](wiki/Phone-Access.md).

> [!NOTE]
> Usage telemetry is on by default and includes the creators you track. [Privacy](#privacy) says what is sent and how to turn it off.

<p align="center">
  <a href="https://telemetry.ianlab.net.eu.org/api/stats"><img src="https://telemetry.ianlab.net.eu.org/api/stats.svg" width="840" alt="Recordings started, average length and data saved in the last 7 days, from installs with telemetry on"></a>
</p>

## Features

- **Records while you're away.** Pick the creators to auto-record. Studio checks them about every 60 seconds and starts when they go live.
- **Works from your phone.** Scan a QR code and use the whole app over your home network, laid out for a phone. Off until you turn it on. [How it works](wiki/Phone-Access.md).
- **Replays the chat.** Save a live's chat and gifts, then watch them play back in time with the video. [Set it up](#save-the-chat-too).
- **Shows the chat live.** Messages, gifts and a coin total show in Studio while you watch or record.
- **Watches up to 36 lives at once.** Preview them in one grid and switch quality as you watch.
- **Records several at once.** Nine by default, and you can change the limit. Each creator gets a folder under `Videos\TikTokRecorder\`, and you choose the file name pattern.
- **Survives bad connections.** Recording carries on through CDN reconnects, timestamp jumps and short network drops.
- **Trims and repairs.** Scrub frame by frame and save clips to the creator's folder. Trimming never changes the original.
- **Keeps stats.** Viewer charts and session history, stored on your PC.

## Download

**v9.8.0** is the current release. Get it from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest):

| | File | Good for |
| --- | --- | --- |
| **Installer** | `tiktok-live-recorder-studio-setup-<version>-amd64.exe` | Most people. Offers signed updates inside the app. |
| **Portable** | `TikTokLiveRecorder-vX.Y.Z-win64.zip` | Running without installing. Unzip anywhere, keep the folder together and run `TikTokLiveRecorder.exe`. |

You need Windows 10 or 11 with the WebView2 Runtime, which most PCs already have because it ships with Edge. FFmpeg is included. What changed in each version is in the [release notes](docs/releases/).

> [!WARNING]
> Only download from this repo's Releases page. Lookalike sites and mirror download buttons are a common way to spread malware.

### Verifying downloads

<details>
<summary>Check that you have the real file (about a minute)</summary>

The exe is not Authenticode-signed yet, so SmartScreen may show "Unknown publisher" on a first download. Three checks confirm you have the real file.

1. Check the URL. It should start with `github.com/fervids/Live-Recorder-Studio/releases`. If you arrived from an ad or forum post, go to the repo directly.
2. Compare the SHA-256. Each zip has a `.sha256` file beside it. In PowerShell, from the folder containing both:

```powershell
$zip = "TikTokLiveRecorder-vX.Y.Z-win64.zip"
(Get-FileHash $zip -Algorithm SHA256).Hash.ToLowerInvariant()
Get-Content "$zip.sha256"
```

The two outputs must match exactly. If they don't, delete the file and download again.

3. Check the build attestation. Releases are built by GitHub Actions and attested with Sigstore, tying the zip to this repo, commit and workflow. With the [GitHub CLI](https://cli.github.com/) installed:

```powershell
gh attestation verify TikTokLiveRecorder-vX.Y.Z-win64.zip --repo fervids/Live-Recorder-Studio
```

It should say verified and name this repository. If it fails, don't run the file. The raw bundle is attached to each release as `release-attestation.sigstore.json`.

The in-app MyGo updater only talks to GitHub Releases over HTTPS from allow-listed hosts. It downloads a signed delta update, verifies the signature against the project update key before applying anything, then restarts into the new version.

</details>

<details>
<summary>If FFmpeg goes missing</summary>

Install [FFmpeg](https://ffmpeg.org/download.html) and add its `bin` folder to `PATH`, or set **Settings → ffmpeg_path** to a name on PATH (`ffmpeg` / `ffmpeg.exe`) or a binary inside the app folder.

</details>

## Quick start

1. **Add a creator.** Type `@username`, or paste a profile or live URL, into the box at the top.
2. **Set up cookies once** on the Cookies page (`Alt+3`). The helper opens a private TikTok window, you log in, and the app saves the profile. Don't skip this: without cookies, TikTok usually reports accounts as offline even while they are streaming. [More about cookies](wiki/Cookies.md).
3. **Record.** Click a live creator to preview, then press **Record**. To record automatically, turn on auto-record in **Settings** and for each creator on the **Accounts** page.
4. **Find it under Recordings.** When a recording stops it becomes an MP4 you can play, trim or export.

### Save the chat too

<p align="center">
  <img src="assets/demo/chat.webp" width="840" alt="A recording playing while its saved messages and gifts appear beside the video">
</p>

Chat replay uses [Euler Stream](https://www.eulerstream.com), a separate service with a free plan, and your own key.

1. Open **Settings → Integrations → Save live chat and gifts** and press **Get key**.
2. Paste the key and press **Verify**.
3. Press **Choose creators** and turn on **Chat** for the ones you want.

Record as usual. When you play the recording, its chat appears beside the video and follows along as you skip around. Chat is off for every creator until you turn it on, so your plan is only used where you want it, and Settings shows how much is left. [More about chat replay](wiki/Chat-Replay.md).

The [manual](wiki/Home.md) covers every page and setting, plus [troubleshooting](wiki/Troubleshooting.md).

## Privacy

Recordings are saved on your PC and the app never uploads them. Cookie profiles are stored on your PC and sent only to TikTok. Your creator list is stored on your PC too, but the handles in it are also sent to other services:

- **Telemetry**, on by default, described below.
- **Room lookup.** When TikTok's own lookup doesn't return a room ID, the app sends that creator's handle to `tikrec.com`, then to `tiktok.eulerstream.com`. You can turn off tikrec in **Settings → Integrations**; the second fallback has no switch.
- **Chat capture**, off until you verify an Euler Stream key and turn it on for a creator. The app sends the key to `api.eulerstream.com` to check it and show how much of your plan is left. While you watch or record that creator’s live, it sends the key and the creator's handle to `ws.eulerstream.com` and saves viewers' names, picture links, messages and viewer counts. They are saved only for recordings, beside the video. Showing that chat loads the pictures from TikTok, except while a proxy is set.
- **Phone access**, off until you turn it on. A paired phone on your network can then use the app, including deleting recordings. The connection is not encrypted, so use it only on a network you trust.
- **Webhook and Discord Rich Presence**, both off until you set them up. Webhook messages can include the creator's handle, the live title, the recording's filename, a cookie profile's name and error text, never the recording itself.

Telemetry is **on by default** and feeds a private monitoring dashboard, so breakage shows up from real installs instead of waiting for bug reports. While the app is running, including in the tray, it sends a report at launch, every 5 minutes, at exit, and when a recording starts, finishes or fails. Reports contain a random installation ID, app version, session times, recording durations and sizes, the handles of the creators you track (up to 200) and which one each recording belongs to, some settings and library totals, hardware info (CPU model, RAM, disk space, Windows version) and short error codes. The server uses your public IP to work out a country code and a temporary salted rate-limit hash; it stores the country code with the installation ID, never the IP itself. Telemetry never includes stream URLs, filenames, cookies or any recording content.

The installation ID is random and there is no name or email attached, but it stays the same between launches, so reports from one install are linked. Events are deleted after 90 days. The latest summary for each install, including its tracked handles, is kept until telemetry is turned off.

Turn it off in **Settings → Privacy → Send usage telemetry** (or set `TLR_TELEMETRY=0` before starting the app) to delete the queued events on this PC and ask the server to erase that installation. Full details are in [Privacy and telemetry](wiki/Privacy-and-Telemetry.md).

## Development

Needs Go 1.27.3 or newer (see `go.mod`). FFmpeg is needed for recording conversion and some tests.

```powershell
go run .        # run the app
go test ./...   # run the test suite
```

Set `TLR_HEADLESS=1` to serve the loopback API without a window, which is handy for tests and scripting. Official releases are packaged with [MyGo](https://github.com/egoist/mygo): `scripts\build-go.ps1` runs `go tool mygo build` rather than plain `go build`, because the installer and signed update files come from MyGo. Layout, release process and architecture notes are in the [Development](wiki/Development.md) and [Architecture](wiki/Architecture.md) wiki pages.

## Contributing

Bug reports and ideas go to [Issues](https://github.com/fervids/Live-Recorder-Studio/issues). Before opening a PR, read [CONTRIBUTING.md](CONTRIBUTING.md) and the [Contributor License Agreement](CLA.md); contributions are accepted only under the CLA. Report security problems as described in [SECURITY.md](SECURITY.md).

The Android port is paused until someone can test it on a real phone. If you can help, see [Android status](wiki/Android.md).

## Credits and license

Built with [MyGo](https://github.com/egoist/mygo), which provides the window, system tray, installer packaging and signed updater; the recorder, preview, trimming and telemetry are our own Go code. Thank you to the MyGo project for making a single-exe Go release practical.

Based on [Michele0303/tiktok-live-recorder](https://github.com/Michele0303/tiktok-live-recorder). MIT licensed, see [LICENSE](LICENSE). Copyright (c) 2023 Michele; copyright (c) 2026 fervids and contributors. Contributions are accepted under the [CLA](CLA.md).

Not affiliated with or endorsed by TikTok. Record only with permission, and follow TikTok's terms and your local law. Use at your own risk.

<sub>Made possible by <a href="https://claude.com"><img src="assets/claude.svg" alt="" width="12" height="12"> Claude</a> and <a href="https://opencode.ai"><img src="assets/opencode.svg" alt="" width="12" height="12"> OpenCode</a></sub>
