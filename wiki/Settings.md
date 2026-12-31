# Settings

| Setting | Default | Notes |
|---|---|---|
| Output folder | `Videos\TikTokRecorder` | MP4s go here, in a folder per creator; **Browse…** opens Explorer's folder picker |
| File name | `{creator} - {date} {time}` | Name pattern for new recordings; see [File names](Recording.md#file-names) |
| Poll interval | 90 s | How often regular accounts are checked (auto-record accounts check every ~60 s) |
| Auto-record | Off | Master switch; records live accounts whose per-account toggle is also on |
| Rate-limit saver | On | Backs off offline regular accounts, with a full check at least every 30 minutes or so; auto-record accounts still run full checks |
| Max concurrent | 9 | Simultaneous recordings |
| Quality / encoder | Best / Auto | GPU encoder is detected automatically |
| Min free disk | 5 GB | Stops recording before the disk fills |
| Retention | Off | Delete recordings older than N days |
| Notifications | go-live / finish / error | Desktop alerts, optional sound and a Discord-compatible webhook |
| Discord Rich Presence | Off | Optional "now playing" Discord status — see [Discord Rich Presence](Discord-Rich-Presence.md) |
| Theme | Dark | Dark or light |
| Window material | Flat | Flat (default), Liquid Glass, or Mica |
| Automatic update checks | On | Checks at startup and every 15 minutes while the app is running |
| Room lookup through tikrec | On | Sends a creator's handle to `tikrec.com` when TikTok's own lookup doesn't return a room ID |
| Send usage telemetry | On | Includes the creators you track; see [Privacy and telemetry](Privacy-and-Telemetry.md) |

## Window material

- **Flat** (default)
- **Liquid Glass** (translucent blur with a pointer highlight)
- **Mica** (calm Windows 11-style tinted material with flat layered surfaces)

One material at a time; applies in the native window and the browser fallback alike. Liquid Glass respects reduced motion. Switching the setting back restores the flat theme right away.

## Notifications

Desktop alerts, optional sound and a Discord-compatible webhook. Notifications include go-live, finish and error events.

## Backup

**Settings → Backup** exports your settings as JSON. Be careful sharing it — it can contain proxy or webhook URLs and your Euler Stream key.

## Cookie warning

The app warns you on first launch and shows a banner until every tracked account has a profile assigned. Cookie prompts stay dismissed once configured or acknowledged.

## Other

- Grid max tiles (`grid_max_tiles`, default 16, clamped 1–36) caps multiview autoplay; high counts need a capable GPU and bandwidth, and extra feeds stay paused until clicked.
- First-run cookie warning and a plain-language tutorial for manual cookie addition.