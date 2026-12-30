# Updates

The app checks for updates at startup and every 15 minutes while it's running. It also checks when you come back to the window after a sleep. You don't have to restart to find out about a new release. When one shows up, you get a banner with **Install and restart**, **See what's new**, and **Later**.

When the app is idle, it downloads the signed update in the background. Applying it then takes just a restart. About 10 seconds after the window is hidden in the tray with no recording running, the app silently restarts into the new version in the tray. Showing the window or starting a recording resets that countdown; it resumes once the window is hidden and idle again. A recording that starts just before the restart cancels it so the app tries again once idle and hidden. A silent background update skips the one-time "What's new" popup; the notes stay available under Settings -> What's new. **See what's new** opens the release notes window for the incoming version, with a link to the release on GitHub. After a normal update restarts into a new version, that window opens once to show you what's in it. You can also read the notes for your current version under Settings -> What's new.

**Install and restart** uses the MyGo updater to apply the signed delta and restart into the new version. Releases are signed with the project update key. There's no Authenticode certificate yet, so SmartScreen may still warn on a first download. **Later** hides the banner until a newer version arrives. You can check for updates yourself or turn automatic checks off in Settings. You can still install manually from the [Releases page](https://github.com/fervids/Live-Recorder-Studio/releases/latest) (installer or portable zip), and [verify the download](Installation.md#verifying-downloads) first.

## Recording warning

Restarting for an update ends every active recording. While any recording is running, the banner names the active accounts and waits to download the update. Automatic background restarts re-check active recordings right before restarting and wait while any recording is running, including recordings started while the window is hidden in the tray. A tiny race remains at the final quit if a recording starts in the last instant. Clicking **Install and restart** opens a confirmation with **Wait for recordings** and **Update anyway**. Wait if you want to keep your capture.

The MyGo updater only talks to GitHub Releases over HTTPS from its allow-listed hosts.

## Release process (maintainer)

Bump `Version` in `internal/state/state.go` (or stamp it at build time with `-ldflags "-X github.com/fervids/Live-Recorder-Studio/internal/state.Version=X.Y.Z"`), update `README.md` and add `docs/releases/vX.Y.Z.md` with the highlights (see `docs/releases/TEMPLATE.md`). `scripts/release-notes.ps1` generates the polished GitHub release notes and `CHANGELOG.md` for MyGo's in-app notes. Commit and push a `vX.Y.Z` tag. CI checks the checksum and attaches the zip, checksum, and Sigstore attestation to the release, and the release is signed with the project update key for the signed delta auto-updater. CI bundles one pinned FFmpeg build and fails if its SHA-256 does not match; see "Updating the bundled FFmpeg" in `CONTRIBUTING.md` to change it.

## Test builds

Anything built with `TLR_TEST_BUILD=1` says so in the window title, the boot screen, a sidebar badge, and a banner. Set `TLR_TEST_BUILD=0` to keep the notice off a local build. Official release builds never carry the TEST BUILD tag.
