# Multiview stress test - 2026-12-28

## After the multi-origin fix (verified)

Same isolated setup, new build with 12 auxiliary loopback preview origins +
36-tile ceiling. 60 candidate accounts checked, **47 LIVE** at test time,
47 tiles rendered.

| Autoplay cap | Active players | Ready & playing | Stalled | Media origins used | Edge CPU | Edge mem | Server CPU | Server mem | `/api/health` |
|---|---|---|---|---|---|---|---|---|---|
| 9 | 9 | 9 / 9 | 0 | 9 | 0.61 cores | 1,167 MB | 0.11 cores | 69 MB | 14 ms |
| 18 | 18 | 18 / 18 | 0 | 12 | 0.90 cores | 1,379 MB | 0.24 cores | 76 MB | 11 ms |
| 36 | 36 | 36 / 36 | 0 | 12 | 1.45 cores | 1,924 MB | 0.30 cores | 72 MB | 15 ms |

- At 36 tiles the 36 streams were split exactly 3 per auxiliary origin across all
  12 aux ports; the main origin handled API/SSE only and stayed responsive.
- Cap 36 playback sample: 30,849 decoded frames / 30 dropped across the 36 streams
  in 6 seconds; JS heap 118.6 MB; no error/reconnecting tiles; zero console errors.
- Paused-tile swap at 36 tiles: tile switched in 163 ms and was playing video in
  939 ms; active player count stayed 36 and `/api/health` stayed at 14 ms.
- Pause click landed in 2.7 ms; Expand-to-hero landed in 67.8 ms.
- Screenshot: `docs/stress-test-multiview-cap36.png`.

## Before the fix (original finding)

Isolated headless instance, separate data dir, copies of the existing cookie profiles,
telemetry off. 45 candidate live accounts seeded; 36 were LIVE at test time. Headless
Edge (same Chromium engine as WebView2) at 1480x940, 6s measurement window per level.

| Autoplay cap | Tiles | Streaming players | Playing (ready) | Stuck | Paused | Edge CPU (cores) | Edge memory | Server CPU | Server memory | JS heap |
|---|---|---|---|---|---|---|---|---|---|---|
| 4 | 36 | 4 | 4 / 4 | 0 | 32 | 0.37 | 814 MB | 0.03 | 65 MB | 27.5 MB |
| 6 | 36 | 6 | 5 / 6 | 1 | 30 | 0.36 | 867 MB | 0.09 | 64 MB | 30.2 MB |
| 9 | 36 | 9 | 5 / 9 | 4 | 27 | 0.47 | 878 MB | 0.08 | 63 MB | 44.1 MB |

Decoded frames / dropped in the cap 9 sample: 3,626 / 0 across the 5 streams that did play.
At cap 4: 2,610 / 3. Resolutions: 720x1280, 640x1280, 1280x720.

## Root cause of the 5-stream ceiling

All preview traffic goes through the same origin (`127.0.0.1:<port>`) over HTTP/1.1,
and Chromium allows 6 simultaneous connections per host. The SSE event stream holds one;
each playing preview holds one. At 5 playing previews all 6 are occupied:

- 9 preview metadata requests completed, but only 5 stream GETs got a connection.
- The remaining 4 tiles sat at `readyState 0` showing their initial fallback letter.
- `fetch('/api/health')` and a new `/api/preview/...` request both timed out after 2.5s.
- This also explains sluggish API actions while 5+ streams are playing: Stop/Save/Check
  requests queue behind the streams, even though optimistic button states hide it locally.

Switching a paused tile at cap 9 (`@rizart_cr`): the tile swapped to active in 126ms but
never became ready within 25s (no connection ever freed). Pause click landed in 1.9ms
synchronous; Expand to hero landed in 83.9ms and switched immediately.

## Practical ceiling today

- **4 autoplay tiles** = safe working setting; leaves one connection free for the UI/API.
- **5 autoplay tiles** = all play, but saturates the pool and stalls other API requests.
- **6-9 autoplay tiles** = additional players never receive stream data.

## Likely fix

Multiplex the preview streams over HTTP/2 (needs TLS/h2c support in WebView2), or spread
preview stream URLs across a couple of extra loopback origins/ports (6 connections each)
with the appropriate CORS headers. Moving SSE off HTTP/1.1 (WebSocket) only frees one
slot, so it raises the ceiling to 6, not 9.
