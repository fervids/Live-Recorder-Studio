# TikTok Live Recorder Studio — Wiki

**TikTok Live Recorder Studio** is a Windows desktop app for recording TikTok lives. It runs locally, needs no account, and binds its helper server to `127.0.0.1` only, unless you turn on [Phone access](Phone-Access.md).

- Repo: <https://github.com/fervids/Live-Recorder-Studio>
- Website: <https://studio.ianlab.net.eu.org/>
- TikTok Live Recorder: <https://studio.ianlab.net.eu.org/tiktok-live-recorder/>
- Latest release: <https://github.com/fervids/Live-Recorder-Studio/releases/latest>
- License: [MIT](https://github.com/fervids/Live-Recorder-Studio/blob/main/LICENSE)

## What it does

- Preview a live before recording (low latency, portrait player, multiview grid, HLS playlist rewriting through the local proxy)
- Auto-record tracked creators when they go live (~60 s detection window, per-account toggles)
- Record several streams at once, up to a limit you set, into per-creator folders
- Built-in one-click cookie helper so live detection works reliably
- Handles reconnects, timestamp jumps, and short network blips while recording
- Frame-by-frame scrubbing with a proxy-backed preview; trim clips without touching the original file
- Saves chat and gifts for the creators you choose and [replays them beside the video](Chat-Replay.md) (optional, needs your own Euler Stream key)
- Tracks viewers, sessions and recording time; account avatars cached for instant rendering
- All outbound requests behave like one coherent human browser session
- Recordings are saved on your PC and never uploaded by the app; cookies are sent only to TikTok
- Usage telemetry, including the creators you track (on by default; one checkbox to turn off)
- Checks for signed updates while the app is running, shows release notes, and warns before restarting during a recording

## Pages

- [Installation](Installation.md)
- [Quick start](Quick-Start.md)
- [The pages (UI)](UI-Pages.md)
- [Recording](Recording.md)
- [Player and trimming](Player-and-Trimming.md)
- [Chat replay](Chat-Replay.md)
- [Cookies](Cookies.md)
- [Settings](Settings.md)
- [Phone access](Phone-Access.md)
- [Discord Rich Presence](Discord-Rich-Presence.md)
- [Updates](Updates.md)
- [Privacy and telemetry](Privacy-and-Telemetry.md)
- [Troubleshooting](Troubleshooting.md)
- [Development](Development.md)
- [Architecture](Architecture.md)
- [Android port](Android.md)
- [Contributing](Contributing.md)

## Keyboard shortcuts

See [Player and trimming](Player-and-Trimming.md#shortcuts).