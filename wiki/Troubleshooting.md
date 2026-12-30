# Troubleshooting

## "WinError 2" / "ffmpeg was not found"

Preview still works, but recordings stay as raw `.flv` until FFmpeg is available. Install it and add its `bin` folder to `PATH`, or set **Settings → ffmpeg_path** to a name on PATH (`ffmpeg` / `ffmpeg.exe`) or a binary inside the app folder, then restart.

## The window won't open

The native window needs the WebView2 Runtime. Install it from Microsoft if you don't have it. If the native window still fails, the app falls back to an Edge/Chrome app window. Set `TLR_ALLOW_BROWSER_FALLBACK=0` if you don't want that.

If nothing happens after extracting the zip, Windows may have blocked the extracted files (downloaded files carry a mark). Once you've verified the zip, unblock the folder:

```powershell
Get-ChildItem "C:\Path\To\TikTokLiveRecorder-vX.Y.Z-win64" -Recurse -File | Unblock-File
```

With the browser fallback this is optional.

## "127.0.0.1 refused to connect" on startup

v7.7.7 and newer show a "Starting Studio…" screen and wait for the local API before opening Studio, and v7.7.8 keeps the boot files in `%LOCALAPPDATA%\TikTokLiveRecorder\runtime` with a UI heartbeat so handed-off Edge windows don't shut the server down mid-launch. If you still see it, you're running an older build: download the latest release from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest) and install it over your existing folder.

## A recording froze or claims to be hours long

That's the old timestamp-jump bug. Use **Recordings → Repair** on the file. New recordings are fixed as they're written.

## A recording is shorter than the stream

Check **Activity** for reconnects or timestamp jumps. Dead time from a disconnect is cut, so the video can be shorter than the real stream. Anything sent during a hard disconnect can't be recovered.

## Preview freezes

Try switching quality (FLV ↔ HLS) and check **Activity** for network errors. If the CDN connection stalls, the player reconnects after about 2.5 s.

## "Captcha required" / country blocked / private stream

The usual cause is missing cookies — see [Cookies](Cookies.md). Also try a VPN, a room ID, or a cookie profile from an account that can see the stream. Activity will tell you the exact reason.

## Antivirus or sandbox tools flag the app

Behavioral sandboxes (for example Recorded Future Triage) and some antivirus heuristics score this app highly even though it is open source. The behaviors they flag are the app's normal features, seen without context:

- **Downloads and executes programs** — the signed self-updater downloads a verified update from GitHub Releases, swaps it in, and relaunches; `ffmpeg.exe`/`ffprobe.exe` run beside the app for recording conversion; the window runs inside Microsoft's WebView2 browser (`msedgewebview2.exe`), which spawns its own helper processes and registry probes.
- **Browser/cookie access** — the opt-in cookie helper (Cookies page) launches a private Edge window with remote debugging on loopback only and reads TikTok cookies from it after you log in. Nothing runs unless you start it.
- **System discovery** — the WebView2 child and Windows shell components check things like UAC state, installed-software registry keys, and network shares during ordinary startup and dialogs; sandboxes attribute child-process behavior to the app.
- **Network connections at startup** — the update check (Settings), TikTok polling, and room lookups through `tikrec.com` and `tiktok.eulerstream.com` when TikTok's own lookup fails. Telemetry is on by default and includes the creators you track; turn it off in Settings if you don't want it. [Privacy and telemetry](Privacy-and-Telemetry.md) has the full list.

Before deciding either way, verify the file is the real release: compare the zip's SHA-256 with the `.sha256` file beside it on the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest), and check the Sigstore build attestation with `gh attestation verify`. Releases are not Authenticode-signed yet, so SmartScreen shows "Unknown publisher" — that is expected for now; see [Security](https://github.com/fervids/Live-Recorder-Studio/blob/main/SECURITY.md) for false-positive reporting steps if your antivirus quarantines it anyway.

## Rate limit warnings or no stream info

Raise the poll interval, keep the rate-limit saver on, and lower concurrent checks. Try not to spam **Check all**, it has a 65 s cooldown on purpose. A persistent 403 is reported as a block instead of silently presenting a creator as "not live". A blocked live check is no longer reported as offline.

TikTok throttling and captcha/WAF pages now trip one shared backoff across checks, recordings and previews, and `Retry-After` is honored. Previews refresh expired stream URLs on their own and keep reconnecting while the creator is live; a tile stuck on "reconnecting" or "rate limited" can be clicked to retry immediately. If throttling persists, pause previews/checks for a few minutes and raise the poll interval.