# The pages

| Page | Key | What it does |
|---|---|---|
| Studio | `Alt+1` | Preview, quality, audio, record/stop, live strip, multiview |
| Accounts | `Alt+2` | Add/remove creators, live status, last checked, notes, tags, priority, cookie profile, per-account auto-record |
| Cookies | `Alt+3` | One-click cookie helper & profiles (effectively required for live detection; values are never displayed) |
| Recordings | `Alt+4` | Play, search, trim, optimize, repair, export, delete |
| Stats | `Alt+5` | Viewer charts, sessions, CSV export |
| Activity | `Alt+6` | Live log of checks, recordings, reconnects, errors |
| Settings | `Alt+7` | Folders, notifications, rate-limit saver, updates, theme, limits |

## Studio

Preview, quality, audio, record/stop, live strip, multiview grid. The hero player rejects malformed preview responses, handles unsupported modes, cleans up partial players after errors, and filters invalid quality entries.

## Accounts

Add/remove creators, live status, last checked, notes, tags, priority, cookie profile, per-account auto-record. Account avatars are cached on disk so the panel renders without waiting for each image.

## Choosing a platform

The header has a platform switcher showing the current default. It drives the add-box placeholder and the Accounts filters; changing it never removes existing accounts. Accounts also carry a small platform badge when they are not on the default platform.

Pasting an X (Twitter) broadcast link (`https://x.com/i/broadcasts/<id>`) or a bare broadcast ID shows an inline "X broadcast detected" hint. Pressing Enter opens a decision sheet that checks the broadcast first, then offers three outcomes:

- **Record this broadcast** — adds the account, checks it, starts recording and opens the player.
- **Switch platform** — picks a new default from the registered platforms, then focuses the add box.
- **Back to TikTok** — restores TikTok as the default and focuses the add box.

The sheet also offers "Preview without adding" (streamed through the app's local HLS proxy, no account created), a Retry state on failure, and a "Don't ask again for X links" checkbox. It is keyboard navigable (arrows, Enter, Escape) and works with both Glass and Mica window materials.

## Cookies

One-click cookie helper and profiles. Cookie names and values never leave the machine. X broadcasts use public playback URLs and need no cookies.

## Recordings

Play, search, trim, optimize, repair, export, delete. Recording delete is reliable: transient Windows file locks are retried server-side, thumbnails are aborted before deleting, and bulk delete reports honest per-file results.

## Stats

Viewer charts, sessions, CSV export.

## Activity

Live log of checks, recordings, reconnects, errors.

## Settings

Folders, notifications, rate-limit saver, updates, theme, limits, window material, Discord Rich Presence, telemetry. See [Settings](Settings.md).