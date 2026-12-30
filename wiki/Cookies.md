# Cookies

TikTok serves a challenge page to requests that have no cookies. Without a cookie profile, live checks will usually report accounts as **offline even while they are streaming**, and some streams cannot be previewed or recorded at all. The app warns you on first launch and shows a banner until every tracked account has a profile assigned. You can continue without cookies, but some live streams may be unavailable.

## One-click cookie helper (easiest)

On the Cookies page (`Alt+3`), press **Start cookie helper**. A private TikTok window opens — log in as usual, come back and press **I'm logged in**, then **Save cookies**. The app saves the cookies and applies the profile to every tracked account automatically.

## Manual way

Install the **Cookie-Editor** extension, log in to [tiktok.com](https://www.tiktok.com), click the extension, **Export → JSON**, then paste that JSON into the form on the **Cookies** page.

## When a login expires

The app asks TikTok whether each cookie profile in use is still signed in: shortly after launch, every 6 hours, and when you change the cookies. If TikTok has ended the login you get one alert (desktop and webhook, under the error notification setting) and a **cookies expired** badge on the affected accounts. Log in again with the cookie helper to clear it. Auto-record keeps trying in the meantime.

## Security notes

The JSON contains your login session: **never share it**. Profiles are stored on this PC and sent only to TikTok, values are never shown in the app, and backups leave them out. Cookies expire, so repeat the export if checks start failing again. Cookie profiles contain login secrets, so don't share them. The app never displays them and backups leave them out on purpose.

## Storage

- `%LOCALAPPDATA%\TikTokLiveRecorder\cookies*.json` — cookie profiles
- `%LOCALAPPDATA%\TikTokLiveRecorder\gui_state.sqlite3` — accounts, settings, session history

Cookie names and values are only ever sent to TikTok. The v7.8.0 security hardening stopped sending cookie names to the UI; the profile list now reports a server-provided cookie count instead. Cookie profile edits and additions no longer disturb the other profiles. Cookie import now assigns the profile the importer actually filled.