# X (Twitter) broadcast recorder — implementation plan

**Status:** implemented on `testing` (2026-12-20) · **Date:** 2026-12-20 · **Owner:** to be assigned

**Decisions confirmed with requester**
- Build against `main` (`8dde6a4`, v8.2.7). The `testing` branch (`dd38235`, v8.0.0) is a **strict ancestor** of main, 28 commits behind, with no divergence — so "port to testing" is a fast-forward, not a backport (see §8).
- Deliverable: this document first; implementation only after approval.
- UX: **both** a detected-source decision sheet when an X link is pasted **and** a persistent platform switcher in the header.

---

## 1. Goal and non-goals

### Goal
Let a user paste an X broadcast link such as `https://x.com/i/broadcasts/2OdNAVkpXVVQjq`, resolve it to its HLS playback URL, preview it, and record it locally through the existing MP4 pipeline. Crucially, make the *choice* explicit and pleasant: **record this broadcast**, **switch to another platform**, or **go back to TikTok** — with no dead ends and no surprise account creation.

### Non-goals (v1)
- No X login, cookies, guest tokens, or authenticated GraphQL endpoints.
- No recording of X Spaces (audio-only) — video broadcasts only.
- No broadcasting/ingesting *to* X; this is capture only.
- No third-party resolver service (fxtwitter, Apify, etc.).
- No changes to trim, optimize, repair, retention, or telemetry payloads beyond a platform label.

---

## 2. Verified technical findings

Both public, unauthenticated REST endpoints work from this machine with a plain `User-Agent` and no cookies. Verified against the exact broadcast in the request:

| Step | Request | Result for `2OdNAVkpXVVQjq` |
|---|---|---|
| 1. Broadcast metadata | `GET https://api.x.com/1.1/broadcasts/show.json?ids=<id>&include_events=true` | `media_key: 28_2134398803780505600`, `state: RUNNING`, `available_for_replay: true`, `total_watching: "3032"`, `twitter_user_id`, `tweet_id`, tokenized `image_url` |
| 2. Playback | `GET https://api.x.com/1.1/live_video_stream/status/<media_key>` | `source.noRedirectPlaybackUrl`: `https://prod-fastly-p.video.pscp.tv/Transcoding/v1/hls/.../master_dynamic_delta.m3u8?type=live`, `source.status: LIVE_PUBLIC`, `streamType: HLS` |

**Critical semantics:** an *ended* broadcast still returns `status: LIVE_PUBLIC` from step 2, but with a `...?type=replay` URL. Liveness therefore comes from **step 1's `state`** (`RUNNING` = live; `ENDED` = replay; `NOT_STARTED` = upcoming), never from step 2 alone. Verified with ended broadcast `1RDGlAzQqqEJL`: `state: ENDED`, `available_for_replay: true`, yet step 2 still reports `LIVE_PUBLIC`.

**Other constraints discovered:**
- `GET /1.1/users/show.json?user_id=…` returns **403** without auth → do **not** attempt to resolve a public handle. Identity for X accounts is the broadcast ID; display the title/ID instead.
- `proxsee.pscp.tv/api/v2/accessVideoPublic` returned 404 in testing → use the `api.x.com` path above, not proxsee.
- HLS and thumbnail URLs carry expiring signed tokens → re-resolve freshly before each recording and before each preview; never persist the playback URL as account state.
- The master playlist was fetched directly with **no cookies, Referer, or custom headers** and returned HTTP 200. Its variants are **root-relative** (`/b/Transcoding/...`), which the existing `rewritePlaylist` (`internal/stream/hls.go:65-91`) already resolves against the final URL. So neither authenticated headers nor proxy changes are needed for public broadcasts in v1.
- Media host is `*.video.pscp.tv`; the existing allowlist check (`internal/stream/allowed.go:105-150`) is whole-label + subdomain matching, so adding `video.pscp.tv` covers `prod-fastly-p.video.pscp.tv` and `prod-fastly-us-west-2.video.pscp.tv` without opening substring lookalikes.

---

## 3. Architecture

Reuse the existing seam; do not invent a parallel one.

```
quick-add input ──► platform.Detect(raw) ──► x.Provider.ParseInput
                                              │
                          State.insertAccount │ (username = "x_<broadcastID>", platform = "x")
                                              ▼
                         x.Provider.Resolve ──► api.x.com (metadata + status)
                                              ▼
                              liveinfo.Info{IsLive, Viewers, CoverURL, Streams:[HLS]}
                                              ▼
                 recorder.Job.recordHLS ──► FLV ──► existing MP4 + thumbnail pipeline
```

The new provider is a peer of `internal/platforms/tiktok`. Everything downstream (scheduler, recorder, recordings, player) stays platform-agnostic.

### Account identity and persistence
- Public/internal account key: `x_<broadcastID>`, e.g. `x_2odnavkpxvvqjq` (state lowercases keys; display keeps the original ID).
- `Account.Platform = "x"`, `Account.RoomID = <broadcastID>`, `Account.Username = "x_<id>"`.
- Avoids collisions with TikTok/Kick accounts that happen to share a token.
- `twitter_user_id` and `tweet_id` stored as metadata for future display, not used for identity.

---

## 4. Backend changes (`main`)

### 4.1 New provider — `internal/platforms/x/` (net-new)

**`x.go`** — implements `platform.Provider`:
- `ID() = "x"`, `DisplayName() = "X (Twitter)"`, `Referer() = "https://x.com/"`.
- `ParseInput(raw)`:
  - URL form: `(?i)^(?:https?://)?(?:www\.|mobile\.)?(?:x|twitter)\.com/i/broadcasts/([A-Za-z0-9_-]{8,32})/?(?:[?#].*)?$` → `(id, liveURL, true)`.
  - Bare ID form: `^[12][A-Za-z0-9]{10,20}$` → `(id, "", true)`. Placed in `platform.Detect` **before** the TikTok default so a bare broadcast ID is not swallowed by TikTok's plain-token fallback.
  - Everything else → `false` (TikTok keeps its existing fallback behaviour).
- `Resolve(rc, username, liveURL, roomID)`: derive broadcast ID from `roomID` → `username` (strip `x_` prefix) → `liveURL`; call `broadcast.go`. Map:
  - `state == "RUNNING"` → `IsLive = true`; `ENDED` → replay available, `IsLive = false`; `NOT_STARTED` → upcoming.
  - `RoomID = id`, `Username = "x_"+id`, `Nickname` = title if ever available, else `X broadcast <id>`.
  - `Viewers` from `total_watching` (string; parse with existing `liveinfo.parseInt`).
  - `CoverURL` from `image_url` (tokenized; refresh each resolve).
  - `Streams = []tiktok.Stream{{Label:"auto", URL: playbackURL, Format:"hls"}}`; set `LiveURL` to same.
  - `source.status`/`streamType` → `RawStatus` for diagnostics.
  - Never panic; fold errors into `Info{IsUnknown:true, Error:…}`.
- `Warm(rc)`: no-op. `CheckCookies(rc)`: returns `"ok"` — X public endpoints need no cookies.
- `init()` → `platform.Register(XProvider{})`.

**`broadcast.go`** — small typed client:
```go
type broadcastResponse struct {
  Broadcasts map[string]struct {
    ID, MediaKey, State, ImageURL, TotalWatching, TwitterUserID, TweetID string
    AvailableForReplay bool
  } `json:"broadcasts"`
}
type statusResponse struct {
  Source struct {
    URL        string `json:"noRedirectPlaybackUrl"`
    Status     string `json:"status"`
    StreamType string `json:"streamType"`
  } `json:"source"`
}
```
- Two GETs with `context` from `ResolveContext.Ctx`, timeout from `TimeoutS` (default 20s), proxy from `Proxy`, `Accept: application/json`, `User-Agent: Mozilla/5.0`.
- In-memory short cache (≤60s, keyed by broadcast ID → media key) to avoid hammering step 1 during polling; always bypass cache for preview/record.
- Validate playback URL is HTTPS on an allowed host **before** returning it (call `stream.Allowed` would create an import cycle; instead validate host labelling locally with `strings.HasSuffix(host, ".video.pscp.tv") || host == "video.pscp.tv"`, and let the proxy enforce DNS safety).

**`x_test.go`** — `httptest` fake API covering live, ended/replay, upcoming, invalid ID, HTTP 500, malformed JSON, timeout, and `ParseInput` cases. Register tests must confirm `platform.Detect` returns X for the request URL and for a bare ID, and TikTok for `@handle`.

**`recorder.go` (required, not optional)** — `recorder.Job` always builds a `recorder.API` (`state_recorder.go:1202-1212`, `recorder.go:583/616`) even on the HLS path, for stream resolution and reconnect. Supply an `XRecorderAPI` that embeds `*tiktok.API` (satisfying `Shutdown`, `Close`, `DownloadLiveStream`, `RefreshSessions`) and overrides the four resolver methods to call `FetchBroadcast(ctx, id)` and return `[]tiktok.Stream{{Label:"auto", URL: hls, Format:"hls"}}`. This is the same shape as the removed `kickplatform.RecorderAPI` (`git show 8dde6a4^:internal/platforms/kick/recorder.go`). `Format:"hls"` is also what makes the preview handler choose `/hls/...` over `/stream/...` (`server/stream_handlers.go:125`).

### 4.2 Registration
`main.go`: add `_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/x"` next to the tiktok blank import (line ~26).

### 4.3 Media host allowlist
`internal/stream/allowed.go:15-25`: append `"video.pscp.tv"`. Add `internal/stream/allowed_x_test.go`: assert the real HLS host is allowed, a lookalike (`video.pscp.tv.evil.example`) is denied, and private-DNS behaviour is unchanged. Keep the existing DNS/private-IP checks intact.

### 4.4 State, recorder, and per-platform seams
- `internal/state/state.go`: add settings `default_platform: "tiktok"` and `platform_choice_autoshow: true`; both persisted through the existing settings map. `Account.Platform` persistence (`mergeLoad` :688, `payloadLocked` :840, `publicAccountLocked` :1106) and `ProviderFor`/`PlatformFor` (:1334-1352) already work unchanged. Do **not** add fields to the public account JSON — `state_test.go:53-78` asserts an exact key list.
- `internal/state/state_recorder.go`:
  - `StartRecording` :1202-1212 hardcodes `tiktok.NewAPI`; re-generalise it to `ProviderFor(acc)` and return the `XRecorderAPI` for `platform == "x"` (the `8dde6a4` removal deleted the analogous Kick branch).
  - `checkAccountClaimed` :746-776 already dispatches non-TikTok accounts through `prov.Resolve`, so X liveness checks work once registered; the vestigial branch at :719-722 can be removed.
  - `CheckCookieHealth` :687-725 works via `provider.CheckCookies` → `"ok"` for X; no cookie gate.
  - `downloadAvatarBytes` :337 hardcodes `Referer: https://www.tiktok.com/` — switch it to `ProviderFor(acc).Referer()` so X thumbnails are not fetched with a foreign Referer.
  - `resolveUsernameFromURL` :286-291 still uses the TikTok fetcher for URL-only input. v1 always returns a username from X `ParseInput`, so this path is not hit; t.co short links are explicitly out of scope (see §7).
- **Referer wiring:** `fingerprint.HeadersFor(KindMedia)` defaults to `https://www.tiktok.com/` for every host (`fingerprint.go:262-282`) and `Provider.Referer()` is currently never consumed. Add an *optional* referer override parameter threaded through `stream.NewFetcher` / `StreamFetcherFor` (`state_stream.go:30-33`) / `requestHeaders` (`stream.go:436-448`). Keep the default unchanged — `fingerprint_test.go:54-60` and `phase5_fingerprint_test.go:208-226` assert the TikTok default.
- `internal/recorder/recorder.go` / `internal/recorder/hls.go`: no format change needed — `.m3u8` routes to `recordHLS` (`-c copy -f flv`, graceful `q` on stop) via `isHLSURL` :651-657; `isUsableStreamURL` :317-328 already keeps HLS. `recordURLs` re-resolves through the adapter on `LiveNotFoundError` when prefetched streams were used (:613-633), which naturally refreshes signed URLs. No ffmpeg headers are needed — verified in §2.
- `internal/liveinfo/liveinfo.go`: no new fields required; map into `Info` as above. `Warm()` is a dead interface method (nothing calls it), so the no-op is safe.

### 4.5 HTTP endpoints (`internal/server/server.go`)
| Endpoint | Purpose |
|---|---|
| `GET /api/platforms` | `[{id, display_name, description, account_count, capabilities:{preview,record,cookies}}]` from `platform.All()` + state counts. Drives both chooser and switcher; no hardcoded UI lists. |
| `POST /api/accounts/preview-source` `{input, cancel_token?}` | Read-only resolution for the sheet: `{platform, account_key, live, state, title, viewers, thumbnail, stream_url?, error}`. Must **not** create an account. Cancellable, mirroring `quickAdd`/`cancelQuickAdd` (`web/app.js:4562-4650`). |
| `POST /api/platforms/default` `{id}` | Persist `default_platform`; affects placeholders/filters only, never existing accounts. |
| `POST /api/accounts` | Unchanged — raw X URL still works for users who bypass the chooser (back-compat). |

Preview note: `previewHandler` (`server/stream_handlers.go:110-143`) chooses HLS mode solely from `sel.Format == "hls"` at :125, and `hlsHandler` gates nested assets through `stream.Allowed` at :226-230. The X provider's `Format:"hls"` plus the new allowlist entry are sufficient; no preview-handler change is expected.

### 4.6 Docs
- `wiki/UI-Pages.md`: new "Platform chooser and switcher" section.
- `wiki/Recording.md`: X support, liveness vs replay semantics, no-cookie note.
- `README.md` feature bullet; `docs/releases/v8.3.0.md` release note when shipped.
- Fine print in the chooser: "Record only streams you are allowed to record; respect the platform's terms."

---

## 5. Frontend design (`web/index.html`, `web/app.js`, `web/styles.css`)

No framework; follow existing vanilla-JS and modal conventions. Key anchor points from the current code: quick add `index.html:81-90` / `app.js:4524-4547`; cookie-gate modal `index.html:815-828` / `app.js:240-253`; focus/inert helpers `app.js:466-469, 5244-5259`; tokens `styles.css:1-37`; `.card`/`.btn`/`.seg-btn` so opt-in glass (`glass.css:79-94`, `glass.js:11`) applies for free.

### 5.1 Detected-source hint (inline, non-modal)
- On `input`/paste in `#quickAdd`, debounce 200 ms; if text matches an X URL or bare broadcast ID, show a `.source-hint` strip **below** the input: X glyph, "X broadcast detected", live dot if known, and a "Review →" button.
- Pressing Enter or clicking Add while the hint is visible opens the decision sheet instead of immediately calling `POST /api/accounts`.
- Non-X text hides the hint; ordinary TikTok handles keep today's one-click add. This avoids a modal firing merely because someone pasted a link.

### 5.2 Decision sheet — `#platformChoiceModal`
Static markup next to `cookieGate`, `role="dialog" aria-modal="true"`, focus trap extended to include it. Contents, top to bottom:

1. **Header** — X glyph, "X broadcast detected", subline "Choose what happens next", dismiss ✕.
2. **Preview card** — thumbnail (remote `image_url` with `referrerpolicy="no-referrer"` and a graceful "X" gradient fallback), live chip, viewer count from `total_watching`, broadcast ID, "HLS · saved as MP4". Optional "Preview without adding" and "Copy link" text buttons (use `preview-source` result; close sheet and open player without creating an account).
3. **Three primary choice cards** (large, keyboard-selectable, radio semantics):
   - **Record this broadcast** — primary/accent styling. "Add it to Studio, start recording now, open the player." This is the recommended default; Enter activates it.
   - **Switch platform** — expands an inline list from `GET /api/platforms`: TikTok, Kick, X, with one-line descriptions and account counts. Disabled entries say why ("not available in this build"). Selecting one sets `default_platform`, updates the quick-add placeholder and account filters, closes the sheet, and returns focus to the input.
   - **Back to TikTok** — one click: `default_platform = tiktok`, close sheet, focus `#quickAdd` with the TikTok placeholder. No accounts are removed.
4. **Footer** — "Don't ask again for X links" checkbox (`platform_choice_autoshow`), Cancel, keyboard hint (`↑↓ choose · ↵ confirm · Esc close`).

**States and copy** (always explicit, never a silent spinner):
| State | Sheet content |
|---|---|
| `resolving` | Skeleton thumbnail, "Checking broadcast…", choices disabled but visible |
| `live` | Normal card, "Live now · N watching", Record primary |
| `ended` | "Broadcast ended" chip; primary becomes "Record replay (VOD)" with a smaller warning line; live auto-record not offered |
| `error` | "Couldn't check this broadcast" + retry; Switch/Back choices stay enabled so the user is never stuck |
| `no match` | Sheet not opened; normal add flow proceeds |

**Interaction details:** Esc and backdrop close; focus returns to `#quickAdd`; `setModalInert(true)` while open; arrow keys move choice selection; toasts confirm every state change using the existing `toast()` (`app.js:183-203`) which lives outside `.app` and remains announced; `prefers-reduced-motion` disables shimmer; no destructive action happens without confirmation.

### 5.3 Persistent platform switcher
- Topbar control `#platformSwitch`: glyph + current platform name + chevron (`aria-expanded`). Opens `.platform-menu` popover fed by `GET /api/platforms`, showing each platform with account count and a checkmark on the default; choosing sets the default, updates placeholder/filters, and toasts.
- Accounts page: filter chips `All / TikTok / X / Kick` (uses `acc.platform`, already in the payload).
- Account rows: small `.platform-chip` beside `cookieBadge()` (`app.js:1612`) using `.status-chip`/`.cookie-chip` styling (`styles.css:707-720`); hidden for the default TikTok to avoid noise.
- Settings page: "Default platform" select and "Ask when a new platform is detected" toggle, bound to the two new settings.

### 5.4 Styling
Extend existing tokens only: `.source-hint`, `.platform-choice`, `.platform-choice[data-selected]`, `.platform-menu`, `.platform-chip`. Use `flex-wrap`, no fixed widths above 280 px, keep the 900/640 px breakpoints (`styles.css:1092-1110`), and let `.card`/`.btn`/`.seg-btn` classes inherit glass/Mica automatically.

### 5.5 Three happy paths to design for
1. **Record:** paste URL → hint → sheet shows live preview → "Record this broadcast" → account tile appears, recording starts, player opens, toast "Recording X broadcast".
2. **Switch:** paste URL → sheet → "Switch platform" → pick Kick/TikTok → input placeholder changes → paste that platform's link → normal add. No orphan account from the X link.
3. **Back:** paste URL → sheet → "Back to TikTok" → sheet closes, default reset, input focused with `@username` placeholder; previous X accounts remain tracked and filterable.

---

## 6. Testing plan

- **Unit (Go, new):** `internal/platforms/x/x_test.go` — ParseInput/Detect, live/ended/upcoming/error mapping, HTTP timeout, bare-ID vs handle precedence; `internal/stream/allowed_x_test.go` — X host allowed, lookalike denied.
- **Existing tests that must stay green:** `state_test.go:53-78` (exact public-account key list — do not add fields), `recorder_test.go:141-152` (HLS usable), `stream_test.go:273-305` + `phase5_stream_test.go:471-498` (allowlist tables — add X cases), `fingerprint_test.go:54-60` + `phase5_fingerprint_test.go:208-226` (TikTok default Referer — keep default unchanged), `recordings_test.go:190-232` (preview FLV/HLS routing), `phase5_state_test.go:195-214` and `phase5_quickadd_test.go` (legacy ParseInput/cookie fixtures — X must not steal TikTok inputs).
- **Server (Go, httptest):** `GET /api/platforms` includes X with correct display name; `POST /api/accounts/preview-source` resolves the fixture URL and creates **no** account; `POST /api/platforms/default` round-trips; back-compat `POST /api/accounts` with an X URL still inserts an account with `platform:"x"`.
- **State (Go):** adding `https://x.com/i/broadcasts/2OdNAVkpXVVQjq` stores `x_2odnavkpxvvqjq`, `platform:"x"`, `room_id` = original ID; `StartRecording` returns `XRecorderAPI` for X accounts; no TikTok cookie gate blocks it; reconnect re-resolves.
- **Frontend (manual in WebView2):** all three happy paths above; resolving/live/ended/error states; Esc/backdrop/focus return; keyboard-only completion; with Glass, Mica, light theme, at 900 px and 640 px widths; reduced motion.
- **Live smoke test:** the exact broadcast from the request (currently `RUNNING`) → preview renders through the local HLS proxy → 10 s recording produces a valid MP4 with thumbnail.

---

## 7. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Undocumented public endpoints change or rate-limit | Thin client, 60 s metadata cache, explicit error state with retry, no reliance on undocumented fields beyond those verified, no silent failure. |
| Signed HLS URL expires mid-session | Re-resolve immediately before record and on each reconnect; never persist playback URL. |
| Ended broadcast mistaken for live (status says `LIVE_PUBLIC`) | Liveness comes from `broadcasts.show.state`; replay is a clearly labelled secondary action. |
| Cookie gate blocks X auto-record | Provider `CheckCookies` returns `"ok"`; explicit state test. |
| Media fetched with a foreign Referer | `fingerprint.HeadersFor` and `downloadAvatarBytes` default to TikTok; add an opt-in referer override and wire `Provider.Referer()` without changing the default that existing tests assert. |
| Recorder still constructs a TikTok API for X | Re-generalise `StartRecording.NewAPI` and add `XRecorderAPI`; cover with a state test. |
| Allowlist widened unsafely | Add only `video.pscp.tv` with whole-label matching; keep DNS and private-IP checks; negative test for lookalike host. |
| `t.co` / profile links are not broadcast URLs | v1 accepts only `x.com|twitter.com/i/broadcasts/<id>` and bare IDs; show a clear "unsupported link" error in the sheet with a "paste the broadcast link" hint. Provider-aware short-link resolution is deferred. |
| Private/locked broadcasts need auth | Verified public playback needs no headers; v1 targets public broadcasts only and surfaces `state: ENDED/private` as an explicit error instead of a silent failure. |
| Cross-platform account key collision | `x_` prefix on account key; document convention for future providers. |
| Tokenized thumbnail fails to load | `referrerpolicy="no-referrer"` + gradient fallback; optional phase-2 proxy via `stream.Allowed`. |
| Terms/copyright | Fine print in the chooser, README/wiki note; record only authorized content. |

---

## 8. Porting to `testing`

`testing` is an ancestor of `main` (`git merge-base --is-ancestor testing main` → true; 28 commits behind). No cherry-picking is required:

```powershell
git checkout testing
git merge --ff-only main          # brings provider seam, HLS recorder, cookie health, resume
git checkout -b feat/x-broadcast-recorder
# implement §4–§6 here, then merge back to main; move testing to the merge commit
```

If the testing branch must stay pinned at v8.0.0 for release reasons, the minimum backport set is commits `526209c` (provider seam) and `07cdb29` (HLS recorder + allowlist), but fast-forwarding is strongly preferred to avoid maintaining two plumbing variants.

---

## 9. Delivery sequence and acceptance

1. Backend provider + tests + allowlist entry.
2. `GET /api/platforms`, `preview-source`, `POST /api/platforms/default`.
3. Frontend hint + decision sheet + persistent switcher + chips/filters + settings.
4. Docs, release notes, QA pass, then fast-forward testing and tag.

**Acceptance criteria**
- [ ] Pasting the supplied URL produces a live preview and a recording that converts to a playable MP4 with a thumbnail.
- [ ] The chooser offers exactly three clear outcomes and each completes without leaving an orphan account.
- [ ] Platform default, chooser visibility, and account platform survive restart.
- [ ] Keyboard-only and screen-reader users can complete all three paths.
- [ ] Nothing on the X path touches TikTok cookies or writes cookies to disk.
- [ ] `go test ./...` passes; manual smoke test passes in both Glass and default themes.
