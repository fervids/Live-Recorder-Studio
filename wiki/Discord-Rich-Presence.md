# Discord Rich Presence

With **Settings → Discord Rich Presence status** on, the app publishes a Discord "now playing" activity through the desktop client's local IPC socket — no Discord token, no bot, nothing leaves the PC except what Discord itself sends to its own servers. Friends see what you're doing in the Studio: browsing, watching a live preview (`Watching @creator`), or recording (`Recording @creator`, with an elapsed timer and a small LIVE-style badge), plus a **GitHub repository** button linking to this repo (and a TikTok profile button while recording or previewing one creator). It auto-connects whenever Discord is running and reconnects if Discord restarts. The Settings page shows whether Discord accepted it (`Connected to Discord`, `Waiting for Discord`, or `Discord rejected that Application ID`).

No per-user setup: Discord only accepts statuses from a registered application, so the project ships with its own — builds carry the maintainer's Application ID in `SHARED_CLIENT_ID` (`src/gui/webapp/discord_rpc.py`; an Application ID is a public identifier, not a secret), and users just tick the box. Power users who registered their own Discord app can paste its Application ID into Settings instead, and the status then appears under their app's name and artwork.

## Maintainer setup (once)

Create the application at the [Discord Developer Portal](https://discord.com/developers/applications) (its name becomes the "Playing …" title), upload `assets/live-recorder-studio-logo.png` from this repo as an artwork asset named **`logo`** plus a small red-dot image named **`live`** for the recording badge, then paste the Application ID into `SHARED_CLIENT_ID`.

## Privacy

The status only ever contains public TikTok handles — never stream URLs, filenames, paths, or cookies — and turning the setting off (or closing the app) clears it immediately.

## Quirk

Discord shows the activity buttons to other people viewing your profile, not on your own profile, so check the status from a friend's account (or a second account) to see the GitHub button. The status text and artwork link to the repository as well, and the member-list line shows the status details.

Background and sources: [`docs/research-discord-rich-presence-buttons.md`](../docs/research-discord-rich-presence-buttons.md).