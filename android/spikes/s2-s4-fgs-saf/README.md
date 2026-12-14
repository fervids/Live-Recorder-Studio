# Spike S2 + S4 — FGS recorder + scoped storage (throwaway)

Minimal Android app answering the two make-or-break platform spikes in
[`docs/research-android-version.md`](../../../docs/research-android-version.md)
§6:

- **S2** — foreground-service recorder surviving screen-off/Doze for hours,
  trying FGS types in the plan's order (`specialUse`, then `dataSync` /
  `mediaProcessing` with `onTimeout()` handling), plus a WorkManager-poll →
  background-start probe to locate where Android 12+ restrictions bite (§4.1).
- **S4** — both scoped-storage write paths (§4.2): no-permission MediaStore
  (`Movies/TikTokLiveRecorder/<creator>/`) and SAF `OPEN_DOCUMENT_TREE` with
  persisted URI permission + per-creator subfolder + ContentResolver streams,
  Uri→metadata surviving process death/reboot, delete via both paths.

This is a **spike**, not the app. Plain Views (no Compose), synthetic byte
stream by default, no TikTok code, no FLV demux/MP4 muxing (that is S1/S3),
no polished UI. Correctness of the service/storage *paths* is the point.

## Status (honest)

| Item | State |
|---|---|
| Source scaffolding | **Code-complete** in this directory (see file map) |
| Compile (`gradlew assembleDebug`) | **BLOCKED-toolchain at time of writing** — no JDK/Android SDK was present on this machine when the spike was built; the parent session was installing OpenJDK 17 + cmdline-tools into `%LOCALAPPDATA%\Android\Sdk` in parallel. Exact commands below. If a compile is later attempted, its result is recorded in §Compile attempt at the bottom of this file — a successful compile is **not** a spike pass. |
| Runtime (S2 soak, S4 reboot, WorkManager probe on real devices) | **BLOCKED-no-device** — no physical Pixel/Samsung/Xiaomi (or `adb` device) was available in the build environment. Every runtime criterion in the §6 criteria table below is therefore **BLOCKED-no-device**, not passed. Emulator smoke would not count either (§8: emulators do not reproduce OEM battery killers/thermal/FGS-Doze behaviour faithfully). |

Nothing outside `android/spikes/s2-s4-fgs-saf/` was created or modified by
this spike, and nothing was committed.

## File map

```
settings.gradle.kts / build.gradle.kts / gradle.properties   Gradle 8.9, AGP 8.5.2, Kotlin 2.0.20
gradle/wrapper/ + gradlew / gradlew.bat                      authentic Gradle 8.9 wrapper (jar fetched from gradle/gradle v8.9.0)
app/build.gradle.kts                                         SDK/ABI/FGS-type config (below)
app/src/main/AndroidManifest.xml                             permissions, FGS types, specialUse justification, deliberate omissions
app/src/main/java/com/tiktokliverecorder/spike/s2s4/
  MainActivity.kt        plain-Views UI: POST_NOTIFICATIONS flow, SAF picker+persist, start/stop, worker enqueue, records+delete, log tail
  RecorderService.kt     FGS recorder: promote-first, writer thread, progress notify, timeout/backstop, idempotent finalize
  PollWorker.kt          WorkManager one-time/periodic probe attempting background FGS start, outcome -> log + OutputData
  FgsTypes.kt            SpikeFgsType enum, per-SDK type-mask fallback rules, promoteToForeground()
  ByteSources.kt         SyntheticByteSource (gap-measurable chunks) + UrlByteSource (plain HTTP copy)
  SpikeLog.kt            filesDir/spike-log.txt append log (the evidence surface)
  SpikePrefs.kt          SharedPreferences: SAF tree URI + recording metadata JSON (commit(), not apply())
  storage/RecordingStorage.kt   MediaStoreStorage + SafStorage + name sanitizing
app/src/main/res/layout/activity_main.xml    ugly spike layout
local.properties.example                     copy to local.properties, or set ANDROID_HOME
```

## Architecture

```
MainActivity (foreground UI)
  │  startForegroundService() ──► RecorderService ──promote first──► writer thread
  │  startService(ACTION_STOP) ─► RecorderService                          │
  │  WorkManager.enqueue ──────► PollWorker ──startForegroundService()──► RecorderService (ACTION_POLL_START)
  │stop action (notification) ─► RecorderService (ACTION_STOP)             ▼
  │                                                    MediaStoreStorage.open / SafStorage.open
  │                                                    ByteSource.copyTo(BufferedOutputStream(resolver stream))
  │                                                    progress ─► notify() + SpikePrefs every ~5s
  │                                                    finalize ─► publish (MediaStore) + prefs + stopSelf
  ▼
SpikePrefs (tree URI, record URIs+metadata) · SpikeLog (filesDir/spike-log.txt)
```

Key invariants encoded in code (see in-code comments for citations):

- **Foreground first.** `startForeground()` runs before any storage IPC;
  `startForegroundService()` allows ~5 s before the system kills the app.
  Storage open happens on the writer thread (DocumentFile/ContentResolver
  do provider IPC — never main thread).
- **One type per run.** Manifest declares `specialUse|dataSync|mediaProcessing`
  on the single service; exactly one mask is passed per run, chosen by
  `BuildConfig.FGS_TYPE` (build-time `-PfgsType=`). Pre-34/35 fallbacks are
  logged, never silent (a soak on an API 31 device must not pretend
  `specialUse` was in effect).
- **`onTimeout()` handled for every type.** Request stop → interrupt +
  abort/disconnect → 3 s force-close backstop under the same monitor the
  sources write under → finalize → `stopSelf(startId)` (§4.1: seconds to
  stop, or the system throws for the capped types).
- **Partial ≠ finished.** MediaStore `IS_PENDING=1` during recording,
  cleared only on clean finalize. A killed process leaves a pending
  (hidden-from-other-apps) file + `RECORDING` metadata — mirroring the
  Windows rule that a partial must not masquerade as a finished MP4 (§8).
  The metadata `status` (`COMPLETED_TARGET` / `USER_STOPPED` /
  `TIMEOUT_STOPPED` / `ERROR` / …) is the truth carrier, especially for
  SAF where files are visible immediately.
- **`START_NOT_STICKY`, no boot receiver, no `WAKE_LOCK`** — see the FGS
  table and manifest header. Nothing auto-resumes after death/reboot;
  S4 reboot-survival is about *grants + metadata*, not resuming writes.
- **Synthetic chunks are self-describing.** Each 64 KiB chunk starts with
  `S2S4` + BE sequence + BE elapsed-nanos + BE wall-millis (see
  `ByteSources.kt`). Gaps after a soak are *parseable*, not vibes.
- **URLs are never logged or persisted** (signed CDN URLs are credentials).
  The WorkManager probe always runs synthetic from persisted mode/creator.

## FGS-type decision table (§4.1, with citations)

| Candidate (trial order §6 S2) | Manifest + permission | Timeout behaviour (§4.1) | Fit for an open-ended recorder? | In this spike |
|---|---|---|---|---|
| `specialUse` — **first** | `foregroundServiceType="specialUse"` + `FOREGROUND_SERVICE_SPECIAL_USE` + `PROPERTY_SPECIAL_USE_FGS_SUBTYPE` justification property (CONFIRMED required: developer.android.com/develop/background-work/services/fgs/service-types) | No 6 h cap documented. **INFERENCE** (§4.1): user-requested continuous recording is the kind of case it exists for; survival >6 h on Android 15/16 is **UNVERIFIED** — that is S2's job. | Best candidate for >6 h *if* it holds up on device. Sideload-only here; Play `specialUse` declaration/review is separate and unverified (§9 Q7). | **Default** (`-PfgsType=specialUse`). Justification string in `AndroidManifest.xml`. |
| `dataSync` | + `FOREGROUND_SERVICE_DATA_SYNC` | **6 hours per 24 h cap on Android 15+**, shared across services of the type; timer resets on foreground; then `onTimeout()` → seconds to `stopSelf()` (CONFIRMED: about/versions/15/behavior-changes-15, develop/background-work/services/fgs/timeout) | Cannot legitimately cover >6 h recordings. Useful as the *measured* cap case: proves the timeout path + product scoping decision (§9 Q3). | Switchable (`-PfgsType=dataSync`). Shorten the cap on-device with the `adb device_config` knob (protocol below) instead of soaking 6 h. |
| `mediaProcessing` (new in Android 15) | + `FOREGROUND_SERVICE_MEDIA_PROCESSING` | Same 6 h/24 h cap (CONFIRMED: about/versions/15/changes/foreground-service-types). Described as "performing time-consuming operations on media assets, like converting media to different formats" — a transcoding type | Wrong shape for an indefinite recorder; same experiment value as `dataSync` for §6 S2's "reproduced/measured 6 h behaviour" criterion. | Switchable (`-PfgsType=mediaProcessing`). On API < 35 falls back to `dataSync` mask, logged. |
| `shortService` | — | ~3 min (mentioned in §4.1) | No. | Not declared, not used. |

Other §4.1 constraints this spike is built to observe (not work around):

- **Background FGS starts (Android 12+):** targeting API 31+, background
  starts are generally forbidden except listed exemptions (CONFIRMED:
  about/versions/12/behavior-changes-12). `PollWorker` attempts one anyway
  and logs the exact exception class/message — expected bite point for
  "detect-live-in-background → auto-start" (§4.1 design consequence).
- **Doze:** defers network/jobs/syncs/alarms; `JobScheduler` does not run
  in Doze and WorkManager uses `JobScheduler` internally, so WorkManager
  probes don't run in Doze either (CONFIRMED: training/monitoring-device-state/doze-standby).
  **Doze ignores wake locks** — hence no `WAKE_LOCK` anywhere (also §6 S2:
  "Do not paper over a fail with wake-lock folklore").
- **Standby buckets** ration jobs/alarms/network by recency; Restricted
  (forceable after 8 days idle on Android 13+) ≈ one 10-min job batch/day
  (CONFIRMED: topic/performance/appstandby). Periodic probe floor is
  therefore 15 min, and Windows-style 60–90 s polling does not transfer.
- **Exact alarms are not a workaround:** `SCHEDULE_EXACT_ALARM` denied by
  default for new 13+ installs on Android 14+ devices (CONFIRMED). Not requested.
- **WorkManager expedited work is quota-limited** (standby-bucket based);
  deliberately not used for the probe (see `PollWorker.kt` — an expedited
  enqueue from a foreground UI could succeed by exemption and hide the
  very restriction S2 must find).
- **`POST_NOTIFICATIONS` (13+):** dangerous runtime permission; FGS
  notifications are non-exempt for posting but the service may still start
  without it (CONFIRMED: develop/ui/views/notifications/notification-permission).
  The app requests it, logs denial, and still allows START (labelled in UI+log).
- **OEM battery killers are outside AOSP** — Samsung/Xiaomi behaviour is a
  device-matrix test item, not a doc claim (§4.1, citing Capacitor's vendor
  caveat as the confirming source). Protocol below treats OEM settings as
  things to *try and record*, never as guaranteed fixes.

## Storage (S4) summary (§4.2)

| Path | Mechanism | Permission | Identity/durability |
|---|---|---|---|
| (a) MediaStore | `MediaStore.Video` insert, `RELATIVE_PATH=Movies/TikTokLiveRecorder/<creator>/`, `IS_PENDING` 1→0, buffered stream write | **None** for own media (CONFIRMED §4.2) | Row Uri + metadata in `SpikePrefs`; owner-delete with no permission. **Device-verify caveat:** synthetic rows use `application/octet-stream` (`*.bin`) and URL rows `video/x-flv` (`*.flv`) in the Video collection — whether every API 29/31/33/35 build accepts those MIME types vs the Downloads collection is a runtime finding of S4, not assumed here (one constant in `RecordingStorage.kt` if a device says no). |
| (b) SAF | `ACTION_OPEN_DOCUMENT_TREE` → `takePersistableUriPermission(READ\|WRITE)` → persisted tree → `DocumentFile` per-creator subfolder → `createFile` → `ContentResolver.openOutputStream` | User grant (system picker; 11+ blocks root/Downloads/Android-data grants, §4.2 CONFIRMED) | Tree Uri + child Uri + metadata in `SpikePrefs` (`commit()`); survives process death, reboot, same-signature update-reinstall. Delete via `DocumentFile.delete()` / resolver delete. |

Deliberately absent: `WRITE_EXTERNAL_STORAGE` (no effect targeting 11+),
`READ_MEDIA_*` (never read other apps' media), app-scoped `filesDir`
recordings (defeats the "user finds files in Files/Gallery" point, §4.2).

## Toolchain choices

- **JDK 17, Gradle 8.9 wrapper, AGP 8.5.2, Kotlin 2.0.20, compileSdk/targetSdk 35.**
- **minSdk 29** — spike choice: §6 S4 pass criteria enumerate API 29/31/33/35
  images and the scoped-storage behaviour under test starts at API 29 (§4.2);
  `RELATIVE_PATH`/`IS_PENDING` need 29+. §4.4 notes Chaquopy's floor is API 24,
  but this spike is Kotlin-only; whether production v1 lowers minSdk (the real
  §9 Q6 decision) is **not** decided here.
- **ABIs:** `arm64-v8a` primary (§9 Q6: smallest future curl_cffi/FFmpeg
  matrix, excludes 32-bit); `x86_64` also listed *only* so the path can smoke
  on an x86_64 emulator (§8: emulator = API smoke, never soak evidence). The
  spike has no `.so` files, so this is intent, not a functional filter.
- **Plain Views, platform `Activity`, no Compose/AppCompat** — fewer moving
  versions to fight for a compile; production recommendation in the plan is
  Compose (§4.6), unchanged by this spike.
- Persistence is `SharedPreferences+commit()` instead of DataStore/Room for
  the same reason; shapes match the §5 advice (Uri columns, not paths).

## Build (exact commands, Windows PowerShell)

```powershell
# 0. Toolchain (parent session installs into %LOCALAPPDATA%\Android\Sdk):
#    OpenJDK 17 + cmdline-tools, then:
$env:JAVA_HOME = "C:\path\to\jdk-17"                       # adjust
$env:ANDROID_HOME = "$env:LOCALAPPDATA\Android\Sdk"
& "$env:ANDROID_HOME\cmdline-tools\latest\bin\sdkmanager.bat" --licenses
& "$env:ANDROID_HOME\cmdline-tools\latest\bin\sdkmanager.bat" "platforms;android-35" "build-tools;35.0.0" "platform-tools"

# 1. SDK location: either ANDROID_HOME (above) or copy the example:
Copy-Item .\local.properties.example .\local.properties    # then fix sdk.dir

# 2. Build (specialUse default):
.\gradlew.bat assembleDebug
#    timed-type variants:
.\gradlew.bat assembleDebug -PfgsType=dataSync
.\gradlew.bat assembleDebug -PfgsType=mediaProcessing

# 3. APK + checksum (mirrors the Windows SHA-256 story, §1):
Get-FileHash .\app\build\outputs\apk\debug\app-debug.apk -Algorithm SHA256
```

macOS/Linux: `./gradlew assembleDebug` (after `chmod +x gradlew` on a fresh
Windows checkout).

## §6 criteria vs reality (compile ≠ pass)

### S2 criteria (§6 S2)

| Criterion | Code evidence | Runtime verdict |
|---|---|---|
| FGS recorder writing stream to MediaStore, screen off, app backgrounded, ≥3 h continuous, no gaps > a few seconds, file playable*, service survives screen-off | Service + MediaStore writer + gap-parseable synthetic chunks + persistent notification/Stop exist | **BLOCKED-no-device** — needs the 3 h soak protocol below on Pixel + Samsung + Xiaomi. (*) Synthetic `*.bin` is not playable media by design; "playable" applies to the URL/`*.flv` variant or a future S1/S3 stream. The soak measures write continuity; playability needs a real stream (S1/S3 territory). |
| Candidate types tried in order: specialUse, then dataSync/mediaProcessing with onTimeout handling | All three switchable by `-PfgsType=`; `onTimeout()` + backstop implemented for all | **BLOCKED-no-device** (code-complete only) |
| 6 h dataSync/mediaProcessing behaviour reproduced/measured on Android 15 (docs' adb knob to shorten) | Timeout path exists; knob procedure below | **BLOCKED-no-device** |
| Viable type/start-path for >6 h identified, *or* product explicitly scoped to ≤6 h with honest UI copy | specialUse hypothesis encoded; no copy/product decision made by a spike | **BLOCKED-no-device** — decision stays open (§9 Q3) until soak data exists |
| WorkManager-poll → auto-start attempt shows where Android 12+ bites | `PollWorker` + UI enqueue + outcome logging to file/UI/WorkInfo | **BLOCKED-no-device** |

### S4 criteria (§6 S4)

| Criterion | Code evidence | Runtime verdict |
|---|---|---|
| SAF tree pick → persist permission → per-creator subfolder → stream-write 500 MB | Picker + takePersistable + `SafStorage.open` subfolder/create + streaming writer; fast mode target 500 MiB | **BLOCKED-no-device** |
| Survive reboot + reinstall-update | Tree Uri + records in `SpikePrefs` (`commit()`); no install-time state elsewhere | **BLOCKED-no-device** (protocol below; uninstall correctly destroys both grant and prefs — that is expected, not a pass/fail) |
| Delete via SAF and MediaStore paths | Both delete implementations + UI rows route by recorded mode; failures keep the metadata row + log loudly | **BLOCKED-no-device** |
| No-permission MediaStore own-file path verified | `MediaStoreStorage` (Video collection, relative path, IS_PENDING) | **BLOCKED-no-device** — incl. the MIME-in-Video-collection caveat above |
| Both paths work on API 29/31/33/35 images; Uri→metadata survives process death | minSdk 29; metadata written before bytes + every ~5 s | **BLOCKED-no-device** for every image; force-stop/`am kill` step in protocol |

## S2 3-hour soak protocol (maintainer checklist, real device)

Run per device (Pixel = AOSP reference, Samsung One UI, Xiaomi/HyperOS —
device matrix §8). Record everything in the spike log + soak notes; the log
is `filesDir/spike-log.txt` (pull via `adb exec-out run-as <pkg> cat files/spike-log.txt`
on a debuggable build, or read the in-app log tail after unlocking).

**Prep (once per device × FGS type):**

- [ ] Build the variant: `.\gradlew.bat assembleDebug -PfgsType=specialUse`
      (repeat whole protocol per type; start with specialUse).
- [ ] `adb install -r app\build\outputs\apk\debug\app-debug.apk`; launch once
      foreground; grant `POST_NOTIFICATIONS` when prompted (also run one
      manual-start pass *denied* to label that world, §4.1).
- [ ] Note device model, Android version, `Build.VERSION.SDK_INT`, battery
      state, and any OEM battery setting you touch (Samsung: Device care /
      sleeping apps — exclude the spike; Xiaomi: battery saver + autostart
      toggles if present. Treat these as *recorded variables*, §4.1 OEM caveat).
- [ ] Storage = MediaStore, creator = device+type tag (e.g. `soak_pixel_special`),
      URL blank (synthetic), target large (e.g. `100000` MiB effectively
      unbounded — stop manually), fast **off** (~262 KiB/s → ~2.8 GB / 3 h;
      check free space first).

**Soak run:**

- [ ] START from UI. Confirm notification appears with Stop action; confirm
      log shows `startForeground` type + fallback note matching the device API.
- [ ] Immediately background the app, screen off, device unplugged (battery
      run) — and repeat a second run plugged in if time allows (§8 soak matrix).
- [ ] Leave it ≥3 h. Do not force-Doze yet on the first run (you want idle
      behaviour unprovoked); note tripod/desk conditions, room temp if thermal
      throttling is suspected.
- [ ] Return: STOP from notification (test that path) or UI. Read log tail:
      bytes, duration, status. Pull the file:
      `adb pull "/sdcard/Movies/TikTokLiveRecorder/<creator>/<file>.bin" .`
      (SAF variant: pull from wherever you picked; MediaStore file is under
      `/sdcard/Movies/...` on the debug device).
- [ ] Parse for gaps (below). **Pass needs:** contiguous sequences, max
      inter-chunk delta ≲ a few seconds, clean `USER_STOPPED`/`COMPLETED`
      finalize, file present via MediaStore. Any `ERROR`, missing range,
      pending-file left behind, or dead service = fail for that device×type —
      record, don't explain away with wake locks (§6 S2).
- [ ] Repeat on Samsung and Xiaomi before believing specialUse. OEM kill ≠
      platform verdict; log which was which (toggle the recorded OEM setting
      and repeat once if killed — that pair *is* the finding).

**Shortened timeout experiment (Android 15 device, dataSync/mediaProcessing):**

```powershell
# §4.1 CONFIRMED knob (developer.android.com/about/versions/15/behavior-changes-15):
adb shell device_config get activity_manager data_sync_fgs_timeout_duration   # read current first; record it
adb shell device_config put activity_manager data_sync_fgs_timeout_duration <short-value>  # confirm unit/range on-device with a ~60s test before trusting it
# rebuild -PfgsType=dataSync, install, start paced recording, screen off:
# expect `onTimeout` log line -> TIMEOUT_STOPPED finalize -> service stops itself.
adb shell device_config delete activity_manager data_sync_fgs_timeout_duration  # RESTORE afterwards (or put the read-back value)
```

Do not soak 6 real hours to learn what the shortened knob teaches in minutes —
but *do* record the exact value you set and the observed time-to-timeout; if
the knob's duration semantics differ between builds, that discrepancy is a
spike result to write down, not smooth over.

**Forced-Doze observation run (optional, §8 hooks):**

```powershell
adb shell dumpsys deviceidle force-idle   # deep idle now
# ...observe: writer stall? network deferral? WorkManager probe silent (expected, §4.1)?
adb shell dumpsys deviceidle unforce
```

**Gap parser (synthetic files):**

```python
import struct, sys
data = open(sys.argv[1], "rb").read()
CH = 65536
seqs, times, off = [], [], 0
while off + 28 <= len(data) and len(data) - off >= CH:  # full chunks only
    if data[off:off+4] != b"S2S4":
        print("bad magic at", off); break
    seq, elapsed_ns, wall_ms = struct.unpack(">qqq", data[off+4:off+28])
    seqs.append(seq); times.append(elapsed_ns); off += CH
missing = [(seqs[i], seqs[i+1]) for i in range(len(seqs)-1) if seqs[i+1] != seqs[i] + 1]
deltas = [(times[i+1]-times[i]) / 1e9 for i in range(len(times)-1)]
print(f"chunks={len(seqs)} bytes={len(data)} missing-ranges={missing[:10]}")
print(f"max-gap-s={max(deltas) if deltas else None}")
```

## S4 reboot/process-death protocol (maintainer checklist)

For each path (MediaStore, SAF) × each available API image (29/31/33/35, §6):

- [ ] **MediaStore:** creator `s4media`, fast **on**, target `500` MiB.
      START → let it complete (`COMPLETED_TARGET`) → confirm file under
      `Movies/TikTokLiveRecorder/s4media/` via Files/`adb shell ls`.
      DELETE from the app list → confirm gone from disk + row removed.
      (No permission was ever requested for this path — confirm in log/UI.)
- [ ] **SAF:** pick a folder (e.g. `Download/` child *you create for the
      test* — picker correctly refuses some roots on 11+, §4.2), creator
      `s4saf`, fast on, target `500` MiB. START → complete → confirm
      `<picked>/<creator>/spike_*.bin` at 500 MiB. DELETE from app → gone.
- [ ] **Process death:** start a paced recording (either path), then
      `adb shell am force-stop <pkg>` (or swipe-kill + `am kill`). Relaunch:
      metadata row present? SAF tree still shown persisted
      (`grantPersisted=true`, readable/writable)? MediaStore file still
      `IS_PENDING` (expected — unfinished, §8 partial rule)? Log each answer.
- [ ] **Reboot:** start+complete a small file on both paths, **reboot the
      device**, relaunch: tree grant still held? Rows still listed with
      correct URIs? Delete still works post-reboot? (This is "survive
      reboot" in §6 S4 — grant+metadata survival, *not* recording resume;
      there is no boot receiver by design.)
- [ ] **Update:** `adb install -r` the same-or-newer build over the top
      (same signing). Relaunch: rows + grant intact? (Uninstall wipes both —
      expected platform behaviour; do not count it either way.)
- [ ] Record per-API results in the §6 S4 table; any Video-collection
      MIME rejection on MediaStore insert = finding (see caveat above),
      note API level + exact exception from the log.

## WorkManager probe protocol

- [ ] Foreground: enqueue ONE-TIME probe, immediately background + lock
      screen. On return, Refresh: outcome text (§ PollWorker: ACCEPTED vs
      DENIED + exception class) and matching `pollworker` log line?
- [ ] Enqueue PERIODIC (15 min), lock screen, wait ≥1 interval. Did it run
      at all? (In deep Doze / Restricted bucket, silence is the §4.1-expected
      behaviour — timestamp your lock-screen and force-idle observations.)
- [ ] Repeat unlocked/foreground to separate "restriction bit" from
      "scheduler simply deferred". Either outcome is data; an ACCEPTED
      background start on API 31+ is a finding to scrutinise (which
      exemption applied?), not a silent pass.
- [ ] If a probe start was accepted, a small synthetic file should appear
      (persisted mode/creator, ≤50 MiB clamp) — delete it in cleanup.

## Open risks / unknowns (do not close from this spike alone)

- **OEM battery killers** (Samsung One UI, Xiaomi HyperOS, others): by
  definition outside AOSP (§4.1); a Pixel pass proves nothing about the
  devices users own. The soak protocol's OEM-toggle pair is the minimum evidence.
- **`specialUse` on Android 15/16:** documented-timeout absence is an
  inference (§4.1 INFERENCE), not a guarantee; Play-side `specialUse`
  review for any store distribution is additionally unverified (§9 Q7).
  Sideload v1 (§1) sidesteps Play but not the platform question.
- **6 h-cap product scope:** if only the capped types hold up, v1 must
  scope to ≤6 h with honest copy (§9 Q3) and the timer-reset-on-foreground
  behaviour (§4.1) becomes a UX question (user foregrounding mid-live).
- **Auto-record start path:** if background detection→FGS-start is not
  viable per API/OEM (§4.1 Android 12+), auto-record degrades to
  foreground/charging-only or v1.1 (§9 Q4). The probe measures the bite;
  it does not fix it.
- **MediaStore Video-collection MIME acceptance** (`.bin`/`x-flv`) across
  API 29–35 builds: runtime caveat recorded above; fallback (Downloads
  collection / different RELATIVE_PATH) is a one-constant change *after*
  a device says so, with the finding logged.
- **SAF grant fragility:** users can revoke/shrink grants, providers can
  vanish (SD ejected), picked roots are restricted on 11+ (§4.2). Code
  fails loudly (service ERROR + log), but production needs a re-pick UX.
- **Killed-mid-write files:** SAF children are visible-but-`RECORDING`
  (status is truth); MediaStore rows stay pending. Production needs the
  §8 "partial must not masquerade as finished" treatment (repair/quarantine
  naming) — spike only records it.
- **Disk-full / thermal / network-drop soaks** (§8) are *not* in this
  spike's protocol beyond noting free space; URL mode has no
  reconnect/CDN-rotation (Windows parity question, S1/S3 territory).
- **Standby-bucket Restricted forcing** (8-days-idle rule, §4.1) makes
  long-idle auto-record behaviour a multi-day device experiment; nobody
  should promise detection latency from docs alone.

## Compile attempt

Attempted 2026-12-14 ~11:59 on this machine (Windows, PowerShell), from this
directory. **Result: BLOCKED-toolchain — build never reached compilation.**

- `java -version` → `java : The term 'java' is not recognized…` (no JDK on PATH)
- `JAVA_HOME` (Machine/User) and `ANDROID_HOME` (Machine/User) → both unset;
  `%LOCALAPPDATA%\Android\Sdk` → **does not exist**; no JDK under
  `C:\Program Files\{Microsoft,Eclipse Adoptium,Java,Amazon Corretto}`.
- Parent install was *in flight* throughout: `winget install --id
  Microsoft.OpenJDK.17` (started 11:44:43) + `msiexec` still running at
  11:59, with the 169 MB MSI already downloaded at 11:45:54 but no JDK
  registered/installed by handoff. (Observed, not diagnosed — the parent
  session owns that install; it may complete after this spike is handed off.)
- Command run: `.\gradlew.bat assembleDebug`
- Exact output:

  ```
  ERROR: JAVA_HOME is not set and no 'java' command could be found in your PATH.
  Please set the JAVA_HOME variable in your environment to match the
  location of your Java installation.
  ```
  (exit 9009)

- APK: **none produced** (no size/hash to report). To finish the attempt once
  the parent's JDK 17 + SDK land: run the §Build commands above, then record
  `app\build\outputs\apk\debug\app-debug.apk` path/size/SHA-256 here and flip
  the Status table. Remember: a green compile only proves the code compiles —
  every runtime row above stays BLOCKED-no-device until run on hardware.
