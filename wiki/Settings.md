# Settings

| Setting | Default | Notes |
|---|---|---|
| Output folder | `Videos\TikTokRecorder` | MP4s go here, in a folder per creator; **Browse…** opens Explorer's folder picker |
| File name | `{creator} - {date} {time}` | Name pattern for new recordings; see [File names](Recording.md#file-names) |
| Poll interval | 90 s | How often regular accounts are checked (auto-record accounts check every ~60 s) |
| Auto-record | Off | Master switch; records live accounts whose per-account toggle is also on |
| Rate-limit saver | On | Backs off offline regular accounts, with a full check at least every 15 minutes or so; auto-record accounts still run full checks |
| Max concurrent | 9 | Simultaneous recordings |
| Quality / encoder | Best / Auto | GPU encoder is detected automatically |
| Min free disk | 5 GB | Stops recording before the disk fills |
| Retention | Off | Delete recordings older than N days |
| Notifications | go-live / finish / error | Desktop alerts, optional sound and a Discord-compatible webhook |
| Phone access | Off | Start and stop recordings from a phone on your network — see [Phone access](Phone-Access.md) |
| Discord Rich Presence | Off | Optional "now playing" Discord status — see [Discord Rich Presence](Discord-Rich-Presence.md) |
| Theme | Dark | Dark, Blackout, Midnight, Tungsten, Phosphor, Light, Paper, Fog, Catppuccin Mocha, Catppuccin Latte, Nord, Dracula, Gruvbox, Tokyo Night or Rosé Pine |
| Window material | Flat | Flat (default), Liquid Glass, or Mica |
| Automatic update checks | On | Checks at startup and every 15 minutes while the app is running |
| Room lookup through tikrec | On | Sends a creator's handle to `tikrec.com` when TikTok's own lookup doesn't return a room ID |
| Send usage telemetry | On | Includes the creators you track; see [Privacy and telemetry](Privacy-and-Telemetry.md) |

## Window material

- **Flat** (default)
- **Liquid Glass**: the menu, top bar, dialogs and messages float on glass that bends what passes behind its edges. Lists and cards stay solid. It turns solid when Windows' "Transparency effects" is off.
- **Mica**: on Windows 11 22H2 and later, Windows draws its own Mica behind the app, tinted by your wallpaper and neutral while the window is inactive. Elsewhere the app draws a similar look. A theme only changes the accent colour here.

One material at a time. Click a theme or material to try it, then save to keep it. Switching the setting back restores the flat theme right away.

## Notifications

Desktop alerts, optional sound and a Discord-compatible webhook. Notifications include go-live, finish and error events.

## Backup

**Settings → Backup** exports your settings as JSON. Be careful sharing it — it can contain proxy or webhook URLs and your Euler Stream key.

## Cookie warning

The app warns you on first launch and shows a banner until every tracked account has a profile assigned. Cookie prompts stay dismissed once configured or acknowledged.

## Other

- Grid max tiles (`grid_max_tiles`, default 16, clamped 1–36) caps multiview autoplay; high counts need a capable GPU and bandwidth, and extra feeds stay paused until clicked.
- First-run cookie warning and a plain-language tutorial for manual cookie addition.