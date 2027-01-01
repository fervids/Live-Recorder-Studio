/* Browser demo: runs the app's real web/ UI with invented data. This file stands
   in for the local Go server, so nothing is recorded, sent or saved.
   site/deploy.ps1 loads it before app.js; site/demo/check.mjs fails the build
   when app.js calls a route this file does not know. */
"use strict";
(() => {
  const now = () => Date.now() / 1000;
  const t0 = now(), HOUR = 3600, DAY = 86400, MB = 1048576;
  const clip = (name, ext) => `/demo/clips/${name}.${ext}`;
  const OUT = "C:\\Users\\you\\Videos\\TikTokRecorder";

  /* ---------------------------------------------------------------- data */
  const creators = {
    northlight: ["Aurora from the tent", 1284, ["travel"]],
    deskcam: ["Cat has the keyboard", 642, ["pets"]],
    nightmarket: ["Noodles until late", 3127, ["food"]],
    slowweekend: ["Fishing off the dock", 418, ["outdoors"]],
    workbench: ["Throwing a vase", 873, ["craft"]],
  };
  // Seconds into the 8-second clip, name, then a message or [gift, coins].
  const chats = {
    northlight: [[0.4, "Mika", "first time seeing this live"], [1.1, "jordan.w", "is that green real??"], [2, "Priya", "how cold is it out there"],
      [2.8, "Theo", ["Galaxy", 1000]], [3.7, "sam", "no way!!"], [4.6, "Lena", "hello from Lisbon"], [5.6, "Mika", "it's moving so fast"], [6.6, "Noor", ["Rose", 1, 5]], [7.3, "jordan.w", "saving this one"]],
    deskcam: [[0.5, "Priya", "he's typing again"], [1.6, "sam", "what's he working on"], [2.7, "Noor", "the keyboard is his now"], [3.9, "Lena", ["Rose", 1, 3]], [5.1, "Theo", "give him a raise"], [6.7, "Mika", "that tail"]],
    nightmarket: [[0.3, "Theo", "what's in the big pot?"], [1.2, "Lena", "I can smell this from here"], [2.1, "jordan.w", ["Doughnut", 30]], [3, "Mika", "extra chili please"], [4, "Noor", "where is this market"], [5, "sam", ["Galaxy", 1000]], [5.9, "Priya", "best stream tonight"], [7, "Theo", "ok now I'm hungry"]],
    slowweekend: [[0.6, "sam", "any bites yet?"], [2.2, "Noor", "so calm here"], [3.8, "Theo", "that sky"], [5.4, "Priya", ["Rose", 1, 10]], [6.9, "Lena", "staying till sunset"]],
    workbench: [[0.5, "Lena", "love the glaze shelf"], [1.7, "Theo", "how do you keep it centered"], [3, "jordan.w", ["Doughnut", 30]], [4.4, "Mika", "so satisfying"], [6, "sam", "is this one for sale?"]],
  };
  const chatOf = (name) => (chats[name] || []).map(([t, user, x]) =>
    Array.isArray(x) ? { t, user, type: "gift", gift: x[0], diamonds: x[1] * (x[2] || 1), count: x[2] || 1 } : { t, user, text: x });
  const account = (username, extra = {}) => {
    const [title = "", viewers = 0, tags = []] = creators[username] || [];
    return {
      username, platform: "tiktok", auto_record: false, live: !!title, viewers, title,
      nickname: username, avatar: title ? clip(username, "jpg") : "", cover: "", avatar_cached: null,
      room_id: title ? "demo" : "", streams: [], last_checked: Math.floor(now()), error: "", recording: false,
      elapsed: 0, bytes: 0, job_status: "idle", cookie_profile: 0, tags, notes: "", priority: 0,
      cookie_status: "ok", cookie_checked_at: now(), last_failure_kind: "", ...extra,
    };
  };
  let accounts = Object.keys(creators).map((n) => account(n));
  // One creator starts offline, so visitors see auto-record pick up a new live.
  Object.assign(find("workbench"), { live: false, viewers: 0, auto_record: true });
  Object.assign(find("nightmarket"), { auto_record: true, save_chat: true });
  find("northlight").save_chat = true;

  function find(name) {
    const key = String(name).replace(/^@/, "").toLowerCase();
    return accounts.find((a) => a.username.toLowerCase() === key);
  }
  const fileStamp = (ts) => {
    const d = new Date(ts * 1000), p = (n) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}-${p(d.getMinutes())}-${p(d.getSeconds())}`;
  };
  const recording = (username, end, size) => {
    const name = `${username} - ${fileStamp(end)}.mp4`;
    return {
      name, path: `${OUT}\\${username}\\${name}`, size, mtime: end, status: "ok", extension: ".mp4", faststart: true,
      metadata: { username, nickname: username, title: creators[username][0] }, thumbnail: clip(username, "jpg"),
    };
  };
  const past = [["nightmarket", 5 * HOUR, 6840, 1490], ["deskcam", 9 * HOUR, 2710, 540], ["northlight", DAY, 9120, 2110],
    ["slowweekend", 1.4 * DAY, 4380, 870], ["workbench", 2.2 * DAY, 5160, 1120], ["nightmarket", 3.1 * DAY, 7920, 1760]];
  let recordings = past.map(([n, ago, , mb]) => recording(n, t0 - ago, mb * MB));
  const sessions = past.map(([username, ago, seconds]) => ({
    username, seconds, start: t0 - ago - seconds, end: t0 - ago, status: "finished",
  }));
  const stats = () => {
    const per_account = {};
    for (const [name, [, viewers]] of Object.entries(creators)) {
      const mine = sessions.filter((s) => s.username === name);
      const samples = Array.from({ length: 40 }, (_, i) =>
        [Math.floor(t0 - (40 - i) * 300), Math.round(viewers * (0.75 + 0.25 * Math.sin(i / 5 + viewers) + 0.08 * Math.sin(i * 1.7)))]);
      per_account[name] = {
        samples, sessions: mine.length, seconds: mine.reduce((s, x) => s + x.seconds, 0),
        peak_viewers: Math.max(viewers, ...samples.map((x) => x[1])), last_viewers: samples.at(-1)[1],
      };
    }
    return {
      per_account, sessions_log: sessions, total_sessions: sessions.length,
      total_seconds: sessions.reduce((s, x) => s + x.seconds, 0),
      peak_viewers: Math.max(...Object.values(per_account).map((x) => x.peak_viewers)),
    };
  };
  let settings = {
    adaptive_enabled: true, auto_record: true, bitrate: "", check_concurrency: 3, cookie_gate_ack: true,
    discord_client_id: "", discord_presence: false, encoder: "auto", ffmpeg_path: "ffmpeg",
    filename_template: "{creator} - {date} {time}", fingerprint_profile: "chrome136", gap_jitter_ms: 700,
    grid_max_tiles: 16, http2_enabled: true, human_window_enabled: false, jitter_cv: 0.35, jitter_max_s: 25,
    jitter_min_s: 3, jitter_profile: "lognormal", liquid_glass: false, locale: "en-US", max_concurrent: 9,
    max_detect_delay_s: 120, max_recording_seconds: 0, min_free_gb: 5, min_request_gap_ms: 500,
    notify_all_live: false, notify_on_error: true, notify_on_finish: true, notify_on_live: true,
    notify_on_start: false, notify_sound: false, offline_backoff_max: 900, output_dir: OUT, phase_spread: true,
    poll_interval: 90, preview_quality: "best", proxy: "", rate_saver: true, request_timeout_s: 15,
    respect_retry_after: true, resume_window_seconds: 120, retention_days: 0, scheduler_tick_s: 10,
    telemetry_enabled: true, telemetry_endpoint: "", theme: "dark", tls_version: "auto",
    update_check_enabled: false, use_tikrec: true, webhook_url: "", euler_api_key: "sample key", window_material: "flat",
  };
  let logs = [];
  const telemetry = { disabled_by_build: false, enabled_setting: true, endpoint: "", install_id: "browser-demo", queued: 0 };
  const update = { auto_check: false, available: false, can_stage: false, ready: false, state: "up_to_date", error: "", notes: "", latest: "", recording_names: [] };

  /* -------------------------------------------------------------- events */
  let source = null;
  const emit = (msg) => setTimeout(() => source?.onmessage?.({ data: JSON.stringify(msg) }), 0);
  const pushAccount = (a) => emit({ type: "account", account: a });
  const log = (message, level = "info") => {
    const entry = { ts: now(), level, message };
    logs.push(entry);
    emit({ type: "log", log: entry });
  };
  window.EventSource = class {
    constructor() { source = this; setTimeout(() => this.onopen?.(), 0); }
    close() { if (source === this) source = null; }
  };

  /* ----------------------------------------------------------- recording */
  const setJob = (a, status) => {
    a.job_status = status;
    a.recording = status === "recording";
    emit({ type: "job", username: a.username, job: { username: a.username, status, elapsed: a.elapsed, bytes_written: a.bytes, output_file: "" } });
  };
  const start = (a) => {
    if (!a.live) throw fail(`@${a.username} is offline right now.`, 409);
    if (a.recording) return;
    Object.assign(a, { elapsed: 0, bytes: 0, started: now() });
    setJob(a, "recording");
    log(`Recording @${a.username}.`);
  };
  const stop = (a) => {
    if (!a.recording) return;
    setJob(a, "stopping");
    setTimeout(() => setJob(a, "converting"), 900);
    setTimeout(() => {
      setJob(a, "done");
      const rec = recording(a.username, now(), a.bytes);
      recordings.unshift(rec);
      sessions.unshift({ username: a.username, seconds: a.elapsed, start: a.started, end: now(), status: "finished" });
      log(`Demo: @${a.username} finished. The app would have saved ${rec.name}.`);
      emit({ type: "recordings" });
      emit({ type: "stats", stats: stats() });
    }, 2600);
  };
  let ticks = 0;
  setInterval(() => {
    ticks++;
    for (const a of accounts) {
      if (a.recording) {
        a.elapsed = Math.floor(now() - a.started);
        a.bytes = Math.round((now() - a.started) * 330000);
        setJob(a, "recording");
        const lines = chatOf(a.username);
        if (a.save_chat && ticks % 2 === 0 && lines.length) emit({ type: "chat", username: a.username, messages: [lines[(ticks / 2) % lines.length]] });
      }
      if (a.live && ticks % 4 === 0) {
        const base = creators[a.username][1];
        a.viewers = Math.round(Math.min(base * 1.3, Math.max(base * 0.7, a.viewers + (Math.random() - 0.48) * base * 0.04)));
        a.last_checked = Math.floor(now());
        pushAccount(a);
      }
    }
    const late = find("workbench");
    if (ticks === 20 && late && !late.live) {
      Object.assign(late, { live: true, viewers: creators.workbench[1] });
      pushAccount(late);
      emit({ type: "live_notification", title: "TikTok LIVE", username: late.username, message: `@${late.username} is live.` });
      log(`@${late.username} is live.`);
      if (late.auto_record && settings.auto_record) start(late);
    }
  }, 1000);

  /* -------------------------------------------------------------- routes */
  const fail = (message, status) => Object.assign(new Error(message), { status });
  const appOnly = () => { throw fail("Not in the demo. This works in the Windows app.", 501); };
  const need = (name) => { const a = find(name); if (!a) throw fail("Account not found", 404); return a; };
  const add = (raw) => {
    const username = String(raw || "").trim().replace(/^.*@/, "").split(/[/?#]/)[0];
    if (!/^[\w.]{1,24}$/.test(username)) throw fail("Enter a valid username", 400);
    const old = find(username);
    if (old) return { account: old, added: false, live: old.live };
    // Never looked up: only the invented creators can be live here.
    const acc = creators[username] ? account(username) : account(username, { cookie_profile: null });
    accounts.push(acc);
    emit({ type: "accounts", accounts });
    if (!acc.live) log(`Demo: @${username} was added but not looked up. Only the sample creators go live here.`);
    return { account: acc, added: true, live: acc.live };
  };
  const remove = (names) => {
    const gone = names.map(find).filter(Boolean);
    accounts = accounts.filter((a) => !gone.includes(a));
    emit({ type: "accounts", accounts });
    return { ok: true, removed: gone.map((a) => a.username) };
  };
  const creatorOf = (path) => path.split("\\").at(-2);
  const routes = {
    "GET bootstrap": () => {
      const f = find("nightmarket");
      if (f && !f.started) { f.started = t0 - 754; Object.assign(f, { recording: true, job_status: "recording", elapsed: 754, bytes: 754 * 330000 }); }
      return {
        accounts, settings, stats: stats(), recordings, logs, telemetry, update,
        discord: { connected: false, enabled: false, has_client_id: true, state: "off" },
        storage_bytes: recordings.reduce((s, r) => s + r.size, 0), test_build: false, version: window.DEMO_VERSION,
      };
    },
    "GET accounts": () => ({ accounts }),
    "POST accounts": (q, b) => add(b.username),
    "POST accounts/quick-add": (q, b) => add(b.username),
    "POST accounts/quick-add-cancel": () => ({ ok: true }),
    "POST accounts/reorder": (q, b) => {
      accounts.sort((x, y) => b.order.indexOf(x.username) - b.order.indexOf(y.username));
      emit({ type: "accounts", accounts });
      return { ok: true };
    },
    "POST accounts/bulk-delete": (q, b) => remove(b.names),
    "POST accounts/bulk-auto-record": (q, b) => {
      const hit = b.names.map(find).filter(Boolean);
      hit.forEach((a) => { a.auto_record = !!b.enabled; });
      emit({ type: "accounts", accounts });
      return { ok: true, updated: hit.map((a) => a.username) };
    },
    "PATCH accounts/*": (q, b, name) => { const a = Object.assign(need(name), b); pushAccount(a); return { account: a }; },
    "DELETE accounts/*": (q, b, name) => remove([name]),
    "POST accounts/*/check": (q, b, name) => { const a = need(name); a.last_checked = Math.floor(now()); pushAccount(a); return { account: a }; },
    "POST accounts/*/check-cookies": (q, b, name) => ({ cookie_status: "ok", account: need(name) }),
    "POST accounts/*/record": (q, b, name) => { const a = need(name); start(a); return { account: a }; },
    "POST accounts/*/stop": (q, b, name) => { const a = need(name); stop(a); return { ok: true, account: a }; },
    "POST chat/watch": () => ({ ok: true }),
    "GET phone": () => ({ enabled: false }),
    "POST check-all": () => { accounts.forEach((a) => { a.last_checked = Math.floor(now()); }); emit({ type: "accounts", accounts }); return { ok: true }; },
    "GET preview/*": (q, b, name) => {
      if (!need(name).live) throw fail("Offline", 404);
      // "hls" without hls.js makes the UI play the URL directly.
      return { mode: "hls", url: clip(find(name).username, "mp4"), quality: "Original", qualities: [{ label: "Original", format: "hls" }] };
    },
    "GET settings": () => ({ settings }),
    "PUT settings": (q, b) => { settings = { ...settings, ...b }; return { settings }; },
    "GET recordings": () => ({ recordings }),
    "GET recordings/metadata": () => ({ duration: 8, fps: 24, frames: 192, width: 432, height: 768, start_time: 0 }),
    "GET recordings/filmstrip": (q) => realFetch(clip(`${creatorOf(q.get("path"))}-strip`, "jpg")),
    "GET recordings/chat": (q) => ({ messages: chatOf(creatorOf(q.get("path"))) }),
    "GET euler-usage": () => ({
      rooms_day: { max: 25, remaining: 22, reset_at: new Date(new Date().setHours(24, 0, 0, 0)).toISOString() },
      requests_day: { max: 1000, remaining: 988 }, requests_hour: { max: 250, remaining: 244 },
    }),
    "POST recordings/scrub-proxy": () => ({ ready: false }),
    "POST recordings/delete": (q, b) => { recordings = recordings.filter((r) => r.path !== b.path); emit({ type: "recordings" }); return { ok: true }; },
    "GET cookie-profiles": () => ({ profiles: [{ index: 0, name: "Sample login", source: "Made up for the demo", key_count: 12, has_session: true, accounts: accounts.filter((a) => a.cookie_profile === 0).map((a) => a.username) }] }),
    "GET cookie-gate": () => ({ show: false }),
    "POST cookie-gate/ack": () => ({ ok: true }),
    "GET cookie-import/status": () => ({ active: false, count: 0, logged_in: false }),
    "POST cookie-import/cancel": () => ({ ok: true }),
    "GET request-stats": () => ({ adaptive_factor: 1, counts: { room_info: 214, check_alive_batch: 388, room_lookup_page: 5, cdn_probe: 9 }, full_checks: 214, skipped_checks: 1326, estimated_saved: 1326, outcome_count: 602, p95_latency_ms: 412, rate_limit_hits: 0 }),
    "POST request-stats/reset": () => ({ ok: true }),
    "POST logs/clear": () => { logs = []; return { ok: true }; },
    "GET ui/heartbeat": () => ({ ok: true }),
    "GET health": () => ({ ok: true, encoder: "auto", ffmpeg_available: true, free_gb: 212, recording_jobs: accounts.filter((a) => a.recording).length }),
    "GET telemetry/status": () => telemetry,
    "GET feedback/replies": () => ({ replies: [] }),
    "POST update/check": () => ({ update }),
    "GET update/notes": () => ({ notes: "", version: window.DEMO_VERSION }),
  };
  for (const route of ["POST feedback", "POST backup", "POST open-folder", "POST pick-folder", "POST update/stage",
    "POST update/install", "POST phone", "POST recordings/reveal", "POST recordings/repair", "POST recordings/optimize",
    "POST recordings/optimize-all", "POST video/trim", "GET video/job", "GET heavy-job", "GET recordings/export",
    "GET stats/export", "POST euler-key", "POST cookie-import/start", "POST cookie-import/finish", "POST cookie-profiles",
    "PATCH cookie-profiles/*", "DELETE cookie-profiles/*", "POST cookie-profiles/*/reveal"]) routes[route] = appOnly;

  const match = (method, path) => {
    if (routes[`${method} ${path}`]) return [routes[`${method} ${path}`]];
    const p = path.split("/");
    if (p.length < 2 || p.length > 3) return null;
    const fn = routes[`${method} ${[p[0], "*", ...p.slice(2)].join("/")}`];
    return fn ? [fn, decodeURIComponent(p[1])] : null;
  };
  window.DEMO_HANDLES = (method, path) => !!match(method, path);

  const realFetch = window.fetch.bind(window);
  window.fetch = async (input, opts = {}) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (!url.pathname.startsWith("/api/")) return realFetch(input, opts);
    const reply = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    const hit = match(opts.method || "GET", url.pathname.slice(5));
    if (!hit) return reply({ error: "Not in the demo." }, 404);
    try {
      const out = await hit[0](url.searchParams, opts.body ? JSON.parse(opts.body) : {}, hit[1]);
      return out instanceof Response ? out : reply(out);
    } catch (e) {
      return reply({ error: e.message }, e.status || 500);
    }
  };

  /* ------------------------------------------------------- browser hooks */
  // Recorded files are the same looping clips.
  const src = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, "src");
  Object.defineProperty(HTMLMediaElement.prototype, "src", {
    ...src,
    set(value) {
      const file = /^\/api\/recordings\/(?:file|scrub-proxy)\?path=([^&]+)/.exec(value);
      src.set.call(this, file ? clip(creatorOf(decodeURIComponent(file[1])), "mp4") : value);
      if (/^\/demo\/clips\//.test(value)) this.loop = true;  // a "live" never ends
    },
  });
  // Without this, saving settings makes the browser ask to send notifications.
  delete window.Notification;
  // The creators are invented, but their names may belong to someone on TikTok.
  const realOpen = window.open.bind(window);
  window.open = (url, ...rest) => {
    if (/tiktok\.com/.test(url)) { window.toast("These creators are made up, so there is no TikTok page to open.", "warn"); return null; }
    return realOpen(url, ...rest);
  };
  document.addEventListener("click", (e) => {
    if (!e.target.closest?.("#exportRecs, #exportStats")) return;  // these navigate to a file
    e.preventDefault();
    e.stopImmediatePropagation();
    window.toast("Not in the demo. This works in the Windows app.", "warn");
  }, true);
})();
