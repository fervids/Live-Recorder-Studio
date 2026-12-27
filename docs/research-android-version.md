# Android version of Live Recorder Studio — research and build plan

Android platform/media/framework sources checked: 14 December 2026.
Repository inventory, architecture and module map refreshed: 27 December
2026 for the current Go/MyGo app (v8.2.9). Scope: this repository as the
primary source for current behaviour, and official primary sources only for
Android platform, media, and framework facts (developer.android.com,
docs.flutter.dev, capacitorjs.com, chaquo.com, briefcase.beeware.org,
kivy.org, ffmpeg.org, and the first-party GitHub/PyPI repos named inline).
Blog roundups were not relied on. Anything not verified in a primary source
is labelled **UNVERIFIED** or **INFERENCE** (follows from cited sources but
not stated in so many words there).

Tags: **CONFIRMED** = stated in a cited primary source; **INFERENCE** =
follows from primary sources; **UNVERIFIED** = no primary source found —
treated below as a spike question, never as a fact.

This file is a plan only. No Android app exists in this repo; the throwaway
spikes under `android/spikes/` are described in §2.1 and
`docs/android-spike-results.md`. The Windows app was rewritten in Go on
14 December 2026 (v8.0.0), so the original inventory and spike notes were
written against the deleted Python app. Repo paths and dependencies below
describe the current Go codebase (`main.go`, `internal/`, `web/`, `go.mod`);
the Android platform research and spike results still stand, but any resumed
spike must re-baseline against the Go app.

---

## 1. Goal & non-goals for Android v1

### Goal

Ship a sideloadable Android APK that does the one job the Windows app exists
for — watch tracked TikTok creators, detect when they go live, and record
that live to a playable MP4 on the phone, while the phone is otherwise
unused — at feature parity for the *recording* workflow, using the same
user model (local-only data, cookie profiles, per-creator folders,
no account with the app itself).

Concretely, v1 is successful when a user can:

1. Paste/import TikTok cookies once (no desktop browser-helper automation —
   see §3), add creators, and see correct live/offline state.
2. Preview a live in-app and start/stop a manual recording.
3. Leave the app in the background / screen off for a multi-hour live and
   find a finished MP4 afterwards (this is the make-or-break behaviour —
   §6, Spike 2).
4. Play recordings back in-app, trim one clip, and find the files in a
   user-chosen folder (SAF/MediaStore — §5).

### Non-goals for v1 (explicit)

- **No Google Play submission in v1.** Recommended distribution is a
  directly-downloaded, SHA-256-verifiable APK from GitHub Releases,
  mirroring the Windows verification story in `README.md:59-85`.
  Play-policy questions (foreground-service declarations, exact-alarm
  permission, `specialUse` review, `READ_MEDIA_*` restrictions) are
  recorded as open questions in §9 rather than asserted here, because
  they were not all verified against current Play policy pages for this
  plan. The FGS-type *platform* mechanics that affect sideloaded builds
  **were** verified (developer.android.com, §4–§5).
- **No Discord Rich Presence** (`internal/discordrpc/` is desktop named-pipe
  IPC to a local Discord client; there is no equivalent local IPC socket
  contract for a phone app verified here — **UNVERIFIED**/out of scope).
- **No Windows tray, MyGo/WebView2 window, or `%LOCALAPPDATA%` layout**
  (`main.go`, `internal/paths/`).
- **No in-app APK installer.** Windows uses signed MyGo auto-updates from
  GitHub Releases (`internal/updater/`, `README.md:83`), which do not apply
  to a sideloaded Android APK. Android v1 keeps a check-only posture:
  latest-release check → banner with a link out, manual APK install.
  Sideloaded update UX is an open question (§9).
- **No byte-for-byte UI clone of `web/`** (~228 KB `app.js`, ~52 KB
  `index.html`, desktop keyboard shortcuts, hover filmstrip). The *pages and
  workflows* port; the presentation is rebuilt touch-first (§4).
- **No promise of >6-hour background recording on Android 15+ until
  Spike 2 passes.** The platform caps some foreground-service types at
  6 h/24 h (§4.1); which type a recorder may legitimately use for longer
  is precisely what the spike must establish.

---

## 2. Current-state inventory (repo evidence)

### 2.1 What exists today re: Android — paused spikes, no app

- **Status is explicitly paused:** `README.md:93-96` ("The Android port is
  paused…") and `wiki/Android.md:1-3` ("Android development is paused until
  further notice"). Neither advertises a beta or an in-development build.
- **Three throwaway spike projects exist under `android/spikes/`:**
  `s1-okhttp/` (TLS identity and header parity), `s2-s4-fgs-saf/` (foreground
  service + scoped storage, builds to an APK), and `s3-flv/` (FLV demux and
  timestamp normalisation). Their results are consolidated in
  `docs/android-spike-results.md`; none is a shippable app. A `src/` directory
  inside a spike is spike-local Kotlin/Gradle layout, not the removed Python
  `src/` tree.
- **No Android scaffolding in the shipping app:** top-level dirs are
  `admin/`, `android/`, `assets/`, `docs/`, `scripts/`, `web/`, `wiki/`, plus
  `main.go`, `instance*.go`, `internal/`, `go.mod`, `mygo.json`, and
  `.github/workflows/go-build.yml`. There is no Gradle/Flutter/Capacitor
  project outside `android/spikes/`. `admin/package.json` is the Cloudflare
  telemetry Worker/dashboard's npm manifest, unrelated to a mobile app.
- **Historical note:** the spikes and this plan were written on 14 December
  2026 against the Python app, the same day v8.0.0 replaced it with Go. Their
  goldens and normaliser rules have Go counterparts (`internal/fingerprint/`,
  `internal/httpclient/spec.go`, `internal/recorder/normalizer.go`), but
  file/line citations in `docs/android-spike-results.md` and the spike
  READMEs are historical. Python helper scripts under `android/spikes/*/tools/`
  were removed in the Go-only cleanup.

**Conclusion:** Android v1 is still a greenfield port. The reusable assets
are the Go recorder/TikTok logic, the `web/` UI's *workflows*, and the
operational lessons (timestamp normalisation, CDN rotation, cookie
profiles). The paused spikes are starting points, not evidence of a working
Android app.

### 2.2 Windows architecture map (what would be ported)

Entry: `main.go:111` `main()`. It embeds the web UI and release notes
(`main.go:36-47`, `//go:embed all:web`), acquires the single-instance lock
(`main.go:115-137`, `instance_windows.go:26-49`), opens the SQLite store, and
serves the loopback HTTP API on `127.0.0.1:0` (`main.go:223-240`) before
showing the MyGo/WebView2 window and tray (`main.go:275-322`, `mygo.App.Run`
at `:330`). `TLR_HEADLESS=1` runs the loopback server without a window
(`main.go:209,260`).

| Subsystem | Files (repo paths) | Role | Portability class |
|---|---|---|---|
| Entry / shell / instance | `main.go`, `instance.go`, `instance_windows.go`, `instance_other.go` | `//go:embed` UI, loopback server on `127.0.0.1:0`, MyGo window/tray (hide-on-close), named-mutex single-instance guard | **Windows-only — discard** |
| Loopback API + UI hosting | `internal/server/` (`server/server.go:126` `Handler()`, GET routes `:569-676`, POST from `:883`), `web/` (`index.html` ~52 KB, `app.js` ~228 KB, `styles.css`, `glass.css/js`, `mica.css`, vendored `hls.js`/`mpegts.js`), `internal/rangefile/` | All pages, preview proxying, recording control, trim/proxy endpoints, SSE events. *"The built-in server only listens on `127.0.0.1`"* (`README.md:38`) | **UI — rebuild** (workflows port, code does not; see §4 Capacitor scoring) |
| State / scheduling / storage | `internal/state/` (`Version = "8.2.9"` at `state/state.go:38`, `DefaultSettings()` `:213`: `output_dir`, `poll_interval: 90`, `auto_record`, `max_concurrent`, `min_free_gb`, `retention_days`, `grid_max_tiles: 4`, `theme`, `window_material`, `webhook_url`, `fingerprint_profile: "chrome136"`, `telemetry_enabled: true`, …), `internal/scheduler/`, `internal/store/` (`CurrentSchemaVersion = 1` at `:22`; SQLite tables `meta/settings/accounts/stats/sessions` at `:29-34`, `modernc.org/sqlite`) | Accounts, settings, stats/sessions, auto-record scheduler (~60 s detection window per `README.md:32`), retention, avatar cache | **Recorder core + data — port logic, re-platform storage** (Room/DataStore, §5) |
| Paths | `internal/paths/` | App-data locations, DB/cookie paths | **Windows-only** — replaced by app sandbox + SAF (§5) |
| Cookie helper | `internal/cookiehelper/` (Edge/CDP import; `--remote-debugging-address=127.0.0.1` and app-Origin allowlist at `cookiehelper.go:478-491`, `cdp.go:108`) | One-click cookie capture (`README.md:44`) | **Windows-only as built** — Android equivalent is WebView/Custom-Tab login + `CookieManager`, or manual JSON paste (existing manual path, `wiki/Cookies.md`). Spike-adjacent (§6 S1) |
| Recorder core | `internal/recorder/` (`recorder.go` engine; `normalizer.go` `FlvTimestampNormalizer`: 2000 ms gap / 40 ms step, per-type high-water marks, splices, `avcConfigChanged`), `internal/liveinfo/`, reconnect backoff `recorder.go:666-676`, budgets `recorder.go:29-30` | Stream-to-disk FLV capture, reconnect/CDN rotation, timestamp-jump normalisation, liveness re-checks, FLV→MP4 via FFmpeg after stop (`README.md:34`) | **Recorder core — port behaviour, reimplement** in Kotlin service (§5) |
| TikTok session / anti-bot | `internal/tiktok/` (`tiktok.go:90-96` endpoint constants, `resolve.go:51,129,152`, `streams.go:269,525` room info/check_alive), `internal/fingerprint/` (`DefaultVersion = "136"` `:20`, `NativeMajors` `:36-39`, OS truthfulness `chromeOS` `:65-68`), `internal/httpclient/` (uTLS `dialTLS` `client.go:277-284`, `chromeSpec` `spec.go:18`), `internal/pacing/`, `internal/metrics/` | Live detection, stream-URL resolution, `msToken`/`odinId`/`verifyFp`, 403-as-block-not-offline, coherent Chrome browser session | **TikTok session logic — the hard part.** Logic portable; *transport* (uTLS TLS/JA3 impersonation) is the open Android question (§4, §6 S1) |
| Preview/media proxy | `internal/stream/` (`stream.go:84` `PipeFLV`, HLS playlist rewriting, SSRF/TLS retry), `web/vendor/hls.js`, `mpegts.js` | Browsers can't play FLV/no-CORS; proxy rewrites `.m3u8` | **Replaced on Android** by Media3/ExoPlayer HLS+FLV support (§4.3) — no localhost proxy needed |
| Trim/editor + FFmpeg | `internal/videoedit/` (trim/optimize/repair/probe), `internal/ffconv/` (`ResolveFFmpeg` `:143`: `ffmpeg_path` setting → `LookPath` → bundled/standard installs; `ResolveFFprobe` `:175`; encoder detection), `internal/recordings/` (safe paths, thumbnails, retention), bundled `ffmpeg.exe` beside the exe (`README.md:55,57`) | FLV→MP4 conversion, thumbnails, probe, frame-by-frame scrub, trim/optimize/repair (`README.md:35`) | **FFmpeg-dependent — reimplement or replace** (§4.3, §6 S3) |
| Notifications / webhook | `internal/state/` + `internal/server/` (no standalone notifier package) | Go-live/finish/error alerts, optional sound, Discord-compatible webhook | Port as Android notifications + OkHttp POSTs |
| Discord RPC | `internal/discordrpc/` | Desktop named-pipe "now playing" presence | **Not ported** (§1) |
| Telemetry | `internal/telemetry/` (`TLR_TELEMETRY` opt-out `:50`, allowlisted event types `:75-83`, `Track` drops unknown keys `:705-719`), `admin/` Worker+D1 | Anonymous usage telemetry, **on by default**, opt-out deletes queued events and requests erasure (`README.md:91`) | Port later (v1.1); field allowlist is the spec (mirrored in `admin/worker/src/validate.ts`) |
| Updater | `internal/updater/` (`updater.go:22-28`, 15-min default auto-check; signed MyGo delta updates, `mygo.json:12` update key) | Signed auto-updates from GitHub Releases (`README.md:83`) | Port check-only posture (§5) |
| Deps / packaging | `go.mod` (`go 1.27.3`, `github.com/egoist/mygo v1.0.0-beta.13`, `github.com/refraction-networking/utls v1.8.2`, `modernc.org/sqlite v1.64.0`, `golang.org/x/net`, `golang.org/x/sys`), `scripts/build-go.ps1`, `.github/workflows/go-build.yml`, `mygo.json` | Single Go binary + MyGo packaging, portable zip + SHA-256 + Sigstore attestation | uTLS ClientHello spec is the crux of Spike 1. No `curl_cffi`, `pywebview`, `PyInstaller`, `telethon` or `distro` remains |

The Go app always uses an impersonated uTLS session for TikTok traffic;
unlike the deleted Python build, there is **no** Termux/no-impersonation
fallback. If Spike 1 shows Android cannot match the Go uTLS identity, a
degraded transport would be new behaviour requiring a product decision
(§9 Q2), not an existing precedent.

### 2.3 User-facing features (`web/index.html:28-57`, `wiki/UI-Pages.md`)

| Page | Key | What it does |
|---|---|---|
| Studio | `Alt+1` | Preview, quality, audio, record/stop, live strip, multiview |
| Accounts | `Alt+2` | Add/remove creators, live status, last checked, notes, tags, priority, cookie profile, per-account auto-record |
| Cookies | `Alt+3` | One-click cookie helper & profiles (effectively required for live detection; values never displayed) |
| Recordings | `Alt+4` | Play, search, trim, optimize, repair, export, delete |
| Stats | `Alt+5` | Viewer charts, sessions, CSV export |
| Activity | `Alt+6` | Live log of checks, recordings, reconnects, errors |
| Settings | `Alt+7` | Folders, notifications, rate-limit saver, updates, theme, limits |

Plus, from `README.md:29-47,87-92` and `wiki/Settings.md`: ~60 s auto-record
detection, 90 s poll default (clamped to ≥65 s in `internal/state/state.go:775`),
per-creator folders, reconnect/timestamp handling, frame-by-frame scrubbing
(desktop player), retention, webhook hook (Telegram upload was dropped in the
Go port — `wiki/Architecture.md:40`), signed MyGo auto-updates, anonymous
telemetry (on by default, one toggle/off + `TLR_TELEMETRY=0`), Discord Rich
Presence (desktop IPC only).

---

## 3. Feature-parity matrix

Difficulty key: **E**asy (list/form over existing logic) · **M**edium
(new Android mechanism, known shape) · **H**ard (platform constraint or
spike-gated). "Justified by porting difficulty" is stated per row.

| Page / feature | MVP (v1.0) | v1.1 | Explicitly not in v1 | Justification |
|---|---|---|---|---|
| **Studio** — single preview (HLS/FLV), quality pick, record/stop | ✅ MVP | | | Media3 ExoPlayer plays HLS and (non-seekable) FLV natively on Android — **CONFIRMED** (§4.3). E–M |
| Studio — live strip of tracked creators | ✅ MVP (simple list) | polish | | E: same data as Accounts live-status |
| Studio — multiview grid | | ✅ (cap 2–4 tiles) | unlimited tiles | H on phone: multiple hardware decoders + battery/thermal; Windows already caps autoplay at `grid_max_tiles` default 4 (`internal/state/state.go:226`) because ~5 decoders destabilise WebView2. M on Android, later |
| Studio — background preview while recording elsewhere | | ✅ | | M: second ExoPlayer instance lifecycle |
| **Accounts** — add/remove/import (paste/handle/URL), notes/tags/priority | ✅ MVP | | | E: Room entities mirror `internal/store` accounts table (`store/store.go:29-34`) |
| Accounts — live status polling + last-checked | ✅ MVP *iff Spike 1 passes* | | | **H/spike-gated**: transport identity (§6 S1). Poll cadence must also respect Doze/standby limits (§4.1) — 60 s polling in background is not available as on Windows |
| Accounts — per-account auto-record toggle + master switch | ✅ MVP *iff Spikes 1+2 pass* | | | H: needs FGS recorder service to start on detection without the app open. Android 12+ forbids background FGS starts except exemptions (**CONFIRMED**, §4.1) — the *detection→start* handoff is the design problem, see §5 |
| Accounts — avatar cache | ✅ MVP (Coil/cache dir) | | | E |
| **Cookies** — manual JSON paste/import, named profiles, assign-to-accounts, never display values | ✅ MVP | | | E–M: same profile model as `internal/state/` + `internal/store/` (public profile views report counts only, never values); values in EncryptedSharedPreferences/DataStore (§5) |
| Cookies — one-click helper (login in private window → capture) | | ✅ (Android WebView/Custom Tab + `CookieManager` capture) | Edge/CDP automation (`internal/cookiehelper/`) | M: `CookieManager` is first-party; whether TikTok login completes and yields the needed cookie set in WebView is **UNVERIFIED** — spike-adjacent, hence v1.1 with manual paste as MVP path (`wiki/Cookies.md`) |
| Cookies — cookie-health/403-block reporting (not "offline") | ✅ MVP | | | E: error-kind mapping already exists in `internal/tiktok/` + `internal/state/` |
| **Recordings** — list/search/play/delete, per-creator folders | ✅ MVP | | | M: SAF tree emits `Uri`s not `Path`s; mapping sidecars/metadata to DB rows or Uris is the work (§5) |
| Recordings — record to MP4 directly (no post-convert step) | ✅ MVP *iff Spike 3a passes* | | | M–H: MediaMuxer transmux FLV→MP4 (H.264/AAC) vs FFmpegKitNext build (§4.3, §6 S3) |
| Recordings — trim (precise + fast), range ≥0.1 s, original untouched | | ✅ fast-copy first, precise later | mobile frame-stepping editor UI in v1 | H: needs FFmpeg or Media3 Transformer; record-sidecar convention (`internal/videoedit/`) ports, engine is new |
| Recordings — optimize (seekable MP4), repair (timestamp jumps), thumbnails | thumbnails ✅ MVP | optimize/repair ✅ | | M: MediaMetadataRetriever thumbnails E; repair reuses normaliser logic from `internal/recorder/normalizer.go` but reimplemented |
| Recordings — retention auto-delete, export CSV/list | | ✅ | | M: WorkManager periodic + SAF deletes need persisted tree permission (§4.2) |
| **Stats** — viewers/sessions charts, CSV export | | ✅ (read-only list first) | live viewer-chart polish | E–M: `internal/store` stats/sessions tables port to Room queries; charts are new Compose UI |
| **Activity** — live log (checks, recordings, reconnects, errors) | ✅ MVP (simple scrolling log) | filters/export | | E: `internal/state/` event log → Room + Flow |
| **Settings** — output folder pick, poll interval, max concurrent, min-free-disk, quality | ✅ MVP (folder via SAF tree picker; intervals clamped to platform-feasible values with explanation) | | numeric `ffmpeg_path` setting (meaningless on Android) | M: SAF is the Android idiom (§4.2) |
| Settings — notifications (go-live/finish/error), sound toggle | ✅ MVP (notification channels; `POST_NOTIFICATIONS` runtime request on API 33+) | | | M: **CONFIRMED** permission model (§4.2) |
| Settings — webhook URL (Discord-compatible) | webhook ✅ MVP (plain POST, no browser identity needed) | | Telegram upload (dropped in Go port, `wiki/Architecture.md:40`) | E for webhook; Telegram/MTProto on Android is a separate native dependency, out of scope |
| Settings — rate-limit saver, themes (dark/light), update check banner, telemetry toggle | ✅ MVP (toggle + check-only updater against GitHub Releases) | telemetry *pipeline* parity | Liquid Glass/Mica window materials (`web/glass.css`, `web/mica.css`, WebView2 chrome) | E–M; telemetry send-path port is v1.1 because its allowlist/queue (`internal/telemetry/`, `admin/worker/src/validate.ts`) needs the Android client identity re-derived, not copied blindly |
| Settings — backup/restore JSON | | ✅ | | M: export must keep cookies out (existing rule, `README.md:89-91`); SAF document create |
| Discord Rich Presence | | | ❌ not in v1 (see §1) | `internal/discordrpc/` is desktop IPC only; no phone equivalent verified |

**v1 acceptance summary:** a user can add cookies+creators, see live state,
preview, manually record to MP4 in a chosen folder, get notifications, and
play/delete recordings — with auto-record only if Spikes 1+2 pass, and
clearly-labelled degradation (longer poll cadence, "screen-on/charging
recommended for >6 h lives") if they partially pass. Trim/multiview/stats/
telemetry-parity are v1.1.

---

## 4. Architecture options

### 4.1 Platform constraints that apply to *every* option (primary sources)

These bound the design regardless of UI framework:

- **Foreground-service types are mandatory on Android 14+.** Apps targeting
  API 34+ must declare a type per service in the manifest plus the matching
  `FOREGROUND_SERVICE_*` permission, or `startForeground()` throws
  (`MissingForegroundServiceTypeException`/`SecurityException`) —
  **CONFIRMED**: https://developer.android.com/about/versions/14/changes/fgs-types-required
  and https://developer.android.com/develop/background-work/services/fgs/service-types
- **Android 15 caps `dataSync` and the new `mediaProcessing` types at
  6 hours per 24 h** (shared across all services of that type; timer resets
  when the user foregrounds the app; `onTimeout()` then gives seconds to
  `stopSelf()` or the system throws). Testable via `adb shell device_config
  put activity_manager data_sync_fgs_timeout_duration …` — **CONFIRMED**:
  https://developer.android.com/about/versions/15/behavior-changes-15 ,
  https://developer.android.com/develop/background-work/services/fgs/timeout
  - `mediaProcessing` is described as *"performing time-consuming operations
    on media assets, like converting media to different formats"* — a
    6 h-cap transcoding type, not an indefinite recorder — **CONFIRMED**:
    https://developer.android.com/about/versions/15/changes/foreground-service-types
  - `specialUse` *"covers any valid foreground service use cases that
    aren't covered by the other foreground service types"* and requires a
    manifest `<property android:name="android.app.PROPERTY_SPECIAL_USE_FGS_SUBTYPE">`
    justification — **CONFIRMED**:
    https://developer.android.com/develop/background-work/services/fgs/service-types
  - **INFERENCE:** since the 6 h timeout is documented only for
    `dataSync`/`mediaProcessing` (and ~3 min for `shortService`), a
    user-initiated continuous recorder is the kind of case `specialUse`
    exists for — but whether long recordings survive under `specialUse`
    on Android 15/16 devices is **UNVERIFIED** and is Spike 2's job.
    Do not ship v1 copy promising >6 h background recording until it passes.
- **Background FGS starts are restricted (Android 12+).** Apps targeting
  API 31+ generally cannot start a foreground service from the background
  except for listed exemptions; the docs point at WorkManager expedited
  work or exact alarms for user-requested time-sensitive starts —
  **CONFIRMED**: https://developer.android.com/about/versions/12/behavior-changes-12
  This directly threatens "detect live in background → auto-start recording".
  Design consequence (§5): polling lives in a long-running service while
  the app has been foregrounded, WorkManager is only for deferrable work,
  and the auto-record start path must be spike-validated per API level.
- **Doze defers network, jobs, syncs and standard alarms**; while-idle
  alarms (`setAndAllowWhileIdle`/`setExactAndAllowWhileIdle`) are the
  escape hatch, rate-limited. **`JobScheduler` does not run in Doze, and
  WorkManager uses `JobScheduler` internally, so WorkManager tasks don't
  run in Doze** — **CONFIRMED**:
  https://developer.android.com/training/monitoring-device-state/doze-standby
- **App Standby Buckets ration jobs/alarms/network by recency of use**
  (Active → Restricted; Restricted on Android 13+ can be forced after
  8 days without interaction, then: one 10-minute job batch/day, one
  alarm/day) — **CONFIRMED**:
  https://developer.android.com/topic/performance/appstandby ,
  https://developer.android.com/topic/performance/power/power-details
  Approximate quotas (rare bucket: 10 min jobs/24 h, network disabled) are
  in the power-details page. **Design consequence:** the Windows
  "poll every ~60–90 s forever" model (§2.2) does not transfer literally.
  MVP polling must be (a) opportunistic while a foreground service is
  legitimately running, (b) WorkManager periodic (≥15 min floor in
  practice) when it is not, and (c) honest in UI copy about missed/late
  detections. Exact-alarm polling is not a workaround: `SCHEDULE_EXACT_ALARM`
  is denied by default for new installs targeting Android 13+ on Android 14+
  devices — **CONFIRMED**:
  https://developer.android.com/about/versions/14/changes/schedule-exact-alarms
  and https://developer.android.com/develop/background-work/services/alarms
- **WorkManager expedited work is quota-limited** (standby-bucket based,
  minutes-scale) — **CONFIRMED**:
  https://developer.android.com/develop/background-work/background-tasks/persistent/getting-started/define-work
  So: WorkManager = telemetry flush, retention, stats rollups, update
  check. **Not** the recorder, **not** 60 s polling.
- **Notifications need runtime permission on Android 13+**
  (`POST_NOTIFICATIONS`, dangerous protection level; FGS notifications are
  non-exempt for posting but the service may still start without it) —
  **CONFIRMED**: https://developer.android.com/develop/ui/views/notifications/notification-permission
- **OEM battery killers are out of AOSP's control.** Capacitor's own
  background docs defer to vendor optimisation lists (*"Some Android
  vendors offer built-in battery optimization settings that go beyond what
  stock Android provides"*) — **CONFIRMED** (vendor-specific behaviour is
  by definition not in developer.android.com):
  https://capacitorjs.com/docs/apis/background-runner
  Samsung/Xiaomi behaviour is therefore a *device-matrix test* item (§8),
  not a doc claim. Any specific OEM claim beyond that would be
  **UNVERIFIED** here.

### 4.2 Storage (applies to every option)

- **Scoped storage (Android 10+; enforced for apps targeting 11+)** limits
  apps to their app-specific dirs plus media they created via MediaStore;
  `WRITE_EXTERNAL_STORAGE` no longer grants access on 11+ targets —
  **CONFIRMED**: https://developer.android.com/training/data-storage ,
  https://developer.android.com/about/versions/11/privacy/storage
- **Own-media writes need no permission:** on Android 10+ an app can write
  media it owns (incl. `MediaStore.Downloads`) without storage permissions;
  reading *other apps'* media needs granular `READ_MEDIA_*` (13+), and the
  photo picker is preferred for user-picked media — **CONFIRMED**:
  https://developer.android.com/training/data-storage/shared/media ,
  https://developer.android.com/about/versions/13/behavior-changes-13
- **SAF (`ACTION_OPEN_DOCUMENT_TREE`) is the user-chosen-folder mechanism**,
  with 11+ restrictions (no root/, Downloads/, `Android/data` grants) —
  **CONFIRMED**: https://developer.android.com/training/data-storage/shared/documents-files ,
  https://developer.android.com/about/versions/11/privacy/storage
  Best-practice guidance (app-specific dir for private files, MediaStore
  for shareable media): https://developer.android.com/training/data-storage/use-cases

**Design consequence for this app:** recordings are shareable media the
user expects in Files/Gallery → MediaStore (`Movies/` or `Download/` via
`MediaStore.Video`/`Downloads`, owned by the app, no permission needed for
its own files). A *user-chosen folder* (parity with Windows "Output
folder") = SAF tree grant persisted with takePersistableUriPermission,
files addressed by `content://` Uri + `DocumentFile`, with Room storing
Uri↔metadata (sidecars/thumbnails must become DB rows or URIs, not paths).
Per-creator subfolders = SAF child documents. This is Spike 4.

### 4.3 Media: preview, transmux, trim

- **Preview:** Media3 ExoPlayer supports HLS (MPEG-TS/FMP4/ADTS containers,
  regular + low-latency-Apple live) and progressive FLV (explicitly
  "Not seekable") — **CONFIRMED**:
  https://developer.android.com/media/media3/exoplayer/supported-formats ,
  https://developer.android.com/media/media3/exoplayer/hls
  This replaces `internal/stream/`'s localhost proxy + `web/vendor/hls.js`/
  `mpegts.js` in the
  WebView. Signed CDN URLs with the app's cookie/header needs are handled
  via a custom `DataSource`/`HttpDataSource` — header injection mechanics
  are standard ExoPlayer, but *which* headers the TikTok CDN/room APIs
  accept from an Android TLS stack is Spike 1, not a doc fact.
- **Muxing:** platform `MediaMuxer` outputs MP4/WebM/3GP (MP4: H.264/HEVC/
  AAC etc.; B-frame muxing in MP4 since Android 7.1) fed by `MediaCodec`
  sample buffers written in chronological order — **CONFIRMED**:
  https://developer.android.com/reference/android/media/MediaMuxer ,
  https://developer.android.com/media/platform/supported-formats
  **INFERENCE/UNVERIFIED:** the Windows pipeline writes the CDN FLV to disk
  then ffmpeg-converts it (timestamp normalisation in between,
  `internal/recorder/normalizer.go`, `README.md:34,57`). On Android, true
  stream-copy FLV→MP4 means *demuxing* FLV ourselves (no platform FLV muxer
  input is documented) and feeding Annex-B→AVCC-converted samples to
  `MediaMuxer`. Whether that holds up for TikTok's FLV variants (exercised
  in Spike S3a on desktop fixtures) is unproven — the fallback is recording
  raw `.flv` (ExoPlayer can play it back, non-seekable) plus a post-stop
  transmux, mirroring the Go app's FLV-then-FFmpeg pipeline
  (`internal/ffconv/`).
- **FFmpeg on Android — status, carefully:** the original FFmpegKit
  (arthenica/ffmpeg-kit) is **retired/archived**; its repo now states
  *"FFmpegKit has been officially retired… Development continues with
  FFmpegKitNext"* — **CONFIRMED**:
  https://github.com/arthenica/ffmpeg-kit
  **FFmpegKitNext** is *"the official continuation of FFmpegKit"*, but it
  *"does not publish ready-to-use packages to Maven Central, CocoaPods,
  pub.dev, or npm… build it locally… then integrate the generated
  artifacts"*, LGPL-3.0 by default (GPL-3.0 if GPL libs enabled), based on
  FFmpeg 6.1.x+ — **CONFIRMED**:
  https://github.com/arthenica/ffmpeg-kit-next
  So in Dec 2026 there is **no drop-in, maintained, prebuilt FFmpegKit
  binary**; using FFmpeg means owning a native build (Nix/MSYS2 toolchain
  per that repo) — a real maintenance line item, not a dependency fetch.
- **FFmpeg licensing:** LGPL-2.1+ by default; enabling GPL parts/libraries
  (e.g. libx264) flips the whole build to GPL-2.0+; no proprietary/commercial
  terms exist — **CONFIRMED**: https://www.ffmpeg.org/legal.html
  The Windows app is MIT (`LICENSE`, `README.md:13`); bundling a
  GPL FFmpeg build into an MIT app changes the combined-licence story and
  needs a maintainer decision (§9). An LGPL-only, dynamically-linked
  build (no `--enable-gpl`, no `--enable-nonfree`) is the checklist path
  on that page.

### 4.4 The TLS/impersonation question (decides everything else)

Current behaviour, from repo code (evidence, §2.2): *one coherent Chrome
identity* — a single Chrome major (default `"136"`, `DefaultVersion` at
`internal/fingerprint/fingerprint.go:20`) simultaneously determines
User-Agent, `Sec-Ch-Ua*` client hints, fetch metadata, and the uTLS
ClientHello spec (`internal/httpclient/spec.go:18` `chromeSpec`,
`client.go:277-284` `utls.UClient` + `ApplyPreset`). `NativeMajors` are
{136, 142, 145, 146, 150, 151, 152} (`fingerprint.go:36-39`), with OS
truthfulness enforced per major (`chromeOS`, `fingerprint.go:65-68`: a macOS
fingerprint must not carry a Windows UA). The specs are JA4-verified against
curl_cffi 0.17.1 ground truth (`spec.go:7-8`, `spec_test.go:106-108`);
`go.mod` pins `refraction-networking/utls v1.8.2`. The Go app has no
no-impersonation fallback.

Failure modes being guarded against are therefore *known from this
codebase*: challenge pages without cookies, 403s misreported as offline,
and drift between UA/hints/TLS. What is **not** known — and must not be
invented — is whether TikTok's webcast endpoints behave the same from:

- OkHttp (Android's default TLS stack; UA/hints can be made coherent, the
  TLS/JA3 fingerprint cannot be made Chrome's), or
- an Android transport reproducing the Go app's uTLS ClientHello spec.

**UNVERIFIED** until Spike 1. Candidate impersonating transports:

1. **Embed the Go uTLS spec on Android.** The parity target is
   `internal/httpclient/spec.go` (JA4-verified against curl_cffi 0.17.1), not
   the deleted Python `http_client.py`. Packaging that Go code into an
   Android library (e.g. a native/gomobile build) and its 16 KB-page and ABI
   behaviour are **UNVERIFIED** here — Spike 1b.
2. **curl_cffi Android wheels under Chaquopy, as a historical oracle/option.**
   The desktop spikes' golden headers were generated with the Python-era
   `fingerprint.py` (curl_cffi 0.17.1) and remain a useful header-parity
   baseline because `internal/fingerprint` was ported from it. PyPI lists
   Android wheels (`android_24_arm64_v8a`, also `x86_64`) for recent
   curl_cffi releases, and the upstream `pyproject.toml` builds
   `[tool.cibuildwheel.android] archs = ["arm64_v8a", "x86_64"]` —
   **CONFIRMED**: https://pypi.org/project/curl-cffi/ ,
   https://github.com/lexiforest/curl_cffi/blob/main/pyproject.toml ,
   docs: https://curl-cffi.readthedocs.io/en/stable/
   Chaquopy embeds Python in a Kotlin/Gradle app (`abiFilters` required;
   Python 3.13/3.14 available) — **CONFIRMED**:
   https://chaquo.com/chaquopy/doc/current/android.html ,
   https://chaquo.com/chaquopy/doc/current/faq.html
   Caveats: wheels are per-CPython-minor (3.13/3.14), arm64-v8a+x86_64 only,
   16 KB-page devices need Python 3.13+ wheels, and pip availability failures
   are the documented first failure mode. Whether an Android curl_cffi
   session matches the *current Go app's* uTLS spec on a physical device is
   **UNVERIFIED** — Spike 1b.

### 4.5 Options comparison

Scoring: ● strong · ◐ workable with caveats · ○ weak. Every cell's
mechanism is cited in §4.1–4.4; scores are judgements from those citations
plus repo evidence (§2), not external facts.

| Criterion | (a) Native Kotlin + Jetpack Compose | (b) Flutter | (c) Web-wrapper (Capacitor wrapping `web/`) | (d) Python-reuse (Chaquopy / BeeWare / Kivy) |
|---|---|---|---|---|
| Background long-recording reliability | ● FGS is first-class Kotlin; type choice + `onTimeout` handling under our control (§4.1) | ◐ Flutter docs route background work to isolates + plugins (WorkManager plugin); a *long-lived* recorder still needs a native Android FGS behind a platform channel — https://docs.flutter.dev/packages-and-plugins/background-processes , https://docs.flutter.dev/platform-integration/platform-channels | ○ Capacitor's own Background Runner is explicitly *not* long-lived: *"runners are not long lived… maximum of 10 minutes… limit your work to 30 seconds… repeating tasks ≥15 minutes"* — https://capacitorjs.com/docs/apis/background-runner . A custom native FGS plugin would still be required | ◐ Chaquopy/Kivy Python still runs inside an Android Service we must write natively (Kivy: separate `service/main.py` + Pyjnius to Android APIs — https://kivy.org/doc/stable/guide/android.html ); BeeWare has no documented long-running-service story (background-thread question is answered by maintainers with "mobile platforms don't behave like desktop" — official repo discussion, **not** treated as a capability). FGS reliability = whatever native shell we still must build |
| FFmpeg / transmux path | ● MediaMuxer/ExoPlayer native (§4.3); FFmpegKitNext native build integrates directly if needed | ◐ Same native libs reachable, but FFmpegKitNext publishes no pub packages (§4.3) — plugin + local build | ○ JS can't transmux long recordings; native plugin again | ○ Python `subprocess` ffmpeg doesn't exist on Android; same native-build problem, worse tooling |
| TLS/browser-impersonation for TikTok (§4.4) | ◐ OkHttp headers coherent, TLS fingerprint not Chrome's — pass/fail is Spike 1. *Can* embed the Go uTLS spec or curl_cffi via Chaquopy as a sub-component (then = hybrid, see recommendation) | ○ Dart `HttpClient` TLS is not Chrome-impersonatable; would need the same native sidecar | ○ WebView fetch TLS is the *WebView's* (Android System WebView, not desktop Chrome) and CORS/proxy hacks return; no uTLS/Conscrypt impersonation | ○ Only option where a Python `curl_cffi` session runs near-verbatim *if* the Android wheel resolves under the chosen embedder — but the current app is Go, so `internal/fingerprint`/`internal/httpclient` would be reimplemented anyway (Spike 1b) |
| UI reuse of existing `web/` | ○ Rebuild in Compose (workflows port; ~228 KB `app.js` is desktop-keyboard/hover oriented) | ○ Rebuild in Dart widgets | ● Literal reuse: Capacitor wraps the existing HTML/JS in a WebView — https://capacitorjs.com/docs/apis/background-runner (plugin model), but the Go loopback API still has to be replaced or embedded | ◐ Kivy ships a `webview` bootstrap option (python-for-android docs via kivy.org) and Chaquopy apps often host a WebView UI — reuse possible but unproven for this ~228 KB app + HLS proxy rewrite |
| Storage (scoped/SAF/MediaStore) | ● APIs are Kotlin-native patterns (§4.2); Room/DataStore are the documented persistence stack — https://developer.android.com/topic/libraries/architecture/room , https://developer.android.com/topic/libraries/architecture/datastore | ◐ Via plugins/platform channels; SAF tree handling is awkward across the channel | ◐ Via Capacitor Filesystem/plugins; long-write-to-SAF from JS is a plugin problem | ○ Go `internal/paths/` file-path model does not map to Uris; every file op needs a JNI bridge |
| Dev speed to MVP | ◐ Slower start (new UI language) but no throwaway layer: service/media/storage are the real app | ◐ Fast UI, but recorder+FGS+storage still native work | ● Fastest *demo* (wrap `web/` today) — but demo ≠ background recorder; the hard 80% remains native | ◐ No current Python logic to reuse; UI + service + transport are all new |
| Maintenance | ● One stack, platform APIs evolve with AndroidX; Compose app architecture is the documented modern pattern — https://developer.android.com/topic/architecture , https://developer.android.com/develop/ui/compose/architecture | ◐ Two stacks (Dart + Kotlin plugins) to keep aligned per Android release | ○ WebView + custom plugins + the Go loopback API/`internal/` recorder still have to be ported or embedded behind a native service | ○ Python-on-Android toolchains (Chaquopy wheels, Briefcase Android Gradle templates, python-for-android) each lag desktop CPython and add a third stack alongside the Go Windows app |

### 4.6 Recommendation

**Adopt (a) Native Kotlin + Jetpack Compose as the app stack, with the
TikTok transport decided by Spike 1 between pure-Kotlin OkHttp and an
impersonating transport matching the Go app's uTLS spec (§4.4) used *only*
for the TikTok room/user APIs.**

Rationale tied to evidence:

1. The product's core risk is a *many-hour background download-to-disk*
   (§4.1). Only the native stack owns foreground-service types, Doze
   behaviour, MediaMuxer, ExoPlayer, SAF and notifications directly;
   Flutter/Capacitor/Python options all end up writing that same native
   layer anyway (their official docs say so — §4.5), so they add a layer
   without removing the hard part.
2. Preview is *solved natively* (ExoPlayer HLS/FLV — §4.3), removing the
   reason `internal/stream/`'s proxy exists. Capacitor scores best only on UI
   reuse, the one criterion that doesn't gate the product.
3. The genuinely uncertain piece is TLS impersonation (§4.4). Keeping the
   shell Kotlin lets Spike 1 choose: OkHttp if it passes (simplest,
   fully native), or an impersonating transport matching
   `internal/httpclient/spec.go` confined to `TikTokSession` (§5); porting
   `internal/fingerprint`, `internal/httpclient` and `internal/pacing` logic
   behind a Kotlin interface. Either way the recorder, storage, and UI never
   change — the transport is behind one boundary. BeeWare/Kivy full-Python
   apps are rejected: they would still need a native service shell, and their
   documented Android stories (Gradle-template packaging —
   https://briefcase.beeware.org/en/stable/reference/platforms/android/gradle/ ;
   Pyjnius/service split — https://kivy.org/doc/stable/guide/android.html )
   don't remove any §4.1 constraint.
4. Distribution: **sideload APK from GitHub Releases + SHA-256** for v1
   (mirrors `README.md:59-85`), targetSdk = latest stable at build time,
   minSdk decided in §9 (arm64-v8a-first shrinks the uTLS/FFmpeg matrix;
   Chaquopy, if used for S1b, needs minSdk ≥ 24 — §4.4).

---

## 5. Module-by-module port map

| Windows module (repo path) | Android equivalent | Notes / key mechanisms |
|---|---|---|
| `main.go`, `instance.go`, `instance_windows.go` | `MainActivity` (Compose) + `RecorderService` start/stop intents | No loopback server boot, no MyGo/WebView2 window, no tray. Boot splash = Compose nav start destination |
| `internal/server/` (loopback API) | **Deleted.** Replaced by direct `ViewModel → Repository → Service` calls (unidirectional data flow — https://developer.android.com/develop/ui/compose/architecture ) | Nothing needs `127.0.0.1`; ExoPlayer removes the proxy's reason to exist |
| `web/` (`index.html`, `app.js`, `styles.css`, `glass/mica.css`) | Compose screens: Studio, Accounts, Cookies, Recordings, Stats, Activity, Settings (same 7 destinations as `web/index.html:28-57`, `wiki/UI-Pages.md`) | Ports *workflows*; desktop shortcuts/hover filmstrip become touch/seek controls. Dark/light theme = Compose Material theme (the `theme` setting survives; `window_material` does not) |
| `internal/stream/` (preview proxy) | Media3 ExoPlayer + custom `HttpDataSource` (§4.3) | HLS playlist rewriting unnecessary; HLS module + FLV progressive support documented (§4.3) |
| `internal/state/` + `internal/scheduler/` | `AppRepository` + `AccountRepository`, `SettingsRepository`, `StatsRepository`, `ActivityRepository` (data layer — https://developer.android.com/topic/architecture ); scheduler → `RecorderService` poll loop + WorkManager for deferrable jobs (§4.1) | `DefaultSettings()` keys (`internal/state/state.go:213`) carry over where meaningful (poll interval clamped, see §3) |
| `internal/store/` (SQLite, tables meta/settings/accounts/stats/sessions) | **Room** DB (entities: `Account`, `Settings` row(s), `StatSample`, `Session`, `Recording`, `CookieProfile`) — https://developer.android.com/topic/libraries/architecture/room ; settings KV → **DataStore** — https://developer.android.com/topic/libraries/architecture/datastore | Keep field names/semantics from `internal/store/store.go:29-34` for import compatibility; add `uri` columns for recordings |
| `internal/paths/` | App sandbox (`filesDir`/`cacheDir`) for DB/cookies; SAF tree Uri + MediaStore for recordings (§4.2); bundled-binary concept → AAR/`jniLibs` if FFmpeg pursued | Data-dir override has no Android analogue — drop |
| `internal/cookiehelper/` (Edge+CDP helper) | v1: manual JSON paste (existing flow) into `CookieStore`. v1.1: WebView login screen + `CookieManager.getCookie(url)` capture | Never display values (existing rule); store in DataStore + AndroidX Security `EncryptedSharedPreferences` — *mechanism choice*: standard AndroidX, but its current maintenance status is **UNVERIFIED** here; keep behind `CookieStore` interface so it can be swapped |
| `internal/fingerprint/` + `internal/httpclient/` + `internal/pacing/` | `BrowserIdentity` (Kotlin data class: Chrome major → UA/`Sec-Ch-Ua`/fetch-metadata) + `TikTokHttpClient` interface; transport impl = OkHttp **or** uTLS-equivalent per Spike 1 (§4.4) | Preserve invariants from `internal/fingerprint/fingerprint.go` (`chromeOS` OS truthfulness, `NativeMajors` {136,142,145,146,150,151,152}) and `internal/httpclient/spec.go` (JA4-verified uTLS spec) — re-derive against the chosen transport's supported targets, don't hard-copy |
| `internal/tiktok/` + `internal/liveinfo/` (room info/check_alive/followers, msToken/odinId/verifyFp) | `TikTokApi` (Kotlin, same endpoints/params — `internal/tiktok/tiktok.go:90-96`, `streams.go:269,525`) behind `TikTokSession` | Port the *logic*; the per-request `msToken` rotation and 403≠offline mapping (§6 S1 test cases) are acceptance criteria, not details to lose in rewrite |
| `internal/recorder/` (`recorder.go`, `normalizer.go`) | `RecorderService` (FGS, §4.1 type per Spike 2) owning `RecordingJob` coroutines: FLV demux → normaliser → `MediaMuxer` (or raw-FLV writer) → Room `Recording` row + MediaStore/SAF publish | Reconnect/CDN-rotation/timestamp rules port from `internal/recorder/` (2000 ms gap / 40 ms step, splices, `avcConfigChanged`); the *mechanism* is new (§4.3) |
| `internal/videoedit/` + `internal/ffconv/` | `TrimRepository`: fast-copy trim via MediaMuxer segment rewrite or FFmpegKitNext (Spike 3b); precise trim later. Encoder auto-detect (GPU) → MediaCodec capability query, no `ffmpeg_path` setting | `ResolveFFmpeg`/`ResolveFFprobe` discovery logic is discarded; binary bundling is a build decision (§9) |
| `internal/state/` + `internal/server/` (webhook) | Notification channels (go-live/finish/error) + `POST_NOTIFICATIONS` request flow (§4.1); webhook = OkHttp POST (no identity headers — parity with `KindAPI` requests) | Telegram: dropped in Go port (§3) |
| `internal/discordrpc/` | — (not ported) | §1 |
| `internal/telemetry/` + `admin/` | `TelemetryWorker` (WorkManager) reusing the allowlist + queue semantics; same Cloudflare endpoint contract (`admin/worker/src/validate.ts`) | v1.1 for send-path parity (§3); toggle + "no content ever" rule from day one |
| `internal/updater/` | `UpdateCheckWorker` → GitHub Releases latest-tag compare → in-app banner with release-page link | Check-only, manual install — Windows uses signed MyGo auto-updates (`internal/updater/updater.go:22-28`), which do not apply to a sideloaded APK |
| `internal/recordings/`, `internal/metrics/` | `RecordingFiles` (SAF/MediaStore helpers), `ActivityLog`→Room, metrics → in-memory counters + telemetry snapshot | Logger/metrics → `Activity` page data source |

---

## 6. Make-or-break spikes (run BEFORE building the app)

Each spike is time-boxed, throwaway-code, with pass/fail written down *in
advance*. Order matters: S1 and S2 can each kill the recommended stack's
assumptions; S3/S4 shape scope. Suggested box sizes assume one Android
developer already fluent in Kotlin/media — adjust to maintainer reality
(§9 Q1).

### S1a — TikTok live-check from OkHttp (the TLS question, native path)
- **Box:** S–M (2–4 days).
- **Build:** throwaway Kotlin CLI/app calling the same endpoints the Go app
  uses (`internal/tiktok/tiktok.go:90-96`, `streams.go:269,525`:
  `/webcast/room/info/`, `check_alive`, user lookup) with (i) imported real
  cookie profile, (ii) `BrowserIdentity` headers derived exactly as
  `internal/fingerprint/` does (UA, `Sec-Ch-Ua`, `Sec-Fetch-*`, origin-only
  `Referer` for media), (iii) OkHttp TLS.
- **Pass:** ≥95% agreement with the *current Go Windows app* (v8.2.9 uTLS
  transport) on live/offline verdicts over a mixed live/offline creator set
  across a day, no challenge/403 storms, `msToken` rotation works, and a
  blocked check is distinguishable from "offline" (`internal/tiktok/`).
- **Fail →** go to S1b. **Note:** passing proves today's endpoints tolerate
  OkHttp TLS; it proves nothing about future TikTok changes (**UNVERIFIED**
  long-term either way).

### S1b — uTLS-equivalent transport on Android (the TLS question, impersonating path)
- **Box:** M (3–5 days; native/ABI packaging is the known risk —
  §4.4).
- **Build:** minimal Kotlin app embedding the Go app's JA4-verified
  `internal/httpclient/spec.go` ClientHello spec (build path **UNVERIFIED**),
  or alternatively a Chaquopy app with a `curl_cffi` Android wheel
  (https://chaquo.com/chaquopy/doc/current/faq.html ) reproducing the same
  fingerprint, running S1a's test set against `internal/fingerprint/`/`internal/pacing/`
  logic.
- **Pass:** impersonating transport loads on a physical arm64 device (incl.
  a 16 KB-page device if targeted), matches the current Go app's TLS/JA4 and
  header behaviour (incl. 16 KB-page and ABI constraints), agrees with
  Windows ≥ S1a, and start-up/size overhead is acceptable.
- **Fail →** the identity risk becomes a project-level decision (§9 Q2):
  introduce a degraded no-impersonation mode (new behaviour — the current
  Go app has none, §2.2) and accept lower detection reliability, or pause.

### S2 — 3-hour background recording under Doze + OEM killers (the FGS question)
- **Box:** M (3–5 days + soak time; real devices, not emulator).
- **Build:** minimal FGS recorder writing a CDN FLV (or synthetic byte
  stream if TikTok access is blocked during the spike) to MediaStore,
  screen off, app backgrounded, on: PWA-standard device (Pixel), Samsung
  One UI, Xiaomi/HyperOS. Try candidate FGS types in order: `specialUse`
  (justified manifest property), then `dataSync`/`mediaProcessing` with
  `onTimeout` handling (§4.1). Include a WorkManager-poll → auto-start
  attempt to learn exactly where Android 12+ background-start restrictions
  bite (§4.1).
- **Pass:** ≥3 h continuous write, no gaps > a few seconds, file playable,
  service survives screen-off; the §4.1 6 h `dataSync`/`mediaProcessing`
  behaviour is reproduced/measured on an Android 15 device (the docs give
  the `adb` timeout knob to shorten the test — §4.1), and a viable
  type/start-path for >6 h is identified *or* the product explicitly
  scopes itself to ≤6 h with honest UI copy.
- **Fail →** v1 scope shrinks to foreground/charging-friendly recording;
  auto-record moves to v1.1 research. Do not paper over a fail with
  wake-lock folklore — Doze ignores wake locks (**CONFIRMED**, §4.1).

### S3 — FLV/HLS → MP4 on device
- **Box:** M (3–5 days).
- **S3a (MediaMuxer):** demux a captured real TikTok FLV (H.264/AAC) →
  `MediaMuxer` MP4, stream-copied. **Pass:** playable in ExoPlayer + desktop
  players, A/V sync held over 30 min, timestamp-jump inputs (generate using
  the current `internal/recorder/normalizer.go` rules — 2000 ms gap / 40 ms
  step — or a "Repair"-case recording) don't produce frozen/multi-hour files. **Fail →** raw-FLV recording + post-stop
  transmux (S3b), accepting non-seekable files until trimmed.
- **S3b (FFmpegKitNext):** build the library locally per its repo (§4.3:
  no prebuilt packages), run one transmux + one fast trim.
  **Pass:** build is reproducible in CI, LGPL-only configuration confirmed
  (§4.3), speed/quality acceptable on a mid-range phone.
  **Fail →** trim stays v1.1; MVP ships record+play+delete only.

### S4 — Scoped-storage write to a user-chosen folder
- **Box:** S (1–2 days). SAF tree pick → persist permission → create
  per-creator subfolder → stream-write a 500 MB file → survive reboot +
  reinstall-update → delete via SAF/MediaStore paths. Also verify the
  no-permission MediaStore-own-file path (§4.2).
 **Pass:** both paths work on API 29/31/33/35 images; URI→metadata survives
  process death. **Fail →** MVP defaults to app-owned MediaStore
  (`Movies/TikTokRecorder/…`) with SAF folder-pick as v1.1.

---

## 7. Phased plan

Assumptions stated once: one developer, Kotlin-competent, maintainer
reviewing weekly; sizes are t-shirt (S≈days, M≈1–2 weeks, L≈3–5 weeks,
XL≈6+ weeks) elapsed *including* device soak waits. No day-count promises.

### Phase 0 — Spikes (§6)
- **Deliverables:** spike repos/results doc per spike (pass/fail vs criteria
  above), FGS-type decision, transport decision (S1a vs S1b), transmux
  decision (S3a vs S3b vs raw-FLV).
- **Exit criteria:** S1 (a or b) passes; S2 passes or v1 scope is formally
  cut to match; S3a or raw-FLV fallback confirmed; S4 path chosen.
- **Size:** S1a S–M, S1b M (only if needed), S2 M, S3 M, S4 S. Total ≈ **L**.

### Phase 1 — MVP (sideload APK)
- **Deliverables:** Compose app (§5): Room/DataStore, cookie import
  (paste) + profiles, accounts CRUD + live status, Studio single-preview +
  manual record/stop via `RecorderService`, recordings list/play/delete
  with thumbnails in MediaStore/SAF folder, notifications, webhook,
  settings (folder, toggles, intervals clamped per §4.1), Activity log,
  update-check banner. CI builds signed APK + SHA-256 (mirroring Windows:
  `scripts/build-go.ps1` portable zip + `.sha256` and Sigstore attestation
  in `.github/workflows/go-build.yml`, adapted).
  Auto-record included **only** if S2's start-path passed; otherwise a
  clearly-labelled "record while app open/charging" MVP.
- **Acceptance:** §3 MVP column demonstrable on Pixel + Samsung + Xiaomi;
  3 h background soak (S2 criteria) passes on the *shipping* build;
  telemetry toggle exists even before pipeline parity (§3).
- **Size:** **XL**.

### Phase 2 — v1.1
- **Deliverables:** multiview (capped, §3), trim (fast then precise per
  S3), optimize/repair parity, stats + CSV, retention worker, backup/
  restore JSON, cookie-helper via WebView, telemetry
  pipeline parity, battery-optimisation onboarding screens (deep-link to
  per-OEM settings — §4.1, vendor settings themselves are device-tested,
  not documented, behaviour).
- **Acceptance:** §3 v1.1 column; upgrade-over-MVP data migration proven.
- **Size:** **L–XL**, splittable by feature.

---

## 8. Testing strategy

- **Ported-logic unit tests (JVM):** `BrowserIdentity` header derivation
  (port the cases in `internal/fingerprint/fingerprint_test.go` and
  `internal/httpclient/spec_test.go`; Go suite is `go test ./...` —
  translate the *cases*, not the code), FLV demuxer/normaliser against
  fixture files (incl. timestamp-jump cases from
  `internal/recorder/normalizer.go`), Room migration tests, cookie-profile
  redaction (values never reach UI state — parity with `internal/server/`).
- **Instrumented (device/emulator):** FGS start/stop + `onTimeout`,
  notification permission flows (API 33+), SAF/MediaStore writes (S4
  scenarios), WorkManager expediting. Official Doze testing hooks exist —
  the Doze page (§4.1) is the reference for forcing maintenance windows:
  https://developer.android.com/training/monitoring-device-state/doze-standby
- **Emulator limits (state plainly):** emulators do not reproduce OEM
  battery killers, thermal throttling, or real MediaCodec encoder quirks;
  FGS/Doze behaviour on emulator ≠ Samsung/Xiaomi. Emulator = API-level
  smoke tests only.
- **Real-device matrix:** Pixel (AOSP reference), Samsung One UI,
  Xiaomi HyperOS — minSdk device, latest-targetSdk device, one arm64 and
  (if supported) one x86_64 emulator. Include a battery-restricted
  (Restricted-bucket) scenario per §4.1.
- **Soak tests:** 3 h and (if S2 allows) >6 h background recordings,
  screen-off, on charger and on battery; network-drop mid-recording
  (reconnect/CDN-rotation parity); disk-nearly-full (`min_free_gb`
  behaviour); kill-app-mid-recording recovery (partial file must not
  masquerade as finished MP4 — `internal/recorder/` + `internal/store/`).
- **Regression harness:** reuse Windows test *fixtures* (recorded FLV/MP4
  samples, cookie-profile shapes) so Kotlin behaviour is diffed against
  the current Go app's outputs (`go test ./...`) for the same inputs.

---

## 9. Risks & open questions for the maintainer

Decision list — answers gate Phase 0/1 as marked:

1. **Resourcing (gates everything):** who builds/maintains Android, and is
   a Kotlin rewrite acceptable alongside the Go/MyGo Windows app, or is
   reuse of the Go core (e.g. via an Android-native library) a hard
   requirement? (§4.5–4.6)
2. **TikTok transport risk appetite (gates S1):** if both S1a (OkHttp) and
   S1b (uTLS-equivalent transport) fail or degrade detection, is introducing
   a degraded no-impersonation mode acceptable (new behaviour — the Go app
   has none, §2.2), or does the port pause? No behaviour is assumed (§4.4).
3. **>6-hour recordings (gates S2 outcome/copy):** is a hard ≤6 h/documented-
   limitation MVP acceptable if `specialUse` doesn't hold up on Android 15+
   (§4.1), or is long-haul recording a launch blocker?
4. **Auto-record start path (§4.1):** if background detection→FGS-start is
   not viable on some API/OEM combos, ship auto-record as
   foreground/charging-only, or defer auto-record to v1.1?
5. **FFmpeg licence posture (§4.3):** LGPL-only FFmpegKitNext build
   (maintaining a native build) vs MediaMuxer-only (S3a) vs raw-FLV-first?
   Who owns the licence checklist on ffmpeg.org/legal.html for releases?
6. **minSdk / ABIs:** arm64-v8a-only (smallest uTLS/FFmpeg matrix,
   excludes old 32-bit devices) vs arm64+x86_64(+32-bit cost)? (§4.4, S1b)
7. **Distribution after v1:** stay sideload+SHA-256 (recommended §1), or
   invest in Play (FGS-type declarations in Play Console, exact-alarm and
   `specialUse` reviews — Play mechanics in §4.1; current Play *policy*
   text for this app category **UNVERIFIED** in this note — read the
   Console pages before committing)?
8. **Cookie-helper UX:** is manual JSON paste acceptable for MVP
   (existing Windows manual path), or must v1 include the WebView login
   helper (§3)? WebView login success is **UNVERIFIED** until tried.
9. **Feature cuts:** confirm §3's v1.1/not-in-v1 lines (multiview cap,
   trim editor, Discord RPC, Liquid Glass/Mica; Telegram upload is already
   dropped in Go) — any swaps?
10. **Naming/versioning:** separate repo vs `android/` in this repo (no
    precedent either way — §2.1); version-scheme alignment with Windows
    v8.2.9 (`internal/state/state.go:38`)?
11. **Beta cohort:** `wiki/Android.md` invites testers with phone model +
    Android version — reuse that as the S2/device-matrix recruitment pool?

Top risks if unanswered: S1 transport failure silently degrading live
detection (users see "offline" lies — the exact bug class v7.9.9/v7.9.10
fixed); S2 FGS-type rejection stranding >6 h lives; OEM battery killers
making auto-record unreliable on the devices users actually own.

---

## 10. Sources

Repo evidence is cited by path in-line throughout (§2, §5), refreshed for
the Go/MyGo codebase (`main.go`, `internal/`, `web/`, `go.mod`, `mygo.json`,
`scripts/build-go.ps1`, `.github/workflows/go-build.yml`, `README.md`,
`wiki/`). External claims use only these primary sources:

**Android platform (developer.android.com)**
- Foreground-service types (incl. `specialUse`, `dataSync`, timeouts):
  https://developer.android.com/develop/background-work/services/fgs/service-types
- FGS types required (Android 14): https://developer.android.com/about/versions/14/changes/fgs-types-required
- Android 15 changes (dataSync timeout, new mediaProcessing type):
  https://developer.android.com/about/versions/15/behavior-changes-15
- Foreground-service timeout behaviour: https://developer.android.com/develop/background-work/services/fgs/timeout
- Media-processing type detail: https://developer.android.com/about/versions/15/changes/foreground-service-types
- Background-start restrictions (Android 12): https://developer.android.com/about/versions/12/behavior-changes-12
- Doze & App Standby: https://developer.android.com/training/monitoring-device-state/doze-standby
- App Standby Buckets: https://developer.android.com/topic/performance/appstandby
- Power-management resource limits: https://developer.android.com/topic/performance/power/power-details
- WorkManager (persistent tasks): https://developer.android.com/develop/background-work/background-tasks/persistent
- WorkManager expedited-work quotas: https://developer.android.com/develop/background-work/background-tasks/persistent/getting-started/define-work
- Notification runtime permission: https://developer.android.com/develop/ui/views/notifications/notification-permission
- Exact alarms denied by default (Android 14): https://developer.android.com/about/versions/14/changes/schedule-exact-alarms
- Alarm scheduling / exact-alarm permissions: https://developer.android.com/develop/background-work/services/alarms
- Scoped storage overview: https://developer.android.com/training/data-storage
- Storage use cases & best practices: https://developer.android.com/training/data-storage/use-cases
- Storage updates in Android 11: https://developer.android.com/about/versions/11/privacy/storage
- MediaStore / shared media: https://developer.android.com/training/data-storage/shared/media
- SAF documents/files: https://developer.android.com/training/data-storage/shared/documents-files
- Granular media permissions (Android 13): https://developer.android.com/about/versions/13/behavior-changes-13
- MediaMuxer API: https://developer.android.com/reference/android/media/MediaMuxer
- Supported media formats: https://developer.android.com/media/platform/supported-formats
- Media3 ExoPlayer supported formats: https://developer.android.com/media/media3/exoplayer/supported-formats
- ExoPlayer HLS: https://developer.android.com/media/media3/exoplayer/hls
- Compose architecture / UDF: https://developer.android.com/develop/ui/compose/architecture
- App architecture guide: https://developer.android.com/topic/architecture
- Room: https://developer.android.com/topic/libraries/architecture/room
- DataStore: https://developer.android.com/topic/libraries/architecture/datastore

**FFmpeg / FFmpegKit**
- FFmpeg licensing: https://ffmpeg.org/legal.html
- FFmpegKit (retired notice): https://github.com/arthenica/ffmpeg-kit
- FFmpegKitNext (official continuation, source-only builds): https://github.com/arthenica/ffmpeg-kit-next

**Frameworks / Python-on-Android (their own docs/repos)**
- Flutter background processes: https://docs.flutter.dev/packages-and-plugins/background-processes
- Flutter platform channels: https://docs.flutter.dev/platform-integration/platform-channels
- Capacitor Background Runner: https://capacitorjs.com/docs/apis/background-runner
- Capacitor Local Notifications: https://capacitorjs.com/docs/apis/local-notifications
- Chaquopy Android/Gradle: https://chaquo.com/chaquopy/doc/current/android.html
- Chaquopy FAQ (pip/wheel availability): https://chaquo.com/chaquopy/doc/current/faq.html
- Chaquopy Android wheel building: https://github.com/chaquo/chaquopy/blob/master/server/pypi/README.md
- BeeWare Briefcase Android (Gradle): https://briefcase.beeware.org/en/stable/reference/platforms/android/gradle/
- Kivy on Android: https://kivy.org/doc/stable/guide/android.html
- curl_cffi on PyPI (Android wheels): https://pypi.org/project/curl-cffi/
- curl_cffi build config (Android archs): https://github.com/lexiforest/curl_cffi/blob/main/pyproject.toml
- curl_cffi documentation: https://curl-cffi.readthedocs.io/en/stable/
