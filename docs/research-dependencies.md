# Dependency API audit — pinned third-party libraries vs. current official docs

Date: 2026-12-13. Scope: every call site in `src/` of `curl_cffi`, `pywebview`,
`telethon` and `ffmpeg-python`, plus the `requests` and `pyinstaller` pins in
`pyproject.toml` (`curl_cffi>=0.12.0,<0.18; pywebview>=6,<7;
requests>=2.32.0,<3; telethon>=1.42.0,<2; ffmpeg-python>=0.2.0,<0.3;
pyinstaller>=6.22,<7`). `src/` was not modified.

Method: call sites were inventoried by searching `src/` for the import and
symbol names of each library, then each usage was checked against the current
official documentation or official source at the tagged releases inside the
pinned range. Secondary/community sources were not used for verdicts. A few
behaviours were also sanity-checked live against the locally installed
top-of-range builds (curl_cffi 0.17.1, pywebview 6.2.1, telethon 1.46.0,
ffmpeg-python 0.2.0, requests 2.34.2, pyinstaller 6.22.3); those checks are
labelled "local sanity check" and are never the sole citation.

## Summary

| Library | Pin | Top stable in range (Dec 2026) | Verdict |
|---|---|---|---|
| curl_cffi | `>=0.12.0,<0.18` | 0.17.1 | **MISMATCH (range)** — code is correct against 0.17.x, but the lower bound admits 0.12–0.16 builds that cannot impersonate several UI-offered targets. All other curl_cffi usages OK, three minor RISKY notes. |
| pywebview | `>=6,<7` | 6.2.1 | OK, with two minor RISKY items (dead `focus` call in tray restore; `icon=` is a no-op on Windows before 6.2). |
| telethon | `>=1.42.0,<2` | 1.46.0 (docs “stable” still documents 1.45.0) | OK across 1.42–1.46. The `<2` bound is load-bearing: v2 renames/removes used APIs. |
| ffmpeg-python | `>=0.2.0,<0.3` | 0.2.0 (only release ever) | OK. Single call site matches 0.2.0 exactly. Upstream has had no release since 2019-07-06, so the pin is effectively exact. |
| requests | `>=2.32.0,<3` | 2.34.2 | OK. No breaking change in 2.32–2.34 touches a used API. |
| pyinstaller | `>=6.22,<7` | 6.22.3 | OK for the spec-file APIs used; the `<7` bound guards the 6.x TOC/`_internal` layout assumptions in `build.spec`. |

The one actionable finding is the curl_cffi lower bound. The README claim
that majors 136, 142, 145, 146, 150, 151, 152 are what the installed
curl_cffi can impersonate natively is true only from 0.17.0 (row C-IMP-2
below). A default `pip install` resolves the newest allowed stable (0.17.1),
so a fresh install works; but anything that lands curl_cffi 0.12–0.16 inside
the allowed range (a lockfile, a distro package, a manual downgrade) leaves
the settings UI offering targets the TLS layer will refuse. Raising the lower
bound to `>=0.17.0` — or making the offered majors depend on the installed
version — would close it. That change is recommended here, not made.

---

## 1. curl_cffi

Official sources used: supported-targets page
([curl-cffi.readthedocs.io/en/latest/impersonate/targets.html](https://curl-cffi.readthedocs.io/en/latest/impersonate/targets.html)),
Fingerprint Updates page
([curl-cffi.readthedocs.io/en/latest/fingerprints.html](https://curl-cffi.readthedocs.io/en/latest/fingerprints.html)),
and tagged official source at
[v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/utils.py),
[v0.15.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.15.0/curl_cffi/requests/session.py),
[v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py)
(repo now lives at `lexiforest/curl_cffi`; the old `yifeikong` name redirects).

### Impersonate targets (the README claim)

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| C-IMP-1 | Majors offered/coerced to are exactly {136,142,145,146,150,151,152}; anything else coerces to 136 with a warning, so "no network fetch at session build". | `src/http_utils/fingerprint.py:44-46,207-220,264-266`; UI choices built from the same set at `src/gui/webapp/server.py:631-635` and hard-coded options at `src/gui/webapp/web/index.html:525-531`; profile builders at `src/gui/webapp/state.py:827-836`, `src/core/tiktok_recorder.py:123-134`, default at `src/core/tiktok_api.py:155-161` | Targets page notes: chrome136 added 0.11.0 (n.8), chrome142 in 0.14.0 (n.11), chrome145/146 in 0.15.0 (n.13), chrome150 in 0.16.1 (n.15), chrome151/152 in 0.17.0b1 (n.16) — [targets.html](https://curl-cffi.readthedocs.io/en/latest/impersonate/targets.html). Availability confirmed per-tag in `curl_cffi/requests/impersonate.py`: at [v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/impersonate.py) the Chrome list ends at chrome136; at [v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/impersonate.py) it includes chrome136/142/145/146/150/151/152. | **MISMATCH (pin range)** — the set is exactly right for curl_cffi ≥0.17.0, and pip normally installs 0.17.1, but the pin `>=0.12.0` also admits builds where most offered targets do not exist natively: 0.12–0.13 serve only 136 of the list; 0.14 serves 136/142; 0.15.0–0.16.0 serve 136/142/145/146; 0.16.1–0.16.3 add 150; only 0.17.0+ serves all seven. A user selecting e.g. Chrome 152 on curl_cffi 0.15 gets an `ImpersonateError` on the first TikTok request (construction succeeds; the name is only resolved per-request). The default profile (136) works on every version in range. |
| C-IMP-2 | README release-note claim: "Browser profiles are constrained to the majors the installed curl_cffi can impersonate natively (136, 142, 145, 146, 150, 151, 152)". | `README.md:386`; set defined `src/http_utils/fingerprint.py:38-46` (comment says "checked against the 0.17.0 native target list") | Same targets-page notes as C-IMP-1, plus the 0.17.0 release highlights ("Added 9 new fingerprints", curl-impersonate 2.3.0 with Chrome 151/152) — [github.com/lexiforest/curl_cffi/releases/tag/v0.17.0](https://github.com/lexiforest/curl_cffi/releases/tag/v0.17.0). The 0.16.3 notes even say a chrome152 preset "will be added later" — [releases](https://github.com/lexiforest/curl_cffi/releases). | **RISKY** — true for the installed build this was written against (0.17.x), false as a statement about the whole pinned range `>=0.12.0,<0.18`. The code hard-codes one version's target list; nothing reads the installed curl_cffi's native list (`NATIVE_IMPERSONATE_TARGETS`, see C-IMP-4) at runtime. |
| C-IMP-3 | OS story per major: 136–150 are macOS builds, 151/152 are Windows builds; UA token and `Sec-Ch-Ua-Platform` follow the target's OS. | `src/http_utils/fingerprint.py:48-76,222-226,244-249` | Official 0.17 `NATIVE_IMPERSONATE_TARGETS` list in [fingerprints.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/fingerprints.py): chrome136 macOS/Sequoia, chrome142 macOS/Tahoe, chrome145/146/150 macOS/Tahoe, chrome151 `os: Windows 10` (plus a separate `chrome151_macos`), chrome152 Windows 10 (plus `chrome152_macos`). Corroborated by the targets page ("Chrome 151 and 152 have separate Windows targets (`chrome151`, `chrome152`) and macOS targets") — [targets.html](https://curl-cffi.readthedocs.io/en/latest/impersonate/targets.html). Local sanity check on 0.17.1: template UAs were Macintosh for 136/142/145/146/150 and Windows NT for 151/152. | **OK** for 0.17.x. (For older curl_cffi the same OS assignment held for the targets that existed; the mismatch in C-IMP-1 is availability, not OS.) |
| C-IMP-4 | Code comment: a non-native target "would force a lazy fingerprint download from a third-party API at session build time, failing closed on offline installs". | `src/http_utils/fingerprint.py:38-43,201-206` | No session-build download exists in any version in range. ≤0.15.0: unknown target → C `impersonate()` returns non-zero → `ImpersonateError` at first request — [utils.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/utils.py). ≥0.15.1b1: non-native names fall back to `FingerprintManager.load_fingerprints()`, which reads a *local* `fingerprints.json` (populated only by an explicit `curl-cffi update` against api.impersonate.pro) and otherwise raises `ImpersonateError` — [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py), [fingerprints.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/fingerprints.py), [Fingerprints docs](https://curl-cffi.readthedocs.io/en/latest/fingerprints.html). | **MISMATCH (comment only)** — the coercion is still the right defence (it avoids a guaranteed `ImpersonateError`), but the mechanism described (lazy download at session build) does not exist; failure is at first request, and on ≥0.15.1b a previously downloaded local fingerprint file could even make a non-native name work. |
| C-IMP-5 | A pinned `impersonate=` is honoured verbatim when its major matches the profile version; OS is derived from the major only. | `src/http_utils/fingerprint.py:233-236,254-261` | `chrome151_macos`/`chrome152_macos` are distinct macOS targets in [fingerprints.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/fingerprints.py); `_target_major` strips at `_`, so `chrome151_macos` would be accepted for version 151 while `_CHROME_OS["151"]` forces a Windows UA — a macOS handshake with a Windows UA. | **RISKY (latent)** — unreachable today: every in-repo caller passes plain `chrome{version}` (`state.py:833`, `tiktok_recorder.py:130`, `tiktok_api.py:158`) and no `_macos` string exists in `src/`. Flagged because the class's stated invariant ("UA, hints and target always agree") has this one hole. |

### Session construction and request kwargs

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| C-SES-1 | `Session(impersonate=…, timeout=…, http_version="v1", curl_options={…})` are all supported constructor kwargs across the range. | `src/http_utils/http_client.py:301-319` (import at :303) | `BaseSession.__init__` carries `impersonate`, `timeout`, `http_version` and `curl_options` in [session.py@v0.15.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.15.0/curl_cffi/requests/session.py) and the same parameters exist at v0.12.0/v0.13.0/v0.14.0/v0.16.1/v0.17.0 (checked per-tag). `curl_options` is applied last in `set_curl_options` in both eras — [utils.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/utils.py), [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py). | **OK** |
| C-SES-2 | `http_version="v1"` pins HTTP/1.1 when the user disables http2. | `src/http_utils/http_client.py:309-310`; `Priority: u=0, i` is still added to navigation headers regardless at `src/http_utils/fingerprint.py:370` | `"v1"` is a documented `HttpVersionLiteral` mapping to `V1_1` in [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py); upstream tests exercise `impersonate` + `http_version="v1"`/`V1_1` at both ends of the range — [test_impersonate.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/tests/unittest/test_impersonate.py). Internally the application point moved from after impersonation (≤0.14, comment "will change this to http2") to before it (≥0.15) between those files. Upstream issue #785 (template `priority` header leaking onto HTTP/1.1) was closed as fixed in the curl-impersonate header set — [github.com/lexiforest/curl_cffi/issues/785](https://github.com/lexiforest/curl_cffi/issues/785). | **OK with one RISKY corner** — the pin itself works on all versions in range. But with http2 disabled, the code's own navigation `Priority` header (fingerprint.py:370) is sent on HTTP/1.1, which real Chrome never does — the exact divergence #785 fixed for the *template* headers does not cover this explicit header. Minor fingerprint tell, only in the http2-off + navigation case. |
| C-SES-3 | `curl_options={CurlOpt.SSLVERSION: CurlSslVersion.TLSv1_2/TLSv1_3}` implements the profile's `tls_version` choice ("1.2"/"1.3"). | `src/http_utils/http_client.py:312-317`; choices at `src/gui/webapp/server.py:636` | `CurlOpt`/`CurlSslVersion` are top-level exports in both eras — [__init__.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/__init__.py), [__init__.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/__init__.py); enum values identical. libcurl semantics: a plain `CURL_SSLVERSION_TLSv1_2` means "TLSv1.2 **or later**" (a floor; the max needs a `MAX_` macro) — [curl.se/libcurl/c/CURLOPT_SSLVERSION.html](https://curl.se/libcurl/c/CURLOPT_SSLVERSION.html). Upstream's own code writes `tls_version \| MAX_DEFAULT`, i.e. the same floor meaning — [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py). | **OK as a floor, RISKY as named** — "1.2" does not pin TLS 1.2 exactly; it sets a minimum of 1.2 with 1.3 still allowed (which is also what the impersonated Chrome profile negotiates). Only reachable when a user explicitly picks 1.2/1.3; default `"auto"` leaves the fingerprint untouched. |
| C-SES-4 | One `default_timeout` tuple `(10, 30)` is passed to both the curl_cffi session and the requests sessions, giving the same behaviour. | `src/http_utils/http_client.py:189,232,235,305-308`; per-request tuples reach the curl session via `src/core/tiktok_api.py:622` (`**kwargs`) | requests: tuple is `(connect, read)` — [requests API docs](https://requests.readthedocs.io/en/latest/api/). curl_cffi: tuple is implemented as `CONNECTTIMEOUT_MS=connect` plus `TIMEOUT_MS=connect+read` (total = sum) in [utils.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/utils.py) and identically in [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py). | **RISKY (semantic drift, pre-existing)** — same tuple, different meaning: the curl session's overall deadline is 40 s where the requests sessions get a 30 s read timeout. No API break in range; just a quieter inconsistency than the "one timeout" comment at `http_client.py:189-193` implies. |
| C-SES-5 | Suppressing template headers via `session.headers[key] = None` removes them from impersonated requests. | `src/http_utils/http_client.py:246-250` | curl_cffi header serialisation emits `Key:` (disable) for `None` values in both eras — [utils.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/utils.py), [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py). Local sanity check on 0.17.1 against a local HTTP server: with the two `None` assignments, `Upgrade-Insecure-Requests`/`Sec-Fetch-User` were absent; without them, present. | **OK** |
| C-SES-6 | `session.cookies.set(name, value, domain=".tiktok.com", path="/")` scopes cookies on both session types. | `src/http_utils/http_client.py:337-342` (applied to curl and requests sessions at :254-255); separate requests-only jar at `src/gui/webapp/stream.py:372` | curl_cffi `Cookies.set(self, name, value, domain="", path="/", secure=False)` — [cookies.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/cookies.py). requests `RequestsCookieJar.set` accepts the same `domain`/`path` kwargs — [requests API docs](https://requests.readthedocs.io/en/latest/api/). | **OK** |
| C-SES-7 | Proxying by mutating `session.proxies.update({"http": …, "https": …})` after construction works for both session types. | `src/http_utils/http_client.py:273,431`; `src/core/tiktok_api.py:336`; `src/gui/webapp/stream.py:367` | curl_cffi keeps `self.proxies` as a plain dict re-read per request ([session.py@v0.15.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.15.0/curl_cffi/requests/session.py)); requests documents `Session.proxies` as that same dict shape — [requests API docs](https://requests.readthedocs.io/en/latest/api/). Per-request `proxies=`/`proxy=` kwargs also exist throughout the range in `set_curl_options`. | **OK** (the newer `proxy=` spelling is preferred upstream, but `proxies=` was never removed in range). |
| C-SES-8 | Exception names read defensively (`InvalidURL`, `InvalidSchema`, `MissingSchema`, `InvalidHeader`, `ImpersonateError`, `SessionClosed`, `RequestException`) exist in `curl_cffi.requests.exceptions`. | `src/http_utils/http_client.py:43,48-65,98-102` | All seven names exist with the same hierarchy at [exceptions.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/exceptions.py) and [exceptions.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/exceptions.py); the code additionally `getattr`-guards each name and filters by `isinstance(cls, type)`. `ImpersonateError` in the non-transient set is defined upstream as "The impersonate config was wrong or impersonate failed" — same files. | **OK** |
| C-SES-9 | `Session.get(url, headers=…, allow_redirects=False, …)` and the response attributes used (`status_code`, `headers`, `text`, `json()`, `raise_for_status()`, `close()`, `cookies.get`) match the curl_cffi response object. Streaming (`stream=True`, `iter_content`) is only ever used on the plain requests sessions, never on the curl session. | `src/core/tiktok_api.py:622` (curl `get`), response use at :787-804,809-810,991,1015,1208,1254,1322,1451-1453; requests-stream use at :1164-1178,1717-1724 via `_http_client_stream` (:297-300) | curl_cffi builds `Response` objects with `status_code`, `headers`, `cookies` etc. mirroring requests ([session.py@v0.15.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.15.0/curl_cffi/requests/session.py)); 0.17.0 fixed `Response.json()` kwargs handling, which this code does not rely on either way — [v0.17.0 release notes](https://github.com/lexiforest/curl_cffi/releases/tag/v0.17.0). `allow_redirects` maps to `FOLLOWLOCATION` in [utils.py@v0.12.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.12.0/curl_cffi/requests/utils.py) and [utils.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/utils.py). | **OK**. Note 0.17.1's "read streamed responses on demand" change ([releases](https://github.com/lexiforest/curl_cffi/releases)) does not affect this code because the curl session is never used with `stream=True`. |
| C-SES-10 | `session.close()` on the curl session, including after `invalidate_sessions()` rebuilds. | `src/http_utils/http_client.py:496` (`close`), :292-299 (invalidate) | `Session.close()` exists throughout ([session.py@v0.15.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.15.0/curl_cffi/requests/session.py)); calling it on an already-closed session is guarded by the code's own `_closed` flag at `http_client.py:482-496`. | **OK** |
| C-SES-11 | Upper bound `<0.18`: what breaks first above it? | `pyproject.toml:20` | Within the range, 0.17.1 (current top stable) only *adds* chrome154/firefox160 and streaming/copy fixes ([releases](https://github.com/lexiforest/curl_cffi/releases)); `BrowserType` carries a "TODO: remove in version 1.x" note in upstream source ([impersonate.py@v0.17.0](https://raw.githubusercontent.com/lexiforest/curl_cffi/v0.17.0/curl_cffi/requests/impersonate.py)), and the Fingerprint-object path already coexists with string targets. Nothing in 0.17.x deprecates any symbol this code uses. | **RISKY (forward-looking only)** — no break is visible inside `<0.18`; the bound is prudent because upstream is actively restructuring fingerprints (0.15.1b+) and a future 0.18/1.x could drop string targets or `default_headers` template behaviour that `headers_for()` depends on. |

---

## 2. pywebview (`>=6,<7`)

Official sources: [usage guide](https://pywebview.flowrl.com/guide/usage.html),
[web engine guide](https://pywebview.flowrl.com/guide/web_engine.html),
[6.0 release notes](https://github.com/r0x0r/pywebview/releases/tag/6.0),
[CHANGELOG.md@6.2.1](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/docs/CHANGELOG.md),
and tagged source [`webview/__init__.py@6.0`](https://raw.githubusercontent.com/r0x0r/pywebview/6.0/webview/__init__.py) /
[`@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/__init__.py),
[`window.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/window.py),
[`event.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/event.py),
[`platforms/winforms.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/platforms/winforms.py),
[`platforms/edgechromium.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/platforms/edgechromium.py).
All uses are in `src/gui/webapp/launcher.py` plus PyInstaller packaging
(`build.spec:33,97-107,214-216`).

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| P-1 | `webview.create_window(title, url, width=, height=, min_size=, background_color=, resizable=)` matches the 6.x signature. | `src/gui/webapp/launcher.py:539-547` | `create_window` signature and docstring are the same for every used parameter in [`__init__.py@6.0`](https://raw.githubusercontent.com/r0x0r/pywebview/6.0/webview/__init__.py) and [`__init__.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/__init__.py) (defaults 800×600, `min_size (200,100)`, `background_color` validated as a hex triplet — `"#101827"` passes). | **OK** |
| P-2 | `webview.start(gui="edgechromium", …)` forces the WebView2 backend and blocks until the last window is destroyed; it must run on the main thread. | `src/gui/webapp/launcher.py:581-585` (tray installed before, :575-576) | `gui` allowed values include `edgechromium` in the `start()` docstring ([`__init__.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/__init__.py)); renderer table lists Windows `edgechromium` → Chromium/WebView2 — [web_engine guide](https://pywebview.flowrl.com/guide/web_engine.html), which also states the Windows order is `edgechromium` then `mshtml`, so forcing it prevents the silent IE fallback the code comment cites. "starts a GUI loop and blocks … until the last window is destroyed" — [usage guide](https://pywebview.flowrl.com/guide/usage.html); `start()` raises `WebViewException` off the main thread and with no windows ([`__init__.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/__init__.py)). | **OK** |
| P-3 | `window.events.closing += handler` where returning `False` cancels the close (hide-to-tray) and returning `True` lets it proceed (tray Quit). | `src/gui/webapp/launcher.py:555-573` | Events are subscribed with `+=` — [usage guide](https://pywebview.flowrl.com/guide/usage.html). Implementation: `Event.set()` returns True if any handler returned `False` ([`event.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/event.py)); the WinForms backend maps that to `args.Cancel = True` in `on_closing` ([`winforms.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/platforms/winforms.py)). `closing` is created with `should_lock=True`, so the handler runs synchronously on the GUI thread — matching the code's delayed-hide thread. | **OK** |
| P-4 | `window.hide()`, `window.show()`, `window.restore()`, `window.destroy()` exist with those meanings. | `hide` `launcher.py:565`; `restore`/`show` :359-360; `destroy` :384 | All four are documented `Window` methods — [usage guide](https://pywebview.flowrl.com/guide/usage.html) ("`window.hide()`: Hides the window", "`window.restore()`: Restores the window if it is minimized or maximized", "`window.destroy()`: Closes the window") and implemented in [`window.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/window.py). The tray path calls `restore()` then `show()`, which covers both minimized and hidden states. | **OK** |
| P-5 | Tray restore tries `getattr(w, "focus", None) or getattr(w, "activate", None)` then calls it if callable. | `src/gui/webapp/launcher.py:361-364` | In pywebview 6.x `Window.focus` is a plain **bool** attribute copied from the `create_window(focus=…)` flag (`self.focus = focus`), not a method, and there is no `activate` method — [`window.py@6.0`](https://raw.githubusercontent.com/r0x0r/pywebview/6.0/webview/window.py) and [`window.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/window.py) (both checked). | **RISKY (dead code, harmless)** — `w.focus` is `True`, so the `or` short-circuits, `callable(True)` is False, and the focus attempt silently does nothing; `show()` still restores the window. No crash risk, but the intended "raise/activate" step never runs. |
| P-6 | `webview.start(storage_path=…)` pins WebView2's user-data folder outside `%TEMP%` even though private mode is left at its default. | `src/gui/webapp/launcher.py:578-585` (comment at :578-580) | `storage_path` in private mode has been supported since 4.0.2 ("can now be set in private mode") — [CHANGELOG](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/docs/CHANGELOG.md). In 6.x WinForms `init_storage()` uses `storage_path` whenever it is set, falling back to `tempfile.TemporaryDirectory().name` only when neither non-private nor a path is given ([`winforms.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/platforms/winforms.py)); EdgeChromium then sets `props.UserDataFolder = cache_dir` ([`edgechromium.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/platforms/edgechromium.py)). The code comment is accurate. `private_mode` still defaults to `True`, so WebView2 runs with `IsInPrivateModeEnabled` set — persistence semantics are WebView2's, unchanged in 6.x. | **OK** |
| P-7 | `webview.start(icon=_app_icon())` sets the window icon on the Windows backend. | `src/gui/webapp/launcher.py:581-585` (`_app_icon()` at :226-239) | The `start()` docstring still says icon is "Supported only on GTK/QT" ([`__init__.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/__init__.py)), but the 6.2 changelog adds "`Winforms` Icon support" ([#1755](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/docs/CHANGELOG.md)) and 6.2.1's WinForms form applies `_state['icon']` to `self.Icon` when the file exists ([`winforms.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/platforms/winforms.py)). In 6.0/6.1 the value is stored but unused on Windows. | **RISKY (version-dependent, harmless)** — no-op on 6.0–6.1, works on 6.2+. Since pip resolves 6.2.1 today, the shipped behaviour is the working one; the docstring lagging the backend is an upstream discrepancy, not a code bug. |
| P-8 | Nothing uses the APIs that 6.0 broke/removed (`SAVE_DIALOG`/`OPEN_DIALOG`/`FOLDER_DIALOG` constants, `window.get_element(s)`, `DRAG_REGION_SELECTOR`). | whole `src/` (searched; also no `js_api`/`expose`/`evaluate_js`) | 6.0 lists those three as BREAKING removals/deprecations — [6.0 release notes](https://github.com/r0x0r/pywebview/releases/tag/6.0). The deprecated constants still exist as warning shims in 6.2.1 ([`__init__.py@6.2.1`](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/webview/__init__.py)), but the code uses none of them. 6.1/6.2 changelogs add features only for the APIs used here — [CHANGELOG](https://raw.githubusercontent.com/r0x0r/pywebview/6.2.1/docs/CHANGELOG.md). | **OK** — moving from 5.x-era habits to 6.x required no changes at these call sites. |
| P-9 | PyInstaller packaging: force-include the WinForms backend, exclude the other platforms and pywebview's own hook. | `build.spec:33,38-45,97-107,214-216` | `webview.platforms.winforms` exists in 6.x (fetched above); `collect_all("webview")` is the documented way to bundle pywebview's interop DLLs — see P-2/P-6 sources. Excluding `webview.__pyinstaller` is consistent with doing collection manually in the spec. | **OK** within `>=6,<7` (see also §6). |

---

## 3. telethon (`>=1.42.0,<2`)

Official sources: [stable docs (1.45.0)](https://docs.telethon.dev/en/stable/modules/client.html),
[stable changelog](https://docs.telethon.dev/en/stable/misc/changelog.html),
[v2 migration guide](https://docs.telethon.dev/en/v2/developing/migration-guide.html),
and tagged source — GitHub mirror
[uploads.py@v1.42.0](https://raw.githubusercontent.com/LonamiWebs/Telethon/v1.42.0/telethon/client/uploads.py)
(the project moved hosting after 1.42; later tags are on Codeberg, e.g.
[uploads.py@v1.46.0](https://codeberg.org/Lonami/Telethon/raw/tag/v1.46.0/telethon/client/uploads.py)).
All uses are in `src/upload/telegram.py`.

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| T-1 | `TelegramClient(session_path, api_id=…, api_hash=…)` with a string session path ending in `.session`. | `src/upload/telegram.py:9,153-159` (path built at :97-137) | Constructor signature `TelegramClient(session: str \| Path \| Session, api_id, api_hash, *, …)` — [client docs](https://docs.telethon.dev/en/stable/modules/client.html); `api_id` is documented as `int \| str`. `SQLiteSession` appends `.session` only when missing, so a pre-suffixed path is not double-suffixed — [sqlite.py@v1.45.0](https://codeberg.org/Lonami/Telethon/raw/tag/v1.45.0/telethon/sessions/sqlite.py). The per-attempt copy + `-journal/-wal/-shm` cleanup (:30-48) matches the single-SQLite-file session model. | **OK** |
| T-2 | `await client.connect()`, `await client.is_user_authorized()`, `await client.disconnect()` used in that order, with the client constructed outside any event loop and driven by a fresh `asyncio.run`. | `src/upload/telegram.py:179,181,239,248` | `connect()`/`disconnect()` are the documented coroutines ([client docs](https://docs.telethon.dev/en/stable/modules/client.html)); `is_user_authorized() → bool` likewise. The constructor's `loop` argument is explicitly documented "This argument is ignored", and the client binds its loop at connect time (`self._loop = helpers.get_running_loop()` on first connect, with a loop-change guard) — [telegrambaseclient.py@v1.45.0](https://codeberg.org/Lonami/Telethon/raw/tag/v1.45.0/telethon/client/telegrambaseclient.py). Constructing sync and connecting inside `asyncio.run` is therefore supported; local sanity check on 1.46.0/Python 3.15 confirmed construction outside a loop. | **OK** |
| T-3 | `me = await client.get_me()` then `me.premium` decides the size limit. | `src/upload/telegram.py:192-198` | `get_me()` returns the logged-in `types.User` (or `None` if not logged in) — [client docs](https://docs.telethon.dev/en/stable/modules/client.html). The code only reaches it after `is_user_authorized()` returned True (:181-190), so the `None` case is excluded in practice; `premium` is a standard bool flag on `User`. Any exception is caught by the upload wrapper and reported as failure (:234-235). | **OK** |
| T-4 | `send_file(entity=…, file=…, caption=…, parse_mode="html", force_document=True)`. | `src/upload/telegram.py:218-229` | Signature identical for the used kwargs at [uploads.py@v1.42.0](https://raw.githubusercontent.com/LonamiWebs/Telethon/v1.42.0/telethon/client/uploads.py), [v1.45.0](https://codeberg.org/Lonami/Telethon/raw/tag/v1.45.0/telethon/client/uploads.py) and [v1.46.0](https://codeberg.org/Lonami/Telethon/raw/tag/v1.46.0/telethon/client/uploads.py): `entity`, `file`, keyword-only `caption`, `force_document`, `parse_mode`. The only change in range is `parse_mode`'s annotation widening to `Optional[str]` (1.45) — `"html"` is valid throughout ([client docs](https://docs.telethon.dev/en/stable/modules/client.html)). The 1.42–1.46 changelog entries contain no breaking change to these methods ([changelog](https://docs.telethon.dev/en/stable/misc/changelog.html)). | **OK** across the whole pin |
| T-5 | The client is never driven through the interactive `start()` (which would block on a daemon worker thread). | `src/upload/telegram.py:182-190` (comment), :176-248 | Upstream documents `start()` as interactive (prompts for phone/code/password) and `connect()` + manual authorisation checks as the non-interactive path — [client docs](https://docs.telethon.dev/en/stable/modules/client.html). The code's approach is the documented one. | **OK** |
| T-6 | Upper bound `<2` is necessary. | `pyproject.toml:18` | v2 is a self-described "complete reboot" with "no plans to provide bridge methods": `TelegramClient` → `Client`, `is_user_authorized()` → `is_authorized()`, `parse_mode=` replaced by `text=`/`markdown=`/`html=` (and `caption` parameters in `send_file`), `start()` removed — [v2 migration guide](https://docs.telethon.dev/en/v2/developing/migration-guide.html). Every one of those touches a call site above. | **OK / bound is load-bearing** — relaxing `<2` breaks this file immediately; as pinned (1.x only) there is no deprecated-or-removed API in use. |

---

## 4. ffmpeg-python (`>=0.2.0,<0.3`)

Official sources: [kkroening/ffmpeg-python](https://github.com/kkroening/ffmpeg-python)
(README/API), tagged 0.2.0 source
([_run.py@0.2.0](https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/ffmpeg/_run.py),
[_utils.py@0.2.0](https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/ffmpeg/_utils.py),
[_ffmpeg.py@0.2.0](https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/ffmpeg/_ffmpeg.py)),
and [PyPI project page](https://pypi.org/project/ffmpeg-python/).
The only call site in `src/` is `src/utils/video_management.py` — note that
`src/utils/ffmpeg.py` is an internal binary-locator module, not this library;
the only `import ffmpeg` of the third-party package is at
`video_management.py:6`.

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| F-1 | `ffmpeg.input(file).output(output_file, **output_args).get_args()` builds the argv. | `src/utils/video_management.py:121-124` | Fluent `input().output()` and `stream.get_args()` are the documented API, including the FAQ "You can run `stream.get_args()` before `stream.run()`" — [README](https://github.com/kkroening/ffmpeg-python). `get_args` is defined in [_run.py@0.2.0](https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/ffmpeg/_run.py); the code then runs the argv itself via `subprocess` with its own timeout/status handling (:125-132), which that FAQ pattern supports. | **OK** |
| F-2 | `"y": None` in the output kwargs emits a bare `-y`. | `src/utils/video_management.py:103-108` (comment at :106) | `convert_kwargs_to_cmd_line_args` appends `-{k}` and adds the value only `if v is not None` — [_utils.py@0.2.0](https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/ffmpeg/_utils.py). (The idiomatic `overwrite_output()`/`get_args(overwrite_output=True)` appends `-y` at the very end instead — same ffmpeg meaning; the kwargs form puts it with the other output options, still before the output filename, which ffmpeg accepts.) Local sanity check on 0.2.0 reproduced `['-c','copy','-movflags','+faststart','-y', …]`. | **OK** — the comment at :106 is literally correct for 0.2.0. |
| F-3 | Stream-specifier kwargs (`"c:v"`, `"c:a"`, `"b:v"`) and plain options (`c`, `movflags`, `preset`, `crf`) pass through verbatim. | `src/utils/video_management.py:104-117` | "Arguments with special names such as `-qscale:v` … can be specified as a keyword-args dictionary" — [README](https://github.com/kkroening/ffmpeg-python); `output()` forwards kwargs verbatim apart from `f`/`format`, `video_bitrate`, `audio_bitrate`, `video_size` specials — [_ffmpeg.py@0.2.0](https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/ffmpeg/_ffmpeg.py). One nuance: 0.2.0's converter iterates `sorted(kwargs)`, so argv order is alphabetical regardless of dict order — irrelevant to ffmpeg. | **OK** |
| F-4 | Pin `>=0.2.0,<0.3` equals "the current release". | `pyproject.toml:17` | PyPI shows 0.2.0 (2019-07-06) as the only release in the 0.2 line and the latest release overall — [pypi.org/project/ffmpeg-python](https://pypi.org/project/ffmpeg-python/). Master-branch source has since gained iterable-value handling in the converter, which this code's scalar/`None` values do not exercise. | **OK, with maintenance risk noted** — usage matches the only version that exists; the risk is upstream abandonment (no release in 7+ years), not API drift. Verified working on the installed 0.2.0 under Python 3.15 (local sanity check). If a 0.3 ever appears, `<0.3` correctly holds it back until F-1..F-3 are re-checked. |

---

## 5. requests (`>=2.32.0,<3`)

Official sources: [requests API docs](https://requests.readthedocs.io/en/latest/api/),
[HISTORY.md@main](https://raw.githubusercontent.com/psf/requests/main/HISTORY.md).

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| R-1 | Module-level `requests.get(url, timeout=…, headers=…, proxies=…, stream=…)` and `requests.post(url, json=…, timeout=…, allow_redirects=False, stream=True)`. | `src/http_utils/http_client.py:364-366`; `src/gui/webapp/updater.py:116-123`; `src/utils/notifier.py:135-141` (lazy module at :27-40); `src/gui/webapp/state.py:103-117` (lazy import at :95) | All of `timeout` (float or `(connect, read)` tuple), `allow_redirects`, `proxies`, `stream`, `json`, `headers` are documented parameters of `request()`/`get()`/`post()` — [requests API docs](https://requests.readthedocs.io/en/latest/api/). `proxies=None` (state.py:98,106) is the documented "no override" value. | **OK** |
| R-2 | `_TimedSession(requests.Session)` injecting a default `timeout` in `request()`; sessions used via `.headers.update`, `.proxies.update`, `.cookies.set(domain=, path=)`, `.close()`. | `src/http_utils/http_client.py:147-164,232,235`; `src/gui/webapp/stream.py:361-372,488-515`; `src/core/tiktok_api.py:326-336` (fallback plain `Session()` only if the timed session is unavailable) | `Session.request(method, url, params=…, timeout=…, allow_redirects=…, proxies=…, stream=…, …)` signature and the mutable `headers`/`proxies`/`cookies` session attributes are documented — [requests API docs](https://requests.readthedocs.io/en/latest/api/). Subclassing `Session` and overriding `request()` to `setdefault("timeout", …)` is compatible with that signature; there is indeed no `Session.timeout` attribute, as the code comment at `http_client.py:148-152` states. | **OK** |
| R-3 | Exception names used for classification (`RequestException`, `InvalidURL`, `InvalidSchema`, `MissingSchema`, `InvalidHeader`, `URLRequired`, `TooManyRedirects`, `HTTPError`, `RetryError`) exist across 2.32–2.34. | `src/http_utils/http_client.py:51-56,86`; `src/gui/recorder_service.py:226-238`; `src/gui/webapp/updater.py:149`; `src/core/tiktok_recorder.py:8`; `src/core/tiktok_api.py:140` | All are documented exception classes in the 2.34-era API — [requests API docs](https://requests.readthedocs.io/en/latest/api/). The code reads them via `getattr(..., None)` filtering at `http_client.py:48-65` and `recorder_service.py:233-238`, so even a renamed member would degrade instead of crashing. | **OK** |
| R-4 | Nothing in 2.32.0→2.34.2 breaks the used surface. | all of the above | HISTORY: 2.32.2 deprecates `HTTPAdapter.get_connection` in favour of `get_connection_with_tls_context` (custom adapters only — this code installs none); 2.32.5 reverts 2.32.0's SSLContext caching; 2.33 drops Python 3.9 (repo requires ≥3.11, `pyproject.toml:12`); 2.34 is inline-types only. No `Session`/`request` signature or exception-hierarchy change — [HISTORY.md](https://raw.githubusercontent.com/psf/requests/main/HISTORY.md). `Response.iter_content`/`raise_for_status`/`close` uses at `tiktok_api.py:1174,1723-1724`, `stream.py:682-683,780,880-881`, `state.py:123` are likewise unchanged. | **OK** |
| R-5 | Upper bound `<3`. | `pyproject.toml:21` | No 3.x exists; requests' own history shows long-deprecated `requests.utils` helpers slated for removal "in 3.0", none of which this code uses. | **OK** — bound is precautionary, nothing used is known to break at 3.0. |

## 6. pyinstaller (`>=6.22,<7`, build-time only)

Official source: [PyInstaller spec-file docs (stable)](https://pyinstaller.org/en/stable/spec-files.html).
Uses: `build.spec` (`collect_all` :12/:97-101, `Analysis` :197-220, `PYZ` :227,
`EXE` :229-249, `COLLECT` :251-259) and `scripts/build.bat:113`
(`-m PyInstaller --noconfirm --clean build.spec`).

| # | Claim | Code | Source | Verdict |
|---|---|---|---|---|
| B-1 | The four spec classes and their roles match the ≥6.22 spec format. | `build.spec:197-259` | Spec files are executable Python built from `Analysis`/`PYZ`/`EXE`/`COLLECT` exactly as used here — [spec-files docs](https://pyinstaller.org/en/stable/spec-files.html). | **OK** |
| B-2 | `--noconfirm`/`--clean` remain effective when building from a spec file. | `scripts/build.bat:113` | Both are in the documented short list of command-line options that still take effect with a spec file — [spec-files docs](https://pyinstaller.org/en/stable/spec-files.html). | **OK** |
| B-3 | `tidy_data_files()`/`tidy_binaries()` assume PyInstaller-6 TOC tuples are `(dest, source, typecode)` (dest first), unlike spec *input* tuples which are `(source, dest)` — and onedir puts `binaries += (path, ".")` into `_internal` under PyInstaller 6. | `build.spec:57-92,150-151,178-186` | The input-tuple order `(source, folder)` is documented — [spec-files docs](https://pyinstaller.org/en/stable/spec-files.html); TOC entries produced during analysis are a different, internal representation, which is what `collect_all` returns and what the code's comment (:60-61) describes for 6.x. | **OK within the pin** — this is precisely the kind of internal-layout assumption a `<7` bound exists to guard; nothing in 6.22.x contradicts it, and a 7.x rework would need `tidy_*` revisited first. |

---

## Bottom line

1. **Fix the curl_cffi lower bound or make offerings version-aware** (C-IMP-1/2):
   the offered set {136,142,145,146,150,151,152} and their OS assignments are
   correct for 0.17.x, but `>=0.12.0` admits five minor versions that cannot
   serve most of that set (`ImpersonateError` on first use). Default profile
   136 is safe everywhere in range.
2. Everything else is **OK against current official docs for the pinned
   ranges**, including the subtle bits the code comments call out
   (bare `-y` in ffmpeg-python, `headers[key] = None` suppression and
   `storage_path`-in-private-mode in pywebview 6, `events.closing` returning
   `False`, Telethon's ignored `loop` argument).
3. Minor RISKY items worth a comment-level tidy (no behaviour change needed):
   the fingerprint-download explanation (C-IMP-4), the `_macos`-suffix hole
   (C-IMP-5), `tls_version` being a floor not a pin (C-SES-3), the curl
   timeout-tuple sum (C-SES-4), nav `Priority` on HTTP/1.1 when http2 is off
   (C-SES-2), the dead tray `focus` call (P-5), and `icon=` being a no-op
   below pywebview 6.2 (P-7).

### Sources (primary only)

- curl_cffi: https://curl-cffi.readthedocs.io/en/latest/impersonate/targets.html ·
  https://curl-cffi.readthedocs.io/en/latest/fingerprints.html ·
  https://github.com/lexiforest/curl_cffi/releases ·
  tagged source under https://github.com/lexiforest/curl_cffi (v0.12.0, v0.15.0, v0.17.0) ·
  https://github.com/lexiforest/curl_cffi/issues/785 ·
  https://curl.se/libcurl/c/CURLOPT_SSLVERSION.html
- pywebview: https://pywebview.flowrl.com/guide/usage.html ·
  https://pywebview.flowrl.com/guide/web_engine.html ·
  https://github.com/r0x0r/pywebview/releases/tag/6.0 ·
  tagged source under https://github.com/r0x0r/pywebview (6.0, 6.2.1)
- Telethon: https://docs.telethon.dev/en/stable/modules/client.html ·
  https://docs.telethon.dev/en/stable/misc/changelog.html ·
  https://docs.telethon.dev/en/v2/developing/migration-guide.html ·
  https://codeberg.org/Lonami/Telethon (v1.45.0, v1.46.0 tags) ·
  https://raw.githubusercontent.com/LonamiWebs/Telethon/v1.42.0/telethon/client/uploads.py
- ffmpeg-python: https://github.com/kkroening/ffmpeg-python ·
  https://pypi.org/project/ffmpeg-python/ ·
  tagged source at https://raw.githubusercontent.com/kkroening/ffmpeg-python/0.2.0/
- requests: https://requests.readthedocs.io/en/latest/api/ ·
  https://raw.githubusercontent.com/psf/requests/main/HISTORY.md
- PyInstaller: https://pyinstaller.org/en/stable/spec-files.html
