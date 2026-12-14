# Spike S1a — TikTok live-check from OkHttp (desktop evidence only)

Implements the desktop half of Spike S1a in `docs/research-android-version.md`
§6 (transport question §4.4): a pure Kotlin/JVM OkHttp CLI that replicates
this repo's Python browser identity byte-for-byte at the header-map level,
plus an indicative network probe against the same TikTok endpoints the
Windows app uses.

> The Python golden generators that used to live in `tools/` were removed
> in the Go-only cleanup. `src/test/resources/golden-headers.json` is
> committed as-is and remains the parity fixture (generators recoverable
> from git history).

## Classification (read this first)

| Claim | Verdict |
|---|---|
| Header parity Kotlin vs Python `fingerprint.py` | **PASS (real, executed)** — 45/45 golden cases, 315 profile-field checks + 45 header-map checks, 0 failures |
| Desktop OkHttp probe (indicative) | HTTP 200 on all 4 requests, no block/challenge; check_alive agreed with the Windows (curl_cffi) transport 5/5 — **but every sampled room was offline, so this is weak, one-sided evidence** |
| **On-device S1a (§6 pass criteria)** | **BLOCKED-no-device — NOT PASS, and this spike cannot pass it.** Desktop JVM TLS (OpenJDK) is not Android Conscrypt TLS. The §6 criteria (≥95% agreement over a day on device, `msToken` rotation live, blocked≠offline live) remain untested where it matters. |

## §6 S1a criteria vs evidence

Source criteria: `docs/research-android-version.md:501-514`.

| §6 S1a pass criterion | Evidence from this spike | Status |
|---|---|---|
| ≥95% agreement with Windows live/offline verdicts over a mixed live/offline set across a day | One moment, 5 rooms, **all offline**: OkHttp `check_alive` alive=0/5, Windows-transport `check_alive` alive=0/5 (agreement 5/5 on the offline side only); OkHttp `room/info` 3/3 OFFLINE (`api_status=0`, room status 4). No live room sampled, no day-long run, desktop TLS ≠ Conscrypt | **BLOCKED-no-device** (indicative only) |
| No challenge/403 storms | 4 OkHttp requests: all HTTP 200, no BLOCKED/CHALLENGE verdicts | Indicative pass (desktop, n=4) |
| `msToken` rotation works | Kotlin subset unit-tested (`readMsToken`, `MsTokenRotation` seed→refresh, synthetic). Selected profile contained an `msToken` cookie (presence boolean only). The probe endpoints (`room/info`, `check_alive`) do not send an `msToken` query param in Python either; live rotation on the followers flow was **not** exercised | Code-level PASS; live **BLOCKED-no-device** |
| Blocked check distinguishable from "offline" | Classifier maps 403/429/503 → `BLOCKED`, challenge markers → `CHALLENGE`, verified-offline → `OFFLINE`; unit-tested with synthetic bodies. No blocked case occurred during the live probe, so live distinguishability is unobserved | Code-level PASS; live **BLOCKED-no-device** |

## What ran, exactly

Environment note: no system `java` was on PATH at start or at a final re-check
(parent's JDK install had not landed). A portable Temurin OpenJDK 17.0.21.1 was
downloaded **into this spike's `.tools/`**, used with `GRADLE_USER_HOME` also
inside the spike, and both were deleted afterwards. So compilation was *not*
blocked, but a maintainer needs their own JDK 17+ (see "Running" below).

1. **Golden generation (Python, executed repo code, no network):**
   `python tools/generate_golden.py` imported `src/http_utils/fingerprint.py`
   and `src/http_utils/http_client.py` from this checkout with the system
   Python (3.15.2; curl_cffi 0.17.1 already installed system-wide — nothing
   was installed into the repo) and wrote
   `src/test/resources/golden-headers.json`: **45 cases** (profile derivation
   traps, NAV/XHR/MEDIA/API header sets, `full_headers`, and the
   `HttpClient.headers_for` X-Device-Id wrapper). Recorded in the fixture:
   `supported_versions = [136,142,145,146,150,151,152]` (full native set
   under curl_cffi 0.17.1).
2. **Kotlin tests (executed):** `./gradlew test` — **15 tests passed, 0 failed**:
   - `HeaderParityTest`: `HEADER_PARITY: cases=45 profile_field_checks=315
     header_map_checks=45 failures=0`
   - `TikTokSupportTest` (14 tests): `msToken` read/rotation, `verifyFp`,
     `browser_identity`, cookie-profile parsing incl. Python-formula device-id
     derivations (expected values computed with Python `hashlib`/`json`),
     `JsonMini`, scoped-cookie-jar host rules, and synthetic
     BLOCKED/CHALLENGE/LIVE/OFFLINE classifier cases.
3. **Headers demo (executed):** `./gradlew run --args="headers"` printed the
   default Chrome-136 XHR header map incl. `X-Device-Id` for the webcast URL.
4. **Desktop network probe (executed, indicative only):** a cookie profile
   existed (3 profile files / 3 profiles — counts only; no names or values
   were printed, copied, or written into `android/`). Room ids and the cookie
   file path were fed to the JVM **by env var only** via
   `tools/probe_prepare.py` (read-only DB + profile-shape mapping; the env
   snippet was deleted before the probe ran). Results (counts/classes only):
   - Selected profile parsed: 22 cookies, `sessionid` and `msToken` cookies present (booleans).
   - `check_alive` (5 rooms, 1 request): **HTTP 200, alive_count=0**.
   - `room/info` (first 3 rooms, 3 requests, 1 s spacing): **HTTP 200 ×3,
     all OFFLINE** (`api_status=0`, room `status=4`, no streams).
   - **Total OkHttp requests: 4** (planned 4, cap 30, no retries).
5. **Windows-transport comparison (executed, 1 request):**
   `tools/windows_compare.py` ran the repo's own Python stack
   (`HttpClient.req`, curl_cffi-impersonated, `KIND_XHR` headers) for the same
   `check_alive` batch: **HTTP 200, alive_count=0/5** — agreeing with OkHttp.
   The Windows DB stores no live verdict to compare against (accounts payload
   keys observed: `added, auto_record, cookie_profile, notes, priority,
   room_id, tags, username` — no live-status field), hence this direct
   transport comparison instead. **Total spike network requests: 5.**

Bugs the spike itself caught and fixed (evidence the tests bite):
- Kotlin constructor-parameter shadowing broke `BrowserIdentity` init
  assignments (compile error → `this.*` fix).
- OkHttp `Cookie.Builder.domain(".tiktok.com")` throws
  `IllegalArgumentException: unexpected domain` — fixed to `domain("tiktok.com")`
  (subdomain matching preserved); caught by the scoped-jar test.
- 19-digit TikTok ids overflow signed `Long` in test assertions — tests now
  compare as `BigInteger` (Python ints are unbounded).

## Repo sources replicated (file:line)

| Kotlin | Python source |
|---|---|
| `BrowserIdentity` (Chrome builds map, native majors, OS truthfulness, UA/brands/language, `headers_for` NAV/XHR/MEDIA/API, `full_headers`) | `src/http_utils/fingerprint.py:1-8,17-47,115-149,155-177,255-373,378-488` |
| `UrlRelations` (`_host`/`_origin` incl. malformed-port → `""`, `_registrable` two-label suffixes, `_site_relation`, `_default_referer`, `is_tiktok_host`) | `src/http_utils/fingerprint.py:152,180-252` |
| `headersForClient` (X-Device-Id only NAV/XHR + TikTok host) | `src/http_utils/http_client.py:438-446` |
| `ScopedCookieJar` (.tiktok.com-scoped cookies, drop-if-unscopable) | `src/http_utils/http_client.py:120,252-255,321-352`; timeouts `(10, 30)` at `:189` |
| `TikTokSupport.readMsToken` / `MsTokenRotation` / `verifyFpValue` / `browserIdentity` / `OdinId` | `src/core/tiktok_api.py:527-576,718-752,809-834,1600-1636` (odin `:726-735`) |
| `TikTokTransport.roomInfo/checkAlive` URLs + KIND_XHR + referer | `src/core/tiktok_api.py:283-284,1024-1061,1107-1110`; verdict mapping `:64,667-685,1111-1167` |
| `CookieProfiles.parse` + device-id derivation | `src/gui/webapp/state.py:908-930,991-1019` (fingerprint/sha256 `:1007-1015`) |
| Challenge markers, retry statuses | `src/core/tiktok_api.py:64,132-149` |

## Deliberate divergences / limits (do not mistake for parity)

- **`headers_for` semantics differ by transport.** In Python the returned map
  is *overrides on curl_cffi's impersonation template*
  (`fingerprint.py:379-385`). OkHttp has no template, so on the wire the spike
  also sends OkHttp defaults (`Host`, `Accept-Encoding: gzip`, `Connection`).
  Parity is proven for the header-map output, not for wire bytes.
- **Supported Chrome majors:** Python filters by installed curl_cffi version
  (`fingerprint.py:97-113`); the Kotlin port pins the full native set
  {136,142,145,146,150,151,152}. Parity holds for the recorded fixture
  environment (curl_cffi 0.17.1); under an older curl_cffi, Python would
  offer fewer majors.
- **No retries:** Python retries 403/429/503 once (`tiktok_api.py:667-685`);
  the spike sets `retryOnConnectionFailure(false)` and never retries, to
  respect the ≤30-request probe budget. A 403 is therefore reported
  `BLOCKED` immediately where Windows might recover on retry.
- **Stream detection is a subset** of `parse_room_streams`
  (`tiktok_api.py:914-1022`): no quality parsing, no audio-only exclusion
  (`:926-928`), and no 4003110 restricted-room page fallback (`:1133-1158`;
  spike reports `OFFLINE note=restricted-4003110`).
- **`impersonate`, `http2Enabled`, `tlsVersion` fields are retained for
  parity but unused by OkHttp** — OkHttp cannot impersonate Chrome's
  TLS/JA3+HTTP/2 fingerprint. That gap is precisely S1a's open question.
- `JsonMini` is a small hand-written parser (desktop JVM has no `org.json`);
  `org.json`-based Android code could replace it, but then desktop tests
  would need the same dependency. Cookie JSON numbers/booleans are
  stringified; Python keeps native types (only matters for exotic profiles).

## Blocked / not done

- **BLOCKED-no-device:** the actual S1a gate (Conscrypt TLS, ≥95% day-long
  agreement, live `msToken` rotation, live blocked-vs-offline) — no device
  was available to this spike.
- **BLOCKED-compile-JDK (system):** `java` was absent at start and at the
  final re-check. Worked around with a portable Temurin 17.0.21.1 inside
  this spike's `.tools/` (deleted after; `.gitignore`d). Maintainer needs a
  real JDK 17+ on PATH.
- No live-room sample: all 5 tracked rooms were offline at probe time, so
  the LIVE path over OkHttp TLS is unexercised live (only unit-tested with
  synthetic payloads).

## Running it

Prereqs: JDK 17+ on PATH, network access to Maven Central + Gradle services
on first run. Java 17 is the *bytecode target*; any JDK ≥17 can build it.

```powershell
# from android/spikes/s1-okhttp/
.\run.ps1 parity      # header-parity + support tests (no network)
.\run.ps1 headers     # print default XHR header map (no network)
```

Regenerate goldens after any Python-side fingerprint change (system python,
repo code executed read-only):

```powershell
python tools\generate_golden.py
.\run.ps1 parity
```

Indicative probe (never pass cookie values as arguments; env vars only):

```powershell
$env:S1_PROBE_ENV_FILE = "$PWD\.tools\probe-env.ps1"
python tools\probe_prepare.py          # counts only on stderr
Invoke-Expression (Get-Content -Raw $env:S1_PROBE_ENV_FILE)
Remove-Item $env:S1_PROBE_ENV_FILE
.\run.ps1 probe                        # <=4 planned requests by default
python tools\windows_compare.py        # optional: same batch via Windows transport (1 request)
```

`probe_prepare.py` maps the accounts' most-used `cookie_profile` index to a
file + within-file index using `state.py`'s ordering. Manual alternative:
set `S1_COOKIE_FILE`, `S1_ROOM_IDS` (comma-separated), `S1_PROFILE_INDEX`
yourself. The JVM prints counts/verdict classes only — never cookie names or
values, device ids, tokens, usernames, or room ids.

## What a physical-device run still needs (the real S1a)

1. A physical Android device (arm64; record model + Android version + OEM —
   Conscrypt/TLS behaviour and Doze-adjacent networking are device facts,
   per §4.1/§4.4) and an Android build of this transport: drop
   `BrowserIdentity.kt`, `TikTokSupport.kt`, `TikTokTransport.kt`,
   `JsonMini.kt` (or an `org.json` replacement) into the app module verbatim
   (package rename only), with the same OkHttp version.
2. The same cookie profile imported on-device (via the app's cookie store,
   never logged), same Chrome-136 profile + derived device id as Windows.
3. A mixed live/offline creator set (must include at least several genuinely
   live rooms — this desktop run had none), polled over a full day at the
   app's real cadence, logging **verdict classes + HTTP status classes only**.
4. Contemporaneous Windows-app verdicts for the same rooms/times (the app's
   live state is the reference; the DB does not store it), agreement ≥95%.
5. Explicit exits for the other criteria: no 403/challenge storms in the log;
   followers-flow `msToken` seed→refresh exercised live (not just unit
   tests); at least one blocked/rate-limited episode shown classified
   `BLOCKED`, not `OFFLINE` (or an honest note that none occurred).
6. If it fails → S1b (curl_cffi under Chaquopy), per §6. Passing here still
   proves nothing about future TikTok changes (§6 S1a note).

## Layout

- `src/main/kotlin/spike/BrowserIdentity.kt` — `BrowserProfile` port + `UrlRelations`
- `src/main/kotlin/spike/TikTokSupport.kt` — msToken/verifyFp/browser_identity/odin subset + cookie-profile loader
- `src/main/kotlin/spike/TikTokTransport.kt` — OkHttp transport, scoped jar, verdict classifiers
- `src/main/kotlin/spike/JsonMini.kt` — minimal JSON parser (desktop+Android safe)
- `src/main/kotlin/spike/Main.kt` — desktop-only CLI glue (`headers`/`probe`, env-based)
- `src/test/kotlin/spike/HeaderParityTest.kt`, `TikTokSupportTest.kt`
- `src/test/resources/golden-headers.json` — Python-generated fixtures (45 cases)
- `tools/generate_golden.py`, `tools/probe_prepare.py`, `tools/windows_compare.py`
- `build.gradle.kts` (Kotlin 1.9.24, OkHttp 4.12.0, JUnit 5.10.2, Java 17 target),
  Gradle 8.9 wrapper (official `gradle/gradle` v8.9.0 wrapper jar/scripts;
  jar SHA-256 `498495120A03B9A6AB5D155F5DE3C8F0D986A449153702FB80FC80E134484F17`)
- `run.ps1` / `run.sh`
