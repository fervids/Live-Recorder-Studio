# TikTok Live Recorder Studio — Wiki

**TikTok Live Recorder Studio** is a Windows desktop app for recording TikTok lives. It runs locally, needs no account, and binds its helper server to `127.0.0.1` only.

- Repo: <https://github.com/fervids/Live-Recorder-Studio>
- Website: <https://studio.ianlab.net.eu.org/>
- TikTok Live Recorder: <https://studio.ianlab.net.eu.org/tiktok-live-recorder/>
- Latest release: <https://github.com/fervids/Live-Recorder-Studio/releases/latest>
- License: [Live Recorder Studio License](https://github.com/fervids/Live-Recorder-Studio/blob/main/LICENSE) (free for personal and non-commercial use; upstream portions under MIT)

## What it does

- Preview a live before recording (low latency, portrait player, multiview grid, HLS playlist rewriting through the local proxy)
- Auto-record tracked creators when they go live (~60 s detection window, per-account toggles)
- Record several streams at once, up to a limit you set, into per-creator folders
- Built-in one-click cookie helper so live detection works reliably
- Handles reconnects, timestamp jumps, and short network blips while recording
- Frame-by-frame scrubbing with a proxy-backed preview; trim clips without touching the original file
- Tracks viewers, sessions and recording time; account avatars cached for instant rendering
- All outbound requests behave like one coherent human browser session
- Recordings, accounts and cookies stay on your PC
- Anonymous telemetry (on by default; one checkbox to turn off)
- Checks for signed updates while the app is running, shows release notes, and warns before restarting during a recording

## Pages

- [Installation](Installation.md)
- [Quick start](Quick-Start.md)
- [The pages (UI)](UI-Pages.md)
- [Recording](Recording.md)
- [Player and trimming](Player-and-Trimming.md)
- [Cookies](Cookies.md)
- [Settings](Settings.md)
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