# Live stress test pack

Captured **2026-12-28 20:08 +08 (12:08 UTC)** from public TikTok live directories:

- `streamerhub.live/en/rankings/tiktok` (46 live, updated 12:00 UTC)
- `tikpeek.com/tools/tiktok-live-counter` (live list, refreshes every few seconds)
- `whotofollow.live/live` (11 TikTok live, source checked 12:05 UTC)
- `toktokdata.live/live-now` (refreshes every minute)

Live status changes by the minute. Accounts will drop off, especially lower-viewer
ones; re-check before recording. No logins or cookies were used to build this list.

## What to test (and the hard limits)

The app caps these in Settings -> Automation / Multiview:

| Limit | Ceiling | Settings field |
|---|---|---|
| Simultaneous recordings | **16** | Automation -> Max concurrent recordings |
| Autoplaying Multiview tiles | **9** | Automation -> Autoplay tiles in Multiview |
| Concurrent live checks | **8** | Automation -> Concurrent live checks |

So "all at once" has two different answers: at most **9 previews** decode together in
Multiview (the rest stay paused until clicked), and at most **16 recordings** capture
together. Test them in separate waves so you know which one falls over.

## 1. Get the accounts in

Back up state first: **Settings -> Tools -> Backup state** (or note where you can restore
from). Then bulk-add the list against the running app:

```powershell
# Add the first 30 (Tier A, highest viewers at capture)
powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -Limit 30

# Add every candidate
powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -Limit 0

# Preview without touching the app
powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -DryRun -Limit 10

# Remove them again after the test
powershell -ExecutionPolicy Bypass -File scripts\stress-test-live.ps1 -Remove -Limit 0
```

The script posts one account every 0.9s because each add immediately triggers a live
check. Keep the default delay or increase it (`-DelayMs 1500`) if you see rate limiting.
`docs/stress-test-live-accounts.txt` has the handles, Tier A first.

## 2. Test lanes

### Wave 1 - live detection
1. Keep **Check interval 90s**, **Concurrent live checks 3-4**, **Rate-limit saver on**.
2. Run **Check all** (Alt+1 -> Check all, or Accounts -> Check all). Wait one full cycle.
3. Count how many show LIVE vs offline/error. Expect drop-off as streams end or TikTok
   challenges checks. If cookies are missing, live detection is unreliable - set them up
   under Cookies first (Alt+3).
4. Remove dead accounts or leave them offline; live accounts stay in the Live now strip.

### Wave 2 - Multiview preview (cap 9)
1. Go to Studio -> **Multiview**.
2. Start with **Autoplay tiles in Multiview = 4**. Confirm 4 feeds play; click a paused
   tile and confirm it evicts the weakest feed without stalling the others.
3. Raise to **6**, then **9**, reload or toggle Multiview to rebuild. Watch Task Manager:
   GPU 3D/Video Decode, CPU, memory, and network throughput.
4. While 9 play, test Pause, Record/Stop, Expand, and Collapse on tiles. Check for
   `reconnecting`/`no signal` tiles and browser/WebView2 memory growth.
5. Note the count where playback drops frames, tiles reconnect, or memory climbs.

### Wave 3 - concurrent recording (cap 16)
1. Use only accounts currently LIVE and with the highest viewer counts (Tier A top 10).
2. Start **3 recordings**, let them run 60-90 seconds. Check Settings -> Tools ->
   System health and Task Manager: CPU (ffmpeg processes), disk write speed, free space.
3. Stop those 3 and verify the MP4s appear under Recordings and play/trim normally.
4. Repeat at **6**, then **9** (default max), then **12**, then **16**. At each step:
   - watch for dropped feeds or stalled conversions,
   - watch CPU (each recording spawns ffmpeg), RAM, and upload/download bandwidth,
   - stop everything before starting the next wave, and confirm no half-written `.mp4`
     remains after conversion.
5. If recordings fail or stall above N, note N; that is the practical ceiling for
   this machine/network, independent of the app's 16 cap.

### Optional: recovery
While 3 recordings run, briefly toggle the network adapter off/on or disconnect Wi-Fi
for ~10 seconds. Streams should reconnect or resume where supported; check Activity and
the session rail afterward.

## Tier A - highest-viewer accounts at capture (30)

Use these first; viewer counts are approximate from the live directories at capture.

| Handle | Viewers at capture | Source |
|---|---|---|
| @papalarisofficial | 3.0K | StreamerHub |
| @takapedia_mlbb | 2.1K | StreamerHub |
| @ben1xz | 2.0K | StreamerHub |
| @dinarcandy25 | 883 | WhoToFollow |
| @he_eyjin | 697 | StreamerHub |
| @pojoksatu.id | 446 | StreamerHub |
| @news.mtn | 418 | StreamerHub |
| @kimuny_japantravel | 360 | StreamerHub |
| @neckokunsan | 352 | StreamerHub |
| @rizart_cr | 328 | StreamerHub |
| @wahanfx | 326 | StreamerHub |
| @bukibitz | 298 | StreamerHub |
| @skygame013 | 240 | StreamerHub |
| @toletole9099 | 224 | StreamerHub |
| @me_kansuda | 208 | WhoToFollow |
| @oliwia.wiankowska | 183 | StreamerHub |
| @shirosaki_jin | 179 | WhoToFollow |
| @aringaring7 | 144 | StreamerHub |
| @papasayote | 138 | StreamerHub |
| @ace_wooyoung | 123 | StreamerHub |
| @bangjeff_mlbb | 120 | StreamerHub |
| @trevorbell_ | 110 | WhoToFollow |
| @mingyeong003 | 93 | StreamerHub |
| @besdiaries | 83 | StreamerHub |
| @nostalgiaboom | 74 | StreamerHub |
| @gasungbi | 60 | StreamerHub |
| @ilaytolbs | 53 | StreamerHub |
| @kamala_saud | 51 | StreamerHub |
| @marja48621 | 47 | StreamerHub |
| @dldudrbxvgy | 44 | StreamerHub |

The remaining ~90 live candidates are in `docs/stress-test-live-accounts.txt` for
overflow and multi-wave testing.

## Safety notes

- These are public creators; the app only watches/records publicly reachable streams.
- Adding accounts triggers real live checks against TikTok; do not loop Check all back
  to back (the app enforces a 65s cooldown on manual checks).
- Recording 16 streams at once is heavy on bandwidth, CPU and GPU. Test in waves and stop
  recordings between steps.
