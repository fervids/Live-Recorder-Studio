# Player and trimming

## Player

The player has a filmstrip timeline with hover previews and steps frame by frame at the recording's real frame rate. Scroll to zoom (100 to 800%), double-click to toggle 200%, drag to pan.

If a recording has saved chat, it plays in a panel beside the video. See [Chat replay](Chat-Replay.md).

Preview plays the CDN rendition directly in WebView2 using HLS/mpegts.js. HLS previews rewrite master and variant playlists through the local proxy, so streams that return a nested `.m3u8` play instead of exposing raw relative URLs. Relative segment URLs resolve against the final redirected playlist URL. Preview media requests retry without the configured proxy when it fails at the transport layer.

Long preview sessions recover instead of giving up. The proxy honors `Retry-After` and backs off on 403/429/5xx and captcha/challenge pages (never piping WAF HTML as video), and `/api/preview` refreshes expired signed URLs through one coalesced per-account resolve with a 60 s cooldown and a small global concurrency cap. Hero and Multiview players keep retrying with jittered exponential backoff capped at 28 s while the account is live (resetting after 30 s of healthy playback), spread per account so 36 tiles do not reconnect together. Click a reconnecting tile or the hero preview to retry immediately. When the window is hidden, Multiview decoders and retry timers stop; the SSE connection reconnects with jittered backoff up to 30 s and resyncs accounts, settings and recordings afterwards.

## Trimming

To cut a clip, go to **Recordings** and hit **Edit**. Drag the in/out handles, or use **Mark in** / **Mark out** while playing. The range has to be at least 0.1 s.

- **Precise** re-encodes, so cuts are frame-accurate.
- **Fast** copies the stream and snaps to the nearest keyframe.

The clip is saved as `<name> - clip.mp4` in the creator's folder, next to the original, which is never modified. You can change the name before saving. Trimming a recording that sits loose in the output folder puts the clip in its creator's folder when the creator is known.

## Other Recordings-page actions

- **Optimize** makes an MP4 seekable right away
- **Repair** fixes old frozen files with timestamp jumps
- **Retention** deletes recordings older than N days
- **Export CSV** gives you a list of your recordings

## Shortcuts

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

## Multiview

Multiview autoplay is bounded by `grid_max_tiles` (default 16, clamped 1–36) to limit concurrent live decoders; extra live feeds stay click-to-play. High autoplay counts need a capable GPU and bandwidth. Multiview grid supports HLS playlist rewriting through the local proxy.