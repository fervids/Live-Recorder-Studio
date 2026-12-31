# Contributing

Thanks for wanting to help! This project is a Windows desktop app: a single Go binary with an embedded web UI, a loopback HTTP API, and a WebView2 window provided by [MyGo](https://github.com/egoist/mygo).

## Before you start

- Read the [README](README.md) for the user-facing overview.
- Read the [MIT License](LICENSE) and the [Contributor License Agreement](CLA.md).
- Search existing issues and pull requests - someone may already be working on your idea.
- For security vulnerabilities, use the private reporting link in [SECURITY.md](SECURITY.md) instead of a public issue.

## Contributions and license

Contributions are accepted only under the [Contributor License Agreement](CLA.md). By opening a pull request or submitting a patch, commit, or attachment, you agree to the CLA for that contribution and confirm you have the right to grant the licenses it describes. You keep copyright in your contribution; the CLA confirms that contributions are licensed under the project's MIT License.

Do not submit code, assets, or other material you cannot license this way. Third-party material must be compatible with the MIT project license and properly attributed. See [LICENSE](LICENSE) for the project and upstream notices.

## Set up a development environment

You need Go 1.27.3 or newer (see `go.mod`) and FFmpeg available for conversion and some tests.

```powershell
go run .
```

Set `TLR_HEADLESS=1` to run the loopback API without opening a window. The web UI lives in `web/` and is embedded into the binary at build time.

## Run the tests

```powershell
go vet ./...
go test ./...
```

All tests must pass before a pull request can be merged. Tests use temporary app-data directories — never point tests at your real recordings or cookies.

## Making changes

- Keep changes focused. One bug fix or one feature per pull request is easiest to review.
- Match the existing Go and web UI style; avoid new heavy dependencies without discussion.
- Never commit secrets: cookies, session tokens, webhook URLs, signing certificates, or personal data.
- If you change the web UI, check the affected flow in the app and update the relevant Go tests where API routes or state are involved.
- If you change user-facing behaviour, update the README.

## Commit messages

Use Conventional Commits for every commit:

- Subject: `type(scope): short imperative summary`, lowercase, no trailing period, up to 72 characters.
- Types: `feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`.
- Scope is optional but preferred where it helps (`admin`, `web`, `site`, `recorder`, `telemetry`).
- Body: explain why the change was needed rather than repeating the diff; wrap at 72 characters.
- Versions: every release bumps the last number. For a bigger step, add a `Release: minor` or `Release: major` line to a commit body.

Examples:

- `fix(admin): keep snapshot-less telemetry events on canonical installs`
- `feat(site): add TikTok Live Recorder landing page`

## Pull requests

1. Fork the repository and create a branch from `main`.
2. Make your change and run the tests.
3. Fill in the pull request template, including the CLA checkbox: what changed, why, and how you tested it.
4. Be responsive to review feedback - maintainers may ask for adjustments.

## Reporting bugs

Use the **Bug report** issue template and include:

- Your app version (shown at the bottom-left of the app).
- Windows version.
- Steps to reproduce and what you expected.
- A short Activity log excerpt — **remove any cookies or tokens first**.

## Feature requests

Use the **Feature request** template and explain the problem you are trying to solve, not just the solution you have in mind.

## Releases

Maintainers bump `Version` in `internal/state/state.go` and `version` in `mygo.json`, update `README.md`, add `docs/releases/vX.Y.Z.md`, then commit and push a `vX.Y.Z` tag. CI validates the build and publishes the installer, portable zip, checksum, attestation and signed update files to the GitHub release.

### Updating the bundled FFmpeg

CI bundles one exact FFmpeg build, set by `FFMPEG_VERSION` and `FFMPEG_SHA256` at the top of `.github/workflows/go-build.yml`. `scripts/fetch-ffmpeg.ps1` downloads it from [Gyan's GitHub releases](https://github.com/GyanD/codexffmpeg/releases) and stops the build if the checksum is empty or does not match. To move to a new version:

1. Pick a release on that page and download `ffmpeg-<version>-essentials_build.zip`.
2. Get the publisher's SHA-256 from [gyan.dev](https://www.gyan.dev/ffmpeg/builds/) (the `.sha256` link beside the release essentials zip of the same version).
3. Run `Get-FileHash -Algorithm SHA256 <zip>` on your download and check that it matches the publisher's value.
4. Change `FFMPEG_VERSION` and `FFMPEG_SHA256` together in one commit, push it to a branch, then run **Build Windows app (Go)** on that branch from the Actions tab to get a test build before releasing.
