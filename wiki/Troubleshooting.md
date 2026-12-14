# Troubleshooting

## "WinError 2" / "ffmpeg was not found"

Preview still works, but recordings stay as raw `.flv` until FFmpeg is available. Install it and add its `bin` folder to `PATH`, or set the full path to `ffmpeg.exe` in **Settings → ffmpeg_path**, then restart.

## The window won't open

The native window needs the WebView2 Runtime. Install it from Microsoft if you don't have it. If the native window still fails, the app falls back to an Edge/Chrome app window. Set `TLR_ALLOW_BROWSER_FALLBACK=0` if you don't want that.

If nothing happens after extracting the zip and the log says `Failed to resolve Python.Runtime.Loader.Initialize`, Windows probably blocked the extracted DLLs. Once you've verified the zip:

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

## Rate limit warnings or no stream info

Raise the poll interval, keep the rate-limit saver on, and lower concurrent checks. Try not to spam **Check all**, it has a 65 s cooldown on purpose. A persistent 403 is reported as a block instead of silently presenting a creator as "not live". A blocked live check is no longer reported as offline.