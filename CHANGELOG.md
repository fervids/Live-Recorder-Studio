# Changelog

## 9.8.1

- **Chat on the preview, on your phone.** Comments now run over the video, so you can read them without scrolling. The speech-bubble button hides them.
- **Everything on one screen.** The video, chat and record button fit together.
- **Roomier screens.** Adding an account is a **+** button at the top, and account and recording cards have more space.
- **Replay chat stays in view** under a recording on your phone.
- **Fixed:** System health, Backup, Check for updates and What's new could not be reached on a phone.

## 9.8.0

- **Use the app from your phone.** Turn on **Settings → Integrations → Phone access**, scan the QR code, and the whole app opens on your phone, laid out for a small screen. It is off until you turn it on.
- **Everything comes along.** Watch and record lives, manage creators, play and trim recordings, edit cookie profiles, read stats and change settings.
- **Download recordings to your phone** from a recording's menu.
- **Your secrets stay on the PC.** A phone can replace saved cookies, keys, proxy and webhook addresses, but never read them back.
- **Export saved chat as CSV.** A recording with saved chat now has **Export chat** in its menu.
- **PC and phone stay in step.** A setting saved on one shows up on the other.

Phone access is not encrypted, so turn it on only on a network you trust. Windows may ask you to let the app through the firewall: allow it on private networks.

## 9.7.3

- **Live likes.** With chat connected, the Studio preview shows the live's like count beside the watching count.
- **Chat stays when you switch.** Looking at another creator no longer clears the chat of a live one you aren't recording.
- **Clearer conversion status.** A recording that saved an MP4 no longer says "Conversion failed" when the video only looks damaged. The raw capture is still kept.

## 9.7.1

- **Live chat without recording.** Watching a creator with Chat on now shows their chat in Studio. It uses your Euler Stream plan while you watch, and watched chat isn't saved.
- **Coins sent.** Live chat now totals the coins and gifts received since it connected.
- **A live watching count.** With chat connected, the number of viewers updates as it changes.
- **Smoother replay graph.** The viewer graph's marker now moves with the player bar while you drag.

## 9.7.0

- **More reliable live detection.** When TikTok or your connection doesn't answer, a creator now shows as unknown instead of offline, and the app keeps checking.
- **Checks no longer hold each other up.** A creator who has never been live used to pause everyone's checks for about 45 seconds. Creators with auto-record or a higher priority are now checked first.
- **Calmer rate limits.** When TikTok asks the app to slow down, it waits and carries on instead of freezing.
- **Better restarts.** The app checks a creator again seconds after their recording ends, so it restarts sooner if they're still live and shows fewer false "Recording failed" alerts.
- **No more endless retries.** Auto-record no longer restarts a live that sends no video over and over. It now waits longer between tries, up to 30 minutes.
- **Restricted lives say so.** They no longer look like the creator is simply offline.
- **Profile pictures in chat.** See who's talking, live and on replay. No pictures are loaded while a proxy is set.
- **A viewer graph on replay.** See how many people were watching above the timeline, and jump to the busiest moment. It appears on recordings made with 9.7 or later.
- **Top gifters.** The chat panel shows who sent the most coins, including on chats you already saved.
- **New icons.** One matching set across the app, with the current page filled in and a few that move when you point at them.
- **A warning on request shaping.** Settings now tells you to leave those options alone unless you know what they do.

Sorry for all the updates lately. We're just trying to make the app better for you.

## 9.6.0

- **Thirteen new themes.** Catppuccin Mocha and Latte, Nord, Dracula, Gruvbox, Tokyo Night, Rosé Pine, Blackout, Midnight, Tungsten, Phosphor, Paper and Fog. Try them under Settings -> Appearance & updates.
- **Real Mica and a new Liquid Glass.** On Windows 11 22H2 and later, Windows now draws Mica itself, title bar included. Liquid Glass is now used only for the menu, top bar, dialogs and messages, and bends what's behind them.
- **Alerts when any creator goes live.** "Notify when an account goes live" did nothing unless "Check all accounts" was also on. Webhook messages still need "Check all accounts".
- **New sounds.** They are louder and clearer, with new ones for a recording ending and an update being ready. The start sound no longer goes missing.
- **Previews no longer freeze.** A live preview reconnects when you reopen the app from the tray, and when a stream drops.
- **Gifts are counted in coins.** Chat replay now shows the same price as TikTok. Chats you already saved show coins too.
- **A tidier app.** Questions such as removing an account open inside the app instead of a browser pop-up. Text, colors and messages are calmer.

You may get more alerts than before: "Notify when an account goes live" is on by default and now covers every creator you track. Turn it off under Settings -> Notifications.

## 9.5.0

- **Chat replay.** Save a live's chat and gifts, then watch them play back in time with the recording. It uses your own free Euler Stream key, and you choose which creators to save. Set it up under Settings -> Integrations.
- **Live chat in Studio.** See messages and gifts as they arrive while you record a creator with Chat on.
- **Euler Stream usage in the sidebar.** See how much of today's allowance you have used. The app connects only while recording, and showing chat in Studio uses nothing extra.
- **Live creators no longer show as offline.** Creators without Auto-record could be missed until you pressed Check. The app also notices new lives sooner.

Chat replay is off until you add a key. Euler Stream then receives your key and the handles of creators you record with Chat on, and viewers' names are saved with the recording on your PC. Chat stays off while a proxy is set, and it can't be added to recordings you already have.

## 9.4.6

- **Remove the likes count.** The Studio preview no longer shows likes, and the app no longer reads them from TikTok or saves them with new recordings.

## 9.4.5

- **Longer trims work properly again.** Trims that took more than a few seconds showed no progress and then an error, even when the clip was saved. You now see the progress, and the real reason if a trim fails.
- **Back-to-back lives are both recorded.** If a creator goes live again while their last recording is still converting, the new live is recorded too. Converting no longer counts towards your limit on simultaneous recordings.
- **Cookie profiles stay with the right creators.** Editing a profile could move it in the list, so creators ended up using a different login.
- **Creators who change their username keep working.** The app follows the new name and keeps their stats. If you already track someone with the new name, both entries stay as they are.
- **Safer data.** If the app's database is damaged, it no longer loads part of your data and saves over the rest. Footage from TikTok's backup stream type is kept as a separate file if it can't be added to the recording, and a recording can't be edited or deleted while it is still converting.

If you edited a cookie profile in an earlier version, check on the Accounts page that each creator uses the right one. Recording while converting makes the computer work harder.

## 9.4.4

- **Interrupted recordings are finished for you.** If the app closed, crashed or lost power before a recording was converted to MP4, it now finishes the job the next time it starts. This includes recordings left behind by earlier versions.
- **Optimize and Repair can no longer cut an unfinished recording short.** On a recording that was never converted, they could keep only the part before the first reconnect and replace the original. They now refuse these files.
- **Recordings recover faster when a stream freezes.** The app gave each new connection too little time and could take several tries to pick the stream up again, so more of the live was missed.
- **Fixes.** The minimum free space setting now also applies to TikTok's backup stream type. Recordings you stop yourself, or that stop at a time or disk space limit, now keep their title, creator and date.

The first start after updating may take a while to convert unfinished recordings. The original capture is deleted only after its conversion succeeds. Your settings and accounts are not changed.

## 9.4.3

- **Creators show up when they go live, even without auto-record.** The app could keep checking a creator's previous LIVE and show them as offline until you checked by hand. They now appear on their own, usually within 30 minutes. Creators with auto-record on were not affected.
- **You get an alert when your TikTok login expires.** An expired login makes live creators look offline. The app now checks your cookies shortly after it starts, every 6 hours and when you change them, then alerts you once if TikTok has signed you out. It uses the "Notify when a recording fails" setting.
- **Checking cookies gives the right answer.** The check could say "Cookies are working" for a login that had already expired.
- **Fewer requests to TikTok.** Checking a creator who is still offline usually takes one request instead of two, which lowers the chance of being rate-limited.
- **Fixes.** When TikTok refuses a lookup, the creator shows as unknown instead of offline. A failed check no longer clears a creator's name and picture. Private or country-blocked LIVEs are no longer reported as expired cookies, and auto-record no longer waits on cookie status.

This release also includes a code cleanup, plus updates to the README, website and build tools that don't change how the app works.

Your settings, accounts and recordings are not changed.

## 9.4.2

- **The app has a new look.** Navy and cyan in the dark and light themes, with a title on every page and a simpler sidebar. Red now only means live or recording.
- **Studio fits your window.** The preview sizes itself so the recording buttons and live accounts stay in view. Live accounts are compact cards you click to switch the preview.
- **The activity meter is an RGB equaliser.** It speeds up while recording and goes grey when nobody is live. If Windows is set to reduce motion, it stays still.
- **Accounts, Recordings and Stats are easier to read.** Priority shows only when you set one, thumbnails are bigger, and the comparison chart has a legend.
- **Fixes.** Light theme: Stop buttons and live badges are red again, and viewer counts over the video are readable. Settings no longer runs off the side of narrow windows. The "Cookies are required" message goes away once cookies are set up.

Your settings, accounts and recordings are not changed.

## 9.4.1

- **Creator folders now show just your videos.** Thumbnails, timeline strips and recording details move to a hidden `.recorder-data` folder beside them. Existing folders are tidied when the app starts.
- **Smooth-scrubbing copies take far less space.** In tests they were about a fifth of their old size, and only the newest three are kept. Old copies are deleted, and a new one is made the next time you open a video, so scrubbing may be less smooth for the first few minutes.
- **Failed recordings no longer leave empty files behind.** Existing 0-byte `.flv` files in creator folders are deleted. A creator's folder is also removed when you delete the last video in it.

Your recordings, and any `.flv` files with video in them, are not changed. If you go back to an older version, it won't show some recording details and will make new thumbnails next to your videos.

## 9.4.0

- **Clips now save in the creator's folder.** Trimmed clips used to land in the main output folder. They now sit next to the original recording.
- **Recordings have clearer names, and you can change the pattern.** New files look like `creator - 2026-12-30 14-05-09.mp4`. Set your own under Settings -> Recording -> File name, using the creator, live title, date and time. Existing files keep their names.
- **Clip names accept more characters.** You can use other languages, emoji and brackets, and clips of clips are numbered.

## 9.3.1

- **Recording no longer fails with "only 0.0 GB free" when the disk has space.** If the recordings folder and the folder above it didn't exist yet, the free-space check read the disk as full and blocked every recording. It now measures the drive the folder will be created on.
- **Privacy wording now says what the app sends.** The app's Settings, Feedback and Cookies pages now call it usage telemetry and say it is on by default and includes the creators you track. They also say when a creator's handle goes to a room-ID lookup service. What the app sends has not changed, and you can still turn telemetry off in Settings -> Privacy.
- **The bundled FFmpeg is now a fixed, checked version.** Each build includes FFmpeg 9.1 and stops if the download doesn't match its published SHA-256 checksum.

## 9.3.0

- **Reconnects no longer leave stutter or duplicate seconds in a recording.** When TikTok rotates the stream connection, the app joins the pieces at a keyframe, cuts the overlap the server sends again, and keeps repeated setup tags from confusing the player. If FFmpeg reports damaged timestamps, the MP4 comes out more than 5 seconds short, or the stream changes codec, the raw FLV stays beside the MP4 for repair.
- **Paused lives keep recording, and H.265 converts on older FFmpeg builds.** A room that pauses now counts as live instead of ending the recording. H.265 streams are converted through enhanced FLV with the `hvc1` tag Apple players use, and video that changes resolution mid-stream gets matching sample entries and parameter sets.
- **Stopping an FLV recording no longer corrupts its final frame.** A stop can land in the middle of an FLV tag; conversion now drops those unfinished bytes. The saved MP4 decodes to the end.
- **HLS and reconnect handling hold up better.** HLS requests send the browser headers and a 15-second read timeout. The app picks HLS or FLV for each stream URL, not only the first one, and the duration limit counts across retries. A server that keeps closing the stream quickly triggers 4, 8, and 10-second waits, and stalls show up in the log.
- **Adding a creator is easier when lookup fails.** Enter a numeric room ID or a TikTok link with `room_id` in the add box. Empty or non-JSON TikTok replies are retried, TikRec signing gets two bounded retries, and a one-time tip points to Settings -> Proxy URL when TikTok blocks your IP.
- **Reveal in folder now opens a visible Explorer window.** The recording is selected, including paths with spaces, commas, or non-Latin characters.

## 9.2.1

- **Reveal in folder works again on Windows.** The Recordings menu's Reveal in folder action now opens File Explorer with the recording selected, including paths that contain spaces.

## 9.2.0

- **Updates can install themselves while the window is hidden.** After an update downloads and the app has been idle in the tray with no recording running for about 10 seconds, it restarts into the new version by itself and stays in the tray. Showing the window or starting a recording resets the countdown. It checks for active recordings again right before restarting and waits while any recording is running. A silent update skips the "What's new" popup; the notes stay under Settings -> What's new. Normal updates still show them once after restarting.
- **Telemetry keeps your country and drops your IP.** The collector reads the country from the connection so the private dashboard can show where the app is used, then stores only the two-letter country code with the installation ID. The raw IP stays in memory for rate limiting and is discarded after that. Turning telemetry off now retries the server-side delete if the request fails, and removes the installation, country, feedback, replies, and related rate-limit rows.
- **The telemetry dashboard shows countries and a world map.** Installations show a flag and full country name instead of an IP address. A new "Where installs are" panel plots soft blobs on a world map using installs active in the last 30 days by country, with a country list and counts below it.
- **Stalled previews recover on their own.** Preview tiles wait for the first video bytes before reporting success, so a dead CDN URL returns an error and the player retries another cached stream. A tile that sits on its loading letter for 15 seconds gets a fresh preview attempt. When TikTok rate limits a resolve, previews use a cached alternate stream first.
- **Reinstalls stay one installation in the dashboard.** Snapshot-less events from a session now follow the merged install instead of creating a second row.

## 9.1.0

- **Multiview just went big: up to 36 live previews at once.** The grid ceiling jumps from 9 to 36 tiles, and 16 tiles autoplay by default. Feeds are spread across extra local connections so huge grids stay smooth, tile controls react instantly, and dense layouts switch to compact overlays. Installs still on the old default move to 16 automatically; custom values are kept.
- **Bulk controls for your creator list.** Select a stack of accounts and flip Auto-record on or off together, or remove them from one clear confirmation dialog. Active recordings on removed accounts stop safely, while your saved files stay right where they are.
- **The Recordings page now matches Accounts.** Search, select, reveal or delete recordings in bulk, and get the same clean confirmation dialogs for delete, optimize and repair. Anything still recording wears a Recording badge and stays locked until it finishes.
- **Recordings built to survive long lives.** Recording and previews now share a throttle guard that respects Retry-After and backs off cleanly on rate limits, captcha pages and CDN hiccups. Recordings re-resolve expired or rotated stream URLs, keep one continuous timeline across reconnects and HLS retries, and finish cleanly when a stream really ends. Previews refresh signed URLs in the background, retry with staggered timing (click a reconnecting tile to retry now), pause when the window is hidden, and resync after a dropped connection. Even Windows network timeouts reconnect instead of cutting the capture short.
- **Scrubbing looks and feels fast now.** Timeline thumbnails fill the bar edge to edge with no gaps, load immediately when the player opens, and use a compact cached strip in both the player and trim editor. New recordings get their previews prepared automatically.
- **Quit without chopping off a recording.** The app stops active captures and waits for them to finalize and convert before exiting. Finished recordings no longer stay stuck as recording, and saves are ordered so settings and history survive concurrent updates.
- **Safer cleanup, clearer setup.** Output folder choices reject drive roots, home folders and standard media folders, and retention leaves loose unknown MP4s alone. The Output folder has a native Windows Browse… picker, FFmpeg path guidance matches what Settings accepts, and the dead Telegram upload option is gone.
- **Faster, cleaner everyday use.** The sidebar engine meter is back with a refined animated spectrum, Settings tabs and tools have icons, the Check button holds its place, and recording lists reuse cached file checks.
- **Important fixes under the hood.** Trim and optimize races are fixed; signed stream URLs and proxy secrets are scrubbed from logs and webhooks; webhook destinations are checked against private and reserved addresses; HLS preview failures report real errors; and the telemetry service enforces its request-size cap while reading.
- **Heads-up before you update: auto-delete is permanent.** Auto-delete is off by default (0 = never delete). If you set it to 90 days, for example, finished recordings older than 90 days are permanently removed from disk when cleanup runs; lowering the number deletes older files sooner. Check Settings → Recording → Auto-delete recordings after and set it to 0 if you want to keep everything.

## 9.0.0

- **A fresh look built around the broadcast stage.** The whole app now uses a warmer graphite palette with a signal-cyan accent, coral reserved for live and recording, larger type, borderless surfaces, and a clearer sidebar grouped into Workspace, Library and insights, and Setup and support. Alt+1–8 shortcuts still reach the same pages, and the sidebar now carries the proper app logo.
- **Studio is cleaner at a glance.** The empty player is an idle monitor with a subtle viewfinder grid instead of text sitting on top of the banner art. Its message changes with what is actually happening: nobody live, an offline creator, connecting, or a lost signal. Idle accounts appear as compact chips under Live now, and the right rail shows Sessions and a live-first Tracked list with AUTO tags and an add button.
- **Accounts is easier to scan and edit.** Viewer counts moved into the status column, actions are reduced to Check, Record and a more menu, and Edit details opens an inline editor for tags, priority, cookie profile and notes instead of three browser prompts.
- **Recordings rows are much quieter.** Rows now lead with Open and Trim, with Repair, Optimize and Reveal tucked into a menu; the Not seekable warning carries its own Optimize action. Search, sort and utility buttons sit in one header row, and bulk actions only appear once something is selected.
- **Settings is organized into sections.** A filterable rail swaps between Recording, Automation, Notifications, Integrations, Request shaping, Appearance and updates, and Privacy. A sticky footer tracks unsaved changes with Discard, Reset and Save (Ctrl+S), fields stop stretching across the whole window, and helper text is shorter.
- **New sound effects.** Live alerts, recording starts, saved clips, failures and UI navigation now use a small synthesized sound kit instead of a single beep. Turn it on or off with Settings → Notifications → Play sound effects and audition each cue with the new Preview sounds buttons.
- **Both themes and window materials were retuned.** Light theme, Liquid Glass and Mica follow the new palette, with calmer motion and stronger contrast on text and controls.
- **Smaller fixes and polish.** Screenshots were refreshed, the trim editor keeps its exact layout with the new accent, and layouts were checked at the default 1480×940 window, 1784×961, and the 900×600 minimum.

## 8.3.1

- **Frame-by-frame stepping is steady now.** The arrow keys, comma/period and the on-screen step buttons no longer flash to a different frame after stepping. The scrub preview now keeps the recording's exact frame timestamps, only appears once its target frame is ready, and each press moves exactly one frame, even on recordings with millisecond-rounded or variable frame timestamps.
- **The frame counter matches the picture.** The frame badge now counts the frame actually shown, starting at 0 for the first frame, instead of the requested time.
- **The admin telemetry dashboard reads far less from the database.** Authenticated admin responses are cached for 60 seconds and cleared on changes, the dashboard auto-refreshes every 5 minutes and pauses while its tab is hidden, duplicate 7-day requests are skipped, and new covering indexes plus a combined overview query keep range scans index-only.

## 8.3.0

- Redesigned the admin telemetry dashboard from top to bottom. Clear KPIs, readable charts, grouped errors, fleet snapshots, filterable installations, and a user feedback panel.
- Added in-app feedback with a reply channel. Pick a category and send a note from the Feedback page (Alt+8). You can answer from the admin dashboard and users see your reply in the app, with a notification when it arrives. No email or account is collected.
- Stopped telemetry duplicates. Events now carry a server-side dedupe key, and reinstalls on the same machine merge into one installation. A "Clean duplicates now" button in the dashboard clears older rows.
- Test builds never send telemetry, even with the setting on. The app blocks the client and the collector drops any batch tagged by a test build.
- Improved the marketing page for search: canonical and social metadata, structured data for the app and FAQ, robots.txt and sitemap.xml.
- Rewrote user-facing copy across the app, release notes, and telemetry dashboard so it reads plainly.

## 8.2.9

- The app checks for updates at startup and every 15 minutes while it's running, so you don't need to restart to find out about a new release. When the app is idle it downloads the signed update in the background. Installing it then takes one restart.
- Added a "See what's new" button next to "Install and restart", plus a release notes window for the incoming version. After an update restarts, the notes window opens once by itself. You can also read your current version's notes under Settings -> What's new.
- Added a warning when a recording is in progress. The banner names the active accounts and waits to download the update. Clicking install opens a confirmation so you can let your recordings finish instead of losing a live capture.
- Release pages now lead with a short download table (installer or portable zip) and a collapsible explanation of the other files in Assets.
- Rewrote the in-app copy across settings, cookie setup, telemetry, and update messages so it's easier to read.

## 8.2.8

- Removed the X (Twitter) broadcast recorder and platform chooser. Recording and preview are TikTok-only again. If you added an X broadcast in an earlier test build, those accounts are removed when you upgrade and Activity will note it. Your TikTok accounts, cookies and recordings stay as they are.
- Failed optimize and repair jobs now show as errors. They used to finish with `ok: false` and `status: done`, so the player treated them as successful. The job now reports `ok` and shows the reason, with sensitive text redacted.
- Fixed a few background issues: changing `ffmpeg_path` while thumbnails or filmstrips run no longer races with the recordings library, a negative `cookie_profile` value no longer causes a crash, and leftover order and stats entries for removed accounts are cleaned up on load.
- Updated the contributor, pull request, architecture and development docs for the Go build, and kept the Segoe UI Variable font and the focus ring on trim handles from the last UI pass.

## 8.2.7

- Anonymous telemetry is now **on by default**, so crashes, broken updates and recording failures are visible without waiting for bug reports. You can still turn it off under **Settings → Send anonymous telemetry**, and `TLR_TELEMETRY=0` disables it regardless of the setting.
- Removed an unused streaming-platform integration along with its recorder adapter, media allowlist entry and tests. Recording and preview remain TikTok-only.
- No change to recording formats, the player or trimming.

## 8.2.6

- Internal maintenance release with no user-facing changes recorded.

## 8.2.5

- Each account row shows cookie health. Click the badge to check the cookies again, and auto-record pauses for that account when cookies expire or requests get rate-limited.
- If a recording stops because the stream dropped, it restarts when the creator is back within two minutes. Change `resume_window_seconds` in Settings to adjust that window.
- TikTok retries now include a small random offset, so accounts do not all retry at the same moment.
- The last failed recording's error kind appears on the account row, for example `stream_unavailable` or `ffmpeg_missing`.
- Saved accounts carry a platform label. Accounts saved by older versions are treated as TikTok.

## 8.2.4

- Filmstrip sprites preserve the video's aspect ratio (letterboxed) instead of stretching portrait frames.
- Cached sprites use a new filename so old stretched sprites are ignored and regenerated.
- Old filmstrip caches are cleaned up with recordings.

## 8.2.3

The "Live now" strip in Hero view stopped rebuilding itself on every status update.

The app broadcasts an update about twice a second while a recording is running. The strip treated each one as a reason to recreate all its tiles, so the cover images reloaded and the row flickered. Clicking a tile could also land on a node that was about to be replaced.

The strip now keeps its tiles between updates. A status update changes the viewer count, the recording dot or the selected tile in place. When viewer counts swap the order, the tiles move without being recreated. Tiles are rebuilt only when someone goes live, goes offline or is added or removed. The record button in the player had the same habit of rewriting its label on every tick; it now only writes when the label changes.

Switching streams still takes about a second while the new feed opens and buffers in the player.

### Download

- `TikTokLiveRecorder-v8.2.3-win64.zip`
- `TikTokLiveRecorder-v8.2.3-win64.zip.sha256`
- `tiktok-live-recorder-studio-setup-8.2.3-amd64.exe`
- `release-attestation.sigstore.json`

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is bundled in both artifacts.

## 8.2.2

- Player filmstrips are now generated server-side with ffmpeg and cached as a JPEG sprite.
- No browser-side video seeking is needed for previews, fixing blank and incomplete strips.
- Added `/api/recordings/filmstrip` with a generated test covering the sprite dimensions.

### Notes
- The sprite is cached beside the recording as `<name>.filmstrip.jpg` and regenerated when the video changes.

## 8.2.1

- Player filmstrip now waits for the all-intra scrub proxy before building, so previews load faster and more completely.
- Filmstrip frame draws wait for decoded frame data, reducing blank/incomplete frames.
- Rebuilds the filmstrip once the scrub proxy becomes ready.

## 8.2.0

- Full semantic versioning support in the updater (pre-release and build metadata).
- Update status now reports upgrade type (major/minor/patch/prerelease).
- Update channels: stable and beta.
- Beta channel scans recent releases and selects the highest SemVer.
- Update banner shows the upgrade type.

### Notes
- Existing version comparisons remain backward compatible.

## 8.1.0

- Recording previews (thumbnails) in the Recordings list now load from the server-side
  ffmpeg thumbnail generator, which is faster and more reliable than the previous
  in-browser video-seek approach. Incomplete/blank thumbnails are fixed.
- Automatic fallback to the in-browser generator if a server-side thumbnail cannot
  be produced.

### Notes
- Existing `.jpg` sidecar thumbnails continue to be served as before.
- No configuration changes required.

## 8.0.4

Telemetry is opt-in now, and the cookie helper's browser debugging is restricted to this app alone at loopback.

Behavioral sandboxes score unsigned, self-updating apps heavily, and default-on telemetry was the part most worth fixing for real: it sent heartbeats and a hardware snapshot to a monitoring server before the user had chosen anything. Telemetry is now **off by default**. Fresh installs collect nothing, probe nothing, and create no telemetry state. Installs that carried the old seeded-on default are switched off once on first load of this version; if you had telemetry on and want it back, turn **Settings → Send anonymous telemetry** back on. Nothing else about the telemetry payload changes for people who opt in.

The cookie helper (Cookies page) launched Edge with remote debugging open to any origin (`--remote-allow-origins=*`). It now binds debugging to `127.0.0.1` explicitly and allows only this app's own loopback Origin to connect. The helper is unchanged otherwise: you still log in yourself in the private window, and only TikTok cookies are read.

The [Troubleshooting](https://github.com/fervids/Live-Recorder-Studio/wiki/Troubleshooting) wiki and [`SECURITY.md`](https://github.com/fervids/Live-Recorder-Studio/blob/main/SECURITY.md) gained a short "antivirus flags the app" section explaining which sandbox signatures match which feature, and how to verify a download or report a false positive.

### Download

- `TikTokLiveRecorder-v8.0.4-win64.zip`
- `TikTokLiveRecorder-v8.0.4-win64.zip.sha256`
- `tiktok-live-recorder-studio-setup-8.0.4-amd64.exe`
- `release-attestation.sigstore.json`

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is bundled in both artifacts.

## 8.0.3

A small fix release. One visible bug is gone, and the README badges changed.

On the Accounts page, the little pencil at the end of each account's Details cell used a CSS class that already belonged to the trim editor. That class positions a dark pill at the bottom-left of its container, so every row's pencil landed in the same corner instead of in its own cell. The pencils stacked into one black box at the bottom of the card. The account pencil has its own class now and sits where it should, at the end of the Details text.

The README badges are custom SVGs now instead of shields.io images. Same facts, same links, and the release badge reads its version from the code so it stops going stale between releases.

### Download

- `TikTokLiveRecorder-v8.0.3-win64.zip`
- `TikTokLiveRecorder-v8.0.3-win64.zip.sha256`
- `tiktok-live-recorder-studio-setup-8.0.3-amd64.exe`
- `release-attestation.sigstore.json`

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is bundled in both artifacts.

## 8.0.2

A fix release with a single change. In-app updates restart into the new version on their own now.

Updating from inside the app used to leave the old version running in the system tray. The download and the file swap worked, and the restart never happened, so the new version only started after quitting the app by hand and opening it again. The window was hiding to the tray during the restart instead of closing, which cancelled the restart. Window closes that are part of an app quit go through for real now. Clicking the window's close button still hides it to the tray.

One consequence to know about: this fix is in the version you are updating to. If you are on v8.0.1, this one update still needs a manual quit from the tray before the new version starts. Updates after v8.0.2 restart on their own.

### Download

- `TikTokLiveRecorder-v8.0.2-win64.zip`
- `TikTokLiveRecorder-v8.0.2-win64.zip.sha256`
- `tiktok-live-recorder-studio-setup-8.0.2-amd64.exe`
- `release-attestation.sigstore.json`

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is bundled in both artifacts.

## 8.0.1

A fix release. The headline change is in the recorder.

Recordings used to stay on RECORDING after the creator ended their live. The recorder only checked whether the room was still live when the CDN connection stalled or closed, and every arriving chunk reset those checks. When TikTok's CDN kept sending after the end, nothing ever fired, the session ran on, and the file kept growing. The recorder now re-checks the room every 30 seconds while it captures. Two checks in a row reporting the live ended will finish the session and convert the file. A failed check (network error, rate limit) never ends a recording on its own, so a healthy stream with a shaky API connection keeps recording.

Two smaller fixes ride along. The `/api/stop-all` endpoint returned success without stopping anything. It now stops every running recording, like it did in the Python build. And the status polling behind optimize, repair and scrub previews could lose a just-finished job and report "Job not found", because history pruning deleted finished entries in arbitrary order. Pruning now removes the oldest finished jobs first and keeps the newest 150.

The telemetry admin dashboard got a fix of its own in the same round. Its activity chart drew a flat line no matter how much data came in, because the bucket query divided by a float and never landed on a day boundary. That fix is already deployed on the Worker, and the historical data it was hiding is intact.

### Download

- `TikTokLiveRecorder-v8.0.1-win64.zip`
- `TikTokLiveRecorder-v8.0.1-win64.zip.sha256`
- `tiktok-live-recorder-studio-setup-8.0.1-amd64.exe`
- `release-attestation.sigstore.json`

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is bundled in both artifacts.

## 8.0.0

This is the release we have been building toward for a long time. v8 is the Go release. The Python backend, the pywebview shell and the PyInstaller packaging are deleted from this repo, replaced by one Go binary with the web UI embedded in it. Same database, same settings, same recordings folder, so an existing install picks up right where it left off.

One exe (about 18 MB of it) now does the whole job. Startup is a plain listener bind before the window opens, which kills the old class of boot-screen and "127.0.0.1 refused" failures. The tray is a framework tray instead of hand-written Win32. Double-clicking the icon while the app is already running brings the existing window forward instead of opening a second copy. And the tray icon finally shows up in the overflow tray.

Recording got tougher in the places that used to bite. If the CDN lags or closes the connection mid-live, the recorder checks whether the creator is still live and reconnects the same session instead of converting a chopped-up file. Fresh signed stream URLs picked up during a session are actually used now; a loop bug in the port meant they were collected and then ignored. A manual recording that hit a CDN hiccup at 97 seconds and converted itself while the creator was still live is the bug that forced this rework, and it is covered by regression tests now.

Updates changed shape too. The app checks for signed delta updates at startup and the banner offers Install and restart. The download is verified against the project update key before anything is applied, then the app restarts into the new version on its own. Releases are signed with that update key, which is still not Authenticode, so SmartScreen may warn on a first download until a certificate exists.

The honest casualty list is short. Telegram upload did not make the move and is dropped. The setting remains and does nothing. Everything else carried over: preview with HLS proxying and timestamp repair, scrubbing, trim/optimize/repair, retention, cookie profiles and the cookie helper, Discord presence, and telemetry with a queue format proven compatible with the Python client in both directions.

### Validation

We ported the Python regression suite to Go in the final pass (151 more tests, taking the Go test suite past 13,000 lines across 22 packages) and it caught seven real bugs before release, including a file-delete path that removed other people's sidecar files and a mutex deadlock that froze the backend behind its first recording. The parity oracle compares this build against the last Python build on a copy of a real database and passes 43 of 43 checks. Live gates recorded real creators end to end, including an unattended auto-record that started when the creator went live and stopped cleanly to a verified MP4. CI builds the release artifacts and attests the zip with Sigstore.

### Download

- `TikTokLiveRecorder-v8.0.0-win64.zip`
- `TikTokLiveRecorder-v8.0.0-win64.zip.sha256`
- `tiktok-live-recorder-studio-setup-8.0.0-amd64.exe`
- `release-attestation.sigstore.json`

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is bundled in both artifacts.

## 7.9.11

Two optional looks for the Studio window, plus a Discord status. Both new settings are off until you turn them on, and the flat theme stays the default. This release also carries the recorder, server and UI audit fixes that were prepared for 7.9.10. They never shipped as their own release, so they come along here. The notes for that round are in [v7.9.10](v7.9.10.md).

### Mica

Settings now has a Window material choice instead of the Liquid Glass checkbox: Flat, Liquid Glass, or Mica. Mica takes its cues from Windows 11. The window background is a soft tinted field with a fine grain over it. The sidebar and top bar are transparent, so the background shows through them, and cards and controls sit on flat layers with hairline borders. They carry no shadow, and nothing follows the pointer. Video stays opaque.

Liquid Glass works as it did in 7.9.6. Dark and light themes keep their own colours in both materials, and saving applies the choice at once. Picking Flat again puts the original theme back.

Settings saved before this change still work. The old liquid_glass flag is kept in step with the new choice, so an existing Liquid Glass setup carries over.

Mica here is drawn in CSS rather than taken from the Windows backdrop. The WebView2 window covers the whole client area, so a system backdrop would sit underneath it, and the Edge fallback window cannot show one at all. Painting it this way keeps the look the same in both windows and avoids the transparency that can break video playback.

### Discord status

Turn on Settings, Discord Rich Presence status and Discord shows what the app is doing. It reads browsing the Studio at idle, watching a preview when a stream is open, recording when a capture is running, and finishing the file when a capture stops. While recording, the elapsed timer counts up from the start of the session and the creator is named. Recording several at once shows how many, out of the concurrent limit you set. The status carries a GitHub button linking to this repository, and for a single creator there is a second button to their TikTok profile.

The status talks to the desktop Discord client over its local IPC socket. It connects on its own when Discord is running and reconnects if Discord restarts. Builds ship with the project's own Discord application registered, so users do not need to create anything. Tick the box, save, and the status appears. Anyone who registers their own Discord app can paste its Application ID into Settings to use that app instead.

Only public creator handles appear in the status. Stream URLs, recording filenames and paths never do. Switching the setting off, or closing the app, clears the status. Discord shows the buttons to other people viewing a profile, not on your own, so the status text and artwork link to the repository too. At idle the card is just the app name and what you are doing, with no repeated name line and no timer. The member-list line follows the activity: the browsing state at idle, and the creator details while watching or recording.

### Banner artwork

The new banner now heads the README and fills the startup screen. It also sits dimmed behind the empty Studio player, where it shows until a stream is loaded and then gives way to the video. On the project's Discord app it is the Rich Presence invite image, so a chat invite for a session carries the same artwork. The status itself still uses the square logo asset. Discord crops the large image, and the banner's text would be cut in that slot.

### Validation

The full test suite passes (992 tests, 4 skipped). The new tests cover material migration from the old Liquid Glass setting, the Discord activity text for each app state, the IPC framing, saving the Discord settings through the API, and the banner files with the boot page wiring. The Discord handshake and activity were also checked against a running Discord client.

### Download

- `TikTokLiveRecorder-v7.9.11-win64.zip`
- `TikTokLiveRecorder-v7.9.11-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.10

This release fixes what a full audit of the recorder, server and UI turned up. Most of the changes sit underneath the recording path, where a handful of edge cases could end a recording early, stretch its timestamps, or leave captured footage under a name that made it look finished when it was not.

CDN rotation now behaves the way the release notes for 7.9.2 said it did. When a connection returned HTTP 403, 429 or a 5xx after the first usable segment had already been written, the recorder stopped the recording and converted what it had. Anything past four kilobytes counted as usable, and four kilobytes is less than a second of video, so an expired signature partway through a long live could cut the recording off almost at once. Those errors now move on to the next candidate as intended, and when a room check during a stall reports the creator still live, freshly resolved stream URLs take the place of the signed URLs the recording started with. The command-line recorder had the companion problem: after one substantial download it could keep re-downloading the same URL indefinitely, because the bytes counter it compared against was captured once per candidate instead of once per attempt. It now ends, rotates and backs off within a fixed number of attempts, and the duration limit is checked on the silent retries too.

The timestamp normalizer held one clock for audio and video tags together. Audio and video tags commonly share a timestamp, and each shared timestamp was treated as a repeat, so the later tag (and everything after it) shifted 40 ms later. Over a long recording that stretches the file and walks the sound away from the picture. The clock is now kept per tag type, and complete tags that were buffered behind a partial reconnect header at the end of an attempt are written out instead of dropped. A header pattern inside a complete tag's payload is treated as data when the following bytes line up on a tag boundary, and as a reconnect when they do not, which keeps both the stale partial tag case and the payload case working.

Failed conversions keep their footage in the open. The command-line path used to leave raw FLV bytes in a file named `_flv.mp4`, which the library lists as a finished recording. It now renames the capture to a plain `.flv`, the same as the GUI path, and if that name is taken it picks the next free one. The GUI rename fallback used to delete the capture outright when the `.flv` name already existed; footage is never deleted to make a name free. Two encoder details came out of the same pass: the AMD AMF path passed a generic `-qp` that ffmpeg accepts and ignores, so the quality setting did nothing on those GPUs (the per-frame-type `-qp_i`, `-qp_p` and `-qp_b` options are used now), and `-fflags +genpts` sat after the input, where ffmpeg ignores it. It sits with the other input options now.

Cookie profiles were easier to damage than they should have been. A cookies file can hold several profiles as a list, and editing or deleting one entry rewrote the file with only that entry in it, taking the others with it, and deleting the base file emptied the whole list. Both operations now touch only the profile they were asked to touch. Adding a profile could also renumber the ones already there, because files were ordered by name and a new file whose slug sorted earlier shifted everyone after it onto a different login. Files are ordered by modification time now, and a new profile is stamped newer than the existing ones, so existing accounts keep pointing at the profile they were assigned. The startup cookie gate made the same kind of mistake in miniature: it read profile index `0` as "no profile assigned", so a correct single-profile setup got the warning anyway. Index 0 counts as assigned on the server and in the UI now.

Startup had two failure modes worth describing plainly. If the native window failed after the tray icon was installed, the cleanup that stops the tray also set the quitting flag, and the wait loop then closed the fallback browser window it had just opened and exited with code 0. Nothing appeared on screen and nothing reported an error. The flag is cleared when the fallback starts, because at that point it only ever describes the failed native window. Separately, the health endpoint re-ran the hardware encoder probe on every call when every encoder failed. Each probe can take up to twenty seconds per candidate, and the launcher polls health every 150 ms with a twenty-second deadline, so on a machine with broken GPU drivers the app could fail to open even though the server was up. Failed probes are cached for two minutes now.

A blocked live check is reported as unknown rather than offline. The core check already treated a persistent 403 as a block, but the batch gate swallowed every error and the accounts were marked offline, which is the outcome the 7.9.2 notes said had been fixed. The batch gate now propagates unknown outcomes so the caller falls back to full checks, and the account state keeps its previous live flag and offline streak when a check comes back unknown. Affirmative offline results still mark the account offline as before.

Some smaller repairs round it out. The room lookup overwrote the username with the room's user object, so the second request went out with a referer containing a Python dict repr. Audio-only renditions (`ao`, `only_audio=1`) are no longer offered as recording candidates, and a stream URL ending in `.flv` is labelled as FLV whatever field it arrived in, so a working FLV stops being filtered out of the core recorder by a filename. The live page scrape used to read the page body without checking the HTTP status, so a 403 page mentioning an old stream URL could mark a room live. Pausing a multiview tile no longer restarts every tile on the next update, because the pause path computed its layout signature differently from the render path it was compared against. Optimize now waits for its background job and reports failure honestly instead of claiming success at once, the Stats storage total updates when recordings are loaded during a session, and Reset to defaults applies the telemetry and Liquid Glass choices again. File serving restores the connection timeout after a range request instead of leaving keep-alive sockets open indefinitely, telemetry flushes split batches to stay under the Worker's 64 KiB body limit (a batch of twenty heartbeats from an install tracking many creators used to exceed it and jam the queue head), the preview helper no longer returns an already-closed response when a redirect has no Location, and the impersonation profiles offered in the UI are filtered by the installed curl_cffi version, since the newer Chrome majors raise an error on older releases that the dependency range still allowed. The README and SECURITY notes about in-app updating were also corrected to match 7.9.7: the app announces a new release and links to it, and downloading and installing remain manual steps.

### Validation

The full Python test suite passes (933 tests, 4 skipped), including 102 new tests covering rotation after a capture, timestamp normalization across reconnects and mixed audio/video tags, CLI loop termination and honest FLV preservation, cookie list edits and profile ordering, the fallback window flag, encoder probe caching, telemetry batch splitting, unknown-versus-offline handling, and the UI signature, storage and optimize fixes. Two research notes from the audit are in `docs/research-dependencies.md` and `docs/research-tiktok-ffmpeg.md`.

### Download

- `TikTokLiveRecorder-v7.9.10-win64.zip`
- `TikTokLiveRecorder-v7.9.10-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.9

Deleting a recording no longer depends on every other holder of the file letting go first. The delete that used to end with "Could not delete recording" now releases this app's own streams, retries past the read-only attribute and brief Windows locks, and hands any file still held by another program to a background cleanup that finishes the job when the lock clears.

Windows will not unlink a file that another program has open without delete sharing. That was most of the failures. In-flight playback, scrub and thumbnail streams are held by this app's own server, and a stream parked on a paused client could keep the file open indefinitely. The server now opens recordings with delete sharing allowed, which removes that block entirely, and it tracks its in-flight streams so a delete can shut them down directly instead of waiting for the browser to react.

Files held open outside this app are handled differently. An external player, an ffmpeg job, or anything else with a plain open handle can block the unlink for as long as it likes, so the delete is queued instead of attempted once and reported as an error. A marker file next to the recording hides it from the library and stops it being served, probed or worked on, and a background reaper retries the removal, sidecars and scrub previews included, until the lock clears. The same sweep runs at startup for deletes left queued by a previous session. The toast says the file was in use and that removal will finish automatically, rather than reporting a failure. Close the other program and the disk space is freed at that point; Windows does not allow removing the file sooner.

Two smaller cases came out of the same work. A recording with the read-only attribute set used to fail with access denied, because nothing cleared the attribute before unlinking. Atomic replace jobs (optimize, repair, scrub proxy builds) used to be able to resurrect a recording deleted while they ran, by writing the new copy back over the path afterwards. They now check for a queued delete before publishing, and retention cleanup goes through the same queued delete instead of skipping locked files silently.

### Validation

The full Python test suite passes (831 tests, 4 skipped), including new tests for deleting while a stream is blocked on a client that has stopped reading, deleting a file held open with a plain handle and finishing the removal after it is released, deleting a read-only recording, and the marker behaviour around in-place republishing jobs.

### Download

- `TikTokLiveRecorder-v7.9.9-win64.zip`
- `TikTokLiveRecorder-v7.9.9-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.8

The admin dashboard knows more about each install now. The Installations list shows the last public IP address and country the collector saw, along with CPU model and core count, RAM, and GPU. A Details button opens the rest of the latest heartbeat for that install: disk space, tracked and live accounts, library size, cookie profiles, settings, session counters, and the tracked creator list.

Desktop heartbeats carry the hardware fields that make that possible. Each one now includes CPU model and physical/logical cores, total and available RAM, GPU model and count, GPU memory where the system reports it, OS version, system uptime, and timezone offset. On Windows the physical core count and GPU memory are left out, because there is no cheap reliable way to read them with the standard library. The client never sends an IP address. The server stores the public IP from the connection itself, on the installation record only, and the existing opt-out erases it along with everything else. Your hostname, OS account name, and local network address are never collected. The telemetry text in Settings now describes all of this.

Recordings end sooner when a live has ended but the room check stops answering. Before this release the recorder could work through every remaining CDN candidate, waiting about 30 seconds on each, while the session row kept showing recording. It now saves the recording after two silent checks with no usable data when the live status is unknown, or three when the room still reports live. A stall right after a healthy segment does not count toward that limit, so a brief hiccup on a working stream still rotates to the next candidate as before.

Two indicators were getting stuck. Session rows now update their label as the job moves from starting into recording and conversion, instead of reading STARTING for the whole job. The engine bars in the sidebar drop to idle as soon as nothing is recording or live, instead of holding the last high sample for minutes.

The fleet card gained average RAM, CPU cores, GPU count, and GPU memory figures, plus CPU and GPU model breakdowns next to the existing encoder and theme panels.

### Validation

The full Python test suite passes (826 tests, 4 skipped), including the new tests for the hardware snapshot fields and the stall handling. The Worker test suite passes (37 tests) along with typechecking, and the dashboard builds clean. Migration 0004 was applied to the production database before the Worker deploy, and the live health endpoint and dashboard were checked after both deploys.

### Download

- `TikTokLiveRecorder-v7.9.8-win64.zip`
- `TikTokLiveRecorder-v7.9.8-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.7

7.9.5 put installing updates inside the app. That did not work out, so it is out again.

The update check is unchanged. When a newer release is published, a banner shows up with an Open release button that takes you to the GitHub release page, and a Later button that dismisses it. Downloading the zip, checking it against the release checksum, staging it on disk and restarting to copy it over are all gone. The install endpoints, the progress bar and the install tests went with them.

The brand mark at the top of the sidebar is a filled icon now.

### Validation

Run `scripts\build.bat`. The test suite, the packaged build, and the checksum and staging checks all run before a release is published.

### Download

- `TikTokLiveRecorder-v7.9.7-win64.zip`
- `TikTokLiveRecorder-v7.9.7-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.6

The Studio window has an optional translucent look. It is off by default, and the flat theme from 7.9.3 stays exactly as it was.

Turn it on in Settings, under Automation: "Liquid Glass UI (translucent, optional)". The checkbox saves with the rest of your settings, so the choice survives a restart. Unticking it puts the flat theme back immediately.

### What the glass look changes

Cards, the sidebar, the top bar, buttons, chips and dialogs pick up a soft blur and a thin light edge. An ambient colour field sits behind them, so the blur has something to refract. Cards and larger buttons carry a highlight that follows the pointer. Video stays opaque, including the hero preview and Multiview tiles, so streams remain easy to watch.

The dark and light themes each get their own glass colours. Reduced motion turns off the drifting background and the entrance animations.

The first pass also put the pointer highlight on the navigation rows. On those short, wide buttons its circular gradient showed up as horizontal bands, so the rows use a flat frosted fill now, with an accent glow on the active item.

### Also in this release

The sidebar navigation uses a new set of icons with a larger, heavier stroke.

### Validation

Run `scripts\build.bat`. The test suite, the packaged build, and the checksum and staging checks all run before a release is published.

### Download

- `TikTokLiveRecorder-v7.9.6-win64.zip`
- `TikTokLiveRecorder-v7.9.6-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.5

The app can install its own updates again. Automatic updates were removed in 7.7.6, and since then the update checker only linked to the release page. The banner now offers "Update now" next to "Open release".

### How an update runs

"Update now" downloads the release zip in the background with a progress bar. Before the zip itself, the app fetches the published `.zip.sha256` checksum asset, then streams the zip to disk while hashing it. The download has to match that checksum and the size published with the release. Archive entries are checked before anything is extracted: paths have to stay inside the package, symlinks and duplicate entries are refused, and the entry count and extracted size have limits. Only then is the package staged under `%LOCALAPPDATA%\TikTokLiveRecorder\updates`.

Your install folder stays untouched at this point. When the staged package is ready, the banner offers "Restart to finish". Clicking it closes the app, a small batch helper waits for the process to end, copies the staged files over the install folder, relaunches the app, and deletes itself. Its robocopy output goes to `updater.log` in the updates folder.

A release with no checksum asset is never installable in-app. The banner says so and leaves "Open release" as the way to get it. Active recordings block both the download and the restart. In a source checkout the button is hidden altogether, since a checkout cannot replace itself.

### Fixes from testing the updater

Before release, the updater was tested with malformed release data, hostile archives, interrupted downloads, and rapid repeated clicks. The restart helper needed the most work:

- The helper was launched as a detached process. Its wait loop polls `tasklist`, and `tasklist` hangs when the parent console is detached, so the copy and the relaunch would never have run. The helper now launches with `CREATE_NO_WINDOW` only, and a test runs the real batch file on Windows to prove it copies after the target process exits.
- Robocopy skipped files whose size and timestamp matched the installed ones. An update whose exe happened to land that way would have silently kept the old exe. The helper now passes `/IS` to force the copy over.
- Install folders containing `%` or non-ASCII letters broke the helper script. Literal paths are percent-escaped now, and the script switches the console to UTF-8 with `chcp 65001` before any path is used.
- Rapid clicks on "Update now" or "Check for updates" could start duplicate downloads and duplicate GitHub checks. Both actions claim their state under a lock before spawning their worker thread.
- A malformed release payload could break the checker. One example: a JSON size of `Infinity` raised an overflow in the check thread and left the status stuck on "checking". Sizes are sanitized now, and check failures end in the error state with a message.
- Failed downloads are retryable. The banner returns to the available state with the error shown, so "Update now" can be tried again, and the unverified `.part` file plus any half-extracted staging tree are removed.

### Validation

Run `scripts\build.bat`. The test suite, the packaged build, and the checksum and staging checks all run before a release is published. The updater tests cover 85 cases, including a live run of the batch helper on Windows.

### Download

- `TikTokLiveRecorder-v7.9.5-win64.zip`
- `TikTokLiveRecorder-v7.9.5-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.4

The sidebar engine bars have a new shape. They still track real activity; a steady recording used to flatten the row into eight identical sticks.

### The bars move between samples

The eight bars under "Engine ready" take their heights from recording throughput and live viewer counts on each status tick. Each bar now has its own silhouette, and a slow wave travels across the row, scaled by the activity level, so the row keeps moving between ticks. Idle still settles back to the low grey bars.

The bars are taller, with a lit tip and a darker base, and each one carries a soft glow in its own hue. A brightness pulse and a short shine pass through them on top of the existing spectrum cycle. In the light theme the glow drops to a faint halo so the bars stay readable on white. With reduced motion enabled, the animated parts stop and the bars just follow the data.

### Validation

Run `scripts\build.bat`. The test suite, the packaged build, and the checksum and staging checks all run before a release is published.

### Download

- `TikTokLiveRecorder-v7.9.4-win64.zip`
- `TikTokLiveRecorder-v7.9.4-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.3

This release gives the small bars in the sidebar a job to do, and cleans up the main window around them.

### The engine bars now follow real activity

The eight bars under "Engine ready" used to be fixed heights drawn in CSS. They now follow recording throughput and live viewer counts, updating on each status tick while a recording runs. Bar heights animate between samples. While a recording is running or a live is being watched, the bars cycle slowly through the spectrum. When nothing is happening they settle back to low grey bars.

One correction comes with this. The bars previously showed the same pattern whether the engine was busy or idle, so they reported nothing at all. They show the activity level now, and the level drops back down on its own when recording stops.

### Main window cleanup

The top bar is a solid color now. The blur is gone, and the bar meets the sidebar at the same shade, so the seam between them no longer shows. Cards lost their drop shadows and rely on their borders instead. Buttons, the quick-add box, icon buttons, toasts, and cookie rows all use one corner radius token. The logo mark is a flat fill now, and the empty-state and banner icons sit plainly in the text color with no tile behind them. Card headers and page padding follow a four pixel grid, and the counts in the sidebar use tabular numbers so they stop shifting width as they change.

Nothing moved. Navigation, controls, and page structure are where they were, and dialogs and toasts keep their shadows because they float above the page.

### Validation

Run `scripts\build.bat`. The test suite, the packaged build, and the checksum and staging checks all run before a release is published.

### Download

- `TikTokLiveRecorder-v7.9.3-win64.zip`
- `TikTokLiveRecorder-v7.9.3-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.2

Recording-reliability fixes: footage captured before an abrupt live-end now converts, recording deletes stop failing on transient file locks, and telemetry errors finally say what went wrong.

### 🎬 Abrupt live-end no longer loses the recording

- When a creator ends their live abruptly, reconnecting to the CDN returns **HTTP 404** (the signed stream URL dies with the live). That used to hit the fatal-error path: the partial capture was renamed to `.flv` and conversion was skipped — and since the library only lists MP4s, hours of footage vanished from view.
- 404/410 now means "live ended": the session finishes and everything captured is converted to MP4, exactly like a confirmed dead room. A 404 on an early CDN with nothing captured yet still rotates to the next candidate.
- HTTP 403 (expired signature), 429 and 5xx on reconnect now rotate to the next CDN instead of aborting; if every candidate fails, the footage captured so far is still converted.
- Other fatal errors keep the previous honest behavior (partial capture kept as `.flv`, reported as an error).

### 🗑️ Recording delete actually deletes

- Fixed "Could not delete recording" on Windows: in-flight thumbnail `<video>` loads hold range streams (and the file handle) open server-side, so `unlink()` failed with WinError 32. Thumbnails are now tracked and aborted before any delete, stalled thumbnail loads time out after 15s, and the server retries the unlink briefly while locks clear.
- Bulk delete no longer clears your selection and claims success when files weren't deleted: it reports how many failed, keeps them selected for retry, and only deselects what was actually removed.

### 📡 Errors you can debug (telemetry)

- Error events now carry a short **detail code** — exception class, HTTP/OS/curl error numbers, ffmpeg exit codes, fixed phrase codes (e.g. `winerror_32`, `http_403`, `curl_28`, `exit_1`) — never raw message text, so usernames/paths/URLs still can't leak. The classifier gained finer kinds (`stream_stalled`, `rate_limited`, `file_in_use`, `permission_denied`, `cookie_failed`, `http_error`, …), and gaps like "Stream ended with no data" no longer fall into `other`.
- The admin dashboard Errors panel shows the detail next to the kind, and the dashboard itself was restyled flatter and quieter (neutral zinc, hairline panels, sentence-case labels, color reserved for meaning).

### Validation

Run `scripts\build.bat`. The complete unit-test suite, packaged build, release staging, checksum, and local verification are part of the release process.

### Download

- `TikTokLiveRecorder-v7.9.2-win64.zip`
- `TikTokLiveRecorder-v7.9.2-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.1

A focused bugfix release: opening the Cookies page no longer crashes when you have a cookie profile saved.

### Bug fixes

- **Cookies page crash fixed.** The v7.8.0 security hardening ("The Lockdown") stopped sending cookie *names* in the public profile payload — even names like `sessionid` are treated as secrets — but the profile list still tried to count them, throwing `Cannot read properties of undefined (reading 'length')` as an error toast and leaving the list unrendered. The server now sends a cookie **count** (`key_count`) instead of names, and the UI guards every field it reads, so the page renders correctly with current, older, or partial profile payloads. Cookie names and values still never leave your machine outside the guarded reveal route used by Edit.
- Regression coverage locks the contract in both directions: the list payload carries the count without names or values, and the UI can never again read `.length` off the removed `keys` field.

### Validation

Run `scripts\build.bat`. The complete unit-test suite, packaged build, release staging, checksum, and local verification are part of the release process.

### Download

- `TikTokLiveRecorder-v7.9.1-win64.zip`
- `TikTokLiveRecorder-v7.9.1-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.9.0

**The biggest update since the Lockdown.** Two weeks of testing-branch work lands in one release: a private monitoring dashboard that finally lets the maintainer see real-world breakage the moment it happens, frame-accurate scrubbing that makes trimming feel surgical, recordings that shrug off network blips, and an output folder that organizes itself by creator. Plus everything from v7.8.1.

### 📡 New: private monitoring dashboard (anonymous telemetry)

- Opted-in installs now send anonymous health telemetry: launches, 5-minute heartbeats with aggregate snapshots (settings mix, encoder/theme/Python adoption, account and library totals, disk headroom, request metrics), recording outcomes with durations and CDN failover data, the tracked creator handles, and coarse error categories.
- The maintainer gets a live dashboard — installations, active users, version adoption, recording success rates, error breakdowns, and most-tracked creators — backed by a Cloudflare Worker + D1 database served from the new [`admin/`](https://github.com/fervids/Live-Recorder-Studio/tree/main/admin) directory.
- Privacy is structural, not a promise: the desktop client builds every event field-by-field from an allowlist and the server re-validates every key. Stream URLs, room IDs, recording filenames, cookies/credentials, account notes, and recording content are **never** collected; error text is reduced to categories like `ffmpeg_missing` before it leaves your PC. Opt out anytime in Settings or with `TLR_TELEMETRY=0` — test/CI runs are suppressed automatically so build machines never phone home.
- Telemetry runs on a background thread with an offline queue and short timeouts. If the collector is down, nothing happens — recording is never blocked.

### 🎞️ Frame-by-frame scrubbing, reborn

- A proxy-backed scrub preview makes frame-stepping (` , ` / `.` ), dragging, and zooming in the trim editor smooth even on huge recordings — with near-native frame quality instead of mushy 360p thumbnails.
- Queued seeking with held-key accumulation: repeats no longer collapse onto the element's lagging position, and a watchdog means a stuck seek can never wedge the player.
- The recording player itself got a stutter fix for large files.

### 🌧️ Streams that survive blips

- 250 ms network gaps no longer become visible holes or lost frames in recordings.
- Finished sessions no longer linger as phantom "STARTING" entries — every auto-record attempt starts from clean counters.
- Reconnect backoff is exponential and CDN URLs refresh on failure, so a hiccup retries smart instead of hammering the CDN; the GUI recorder releases each finished API session before constructing its replacement.

### 🗂️ An output folder that organizes itself

- Recordings now land in **per-creator folders** (`Videos\TikTokRecorder\<creator>\…`) in both the GUI and CLI recorders — no more one flat pile from every account.
- Account avatars are cached on disk, so the Accounts page renders instantly without re-downloading pictures on every check.

### 🌐 Preview & network polish

- HLS previews rewrite master *and* variant playlists through the local proxy (nested `.m3u8` streams now play), resolve relative segment URLs against the final redirected URL, and recursively rewrite variant playlists instead of leaking raw relative URLs to the browser.
- Preview media requests retry without the configured proxy when it fails at the transport layer — the same fallback account discovery already had.
- All outbound requests now behave like one coherent human browser session (identity, pacing, and headers stay consistent end-to-end), `realcrius.com` joined the allowed CDN hosts, and the portable package layout was tidied with a slimmer `_internal`.

### Includes everything from v7.8.1

Build reliability fixes for encoder health checks and Telegram session handling ride along, on top of the v7.8.0 Lockdown's security and recording-certainty hardening.

### Privacy recap

Your recordings, accounts, and cookies stay on your PC; the local server still binds to `127.0.0.1` only. Telemetry (on by default, one checkbox or `TLR_TELEMETRY=0` to turn off) sends only the allowlisted aggregates and tracked creator handles described above — read the full disclosure in the README's Privacy section and the exact field lists in `src/gui/webapp/telemetry.py` / `admin/worker/src/validate.ts`.

### Validation

Run `scripts\build.bat`. The complete unit-test suite, packaged build, release staging, checksum, and local verification are part of the release process.

### Download

- `TikTokLiveRecorder-v7.9.0-win64.zip`
- `TikTokLiveRecorder-v7.9.0-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.8.1

### Build reliability

- Health checks report an explicitly selected encoder even when FFmpeg is not runnable. `"auto"` encoder detection still requires a working FFmpeg installation, and detection failures retain the configured fallback.
- Telegram per-upload session copying checks for real on-disk source files.
- Telegram session cleanup uses retryable unlinking, ignores already-removed artifacts, and preserves the explicit failure when a partial session cannot be removed.
- Added regression coverage for explicitly configured encoders on machines without runnable FFmpeg.

### Validation

Run `scripts\build.bat`. The complete unit-test suite, packaged build, release staging, checksum, and local verification are part of the release process.

### Download

- `TikTokLiveRecorder-v7.8.1-win64.zip`
- `TikTokLiveRecorder-v7.8.1-win64.zip.sha256`
- `release-attestation.sigstore.json` (added by CI)

Requires Windows 10/11 with the WebView2 Runtime. FFmpeg is optional for preview but required for conversion when not bundled.

## 7.8.0

_This is not a patch. This is a turret-shield, vault-door, data-tightening, "
wait — did we really fix *that*?" engineering drop._

---

> **Notorious. Secure. Unstoppable.**
> A three-digit security overhaul, a recording-certainty campaign, and enough
> recording-edge chaos exorcisms to make versions past apologize to you.

### 🔥 **Your recordings are finally untouchable**

- **Bulletproof output paths.** Two recordings started in the same second can no longer collide. No more silent overwrites eating a once-in-a-lifetime live session. We now check every conceivable rename — `.mp4`, `.flv`, sidecars, symlinks, hidden lookalikes — *and reserve the path exclusively before we write a single byte.* Parallel jobs? Gone. Gone.
- **Partial recordings will NEVER pretend to be finished.** A `.mp4` in the Recordings list is now a sacred promise: previously, a crashed conversion could leave raw FLV bytes languishing under a deceptive `.mp4` name, looking *done* and playing *broken.* Those days are dead. Failed captures now end with an honest `.flv` suffix, or a quarantined `.partial` fallback — we choose as many fallback layers as it takes, and yes, we'll keep renaming until it works.
- **Timestamp jumps can no longer corrupt your H.264.** If a CDN reconnect changes the decoder configuration mid-recording (a real, gnarly scenario that previously stretched your finished MP4 into an unplayable mess), the converter now *re-encodes* at the end regardless of stopping path. Ctrl+C, duration kicker, fatal stream error — the config-change flag is now honored on every single one.
- **Same-second, multi-job madness:** **annihilated.**
- **Parallel-recording collisions:** **fully evicted.** Same-name broadcasts on the same tick now get distinct, unique names. Your collection looks how you booked it — booked.
- **One-connection-one-session discipline:** every automatic check loop now opens its own API client and closes it the moment the loop is done. Countless zombie HTTP sessions *stripped* from the stalker graveyard of memory leaks one traffic cop at a time.

### 🐞 🔥 **Your recordings HEAL themselves automatically**

- **Transient failures bounce back.** A mid-recording API hiccup, timeout, or temporary WAF tantrum used to hit F5 redesign — the whole capture flashing a permanent "offline" sign and exposing your still-very-much-alive broadcaster. **Fixed.** The player now distinguishes "verified gone offline" from "the check choked" and boldly retries the check instead of abandoning ship. Also: reconnects now *refresh their stream URLs live* — stale locked-out CDN links are replaced on the fly instead of being hammered forever.
- **HLS ≠ FLV ≠ "plop":** the converter now asks "wait, is this even FLV?" before trying to treat every incoming stream format as FLV. Chasing `.m3u8` playlists or `rtmp://` endpoints into the FLV cutter is now impossible and goutdly refused with a clear message. When no FLV exists, the user gets the real error instead of a cryptic conversion monstrosity down the road.
- **Your stream retries aren't infinite loops anymore.** Rather than waiting until output glassing over, "stop" is promptly honored on network stall when the feeder endpoint circles for revision — no more Ctrl+C lockup during backoff! If you Ctrl+C, the recording converts near instantly afterward instead of hanging on a sleep() call.

### 🔒 **Fortified Forts**

- **Server request bodies get the full airport screening.** Keep-alive smuggling is dead — a stale body from one request can no longer poison the next over the same connection (validated, case by case). HTTP/1.0 requests claiming an explicitly-provided Host header now get the same validation punch as HTTP/1.1 (previously an easy bypass — oops — now closed). Content-Length strictness: no more `Content-Length: 1_0` sneaky length dodging. Duplicate lengths get kicked. Incomplete bodies trigger a 408, not a silent 200-against-all-odds.
- **Streaming responses can never yield the classic corrupt-500-after-200.** Preview streams now mark *exactly* when a response is on the wire; any error after that point gets contained instead of writing a second, malformed HTTP response over confident bytes. Chunked terminator is guarded; no more double-header horrors.
- **Range requests behave like protocol law.** Huge `bytes=` offsets no longer crash the server with a stack trace — they're parsed, clamped, and tolerated like the RFC always wanted. Empty files get valid `416` responses instead of answer-as-docs behavior, and typos in `nilByte` requests get handled with good humor and the expected `416`. Honestly, we *touched the RFC*.
- **Numerical validation is an ironclad contract.** Integer settings no longer silently truncate to floors and silently eat `1.9` (now an honest 400), booleans no longer auto-hijack priority, and the untagger `NaN` monsters of Python JSON parsing are hereby bussed out.

### 🛡️ **System-tray tactician**

- **The tray icon shall not lie limp upon us.** Two different internal Windows icon structures used to race each other and the `NIM_DELETE` quit could silently fail — now one shared, single source of the Win32 tray integration means Quit always, always, always removes the icon. End of story. And hey, closing the window mid-quit finally cooperates — the tray doesn't accidentally resurrect a future orphaned Icon.
- **Stop hiding mid-quit:** a queued `_hide_later` finally checks whether the user hit Quit before sliding the window through the shadow realm. Respect for the queued 150ms, restored.
- **WebView2 failure now bows before us.** If the native window dies at launch, we no longer leave a window trap floating in the metadata social of the taskbar; the created tray is removed and the fallback Edge window gracefully respects Quit. The fallback window also now honors Quit instead of luring you into a half-life session.

### 🧨 **Telegram, leaner, meaner, Sovereign**

- Uploaded session files are now *managed* fare: Telegram clients get a clean underscore-wrangling session file per attempt (previously named weirdly), cleanup is exhaustive on every path — success, fail, or construction hiccup — and onboard creds live under the user app-data (`%LOCALAPPDATA%`) with the working, removable settings file always discovered first, or from the observed session file, wherever you're standing.
- Remove `I am by default FTP` box of missing-yet-temporarily-unavailable? We now *politely* turn Telethon into friendly "not configured" supervision. Empty `api_id`/`api_hash` gracefully becomes a human-readable "nothing is set, go check `telegram.json`" upgrade message instead of a cryptic launcher crash.

### 🎬 **The Studio floor is wider**

- **Multiview: cap is law.** Hidden reduce-cap at runtime? Immediately downsized. Rendering appended while disabled? Trimmed the same tick, no jitter.
- **Multiview: previews stay quiet until asked.** Auto-playing every tile at once is now opt-in behavior — paused, click-to-play what's mastered, and cap discipline enforced, so heavy live feeds no longer pile GPU decoders into a crash course until your machine gives you the white screen Of Death mercy option.
- **Settings Race:** two overlapping hand-press timeouts now run one, then admit and abort the stale request and allow you to retry at will — no more overlapping pending states switching your puzzlelined clumps mid-write (!).
- **Thumbnail machinery:** thumbnail suppliers are now destroyed before scheduling a new one, so extra jpeg-generator bloat dies faster. Failure to generate a thumbnail leaves the recordings list intact (no more orphan coordinator mask on the UI); Netflix-level data fatigue on the canvas fixed.
- **HLS GET timing:** HLS playlist fetch errors now trigger a retry promptly and correct the asset protocol, preventing output blinks and canvas-bombing errors.

### These are fixes worth downloading. Upgrade, finally.

**Updating**

- Download `TikTokLiveRecorder-v7.8.0-win64.zip` from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest), extract it over your existing folder and run `TikTokLiveRecorder.exe`.
- Your recordings and settings live in `%LOCALAPPDATA%\TikTokLiveRecorder` and are untouched by an install over the old folder.
- If the window does not open at all, Windows may have blocked a downloaded DLL. Once you have verified the zip, run `Get-ChildItem -Recurse -File | Unblock-File` in the extracted folder.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.8.0-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation (`release-attestation.sigstore.json`) is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed. TIKTOK and STREAMING live cookies remain their rightful property of their owners, always under your ownership — better protected than ever in this build.

## 7.7.12

> **This is a testing build, not a final release.** It is based on v7.7.11, lives on the `testing` branch, and is not tagged or published to Releases. Builds from this branch keep the TEST BUILD title and banner.

Preview and test-build fixes found while exercising the v7.7.11 line on `testing`.

### Fixed

- **HLS variant playlists.** Master playlists that point at nested `.m3u8` variant playlists are now fetched and rewritten through the local proxy instead of returning raw relative URLs to the browser. This unblocks previews that previously found a live stream but showed "No playable stream".
- **Redirect-relative segments.** Relative segment references now resolve against the final playlist URL after redirects, so segments are requested from the CDN that actually served the playlist.
- **Proxy fallback for preview.** If a configured proxy fails at the transport layer, preview retries the request directly (once) instead of failing the stream. This matches the existing account-discovery fallback.
- **CDN host coverage.** Added `realcrius.com` to the allowed TikTok CDN hosts.
- **Hero player hardening.** Malformed preview responses, unsupported modes, and invalid quality entries no longer leave a half-started player or an unhandled error behind. A failed start now tears down the partial player before showing "No playable stream".
- **Test-build labeling.** Non-test builds restore the normal window title, and the sidebar TEST BUILD badge is hidden when inactive.

### Testing status

- Branch: `testing`
- Base: v7.7.11 (`634c70c`)
- Not tagged and not published to GitHub Releases.
- CI publishes testing-branch output as a downloadable artifact only.
- Full test suite: 658 tests passed, 1 skipped (symlink test requires elevated privileges on Windows).

## 7.7.11

Bug-fix release: account/cookie server fixes, recording lifecycle fixes, and a hard guarantee that official builds can never carry the TEST BUILD tag.

### Fixed

- **Cookie import profile wiring.** Finish now reports and assigns the profile the importer actually filled — 0-based, like the rest of the app. Before, a finish on an empty list reported index 2 and assigned a nonexistent profile, so an import could report success while every account kept its old cookies.
- **String booleans in account editing.** `auto_record: "false"` no longer enables auto-record. The account patch route parses strings the same way Settings does (`"1"/"true"/"yes"/"on"` on, everything else off).
- **Window lifecycle state.** A fresh window no longer inherits the "quitting" flag left behind by a previous tray Quit. Close-to-tray works after any tray Quit instead of closing the window killing the app on the next launch.
- **Retention cleanup.** An unrelated `.json` sidecar next to a video (e.g. an old `old.json` with an ancient `recorded_at`) can no longer drive cleanup into deleting a fresh recording. Only a sidecar that provably belongs to the video supplies its age.
- **Auto-record resilience.** A transient API refusal (e.g. a rate limit) during capture checks backs off and keeps monitoring instead of killing the whole auto-record job.
- **Stop semantics.** An explicit stop (Ctrl+C, duration limit, a fatal stream error) ends the recording job instead of silently falling through to the next CDN and carrying on recording.
- **TikTok response guards.** Missing/private account lookups and null follower-list bodies no longer raise AttributeError out of room resolution, and followers pagination treats non-object entries as empty.
- **Telegram upload.** Oversized files now report failure (`False`) instead of `None`, so callers can tell "too large" from an unknown state.
- **Account reorder validation.** Malformed payloads (e.g. a bare string) get a 400 instead of silently scrambling your account order.
- **Account patch contract.** Patching a nonexistent or empty account name 404s instead of returning 200 with a null account.
- **Test-build marking.** Official main/tag builds can no longer carry the TEST BUILD tag, boot notice, or window-title suffix. Fixing a build now requires an explicit `TLR_TEST_BUILD=1` or the `testing` branch; any other value — including leftovers from an earlier test run in the same shell — clears the flag (previously it *forced* a test build). Test builds stage under a distinct `TikTokLiveRecorder-TESTING-vX.Y.Z-win64` name, and the build aborts if the marker disagrees with the build kind.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.11-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation (`release-attestation.sigstore.json`) is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.10

Closing the app now minimizes to the system tray, plus multiview stability and recording-state fixes.

### Added

- **Close to system tray (default).** Pressing X no longer quits the app. The window hides to the tray, a balloon confirms the app is still running, and the tray icon is the only way to reopen or fully exit. The previous tray implementation could fail to install (a 64-bit ctypes handle bug that kept the tray message window from being created), so X would hide the window with no way to get it back — that is fixed.
- **Bounded multiview autoplay.** Six autoplayed live tiles could crash the WebView2 window on some machines. Multiview now autoplays at most `grid_max_tiles` feeds (default 4, clamped 1–9, adjustable in Settings); extra live feeds render as click-to-play placeholders so the view count stays unlimited while concurrent decoders stay bounded.
- **Account avatar cache.** Avatars are cached on disk, so the Accounts panel renders immediately instead of waiting for each image.
- **Recording start confirmation.** Recording status is pushed when capture actually starts, not when the job is queued.

### Fixed

- **Window close handling for background mode.** The close-to-tray behavior previously depended on hiding the window from inside the close handler; close is now canceled and the window hides after, reliably, with the tray restoring it.
- **Multiview tile pause/retain stability.** Pausing only affects the tile you clicked, and playing/paused tiles no longer disappear on SSE-driven rebuilds after a play-after-pause.
- **Settings events.** Settings values no longer think an event object is a valid change.
- **Startup/dev builds.** Builds from `testing` say so inside the app rather than masquerading as a release.
- **Build hardening.** Build output stays tidy, a `cmd` parsing bug in `scripts/build.bat` is fixed, and the CI FFmpeg mirror download tolerates transient 503s.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.10-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation (`release-attestation.sigstore.json`) is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.9

Browser-identity coherence across recording, preview and account flows, plus state-storage resilience.

### Changed

- **Recording downloads no longer identify as a script.** Every FLV/HLS byte pulled by the recorder previously went out with `User-Agent: python-requests/x.y.z` — the only session in the app without browser headers, and the one that moves the most data. It now sends the same browser identity, fetch metadata and referrer the preview path already used.
- **Media requests now carry Chrome's fetch metadata.** CDN pulls send `Sec-Fetch-Dest: video`, `Sec-Fetch-Mode: no-cors`, a host-aware `Sec-Fetch-Site`, and an origin-only `Referer` — matching what a browser sends for video subresources. Third-party signer calls still get none, on purpose.
- **Browser profiles match the installed impersonation engine.** Requested Chrome majors that the installed `curl_cffi` cannot impersonate natively (anything outside 136, 142, 145, 146, 150, 151, 152) are coerced to the nearest supported build instead of triggering a network fingerprint download at session build — which failed closed on offline installs. A pinned target whose version disagrees with the profile is ignored rather than allowing UA/TLS drift. Settings now offer exactly the natively-impersonated majors.
- **The TLS handshake and the request body tell the same platform story.** The native browser profiles are per-major OS builds (136–150 are macOS, 151–152 are Windows). User-Agent, client hints and identity query fields (`browser_platform`, `os`, timezone) now all follow the target's real OS instead of contradicting it.

### Fixed

- **Followers flow rebuilt on live data.** The static query template (frozen May 2025 `WebIdLastTime`, a hardcoded `odinId` shared by every user, `it-IT`-derived region/locale/timezone, empty `X-Bogus`/`X-Gnarly`) is gone. The query is now built per request: the timestamp is minted at request time, `odinId` is generated per instance, `verifyFp` comes from your own cookies when present, and the msToken is refreshed after every page instead of reusing the first page's token for the whole crawl. A missing seed token now logs a warning instead of failing later for no visible reason.
- **Persistent 403s are reported as blocks, not as "not live".** A WAF refusal used to surface as "this user isn't streaming" for the rest of a run. After its single bounded retry a 403 now raises an explicit rate-limit error like 429/503 already did, and stream resolution re-raises it instead of silently reporting offline. Cookie-less redirect gates and page fallbacks still receive the raw response, unchanged.
- **Auto-record skips a duplicated resolution call.** A recording that starts seconds after a live check now reuses the already-fetched stream URLs while fresh (≤ 30 s), and falls back to resolving normally when they're stale — including one re-resolve and retry if a just-expired URL is hit, instead of a false "not live" failure.
- **Batch gate no longer leaks its HTTP client between sweeps.** The gate's connections, proxy probe and pacing slot are now released after every sweep (success or failure).
- **Preview stops promptly on exit.** Preview pipes now receive a shutdown signal before the local server closes, and the flag resets on the next launch so a restarted app serves previews again.
- **Live-info fetches release their API client.** Per-call clients are now deterministically closed or returned to the pool after each lookup, and username resolution prefers the creator's `display_id` consistently.
- **State survives a bad write or a lost database.** Clean shutdown now also snapshots state to a `.bak` sidecar (SQLite online backup, written atomically); on startup, if the live database loads empty or got quarantined, the app restores from that snapshot, counts the recovered accounts, and says so in the log instead of presenting a mysteriously empty Studio. Saves retry on `SQLITE_BUSY`, the journal moves to WAL with normal sync, checkpoints happen on close, and the bootstrap payload now reports storage health (`load_error`, `recovered_from_backup`, `accounts_on_disk`) without exposing any secrets.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.9-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation (`release-attestation.sigstore.json`) is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.8

Guided cookie setup, startup reliability fixes, and hardened auto-record monitoring.

### Added

- **One-click cookie helper.** Open a private TikTok browser window from the **Cookies** tab, log in, and the app captures your session cookies and assigns them across your tracked accounts automatically.
- **First-run cookie warning & tutorial.** Explains why cookies are required for reliable live checks and walks through manual cookie setup for users who prefer it.
- **Last checked column.** The **Accounts** page now displays when each creator was last checked, refreshing every 10 seconds.

### Fixed

- **Hardened auto-record monitoring.** Accounts with auto-record enabled now bypass the cookie-less batch gate, poll on a dedicated 60-second detection window independent of the manual poll interval, avoid duplicate recording starts via an in-flight guard and post-job cooldown, and reconcile any unrecorded live accounts every scheduler tick (≤ 10 s).
- **Startup screen & Edge fallback stability.** Moved the boot page and browser profiles out of `%TEMP%` into `%LOCALAPPDATA%\TikTokLiveRecorder\runtime`, removed the `file://` query string hang, and added a `/api/ui/heartbeat` keepalive so handed-off Edge `--app=` windows don't terminate the local server mid-navigation.
- **Cookie prompts stay dismissed.** Gate acknowledgement now persists in app settings, and the prompt stays hidden once a cookie profile is configured and assigned.
- **Settings save button no longer hangs.** Notification permission is requested after saving without blocking the Save action, with a 15-second request guard.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.8-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation (`release-attestation.sigstore.json`) is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.7

A startup fix for the "127.0.0.1 refused to connect" page.

### Fixed

- **The connection-refused page is gone for good.** v7.7.5 waited for the local API from Python, but the window could still navigate before the API was reachable from the browser process, leaving Chromium's own error page on screen with no way to retry. The app now opens a local startup screen first and only navigates to Studio once the API answers from inside the window itself.
- The fix covers both the native WebView2 window and the Edge/Chrome app-window fallback.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.7-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation (`release-attestation.sigstore.json`) is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.6

A simpler, calmer approach to updates.

### Changed

- The updater is now a **notification only**. If a newer version is published, the app shows: **New update: vX.Y.Z** with an **Open release** button that takes you to the newest GitHub release page.
- Removed the in-app downloader, checksum handling, staging, auto-install and restart helper. The app never downloads or replaces its own files in the background.

### Why

Automatic installation turned out to be fragile — CDN host changes, verification edge cases and process-restart issues caused more problems than they solved. Downloading from the official release page is simpler and lets you verify the file before running it.

## 7.7.5

A better first-launch experience.

### Fixed

- **No more "127.0.0.1 refused to connect" page.** The app now waits until its local server is actually responding before opening the window.
- **New loading screen.** A branded "Starting Studio…" screen appears during startup, then hands off to the app as soon as it is ready.

### Verify your download

A matching `.zip.sha256` file is attached:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.5-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.4

A critical fix for automatic updates.

### Fixed

- **Updates install again.** GitHub changed the CDN host used for release downloads. The updater only trusted the old host, so it rejected the checksum file and reported "Download failed verification. Nothing was installed." Both the current and legacy GitHub asset hosts are now accepted. The SHA-256 verification itself is unchanged: downloads are still checked before anything is installed.

### Verify your download

A matching `.zip.sha256` file is attached. On Windows PowerShell:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.4-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.

## 7.7.3

A small polish release focused on things users actually noticed in the app.

### Fixed

- **No more console flash.** The windowed app no longer opens a brief black terminal window whenever FFmpeg or FFprobe runs. All helper processes now start silently.
- **Recordings buttons no longer overlap.** Long filenames truncate cleanly and the Repair / Optimize / Edit / Open / Reveal / Delete buttons stay in their own column, including on narrower windows.
- **Settings gap removed.** The "Human-like requests" card now spans the full width, so there is no large empty area between the settings cards.

### Also included in recent builds

- One-click automatic updates from GitHub Releases: check on startup, then download, install and restart in a single click.
- Update downloads verified with a published SHA-256 checksum and signed Sigstore build provenance.
- A browser-window fallback when the native WebView2 window cannot open.

### Verify your download

A matching `.zip.sha256` file is attached to this release. On Windows PowerShell:

```powershell
certutil -hashfile TikTokLiveRecorder-v7.7.3-win64.zip SHA256
```

Compare the result with the hash in the `.sha256` file. A signed provenance attestation is also attached.

Requires Windows 10/11 with the WebView2 Runtime. MIT licensed.
