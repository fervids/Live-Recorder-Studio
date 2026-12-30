# Recording

## Starting a recording

From Studio: preview a live, then hit **Record**. The Activity page shows what's going on. Hit **Stop** when done. The file is converted to MP4, gets a thumbnail, and appears under Recordings.

## Auto-record

- **Auto-record** master switch in Settings records live accounts whose per-account toggle is also on.
- Auto-record accounts are checked roughly every 60 s (regular accounts follow the poll interval, default 90 s).
- The rate-limit saver backs off offline regular accounts, with a full check at least every 30 minutes or so; auto-record accounts still run full checks.

## Concurrency and folders

- Record several streams at once, up to **Max concurrent** (default 9).
- Output goes into per-creator folders under the output folder (default `Videos\TikTokRecorder`).
- Exclusive output-path reservations prevent same-second overwrites.

## File names

New recordings are named `creator - 2026-12-30 14-05-09.mp4`. Change the pattern in **Settings → Recording → File name** using `{creator}`, `{title}` (the live title), `{date}` and `{time}`. Characters Windows does not allow are removed, long titles are shortened, and a number is added if a name is already taken. Existing recordings keep their names.

## Resilience

- Handles reconnects, timestamp jumps, and ~250 ms network blips while recording.
- Dead time from a disconnect is cut, so the video can be shorter than the real stream.
- When a creator ends their live abruptly, the CDN drops the stream URL (HTTP 404 on reconnect) — those recordings finish and convert to MP4 instead of being stranded as unlisted `.flv` files.
- Long lives survive signed CDN URL expiry and URL/room rotations: 401/403/404/410/429/5xx invalidate stale sessions, re-check whether the creator is still live, resolve fresh URLs (following a moved room ID), and resume into the same timestamp-continued file. HLS captures retry the same way by folding each ffmpeg attempt into one continuous FLV before conversion.
- Reconnects use jittered, rate-limit-aware backoff that honors `Retry-After`. Failure budgets stop truly dead streams: 24 consecutive failed attempts without 20 seconds of healthy media, or 180 failed attempts in a rolling hour.
- A process-wide throttle guard shares 429/403/503 and captcha/challenge-page cooldowns across live checks, recorder refreshes and preview URL refreshes, so one lane backing off slows the others instead of stampeding.
- HTTP 403/429/5xx rotate CDNs and still convert whatever was captured if every candidate fails.
- Recording status is pushed when capture actually starts.

## Conversion and FFmpeg

- Recording writes the stream to disk and normalizes timestamps before FFmpeg converts to MP4.
- If no encoder is available, only conversion breaks; preview keeps working.
- Failed conversions keep raw footage as a plain `.flv` instead of an `_flv.mp4`.
- If the app closes or crashes before a recording is converted, it finishes the conversion the next time it starts. Optimize and Repair refuse these unfinished files.
- FFmpeg lookup order: `ffmpeg_path` in settings (a name on PATH such as `ffmpeg` / `ffmpeg.exe`, or a binary inside the app folder), then `ffmpeg` on `PATH`, then a bundled or standard install (including `imageio-ffmpeg` if present). An explicit setting always wins.

## Files in the output folder

- Creator folders show only your videos. Thumbnails, timeline strips, recording details and smooth-seek copies go in a hidden `.recorder-data` folder beside them. Files left next to videos by older versions are moved there when the app starts.
- Smooth-seek copies can be nearly as big as the recording, so only the newest three are kept. The others are rebuilt when you open the video again.
- A recording that fails before receiving any video leaves nothing behind, and a creator folder is removed once it is empty.

## Disk safety

- **Min free disk** (default 5 GB) stops recording before the disk fills.

## Retention

- **Retention** permanently deletes finished recordings older than N days. It is off by default (0 = never delete); setting it to 90 days removes recordings older than 90 days when cleanup runs. Retention cleanup ignores unrelated `.json` sidecars instead of deleting a fresh video because of an ancient timestamp next to it.