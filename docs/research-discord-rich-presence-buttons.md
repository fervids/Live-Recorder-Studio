# Discord Rich Presence buttons over local IPC — research note

Date of sources checked: 14 December 2026. Scope: primary Discord sources only
(Discord developer documentation, the `discord/discord-api-docs` GitHub repo,
the Discord changelog, Discord developer help-center articles, and the Social
SDK reference). The `pypresence` source was used only as a secondary cross-check
of payload construction. Blog posts, Stack Overflow and community docs were not
relied on; anything that could only be found there is labelled **unconfirmed**.

Local reference point (read, not edited): this app builds its activity in
`src/gui/webapp/discord_rpc.py` (`build_activity`). It sends `details`, `state`,
`timestamps.start`, `assets {large_image, large_text[, small_image, small_text]}`,
`buttons`, and `instance: false`, plus `party {id, size}` only in the
multi-recording state. It does **not** send `type`, `status_display_type`,
`name`, `secrets`, or any `*_url` field. The GitHub button it sends complies
with the documented limits: label `"GitHub repository"` is 18 characters and
`https://github.com/fervids/TikTokLiveRecorderStudio` is 51 characters,
against limits of 1–32 and 1–512 respectively (see Q2).

Tags used below: **CONFIRMED** = stated in a primary source; **INFERENCE** =
follows from primary sources but is not stated in so many words; **UNCONFIRMED**
= no primary source found.

---

## Verdict (short)

1. **Do not conclude the buttons are broken, removed, or gated until the
   owner's own view is discounted.** Discord's current Social SDK guides state
   twice, in primary documentation, that custom buttons are *not visible to
   the user whose presence it is* — only other users viewing that profile can
   see them, and testing requires a second account or a friend
   ([Setting Rich Presence](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence);
   [How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
   If the end user checked their own profile in their own client, seeing no
   button is the documented behaviour, not a bug.
2. **Buttons are a documented, current feature of the Activity payload.**
   The Activity Object documents `buttons` as "Custom buttons shown in the
   Rich Presence (max 2)", each `{label (1–32 chars), url (1–512 chars)}`
   ([Gateway Events — Activity Object](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-buttons)),
   and the RPC `SET_ACTIVITY` command takes that same Activity object as its
   `activity` argument ([RPC — SET_ACTIVITY](https://docs.discord.com/developers/topics/rpc#setactivity)).
   **INFERENCE:** since the local-IPC command and the Social SDK ultimately
   publish the same Activity object to the same client, buttons set over raw
   IPC should render the same way. No primary source states that sentence
   explicitly for raw IPC, so this remains an inference to be confirmed by
   the second-account test in Practical options below.
3. **No primary source ties button display to app verification, to a
   `metadata`/`button_urls` field, to activity `flags`, or to `secrets`.**
   Verification in Discord's docs gates discovery and monetisation, not
   presence fields ([Enabling Discovery](https://docs.discord.com/developers/discovery/enabling-discovery));
   unauthenticated desktop Rich Presence requires only a running Discord
   client and a valid Application ID
   ([Setting Rich Presence — Rich Presence Without Authentication](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)).
   The app's label/URL are within documented limits.
4. **Two documented suppressors do exist** and must be checked before blaming
   the transport: (a) self-view invisibility (above), and (b) when game
   invites/Join are enabled, *"the join button will take precedence over any
   custom buttons you may have. Your custom buttons will not show"*
   ([How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
   This app sets no `secrets.join`, so per documented invite requirements it
   should not be joinable — but the multi-recording `party` state should be
   tested separately (Q1/Q5).
5. **No documented removal of buttons for local IPC was found.** The
   changelog shows buttons being *added* to the Social SDK in May 2025 and
   clickable field URLs being added in July 2025 (Q3). If a second-account
   test still shows nothing on desktop, the documented fallback is the
   clickable-field URLs (`details_url`, `state_url`, `large_url`,
   `small_url`), which appear in Discord's own `SET_ACTIVITY` example
   payload ([RPC — SET_ACTIVITY example](https://docs.discord.com/developers/topics/rpc#setactivity);
   [Change Log — Clickable Links and Customizable Statuses in Rich Presence](https://docs.discord.com/developers/change-log)).

---

## Q1. Does the current desktop client render clickable buttons for activities set via local IPC `SET_ACTIVITY`? Where, and under what conditions?

### What is confirmed

- **Buttons are displayed on the rich presence / activity card, and open the
  URL in the viewer's browser.** The Social SDK changelog for 1.2 (5 May 2025)
  says: "Added support for adding custom buttons on **activity cards** via
  `Activity::AddButton`"
  ([Change Log — Discord Social SDK Release 1.2](https://docs.discord.com/developers/change-log)).
  The Social SDK `Activity` reference says: "You can also specify up to two
  custom buttons to display on the rich presence. These buttons will open the
  URL in the user's default browser"
  ([discordpp::Activity](https://discord.com/developers/docs/social-sdk/classdiscordpp_1_1Activity.html)).
  The Setting Rich Presence guide makes the same point: up to two buttons,
  "a direct call to action for anyone viewing the presence — link out to your
  game's store page, website, or community server"
  ([Setting Rich Presence — Setting Buttons](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)).
- **Rich Presence in general** is shown on user profiles, in the friends
  list, and in server member lists
  ([Setting Rich Presence — Understanding Rich Presence](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)),
  and: "This information will appear wherever the player's profile is visible,
  like in friend lists, server member lists, or profile popups"
  ([How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
- **The member-list row itself only carries a one-line status text.** Which
  field that line shows is controlled by `status_display_type`
  (0 = `name`, 1 = `state`, 2 = `details`)
  ([Gateway Events — Status Display Types](https://docs.discord.com/developers/events/gateway-events#activity-object-status-display-types)).
  **INFERENCE:** buttons belong to the expanded activity/profile card, not to
  the compact member-list row. A user scanning the member list, or looking at
  the one-line status under a name, would not see buttons; they appear when
  another user opens the profile/activity card. This matches the "activity
  cards" wording above and the guide's profile screenshots
  ([How Do I Get My Game Seen? — Adding Buttons to Rich Presence](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
- **Condition: the presence owner must have activity sharing enabled.**
  Rich Presence displays data "when they have activity sharing enabled"
  ([Rich Presence overview](https://docs.discord.com/developers/platform/rich-presence);
  [How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
- **Condition: the viewer must not be the owner.** "Buttons are only visible
  to **other users** — you cannot see buttons on your own Rich Presence. To
  test that your buttons are working, use a second account or ask a friend to
  view your profile"
  ([Setting Rich Presence — Setting Buttons tip](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence));
  repeated as "Unlike the other Rich Presence fields, you can't see buttons on
  your own Rich Presence, only other players can"
  ([How Do I Get My Game Seen? — Adding Buttons tip](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
  **CONFIRMED for the Social SDK path.** Whether the desktop client applies
  the identical self-hiding to a raw-IPC presence is **UNCONFIRMED** in so
  many words — but the rendering client is the same, so it is the first
  hypothesis to eliminate, and it costs nothing to test.
- **Condition: Join/invites must not be taking precedence.** "When using
  invites with Rich Presence the join button will take precedence over any
  custom buttons you may have. Your custom buttons will not show."
  ([How Do I Get My Game Seen? — Enabling Game Invites tip](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
  Documented invite enablement requires party information **and** a join
  secret (and, in the Social SDK, supported platforms)
  ([Managing Game Invites](https://docs.discord.com/developers/discord-social-sdk/development-guides/managing-game-invites)).
  This app sends no `secrets.join`, so on documented requirements it is not
  joinable; the `party {id, size}`-only multi-recording state is nonetheless
  worth testing separately, because how the desktop client derives the Join
  affordance from a raw-IPC payload is **UNCONFIRMED**.
- **Publishing-side platform limits (unauthenticated RPC):** desktop, and
  Android from Social SDK 1.10; not iOS, console, or web
  ([Setting Rich Presence — Rich Presence Without Authentication](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)).
  This constrains *publishing* without authentication. **UNCONFIRMED:** no
  primary source found enumerates on which *viewing* clients (desktop / web /
  mobile) custom activity buttons render.

### The raw-IPC question specifically

- Discord documents local IPC transport (Windows `\\.\pipe\discord-ipc-{n}`),
  the opcode-0 HANDSHAKE with `v` + `client_id`, and frames thereafter
  ([RPC — RPC over IPC](https://docs.discord.com/developers/topics/rpc)).
- `SET_ACTIVITY` is documented as: args `{pid, activity}`, where `activity`
  is the Activity object from Gateway Events — the same object whose
  structure includes `buttons`
  ([RPC — SET_ACTIVITY](https://docs.discord.com/developers/topics/rpc#setactivity);
  [Gateway Events — Activity Object](https://docs.discord.com/developers/events/gateway-events#activity-object)).
- **INFERENCE:** a `buttons` array sent over raw IPC should therefore be
  accepted and rendered exactly as the Social SDK renders it, because there
  is one Activity Object and one client. The pypresence test reported in the
  brief (server echoing `buttons`/`button_urls`) is consistent with server
  acceptance, but a `SET_ACTIVITY` response echo proves acceptance/storage,
  not client rendering — rendering is a client-side step no primary source
  describes field-by-field for the IPC path. **UNCONFIRMED** until tested
  from a second account.
- One uncontrolled difference between the reported pypresence test and this
  app is worth noting as a test variable, not a documented requirement:
  pypresence defaults `type` to Playing (0) and `status_display_type` to
  Name (0) in every payload it builds
  ([pypresence payloads.py](https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/payloads.py)),
  and its `Client.set_activity` defaults `instance=True`
  ([pypresence client.py](https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/client.py)).
  This app sends neither `type` nor `status_display_type` and sends
  `instance: false`. No primary source makes any of those a precondition for
  buttons (Q2), but "add `type: 0`" is a cheap one-variable experiment (§
  Practical options).

## Q2. Documented constraints for activity buttons; required sibling fields; verification/type requirements

| Constraint | Documented value | Source |
|---|---|---|
| Max buttons | 2 ("max 2") | [Activity Object — `buttons?`](https://docs.discord.com/developers/events/gateway-events#activity-object) |
| Label | 1–32 characters, "Text shown on the button" | [Activity Buttons](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-buttons) |
| URL | 1–512 characters, "URL opened when clicking the button" | [Activity Buttons](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-buttons) |
| Sending form | Array of `{label, url}` objects. On receipt over the gateway it collapses to an array of label strings, and "Bots cannot access a user's activity button URLs" | [Activity Buttons](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-buttons) |
| Bot presences | "Bot users are only able to set `name`, `state`, `type`, and `url`" — i.e. gateway bot presence cannot set buttons at all. This does not apply to a user presence published via their desktop client over IPC | [Activity Object note](https://docs.discord.com/developers/events/gateway-events#activity-object) |

Sibling fields, one by one:

- **`type`** — In the Activity Structure table `type` is one of the few
  fields *not* marked optional (`name`, `type`, `created_at` carry no `?`;
  `buttons?`, `details?`, `state?` etc. do)
  ([Activity Structure](https://docs.discord.com/developers/events/gateway-events#activity-object)).
  For `SET_ACTIVITY` specifically it is limited to Playing (0), Listening
  (2), Watching (3), Competing (5)
  ([RPC — SET_ACTIVITY](https://docs.discord.com/developers/topics/rpc#setactivity);
  [Change Log — Supported Activity Types for SET_ACTIVITY](https://docs.discord.com/developers/change-log)).
  **No primary source ties buttons to any particular type**, and Discord's
  own RPC example payload omits `type` entirely while including other
  fields ([RPC — Example Set Activity Payload](https://docs.discord.com/developers/topics/rpc#setactivity)).
  The Social SDK guidance is that games should use Playing
  ([Setting Rich Presence](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence);
  [discordpp::Activity — Type](https://discord.com/developers/docs/social-sdk/classdiscordpp_1_1Activity.html)).
  Verdict on `type`: not a documented button precondition; sending `0` is
  harmless alignment with the documented structure and with pypresence.
- **`status_display_type`** — Optional (`status_display_type?`). It only
  "controls which field is displayed in the user's status text in the member
  list" (0 name / 1 state / 2 details)
  ([Activity Structure](https://docs.discord.com/developers/events/gateway-events#activity-object);
  [Status Display Types](https://docs.discord.com/developers/events/gateway-events#activity-object-status-display-types)).
  **Not** a button requirement; it only changes the one-line member-list text.
- **`metadata` / `button_urls`** — **Absent from the official Activity
  Structure.** The documented structure has no `metadata` field
  ([Activity Structure](https://docs.discord.com/developers/events/gateway-events#activity-object)),
  and Gateway Events warns: "assume that undocumented fields are not
  supported for apps, and their format and data may change at any time"
  ([Gateway Events — introduction](https://docs.discord.com/developers/events/gateway-events)).
  The `button_urls` seen in the reported pypresence response echo is
  therefore best treated as server-internal normalisation of the documented
  `{label, url}` input, not as an input this app must send. Sending an
  undocumented `metadata` object is **UNCONFIRMED** and not recommended on
  primary evidence.
- **`flags`** — Optional integer, "describes what the payload includes".
  The full documented flag list is INSTANCE (1<<0), JOIN (1<<1), SPECTATE
  (1<<2), JOIN_REQUEST (1<<3), SYNC (1<<4), PLAY (1<<5),
  PARTY_PRIVACY_FRIENDS (1<<6), PARTY_PRIVACY_VOICE_CHANNEL (1<<7),
  EMBEDDED (1<<8) — **there is no button flag**
  ([Activity Flags](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-flags)).
  So there is no documented flag to set to "enable" buttons. (The documented
  `instance` boolean corresponds to the INSTANCE flag; nothing links it to
  buttons.)
- **`secrets`** — Only `join` / `spectate` / `match`, "Secrets for Rich
  Presence joining and spectating"
  ([Activity Secrets](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-secrets)).
  Required for Join/Spectate actions (legacy requirements table: Join needs
  `party.id`, party size, `secrets.join`; Spectate needs `secrets.spectate`)
  ([Game SDK — Activity Action Field Requirements](https://docs.discord.com/developers/developer-tools/game-sdk)),
  and per Q1 a working Join would *displace* custom buttons. Not a button
  requirement — if anything, the opposite.
- **`party`** — `id?` + `size?` [current, max]
  ([Activity Party](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-party)).
  Only affects party-size display and, with a join secret, invites. The
  Embedded guide notes the `(1 of max_party)` badge renders only when a
  party field is provided
  ([Setting a User's Rich Presence — Embedded App SDK](https://docs.discord.com/developers/rich-presence/using-with-the-embedded-app-sdk)).
- **Verified application?** No primary source found making verification a
  precondition for Rich Presence buttons (or for Rich Presence generally).
  App Verification is documented as the gate for **discovery** (App Directory
  / App Launcher) and enables monetisation features
  ([Enabling Discovery](https://docs.discord.com/developers/discovery/enabling-discovery)).
  The "verified vs unverified" distinction on the developer help centre is
  about **embedded Activities** (iframe apps playable in Discord): unverified
  ones are restricted to team/testers and servers under 25 members, verified
  ones are open to everyone — a launch/visibility gate for a different
  feature, not for a desktop app's presence
  ([What are Verified and Unverified Activities?](https://support-dev.discord.com/hc/en-us/articles/26576097154199-What-are-Verified-and-Unverified-Activities)).
  Unauthenticated desktop Rich Presence is documented with only two
  requirements — Discord client running, valid Application ID
  ([Setting Rich Presence — Rich Presence Without Authentication](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)).
  **UNCONFIRMED** in the strict sense (absence of a gating statement is not
  proof of absence in the client), but there is no documented verification
  requirement to act on, and pursuing verification would not be evidence-based
  as a fix for buttons.

## Q3. Has Discord changed/removed button rendering for local-IPC activities?

Timeline from the official changelog (searching it for `SET_ACTIVITY`,
buttons and `AddButton` returns the entries below; no entry announcing a
removal of button rendering was found):

| Date | Entry | Relevance |
|---|---|---|
| 9 Nov 2017 | "New Feature: Rich Presence" — includes "Displaying 'Spectate' and 'Ask to Join' buttons on users' profiles" ([Change Log](https://docs.discord.com/developers/change-log)) | These are the built-in Join/Spectate affordances, **not** custom URL buttons. Do not conflate. |
| 29 Apr 2019 | "Deprecation of Discord-RPC Rich Presence SDK" in favour of the then-new GameSDK ([Change Log](https://docs.discord.com/developers/change-log)) | Deprecates a specific C++ SDK implementation. The raw IPC/RPC protocol itself is still documented today ([RPC](https://docs.discord.com/developers/topics/rpc)). |
| 9 Nov 2022 | GameSDK feature deprecation (Achievements, Applications, Voice, Images, Lobbies, Networking, Relationships, Storage, Store decommissioned 2 May 2023); "You'll still be able to use the GameSDK to integrate Rich Presence…" ([Change Log](https://docs.discord.com/developers/change-log)) | Activities/Rich Presence explicitly **not** in the deprecated list. |
| 25 Jul 2024 | "`SET_ACTIVITY` RPC command… updated to support 3 additional activity types: Listening (2), Watching (3), Competing (5). Previously, it only accepted Playing (0)" ([Change Log](https://docs.discord.com/developers/change-log)) | Expansion of the RPC command, not a restriction. |
| 17 Mar 2025 | "Introducing the Discord Social SDK" ([Change Log](https://docs.discord.com/developers/change-log); [release notes](https://discord.com/developers/docs/social-sdk/release_notes.html)) | Successor SDK; see Q4. |
| 5 May 2025 | Social SDK 1.2: "Added support for adding custom buttons on activity cards via `Activity::AddButton`" ([Change Log](https://docs.discord.com/developers/change-log); [Social SDK Release Notes](https://discord.com/developers/docs/social-sdk/release_notes.html)) | Custom buttons are a *newly added* SDK capability in 2025 — recent, not removed. Note this dates the SDK API, not necessarily the wire field, which is documented in the Activity Object. |
| 17 Jul 2025 | "Clickable Links and Customizable Statuses in Rich Presence": clickable links on state/details/large/small image, and choice of member-list status field; "also available through the Embedded App SDK" ([Change Log](https://docs.discord.com/developers/change-log)) | The `*_url` fields and `status_display_type` are 2025 additions to the documented Activity Object — the basis for the fallback in Q5. |
| 13 Aug 2025 | Social SDK 1.5: additional activity types + "new clickable URL fields and additional user status customization" ([Social SDK Release Notes](https://discord.com/developers/docs/social-sdk/release_notes.html)) | Consistent with the July 2025 changelog entry. |

**Documented vs anecdote:** documented behaviour is expansion, not removal.
No changelog entry, docs change, or migration article found in primary
sources announces reduced/removed button rendering for local-IPC activities.
Claims circulating in third-party content that "Discord removed rich
presence buttons" could not be confirmed from a primary source and are
**UNCONFIRMED**. Equally, no primary source contains the sentence "custom
buttons render for raw-IPC `SET_ACTIVITY` just as they do via the Social
SDK" — that equivalence is an **INFERENCE** (same Activity Object, same
client) awaiting the empirical test below. The honest summary is: *nothing
documented broke this; the two documented reasons a user sees no button
(self-view, Join precedence) and the "wrong surface" reason (member-list
one-liner instead of the expanded card) must be eliminated first.*

One more documented wrinkle: the Embedded App SDK's `setActivity()` partial
object table omits `buttons` entirely ("Some were left out since they don't
have an effect for Activities"), and the best-practices guide notes that for
Embedded Activities "the Ask to Join button is always present"
([Embedded setActivity fields](https://docs.discord.com/developers/rich-presence/using-with-the-embedded-app-sdk);
[Best Practices](https://docs.discord.com/developers/rich-presence/best-practices)).
That is about iframe Activities inside Discord — a different surface from a
desktop app publishing presence over IPC — but it is a reminder that Discord
treats the built-in Join/Ask-to-Join affordance as the primary button on
some surfaces.

## Q4. Status of the Discord Game SDK; do buttons behave differently there vs raw IPC?

- **The Game SDK is archived/legacy, not removed.** Its docs are tagged
  `LEGACY`, hidden and noindexed, headed: "**The Game SDK has been
  archived.** We recommend using the Discord Social SDK for new projects.
  Existing projects using the Game SDK will continue to work"
  ([Game SDK documentation](https://docs.discord.com/developers/developer-tools/game-sdk)).
  Discord's migration article (13 Aug 2025) says the Legacy Game SDK "is no
  longer being maintained" and recommends migrating to the Social SDK for
  rich presence features
  ([Migrating from the Legacy Game SDK to the Discord Social SDK](https://support-dev.discord.com/hc/en-us/articles/30125671534359-Migrating-from-the-Legacy-Game-SDK-to-the-Discord-Social-SDK)).
  The RPC docs likewise recommend the Social SDK "for new projects"
  ([RPC over IPC](https://docs.discord.com/developers/topics/rpc)).
- **Only some Game SDK features were decommissioned** (May 2023 list in Q3);
  Rich Presence/Activities were explicitly retained then
  ([Change Log — GameSDK Feature Deprecation](https://docs.discord.com/developers/change-log)).
- **Buttons were never part of the legacy Game SDK's Activity API.** Its
  documented Activity Struct has `applicationId` (read-only), `name`
  (read-only), `state`, `details?`, `timestamps?`, `assets?`, `party?`,
  `secrets?`, `instance?` — no `buttons`, no `*_url` fields, no
  `status_display_type`
  ([Game SDK — Activity Struct](https://docs.discord.com/developers/developer-tools/game-sdk)).
  Its assets struct likewise has no URL fields (large/small image + text only)
  ([Game SDK — ActivityAssets Struct](https://docs.discord.com/developers/developer-tools/game-sdk)).
  And `ActivityType` in that SDK is receive-only: a type sent in a payload
  "will be discarded and will not change anything in the client"
  ([Game SDK — ActivityType Enum note](https://docs.discord.com/developers/developer-tools/game-sdk)).
  So on the legacy path, custom URL buttons were simply not expressible via
  the SDK — a stronger statement than "they stopped rendering".
- **The Social SDK can set buttons** (`Activity::AddButton`, since 1.2;
  up to two, opening in the default browser)
  ([discordpp::Activity](https://discord.com/developers/docs/social-sdk/classdiscordpp_1_1Activity.html);
  [Release Notes](https://discord.com/developers/docs/social-sdk/release_notes.html)),
  **including without authentication on desktop**: "Rich Presence can be set
  without authentication… directly communicating with a running Discord
  client through RPC", requiring only the client running and a valid
  Application ID
  ([Setting Rich Presence — Rich Presence Without Authentication](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)).
  **INFERENCE:** that unauthenticated mode is, under the hood, the same local
  RPC path this app uses by hand — which is why the buttons documented for
  that mode are expected to behave the same over raw IPC. What the SDK may
  additionally synthesise on the wire (internal fields, flags) is not
  documented (**UNCONFIRMED**), which is precisely why the one-variable
  payload experiments below are worthwhile before considering an SDK
  migration — itself a large step for a Python desktop app, since the
  documented Social SDK integrations are C++, Unity and Unreal
  ([Setting Rich Presence](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence);
  [How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).

## Q5. Alternatives to surface the repo link if buttons don't display

| Mechanism | Documented? | Clickable to repo? | Notes / catches |
|---|---|---|---|
| `details_url` / `state_url` (sibling of the text) | Yes — "URL that is linked when clicking on the details text" / state text ([Activity Structure](https://docs.discord.com/developers/events/gateway-events#activity-object)); shown in Discord's RPC `SET_ACTIVITY` example ([RPC example](https://docs.discord.com/developers/topics/rpc#setactivity)); Social SDK: "these URLs will make the corresponding image/text into clickable links" ([Setting Field URLs](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)); added 17 Jul 2025 ([Change Log](https://docs.discord.com/developers/change-log)) | Yes | Best documented fallback: keep human text in `details`/`state`, put the repo URL in `details_url` (and/or `state_url`). Social SDK reference bounds these URLs at 2–256 characters — the 51-char repo URL fits ([discordpp::Activity — DetailsUrl/StateUrl](https://discord.com/developers/docs/social-sdk/classdiscordpp_1_1Activity.html)). Whether field links are also hidden from the owner themselves is **UNCONFIRMED** (the self-hide tip is documented only for buttons) — test from both accounts. |
| `assets.large_url` / `assets.small_url` | Yes — "URL that is opened when clicking on the large/small image" ([Activity Assets](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-assets)); in the RPC example ([RPC example](https://docs.discord.com/developers/topics/rpc#setactivity)) | Yes (via the artwork) | Clicking the app logo/artwork opens the repo. Less discoverable than a labelled button; combine with `details_url` if wanted. |
| Literal URL text inside `details`/`state` | No primary source found stating bare URL text in presence fields auto-links (**UNCONFIRMED**) | Unknown | Discord advises `details`/`state` be one-line snippets, not sentences ([Best Practices](https://docs.discord.com/developers/rich-presence/best-practices)); a 51-char URL eats the line and truncates. Last resort only, and verify clickability empirically. |
| `large_text` / `small_text` containing the URL | Yes as hover text only: "Text displayed when hovering over the large image" ([Activity Assets](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-assets)) | No (hover tooltip, not documented as clickable) | Surfaces the URL to a hovering viewer on the profile card; weak, but harmless. Note this app already uses `large_text` for the app name. |
| `status_display_type: 2` (Details) | Yes — member-list status line shows `details` instead of the app name ([Status Display Types](https://docs.discord.com/developers/events/gateway-events#activity-object-status-display-types); [Configuring Status Text](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)) | No by itself | Improves member-list discoverability of whatever `details` says; pairs with `details_url`. Default (0/omitted) shows the application name. |
| Invite cover image (`assets.invite_cover_image`) | Yes — "Displayed as a banner on a Game Invite" ([Activity Assets](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-assets)); optional, falls back to the portal's Rich Presence Invite Image ([Managing Game Invites — cover image](https://docs.discord.com/developers/discord-social-sdk/development-guides/managing-game-invites)) | No — it is invite artwork, not a link | Only appears inside a game-invite flow, which requires party + `secrets.join` (+ supported platforms in the SDK) ([Managing Game Invites](https://docs.discord.com/developers/discord-social-sdk/development-guides/managing-game-invites)). Not a repo-link mechanism, and enabling invites brings the Join button, which displaces custom buttons (Q1). |
| Join button via `party` + `secrets.join` | Yes, as an invite/join affordance ([Managing Game Invites](https://docs.discord.com/developers/discord-social-sdk/development-guides/managing-game-invites); [RPC — ACTIVITY_JOIN](https://docs.discord.com/developers/topics/rpc)) | No — it delivers the join secret to the publisher's app / launches the app; it does not open a browser URL | Documented purpose is joining a session, not external browsing. Repurposing `secrets.join` as a URL would be undocumented misuse, would hide the GitHub button (Join precedence), and would promise "join my game" semantics this app cannot fulfil. Not recommended. |

Nothing else in the documented Activity Object surfaces an external link
from the activity: the remaining fields are timestamps, party size,
secrets, emoji (custom status only), and the stream `url` (validated only
for type 1 Streaming, Twitch/YouTube only)
([Activity Structure](https://docs.discord.com/developers/events/gateway-events#activity-object);
[Activity Types note](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-types)).

---

## Practical options for this app (ordered)

1. **Run the second-account test before changing any code.** Publish the
   current presence, then from a *different* Discord account (friend, or a
   test account — Discord itself advises a separate test account for
   presence work ([Rich Presence overview](https://docs.discord.com/developers/platform/rich-presence)))
   open the publisher's profile/activity card — from a DM, a member-list
   click-through to the profile, or the friends list — and look at the
   expanded card, not the member-list one-liner and not the owner's own
   client
   ([Setting Rich Presence tip](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence);
   [How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
   - If the button shows: works as documented. Close the report as
     self-view invisibility, and say so in user-facing help ("buttons are
     visible to your friends, not on your own profile").
   - Test the idle/single-recording state (button only) separately from the
     multi-recording state (the one with `party`), since Join precedence is
     the other documented suppressor.
2. **If the second account sees no button, run one-variable payload
   experiments** (each from the second account), in this order:
   a. Add `"type": 0` — aligns with the documented Activity Structure
      (where `type` is not marked optional), with `SET_ACTIVITY`'s allowed
      set, and with pypresence's default
      ([Activity Structure](https://docs.discord.com/developers/events/gateway-events#activity-object);
      [pypresence payloads.py](https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/payloads.py)).
      Harmless if it changes nothing.
   b. Try `instance: true` (pypresence's default) as a separate variable —
      **UNCONFIRMED** theory, listed only because it differs between the
      working-echo test and the app
      ([pypresence client.py](https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/client.py)).
   c. In the multi-recording state, try dropping `party` (or keeping the
      count in `state` text only) to eliminate any Join-affordance
      derivation from `party{id,size}` without a join secret —
      **UNCONFIRMED** mechanism, but the documented Join-precedence rule
      makes this state the prime suspect if (1) shows buttons in other
      states.
   Do not send an undocumented `metadata`/`button_urls` object on the basis
   of the response echo (Q2); the gateway docs explicitly warn against
   relying on undocumented fields
   ([Gateway Events](https://docs.discord.com/developers/events/gateway-events)).
3. **Add the documented clickable-field fallback regardless of the button
   outcome**: set `details_url` (and optionally `assets.large_url`) to the
   repo URL while keeping the human-readable `details` text. These fields
   are in Discord's own `SET_ACTIVITY` example and were added to the
   documented object in July 2025
   ([RPC example](https://docs.discord.com/developers/topics/rpc#setactivity);
   [Change Log, 17 Jul 2025](https://docs.discord.com/developers/change-log)).
   They give viewers a clickable path to the repo even on clients/surfaces
   where buttons don't render, and they coexist with `buttons`. If member-list
   visibility matters, `status_display_type: 2` makes the member list show
   `details` (the clickable line) instead of the app name
   ([Status Display Types](https://docs.discord.com/developers/events/gateway-events#activity-object-status-display-types)).
4. **Keep buttons in the payload even if they prove unreliable on some
   surface** — they are within documented limits, the server echoes them,
   and where they render they are the clearest call to action
   ([Activity Buttons](https://docs.discord.com/developers/events/gateway-events#activity-object-activity-buttons)).
   Just don't promise users they'll see them on their own profile.
5. **Do not chase verification, and do not build an invite/Join flow to
   surface the repo.** Verification gates discovery/monetisation, not
   presence buttons
   ([Enabling Discovery](https://docs.discord.com/developers/discovery/enabling-discovery)),
   and a Join flow would displace the custom buttons while delivering a
   join secret rather than opening a URL
   ([Managing Game Invites](https://docs.discord.com/developers/discord-social-sdk/development-guides/managing-game-invites);
   [How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)).
6. **Only if the second-account test fails across the board** (no buttons
   *and* no clickable field URLs over raw IPC — both documented for the
   Activity Object) consider whether the Social SDK's unauthenticated RPC
   mode does something on the wire that hand-rolled IPC doesn't
   ([Setting Rich Presence — without authentication](https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence)).
   That is a native (C++/Unity/Unreal) integration
   ([How Do I Get My Game Seen?](https://docs.discord.com/developers/game-development/how-to-get-your-game-seen)),
   i.e. a major project for this Python app, justified only by that
   empirical failure. The raw-IPC protocol itself remains documented and
   supported ([RPC over IPC](https://docs.discord.com/developers/topics/rpc)).

### What remains genuinely unconfirmed

- Whether the desktop client hides custom buttons from the owner for
  *raw-IPC* presences exactly as documented for Social SDK presences
  (expected, by same-client inference; test in step 1).
- Whether any wire field the Social SDK synthesises internally is required
  by the client for button rendering over raw IPC (no documented field
  exists for this; test in step 2).
- Button rendering by viewing platform (desktop/web/mobile) — no primary
  source found (Q1).
- Whether a literal URL typed into `details`/`state` renders clickable
  (no primary source; test only if needed) (Q5).

## Sources

Primary (Discord-operated):

- Gateway Events / Activity Object: <https://docs.discord.com/developers/events/gateway-events>
  (repo source: <https://github.com/discord/discord-api-docs/blob/main/developers/events/gateway-events.mdx>)
- RPC / local IPC / `SET_ACTIVITY`: <https://docs.discord.com/developers/topics/rpc>
  (repo source: <https://github.com/discord/discord-api-docs/blob/main/developers/topics/rpc.mdx>)
- Change Log: <https://docs.discord.com/developers/change-log>
  (repo source: <https://github.com/discord/discord-api-docs/blob/main/developers/change-log.mdx>)
- Rich Presence overview: <https://docs.discord.com/developers/platform/rich-presence>
- Setting Rich Presence (Social SDK guide): <https://docs.discord.com/developers/discord-social-sdk/development-guides/setting-rich-presence>
- How Do I Get My Game Seen?: <https://docs.discord.com/developers/game-development/how-to-get-your-game-seen>
- Managing Game Invites: <https://docs.discord.com/developers/discord-social-sdk/development-guides/managing-game-invites>
- Rich Presence Best Practices: <https://docs.discord.com/developers/rich-presence/best-practices>
- Setting a User's Rich Presence (Embedded App SDK): <https://docs.discord.com/developers/rich-presence/using-with-the-embedded-app-sdk>
- Game SDK (legacy/archived): <https://docs.discord.com/developers/developer-tools/game-sdk>
  (repo source: <https://github.com/discord/discord-api-docs/blob/main/developers/developer-tools/game-sdk.mdx>)
- Social SDK `Activity` reference: <https://discord.com/developers/docs/social-sdk/classdiscordpp_1_1Activity.html>
- Social SDK Release Notes: <https://discord.com/developers/docs/social-sdk/release_notes.html>
- Enabling Discovery (verification): <https://docs.discord.com/developers/discovery/enabling-discovery>
- Migrating from the Legacy Game SDK (developer help centre): <https://support-dev.discord.com/hc/en-us/articles/30125671534359-Migrating-from-the-Legacy-Game-SDK-to-the-Discord-Social-SDK>
- Verified vs Unverified Activities (developer help centre): <https://support-dev.discord.com/hc/en-us/articles/26576097154199-What-are-Verified-and-Unverified-Activities>

Secondary cross-check (payload construction only):

- pypresence `payloads.py`: <https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/payloads.py>
- pypresence `client.py`: <https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/client.py>
- pypresence `types.py`: <https://raw.githubusercontent.com/qwertyquerty/pypresence/master/pypresence/types.py>

Local code inspected (read-only): `src/gui/webapp/discord_rpc.py`.
