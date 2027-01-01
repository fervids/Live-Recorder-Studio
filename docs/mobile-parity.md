# Mobile parity

The phone gets the desktop interface itself (`web/index.html`, `web/app.js`, `web/styles.css`), with `web/mobile.css` and `web/mobile.js` laying it out for small screens. A feature added to the desktop reaches the phone without a second implementation.

## Audit of the first phone page

The first version was a separate page with one list. It had creator status and Record/Stop only. Everything else in the table below was missing.

## Desktop features and how each works on a phone

| Area | Desktop features | On a phone |
|---|---|---|
| Navigation | Sidebar with 8 pages, Alt+1 to 8 | Bottom bar (Studio, Accounts, Recordings, Activity) and a **More** drawer holding the whole sidebar |
| Top bar | Quick add by @username or URL, connection state, test and update banners | One row; **+** opens quick add; banners stacked |
| Studio | Live preview, quality, sound, fullscreen, record, check, open on TikTok | One column, full-width player and buttons |
| Studio | Live now strip, Multiview grid, add to Multiview, check all | Wrapped toolbar; Multiview in 2 columns (3 or 4 sideways); at most 4 autoplaying tiles |
| Studio | Live chat and coins | Laid over the video (beside it sideways), with a button to hide it |
| Studio | Sessions, tracked list | Stacked cards under the player |
| Accounts | Table, select and bulk actions, auto-record, chat, check, record, details, cookies check, remove, drag to reorder | One card per creator; row menu is a bottom sheet; **Move up / Move down** replaces dragging |
| Cookies | Helper, paste, list, edit, delete | Stacked forms. Saved values stay on the PC: editing replaces them |
| Recordings | Search, sort, select, bulk delete, optimize, repair, player, editor, export, reveal | One card per file, plus **Download** to the phone |
| Player | Play, frame and second steps, speed, zoom and pan, filmstrip, viewer graph, saved chat, gifters | Full screen; chat under the video; pinch to zoom, drag to pan |
| Editor | Trim handles, filmstrip, set start/end, preview, precise or fast save | Full screen; larger handles dragged by finger |
| Stats | Totals, comparison chart, viewer charts, session timeline, request counters, CSV export | Two-column totals; wide charts scroll sideways |
| Activity | Log, clear | Wrapped lines |
| Settings | Recording, automation, notifications, integrations, request shaping, appearance and updates, privacy, filter, health, backup, update, notes | Section chips across the top; one column; save bar above the bottom bar |
| Feedback | Categories, message, replies | One column |
| Dialogs | Confirmations, release notes, cookie gate and helper | Bottom sheets or full screen |

## Stays on the PC

| Feature | Why |
|---|---|
| FFmpeg path | It names a program the PC runs. A hijacked phone session must not choose it. |
| Network (`\\server`) output folders | Opening one sends the PC's Windows login to that server. Local paths can be typed from the phone. |
| Reading saved cookies, Euler key, proxy and webhook values | They would cross the network unencrypted. The phone can replace or remove them. |
| Folder picker | It is a window on the PC. The path can be typed. |
| Logging in through the cookie helper | The helper opens a browser window on the PC. The phone can start, save and cancel it. |
| Phone access switch and pairing code | A phone cannot grant itself or others access. |
| Browser pop-up notifications | Browsers only allow them over HTTPS. The PC and webhook notifications still work. |

The Mica window material applies to the PC window only; Liquid Glass and every theme apply on the phone too.

## How the server limits it

`internal/server/phone.go` accepts a paired phone on the local network, checks the request against an allowlist of routes, then hands it to the same handlers the desktop uses. A route added to the desktop API stays closed to phones until it is added to the allowlist.
