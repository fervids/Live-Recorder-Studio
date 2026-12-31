# The pages

| Page | Key | What it does |
|---|---|---|
| Studio | `Alt+1` | Preview, quality, audio, record/stop, live strip, multiview |
| Accounts | `Alt+2` | Add/remove creators, live status, last checked, notes, tags, priority, cookie profile, per-account auto-record, per-account [chat](Chat-Replay.md) once a key is verified |
| Cookies | `Alt+3` | One-click cookie helper & profiles (effectively required for live detection; values are never displayed) |
| Recordings | `Alt+4` | Play, search, trim, optimize, repair, export, delete |
| Stats | `Alt+5` | Viewer charts, sessions, CSV export |
| Activity | `Alt+6` | Live log of checks, recordings, reconnects, errors |
| Settings | `Alt+7` | Folders, notifications, rate-limit saver, updates, theme, limits |

## Studio

Preview, quality, audio, record/stop, live strip, multiview grid. The hero player rejects malformed preview responses, handles unsupported modes, cleans up partial players after errors, and filters invalid quality entries.

## Accounts

Add/remove creators, live status, last checked, notes, tags, priority, cookie profile, per-account auto-record. Account avatars are cached on disk so the panel renders without waiting for each image.

## Cookies

One-click cookie helper and profiles. Cookie names and values are only ever sent to TikTok.

## Recordings

Play, search, trim, optimize, repair, export, delete. Recording delete is reliable: transient Windows file locks are retried server-side, thumbnails are aborted before deleting, and bulk delete reports honest per-file results.

## Stats

Viewer charts, sessions, CSV export.

## Activity

Live log of checks, recordings, reconnects, errors.

## Settings

Folders, notifications, rate-limit saver, updates, theme, limits, window material, Discord Rich Presence, telemetry. See [Settings](Settings.md).