---
name: lrs-maintenance
description: Maintain, bugfix, and modernize TikTok Live Recorder Studio (this repository only), including deciding that nothing needs fixing or nothing is urgent and reporting that instead of making changes. Use this skill whenever the user asks to "fix bugs", "do maintenance", "clean up", "tidy the code", "update outdated things", "check for problems", "run the tests", or "prepare a patch release" in the Live-Recorder-Studio project, even if they do not name the skill or mention specific files. Covers the Go backend (main.go, internal/), the embedded web UI (web/), PowerShell build/release scripts, the CI workflow, wiki/docs, go.mod dependencies, and release bookkeeping. Spawns at most 3 subagents per run. Do not use this skill for other repositories, for building new features, or for the paused Android port.
---

# Live Recorder Studio — maintenance

This skill is scoped to **this repository only**. Before doing anything, confirm `go.mod` declares `module github.com/fervids/Live-Recorder-Studio`; if it does not, stop and tell the user this skill does not apply.

The app is a Windows desktop program: one Go binary (Go 1.27.3+, MyGo/WebView2) embedding the web UI in `web/`, serving a loopback HTTP API on `127.0.0.1`, storing accounts/settings/history in SQLite, and running bundled FFmpeg as a subprocess for conversion. Most maintenance mistakes here come from breaking the quiet invariants between those pieces (API contracts, privacy allowlists, FFmpeg lookup, release version sync), so check them deliberately rather than refactoring broadly.

## Non-negotiables

- **Fix verified, actionable problems; doing nothing is a valid outcome.** When there is a real, evidence-backed bug or outdated item, fix it and prove it with `go vet ./...` and `go test ./...`. When the codebase is healthy, or only cosmetic or low-value items turn up, say so and stop without editing. A clean "no maintenance needed" result is better than churn: this is a self-updating app with a signed-update pipeline, and unnecessary diffs create regression and release risk. Do not invent work, bump versions, or reformat code just to show activity.
- **At most 3 subagent spawns per maintenance run.** Use them for parallel read-only triage (recommended) or for clearly disjoint work. Never exceed 3. Give each subagent exclusive file ownership so their work cannot collide.
- **Never leak or commit secrets:** cookies, session tokens, webhook URLs, `.mygo/update-keys/`, `MYGO_UPDATER_PRIVATE_KEY`, `SIGNING_CERTIFICATE*`. Never point tests at the user's real recordings or cookies.
- **Keep the local-only and privacy guarantees intact:** loopback binding stays `127.0.0.1`; the cookie helper's debugging port stays restricted to loopback and this app's Origin; the telemetry field allowlist in `internal/telemetry/` (and its server-side twin in `admin/worker/src/validate.ts`) must never gain stream URLs, filenames, cookies, credentials, or IP/hostname data.
- **Respect deliberate product decisions:** recording/preview is TikTok-only (X and Telegram upload were removed on purpose); the Android port is paused; the Python backend is gone. Do not "restore" these or add heavy dependencies without asking.
- **No publishing.** Release bookkeeping means editing local files (`docs/releases/`, `README.md`, `assets/badges/release.svg`, `mygo.json`, `internal/state/state.go`) when warranted. Never run `git push`, create tags, or publish GitHub Releases unless the user explicitly asks. Do not commit unless asked.
- **Treat historical artifacts as leads, not truth.** `.bug-hunter/`, `.unslop-anything/`, `docs/research-*.md`, and older `CHANGELOG.md` entries describe past eras (several were Python-based, and many reported bugs are already fixed). Verify every candidate finding against the current code before touching anything.

## Toolchain (Windows)

Go is not always on `PATH` in a fresh shell, and `scripts/build-go.ps1` checks a known install location before `PATH`. Use:

```powershell
$env:PATH = "C:\Users\sales\AppData\Local\Programs\Go\bin;$env:PATH"
$env:TLR_TELEMETRY = "0"   # keep test runs out of the production collector
go version
go vet ./...
go test ./...
```

FFmpeg is needed for conversion and some integration tests; tests that need it skip cleanly when it is absent. `build-go.ps1` additionally requires the FFmpeg `LICENSE` file beside its `bin` folder. Use `TLR_HEADLESS=1` for a loopback-only smoke run, with a temporary app-data directory so real user data is never touched.

See `references/project-map.md` for the full file map, invariants, and commands.

## Urgency tiers

Classify every candidate finding before touching a file. Evidence means a concrete code path, failing test, broken command, or direct contradiction with documented behavior — not a hunch or a style preference.

- **Urgent (fix now):** crashes, data loss or corruption, silent API failures, security or privacy regressions, broken build/CI/release checks, and failing `go vet ./...` or `go test ./...` caused by code (not missing local tools or keys).
- **Worth fixing (fix when confirmed):** user-facing bugs, mismatches between `web/` and `internal/server/`, outdated dependencies or docs that would actively mislead a user or break a build, stale version references.
- **Defer (do not fix unprompted):** cosmetic style cleanup, speculative "future-proofing", refactors with no bug behind them, historical Python-era references in `CHANGELOG.md` or paused `android/` and `spikes/` folders, and low-impact polish. List them as optional so the user can opt in.

## Workflow

### 1. Establish a baseline

Run `git status --short`, `git log --oneline -5`, `go vet ./...`, and `go test ./...` before editing. Record any pre-existing failures so you do not mistake them for regressions you introduced.

### 2. Triage with at most 3 subagents

Spawn up to 3 read-only subagents in the same turn, with non-overlapping scopes. Each returns a short, evidence-backed list of `file:line`, what is wrong, why it matters, a concrete fix, and an urgency tier from the list above. Ask them to verify findings against the current code, skip anything already fixed, and explicitly report "no issues found" when a scope is clean — never pad a report with nitpicks.

- **Backend correctness:** `main.go`, `internal/` — logic bugs, silent API failures, races, data loss, error handling, resource leaks, privacy/local-only violations. Check `.bug-hunter/` leads against current `internal/server/` and `internal/state/`.
- **Frontend and API parity:** `web/` — JS errors, broken or stale API calls, mismatched JSON field names with `internal/server/`, UI regressions (flicker from per-tick DOM rebuilds, accessibility, trim/filmstrip behavior).
- **Stale and outdated things:** `README.md`, `wiki/`, `CONTRIBUTING.md`, `docs/releases/`, `go.mod`, `mygo.json`, `scripts/`, `.github/workflows/go-build.yml` — version drift, dead Python-era references in current docs, mismatched Go/MyGo pins, broken script assumptions, stale CI actions or config.

If the task is narrow (for example, one reported bug), skip straight to fixing it instead of spending subagents on a broad sweep. If the user asks only for a check ("is there anything to fix?"), stop after the decision gate in step 3 without editing.

### 3. Decide whether to act at all

Before editing, apply the decision gate:

- **No urgent or confirmed worth-fixing issues** (including a clean baseline with all tests passing): make **no changes**. Report what was checked, the verification results, and that nothing needs maintenance right now. Mention any deferred items briefly as optional, without starting them.
- **Only deferred/cosmetic items, no urgency:** likewise stop and ask whether the user wants any of those optional items done. "Nothing urgent" is a complete answer, not a failure to find work.
- **Urgent or confirmed worth-fixing issues:** proceed to step 4 and fix only those. If only one small issue exists, fix just that one.

### 4. Fix in small verified batches

Work through confirmed findings in priority order:

1. Urgent: crashes, data loss, silent failures, concurrency races, security and privacy issues, broken tests/build/CI.
2. Worth fixing: user-facing bugs and API contract mismatches between `web/` and `internal/server/`.
3. Worth fixing: outdated dependencies, scripts, CI config, and documentation that is actively wrong or stale.

Leave deferred items untouched unless the user asks for them.

For each behavioral fix, add or update a Go test (or confirm an existing test covers it). Keep changes focused and match surrounding Go/JS style. Run `go vet ./...` and `go test ./...` after each batch; if a batch fails, fix or revert it before moving on. Prefer a clean, reviewable diff over sweeping cleanups.

When something looks risky, ambiguous, or product-defining (changing telemetry defaults, altering the recording pipeline, removing a setting, changing the data schema), do not guess: leave it alone and list it under "Needs a decision" in the final report.

### 5. Release bookkeeping, only when warranted

If the fixes justify a patch release and the user wants one, follow the repo's documented flow (`CONTRIBUTING.md`, `wiki/Development.md`):

- `internal/state/state.go` `Version` is the source of truth; `mygo.json` `"version"` must match (`scripts/build-go.ps1` fails if they disagree).
- Update `README.md` and `assets/badges/release.svg` to the new version.
- Add a short, user-facing `docs/releases/vX.Y.Z.md` following `docs/releases/TEMPLATE.md`, then run `scripts/release-notes.ps1 -Version X.Y.Z` to regenerate `CHANGELOG.md` (do not hand-edit `CHANGELOG.md`, because the script overwrites it from `docs/releases/`).
- Confirm nothing else in the repo hardcodes the old current version.

### 6. Verify and report

Run the final `go vet ./...`, `go test ./...`, and `git diff --stat`. Optionally smoke-test compilation with `go build -o <temp-path>.exe .`; a full MyGo packaging build additionally needs the update signing key and FFmpeg, so report a missing key as an environment limitation, not a code failure.

End with a concise summary:

- **Outcome:** "No maintenance needed" / "Nothing urgent" when the decision gate stopped you, or "Fixed N issues" otherwise. State this first so a clean run is unmistakable.
- **Fixed:** each change with `file:line` and the test that proves it (omit if no edits were made).
- **Updated:** docs, scripts, dependencies, or release files touched (omit if no edits were made).
- **Deferred / needs a decision:** findings left alone, with the reason, so the user can opt in.
- **Verification:** exact commands run and their results, plus any skipped platform-specific checks.

## High-value checks for this project

These are the recurring failure modes worth checking during any maintenance pass:

- **API honesty:** every route in `internal/server/` must return `ok: true` only after doing the work (a past bug had `POST /api/stop-all` return success without calling `State.StopAll()`). Background heavy-job history must prune oldest-first by finished time, so a just-finished job being polled cannot turn into `404 Job not found`.
- **FFmpeg integration:** lookup order is `ffmpeg_path` setting → `ffmpeg` on `PATH` → bundled/standard install. Changing `ffmpeg_path` while thumbnails or filmstrips run must not race. Failed convert/optimize/repair jobs must report failure honestly (`ok: false` with an error), never `status: done`.
- **Capture and state:** SQLite WAL/store locking, mutex lifetimes, map iteration order in pruning/cleanup, goroutine shutdown, sidecar-safe deletion, timestamp normalization across CDN reconnects, and retry pacing. Do not simplify away reconnect or fingerprint logic without tests.
- **Web UI stability:** status updates arrive ~2x/sec while recording; avoid rebuilding DOM nodes on every tick (the "Live now" strip and record button were fixed for this). Verify API field names and error handling in `web/app.js` against `internal/server/`.
- **Build and CI consistency:** `go.mod` Go version and MyGo tool directive vs `.github/workflows/go-build.yml`, version sync between `state.go` and `mygo.json`, `TLR_TELEMETRY=0` and `TLR_TEST_BUILD` guards, checksum and Sigstore attestation checks in `scripts/build-go.ps1`.
- **Hardcoded developer paths:** scripts and CI should not depend on one developer's absolute paths; if you find one (for example the Go fallback path in `scripts/build-go.ps1`), flag it and propose a portable fallback before removing it, since it may be intentional for local builds on this machine.
