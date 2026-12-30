# Live Recorder Studio — Monitoring & Admin Dashboard

A private, Cloudflare-only monitoring platform for Live Recorder Studio:

- **Worker** (`worker/src/`) — telemetry ingestion + authenticated admin API
- **Database** (`migrations/`) — SQLite database of telemetry events/installations, on **Turso/libSQL** (preferred) or Cloudflare **D1** (fallback when `TURSO_DATABASE_URL` is unset)
- **Dashboard** (`web/`) — React + TypeScript + Tailwind admin UI (Workers Static Assets; the current Wrangler model for what was formerly a Pages site)

Live deployment: dashboard at `https://admin.ianlab.net.eu.org`, telemetry API at `https://telemetry.ianlab.net.eu.org`.

Everything runs on free tiers: Cloudflare Workers (100k requests/day), Turso
(5 GB storage, 500M row reads/month, 10M row writes/month) or D1 (5 GB
storage, 5M row reads/day, 100k row writes/day), and Workers Static Assets
(unlimited requests for static assets). No VPS, no cron host, no external
database.

The Worker prefers Turso when `TURSO_DATABASE_URL` is set and falls back to
the `DB` D1 binding otherwise. `worker/src/turso.ts` exposes
`@libsql/client/web` through the same `D1Like` interface `D1Store` already
uses, so the store queries stay in one SQLite dialect.

## What telemetry contains (and never contains)

Desktop installs generate a random persistent installation UUID and send
events from a strict allowlist (`internal/telemetry/` on the desktop
side, re-validated in `worker/src/validate.ts`):

| Sent | Never sent |
|---|---|
| random `install_id` / `session_id` UUIDs, event UUID | display names, bios, follower counts |
| event type (`app_started`, `heartbeat`, `recording_started/completed/failed`, `app_error`, `app_shutdown`) | stream/profile URLs, room IDs |
| app version, OS, CPU arch | recording filenames or paths |
| durations: session, recording seconds, file size (MB) | cookie values, credentials, tokens |
| counts: tracked-account count, concurrent recordings, auto/manual | account notes/tags, messages, video content |
| tracked creator usernames (handles) + per-recording creator | stream URLs, room IDs, filenames, cookies (see below) |
| coarse error kind + stage + detail code (e.g. `ffmpeg_missing` / `recording` / `winerror_2` — exception class, HTTP/OS/curl error numbers only) | raw error text |
| coarse hardware snapshot: CPU model + physical/logical cores, RAM total/available/used %, OS version (GPU model/count/VRAM are accepted, but the current desktop client does not send them), system uptime, timezone offset, output-disk total | hostname, OS account name, local/LAN IP, MAC address |
| country code (ISO 3166-1 alpha-2) + timestamp, derived server-side from `CF-IPCountry`/`request.cf.country` and stored only on the `installations` row for the admin Installations and map views | raw public IPs, client-supplied IPs (the request body cannot set them) |

No raw public IP is persistently stored anywhere in the telemetry system.
For rate limiting the Worker hashes the connecting IP transiently as
`sha256(pepper + ":" + scope + ":" + windowStart + ":" + ip)` with a
server-side pepper (`RATE_LIMIT_SALT` or the admin token) and stores only
that route- and window-scoped hash in short-lived `rate_limits` counter
rows, pruned by the daily cron once they are two hours old. Including the scope and window in the hash
makes stored buckets non-linkable across windows or routes. Country codes
are validated against the full ISO 3166-1 alpha-2 list (pseudo codes such
as `XX`/`T1` are ignored, preserving the previous stored country). The
country is erased with the installation row by `POST /api/telemetry/forget`,
which also deletes that install's keyed rate-limit buckets (`i:<id>`,
`fb:<id>`) while leaving IP-hash buckets to expire on their short TTL.

Users can also send short feedback from the desktop app via
`POST /api/telemetry/feedback`. Only `install_id`, `category` and `message` are
accepted: control characters are stripped, and URLs, email addresses and 32+
character token-like runs are replaced with `[redacted]` before storage.
`app_version` and `os` are copied server-side from the installation row, so the
client cannot add metadata. Feedback is rate limited (5 per install/hour, 20 per
IP hash/hour), ignored on test builds, and deleted with the installation by
`POST /api/telemetry/forget`. The admin read endpoint returns only the 8-char
install prefix, never the full install ID.

The maintainer can answer feedback in-app through
`POST /api/admin/feedback/:id/reply`. Replies are stored against the feedback
row's `install_id` (copied server-side, never from the request), with no email
address or account identity involved. The submitting install reads its answers
with `GET /api/telemetry/replies?install_id=<uuid>`; the random install UUID is
the only capability needed, so one install cannot read another's replies.
Admin replies are trimmed, stripped of control characters and limited to 1000
chars, and may include URLs. Test builds receive `{ replies: [] }` and consume
no rate-limit counters. Replies are erased by `POST /api/telemetry/forget` and
pruned with feedback after 90 days.

Test builds never send telemetry. The desktop client checks `TLR_TEST_BUILD`
and the `test_build` marker beside the exe before creating a telemetry client
or persisting an install id, and sends `X-TLR-Test-Build: 1` on any request.
The Worker drops batches with that header before writing to D1 or consuming
rate-limit counters.

Telemetry is on by default on release builds (fresh installs start enabled).
Users can turn it off via **Settings → Privacy → Send usage telemetry**, with
`TLR_TELEMETRY=0`, or by pointing `telemetry_endpoint`/`TLR_TELEMETRY_ENDPOINT`
elsewhere. Opting out clears the local queue and calls
`POST /api/telemetry/forget`, which erases that installation's rows.

## Architecture

```
Desktop app ──HTTPS POST /api/telemetry──▶ Worker ──▶ Turso/libSQL or D1 (events, installations, feedback, feedback_replies)
 (uuid + offline queue + heartbeat)        │
                                           ├─ GET /api/telemetry/replies (install UUID)
                                           ├─ GET /api/admin/* (auth required)
Dashboard (Static Assets) ──cookie/Bearer──────┘
Daily cron ── prune events, feedback and replies >90 days, stale rate-limit windows
```

Desktop defaults: heartbeat every 5 min, flush every 30 s or at 20 queued
events, bounded 500-event on-disk queue with exponential backoff, 5 s network
timeouts, single daemon thread. Telemetry failures are swallowed — they can
never block or slow a recording.

Server limits (see `worker/src/ratelimit.ts`): 120 events/min per install,
3000 events/hour per IP hash, 50-event batch max, 64 KB body max, feedback
5 submissions/hour per install and 20/hour per IP hash, login
10 attempts / 15 min per IP hash. IP hash buckets are route- and
window-scoped short-lived salted hashes, never raw addresses. Adjust only
with evidence from `/api/admin/health`.

Free-tier read safeguards (Turso and D1 meter rows read): the dashboard
auto-refreshes every 5 minutes, pauses while its tab is hidden, and skips the
duplicate 7-day recording request; the Worker caches authenticated admin GET
responses for 60 seconds (`worker/src/cache.ts`) and clears the cache on admin
mutations; migration `0008_query_perf.sql` adds covering indexes and
`overview()` combines its 24-hour event scans into one aggregate query.

## Deploy (one time)

Prerequisites: a Cloudflare account, Node 18+, Wrangler auth
(`npx wrangler login`).

```powershell
cd admin
npm install   # if your npm blocks install scripts, approve esbuild/workerd
```

### 1. Create the database

**Turso (preferred):** create a database in the Turso dashboard (or with the
Turso CLI), then create a database token with **Read & Write** access. Put the
database URL and token in `admin/.dev.vars` for local commands:

```powershell
TURSO_DATABASE_URL="libsql://<database>-<org>.<region>.turso.io"
TURSO_AUTH_TOKEN="<read-write database token>"
```

Then apply the schema:

```powershell
npm run db:migrate:turso
```

**D1 fallback:** keep using Cloudflare D1 by leaving `TURSO_DATABASE_URL`
unset in production:

```powershell
npx wrangler d1 create live-recorder-telemetry
```

Copy the printed `database_id` into `wrangler.toml` (replacing
`REPLACE_WITH_D1_DATABASE_ID`), then apply migrations:

```powershell
npm run db:migrate:remote
```

To copy existing rows from D1 into Turso (works even while D1 is over its
daily row-read limit because it uses `wrangler d1 export --remote`):

```powershell
npm run db:import:d1              # export, import, dedupe, report
npm run db:import:d1 -- --dry-run # export + analysis only, no writes
```

The import snapshots any Turso rows written since the cutover, rebuilds the
database from the D1 export, replays the snapshot, then runs
`D1Store.dedupeInstalls()` until every event has a dedupe key (removing
duplicate events and merging duplicate installations). The export is saved to
`admin/.wrangler/d1-export.sql` (gitignored) as a local backup.

### 2. Set the secrets

Generate a long random admin token (32+ chars) and store it as a Worker secret
— never commit it:

```powershell
npx wrangler secret put ADMIN_TOKEN
```

If production uses Turso, store those two values as Worker secrets too:

```powershell
npx wrangler secret put TURSO_DATABASE_URL
npx wrangler secret put TURSO_AUTH_TOKEN
```

Optionally rotate the IP-hash pepper independently:

```powershell
npx wrangler secret put RATE_LIMIT_SALT
```

### 3. Deploy the Worker

```powershell
npm run deploy:worker
```

With the custom-domain route in `wrangler.toml` the public API URL is
`https://telemetry.ianlab.net.eu.org`.

### 4. Deploy the dashboard

The dashboard is a Workers Static Assets site (`web/wrangler.toml`, custom
domain `admin.ianlab.net.eu.org`):

```powershell
$env:VITE_API_BASE_URL = "https://telemetry.ianlab.net.eu.org"
npm run deploy:web
```

`ADMIN_ORIGIN` in `wrangler.toml` is set to the dashboard's custom domain, so
CORS reflects only that origin. The shipped `SameSite=None; Secure` session
cookie plus the required `X-TLR-Admin` header on mutations keeps the
cross-origin `admin.` → `telemetry.` setup safe. Note: Cloudflare's bot check
(edge error 1010) rejects bare `Python-urllib` user agents — the desktop
client always sends its own `LiveRecorderStudio-Telemetry/1` UA, which passes.

### 5. Point desktop installs at your Worker

The desktop ships with a placeholder collector URL. For your deployment use
either:

- release default: set `DefaultEndpoint` in
  `internal/telemetry/telemetry.go` to your Worker URL before building, or
- per-machine: `TLR_TELEMETRY_ENDPOINT=https://…workers.dev` environment
  variable, or the `telemetry_endpoint` setting.

Verify end-to-end (PowerShell):

```powershell
# 1. health (public, minimal)
Invoke-RestMethod https://telemetry.ianlab.net.eu.org/api/health

# 2. run the desktop app once with telemetry on; then check the dashboard
#    (sign in with ADMIN_TOKEN) — your install appears under Installations.
```

## Local development

```powershell
cd admin
npm install
Copy-Item .dev.vars.example .dev.vars   # set a local ADMIN_TOKEN
npm run db:migrate:local                 # only when using local D1
npm run dev:worker                       # http://localhost:8787
npm run dev:web                          # http://localhost:5173 (/api proxied)
```

If `.dev.vars` sets `TURSO_DATABASE_URL`, the local Worker uses Turso instead
of the local D1 binding; apply the schema with `npm run db:migrate:turso`
first and skip `db:migrate:local`. Otherwise it uses the local D1 database.

Point a desktop run at the local Worker with
`TLR_TELEMETRY_ENDPOINT=http://localhost:8787` and watch events land in the
dashboard. `npm test` runs the Worker suite (validation, auth, handler,
rate limiting, aggregation, Turso adapter). `npm run typecheck` type-checks
Worker + web.

## API summary

Public:

| Method | Path | Notes |
|---|---|---|
| POST | `/api/telemetry` | `{events:[…]}` (single event or bare array also accepted); 200 `{accepted, rejected}`; 429 when rate limited |
| POST | `/api/telemetry/feedback` | `{install_id, category, message}` (`bug`/`idea`/`question`/`other`, 1..1000 chars); redacts URLs, emails and token-like runs; 200 `{ok: true}` or `{ok: true, dropped_test_build: true}`; 429 when rate limited |
| GET | `/api/telemetry/replies?install_id=` | public, keyed only by the install UUID; 200 `{replies: [...]}` newest first (max 25); `{replies: []}` on test builds; 400 on bad UUID, 429 when rate limited |
| POST | `/api/telemetry/forget` | `{install_id}` — erases that installation |
| GET | `/api/health` | `{ok, time}` |
| GET | `/api/stats` | public 7-day aggregate totals: recordings started/completed, average length, data recorded, active installs, countries (cached 60s, CORS `*`) |
| GET | `/api/stats.svg` | live SVG stats card built from the same aggregates, used by the README |

Admin (Bearer token or session cookie; mutations need `X-TLR-Admin: 1`):

| Method | Path |
|---|---|
| POST | `/api/admin/login` `{token}` → signed HttpOnly cookie |
| POST | `/api/admin/logout` |
| GET | `/api/admin/me` |
| GET | `/api/admin/overview` — installs (total/active 1h/24h/7d/30d), events, sessions, recordings, errors |
| GET | `/api/admin/versions` — version adoption counts + share |
| GET | `/api/admin/activity?range=24h\|7d\|30d` — zero-filled time series |
| GET | `/api/admin/recording?range=…` — recording analytics |
| GET | `/api/admin/errors?range=…` — grouped coarse error kinds with detail codes |
| GET | `/api/admin/feed?limit=` — recent events (install shown as 8-char prefix) |
| GET | `/api/admin/feedback?limit=` — recent redacted feedback (default 50, max 100; install shown as 8-char prefix, plus `reply_count` and `last_reply_at`) |
| GET | `/api/admin/installations?limit=&offset=` — paginated installs incl. server-derived `ip_country`/`ip_country_at` and the latest heartbeat snapshot (`snapshot`, `snapshot_at`) |
| GET | `/api/admin/insights` — fleet averages/distributions, top creators and `geography` (`countries: [{country, installs, active_30d}]`, `unknown_installs`) |
| GET | `/api/admin/health` — ingestion + error-rate diagnostics and duplicate-install count |
| POST | `/api/admin/dedupe` — backfill dedupe keys, remove duplicate events, merge duplicate installations |
| POST | `/api/admin/feedback/:id/reply` `{message}` — answer a feedback item (1..1000 chars, URLs kept); 200 `{ok: true, reply}`, 404 if feedback missing |

## Duplicate prevention

Migration `0005_dedupe.sql` adds two server-side fingerprints:

- `events.dedupe_key` hashes the install, event type, 5-second time bucket and
  payload identity. Retries or overlapping clients that generate a fresh
  `event_id` for the same logical event are ignored by the unique index, and
  `/api/telemetry` reports how many were dropped (`duplicates_dropped`).
- `installations.machine_key` hashes the hardware snapshot (CPU model, core
  counts, RAM, OS version/release, locale) only — no IP or country — so
  dual-stack and dynamic-address PCs stay one installation. If a PC gets a new
  `install_id` (reinstall, cleared app data, opt-out), its events are merged
  into the oldest installation for that machine instead of creating a second
  row in the dashboard.
- `install_aliases` remembers merged `install_id`s, so later snapshot-less
  events from the same session map to the canonical installation too. The
  cleanup endpoint also folds session-split rows and stray snapshot-less
  fragments into their identified machine.

Existing rows are cleaned up with "Clean duplicates now" on the dashboard,
which calls `POST /api/admin/dedupe` (cookie auth also needs the
`X-TLR-Admin: 1` header). The legacy IP-based anonymous fragment dedupe
fallback (grouping snapshot-less rows by `last_ip`) was removed: without
stored IPs, such fragments can only be merged via machine key, session,
snapshot and install aliases.

## Migrations 0010/0011 and rollout order

Migration `0010_add_ip_country_at.sql` adds `ip_country_at` and backfills it
from `last_ip_at` while keeping the legacy raw-IP columns, so the old Worker
keeps serving. Migration `0011_drop_last_ip.sql` re-backfills timestamps
written during rollout, clears `last_ip`, drops `idx_installations_last_ip`,
and drops `last_ip` + `last_ip_at`.

Safe rollout order:

1. Apply `0010_add_ip_country_at.sql` (`npm run db:migrate:turso`, or
   `npm run db:migrate:remote` on D1). The old Worker ignores the new column.
2. Deploy the new Worker (it requires `ip_country_at`, never reads or writes
   the legacy columns).
3. Apply `0011_drop_last_ip.sql` (rerun the migrate command) to purge any
   raw-IP rows the old Worker wrote and remove the legacy columns.
4. Rebuild/deploy the dashboard.

Applying `0011` before the new Worker is deployed would break the old
Worker, and deploying the new Worker before `0010` fails with
`no such column: ip_country_at`. `npm run db:import:d1` maps legacy
`last_ip_at` to `ip_country_at` and discards `last_ip` during import.
Dropping columns does not rewrite old backups/exports or necessarily
compact freed SQLite pages/WAL; delete or prune old exports/backups, and run
`VACUUM` after `0011` on databases that support it (Cloudflare D1 does not).

## Map and flag attribution

The "Where installs are" panel uses a bundled equirectangular projection
of Natural Earth 1:110m country geometry (public domain), soft blobs at
country centroids sized by 30-day active installs (square-root scale,
minimum visible size), and a keyboard-accessible country distribution
list. Country names and centroids come from `mledoze/countries`
(ODbL-1.0); flag SVGs are vendored from `flag-icons` (MIT, license in
`web/public/flags/LICENSE`). All assets are bundled locally — no external
map tiles, CDNs, API keys, or runtime network requests.

The header indicator reflects real ingestion health. `API healthy` means
events are arriving without an elevated client error rate. `Elevated client
errors` means at least 5 error events and 20% or more of the last hour's events
were `app_error` or `recording_failed`. That is a client-side error signal, not
an API outage; `API unreachable` is shown when the dashboard cannot reach the
Worker.

## Security notes

- Keep this directory/deploy **private**: the Worker holds the only copy of
  `ADMIN_TOKEN` and the Turso credentials (`TURSO_DATABASE_URL`,
  `TURSO_AUTH_TOKEN`); the database is reachable only through the Worker
  (never expose database credentials or the public database URL).
- Admin endpoints fail closed when `ADMIN_TOKEN` is unset (503).
- Consider putting the dashboard behind Cloudflare Access in addition to the
  token login for defence in depth.
- Free-tier guardrails: database queries are aggregate `COUNT/SUM/GROUP BY`
  over indexed columns; events, feedback and replies are pruned at 90 days,
  and `POST /api/telemetry/forget` deletes that install's replies too. If you
  ever approach D1/Turso quotas, first check `/api/admin/health` for abuse
  patterns, then tighten the rate limits in `worker/src/ratelimit.ts`.
- Back up relations: database exports (D1 `wrangler d1 export` or a Turso
  dump) contain only the telemetry above — still treat backups as
  private.

## Tests

```powershell
cd admin
npm test            # 108 tests: validate / auth / handler / feedback / replies / store / turso / cache
npm run typecheck
npm run build:web
```
