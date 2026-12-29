<p align="center">
  <img src="assets/live-recorder-studio-banner.gif" alt="Live Recorder Studio" width="720">
</p>

<h1 align="center">TikTok Live Recorder Studio</h1>

<p align="center">
  Record TikTok lives on your own PC. Preview them, save them as MP4s, trim the parts you care about.
</p>

<p align="center">
  <a href="https://studio.ianlab.net.eu.org/tiktok-live-recorder/">TikTok Live Recorder</a> ·
  <a href="https://studio.ianlab.net.eu.org/">Website</a> ·
  <a href="https://studio.ianlab.net.eu.org/pricing/">Free vs paid pricing</a> ·
  <a href="https://studio.ianlab.net.eu.org/how-to-record-tiktok-live/">How to record</a> ·
  <a href="https://studio.ianlab.net.eu.org/tiktok-live-recorder/#auto-record">Auto-record</a>
</p>

<p align="center">
  <a href="https://github.com/fervids/Live-Recorder-Studio/releases/latest"><img src="assets/badges/release.svg" width="150" height="32" alt="Latest release v9.2.1"></a>
  <a href="LICENSE"><img src="assets/badges/license.svg" width="164" height="32" alt="Live Recorder Studio License"></a>
  <img src="assets/badges/windows.svg" width="157" height="32" alt="Windows 10/11">
  <img src="assets/badges/go.svg" width="110" height="32" alt="Go 1.27+">
  <a href="https://github.com/egoist/mygo"><img src="assets/badges/mygo.svg" width="164" height="32" alt="Built with MyGo"></a>
  <a href="https://ko-fi.com/jvfrxn"><img src="assets/badges/kofi.svg" width="154" height="32" alt="Support on Ko-fi"></a>
</p>

<p align="center">
  <a href="https://github.com/fervids/Live-Recorder-Studio/releases/latest"><img src="assets/badges/download.svg" width="249" height="40" alt="Download for Windows"></a>
</p>

<p align="center">
  <a href="https://studio.ianlab.net.eu.org/#stats"><img src="https://telemetry.ianlab.net.eu.org/api/stats.svg" width="860" alt="Live recording totals from opted-in installs over the last 7 days"></a>
</p>

<p align="center"><img src="assets/screenshots/01-studio.png" alt="Studio dashboard" width="960"></p>

I wanted to save streams without signing up for a service or sending my viewing habits to someone's server, so I wrote this. You add the creators you follow, it watches for them to go live, and you can preview the stream and record it to a normal MP4.

Live Recorder Studio is a free, source-available **TikTok Live Recorder** for Windows 10/11. It previews up to 36 streams in Multiview, [auto-records](https://studio.ianlab.net.eu.org/tiktok-live-recorder/#auto-record) every creator you track, and saves original-quality MP4s locally with no subscription, watermark or cloud uploads. Learn more on the [TikTok Live Recorder page](https://studio.ianlab.net.eu.org/tiktok-live-recorder/).

The app is built with [MyGo](https://github.com/egoist/mygo), and we are proud to ship on it. MyGo provides the window, the system tray, the installer packaging and the signed updater, so the whole app ships as one Go binary. Everything else, recording, preview, trimming, telemetry, is our own Go code.

## Features

- Live preview with a multiview grid and HLS proxying, so quality switching just works
- Auto-record creators the moment they go live, on a roughly 60 second detection window
- Several recordings at once, saved into per-creator folders
- Capture that survives CDN reconnects, timestamp jumps and network blips instead of freezing or ending early
- Frame-by-frame scrubbing, trim, optimize and repair, without touching the original file
- Viewer stats, session history and cached avatars, all stored locally

Your recordings, accounts and cookies stay on this PC. The built-in server only listens on `127.0.0.1`, and the app opens in its own window.

## Quick start

1. Install the app (below) and open it. Windows 10/11 with the WebView2 Runtime is all you need. Most machines already have WebView2 because Edge ships with it.
2. Add a creator by typing `@username`, or pasting a profile or live URL, into the box at the top.
3. Set up cookies once on the Cookies page (`Alt+3`). The built-in helper opens a private TikTok window, you log in, and the app saves the profile. Without cookies TikTok usually reports accounts as offline even while they are streaming, so this step matters. Details are on the [Cookies page in the wiki](wiki/Cookies.md).
4. Click a live creator to preview, then hit **Record**. Auto-record is per-account, in Settings.
5. Stopping saves an MP4 with a thumbnail under **Recordings**, ready to play, trim or export.

<p align="center"><img src="assets/screenshots/03-recordings.png" alt="Recordings page" width="960"></p>

## Download

Only download from this repo's [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest). Lookalike sites and mirror download buttons are a common way to spread malware.

- **Installer** (`tiktok-live-recorder-studio-setup-<version>-amd64.exe`): run it, follow the prompts, and the app will offer signed auto-updates from then on.
- **Portable zip** (`TikTokLiveRecorder-vX.Y.Z-win64.zip`): unzip anywhere, for example `C:\Tools\TikTokLiveRecorder`, and run `TikTokLiveRecorder.exe`. Keep the folder together. FFmpeg is bundled beside the exe, with `licenses\` and a quick-start `README.txt`. Deleting the folder uninstalls it.

If FFmpeg ever goes missing, install [FFmpeg](https://ffmpeg.org/download.html) yourself and add its `bin` folder to `PATH`, or set **Settings → ffmpeg_path** to a name on PATH (`ffmpeg` / `ffmpeg.exe`) or a binary inside the app folder.

<details>
<summary>Verify your download (about a minute)</summary>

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

## Privacy

Recordings, accounts and cookies stay on your PC, and nothing is uploaded unless you set up a webhook yourself.

Telemetry is **on by default** and feeds a private monitoring dashboard, so breakage shows up from real installs instead of waiting for bug reports. It sends a random installation ID, app version, launch and heartbeat times, recording counts and durations, tracked creator handles, coarse hardware info and coarse error codes. The server sees your public IP transiently to derive a country code and a short-lived salted rate-limit hash, but stores only the country code (never the IP) alongside the installation ID for country-level analytics; it never receives stream URLs, filenames, cookies, your IP address from the app side, or any recording content. Turn it off in **Settings → Send anonymous telemetry** (or set `TLR_TELEMETRY=0`) to delete the queued events on this PC and ask the server to erase that installation. Full details: [Privacy and telemetry in the wiki](wiki/Privacy-and-Telemetry.md).

## Android

The Android port is paused. It needs a real phone to answer whether TikTok accepts an Android TLS identity, whether a phone survives a long background recording, and whether on-device FLV to MP4 conversion works, and there are no testers right now. The research, spikes and plans are all in the repo if you have a device and want to help: [Android status in the wiki](wiki/Android.md).

## Development

Needs Go 1.27.3 or newer (see `go.mod`). FFmpeg is needed for recording conversion and some tests.

```powershell
go run .        # run the app
go test ./...   # run the test suite
```

Set `TLR_HEADLESS=1` to serve the loopback API without a window, which is handy for tests and scripting. Official releases are packaged with MyGo (`scripts\build-go.ps1` runs `go tool mygo build`), not plain `go build`, because the installer and signed update files come from MyGo. The layout, release process and architecture notes are in the [Development](wiki/Development.md) and [Architecture](wiki/Architecture.md) wiki pages.

## Releases

**v9.2.1** is the current release. Short notes for it and every earlier version live in [`docs/releases/`](docs/releases/), starting with [v8.0.4](docs/releases/v8.0.4.md), and the installers, zips, checksums and attestations are on the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest).

## Help and contributing

Bug reports, ideas and PRs go to [Issues](https://github.com/fervids/Live-Recorder-Studio/issues). Please read [CONTRIBUTING.md](CONTRIBUTING.md), the [Contributor License Agreement](CLA.md), and [SECURITY.md](SECURITY.md) first. Contributions are accepted only under the CLA. The full manual is the [wiki](wiki/Home.md): installation, quick start, every page of the UI, recording, the player and trimming, cookies, settings, Discord Rich Presence, updates and troubleshooting.

If Live Recorder Studio is useful to you, you can [support its development on Ko-fi](https://ko-fi.com/jvfrxn).

## Credits and license

Built with [MyGo](https://github.com/egoist/mygo). Thank you to the MyGo project for making a single-exe Go release practical.

Based on [Michele0303/tiktok-live-recorder](https://github.com/Michele0303/tiktok-live-recorder). Original portions are MIT licensed, copyright (c) 2023 Michele (notice included in [LICENSE](LICENSE)). Current code and additions are under the Live Recorder Studio License v1.1: free for personal and non-commercial use, with no resale or rebranding; commercial use needs a separate written license. Contributions require the [CLA](CLA.md). Copyright (c) 2026 fervids and contributors.

Not affiliated with or endorsed by TikTok. Use it at your own risk and follow the terms of the platforms you use it with.
