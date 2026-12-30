# MyGo port plan — Go backend, existing web frontend (Option B)

Date: 2026-12-14. Status: **Phase 5 complete** (2026-12-14): packaging,
CI, signed updates, and test backfill landed (four parallel subagents +
main integration); packaged-build smoke passed. Remaining: the soak
period and switch-over (see Phase 5 section). Phase 0 evidence in
`spikes/mygo-phase0/` (removed; see commit `6c8e579`).
Scope: replacing the Python
backend + pywebview + PyInstaller shell with a single Go binary built on
[MyGo](https://mygo.run/) (`v1.0.0-beta.13`, MIT), keeping the current web UI
(`src/gui/webapp/web/`, ~5,100 lines of `app.js` plus vendored `hls.js` /
`mpegts.js`) unchanged.

Current-state inventory (measured 2026-12-14): 36 Python files, 21,277 lines
under `src/`; `server.py` 2,801 lines with ~50 distinct `/api/` routes;
`launcher.py` 755 lines (pywebview window, ~230 lines of ctypes tray code,
boot page, browser fallback); 60 test files, 20,604 lines of tests. The tests
are the specification for the port: they encode the FLV timestamp-normaliser
edge cases, recorder regressions, server validation/RFC-range rules, and
fingerprint coherence rules that a rewrite must not silently lose.

## Decision summary

**Keep the loopback-HTTP architecture; replace only the language and the shell.**
The Go binary embeds the existing web assets, serves the identical HTTP API
from `127.0.0.1` on an ephemeral port, and the MyGo window loads that URL —
exactly what `launcher.py` does today with pywebview. Consequences:

- `app.js` needs **zero changes**: same origin, same routes, same payloads,
  same SSE (`/api/events`), same HLS-playlist proxying, same range-request
  playback. UI fixes keep landing once and work against either backend.
- Do **not** move the UI onto MyGo's `mygo://` custom protocol or re-express
  the API as bound Go methods. MyGo's docs warn that on Windows WebView2 reads
  custom-scheme responses one at a time, delivers SSE/long-poll only after the
  handler returns (blocking other responses past 1 MB), and caps `<video>`
  range requests at 4 MB chunks; the same docs recommend a loopback HTTP
  server for media. Typed bindings can be adopted later, surgically (native
  dialogs, tray), once parity exists — they are not needed to port.
- The Python app keeps shipping in parallel on its branch until the Go port
  passes the parity gates below. Nothing user-facing changes in between.

Rejected alternatives: MyGo native UI (throws away the video-heavy web player);
MyGo-as-shell-only (keeps PyInstaller, keeps the ctypes problems in spirit);
full bound-method IPC rewrite (API-layer rewrite of `app.js` for no functional
gain, and streaming endpoints would stay on loopback anyway).

## Module map (Python → Go)

| Python (`src/`) | Lines | Go home | Difficulty / notes |
|---|---|---|---|
| `gui/webapp/launcher.py` | 755 | `main.go` (MyGo window, tray, hide-on-close) | Deletes the ctypes tray and boot-page hacks. Browser fallback becomes a Go decision on window-open failure. |
| `gui/webapp/server.py` | 2,801 | `internal/server` (`net/http`) | ~50 routes, Host/body validation, SSE hub, range handling. Port route-by-route against the existing server tests. |
| `gui/webapp/state.py` | 4,530 | `internal/state` | Scheduler, auto-record reconciliation, sessions. Largest single module; port in slices behind the HTTP parity layer. |
| `gui/webapp/storage.py` | 754 | `internal/state` (SQLite) | Must read/write the **existing** `gui_state.sqlite3` schema — users keep their data, no migration event. Pure-Go SQLite driver (MyGo is no-cgo): evaluate `modernc.org/sqlite` vs. MyGo's SQLite plugin in Phase 0. |
| `core/tiktok_api.py` | 1,809 | `internal/tiktok` | Room resolution, followers/msToken flow, stream URL. Depends on the impersonation spike. |
| `http_utils/fingerprint.py` + `http_client.py` + `pacing.py` | ~1,630 | `internal/tiktok` (uTLS client) | Chrome TLS/JA3 + `Sec-Ch-Ua` coherence per major. The make-or-break piece — see Phase 0, spike S1. |
| `core/tiktok_recorder.py` + `gui/recorder_service.py` | ~2,800 | `internal/recorder` | FLV copy, timestamp normaliser, CDN rotation, reconnect backoff. Port the normaliser against Python test vectors first (pure logic). |
| `gui/webapp/stream.py` | 914 | `internal/server` / `internal/stream` | Preview proxy, HLS playlist rewriting, scrub-proxy, thumbnails. Stays plain HTTP — no protocol gymnastics. |
| `gui/webapp/video_editor.py` | 786 | `internal/video` | ffmpeg/ffprobe argv construction. Mechanical; keep the resolver order (setting → PATH → bundled). |
| `gui/webapp/cookie_import.py` | 241 | `internal/cookies` | Spawn Edge with CDP, read `tiktok.com` cookies over WebSocket. Portable; needs a Go WebSocket client. |
| `gui/webapp/discord_rpc.py` | 602 | `internal/discordrpc` | Local IPC socket + reconnect. Mechanical. |
| `gui/webapp/telemetry.py` | 1,341 | `internal/telemetry` | Same field allowlist, same queue-on-disk semantics; the admin Worker (`admin/`) needs no changes if the payload contract is preserved. |
| `gui/webapp/updater.py` | 166 | `internal/updater` or MyGo updater | Policy decision: current releases deliberately do **manual** updates only (7.9.7 removed the in-app installer). MyGo's signed updater reverses that — decide explicitly, don't drift into it. |
| `upload/telegram.py` (Telethon) | 248 | gotd spike or drop | No drop-in equivalent; session migration is the pain. Decide in Phase 0 — dropping an optional uploader is acceptable, silently breaking it is not. |
| `utils/*` (ffmpeg, encoder, notifier, enums, metrics) | ~900 | `internal/...` | Mechanical. |

## Phases and gates

### Phase 0 — de-risking spikes (kill criteria, run before any port code)

- **S1. TLS impersonation (the gate).** A throwaway Go client using uTLS with a
  Chrome profile makes the same requests `curl_cffi` makes today (live-status
  check and stream-URL resolution, with and without a cookie profile) and the
  responses are compared class-for-class (OK vs. challenge/blocked). *Fail →
  stop*: the fallback would be keeping a Python sidecar for TikTok traffic
  only, which is a different project and should be re-decided, not improvised.
- **S2. MyGo window behaviour.** A minimal MyGo app loads the current Python
  backend's loopback URL. Verify multiview `hls.js`/`mpegts.js` autoplay,
  SSE delivery, and range-request scrubbing in the MyGo WebView2 window —
  i.e. confirm nothing about pywebview was load-bearing.
- **S3. FLV timestamp normaliser.** Port the normaliser alone, fed the vectors
  from the Python tests. Pure logic; expected to pass, cheap insurance that the
  test-vector approach works.
- **S4. Storage + toolchain.** Go 1.27.3+ (MyGo's requirement; not currently
  installed on the dev machine) and a pure-Go SQLite driver reading the
  existing `gui_state.sqlite3`. Bun is **not** needed: avoid `mygo-cli`
  templates, embed assets with `go:embed`, use plain `go build` for dev and
  the MyGo CLI only for packaging.

### Phase 1 — skeleton + HTTP parity layer

Go module; `go:embed` the web assets; `net/http` server on `127.0.0.1:0`
serving UI + API; MyGo window/tray shell; `/api/health`, `/api/bootstrap`,
settings and accounts CRUD against the existing database. `app.js` untouched.
Exit gate: the Python test-suite's server tests have Go counterparts passing
against the new server for the ported routes.

### Phase 2 — TikTok core and recorder

Fingerprint/headless-client/pacing, `tiktok` API, recorder service with FLV
normaliser and CDN rotation. Exit gate: a real live recorded end-to-end by the
Go build, converted to MP4, alongside the Python build's recording of the same
stream compared by duration/frame count.

### Phase 3 — streaming surface

Preview endpoints, HLS playlist rewriting, scrub-proxy, thumbnails, stats and
export. Exit gate: multiview, hero preview, and frame-by-frame scrubbing work
in the Go build; preview-timestamp tests ported and green.

### Phase 4 — platform features

Cookie helper (Edge/CDP), Discord RPC, notifications/webhook, telemetry
(allowlist-identical), retention, backup/restore, video editor operations.
Telegram per the Phase 0 decision. Exit gate: feature checklist against the
README "What it does" list, each item demonstrated in the Go build.

### Phase 5 — packaging and switch-over

`mygo build` Windows exe + installer; single-source versioning (today the
version lives in six places — collapse to `ldflags`/config); test-build marker
parity; CI build/sign/attest flow re-pointed. Soak period running both builds,
then flip the default. The Python tree stays until one release after parity.

## Phase 0 results (2026-12-14)

Spike code and rerun recipes: `spikes/mygo-phase0/` (removed; see commit `6c8e579`). Toolchain used: Go
1.27.5 (per-user install, not previously present), MyGo `v1.0.0-beta.13`
pinned in the spike's `go.mod`, plain `go build` (no Bun / `mygo-cli`
templates anywhere).

- **S1 impersonation — PASS (gate cleared), with two caveats.** On
  `webcast/room/info/?room_id=0`: plain `python-requests` with no headers got
  403 (×2); adding only the Chrome User-Agent flipped it to 200 (×2);
  `curl_cffi`, Go stdlib and Go uTLS all got 200. On a real tracked room with
  the app's cookie profile, Go uTLS and Go stdlib both returned the full
  ~34 KB room payload (the Python stack reports the same account
  `live: false` with no error), so core API parity holds. Fingerprints
  (tls.peet.ws): `curl_cffi` chrome136 JA4
  `t13d1516h2_8daaf6152771_d8a2da3f94cd`; uTLS `HelloChrome_131`
  `t13d1516h2_8daaf6152771_02713d6af862` — identical cipher segment, different
  extension segment; Go stdlib `t13d1312h2_f57a46bbacb6_…` is visibly Go.
  Caveat 1: the port must ship a custom ClientHello spec matching Chrome
  136's extension set, keeping the repo's UA-major = TLS-major invariant
  (131 is close, not coherent). Caveat 2: the `tiktok.com/@tiktok` navigation
  page was uniformly challenge/403 across *every* client including
  `curl_cffi` in these runs (one plain-requests run with cookies did get the
  full page), so no client distinguishes itself there today; and no tracked
  creator was live, so CDN media fetch remains unproven until the Phase 2
  real-recording gate.
- **S2 MyGo window — PASS.** A minimal MyGo app (1480×940, tray,
  hide-on-close) loaded the current Python backend over loopback. From inside
  the page: `/api/health` → `true v7.9.11`; the full Studio rendered with real
  data (6 accounts, 3 cookie profiles — verified by screenshot); the SSE
  stream delivered its `retry:`/`hello` preamble over loopback. `WM_CLOSE`
  left the process alive with the window hidden. Built exe 11.6 MB *with* the
  e2e automation plugin via plain `go build -tags e2e`. Untested: multiview
  autoplay (needs a live stream) and tray-click restore (not automatable;
  tray creation itself error-free).
- **S3 FLV normaliser — PASS, byte-exact.** The Go port of
  `FlvTimestampNormalizer` matched the Python original on 110/110 runs
  (22 synthetic streams × chunkings whole/1/3/7/64), outputs and
  splices/reconnects/tag-count/AVC-change stats identical. Cases covered
  forward/backward/duplicate jumps, AV-equal timestamps, reconnect at a
  boundary, reconnect inside a partial tag, two reconnects in one feed,
  `FLV`-in-payload lookahead, garbage desync, oversized tag headers, AVC
  config change/no-change, non-FLV passthrough, and truncated tails.
- **S4 storage/toolchain — PASS.** `modernc.org/sqlite` (pure Go, no cgo)
  read the existing `gui_state.sqlite3` read-only — tables `accounts` (6),
  `meta` (3), `sessions` (93), `settings` (53), `stats` (6) — and completed a
  write round-trip on a copy. Existing user data needs no migration event.

**Verdict: the Phase 0 gate is cleared.** Proceed to Phase 1 (skeleton +
HTTP parity layer) when scheduled; the two S1 caveats ride along as Phase 2
entry criteria (custom Chrome-136 ClientHello spec with JA4 equality check;
first real live recording done by the Go build).

## Phase 1 implementation (2026-12-14)

Layout: `main.go` at the repo root (the `go:embed` of
`src/gui/webapp/web` must live at or above the assets), `internal/paths`
(app-data dirs, `TIKTOK_RECORDER_DATA_DIR`), `internal/store` (modernc
SQLite, exact v1 schema/payload mapping, whole-state transactional saves,
schema-too-new and empty-payload refusals), `internal/state` (settings
defaults + load merge incl. window-material derivation, accounts, stats,
logs ring, SSE broadcast hub, cookie-profile reading, avatar cache reads,
health), `internal/server` (loopback guard: Host/Origin/Content-Type/body
limits; static UI; health/bootstrap/settings/accounts CRUD + reorder;
stats + CSV export; logs; SSE with `hello`/`overflow` parity; cookie-gate;
telemetry/update status stubs). MyGo window + tray + hide-on-close in
`main.go`; `TLR_HEADLESS=1` runs HTTP-only for tests/oracle.

Route parity is enforced two ways: Go tests (`internal/store`,
`internal/state`, `internal/server` — including a fixture DB generated by
Python's own `StateStorage` in `internal/store/testdata/`) and the
cross-backend oracle `scripts/mygo-parity-oracle.py`, which runs the
Python backend and the Go binary on identical copies of the live DB and
diffs canonicalised responses — **43/43 checks pass**, including the full
settings-validation matrix (string-bool coercion, numeric clamps, human
settings, window-material mirror, token-strict priority) and DB-level
settings equality after the mutation sequence.

Known Phase 1 divergences, by design or deferral: health `encoder`
reports the configured choice (`auto`) instead of probing (`h264_nvenc`
on the dev machine) — the ffmpeg resolver port owns this; telemetry
`install_id` is empty until the Phase 4 client; check/record/preview/
stream/HLS/video/cookie-import routes answer 503 stubs (Phase 2–4);
legacy pre-DB migrations and `.bak` recovery are not ported (they only
matter when the live DB is empty; revisit if fresh-install history
requires); table-repair self-healing in storage.py is not ported (schema
is created with `IF NOT EXISTS` only). The Python app is untouched and
keeps shipping; both backends operate on the same `gui_state.sqlite3`.

## Phase 2 implementation (2026-12-14)

Packages: `internal/fingerprint` (BrowserProfile port incl. per-major OS
coherence), `internal/pacing` (AIMD pacer), `internal/metrics`
(request-metrics registry), `internal/httpclient` (uTLS browser client +
plain media/third-party clients, `.tiktok.com`-scoped cookies, single-flight
proxy probe with the Python cache semantics), `internal/tiktok`
(`_get_browser`/`_get_third_party` plumbing, room/info parse + resolve incl.
the 4003110 fallbacks, room-id chain TikTok-API → tikrec → live-page/euler,
URL resolution with redirect gates, check-alive batch, CDN streaming
download with pre-first-byte TLS retries), `internal/liveinfo` (fetch +
payload parse, unknown-vs-offline semantics), `internal/ffconv` (ffmpeg
resolution incl. bundled/standard candidates, encoder detection with the
120 s failure TTL, FLV→MP4 conversion with honest-rename failure handling
and decode validation), `internal/recorder` (manual-mode job: candidate
rotation, stall + HTTP-status classification, per-CDN retry budgets,
128 KiB flush, the byte-verified normaliser). State wiring adds check
account (avatar gate/cache, sampling, backoff scheduling fields), pooled +
warmed API clients, start/stop recording with watchdog, job event/stat
accounting into sessions/stats, quick-add with cancel tokens, and webhook
notifications. Header order is Go-map sorted (JA4-relevant parts are
TLS-level, not header order).

Two live bugs found and fixed during the gate run:

- **State-lock deadlock.** `check_account`'s apply block re-locked the
  non-reentrant state mutex via `Setting()`/`buildPacer()` while already
  holding it, wedging every state endpoint behind a check. Fixed by
  snapshotting settings/pacer before locking (`pacedDelaySnap`,
  `pollIntervalFrom`, `outputFolderFrom`) plus a deadlock regression test
  with an injected fake fetcher. There is a standing rule now: nothing
  that locks `s.mu` may be called with it held.
- **Single-use uTLS spec.** Sharing one `ClientHelloSpec` across dials
  breaks the ECH-GREASE extension on reuse (payload generated once),
  surfacing as TikTok-edge `tls: internal error` on the second distinct
  host. Specs are now built fresh per connection. JA4 stays exact for
  all seven majors (136/142/145/146 `d8a2da3f94cd`, 150/151
  `806a8c22fdea`, 152 `cb7bf5808d99`), verified live vs tls.peet.ws
  (`TLR_PEEET=1 go test ./internal/httpclient/`).

**Live gate — PASS.** `@kaihsg2` (suggested live test account) recorded
side-by-side through both backends on temp DB copies: Go check resolved
room `7719078942451878676`, live=true, 171 viewers, avatar cached;
15 s record → MP4 17.124 s / 2,196,717 bytes / 427 frames (h264 640×1280
+ aac). Python: live=true, 167 viewers; MP4 16.902 s / 2,265,722 bytes /
421 frames, identical codec/resolution. Durations within 0.3 s, frames
within 1.4% — different 15 s windows of the same stream. Go suite green
throughout. Rerun: `scripts/mygo-check-user.py <user> --record 15` and
`scripts/mygo-python-record.py <user> --seconds 15`.

Known Phase 2 divergences: check/record error strings from Go transport
errors differ in shape from Python exception text (e.g. Go url.Error
text in account `error` while unknown); Telegram upload is a logged stub
when the setting is on (Phase 4 keep/drop decision); recording sidecars
(.json/.jpg) are Phase 3; the auto-record scheduler/batch gate that
drives checks unattended is Phase 4 (manual check/record/quick-add are
fully wired).

## Phase 3 implementation (2026-12-14, multi-agent)

Three subagents ported disjoint packages in parallel; the main agent
integrated. Packages landed:

- `internal/stream` — media session cache (one cached `Fetcher` per
  cookies/device/proxy key; Python's session pool collapses into Go's
  concurrency-safe clients), SSRF guard (`Allowed` + unsafe-address
  prefixes beyond Go's `IsPrivate`), `_safe_get` equivalent (manual
  ≤3-redirect validation + one direct retry after proxy failure),
  `PipeFLV` (shared normaliser across reconnects, splice callback,
  shouldStop watcher cancelling blocked reads), `FetchPlaylist`
  (byte-faithful rewriting incl. Python quoting and final-URL resolution),
  `PipeAsset`, shutdown registry. 13 httptest tests incl. redirect
  resolution and reconnect splicing.
- `internal/recordings` — `List()` (exact `recordings()` entry shape:
  status `"completed"`, float epoch mtime, sidecar metadata verbatim,
  faststart scan, pending-delete/`.partial`/scrub exclusions, legacy
  app-root flat scan), ffprobe `Metadata`, `SafePath` (component-wise
  symlink/junction resolution — Go's `filepath.EvalSymlinks` alone leaves
  Windows junctions unresolved), thumbnails, scrub-proxy ready/generate
  (argv from `state.py:3764`, 4 h timeout), pending-delete markers,
  sidecar read/write. 7 tests with real lavfi fixtures.
- `internal/rangefile` — hand-rolled `_serve_file_range` mirror (not
  `http.ServeContent`, whose multi-range/416 behavior diverges): invalid
  or multi-range → 200 full, unsatisfiable → 416 with the Python JSON
  body, suffix/overflow clamping via digit-string compare, HEAD parity.

Server wiring: `/api/preview/<user>` (404/409/clamp semantics),
`/stream/<user>` and `/hls/<user>/playlist.m3u8|asset` chunked handlers
with secret-scrubbed error logs, `/api/recordings` list + bootstrap
(first 60 + `storage_bytes` sum), thumb/metadata/file (range-served),
scrub-proxy (GET serve + POST heavy-job with the bounded 3-slot registry
and `/api/heavy-job` polling), real CSV export. A pre-existing ffconv
bug was fixed en route: `HideWindow` is Windows-only, so the no-window
attr moved behind build tags — ffconv/recordings/rangefile/stream now
cross-compile for linux/amd64.

**Live preview gate — PASS** (`scripts/mygo-preview-gate.py`, rerun any
time with a live username). `@jst_tiya` live (1,265 viewers): q=0 FLV
preview streamed 200 `video/x-flv` (FLV magic; tag timestamps
18@0, 8@0, 9@0, 8@40, 8@90, 8@120 — continuous), q=1 HLS playlist
rewrote to 3 `/hls/.../asset` URLs and the first asset served 200
`video/mp2t`; zero errors in the backend log. Multiview tiles consume
exactly these endpoints per tile (covered at endpoint level; no browser
was driven for pixel verification). Scrubbing: range table (48 cases
ported), file/scrub range serving, and the full scrub-proxy
generate→ready→serve flow pass in Go tests. The parity oracle is back
to **43/43** with real recordings in the bootstrap comparison
(millisecond float tolerance for ns-derived mtimes).

Known Phase 3 divergences: `PipeAsset` surfaces errors the server now
logs instead of Python's silent empty-200 (headers already sent, so
wire behavior matches); thumbnail route generates+caches on miss where
Python 404s (superset, noted in code); rangefile omits the CORS
`Vary`/`Access-Control-Allow-Origin` headers its caller owns (same-origin
playback unaffected); Go header order differs from Chrome's template
order (TLS-level JA4 unaffected).

## Phase 4 implementation (2026-12-14, five subagents + main integration)

Packages: `internal/scheduler` (watcher loop with cycle/full-sweep
cadence, batch gate via cookie-less `check_alive`, reconcile, stuck-job
reaper with a 90 s progress budget, manual check-all with the 65 s
cooldown — all against a `Host` interface the state layer implements),
`internal/cookiehelper` (Edge launch + CDP over websocket: discovery,
status/finish/cancel with the Python messages; persistent attachment
with one rediscovery retry instead of Python's dial-per-read),
`internal/videoedit` (trim with ffmpeg progress parsing + collision
claiming, optimize, repair — the agent also ported the TrimJobManager
with Python's exact `public()` keys) plus recordings `Delete` /
`RetryPendingDeletes` / `CleanupRetentionActive` in `internal/recordings`,
`internal/discordrpc` (named-pipe IPC on Windows, Unix sockets elsewhere,
`BuildActivity` byte-equivalent to Python incl. golden tests),
`internal/telemetry` (allowlist-frozen events, Python-compatible
`telemetry_state.json` queue — **bidirectionally interop-verified against
the Python client by execution**, 413-split flush, opt-out forget),
`internal/updater` (check-only GitHub releases, Python status shape).
Main-agent wiring: state Host adapter + `MarkOffline`, job-progress
tracking, cookie-profile CRUD (add/update/delete/reveal/assign-all with
list-file semantics), sidecar creation on recording finish, telemetry
counters/hooks (Log error branch, recording started/completed/failed),
snapshot provider (settings mix, accounts/stats totals, disk, request
metrics, hardware via registry/`/proc` — GPU probing intentionally
omitted), Discord activity builder inputs + preview tracking, and the
full route surface: check-all, cookie-import start/finish/cancel/status,
profile CRUD+reveal, recording delete/optimize(-all)/repair, trim +
`/api/video/job` (heavy-wrapper + 4 s publish poll, Python-identical
response shapes), retention, backup, reveal/play/open-folder.

Two bugs found live during the gate and fixed with regression tests:
a state-mutex self-deadlock in check apply (Phase 2 leftover, fixed by
snapshot-before-lock), and one introduced during Phase 4 integration —
`noteJobProgress` re-locked `s.mu` from inside `onJobStats` while it was
already held, wedging the whole backend behind the first recording
stats push (diagnosed via in-process goroutine dump; the regression
test runs the real scheduler against a fake fetcher).

**Scheduler live gate — PASS** (`scripts/mygo-autorecord-gate.py`):
with master auto-record on and per-account auto-record enabled,
`@jst_tiya` going live (768 viewers) was detected and a recording
started unattended within one scheduler poll; stopped cleanly to a
1.04 MB / 11.9 s MP4. Oracle holds at **43/43**; full Go suite green
(22 packages). Not live-demonstrated (unit/fake-transport covered):
cookie-helper against a real Edge login (would pop a browser on the
user's desktop — manual verify item), Discord presence against a
running Discord client, telemetry against the real collector (oracle
copies disable it; interop was proven against Python instead).

Known Phase 4 divergences: Telegram upload remains a logged non-op when
the setting is on (gotd/session-migration decision deferred to Phase 5
packaging discussion); trim output lands in the output root with
Python's naming (parity) while the underlying `Trim()` derives
beside-source names; `PipeAsset`/trim error surfaces are logged rather
than silent; GPU snapshot fields are absent (zero = omitted, collector
tolerates).

## Phase 5 implementation (2026-12-14, four subagents + main integration)

Maintainer decisions: ship **both** the MyGo installer and the portable
zip; **adopt MyGo signed auto-updates** (reversing the 7.9.7 manual-only
policy); **no code-signing cert** (unsigned + SHA-256/Sigstore as today);
**ffmpeg.exe bundled**; **Telegram dropped**; Python tree retired one
release after Go parity.

- **Packaging** (`mygo.json` — native/no-frontend config, not
  `mygo.config.ts`; `resources/icon.png` 1024² from the logo via
  `scripts/make_mygo_icon.py`; `scripts/build-go.ps1`): `go tool mygo
  build` produces the exe, NSIS installer
  (`tiktok-live-recorder-studio-setup-<version>-amd64.exe`), signed
  update archive + manifest; the script stages the resolved ffmpeg
  (FFMPEG_PATH → TIKTOK_BUILD_FFMPEG_DIR → PATH, license required) as a
  MyGo resource, cross-checks version sync (`internal/state` `Version`
  is now an ldflags-overridable `var`, the single source of truth),
  assembles the portable zip (folder itself, exe + ffmpeg + licenses +
  README.txt) and its `.sha256`. `TLR_TEST_BUILD=1` stages the
  `test_build` marker (resource + portable folder); official builds
  remove stale markers. Update keypair generated in gitignored
  `.mygo/update-keys/`; public key in `mygo.json`; CI uses the
  `MYGO_UPDATER_PRIVATE_KEY` secret (the script fails loudly without a
  key — back the key up somewhere safe; losing it strands installs).
- **Signed-update runtime** (main): `internal/updater` gained optional
  signed hooks preserving the exact Python status shape (9 keys — the
  oracle still compares 43/43); `main.go` wires `mygo.Updater`
  (Enabled-gated, so plain `go build` binaries keep the GitHub
  check-only path), stages the pending `*mygo.Update` between check
  and install, relaunches via `mygo.App.Relaunch()` after install
  (windowed only), and logs MyGo rollbacks. New
  `POST /api/update/install` (409 with a manual-release hint when the
  build has no signed updater) + banner Install-and-restart button
  with SSE progress and release-page fallback. Dev-build smoke verified
  the 409 path; packaged-build smoke verified health/bootstrap on the
  real release exe.
- **CI** (`.github/workflows/go-build.yml`): tags + testing-branch +
  dispatch; vet/test, pinned-ffmpeg download (`FFMPEG_SHA256`),
  `build-go.ps1`, verify outputs, Sigstore attestation, release assets
  (zip + sha256 + attestation + installer); cert signing gated on
  secret presence (no-op today). Python `build.yml` untouched —
  **tag collision is the switch-over step**: before the first Go tag
  release, narrow/retire the Python workflow's tag trigger.
- **Test backfill**: +151 tests / 16 files (~4.6k lines) ported from
  the Python suite (recorder regressions, server hardening, humanize,
  TikTok parse/download, store edges; `liveinfo`/`metrics` went from
  zero tests to covered). The port exposed **7 real bugs, all fixed**
  with the ported tests as regression gates: TLS text classification
  too broad (bare "ssl"/"tls" words; now strong phrases + typed
  transport first), fatal recording message clobbered by the no-data
  fallback after honest rename, `IsRunning()` true before `Start()`,
  recording delete removing unproven sidecars (now sidecar-validated
  like Python's route), older schema marker not upgraded in place on
  load, log scrubbing missing bare secrets (now `Server.scrubText`
  harvesting proxy/webhook/cookies/device from live state), and
  `OPTIONS` answering 404 instead of Python's 405-after-host-check.
  Full suite green (22 packages, ~13k lines of Go tests); oracle
  still **43/43**.

Docs: README + 7 wiki pages rewritten for the Go product (both
artifacts, signed updates, Go-first development; historical changelog
entries left as history). Known remaining gaps, unchanged: Telegram
(setting accepted, no-op — dropped by decision, log line removed);
cookie-helper against a real Edge login and Discord against a running
client still unit/fake-transport covered only; `resolve_stream`
4003110 branches need a transport seam in `internal/tiktok` to port
(the parse/download halves are covered).

**Soak/switch-over checklist (not code):** set the
`MYGO_UPDATER_PRIVATE_KEY` repo secret (contents of
`.mygo/update-keys/mygo-update.key`) and back the key up; run the Go
build daily for one release cycle alongside Python; first Go tag
release only after narrowing `build.yml`'s tag trigger; then delete
the Python tree (`src/`, launcher, PyInstaller packaging) and the
port-time Python harnesses in `scripts/mygo-*.py` in the following
release.

## Risks carried knowingly

- **Beta dependency.** The whole app would sit on `v1.0.0-beta.13` (88 open
  issues at time of writing). Pin the exact version in `go.mod`; treat MyGo
  upgrades as deliberate, tested events.
- **Recorder edge cases are the test suite's long tail.** The 20.6k lines of
  Python tests exist because these bugs were found the hard way. Budget by
  porting tests *before* the code they specify, module by module.
- **No schedule promise.** This is a multi-week port on a one-person project,
  gated at Phase 0. The parallel-run design means abandoning it at any gate
  costs nothing user-facing.
