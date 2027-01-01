/* TikTok Live Recorder — Studio UI */
"use strict";

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

const state = {
  accounts: [],
  settings: {},
  stats: { per_account: {}, total_seconds: 0, total_sessions: 0 },
  recordings: [],
  logs: [],
  jobs: {},
  update: null,
  telemetry: null,
  testBuild: false,
  feedbackBusy: false,
  feedbackCategory: "bug",
  feedbackSent: false,
  feedbackReplies: [],
  feedbackNewIds: new Set(),
  feedbackRepliesBusy: false,
  feedbackNotifiedMax: 0,
  feedbackPollSeeded: false,
  page: "studio",
  hero: null,
  heroToken: 0,
  heroNeedsResume: false,
  heroStreamFailed: false,
  heroRetries: 0,
  heroRetryTimer: 0,
  heroStableTimer: 0,
  modalReturnFocus: null,
  quality: 0,
  player: null,
  hls: null,
  view: (() => { try { return localStorage.getItem("tk.view") || "hero"; } catch (_) { return "hero"; } })(),
  gridPlayers: {},
  // Tile players the *user* explicitly started beyond the autoplay cap.
  // Kept as a set of lowercased usernames; survive grid rebuilds so clicking
  // "play" on a paused tile is not lost by the next SSE update.
  gridPlaying: new Set(),
  // Live tiles the user explicitly paused. Survives grid rebuilds so a pause
  // is never silently undone by the autoplay slotting on the next render -
  // the tile stays paused until its PLAY button is clicked again.
  gridPaused: new Set(),
  // Names (lowercased) currently being resolved by quick-add, and accounts
  // that resolved offline but stay queued in Multiview as placeholder tiles.
  pendingAdds: new Set(),
  queuedAdds: new Set(),
  // In-flight quick-add requests keyed by normalized username. Cancelling a
  // resolving tile aborts its controller and drops the token so the late
  // response (or AbortError) can no longer add the account or show a toast.
  addControllers: new Map(),
  recordingBusy: false,
  audioEnabled: false,
  audioVolume: 1,
  selectedRecordings: new Set(),
  recordingsBulkBusy: null,
  selectedAccounts: new Set(),
  accountBulkBusy: null,
  recordingsToken: 0,
  thumbnailCache: new Map(),
  thumbnailPending: new Set(),
  // In-flight thumbnail <video> elements by recording path. A loading
  // thumbnail holds a range stream open on the server, which blocks
  // deleting the file on Windows — deletes abort these first.
  thumbnailVideos: new Map(),
  playerMeta: null,
  playerRec: null,
  // Recording-player seeks are coalesced: rapid pointer moves and held arrow
  // keys update one pending target instead of issuing a seek per event.
  pendingSeek: null,
  seekInFlight: null,
  seekTimer: 0,
  lastSeekAt: 0,
  filmstripURL: null,
  filmstripCache: new Map(),
  filmstripRequests: new Map(),
  filmstripTimer: 0,
  filmstripEpoch: 0,
  filmstripBuilding: false,
  // All-intra low-res proxy used for frame-by-frame drag/step previews. It is
  // generated lazily by the backend and only shown while the player is paused.
  proxy: {
    generation: 0,
    key: "",
    ready: false,
    prepareTimer: 0,
    pollTimer: 0,
    pending: null,
    seeking: false,
    seekTimer: 0,
    seekSeq: 0,
    settleTimer: 0,
    settling: false,
    time: null,
  },
  // Presentation time (mediaTime) of the frame each player element is actually
  // showing, tracked with requestVideoFrameCallback (see trackPresentedFrames).
  // Frame stepping and the proxy/main handoff use it to stay on real frame
  // boundaries instead of trusting a requested time.
  presented: { main: null, proxy: null },
  presentedSeq: { main: 0, proxy: 0 },
  seekSeq: 0,
  stepGoal: null,
  scrubPreviewMode: false,
  scrubRAF: 0,
  scrubToken: 0,
  scrubSeeking: false,
  seekQueue: Promise.resolve(),
  heroController: null,
  tileControllers: {},
  // Per-tile retry / stable-playback timers, keyed by lowercased username.
  // Cleared on teardown, pause, view change, logout/navigation and app hide.
  tileRetryTimers: {},
  tileStableTimers: {},
  tileStartTimers: {},
  toastHistory: [],
  cookieToken: 0,
  cookieProfiles: [],
  requestStatsToken: 0,
  lastHoverTime: -1,
  // Video editor (separate from the player so the two scrub videos never share
  // a seek lock). editToken invalidates metadata loads, filmstrips and polls.
  editMeta: null,
  editRec: null,
  editResult: null,
  editToken: 0,
  editSeekQueue: Promise.resolve(),
  editFilmstripURL: null,
  editRAF: 0,
  editPollTimer: 0,
  editDrag: null,
  editSeeking: false,
  editScrubbing: false,
  editPreviewing: false,
  editBusy: false,
  editLastHoverTime: -1,
  zoom: {
    scale: 1, x: 0, y: 0,
    dragging: false, lastX: 0, lastY: 0,
    pointers: new Map(), pinch: null,
    badgeTimer: 0,
  },
};

// Tracks the row currently being dragged; row handlers attach per built row,
// so incremental updates never add duplicates.
let dragName = null;

/* ------------------------------------------------------------------ utils */
const fmtNum = (n) => (n == null ? "—" : Number(n).toLocaleString());
const fmtBytes = (b) => {
  b = Number(b || 0);
  if (b < 1024) return `${b} B`;
  const u = ["KB", "MB", "GB", "TB"];
  let i = -1;
  do { b /= 1024; i++; } while (b >= 1024 && i < u.length - 1);
  return `${b.toFixed(b < 10 ? 2 : 1)} ${u[i]}`;
};
const fmtDur = (s) => {
  s = Math.max(0, Math.floor(Number(s) || 0));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
  const pad = (x) => String(x).padStart(2, "0");
  return h ? `${h}:${pad(m)}:${pad(sec)}` : `${pad(m)}:${pad(sec)}`;
};
const fmtWhen = (ts) => {
  const d = new Date((Number(ts) || 0) * 1000);
  if (isNaN(d.getTime())) return "—";
  const pad = (x) => String(x).padStart(2, "0");
  return `${d.getMonth() + 1}/${d.getDate()} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
};
const fmtHours = (s) => {
  s = Number(s || 0);
  if (s < 60) return `${Math.round(s)}s`;
  if (s < 3600) return `${(s / 60).toFixed(1)}m`;
  return `${(s / 3600).toFixed(1)}h`;
};
const fmtRelative = (ts) => {
  const sec = Math.floor(Date.now() / 1000) - Math.floor(Number(ts) || 0);
  if (!Number.isFinite(sec) || Number(ts) <= 0) return "—";
  if (sec < 60) return "just now";
  const min = Math.floor(sec / 60);
  if (min < 60) return `${min}m ago`;
  const hr = Math.floor(min / 60);
  if (hr < 24) return `${hr}h ago`;
  const days = Math.floor(hr / 24);
  if (days < 30) return `${days}d ago`;
  const months = Math.floor(days / 30);
  if (months < 12) return `${months}mo ago`;
  return `${Math.floor(months / 12)}y ago`;
};
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
// Drawings live in the sprite at the top of index.html.
const icon = (name) => `<svg class="icon" aria-hidden="true"><use href="#i-${name}"/></svg>`;
const initial = (name) => (name || "?").replace(/^@/, "").slice(0, 1).toUpperCase();
// The server keys accounts by lowercase username; keep grid bookkeeping in
// the same form so a pasted "@Name" and a returned "name" are the same tile.
const userKey = (name) => String(name ?? "").replace(/^@/, "").trim().toLowerCase();
const findAccount = (name) => {
  const key = userKey(name);
  return state.accounts.find((a) => userKey(a.username) === key) || null;
};
function upsertAccount(acc) {
  if (!acc || !acc.username) return null;
  const key = userKey(acc.username);
  const i = state.accounts.findIndex((a) => userKey(a.username) === key);
  if (i >= 0) state.accounts[i] = acc;
  else state.accounts.push(acc);
  return acc;
}

async function api(path, opts = {}) {
  const { headers: extraHeaders, ...fetchOpts } = opts;
  const res = await fetch(path, {
    ...fetchOpts,
    headers: {
      ...(opts.body ? { "Content-Type": "application/json" } : {}),
      ...(extraHeaders || {}),
    },
  });
  let data = {};
  try { data = await res.json(); } catch (_) {}
  if (res.status === 401) location.reload(); // only a phone whose pairing ended
  if (!res.ok) {
    const err = new Error(data.error || `HTTP ${res.status}`);
    err.status = res.status;
    err.data = data; // structured errors (e.g. recordings_active)
    throw err;
  }
  return data;
}

function toast(msg, kind = "info") {
  // Keep a short, de-duplicated history so a burst of log/error events cannot
  // cover the UI with dozens of identical toasts.
  const now = Date.now();
  state.toastHistory = state.toastHistory.filter((t) => now - t.ts < 1000);
  if (state.toastHistory.some((t) => t.msg === msg && t.kind === kind)) return;
  state.toastHistory.push({ msg, kind, ts: now });
  const host = $("#toasts");
  while (host.children.length >= 5) host.firstElementChild.remove();
  const el = document.createElement("div");
  el.className = `toast ${kind}`;
  el.setAttribute("role", kind === "error" ? "alert" : "status");
  el.textContent = msg;
  host.appendChild(el);
  setTimeout(() => {
    el.style.opacity = "0";
    el.style.transform = "translateY(4px)";
    el.style.transition = "all .2s ease";
    setTimeout(() => el.remove(), 220);
  }, 3200);
}

/* ------------------------------------------------------------ app lifetime */
// Edge can hand a --app= launch to an existing browser process, so the Python
// launcher cannot tell whether the window is still open from its child process
// handle. This heartbeat is the authoritative "the Studio page is alive" signal.
function startUiHeartbeat() {
  const beat = () => api("/api/ui/heartbeat").catch(() => {});
  beat();
  setInterval(beat, 2000);
}

/* --------------------------------------------------------------- cookies */
let cookieWarningDismissed = false;

function cookieWarningNeeded() {
  const profiles = state.cookieProfiles || [];
  const accounts = state.accounts || [];
  // No profile at all, or tracked accounts with none assigned: live checks
  // will hit TikTok's WAF challenge and report streams as offline. Profile 0
  // is a real assignment, so only null/undefined counts as unassigned.
  return !profiles.length || accounts.some((a) => a.cookie_profile == null);
}

function applyCookieWarning() {
  const banner = $("#cookieBanner");
  if (!banner) return;
  const needed = cookieWarningNeeded() && !cookieWarningDismissed;
  $("#cookiePageWarning").hidden = !cookieWarningNeeded();
  banner.hidden = !needed;
  syncStarBanner();
  const title = $("#cookieBannerTitle");
  if (title) {
    title.textContent = !state.cookieProfiles || !state.cookieProfiles.length
      ? "Add cookies for reliable live detection"
      : "Assign a cookie profile to every tracked account";
  }
}

function openCookieGate() {
  const modal = $("#cookieGate");
  if (!modal) return;
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  $("#cookieGateSetup")?.focus();
}

function closeCookieGate() {
  const modal = $("#cookieGate");
  if (!modal) return;
  modal.classList.remove("open");
  modal.setAttribute("aria-hidden", "true");
  syncStarBanner();
}

async function ackCookieGateServer() {
  try { await api("/api/cookie-gate/ack", { method: "POST", body: "{}" }); } catch (_) {}
}

async function maybeShowCookieGate() {
  // The ack lives in the app's own state, not browser localStorage: the Edge
  // fallback uses a new profile folder on each launch, so localStorage-based
  // dismissal reappeared every run even after cookies were configured.
  try {
    const res = await api("/api/cookie-gate");
    if (res.show) openCookieGate();
  } catch (_) {}
}

let cookieHelperTimer = 0;

async function openCookieHelper() {
  const modal = $("#cookieHelper");
  if (!modal) return;
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  setCookieHelperStatus("Starting the helper window…", "");
  $("#cookieHelperSave").disabled = true;
  $("#cookieHelperName").value = "TikTok login";
  try {
    const res = await api("/api/cookie-import/start", { method: "POST", body: "{}" });
    if (res.logged_in) onCookieHelperReady(res);
    else pollCookieHelper();
  } catch (e) {
    setCookieHelperStatus(`Could not open the helper: ${e.message}`, "err");
  }
}

function setCookieHelperStatus(text, cls) {
  const el = $("#cookieHelperStatus");
  if (!el) return;
  el.textContent = text;
  el.className = "cookie-helper-status" + (cls ? ` ${cls}` : "");
}

function onCookieHelperReady(status) {
  setCookieHelperStatus(`Logged in! Found ${status.count} TikTok cookies. Press Save cookies.`, "ok");
  $("#cookieHelperSave").disabled = false;
}

function pollCookieHelper() {
  clearTimeout(cookieHelperTimer);
  cookieHelperTimer = setTimeout(async () => {
    const modal = $("#cookieHelper");
    if (!modal || !modal.classList.contains("open")) return;
    try {
      const status = await api("/api/cookie-import/status");
      if (!status.active) {
        setCookieHelperStatus("The helper window closed. Start it again.", "err");
        return;
      }
      if (status.logged_in) {
        onCookieHelperReady(status);
        return;
      }
      setCookieHelperStatus(status.error
        ? `Waiting for login… (${status.error})`
        : "Waiting for you to log in to TikTok in the helper window…", "");
      pollCookieHelper();
    } catch (e) {
      setCookieHelperStatus(`Helper check failed: ${e.message}`, "err");
    }
  }, 1500);
}

function closeCookieHelper() {
  clearTimeout(cookieHelperTimer);
  const modal = $("#cookieHelper");
  if (!modal) return;
  modal.classList.remove("open");
  modal.setAttribute("aria-hidden", "true");
  syncStarBanner();
}

function ackCookieGateForHelper() {
  ackCookieGateServer();
  closeCookieGate();
  cookieWarningDismissed = false;
  applyCookieWarning();
  openCookieHelper();
}

function ackCookieGate(setup) {
  ackCookieGateServer();
  closeCookieGate();
  if (setup) {
    cookieWarningDismissed = false;
    applyCookieWarning();
    go("cookies");
  } else {
    cookieWarningDismissed = true;
    applyCookieWarning();
    toast("Continuing without cookies. Some streams won't be available.", "warn");
  }
}

/* --------------------------------------------------------------- updates */
const RELEASES_LATEST = "https://github.com/fervids/Live-Recorder-Studio/releases/latest";
let updateDismissed = false;
let updateDismissedVersion = "";
// A manual "check now" is answered asynchronously (the POST returns while
// the check runs in the background), so remember the click until a terminal
// state arrives over SSE and surface that outcome as a toast.
let updateCheckRequested = false;
let updateInstallBusy = false;
let updateStageRequested = false;
let updateProgress = { downloaded: 0, total: 0 };

// Usernames with a live recording in progress. The server status list is
// authoritative; the account/job snapshots are a conservative fallback while
// an SSE job event is still in flight.
function activeRecordings() {
  const names = new Set();
  const fromServer = state.update?.recording_names;
  if (Array.isArray(fromServer) && fromServer.length) {
    for (const n of fromServer) names.add("@" + String(n).replace(/^@/, ""));
    return [...names];
  }
  for (const acc of state.accounts || []) {
    if (acc.recording || ["starting", "recording"].includes(acc.job_status)) {
      names.add("@" + String(acc.username || "").replace(/^@/, ""));
    }
  }
  for (const [key, job] of Object.entries(state.jobs || {})) {
    if (job && ["starting", "recording"].includes(job.status)) {
      names.add("@" + key.replace(/^@/, ""));
    }
  }
  return [...names];
}

function renderUpdateBanner() {
  const banner = $("#updateBanner");
  if (!banner) return;
  const u = state.update || {};
  if (!u.available || updateDismissed) {
    banner.hidden = true;
    return;
  }
  banner.hidden = false;
  const version = String(u.latest || u.tag || "").replace(/^v/, "");
  const kind = u.upgrade_type ? ` · ${u.upgrade_type}` : "";
  const ready = !!u.ready && !updateInstallBusy;
  const installing = u.state === "installing" || updateInstallBusy;

  $("#updateTitle").textContent = ready ? "Update ready to apply" : "New update available";
  const pill = $("#updateVersionPill");
  pill.hidden = !version;
  pill.textContent = version ? `v${version}${kind}` : "";

  const active = activeRecordings();
  const detail = $("#updateDetail");
  if (installing) {
    detail.textContent = "Downloading the update and checking its signature…";
  } else if (ready) {
    detail.textContent = "The update is ready. Restart when you want to use the new version.";
  } else if (active.length) {
    detail.textContent = "A newer version is available. Let your recordings finish first, then install it.";
  } else if (u.can_stage) {
    detail.textContent = "Downloading the update in the background…";
  } else {
    detail.textContent = "A newer version is available. See what's new, then install it when you're ready.";
  }

  const warn = $("#updateWarning");
  warn.hidden = active.length === 0;
  if (active.length) {
    const shown = active.slice(0, 3).join(", ") + (active.length > 3 ? "…" : "");
    $("#updateWarningText").textContent = active.length === 1
      ? `${shown} is recording. Updating will end it, so the update can wait.`
      : `${active.length} recordings in progress (${shown}). Updating will end them, so the update can wait.`;
  }

  const progress = $("#updateProgress");
  const pct = updateProgress.total > 0
    ? Math.min(100, Math.round((updateProgress.downloaded / updateProgress.total) * 100))
    : 0;
  progress.hidden = !(installing || ready);
  $("#updateProgressBar").style.width = ready ? "100%" : `${installing ? pct : 0}%`;

  const installBtn = $("#updateInstallBtn");
  installBtn.disabled = installing;
  installBtn.textContent = active.length ? "Install and restart…" : (ready ? "Restart to update" : "Install and restart");
  installBtn.classList.toggle("is-warn-action", active.length > 0);
}

function applyUpdateStatus(update) {
  if (!update) return;
  state.update = update;
  if (update.state === "error" && updateCheckRequested) {
    updateCheckRequested = false;
    toast(update.error || "Could not check for updates. Try again later.", "error");
  } else if (update.state === "up_to_date" && updateCheckRequested) {
    updateCheckRequested = false;
    toast("You're up to date", "success");
  } else if (["available", "ready", "installing"].includes(update.state)) {
    updateCheckRequested = false;
  }
  renderUpdateBanner();
  syncStarBanner();
  maybeStageAvailableUpdate();
}

// When an update is found while the app is idle, download it in the background
// so applying it later is just a restart. Never stage during a recording.
async function maybeStageAvailableUpdate() {
  const u = state.update;
  if (!u || u.can_stage !== true || u.available !== true || u.ready === true) return;
  if (activeRecordings().length > 0 || updateStageRequested || updateInstallBusy) return;
  updateStageRequested = true;
  try {
    await api("/api/update/stage", { method: "POST", body: "{}" });
  } catch (_) {
    // Best effort: manual install still works if background staging fails.
  } finally {
    updateStageRequested = false;
  }
}

function syncUpdateRecordingWarning() {
  renderUpdateBanner();
  maybeStageAvailableUpdate();
}

function openRecordingsWarning(names = []) {
  const modal = $("#updateRecordingsModal");
  if (!modal) return;
  $("#recUpdateList").innerHTML = (names || [])
    .map((n) => `<span>@${esc(String(n).replace(/^@/, ""))}</span>`).join("");
  state.modalReturnFocus = document.activeElement;
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  $("#recUpdateWait")?.focus();
}

function closeRecordingsWarning() {
  const modal = $("#updateRecordingsModal");
  if (!modal) return;
  modal.classList.remove("open");
  modal.setAttribute("aria-hidden", "true");
  if (state.modalReturnFocus?.isConnected) state.modalReturnFocus.focus();
  state.modalReturnFocus = null;
}

async function installUpdate(force = false) {
  if (updateInstallBusy) return;
  const active = activeRecordings();
  if (active.length && !force) {
    openRecordingsWarning(active);
    return;
  }
  closeRecordingsWarning();
  updateInstallBusy = true;
  updateProgress = { downloaded: 0, total: 0 };
  renderUpdateBanner();
  try {
    await api("/api/update/install", { method: "POST", body: JSON.stringify({ force: !!force }) });
    toast("Update installed. Restarting…", "success");
    closeReleaseNotes();
  } catch (e) {
    if (e.data?.code === "recordings_active") {
      openRecordingsWarning(e.data.recordings || active);
      return;
    }
    // Builds without signed updates (dev/portable) fall back to the release page.
    if (/not available in this build/i.test(e.message || "")) {
      toast("This build can't install signed updates. Opening the release page.", "warn");
      window.open(state.update?.url || RELEASES_LATEST, "_blank", "noopener");
    } else {
      toast(e.message || "Update install failed.", "error");
    }
  } finally {
    updateInstallBusy = false;
    renderUpdateBanner();
  }
}

// Safe Markdown subset for release notes: escape first, then allow only
// http(s) links and simple formatting. Untrusted release bodies can never
// inject script or markup into the WebView.
function renderMarkdown(src) {
  const lines = String(src || "").replace(/\r\n?/g, "\n").split("\n");
  const inline = (s) => s
    .replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label, url) =>
      `<a href="${url}" target="_blank" rel="noopener">${label}</a>`)
    .replace(/`([^`]+)`/g, "<code>$1</code>")
    .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>")
    .replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>");
  const cells = (row) => row.trim().replace(/^\|/, "").replace(/\|$/, "").split("|").map((c) => c.trim());
  const isSep = (row) => /^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)+\|?\s*$/.test(row);
  let html = "";
  let inFence = false, fenceLang = "", codeBuf = [], listType = null, para = [];
  const closeList = () => { if (listType) { html += `</${listType}>`; listType = null; } };
  const closePara = () => { if (para.length) { html += `<p>${inline(para.join(" "))}</p>`; para = []; } };
  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i];
    const line = esc(raw);
    if (/^```/.test(raw.trim())) {
      closePara(); closeList();
      if (!inFence) { inFence = true; fenceLang = raw.trim().slice(3).trim(); codeBuf = []; }
      else {
        const lang = fenceLang.replace(/[^a-z0-9_-]/gi, "");
        html += `<pre><code${lang ? ` class="lang-${esc(lang)}"` : ""}>${codeBuf.join("\n")}</code></pre>`;
        inFence = false; codeBuf = [];
      }
      continue;
    }
    if (inFence) { codeBuf.push(line); continue; }
    if (!raw.trim()) { closePara(); closeList(); continue; }

    // Collapsible "what are the other files?" sections from release notes.
    if (/^<details>\s*$/i.test(raw.trim())) {
      closePara(); closeList();
      let summary = "Details";
      const inner = [];
      let depth = 1;
      while (++i < lines.length) {
        if (/^<summary>(.*?)<\/summary>\s*$/i.test(lines[i].trim())) {
          summary = lines[i].trim().replace(/^<summary>/i, "").replace(/<\/summary>\s*$/i, "");
          continue;
        }
        if (/^<details>\s*$/i.test(lines[i].trim())) { depth++; }
        if (/^<\/details>\s*$/i.test(lines[i].trim())) {
          if (--depth === 0) break;
        }
        inner.push(lines[i]);
      }
      html += `<details><summary>${inline(esc(summary))}</summary><div>${renderMarkdown(inner.join("\n"))}</div></details>`;
      continue;
    }
    if (/^<\/details>\s*$/i.test(raw.trim())) continue;
    if (/^<summary>.*<\/summary>\s*$/i.test(raw.trim())) continue;

    // Markdown tables (download choices, comparison rows).
    if (raw.trim().startsWith("|") && i + 1 < lines.length && isSep(lines[i + 1])) {
      closePara(); closeList();
      const head = cells(raw);
      const rows = [];
      i++; // skip separator
      while (i + 1 < lines.length && lines[i + 1].trim().startsWith("|")) {
        rows.push(cells(lines[++i]));
      }
      const ths = head.map((c) => c ? `<th>${inline(esc(c))}</th>` : `<th><span class="sr-only">Option</span></th>`).join("");
      const trs = rows.map((r) => "<tr>" + r.map((c) => `<td>${inline(esc(c))}</td>`).join("") + "</tr>").join("");
      html += `<table><thead><tr>${ths}</tr></thead><tbody>${trs}</tbody></table>`;
      continue;
    }

    const h = /^(#{1,5})\s+(.+)$/.exec(raw);
    if (h) { closePara(); closeList(); html += `<h${h[1].length}>${inline(esc(h[2]))}</h${h[1].length}>`; continue; }
    if (/^(-{3,}|\*{3,})$/.test(raw.trim())) { closePara(); closeList(); html += "<hr>"; continue; }
    const ul = /^\s*[-*+]\s+(.+)$/.exec(raw);
    const ol = /^\s*\d+\.\s+(.+)$/.exec(raw);
    if (ul || ol) {
      closePara();
      const type = ul ? "ul" : "ol";
      if (listType !== type) { closeList(); html += `<${type}>`; listType = type; }
      html += `<li>${inline(esc((ul || ol)[1]))}</li>`;
      continue;
    }
    const bq = /^>\s?(.*)$/.exec(raw);
    if (bq) { closePara(); closeList(); html += `<blockquote>${inline(esc(bq[1]))}</blockquote>`; continue; }
    closeList();
    para.push(raw.trim());
  }
  closePara(); closeList();
  if (inFence) html += `<pre><code>${codeBuf.join("\n")}</code></pre>`;
  return html;
}

async function openReleaseNotes(opts = {}) {
  const modal = $("#releaseNotesModal");
  if (!modal) return;
  const u = state.update || {};
  const mode = opts.mode || "current";
  const version = String(opts.version || (mode === "upcoming" ? (u.latest || "") : ($("#version")?.textContent || ""))).replace(/^v/, "");
  let notes = opts.notes || (mode === "upcoming" ? (u.notes || "") : "");
  let publishedAt = opts.publishedAt || (mode === "upcoming" ? (u.published_at || "") : "");
  let url = (mode !== "post" && u.url) || RELEASES_LATEST;
  if (!notes && version) {
    try {
      const res = await api("/api/update/notes?version=" + encodeURIComponent(version));
      notes = res.notes || "";
      publishedAt = publishedAt || res.published_at || "";
      if (url === RELEASES_LATEST && res.url) url = res.url;
    } catch (_) {}
  }

  $("#notesEyebrow").textContent = mode === "post" ? "JUST UPDATED" : (mode === "upcoming" ? "NEW RELEASE" : "RELEASE NOTES");
  $("#releaseNotesTitle").textContent = mode === "post"
    ? `Welcome to v${version || "the latest version"}`
    : (version ? `What's new in v${version}` : "What's new");
  const meta = [];
  if (version) meta.push(`<span class="pill">v${esc(version)}</span>`);
  const date = publishedAt ? new Date(publishedAt) : null;
  if (date && !isNaN(date.getTime())) {
    meta.push(`<span>${esc(date.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" }))}</span>`);
  }
  if (mode === "upcoming" && u.upgrade_type) meta.push(`<span>${esc(u.upgrade_type)} update</span>`);
  $("#notesMeta").innerHTML = meta.join("");

  const body = $("#notesBody");
  body.innerHTML = notes && notes.trim()
    ? renderMarkdown(notes)
    : `<p class="notes-empty">This release has no written notes. The changelog is on GitHub.</p>`;
  body.scrollTop = 0;
  $("#updateOpenBtn").href = url || RELEASES_LATEST;

  const installBtn = $("#notesInstallBtn");
  installBtn.hidden = !(u.available && mode !== "post");
  installBtn.textContent = u.ready ? "Restart to update" : "Install and restart";

  renderShowcase(mode);

  state.modalReturnFocus = document.activeElement;
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  $("#notesCloseBtn")?.focus({ preventScroll: true });
  modal.querySelector(".notes-dialog").scrollTop = 0; // phones scroll the dialog as one page
}

// Presents what a big release brings, once after the update and again whenever
// the notes are opened from Settings. For the next one, change content and key.
const SHOWCASE_KEY = "tk.showcase_seen";
const SHOWCASE_ID = "9.8";

function renderShowcase(mode) {
  const show = mode === "current" || (mode === "post" && lsGet(SHOWCASE_KEY) !== SHOWCASE_ID);
  if (mode === "post") lsSet(SHOWCASE_KEY, SHOWCASE_ID);
  $("#showcase").hidden = !show;
}

function openShowcaseSetup() {
  closeReleaseNotes();
  go("settings");
  showSettingsSection("integrations");
  $("#setPhoneAccess").closest(".setting-row").scrollIntoView({ block: "center" });
}

function openChatSettings() {
  go("settings");
  showSettingsSection("integrations");
  $("#setEulerKey").scrollIntoView({ block: "center" });
  $("#setEulerKey").focus();
}

function closeReleaseNotes() {
  const modal = $("#releaseNotesModal");
  if (!modal) return;
  modal.classList.remove("open");
  modal.setAttribute("aria-hidden", "true");
  if (state.modalReturnFocus?.isConnected) state.modalReturnFocus.focus();
  state.modalReturnFocus = null;
}

async function checkForUpdates() {
  updateCheckRequested = true;
  toast("Checking for updates…", "info");
  try {
    applyUpdateStatus((await api("/api/update/check", { method: "POST" })).update);
  } catch (e) { updateCheckRequested = false; toast(e.message, "error"); }
}

// Returning to the window after a sleep or a long background session: ask the
// server for a fresh check without nagging with a toast, at most every 5 min.
let lastFocusCheckAt = 0;
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState !== "visible") return;
  if (state.update?.auto_check === false) return;
  if (Date.now() - lastFocusCheckAt < 5 * 60 * 1000) return;
  lastFocusCheckAt = Date.now();
  api("/api/update/check", { method: "POST" })
    .then((res) => applyUpdateStatus(res.update))
    .catch(() => {});
});

/* -------------------------------------------------------------- test build */
// A test build (TLR_TEST_BUILD=1) announces itself: sidebar
// tag + persistent banner + window title. Nothing here can be dismissed: the
// point is that nobody mistakes a test build for a release.
const TEST_BUILD_TITLE = "TEST BUILD — TikTok Live Recorder — Studio";
const RELEASE_TITLE = "TikTok Live Recorder — Studio";

function applyTestBuild(isTest) {
  state.testBuild = !!isTest;
  const tag = $("#testBuildTag");
  if (tag) tag.hidden = !isTest;
  const banner = $("#testBuildBanner");
  if (banner) banner.hidden = !isTest;
  document.title = isTest ? TEST_BUILD_TITLE : RELEASE_TITLE;
  syncStarBanner();
}

/* ------------------------------------------------------------- star banner */
// A quiet, one-time ask after the app has been used for a while. The dismissal
// and first-launch timestamp live in localStorage, which WebView2 keeps between
// runs. Test builds never show it.
const STAR_KEY_DISMISSED = "tk.star_dismissed";
const STAR_KEY_FIRST_SEEN = "tk.star_first_seen";
const STAR_AGE_MS = 10 * 60 * 1000;
const STAR_SESSION_MS = 45 * 1000;
const starSessionStart = Date.now();
let starReady = false;

function lsGet(key) {
  try { return localStorage.getItem(key); } catch (_) { return null; }
}
function lsSet(key, value) {
  try { localStorage.setItem(key, value); } catch (_) {}
}

function starBannerEligible() {
  if (state.testBuild || $("#testBuildTag")?.hidden === false) return false;
  if (lsGet(STAR_KEY_DISMISSED) === "1") return false;
  let first = Number(lsGet(STAR_KEY_FIRST_SEEN));
  if (!first || !Number.isFinite(first) || first > Date.now()) {
    first = Date.now();
    lsSet(STAR_KEY_FIRST_SEEN, String(first));
    return false;
  }
  return Date.now() - first >= STAR_AGE_MS
    && Date.now() - starSessionStart >= STAR_SESSION_MS;
}

function syncStarBanner() {
  const banner = $("#starBanner");
  if (!banner || !starReady || banner.classList.contains("thanks")) return;
  // Never stack on top of the update, cookie or test build notices.
  const quiet = ["#testBuildBanner", "#updateBanner", "#cookieBanner"]
    .every((sel) => $(sel)?.hidden !== false);
  const gateOpen = $("#cookieGate")?.classList.contains("open")
    || $("#cookieHelper")?.classList.contains("open");
  banner.hidden = !(starBannerEligible() && quiet && !gateOpen);
  const saved = state.recordings.length;
  $("#starTitle").textContent = saved > 1 ? `${saved} recordings saved. Nice.` : "Enjoying Live Recorder Studio?";
}

function dismissStarBanner() {
  lsSet(STAR_KEY_DISMISSED, "1");
  const banner = $("#starBanner");
  if (banner) banner.hidden = true;
}

// GitHub opens in the browser; say thanks here and then leave for good.
function thankForStar() {
  lsSet(STAR_KEY_DISMISSED, "1");
  const banner = $("#starBanner");
  if (banner.classList.contains("thanks")) return;
  banner.classList.add("thanks");
  $("#starTitle").textContent = "Thank you!";
  $("#starText").textContent = "Press Star at the top of the page that just opened.";
  $("#starBurst").replaceChildren(...Array.from({ length: 14 }, (_, i) => {
    const spark = document.createElement("i");
    spark.style.setProperty("--turn", `${i * 360 / 14}deg`);
    spark.style.setProperty("--far", `${i % 2 ? 34 : 52}px`);
    return spark;
  }));
  playCue("star");
  setTimeout(() => { banner.hidden = true; }, 7000);
}

/* ------------------------------------------------------------------ sounds */
// Every cue is synthesized, so there are no sound files to load or license.
let audioCtx = null;
let audioMaster = null;
let audioIdleTimer = 0;
let cueStart = 0;      // when the cue being built starts, in audioCtx time
let cueBusyUntil = 0;
let cueLast = "";

function ensureAudio() {
  const AC = window.AudioContext || window.webkitAudioContext;
  if (!AC) return null;
  if (!audioCtx) {
    audioCtx = new AC();
    cueBusyUntil = 0;
    wireAudio(audioCtx);
  }
  if (audioCtx.state !== "running") audioCtx.resume().catch(() => {});
  return audioCtx;
}

// Master bus: a short soft room around the dry sound, then a gentle limiter.
function wireAudio(ctx) {
  audioMaster = ctx.createGain();
  audioMaster.gain.value = 1.8;
  const comp = ctx.createDynamicsCompressor();
  comp.threshold.value = -14;
  comp.knee.value = 18;
  comp.ratio.value = 4;
  comp.attack.value = 0.004;
  comp.release.value = 0.2;
  const len = Math.floor(ctx.sampleRate * 0.9);
  const room = ctx.createBuffer(2, len, ctx.sampleRate);
  for (let ch = 0; ch < 2; ch++) {
    const data = room.getChannelData(ch);
    for (let i = 0; i < len; i++) data[i] = (Math.random() * 2 - 1) * (1 - i / len) ** 4;
  }
  const reverb = ctx.createConvolver();
  reverb.buffer = room;
  const damp = ctx.createBiquadFilter();
  damp.type = "lowpass";
  damp.frequency.value = 3800;
  const wet = ctx.createGain();
  wet.gain.value = 0.22;
  audioMaster.connect(comp);
  audioMaster.connect(reverb).connect(damp).connect(wet).connect(comp);
  comp.connect(ctx.destination);
}

// Let go of the sound device once the cue has rung out. Holding it open keeps
// the PC awake, and a held device can stay silent after sleep or when the
// speakers change. The next cue opens a fresh one.
function releaseAudioWhenIdle(ctx) {
  clearTimeout(audioIdleTimer);
  audioIdleTimer = setTimeout(() => {
    audioCtx = null;
    ctx.close().catch(() => {});
  }, (cueBusyUntil - ctx.currentTime + 4) * 1000);
}

function audioTone(ctx, { freq, at = 0, dur = 0.25, type = "sine", gain = 0.08, attack = 0.006, slideTo = 0, pan = 0, detune = 0, filter = 0 }) {
  const t0 = cueStart + at;
  const osc = ctx.createOscillator();
  osc.type = type;
  osc.frequency.setValueAtTime(freq, t0);
  if (slideTo) osc.frequency.exponentialRampToValueAtTime(Math.max(20, slideTo), t0 + dur);
  if (detune) osc.detune.value = detune;
  const g = ctx.createGain();
  g.gain.setValueAtTime(0.0001, t0);
  g.gain.exponentialRampToValueAtTime(Math.max(0.0002, gain), t0 + attack);
  g.gain.exponentialRampToValueAtTime(0.0001, t0 + dur);
  let node = osc;
  if (filter) {
    const f = ctx.createBiquadFilter();
    f.type = "lowpass";
    f.frequency.setValueAtTime(filter, t0);
    f.Q.value = 0.6;
    node.connect(f);
    node = f;
  }
  let out = node;
  if (pan && ctx.createStereoPanner) {
    const p = ctx.createStereoPanner();
    p.pan.value = Math.max(-1, Math.min(1, pan));
    node.connect(p);
    out = p;
  }
  out.connect(g);
  g.connect(audioMaster);
  osc.start(t0);
  osc.stop(t0 + dur + 0.03);
}

function audioNoise(ctx, { at = 0, dur = 0.12, gain = 0.05, type = "bandpass", freq = 1200, freqTo = 0, q = 0.8, pan = 0 }) {
  const t0 = cueStart + at;
  const len = Math.max(1, Math.floor(ctx.sampleRate * Math.max(0.05, dur + 0.03)));
  const buffer = ctx.createBuffer(1, len, ctx.sampleRate);
  const data = buffer.getChannelData(0);
  for (let i = 0; i < len; i++) data[i] = Math.random() * 2 - 1;
  const src = ctx.createBufferSource();
  src.buffer = buffer;
  const f = ctx.createBiquadFilter();
  f.type = type;
  f.frequency.setValueAtTime(freq, t0);
  f.Q.value = q;
  if (freqTo) f.frequency.exponentialRampToValueAtTime(Math.max(30, freqTo), t0 + dur);
  const g = ctx.createGain();
  g.gain.setValueAtTime(0.0001, t0);
  g.gain.exponentialRampToValueAtTime(Math.max(0.0002, gain), t0 + 0.008);
  g.gain.exponentialRampToValueAtTime(0.0001, t0 + dur);
  src.connect(f);
  f.connect(g);
  let out = g;
  if (pan && ctx.createStereoPanner) {
    const p = ctx.createStereoPanner();
    p.pan.value = Math.max(-1, Math.min(1, pan));
    g.connect(p);
    out = p;
  }
  out.connect(audioMaster);
  src.start(t0);
  src.stop(t0 + dur + 0.02);
}

// Struck glass: a sine whose overtones flash on the hit and die away fast.
function audioBell(ctx, freq, at, gain = 0.09, dur = 0.5, pan = 0) {
  const t0 = cueStart + at;
  const strike = ctx.createOscillator();
  strike.frequency.value = freq * 3.5;
  const depth = ctx.createGain();
  depth.gain.setValueAtTime(freq * 1.4, t0);
  depth.gain.exponentialRampToValueAtTime(freq * 0.01, t0 + Math.min(0.16, dur));
  const osc = ctx.createOscillator();
  osc.frequency.value = freq;
  strike.connect(depth).connect(osc.frequency);
  const g = ctx.createGain();
  g.gain.setValueAtTime(0.0001, t0);
  g.gain.exponentialRampToValueAtTime(gain, t0 + 0.005);
  g.gain.exponentialRampToValueAtTime(0.0001, t0 + dur);
  const p = ctx.createStereoPanner();
  p.pan.value = pan;
  osc.connect(g).connect(p).connect(audioMaster);
  for (const o of [strike, osc]) { o.start(t0); o.stop(t0 + dur + 0.03); }
  audioTone(ctx, { freq: freq * 2, at, dur: dur * 0.6, gain: gain * 0.2, pan });
}

const CUES = {
  // Someone is live: a bright rising call that lands on an open octave.
  live: { len: 0.75, play(ctx) {
    audioNoise(ctx, { dur: 0.26, gain: 0.03, freq: 700, freqTo: 4200, q: 0.7 });
    audioTone(ctx, { freq: 146.83, dur: 0.6, gain: 0.07, attack: 0.02 });
    audioBell(ctx, 587.33, 0.00, 0.14, 0.50, -0.25);
    audioBell(ctx, 880.00, 0.09, 0.15, 0.55, 0.15);
    audioBell(ctx, 1174.66, 0.18, 0.16, 0.95, 0);
    audioBell(ctx, 1479.98, 0.30, 0.07, 0.80, 0.25);
  } },
  // Recording starts: a soft thump, then two notes up.
  record: { len: 0.45, play(ctx) {
    audioTone(ctx, { freq: 160, slideTo: 58, dur: 0.17, gain: 0.32, attack: 0.004 });
    audioNoise(ctx, { dur: 0.03, gain: 0.07, type: "highpass", freq: 1800 });
    audioBell(ctx, 523.25, 0.09, 0.13, 0.30, -0.1);
    audioBell(ctx, 783.99, 0.18, 0.15, 0.55, 0.1);
  } },
  // Recording ends: the same two notes back down.
  stop: { len: 0.45, play(ctx) {
    audioBell(ctx, 783.99, 0.00, 0.12, 0.28, 0.1);
    audioBell(ctx, 523.25, 0.10, 0.14, 0.50, -0.1);
    audioTone(ctx, { freq: 110, slideTo: 62, at: 0.10, dur: 0.20, gain: 0.20, attack: 0.006 });
  } },
  // The file is ready: a warm chord that opens upwards.
  saved: { len: 0.8, play(ctx) {
    audioTone(ctx, { freq: 130.81, dur: 0.8, gain: 0.07, attack: 0.03 });
    [523.25, 659.25, 783.99, 1046.5].forEach((f, i) => audioBell(ctx, f, i * 0.07, 0.11 + i * 0.012, 0.95, i * 0.14 - 0.2));
    audioNoise(ctx, { at: 0.2, dur: 0.4, gain: 0.014, freq: 3200, freqTo: 7000, q: 0.6 });
  } },
  // Something failed: two low notes down, firm but not shrill.
  error: { len: 0.5, play(ctx) {
    for (const [freq, at] of [[311.13, 0], [220, 0.16]]) {
      audioTone(ctx, { freq, at, dur: 0.34, type: "triangle", gain: 0.26, attack: 0.006, filter: 1400 });
      audioTone(ctx, { freq: freq / 2, at, dur: 0.36, gain: 0.14 });
    }
    audioNoise(ctx, { dur: 0.05, gain: 0.05, type: "lowpass", freq: 500 });
  } },
  // An update is waiting: two unhurried notes.
  ready: { len: 0.6, play(ctx) {
    audioBell(ctx, 698.46, 0.00, 0.11, 0.60, -0.15);
    audioBell(ctx, 1046.5, 0.16, 0.13, 0.95, 0.15);
  } },
  // Thank you for the star: a quick run of sparkles.
  star: { len: 0.8, play(ctx) {
    [783.99, 987.77, 1174.66, 1567.98, 1975.53, 2349.32].forEach((f, i) => audioBell(ctx, f, i * 0.055, 0.11 - i * 0.008, 0.45 + i * 0.09, i % 2 ? 0.35 : -0.35));
    audioNoise(ctx, { at: 0.1, dur: 0.5, gain: 0.018, freq: 4000, freqTo: 9000, q: 0.6 });
  } },
  // Moving around the app.
  tick: { len: 0.05, play(ctx) {
    audioTone(ctx, { freq: 1500, slideTo: 1050, dur: 0.05, gain: 0.12, attack: 0.002 });
    audioNoise(ctx, { dur: 0.014, gain: 0.03, type: "highpass", freq: 2600 });
  } },
};

function playCue(kind) {
  if (!state.settings || state.settings.notify_sound === false) return;
  const cue = CUES[kind];
  try {
    const ctx = ensureAudio();
    if (!ctx) return;
    // Cues take turns instead of piling up. A repeat of the one playing says
    // nothing new, and a tick is not worth waiting for.
    const wait = cueBusyUntil - ctx.currentTime;
    if (wait > 0 && (kind === "tick" || kind === cueLast || wait > 2)) return;
    cueStart = Math.max(ctx.currentTime + 0.02, cueBusyUntil);
    cueBusyUntil = cueStart + cue.len;
    cueLast = kind;
    cue.play(ctx);
    releaseAudioWhenIdle(ctx);
  } catch (e) { console.warn("sound cue failed:", e); }
}

// Keep assistive tech and Tab order inside an open dialog without hiding the
// dialog itself. Toast host sits outside .app so feedback stays announced.
function setModalInert(on) {
  const app = $(".app");
  if (app) app.inert = !!on;
}

/* ------------------------------------------------------------ record state */
/* The server is the source of truth: a job only counts as "recording" while it
   is actually capturing. stopping/converting are winding-down states. */
function recStatus(acc) {
  if (!acc) return "idle";
  const status = acc.job_status || "idle";
  if (status !== "idle") return status;
  return acc.recording ? "recording" : "idle";
}
function isRecording(acc) {
  const s = recStatus(acc);
  return s === "starting" || s === "recording";
}
function isBusy(acc) {
  const s = recStatus(acc);
  return s === "stopping" || s === "converting";
}
// A converting job has let go of the live, so the next recording may start.
function recButtonDisabled(acc) {
  return recStatus(acc) === "stopping";
}
function recButtonText(acc) {
  const s = recStatus(acc);
  if (s === "stopping") return "Stopping…";
  return isRecording(acc) ? "Stop" : "Record";
}

/* ------------------------------------------------------------- navigation */
const PAGE_META = {
  studio: ["Studio", "Live preview and multi-account recording"],
  accounts: ["Accounts", "Track, reorder and auto-record creators"],
  cookies: ["Cookies", "Manage local TikTok cookie profiles securely"],
  recordings: ["Recordings", "Every finished MP4 on this machine"],
  stats: ["Stats", "Viewer trends and recorded time"],
  activity: ["Activity", "Live event log for checks, recordings and errors"],
  settings: ["Settings", "Recording, automation and network"],
  feedback: ["Feedback", "Send a note to the maintainer"],
};

/* Context line in the top bar. The active page lives in the sidebar and the
   screen-reader title, so the visible top-bar text reports live state instead
   of repeating the nav label. */
function renderTopbarContext() {
  const el = $("#pageSub");
  if (!el) return;
  const tracked = state.accounts.length;
  const live = state.accounts.filter((a) => a.live).length;
  const rec = state.accounts.filter((a) => isRecording(a)).length;
  let text = "";
  switch (state.page) {
    case "studio":
      text = `${live} live · ${tracked} tracked · ${rec} recording`;
      break;
    case "accounts": {
      const auto = state.accounts.filter((a) => a.auto_record).length;
      text = `${tracked} tracked · ${live} live · ${auto} auto-record`;
      break;
    }
    case "cookies": {
      const n = (state.cookieProfiles || []).length;
      text = `${n} profile${n === 1 ? "" : "s"} · live detection ${n ? "active" : "degraded"}`;
      break;
    }
    case "recordings": {
      const n = state.recordings.length;
      text = `${n} file${n === 1 ? "" : "s"} · ${fmtBytes(state.storageBytes || 0)}`;
      break;
    }
    case "stats":
      text = "All-time viewer trends and recorded time";
      break;
    case "settings":
      text = $("#settingsDirty")?.textContent ? "Unsaved changes" : "Recording, automation and network";
      break;
    case "feedback":
      text = "Send a note to the maintainer";
      break;
    default:
      text = PAGE_META[state.page]?.[1] || "";
  }
  el.textContent = text;
}

// The fullscreen Multiview shell belongs to the Studio page only. Leaving it
// in "mv" on other pages hides navigation and makes them impossible to exit.
function syncShell() {
  document.body.classList.toggle("mv", state.page === "studio" && state.view === "grid");
}

// Asks a yes/no question in the app's own dialog. Resolves to true on yes.
function askConfirm({ title, text, yes, no = "Cancel" }) {
  const dialog = $("#askDialog");
  if (dialog.open) return Promise.resolve(false);
  $("#askTitle").textContent = title;
  $("#askText").textContent = text;
  $("#askYes").textContent = yes;
  $("#askCancel").textContent = no;
  dialog.returnValue = "";
  dialog.showModal();
  return new Promise((resolve) => {
    dialog.addEventListener("close", () => resolve(dialog.returnValue === "yes"), { once: true });
  });
}

function go(page, discardSettings = false) {
  if (state.page === "settings" && page !== "settings"
      && $("#settingsDirty")?.textContent && !discardSettings) {
    askConfirm({
      title: "Leave without saving?",
      text: "You changed some settings and haven't saved them.",
      yes: "Leave without saving", no: "Keep editing",
    }).then((ok) => { if (ok) go(page, true); });
    return;
  }
  if (state.page === "settings" && discardSettings) fillSettings();  // drop a theme being tried out
  if (state.page === "feedback" && page !== "feedback") {
    state.feedbackNewIds.clear();
    state.feedbackNotifiedMax = feedbackLastSeen();
  }
  const changedPage = state.page !== page;
  state.page = page;
  document.body.dataset.page = page;
  if (changedPage) playCue("tick");
  $$(".nav-item").forEach((b) => {
    const active = b.dataset.page === page;
    b.classList.toggle("active", active);
    if (active) b.setAttribute("aria-current", "page");
    else b.removeAttribute("aria-current");
  });
  $$(".page").forEach((p) => p.classList.toggle("active", p.id === `page-${page}`));
  $(".content").scrollTop = 0;
  syncShell();
  const [title] = PAGE_META[page] || ["", ""];
  $("#pageTitle").textContent = title;
  renderTopbarContext();
  if (page === "accounts") renderAccountsHint();
  if (page === "accounts") renderAccounts();
  if (page === "recordings") loadRecordings();
  if (page === "cookies") { resetCookieForm(); loadCookieProfiles(); }
  if (page === "stats") { renderStats(); loadRequestStats(); }
  if (page === "activity") renderLogs();
  if (page === "settings") loadEulerUsage();
  if (page === "feedback") {
    renderFeedbackState();
    setFeedbackNavBadge(false);
    refreshTelemetryStatus();
    loadFeedbackReplies();
  }
  if (page !== "studio") {
    // Stop burning bandwidth while the studio is not visible: tear the hero
    // stream down fully and remember it so it can reconnect on return.
    if (state.hero) state.heroNeedsResume = true;
    destroyPlayer();
    destroyGridPlayers();
    // Hidden <video autoplay> tiles must not linger and keep streaming after
    // an SSE update rebuilds the strip on another page.
    gridSignature = "";
    stripSig = "";
    stripOrderSig = "";
    const strip = $("#strip");
    if (strip) { strip.innerHTML = ""; strip.classList.remove("grid-mode"); }
  } else if (state.view === "hero") {
    // The strip is torn down when leaving Studio; rebuild it even when no hero
    // was ever selected (e.g. all accounts were offline on bootstrap and one
    // went live while another page was visible).
    renderHero();
    renderStrip();
    // Only the hero view may resume the hero; grid mode keeps it paused.
    if (state.heroNeedsResume || (state.hero && !heroStreamActive() && currentHero()?.live)) {
      resumeHero();
    } else if (state.hero) {
      try { $("#hero").play().catch(() => {}); } catch (_) {}
    }
  } else {
    // Grid mode: hero stays down, tiles are rendered only while visible.
    gridSignature = "";
    renderStrip();
  }
}

// Returning to the hero view (or the Studio tab) reconnects a hero whose
// player was destroyed when Multiview was entered or the page was left.
function resumeHero() {
  state.heroNeedsResume = false;
  const acc = currentHero();
  if (!acc || !acc.live) return;
  playHero(acc, state.quality, true);
}

// SSE updates must not create (or recreate) autoplaying grid tiles while the
// Studio is hidden — those players would stream audio/video in the background.
function studioVisible() {
  return state.page === "studio" && !document.hidden;
}

document.addEventListener("visibilitychange", () => {
  if (document.hidden) {
    // Long sessions / app sleep: stop every Multiview decoder rather than
    // keeping 16–36 background streams open, and cancel scheduled hero/grid
    // retries so a hidden window never generates reconnect traffic. A hero
    // with audio on keeps playing. A muted one is paused by the browser while
    // hidden and would come back stale or frozen, so it reconnects on return.
    if (state.hero && (!state.audioEnabled || state.heroRetryTimer)) {
      destroyPlayer();
      state.heroNeedsResume = true;
    }
    destroyGridPlayers();
    $$("#strip .tile.video video").forEach((v) => {
      try { v.pause(); v.removeAttribute("src"); v.load(); } catch (_) {}
    });
    gridSignature = "";
    return;
  }
  if (state.page !== "studio") return;
  if (state.view === "grid") {
    gridSignature = "";
    renderStrip();
  } else {
    // Hidden retries were cancelled; clear any lingering spinner if the hero
    // account went offline or was removed while the window was asleep.
    if (state.hero && !currentHero()?.live) {
      destroyPlayer();
      state.heroNeedsResume = true;
    }
    renderHero();
    renderStrip();
    if (state.hero && (state.heroNeedsResume || (!heroStreamActive() && currentHero()?.live))) {
      resumeHero();
    }
  }
});

/* ------------------------------------------------------------------ player */
function clearHeroTimers() {
  if (state.heroRetryTimer) { clearTimeout(state.heroRetryTimer); state.heroRetryTimer = 0; }
  if (state.heroStableTimer) { clearTimeout(state.heroStableTimer); state.heroStableTimer = 0; }
}

function destroyPlayer() {
  clearHeroTimers();
  state.heroToken++;  // invalidate any preview request still in flight
  if (state.heroController) {
    try { state.heroController.abort(); } catch (_) {}
    state.heroController = null;
  }
  try { if (state.player) { state.player.pause(); state.player.unload(); state.player.detachMediaElement(); state.player.destroy(); } } catch (_) {}
  try { if (state.hls) { state.hls.destroy(); } } catch (_) {}
  state.player = null;
  state.hls = null;
  const v = $("#hero");
  try { v.pause(); v.removeAttribute("src"); v.load(); } catch (_) {}
  $("#heroStage").classList.remove("playing", "portrait", "connecting", "retry-pending");
  $("#heroHint").removeAttribute("title");
  $("#heroSpinner").classList.remove("on");
}

// One preview config per transport, shared by the hero and every Multiview
// tile. Keeping latency chasing on the FLV loader and the low-latency HLS
// tuning in one place avoids drifting behaviour between the two views.
// Grid tiles can opt into tighter HLS buffers: up to 36 concurrent decoders
// would otherwise multiply the hero's buffer budget into hundreds of MB.
// Long-session preview recovery. There is no give-up cap while the account is
// live and the Studio is visible: exponential backoff with full jitter plus a
// deterministic per-account phase spreads up to 36 tiles across the retry
// window so a CDN/network hiccup cannot trigger a synchronized stampede.
const PREVIEW_RETRY_BASE_MS = 800;
const PREVIEW_RETRY_MAX_MS = 28000;
const PREVIEW_STABLE_MS = 30000; // uninterrupted playback resets the backoff
const PREVIEW_FIRST_PLAY_MS = 15000; // silent/hung stream gets a fresh preview URL

function accountHash(name, salt = 0) {
  const key = `${userKey(name)}:${salt}`;
  let h = 2166136261;
  for (let i = 0; i < key.length; i++) {
    h ^= key.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return (h >>> 0) / 4294967296;
}

// Deterministic phase + jitter: ~0.4–1.3s on the first retry, growing 1.55x
// per failure and capped at 28s (or 30s SSE). The phase depends on the account
// name, not on attempt order, so distinct tiles never fire in lockstep.
function previewRetryDelay(retries, name = "", salt = 0) {
  const exp = Math.min(PREVIEW_RETRY_MAX_MS, PREVIEW_RETRY_BASE_MS * Math.pow(1.55, Math.min(retries, 12)));
  const phase = 0.75 + 0.5 * accountHash(name, salt);
  const jitter = 0.7 + 0.6 * accountHash(name, salt * 31 + retries + 17);
  return Math.round(Math.min(PREVIEW_RETRY_MAX_MS, exp * phase * jitter));
}

function isThrottleError(e) {
  if (e?.status === 429 || e?.response?.code === 429) return true;
  return /(rate.?limit|too many|throttl|429)/i.test(
    String(e?.message || e?.details || e?.data?.error || "")
  );
}

// A shared retry scheduler for hero + tiles: keeps the "reconnecting" state
// visible and guarantees at most one pending retry per player.
function scheduleHeroRetry(gen, retries, hint) {
  clearHeroTimers();
  if (gen !== state.heroToken) return;
  const acc = currentHero();
  if (!acc || !acc.live || !studioVisible() || state.view !== "hero") {
    if (acc?.live) state.heroNeedsResume = true;  // the player is dead; reconnect on return
    $("#heroSpinner").classList.remove("on");
    $("#heroStage").classList.remove("connecting", "retry-pending");
    $("#heroHint").removeAttribute("title");
    return;
  }
  state.heroStreamFailed = false;  // stay in reconnecting, never "NO SIGNAL"
  if (hint) $("#heroHint").textContent = hint;
  $("#heroHint").title = "Click the preview to retry now";
  $("#heroStage").classList.add("connecting", "retry-pending");
  $("#heroSpinner").classList.add("on");
  renderHero();
  const delay = previewRetryDelay(retries, acc.username, 1);
  state.heroRetryTimer = setTimeout(() => {
    state.heroRetryTimer = 0;
    if (gen !== state.heroToken || !studioVisible() || state.view !== "hero") return;
    const latest = currentHero();
    if (!latest || !latest.live) {
      $("#heroSpinner").classList.remove("on");
      $("#heroStage").classList.remove("connecting", "retry-pending");
      $("#heroHint").removeAttribute("title");
      return;
    }
    destroyPlayer();
    playHero(latest, state.quality, true, retries + 1);
  }, delay);
}

function flvPreviewConfig() {
  return {
    // Keep a small stash buffer and at least ~1.5s of buffered media in
    // reserve. The old zero-buffer / 0.4s-reserve tuning turned every
    // quarter-second upstream hiccup into a visible buffer spinner.
    enableStashBuffer: true,
    stashInitialSize: 128 * 1024,
    liveBufferLatencyChasing: true,
    liveBufferLatencyMaxLatency: 5.0,
    liveBufferLatencyMinRemain: 1.5,
    lazyLoad: false,
    autoCleanupSourceBuffer: true,
  };
}

function hlsPreviewConfig({ compact = false } = {}) {
  const cfg = {
    lowLatencyMode: true,
    backBufferLength: 30,
    liveBackBufferLength: 15,
    liveSyncDurationCount: 2,
    maxLiveSyncPlaybackRate: 1.5,
    // Absorb multi-hundred-ms CDN gaps inside the player buffer instead of
    // surfacing them as stalls; fragment retries stay inside hls.js.
    maxBufferLength: 12,
    fragLoadingMaxRetry: 4,
    manifestLoadingMaxRetry: 3,
  };
  if (compact) {
    // Multiview tiles only: shorter forward/back buffers and a hard byte cap
    // bound memory across many simultaneous live decoders. Retry policy and
    // low-latency chasing stay identical to the hero.
    cfg.backBufferLength = 8;
    cfg.liveBackBufferLength = 6;
    cfg.maxBufferLength = 4;
    cfg.maxBufferSize = 12 * 1000 * 1000;
  }
  return cfg;
}

function startFlv(url, gen) {
  const v = $("#hero");
  v.muted = !state.audioEnabled;
  v.volume = state.audioVolume;
  const player = mpegts.createPlayer(
    { type: "flv", isLive: true, url },
    flvPreviewConfig()
  );
  state.player = player;
  player.attachMediaElement(v);
  player.load();
  const p = player.play();
  if (p && p.catch) p.catch(() => {});
  player.on(mpegts.Events.ERROR, (type, detail) => {
    if (type !== mpegts.ErrorTypes.NETWORK_ERROR || state.player !== player || gen !== state.heroToken) return;
    // Re-fetch /api/preview on the next attempt instead of replaying the same
    // CDN URL: a stream that ended needs fresh URLs, and the old loader is
    // destroyed by playHero() before the new one is created.
    scheduleHeroRetry(gen, state.heroRetries, "Stream error · reconnecting…");
  });
}

function startHls(url, gen) {
  const v = $("#hero");
  v.muted = !state.audioEnabled;
  v.volume = state.audioVolume;
  if (window.Hls && Hls.isSupported()) {
    const hls = new Hls(hlsPreviewConfig());
    state.hls = hls;
    hls.loadSource(url);
    hls.attachMedia(v);
    hls.on(Hls.Events.MANIFEST_PARSED, () => {
      const p = v.play();
      if (p && p.catch) p.catch(() => {});
    });
    hls.on(Hls.Events.ERROR, (_e, data) => {
      if (!data.fatal || state.hls !== hls || gen !== state.heroToken) return;
      scheduleHeroRetry(gen, state.heroRetries,
        isThrottleError(data) ? "Rate limited · retrying…" : "HLS error · retrying…");
    });
  } else {
    v.src = url;
    const p = v.play();
    if (p && p.catch) p.catch(() => {});
  }
}

// FLV stores its player in state.player, HLS in state.hls (or on the <video>
// itself for native HLS). Checking only state.player restarts HLS on every
// account broadcast.
function heroStreamActive() {
  return !!(state.player || state.hls || $("#hero")?.currentSrc);
}

async function playHero(acc, quality = 0, force = false, retries = 0) {
  if (!acc) return;
  if (!force && state.hero && state.hero.username === acc.username && heroStreamActive()) return;
  state.hero = acc;
  state.quality = quality;
  state.heroRetries = retries;
  destroyPlayer();  // bumps heroToken, invalidating earlier requests
  const gen = state.heroToken;
  // An explicit abort also kills the in-flight fetch; the token alone cannot
  // cancel the network request, only discard a late response.
  const controller = new AbortController();
  state.heroController = controller;
  renderHero();
  renderStrip();
  $("#heroStage").classList.add("connecting");
  $("#heroSpinner").classList.add("on");
  $("#heroHint").textContent = `Connecting to @${acc.username}…`;
  state.heroStreamFailed = false;
  try {
    const res = await api(`/api/preview/${encodeURIComponent(acc.username)}?q=${quality}`,
      { signal: controller.signal });
    // A newer tile/quality click (or a stop) superseded this request.
    if (gen !== state.heroToken || state.heroController !== controller) return;
    if (res?.error) throw new Error(res.error);
    if (!res || typeof res.mode !== "string" || typeof res.url !== "string" || !res.url) {
      throw new Error("Invalid preview response");
    }
    if (res.mode === "flv") startFlv(res.url, gen);
    else if (res.mode === "hls") startHls(res.url, gen);
    else throw new Error("Unsupported preview mode");
    $("#heroHint").textContent = `${res.quality || "Auto"} · ${res.mode.toUpperCase()} · ${state.audioEnabled ? "audio on" : "muted"}`;
    if (res.qualities) renderQualities(res.qualities, quality);
  } catch (e) {
    if (e?.name === "AbortError" || gen !== state.heroToken || state.heroController !== controller) return;
    // A synchronous failure after startFlv/startHls may have created a partial
    // stream; tear it down before scheduling the next backoff attempt.
    destroyPlayer();
    scheduleHeroRetry(state.heroToken, state.heroRetries,
      isThrottleError(e) ? "Rate limited · retrying…" : "Preview unavailable · retrying…");
  } finally {
    if (state.heroController === controller) state.heroController = null;
  }
}

function renderQualities(list, selected = 0) {
  const sel = $("#quality");
  sel.innerHTML = "";
  const safeList = Array.isArray(list)
    ? list.filter((q) => q && typeof q === "object")
    : [];
  safeList.forEach((q, i) => {
    const opt = document.createElement("option");
    opt.value = String(i);
    opt.textContent = `${q.label || `Stream ${i + 1}`} · ${String(q.format || "").toUpperCase()}`;
    if (i === selected) opt.selected = true;
    sel.appendChild(opt);
  });
  if (!safeList.length) {
    sel.innerHTML = '<option value="0">Auto</option>';
  }
  const label = sel.selectedOptions[0]?.textContent?.split(" · ")[0];
  if (label) $("#ovQuality").textContent = label;
}

function fitHeroStage() {
  const v = $("#hero");
  const stage = $("#heroStage");
  if (!v.videoWidth || !v.videoHeight) return;
  stage.classList.toggle("portrait", v.videoHeight > v.videoWidth * 1.05);
}

$("#hero").addEventListener("loadedmetadata", () => fitHeroStage());
$("#hero").addEventListener("playing", () => {
  state.heroStreamFailed = false;
  clearHeroTimers();
  // A sustained healthy stream earns a fresh backoff budget on the next blip.
  const gen = state.heroToken;
  state.heroStableTimer = setTimeout(() => {
    if (gen === state.heroToken) state.heroRetries = 0;
  }, PREVIEW_STABLE_MS);
  $("#heroPill").textContent = "LIVE";
  $("#heroPill").classList.add("on");
  $("#heroStage").classList.add("playing");
  $("#heroStage").classList.remove("connecting", "retry-pending");
  $("#heroHint").removeAttribute("title");
  $("#heroSpinner").classList.remove("on");
  fitHeroStage();
});
// Clicking the reconnecting hero forces an immediate attempt instead of
// waiting out the remaining backoff.
$("#heroStage").addEventListener("click", () => {
  if (!state.heroRetryTimer) return;
  const acc = currentHero();
  if (acc && acc.live) playHero(acc, state.quality, true, 0);
});
$("#hero").addEventListener("waiting", () => $("#heroSpinner").classList.add("on"));
// A live stream that ends or drops cleanly raises no player error; without
// this the last frame stays on screen forever.
$("#hero").addEventListener("ended", () => {
  if ($("#hero").ended) scheduleHeroRetry(state.heroToken, state.heroRetries, "Stream ended · reconnecting…");
});
$("#hero").addEventListener("error", () => $("#heroSpinner").classList.remove("on"));

/* ------------------------------------------------------------------- hero */
function currentHero() {
  if (!state.hero) return null;
  return state.accounts.find((a) => a.username === state.hero.username) || state.hero;
}

// An SSE check can take the hero account offline (or remove it) while its
// stream is still attached to #hero. Drop the player so the video stops
// rendering stale frames behind the OFFLINE pill, but keep the selection so
// resumeHero()/the live reconnect guard can bring it back when it goes live.
function pruneHeroStream() {
  if (!state.hero) return false;
  const acc = state.accounts.find((a) => a.username === state.hero.username);
  if (acc && acc.live) return false;
  destroyPlayer();
  state.heroNeedsResume = true;
  if (state.page === "studio") renderHero();
  return true;
}

function renderHeroEmpty() {
  const titleEl = $("#heroEmptyTitle");
  const textEl = $("#heroEmptyText");
  const actions = $("#heroEmptyActions");
  if (!titleEl || !textEl || !actions) return;
  const acc = currentHero();
  if (!acc) {
    if (!state.accounts.length) {
      titleEl.textContent = "No stream selected";
      textEl.textContent = "Add a creator to preview their live stream and record it here.";
      const hasCookies = (state.cookieProfiles || []).length > 0;
      actions.innerHTML =
        '<button class="btn btn-primary btn-sm" data-hero-action="add">Add your first account</button>' +
        (hasCookies ? "" : `<button class="btn btn-ghost btn-sm" data-hero-action="cookies">Set up cookies ${icon("arrow-right")}</button>`);
    } else {
      const names = state.accounts.slice(0, 3).map((a) => `@${a.username}`).join(", ");
      const more = state.accounts.length > 3 ? ` and ${state.accounts.length - 3} more` : "";
      const anyLive = state.accounts.some((a) => a.live);
      titleEl.textContent = anyLive ? "Pick a live account" : "Nobody is live right now";
      textEl.textContent = anyLive
        ? "Choose a live tile below to start the preview."
        : `Checking ${names}${more}. Preview starts automatically when one goes live.`;
      actions.innerHTML = anyLive
        ? '<button class="btn btn-primary btn-sm" data-hero-action="accounts">Open live accounts</button>'
        : '<button class="btn btn-primary btn-sm" data-hero-action="checkall">Check all now</button>' +
          `<button class="btn btn-ghost btn-sm" data-hero-action="accounts">Manage accounts ${icon("arrow-right")}</button>`;
    }
    return;
  }
  if (state.heroStreamFailed) {
    titleEl.textContent = "Signal lost";
    textEl.textContent = `Couldn't open the preview for @${acc.username}. Check the stream and try again.`;
    actions.innerHTML = '<button class="btn btn-primary btn-sm" data-hero-action="retry">Retry preview</button>';
    return;
  }
  if (!acc.live) {
    const when = acc.last_checked ? fmtLastChecked(acc.last_checked) : "not checked yet";
    titleEl.textContent = `@${acc.username} is offline`;
    textEl.textContent = `Last checked ${when}. We'll start the preview when they go live.`;
    actions.innerHTML =
      '<button class="btn btn-primary btn-sm" data-hero-action="check">Check now</button>' +
      `<button class="btn btn-ghost btn-sm" data-hero-action="tiktok">Open on TikTok ${icon("external")}</button>`;
    return;
  }
  titleEl.textContent = `Connecting to @${acc.username}…`;
  textEl.textContent = "Opening the live preview…";
  actions.innerHTML = "";
}

function renderHero() {
  const acc = currentHero();
  const pill = $("#heroPill");
  const stage = $("#heroStage");
  const heroCard = $(".hero");
  if (heroCard) heroCard.classList.toggle("no-stream", !acc);
  const ambient = acc ? (acc.cover || acc.avatar || "") : "";
  if (ambient) {
    stage.style.setProperty("--ambient", `url(${JSON.stringify(ambient)})`);
    stage.classList.add("has-ambient");
  } else {
    stage.style.removeProperty("--ambient");
    stage.classList.remove("has-ambient");
  }
  renderHeroEmpty();
  // Likes come with chat, so there is no number for creators without it.
  const likes = acc?.live && acc.save_chat ? chatLikes.get(coinKey(acc)) : 0;
  $("#ovLikesStat").hidden = !likes;
  $("#ovLikes").textContent = fmtNum(likes || 0);
  if (!acc) {
    $("#heroName").textContent = "No stream selected";
    const live = state.accounts.filter((a) => a.live).length;
    $("#heroSub").textContent = state.accounts.length
      ? `${state.accounts.length} accounts tracked · ${live} live`
      : "Add an account and check if they are live";
    pill.textContent = "OFFLINE";
    pill.classList.remove("on");
    ["heroRecord", "heroCheck", "heroTiktok", "quality", "fullscreenBtn", "audioToggle"]
      .forEach((id) => { const el = $(`#${id}`); if (el) el.disabled = true; });
    $("#heroTiktok").title = "";
    $("#heroHint").textContent = "Muted preview · click the speaker to listen";
    $("#ovViewers").textContent = "0";
    $("#ovQuality").textContent = "—";
    stage.classList.remove("connecting");
    $("#heroSpinner").classList.remove("on");
    return;
  }
  ["heroRecord", "heroCheck", "heroTiktok", "quality", "fullscreenBtn", "audioToggle"]
    .forEach((id) => { const el = $(`#${id}`); if (el) el.disabled = false; });
  pill.textContent = state.heroStreamFailed ? "NO SIGNAL" : acc.live ? "LIVE" : "OFFLINE";
  pill.classList.toggle("on", !!acc.live && !state.heroStreamFailed);
  $("#heroName").textContent = `@${acc.username}`;
  $("#heroSub").textContent = acc.title || (acc.live ? "Live now" : acc.error || "Not live right now");
  $("#ovViewers").textContent = fmtNum(acc.viewers);
  $("#ovQuality").textContent = $("#quality").selectedOptions[0]?.textContent?.split(" · ")[0] || "—";

  const btn = $("#heroRecord");
  const audio = $("#audioToggle");
  audio.title = state.audioEnabled ? "Mute live audio" : "Enable live audio";
  audio.setAttribute("aria-label", audio.title);
  audio.setAttribute("aria-pressed", String(state.audioEnabled));
  audio.classList.toggle("active", state.audioEnabled);
  const recording = isRecording(acc);
  const busy = recButtonDisabled(acc);
  btn.disabled = busy || (!acc.live && !recording);
  btn.title = !acc.live && !recording ? "Account is offline. Check live first" : "";
  btn.classList.toggle("recording", recording);
  btn.classList.toggle("busy", busy);
  // Job ticks call renderHero several times a second. Replacing innerHTML
  // recreates the button's children on every tick and can swallow a click.
  const btnHtml = busy
    ? `<span class="rec-dot"></span> Stopping…`
    : recording
      ? '<span class="rec-dot"></span> Stop recording'
      : '<span class="rec-dot"></span> Start recording';
  if (btn.innerHTML !== btnHtml) btn.innerHTML = btnHtml;
}

/* ------------------------------------------------------------------ strip */
let gridSignature = "";
// The hero-view strip is decorative (no players), so it only needs a DOM
// rebuild when live membership changes. SSE job/account ticks must not recreate
// its tiles — reloading the cover <img>s makes the strip flicker and lets a
// click land on a node that is about to be replaced.
let stripSig = "";
let stripOrderSig = "";

function setView(view, opts = {}) {
  const changedView = state.view !== view;
  state.view = view;
  try { localStorage.setItem("tk.view", view); } catch (_) {}
  if (changedView) playCue("tick");
  $$("#viewSeg .seg-btn").forEach((b) => b.classList.toggle("active", b.dataset.view === view));
  const studio = $(".studio");
  if (studio) studio.classList.toggle("multiview", view === "grid");
  $$("#viewSeg .seg-btn").forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.view === view)));
  syncShell();
  if (view === "grid") {
    // The hero would duplicate one of the tiles and waste bandwidth. Pausing
    // alone leaves state.player/state.hls and the /stream connection alive, so
    // destroy the player and reconnect it when the hero view comes back.
    if (state.hero) state.heroNeedsResume = true;
    destroyPlayer();
  } else {
    destroyGridPlayers();
    if (!opts.skipResume) {
      if (state.heroNeedsResume) {
        resumeHero();
      } else if (state.hero) {
        try { $("#hero").play().catch(() => {}); } catch (_) {}
      }
    }
  }
  gridSignature = "";
  stripSig = "";   // hero tiles and grid tiles are different DOM; force a rebuild
  stripOrderSig = "";
  renderStrip();
  if (view === "grid") {
    applyGridLayout();
    requestAnimationFrame(applyGridLayout);
  }
}

function clearTileTimers(username) {
  const key = userKey(username);
  if (state.tileRetryTimers[key]) {
    clearTimeout(state.tileRetryTimers[key]);
    delete state.tileRetryTimers[key];
  }
  if (state.tileStableTimers[key]) {
    clearTimeout(state.tileStableTimers[key]);
    delete state.tileStableTimers[key];
  }
  if (state.tileStartTimers[key]) {
    clearTimeout(state.tileStartTimers[key]);
    delete state.tileStartTimers[key];
  }
}

function destroyGridPlayers() {
  Object.values(state.gridPlayers || {}).forEach((p) => {
    try { p.pause(); p.unload(); p.detachMediaElement(); p.destroy(); } catch (_) {}
  });
  state.gridPlayers = {};
  // Cancel preview fetches and scheduled retries for tiles being torn down.
  Object.values(state.tileControllers || {}).forEach((c) => {
    try { c.abort(); } catch (_) {}
  });
  state.tileControllers = {};
  Object.keys(state.tileRetryTimers || {}).forEach(clearTileTimers);
  Object.keys(state.tileStableTimers || {}).forEach(clearTileTimers);
  Object.keys(state.tileStartTimers || {}).forEach(clearTileTimers);
}

// The number of Multiview tiles allowed to *autoplay* at once. Every player
// decodes a live feed and lays claim to GPU/surface memory; beyond a machine-
// specific count the Chromium renderer itself can die — and with it the whole
// window, since the app shuts its API down when the UI closes. Live accounts
// past this cap still render as click-to-play placeholders, so the cap is
// about concurrent decoders, not about how many feeds you can see. Preview
// streams are spread over extra loopback origins to lift the HTTP/1.1
// per-host connection ceiling that used to stall everything past ~5 tiles.
function gridPlayerLimit() {
  const raw = Number(state.settings && state.settings.grid_max_tiles) || 16;
  return Math.max(1, Math.min(state.remote ? 4 : 36, raw));
}

function isGridPlaying(name) {
  return state.gridPlaying.has(userKey(name));
}

function evictPausedPlayer(skip) {
  // The click that pushed us over the cap may only evict a *different* tile:
  // drop the playing tile with the fewest viewers to return to the cap.
  while (state.gridPlaying.size > gridPlayerLimit()) {
    const asc = state.accounts
      .filter((a) => a.live && isGridPlaying(a.username) && a.username !== skip)
      .sort((a, b) => (a.viewers || 0) - (b.viewers || 0));
    if (!asc.length) break;
    // The victim becomes an explicitly paused placeholder; without the mark
    // a within-cap slot after eviction would promote it straight back.
    state.gridPlaying.delete(userKey(asc[0].username));
    state.gridPaused.add(userKey(asc[0].username));
  }
}

/* Size the multiview grid so every tile fits on screen at once. Tiles are
   assumed to hold portrait (9:16) video, which TikTok lives almost always are. */
function applyGridLayout() {
  const strip = $("#strip");
  if (!strip || !strip.classList.contains("grid-mode")) return;
  const count = strip.querySelectorAll(".tile.video").length;
  // At 25+ tiles the cells get narrow (~110–155px at 1480x940); compact
  // overlays keep hover actions from colliding with the LIVE badge.
  // 4-tile grids stay untouched.
  strip.classList.toggle("compact-tiles", count >= 25);
  if (!count) {
    strip.style.setProperty("--cols", 1);
    strip.style.setProperty("--rows", 1);
    return;
  }
  const gap = 8;
  const w = strip.clientWidth || (window.innerWidth - 280);
  const h = strip.clientHeight || (window.innerHeight - 140);
  const aspect = 9 / 16;
  let best = { score: -1, cols: 1, rows: count };
  for (let rows = 1; rows <= count; rows++) {
    const cols = Math.ceil(count / rows);
    const cellW = (w - gap * (cols - 1)) / cols;
    const cellH = (h - gap * (rows - 1)) / rows;
    if (cellW <= 0 || cellH <= 0) continue;
    const shown = Math.min(cellW, cellH * aspect);
    if (shown > best.score) best = { score: shown, cols, rows };
  }
  strip.style.setProperty("--cols", best.cols);
  strip.style.setProperty("--rows", best.rows);
}

let gridResizeTimer = 0;
window.addEventListener("resize", () => {
  if (state.view !== "grid") return;
  clearTimeout(gridResizeTimer);
  gridResizeTimer = setTimeout(applyGridLayout, 120);
});

function renderStrip() {
  // SSE account updates fire on every page; never rebuild autoplaying tiles
  // while the Studio is hidden.
  if (!studioVisible()) return;
  const strip = $("#strip");
  const allLive = state.accounts
    .filter((a) => a.live)
    .sort((a, b) => (b.viewers || 0) - (a.viewers || 0));
  $("#stripCount").textContent = `${allLive.length} live · ${state.accounts.length} tracked`;
  strip.classList.toggle("grid-mode", state.view === "grid");

  if (state.view === "grid") return renderGrid(allLive);
  // The hero-view strip never holds players (each tile click swaps the single
  // hero feed), so it keeps its decorative display cap of 9 — unrelated to the
  // Multiview autoplay cap (36). Use Multiview to see all 36 live feeds.
  const live = allLive.slice(0, 9);

  const sig = live.length
    ? live.map((a) => userKey(a.username)).sort().join("|")
    : (state.accounts.length
      ? "empty:offline:" + state.accounts.map((a) => userKey(a.username)).sort().join("|")
      : "empty:no-accounts");
  const orderSig = live.map((a) => userKey(a.username)).join("|");
  const hasStrip = strip.querySelector(".tile:not(.video), .strip-empty, .offline-chips");
  if (sig === stripSig && hasStrip) {
    // Membership is unchanged: a job tick or a viewer-count broadcast only
    // needs the cheap fields refreshed. Keep the existing nodes so the cover
    // images don't reload and an in-flight tile click isn't torn down.
    if (orderSig !== stripOrderSig) {
      live.forEach((acc) => {
        const el = strip.querySelector(`.tile[data-user="${CSS.escape(acc.username)}"]:not(.video)`);
        if (el) strip.appendChild(el);  // move only — no node recreation
      });
      stripOrderSig = orderSig;
    }
    updateStripMeta(live);
    if (!live.length) {
      state.accounts.forEach((acc) => {
        const chip = strip.querySelector(`.offline-chip[data-user="${CSS.escape(acc.username)}"] .offline-meta`);
        if (chip) chip.textContent = acc.last_checked ? `offline · ${fmtLastChecked(acc.last_checked)}` : "offline · not checked";
      });
    }
    return;
  }
  stripSig = sig;
  stripOrderSig = orderSig;

  destroyGridPlayers();
  strip.innerHTML = "";
  if (!state.accounts.length) {
    strip.innerHTML = `<div class="strip-empty"><span>No accounts yet. Add a creator to start checking.</span><button class="text-btn" data-strip-action="add">Add your first account</button></div>`;
    strip.querySelector("[data-strip-action='add']")?.addEventListener("click", () => {
      go("accounts");
      setTimeout(() => $("#quickAdd")?.focus(), 40);
    });
    return;
  }
  if (!live.length) {
    const chips = state.accounts.map((acc) => {
      const meta = acc.last_checked ? `offline · ${fmtLastChecked(acc.last_checked)}` : "offline · not checked";
      return `<button class="offline-chip" data-user="${esc(acc.username)}" title="Open Accounts">
        <span class="offline-dot"></span>
        <span class="offline-name">@${esc(acc.username)}</span>
        <span class="offline-meta">${esc(meta)}</span>
      </button>`;
    }).join("");
    strip.innerHTML = `<div class="offline-chips">${chips}
      <button class="offline-chip manage" data-manage-all><span class="offline-name">Manage all (${state.accounts.length})</span> ${icon("arrow-right")}</button>
    </div>`;
    strip.querySelectorAll("[data-user], [data-manage-all]").forEach((el) =>
      el.addEventListener("click", () => go("accounts"))
    );
    return;
  }

  live.forEach((acc) => {
    const el = document.createElement("div");
    el.className = "tile" + (state.hero?.username === acc.username ? " active" : "");
    el.dataset.user = acc.username;
    el.setAttribute("role", "button");
    el.tabIndex = 0;
    el.setAttribute("aria-label", `Play @${acc.username} live`);
    el.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); playHero(acc, 0); }
    });
    const cover = acc.cover || acc.avatar;
    el.innerHTML = `
      <div class="tile-fallback">${esc(initial(acc.username))}</div>
      ${cover ? `<img src="${esc(cover)}" alt="" width="150" height="200" onerror="this.remove()"/>` : ""}
      <div class="tile-shade"></div>
      <span class="tile-live">LIVE</span>
      ${isRecording(acc) ? '<span class="tile-rec"></span>' : ""}
      <div class="tile-body">
        <div class="tile-name">@${esc(acc.username)}</div>
        <div class="tile-meta">${fmtNum(acc.viewers)} watching</div>
      </div>`;
    el.addEventListener("click", () => playHero(acc, 0));
    strip.appendChild(el);
  });
}

// Refresh viewer counts, the selected tile and the recording dot without
// destroying the tiles. Called on every SSE tick; the cover <img> stays put.
function updateStripMeta(live) {
  const strip = $("#strip");
  if (!strip) return;
  live.forEach((acc) => {
    const el = strip.querySelector(`.tile[data-user="${CSS.escape(acc.username)}"]:not(.video)`);
    if (!el) return;
    const meta = el.querySelector(".tile-meta");
    if (meta) meta.textContent = `${fmtNum(acc.viewers)} watching`;
    el.classList.toggle("active", state.hero?.username === acc.username);
    const rec = el.querySelector(".tile-rec");
    if (isRecording(acc)) {
      if (!rec) el.insertAdjacentHTML("beforeend", '<span class="tile-rec"></span>');
    } else if (rec) rec.remove();
  });
}

// Placeholder slots carry no player, so they can be added/removed without
// touching the live video tiles (and their network streams).
function buildGridPlaceholder(m) {
  const el = document.createElement("div");
  el.className = "tile video";
  el.dataset.user = m.username;
  const ambient = m.acc?.cover || m.acc?.avatar || "";
  if (ambient) {
    el.style.setProperty("--tile-ambient", `url(${JSON.stringify(ambient)})`);
    el.classList.add("has-ambient");
  }
  const pending = state.pendingAdds.has(m.key);
  el.classList.add(pending ? "is-pending" : "is-queued");
  el.innerHTML = `
    ${pending ? '<div class="tile-spinner" aria-hidden="true"></div>' : ""}
    <div class="tile-fallback">${esc(initial(m.username))}</div>
    <div class="tile-shade"></div>
    <div class="tile-badge ${pending ? "pending" : "offline"}"><i></i>${pending ? "RESOLVING…" : "OFFLINE"}</div>
    <div class="tile-actions">
      ${pending ? "" : '<button data-check title="Check live status again">Check</button>'}
      <button data-remove title="${pending ? "Cancel adding this account" : "Remove this account"}">${pending ? "Cancel" : "Remove"}</button>
    </div>
    <div class="tile-body">
      <div class="tile-name">@${esc(m.username)}</div>
      <div class="tile-meta">${pending ? "Checking TikTok…" : "Added, not live yet"}</div>
    </div>`;
  if (pending) {
    el.querySelector("[data-remove]").addEventListener("click", (e) => {
      e.stopPropagation();
      cancelQuickAdd(m.key);
    });
  } else {
    el.querySelector("[data-check]").addEventListener("click", (e) => {
      e.stopPropagation();
      checkQueuedAccount(m.key);
    });
    el.querySelector("[data-remove]").addEventListener("click", (e) => {
      e.stopPropagation();
      removeQueuedAccount(m.key);
    });
  }
  return el;
}

// A live feed whose player slot sits above the autoplay cap: shows cover and
// info but no decoder, and plays when clicked (pausing the weakest tile to
// stay within the cap). Beyond-cap tiles are what made Multiview spawn the
// 6th concurrent decoded player on some machines — keep them cheap.
function buildPausedTile(acc) {
  const el = document.createElement("div");
  el.className = "tile video is-paused";
  el.dataset.user = acc.username;
  const ambient = acc.cover || acc.avatar || "";
  if (ambient) {
    el.style.setProperty("--tile-ambient", `url(${JSON.stringify(ambient)})`);
    el.classList.add("has-ambient");
  }
  el.innerHTML = `
    <div class="tile-pause-btn" title="Play this live feed (pauses the weakest tile)"><i></i><span>PLAY</span></div>
    <div class="tile-fallback">${esc(initial(acc.username))}</div>
    <div class="tile-shade"></div>
    <div class="tile-badge${isRecording(acc) ? " rec" : ""}"><i></i>${isRecording(acc) ? "REC" : "LIVE"}</div>
    <div class="tile-actions">
      <button data-play title="Play this live feed (pauses the weakest tile)" aria-label="Play this live feed">${icon("play")}</button>
    </div>
    <div class="expand-hint" data-expand title="Open in hero player"></div>
    <div class="tile-body">
      <div class="tile-name">@${esc(acc.username)}</div>
      <div class="tile-meta">${fmtNum(acc.viewers)} watching</div>
    </div>`;
  el.querySelector("[data-play]").addEventListener("click", (e) => {
    e.stopPropagation();
    playGridTile(acc);
  });
  el.querySelectorAll("[data-expand]").forEach((n) =>
    n.addEventListener("click", () => expandTile(acc))
  );
  return el;
}

// Jump from a Multiview tile straight into the hero player. Setting state.hero
// and skipping setView's resume path avoids firing a wasted preview request
// for whatever was selected before, so the switch starts immediately.
function expandTile(acc) {
  if (!acc) return;
  state.hero = acc;
  state.heroNeedsResume = false;
  state.heroStreamFailed = false;
  setView("hero", { skipResume: true });
  playHero(acc, 0, true);
}

function playGridTile(acc) {
  if (!acc || !acc.live) return;
  state.gridPlaying.add(userKey(acc.username));
  state.gridPaused.delete(userKey(acc.username));  // an explicit pause is over
  evictPausedPlayer(acc.username);
  // Force a real rebuild: renderGrid() starts exactly one player per player
  // slot. Do not issue a second request for this tile.
  gridSignature = "";
  renderStrip(); // membership changed: rebuild the grid with the new slotting
}

/* Player slots for a live list (in display order) under renderGrid's budget
   rule: explicit plays slot first (trimmed to the cap weakest-last, exactly
   as renderGrid evicts), then the remaining budget fills in order skipping
   tiles the user paused. pauseGridTile signs the grid with this so its
   signature matches the next render instead of forcing a full rebuild.
   Keep in sync with the slotting loop in renderGrid(). */
function computeGridSlots(live, cap, playing, paused) {
  const kept = new Set();
  for (const a of live) {
    const key = userKey(a.username);
    if (playing.has(key) && kept.size < cap) kept.add(key);
  }
  let autoBudget = Math.max(0, cap - kept.size);
  const slots = new Set();
  for (const a of live) {
    const key = userKey(a.username);
    if (kept.has(key)) {
      slots.add(key);
    } else if (autoBudget > 0 && !paused.has(key) && !playing.has(key)) {
      slots.add(key);
      autoBudget -= 1;
    }
  }
  return slots;
}

async function pauseGridTile(acc) {
  // Tear the tile's decoder down for real (data acquisition and memory stop),
  // cancel any pending retry/fetch, then free the slot so the next render
  // draws it as a paused placeholder.
  clearTileTimers(acc.username);
  const controller = state.tileControllers[acc.username];
  if (controller) {
    try { controller.abort(); } catch (_) {}
    delete state.tileControllers[acc.username];
  }
  const entry = state.gridPlayers[acc.username];
  if (entry) {
    try { entry.pause(); entry.destroy(); } catch (_) {}
    delete state.gridPlayers[acc.username];
  }
  const el = $(`.tile.video[data-user="${CSS.escape(acc.username)}"]`);
  if (el) {
    const v = el.querySelector("video");
    if (v) {
      try { v.pause(); v.removeAttribute("src"); v.load(); } catch (_) {}
    }
  }
  state.gridPlaying.delete(userKey(acc.username));
  // Within the autoplay cap the slot maker would immediately hand the tile
  // a decoder again; recording the pause prevents that silent resume.
  state.gridPaused.add(userKey(acc.username));
  // Keep the signature in sync so a later render does not treat this as a
  // full player-set change and rebuild (pause) every other preview. The
  // slots must come from renderGrid's budget rule, not the tile's index:
  // a paused tile inside the cap frees its slot to the next feed, so an
  // index-based signature disagreed with the render and rebuilt everything.
  const _live = state.accounts.filter((a) => a.live)
    .sort((a, b) => (b.viewers || 0) - (a.viewers || 0));
  gridSignature = [...computeGridSlots(
    _live, gridPlayerLimit(), state.gridPlaying, state.gridPaused,
  )].sort().join("|");
  // Swap only this tile to its paused placeholder so the other live previews
  // keep playing instead of rebuilding the whole grid (which paused all of them).
  const tile = $(`.tile.video[data-user="${CSS.escape(acc.username)}"]`);
  if (tile) {
    tile.replaceWith(buildPausedTile(acc));
    applyGridLayout();
  }
}

function renderGrid(live) {
  if (!studioVisible()) return;
  const strip = $("#strip");
  // A queued tile must still point at a tracked, still-offline account (it may
  // have gone live or been removed while Multiview was hidden).
  for (const name of [...state.queuedAdds]) {
    const acc = findAccount(name);
    if (!acc || acc.live) state.queuedAdds.delete(name);
  }
  // Live feeds, in-flight adds and newly added offline accounts share one
  // grid. Membership (not viewer counts) decides when players are rebuilt.
  // Pending and queued accounts are the same placeholder slot: resolving an
  // add updates just that tile in place instead of restarting every player.
  // A tile the user played stays reserved only while the account is still
  // tracked and live; an offline/removed account must free its slot instead
  // of silently reserving a decoder the next time it streams.
  for (const name of [...state.gridPlaying]) {
    const acc = state.accounts.find((a) => userKey(a.username) === name);
    if (!acc || !acc.live) state.gridPlaying.delete(name);
  }
  for (const name of [...state.gridPaused]) {
    const acc = state.accounts.find((a) => userKey(a.username) === name);
    if (!acc || !acc.live) state.gridPaused.delete(name);
  }

  // Reconcile actual active players BEFORE rendering. A reduced cap, hidden
  // view, restored gridPlaying, or stale explicit picks cannot leave more than
  // `gridPlayerLimit()` decoders alive. Evict weakest viewers first; convert
  // evicted keys to paused placeholders, then fill remaining slots normally.
  const playerCap = gridPlayerLimit();
  const liveByKey = new Map(live.map((a) => [userKey(a.username), a]));
  const activeKeys = [...state.gridPlaying].filter((key) => liveByKey.has(key));
  if (activeKeys.length > playerCap || state.gridPlaying.size > playerCap) {
    const keep = new Set(
      activeKeys
        .sort((a, b) => ((liveByKey.get(b)?.viewers || 0) - (liveByKey.get(a)?.viewers || 0)))
        .slice(0, playerCap),
    );
    for (const key of [...state.gridPlaying]) {
      if (keep.has(key)) continue;
      state.gridPlaying.delete(key);
      if (liveByKey.has(key)) state.gridPaused.add(key);
    }
  }

  const members = [];
  const seen = new Set();
  const addMember = (username, acc, player = false) => {
    const key = userKey(username);
    if (!key || seen.has(key)) return;
    seen.add(key);
    members.push({ key, username, acc: acc || null, player });
  };
  let autoBudget = Math.max(0, playerCap - state.gridPlaying.size);
  live.forEach((a) => {
    const key = userKey(a.username);
    let player = state.gridPlaying.has(key);
    if (!player && autoBudget > 0 && !state.gridPaused.has(key)) {
      player = true;
      autoBudget -= 1;
    }
    addMember(a.username, a, player);
  });
  state.pendingAdds.forEach((key) => {
    const acc = findAccount(key);
    addMember(acc?.username || key, acc);
  });
  state.queuedAdds.forEach((key) => {
    const acc = findAccount(key);
    if (acc && !acc.live) addMember(acc.username, acc);
  });

  // Only a real player <-> placeholder slot change rebuilds the grid. A
  // pending -> queued transition keeps both the key and the slot kind, so the
  // existing tile stays put and is settled in place by quickAdd().
  // Only live player membership forces a full rebuild. Placeholder changes
  // are reconciled in place so adding/cancelling one slot never blanks out
  // every live preview.
  const playerSig = members.filter((m) => m.player).map((m) => m.key).sort().join("|");
  if (playerSig === gridSignature && strip.querySelector(".tile.video")) {
    const slots = new Set(members.filter((m) => !m.player).map((m) => m.key));
    strip.querySelectorAll(".tile.video.is-pending, .tile.video.is-queued, .tile.video.is-paused").forEach((el) => {
      if (!slots.has(userKey(el.dataset.user))) el.remove();
    });
    members.filter((m) => !m.player && !strip.querySelector(
      `.tile.video[data-user="${CSS.escape(m.username)}"]`)).forEach((m) => {
        strip.appendChild(m.acc && m.acc.live ? buildPausedTile(m.acc) : buildGridPlaceholder(m));
      });
    updateGridMeta(live);
    applyGridLayout();
    return;
  }
  gridSignature = playerSig;
  destroyGridPlayers();
  strip.innerHTML = "";

  if (!members.length) {
    strip.innerHTML = `<div class="strip-empty">No one is live right now. Add an @username above to check them here. Multiview plays up to ${gridPlayerLimit()} live feeds at once; the rest stay paused until you click them.</div>`;
    return;
  }

  members.forEach((m) => {
    const el = document.createElement("div");
    el.className = "tile video";
    el.dataset.user = m.username;
    const ambient = m.acc?.cover || m.acc?.avatar || "";
    if (ambient) {
      el.style.setProperty("--tile-ambient", `url(${JSON.stringify(ambient)})`);
      el.classList.add("has-ambient");
    }

    if (!m.player) {
      // Placeholder tiles deliberately have no <video>: only live members
      // may start a stream player.
      strip.appendChild(m.acc && m.acc.live ? buildPausedTile(m.acc) : buildGridPlaceholder(m));
      return;
    }

    const acc = m.acc;
    el.innerHTML = `
      <video muted playsinline autoplay></video>
      <div class="tile-fallback">${esc(initial(acc.username))}</div>
      <div class="tile-shade"></div>
      <div class="tile-badge${isRecording(acc) ? " rec" : ""}"><i></i>${isRecording(acc) ? "REC" : "LIVE"}</div>
      <div class="tile-actions">
        <button data-pause title="Pause this feed" aria-label="Pause this feed">${icon("pause")}</button>
        <button data-rec class="${isRecording(acc) ? "rec" : ""}" ${recButtonDisabled(acc) ? "disabled" : ""}>${recButtonText(acc)}</button>
        <button data-expand>Expand</button>
      </div>
      <div class="expand-hint" data-expand title="Open in hero player"></div>
      <div class="tile-body">
        <div class="tile-name">@${esc(acc.username)}</div>
        <div class="tile-meta">${fmtNum(acc.viewers)} watching</div>
      </div>`;
    strip.appendChild(el);

    el.querySelectorAll("[data-expand]").forEach((n) =>
      n.addEventListener("click", (e) => { e.stopPropagation(); expandTile(acc); })
    );
    el.querySelector("[data-rec]").addEventListener("click", (e) => {
      e.stopPropagation();
      toggleRecord(acc);
    });
    el.querySelector("[data-pause]").addEventListener("click", (e) => {
      e.stopPropagation();
      pauseGridTile(acc);
    });
    // Only live members reach this branch; placeholders have no video element.
    const video = el.querySelector("video");
    el.addEventListener("click", () => {
      if (el.classList.contains("is-reconnecting") || el.classList.contains("is-error")) {
        forceRetryGridTile(acc, video, el);
      }
    });
    startTilePlayer(acc, video, el);
  });
  applyGridLayout();
  requestAnimationFrame(applyGridLayout);
}

// A tile that once played has its fallback hidden inline; restore it when the
// stream fails so "reconnecting"/"no signal" is actually visible.
function tileStatus(tile, text, error = false) {
  const fb = tile.querySelector(".tile-fallback");
  if (fb) { fb.textContent = text; fb.style.display = ""; }
  tile.classList.toggle("is-error", error);
  tile.classList.toggle("is-reconnecting", !error);
  const badge = tile.querySelector(".tile-badge");
  if (badge) badge.innerHTML = `<i></i>${text.toUpperCase()}`;
}

function updateGridMeta(live) {
  live.forEach((acc) => {
    const el = $(`.tile.video[data-user="${CSS.escape(acc.username)}"]`);
    if (!el) return;
    const meta = el.querySelector(".tile-meta");
    if (meta) meta.textContent = `${fmtNum(acc.viewers)} watching`;
    const rec = el.querySelector("[data-rec]");
    if (rec) {
      rec.textContent = recButtonText(acc);
      rec.classList.toggle("rec", isRecording(acc));
      rec.disabled = recButtonDisabled(acc);
    }
    const badge = el.querySelector(".tile-badge");
    if (badge && !el.classList.contains("is-reconnecting") && !el.classList.contains("is-error")) {
      badge.classList.toggle("rec", isRecording(acc));
      badge.innerHTML = `<i></i>${isRecording(acc) ? "REC" : "LIVE"}`;
    }
    el.classList.toggle("active", state.hero?.username === acc.username);
  });
}

// User-click retry on a reconnecting/error tile: cancel the backoff timer,
// drop the failed loader and attempt immediately with a fresh backoff budget.
function forceRetryGridTile(acc, video, tile) {
  if (!studioVisible() || state.view !== "grid") return;
  const key = userKey(acc.username);
  clearTileTimers(key);
  const c = state.tileControllers[acc.username];
  if (c) { try { c.abort(); } catch (_) {} delete state.tileControllers[acc.username]; }
  const entry = state.gridPlayers[acc.username];
  if (entry) {
    try { entry.pause(); entry.unload(); entry.detachMediaElement(); entry.destroy(); } catch (_) {}
    delete state.gridPlayers[acc.username];
  }
  try { video.pause(); video.removeAttribute("src"); video.load(); } catch (_) {}
  tileStatus(tile, "reconnecting…");
  startTilePlayer(acc, video, tile, 0);
}

async function startTilePlayer(acc, video, tile, retries = 0) {
  if (!studioVisible()) return;
  const key = userKey(acc.username);
  // At most one pending retry (and one preview fetch) per tile at any time.
  clearTileTimers(key);
  const controller = new AbortController();
  state.tileControllers[acc.username] = controller;
  const current = () => state.tileControllers[acc.username] === controller;
  const live = () => {
    const a = findAccount(acc.username);
    return !!(a && a.live);
  };

  // Retry listener set is replaced on each attempt so long sessions don't
  // accumulate video listeners on the same <video> element.
  if (video.__previewHandlers) {
    video.__previewHandlers.forEach(([ev, fn]) => video.removeEventListener(ev, fn));
  }
  const handlers = [];
  const on = (ev, fn) => { video.addEventListener(ev, fn); handlers.push([ev, fn]); };
  video.__previewHandlers = handlers;

  // Called on fetch failure, FLV network error or fatal HLS error. Keeps the
  // tile in "reconnecting…" indefinitely while the account is live and the
  // Studio is visible; gives up only when offline/hidden/paused/destroyed.
  const scheduleRetry = (throttled, hint) => {
    const previous = state.tileRetryTimers[key];
    if (previous) { clearTimeout(previous); delete state.tileRetryTimers[key]; }
    if (state.tileStableTimers[key]) { clearTimeout(state.tileStableTimers[key]); delete state.tileStableTimers[key]; }
    if (state.tileStartTimers[key]) { clearTimeout(state.tileStartTimers[key]); delete state.tileStartTimers[key]; }
    if (!current() || !tile.isConnected || !studioVisible() || !live()) {
      tile.classList.remove("is-reconnecting", "is-error");
      const badge = tile.querySelector(".tile-badge");
      if (badge) { badge.classList.remove("rec"); badge.innerHTML = "<i></i>LIVE"; }
      return;
    }
    tileStatus(tile, hint || "reconnecting…");
    const n = throttled ? retries + 2 : retries;
    const delay = previewRetryDelay(n, acc.username, 2);
    state.tileRetryTimers[key] = setTimeout(() => {
      delete state.tileRetryTimers[key];
      if (!current() || !tile.isConnected || !studioVisible() || !live()) return;
      const entry = state.gridPlayers[acc.username];
      if (entry) {
        try { entry.pause(); entry.unload(); entry.detachMediaElement(); entry.destroy(); } catch (_) {}
        delete state.gridPlayers[acc.username];
      }
      startTilePlayer(acc, video, tile, retries + 1);
    }, delay);
  };

  // A silent upstream or stalled loader can leave the tile on its fallback
  // letter with no player error event; force a fresh preview attempt instead.
  state.tileStartTimers[key] = setTimeout(() => {
    delete state.tileStartTimers[key];
    if (!current() || !tile.isConnected || !studioVisible() || !live()) return;
    if (tile.classList.contains("is-reconnecting") || tile.classList.contains("is-error")) return;
    try { controller.abort(); } catch (_) {}
    scheduleRetry(false, "reconnecting…");
  }, PREVIEW_FIRST_PLAY_MS);

  on("loadedmetadata", () => {
    if (video.videoWidth && video.videoHeight) {
      tile.classList.toggle("portrait", video.videoHeight > video.videoWidth * 1.05);
    }
  });
  on("ended", () => { if (current() && video.ended) scheduleRetry(false); });
  on("playing", () => {
    if (!current()) return;
    if (state.tileStableTimers[key]) clearTimeout(state.tileStableTimers[key]);
    if (state.tileStartTimers[key]) { clearTimeout(state.tileStartTimers[key]); delete state.tileStartTimers[key]; }
    const stableGen = state.tileControllers[acc.username];
    // A sustained healthy stream restores the fast-retry budget.
    state.tileStableTimers[key] = setTimeout(() => {
      if (state.tileControllers[acc.username] === stableGen) retries = 0;
    }, PREVIEW_STABLE_MS);
    const fb = tile.querySelector(".tile-fallback");
    if (fb) fb.style.display = "none";
    tile.classList.remove("is-reconnecting", "is-error");
    const badge = tile.querySelector(".tile-badge");
    if (badge) { badge.classList.remove("rec"); badge.innerHTML = "<i></i>LIVE"; }
  });

  try {
    const res = await api(`/api/preview/${encodeURIComponent(acc.username)}?q=0`,
      { signal: controller.signal });
    // The strip may have been rebuilt while the preview request was in flight.
    if (!current() || !tile.isConnected) return;
    if (res.error) throw new Error(res.error);
    if (!res || typeof res.mode !== "string" || typeof res.url !== "string" || !res.url) {
      throw new Error("Invalid preview response");
    }
    if (res.mode === "hls") {
      if (window.Hls && Hls.isSupported()) {
        const hls = new Hls(hlsPreviewConfig({ compact: true }));
        hls.loadSource(res.url);
        hls.attachMedia(video);
        hls.on(Hls.Events.MANIFEST_PARSED, () => video.play().catch(() => {}));
        const entry = { destroy: () => hls.destroy(), pause: () => video.pause(), unload: () => {}, detachMediaElement: () => {} };
        state.gridPlayers[acc.username] = entry;
        hls.on(Hls.Events.ERROR, (_e, data) => {
          if (!data.fatal || state.gridPlayers[acc.username] !== entry || !tile.isConnected || !current()) return;
          scheduleRetry(isThrottleError(data));
        });
      } else {
        video.src = res.url;
        video.play().catch(() => {});
        state.gridPlayers[acc.username] = { destroy: () => {}, pause: () => video.pause(), unload: () => {}, detachMediaElement: () => {} };
        on("error", () => {
          if (!current()) return;
          scheduleRetry(false);
        });
      }
    } else {
      const player = mpegts.createPlayer(
        { type: "flv", isLive: true, url: res.url },
        flvPreviewConfig()
      );
      player.attachMediaElement(video);
      player.load();
      player.play()?.catch?.(() => {});
      state.gridPlayers[acc.username] = player;
      // The proxy reconnects upstream itself, but a dead CDN URL or a throttled
      // client still needs a fresh preview URL rather than a frozen tile.
      player.on(mpegts.Events.ERROR, (type) => {
        if (type !== mpegts.ErrorTypes.NETWORK_ERROR) return;
        if (state.gridPlayers[acc.username] !== player || !tile.isConnected || !current()) return;
        scheduleRetry(false);
      });
    }
  } catch (e) {
    if (e?.name === "AbortError" || !current() || !tile.isConnected) return;
    // Keep the controller alive so scheduleRetry's current() guard accepts
    // this attempt; the next startTilePlayer (or teardown) replaces it.
    if (!live() || !studioVisible()) return;
    scheduleRetry(isThrottleError(e), isThrottleError(e) ? "rate limited…" : "reconnecting…");
  }
}

/* --------------------------------------------------------------- accounts */
function avatarContentType(b64) {
  if (b64.startsWith("/9j")) return "image/jpeg";
  if (b64.startsWith("iVBOR")) return "image/png";
  if (b64.startsWith("UklGR")) return "image/webp";
  if (b64.startsWith("R0lG")) return "image/gif";
  return "image/jpeg";
}

// Cached bytes render instantly (even offline); the remote URL is the
// refreshable fallback, and its failure falls back to initials.
function avatarHtml(acc) {
  if (acc.avatar_cached) {
    return `<img src="${esc("data:" + avatarContentType(acc.avatar_cached) + ";base64," + acc.avatar_cached)}" alt="${esc(acc.username)} avatar"/>`;
  }
  if (acc.avatar) {
    return `<img src="${esc(acc.avatar)}" alt="${esc(acc.username)} avatar" onerror="avatarFallback(this)" data-user="${esc(acc.username)}"/>`;
  }
  return esc(initial(acc.username));
}

function avatarFallback(img) {
  img.outerHTML = esc(initial(img.dataset.user || ""));
}

// Chat controls stay hidden until an Euler key is verified; the server stores
// a key only after that. Chat cannot run through a proxy.
function chatReady() {
  return !!state.settings.euler_api_key && !state.settings.proxy;
}

function accountRowDeltaKey(acc) {
  // Exactly the fields a row renders. Job ticks stream elapsed/bytes through
  // the accounts payload; those are not in the key, so a recording in
  // progress no longer makes the accounts page rebuild rows every ~0.5s.
  return [
    acc.nickname, acc.title, acc.room_id, Boolean(acc.live),
    Number(acc.viewers || 0), Number(acc.last_checked || 0),
    (acc.tags || []).join(), String(acc.notes || ""), Number(acc.priority || 0),
    Number(acc.cookie_profile ?? 0), Boolean(acc.auto_record), acc.avatar_cached || "", acc.avatar || "",
    acc.cookie_status || "", acc.platform || "", chatReady() && !!acc.save_chat, chatReady(),
    // Record-button/recording state comes from job fields; transitions are
    // rare, so including them does not reintroduce churn.
    String(acc.job_status || "idle"), Boolean(acc.recording),
  ].join("\u0001");
}

function cookieBadge(acc) {
  const status = acc.cookie_status;
  if (!status || status === "ok") return "";
  if (status === "expired" || status === "blocked") {
    const label = status === "expired" ? "cookies expired" : "rate-limited/blocked";
    return `<span class="cookie-chip bad" data-act="cookies" role="button" tabindex="0" title="Live creators may look offline until this is fixed. Click to check again">${label}</span>`;
  }
  return `<span class="cookie-chip dim" title="Cookie status could not be determined">cookie ?</span>`;
}

let accountSelectAnchorKey = "";
let pendingAccountDeleteKeys = [];

function selectedAccountObjects() {
  if (!(state.selectedAccounts instanceof Set)) state.selectedAccounts = new Set();
  return state.accounts.filter((a) => state.selectedAccounts.has(userKey(a.username)));
}

function pruneAccountSelection() {
  if (!(state.selectedAccounts instanceof Set)) state.selectedAccounts = new Set();
  const valid = new Set(state.accounts.map((a) => userKey(a.username)));
  for (const key of [...state.selectedAccounts]) {
    if (!valid.has(key)) state.selectedAccounts.delete(key);
  }
  if (accountSelectAnchorKey && !valid.has(accountSelectAnchorKey)) accountSelectAnchorKey = "";
}

function updateAccountsSelectionUI() {
  const list = $("#accountsList");
  if (!list) return;
  const selected = selectedAccountObjects();
  const selectedKeys = new Set(selected.map((a) => userKey(a.username)));
  const count = selected.length;
  const total = state.accounts.length;
  const busy = state.accountBulkBusy;
  const selectAll = $("#accSelectAll");
  if (selectAll) {
    selectAll.disabled = total === 0 || !!busy;
    selectAll.checked = total > 0 && count === total;
    selectAll.indeterminate = count > 0 && count < total;
  }
  list.querySelectorAll(".acc-row").forEach((row) => {
    const key = userKey(row.dataset.username);
    const on = selectedKeys.has(key);
    row.classList.toggle("is-selected", on);
    row.draggable = !busy;
    const cb = row.querySelector("[data-acc-select]");
    if (cb) {
      cb.checked = on;
      cb.disabled = !!busy;
    }
  });
  const bar = $("#accountsBulkBar");
  if (!bar) return;
  bar.hidden = count === 0 && !busy;
  bar.classList.toggle("is-busy", !!busy);
  const countEl = $("#accountsSelectionCount");
  const detailEl = $("#accountsSelectionDetail");
  const liveCount = selected.filter((a) => a.live).length;
  const recCount = selected.filter((a) => isRecording(a) || isBusy(a)).length;
  if (countEl) {
    if (busy) {
      const verb = busy.kind === "delete" ? "Removing" : "Updating";
      countEl.textContent = `${verb} ${busy.total} account${busy.total === 1 ? "" : "s"}…`;
    } else {
      countEl.textContent = `${count} selected`;
    }
  }
  if (detailEl) {
    if (busy) {
      detailEl.textContent = "";
      detailEl.classList.remove("is-warn");
    } else {
      const parts = [];
      if (liveCount) parts.push(`${liveCount} live`);
      if (recCount) parts.push(`${recCount} recording`);
      detailEl.textContent = parts.length ? parts.join(" · ") : "Shift-click selects a range";
      detailEl.classList.toggle("is-warn", recCount > 0);
    }
  }
  const autoOn = $("#accBulkAutoOn");
  const autoOff = $("#accBulkAutoOff");
  const noSel = count === 0 || !!busy;
  if (autoOn) {
    autoOn.disabled = noSel || !selected.some((a) => !a.auto_record);
    autoOn.title = autoOn.disabled && !noSel
      ? "All selected accounts already have auto-record on"
      : "Turn auto-record on for selected accounts";
  }
  if (autoOff) {
    autoOff.disabled = noSel || !selected.some((a) => a.auto_record);
    autoOff.title = autoOff.disabled && !noSel
      ? "All selected accounts already have auto-record off"
      : "Turn auto-record off for selected accounts";
  }
  const clearBtn = $("#accClearSelection");
  if (clearBtn) clearBtn.disabled = noSel;
  const delBtn = $("#accBulkDelete");
  if (delBtn) delBtn.disabled = noSel;
  const delLabel = $("#accBulkDeleteLabel");
  if (delLabel) {
    delLabel.textContent = busy && busy.kind === "delete" ? "Removing…" : `Remove (${count})`;
  }
}

function setAccountBulkBusy(busy) {
  state.accountBulkBusy = busy;
  const status = $("#accountsBulkStatus");
  if (status) {
    status.textContent = busy
      ? (busy.kind === "delete"
        ? `Removing ${busy.total} account${busy.total === 1 ? "" : "s"}…`
        : `Updating auto-record for ${busy.total} account${busy.total === 1 ? "" : "s"}…`)
      : "";
  }
  updateAccountsSelectionUI();
}

function removeAccountsLocally(keys) {
  const removed = new Set(keys.map(userKey));
  if (!removed.size) return;
  state.accounts = state.accounts.filter((a) => !removed.has(userKey(a.username)));
  for (const key of removed) {
    state.selectedAccounts.delete(key);
    if (state.jobs) delete state.jobs[key];
    if (state.gridPlaying) state.gridPlaying.delete(key);
    if (state.gridPaused) state.gridPaused.delete(key);
  }
  if (accountSelectAnchorKey && removed.has(accountSelectAnchorKey)) accountSelectAnchorKey = "";
}

function openAccountsDeleteModal(accounts = selectedAccountObjects()) {
  if (state.accountBulkBusy) return;
  if (!accounts.length) return;
  pendingAccountDeleteKeys = accounts.map((a) => userKey(a.username));
  const count = accounts.length;
  const modal = $("#accountsDeleteModal");
  if (!modal) return;
  $("#accDeleteTitle").textContent = count === 1 ? `Remove @${accounts[0].username}?` : `Remove ${count} accounts?`;
  $("#accDeleteDesc").innerHTML = count === 1
    ? "This account will be removed from tracking. It will stop being checked for live streams."
    : `These <b>${count} accounts</b> will be removed from tracking. They will stop being checked for live streams.`;
  const active = accounts.filter((a) => isRecording(a) || isBusy(a));
  const activeKeys = new Set(active.map((a) => userKey(a.username)));
  const warning = $("#accDeleteWarning");
  if (warning) {
    warning.hidden = active.length === 0;
    if (active.length) {
      const activeNames = active.map((a) => `@${a.username}`);
      const shown = activeNames.slice(0, 3);
      const more = active.length - shown.length;
      const who = shown.join(", ") + (more > 0 ? ` and ${more} more` : "");
      $("#accDeleteWarningText").textContent = active.length === 1
        ? `${who} is recording or finishing up. Removing it stops that recording.`
        : `${who} are recording or finishing up. Removing them stops those recordings.`;
    }
  }
  const list = $("#accDeleteList");
  if (list) {
    list.innerHTML = accounts.map((a) => {
      const recording = activeKeys.has(userKey(a.username));
      return `<span role="listitem"${recording ? ' class="is-recording"' : ""}>@${esc(a.username)}${recording ? '<em class="rec-flag">REC</em>' : ""}</span>`;
    }).join("");
    list.scrollTop = 0;
    list.hidden = count === 1;  // the title already names it
  }
  $("#accDeleteCancel").textContent = count === 1 ? "Keep account" : "Keep accounts";
  const confirmBtn = $("#accDeleteConfirm");
  if (confirmBtn) {
    confirmBtn.disabled = false;
    confirmBtn.textContent = count === 1 ? "Remove account" : `Remove ${count} accounts`;
  }
  state.modalReturnFocus = document.activeElement;
  // Keep keyboard focus and screen readers inside the confirmation while it
  // is open: everything behind the modal becomes inert.
  document.querySelector(".app")?.setAttribute("inert", "");
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  $("#accDeleteCancel")?.focus();
}

function closeAccountsDeleteModal(restoreFocus = true) {
  const modal = $("#accountsDeleteModal");
  if (!modal) return;
  pendingAccountDeleteKeys = [];
  modal.classList.remove("open");
  document.querySelector(".app")?.removeAttribute("inert");
  const target = state.modalReturnFocus;
  state.modalReturnFocus = null;
  if (restoreFocus && target?.isConnected) target.focus();
  else if (modal.contains(document.activeElement)) document.activeElement.blur();
  modal.setAttribute("aria-hidden", "true");
}

function trapModalFocus(e, modal) {
  if (!modal?.classList.contains("open") || e.key !== "Tab") return;
  const focusables = [...modal.querySelectorAll('button:not([disabled]), [tabindex="0"]')]
    .filter((el) => el.getClientRects().length > 0);
  if (!focusables.length) return;
  const first = focusables[0];
  const last = focusables[focusables.length - 1];
  const active = document.activeElement;
  if (e.shiftKey) {
    if (active === first || !modal.contains(active)) {
      e.preventDefault();
      last.focus();
    }
  } else if (active === last || !modal.contains(active)) {
    e.preventDefault();
    first.focus();
  }
}

function focusAfterAccountRemoval() {
  const first = document.querySelector("#accountsList [data-acc-select]");
  if (first && first.getClientRects().length) { first.focus(); return; }
  const emptyAdd = $("#accountsEmptyAdd");
  if (emptyAdd && emptyAdd.getClientRects().length) { emptyAdd.focus(); return; }
  $("#checkAllBtn2")?.focus();
}

async function bulkRemoveAccounts(names, opener = null) {
  if (state.accountBulkBusy || !names.length) return;
  const total = names.length;
  setAccountBulkBusy({ kind: "delete", total });
  try {
    const res = await api("/api/accounts/bulk-delete", {
      method: "POST",
      body: JSON.stringify({ names }),
    });
    const removedRaw = Array.isArray(res?.removed) ? res.removed : names;
    const removedKeys = removedRaw.map((k) => userKey(String(k)));
    const heroKey = state.hero ? userKey(state.hero.username) : "";
    removeAccountsLocally(removedKeys);
    if (heroKey && removedKeys.includes(heroKey)) {
      destroyPlayer();
      state.hero = null;
      state.heroNeedsResume = false;
    }
    setAccountBulkBusy(null);
    renderAll();
    const removedCount = removedKeys.length;
    if (removedCount === total) {
      toast(`Removed ${removedCount} account${removedCount === 1 ? "" : "s"}`, "success");
    } else if (removedCount === 0) {
      toast("Those accounts were already gone", "info");
    } else {
      toast(`Removed ${removedCount} of ${total} accounts`, "success");
    }
    focusAfterAccountRemoval();
  } catch (e) {
    setAccountBulkBusy(null);
    updateAccountsSelectionUI();
    toast(`Could not remove accounts: ${e.message}. Nothing was removed`, "error");
    if (opener?.isConnected && opener.getClientRects().length) opener.focus();
  }
}

function confirmAccountsDelete() {
  if (state.accountBulkBusy) return;
  const modal = $("#accountsDeleteModal");
  if (!modal?.classList.contains("open")) return;
  const keys = pendingAccountDeleteKeys.slice();
  const keySet = new Set(keys);
  const opener = state.modalReturnFocus;
  closeAccountsDeleteModal(false);
  const names = state.accounts
    .filter((a) => keySet.has(userKey(a.username)))
    .map((a) => a.username);
  if (names.length) bulkRemoveAccounts(names, opener);
  else focusAfterAccountRemoval();
}

async function bulkSetAutoRecord(desired) {
  if (state.accountBulkBusy) return;
  const selected = selectedAccountObjects();
  const targets = selected.filter((a) => !!a.auto_record !== desired);
  if (!targets.length) {
    toast(`Auto-record is already ${desired ? "on" : "off"} for the selected account${selected.length === 1 ? "" : "s"}`, "info");
    return;
  }
  const names = targets.map((a) => a.username);
  setAccountBulkBusy({ kind: "auto", total: names.length });
  try {
    const res = await api("/api/accounts/bulk-auto-record", {
      method: "POST",
      body: JSON.stringify({ names, enabled: desired }),
    });
    const updatedRaw = Array.isArray(res?.updated) ? res.updated : names;
    const updated = new Set(updatedRaw.map((k) => userKey(String(k))));
    let changed = 0;
    state.accounts.forEach((acc) => {
      if (!updated.has(userKey(acc.username))) return;
      acc.auto_record = desired;
      changed += 1;
    });
    setAccountBulkBusy(null);
    if (state.page === "accounts") renderAccounts();
    renderAccountsHint();
    renderWatchlist();
    toast(`Auto-record ${desired ? "on" : "off"} for ${changed} account${changed === 1 ? "" : "s"}`, "success");
  } catch (e) {
    setAccountBulkBusy(null);
    updateAccountsSelectionUI();
    toast(`Could not update auto-record: ${e.message}`, "error");
  }
}

// The line under @username, without repeating it when the nickname is the same.
function accountSubtitle(acc) {
  const same = userKey(acc.nickname) === userKey(acc.username);
  return (same ? "" : acc.nickname) || acc.title
    || (same ? "" : acc.room_id ? `room ${acc.room_id}` : "not checked yet");
}

function buildAccountRow(acc, idx) {
  const key = userKey(acc.username);
  const selected = state.selectedAccounts.has(key);
  const bulkBusy = !!state.accountBulkBusy;
  const row = document.createElement("div");
  row.className = `acc-row${selected ? " is-selected" : ""}`;
  row.draggable = !bulkBusy;
  row.dataset.username = acc.username;
  row.dataset.idx = String(idx);
  const recording = isRecording(acc);
  const anyAuto = state.accounts.some((a) => a.auto_record);
  const master = !!state.settings.auto_record;
  const tags = acc.tags || [];
  const tagChips = tags.slice(0, 2).map((t) => `<span class="tag-chip">${esc(t)}</span>`).join("")
    + (tags.length > 2 ? `<span class="tag-chip muted">+${tags.length - 2}</span>` : "");
  row.innerHTML = `
      <label class="acc-check" title="Select @${esc(acc.username)}">
        <input type="checkbox" data-acc-select ${selected ? "checked" : ""} ${bulkBusy ? "disabled" : ""} aria-label="Select @${esc(acc.username)}" />
      </label>
      <div class="acc-grip" title="Drag to reorder">
        ${icon("grip")}
      </div>
      <div class="acc-id">
        <div class="avatar">${avatarHtml(acc)}</div>
        <div class="acc-text">
          <div class="acc-name">@${esc(acc.username)} ${cookieBadge(acc)}</div>
          <div class="acc-sub">${esc(accountSubtitle(acc))}</div>
        </div>
      </div>
      <div class="acc-status">
        <span class="status-chip ${acc.live ? "live" : ""}">
          <span class="sdot"></span>${acc.live ? "LIVE" : "offline"}
        </span>
        ${acc.live ? `<span class="acc-viewers">${fmtNum(acc.viewers)} watching</span>` : ""}
      </div>
      <div class="acc-sub acc-checked" data-checked="${Number(acc.last_checked) || 0}"
           title="${Number(acc.last_checked) ? esc(new Date(Number(acc.last_checked) * 1000).toLocaleString()) : "Never checked"}">${fmtLastChecked(acc.last_checked)}</div>
      <div class="acc-details-cell" title="${esc(acc.notes || "")}">
        <div class="acc-detail-line">${tagChips || '<span class="acc-no-tags">No tags</span>'}${Number(acc.priority) ? `<span class="detail-meta">Priority ${Number(acc.priority)}</span>` : ""}${acc.notes ? '<span class="note-mark" title="Has a private note">note</span>' : ""}</div>
        <button class="text-btn acc-edit-btn" type="button" data-edit-details>Edit details</button>
      </div>
      <div class="acc-switch-cell${chatReady() ? " has-chat" : ""}">
        ${chatReady() ? '<span aria-hidden="true">Auto</span>' : ""}
        <label class="switch${anyAuto && !master && acc.auto_record ? " warn" : ""}"
               title="${anyAuto && !master && acc.auto_record ? "Master auto-record is off in Settings, so this toggle won't record" : "Auto-record when live"}">
          <input type="checkbox" ${acc.auto_record ? "checked" : ""} data-auto="${esc(acc.username)}" aria-label="Auto-record @${esc(acc.username)}"/>
          <i></i>
        </label>
        ${chatReady() ? `<span aria-hidden="true">Chat</span>
        <label class="switch" title="Save chat with recordings">
          <input type="checkbox" ${acc.save_chat ? "checked" : ""} data-chat aria-label="Save chat for @${esc(acc.username)}"/>
          <i></i>
        </label>` : ""}
      </div>
      <div class="acc-actions">
        <button class="mini-btn" data-act="check">Check</button>
        <button class="mini-btn acc-record-btn ${recording ? "recording" : ""}" data-act="record" ${recButtonDisabled(acc) ? "disabled" : ""}>
          ${recButtonText(acc)}
        </button>
        <div class="menu-wrap">
          <button class="icon-btn menu-trigger" type="button" data-menu="account" aria-haspopup="menu" aria-expanded="false" title="More actions for @${esc(acc.username)}" aria-label="More actions for @${esc(acc.username)}">${icon("more")}</button>
          <div class="menu" role="menu" hidden>
            <button class="menu-item" type="button" data-act="open-tiktok" role="menuitem">${icon("external")}Open on TikTok</button>
            <button class="menu-item phone-only" type="button" data-move="-1" role="menuitem">${icon("step-back")}Move up</button>
            <button class="menu-item phone-only" type="button" data-move="1" role="menuitem">${icon("step-forward")}Move down</button>
            <div class="menu-sep" role="separator"></div>
            <button class="menu-item danger" type="button" data-act="remove" role="menuitem">${icon("trash")}Remove account</button>
          </div>
        </div>
      </div>`;

    const selectBox = row.querySelector("[data-acc-select]");
    selectBox?.addEventListener("click", (e) => {
      if (state.accountBulkBusy) {
        updateAccountsSelectionUI();
        return;
      }
      const on = selectBox.checked;
      const anchor = accountSelectAnchorKey;
      if (e.shiftKey && anchor && anchor !== key) {
        const keys = state.accounts.map((a) => userKey(a.username));
        const from = keys.indexOf(anchor);
        const to = keys.indexOf(key);
        if (from >= 0 && to >= 0) {
          const lo = Math.min(from, to), hi = Math.max(from, to);
          for (let i = lo; i <= hi; i++) {
            if (on) state.selectedAccounts.add(keys[i]);
            else state.selectedAccounts.delete(keys[i]);
          }
        } else if (on) state.selectedAccounts.add(key);
        else state.selectedAccounts.delete(key);
      } else if (on) state.selectedAccounts.add(key);
      else state.selectedAccounts.delete(key);
      accountSelectAnchorKey = key;
      updateAccountsSelectionUI();
    });

    const cookieChip = row.querySelector('[data-act="cookies"]');
    if (cookieChip) {
      const checkCookies = async () => {
        const original = cookieChip.textContent;
        cookieChip.textContent = "checking…";
        try {
          const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/check-cookies`, { method: "POST" });
          toast(res?.cookie_status === "ok" ? "Cookies are working" : `Cookie status: ${res?.cookie_status || "unknown"}`, res?.cookie_status === "ok" ? "success" : "warn");
        } catch (e) { toast(e.message, "error"); }
        finally { cookieChip.textContent = original; }
      };
      cookieChip.addEventListener("click", checkCookies);
      cookieChip.addEventListener("keydown", (ev) => {
        if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); checkCookies(); }
      });
    }
    const checkBtn = row.querySelector('[data-act="check"]');
    checkBtn.addEventListener("click", async () => {
      if (checkBtn.disabled) return;
      checkBtn.disabled = true;
      checkBtn.textContent = "Checking…";
      try {
        const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/check`, { method: "POST" });
        const live = !!res?.account?.live;
        toast(live ? `@${acc.username} is LIVE · ${fmtNum(res.account.viewers)} watching`
                   : `@${acc.username} is offline`, live ? "success" : "info");
      } catch (e) { toast(e.message, "error"); }
      finally { checkBtn.disabled = false; checkBtn.textContent = "Check"; }
    });
    row.querySelector('[data-act="record"]').addEventListener("click", () => toggleRecord(acc));
    const menuTrigger = row.querySelector(".menu-trigger");
    const menu = row.querySelector(".menu");
    if (menuTrigger && menu) {
      menuTrigger.addEventListener("click", (e) => {
        e.stopPropagation();
        const open = menu.hidden;
        closeRowMenus();
        if (open) {
          menu.hidden = false;
          menuTrigger.setAttribute("aria-expanded", "true");
        }
      });
    }
    row.querySelector('[data-act="open-tiktok"]')?.addEventListener("click", () => {
      closeRowMenus();
      window.open(`https://www.tiktok.com/@${encodeURIComponent(acc.username)}`, "_blank");
    });
    row.querySelector("[data-chat]")?.addEventListener("change", async (e) => {
      try {
        await api(`/api/accounts/${encodeURIComponent(acc.username)}`, {
          method: "PATCH",
          body: JSON.stringify({ save_chat: e.target.checked }),
        });
      } catch (err) {
        toast(err.message, "error");
        e.target.checked = !e.target.checked;  // keep the toggle in sync
      }
    });
    row.querySelector('[data-act="remove"]').addEventListener("click", () => {
      closeRowMenus();
      row.querySelector(".menu-trigger").focus();  // focus returns here on cancel
      openAccountsDeleteModal([acc]);
    });
    row.querySelector("[data-auto]").addEventListener("change", async (e) => {
      try {
        await api(`/api/accounts/${encodeURIComponent(acc.username)}`, {
          method: "PATCH",
          body: JSON.stringify({ auto_record: e.target.checked }),
        });
      } catch (err) {
        toast(err.message, "error");
        e.target.checked = !e.target.checked;  // keep the toggle in sync
      }
    });
    const detailsCell = row.querySelector(".acc-details-cell");
    const openAccountDetails = () => openAccountDetailsEditor(acc, row);
    row.querySelector("[data-edit-details]")?.addEventListener("click", (e) => {
      e.stopPropagation();
      openAccountDetails();
    });
    detailsCell.addEventListener("dblclick", (e) => {
      if (e.target.closest("button")) return;
      openAccountDetails();
    });

    // Row wiring that incremental updates rely on: each freshly built row
    // carries its own handlers, so repeated renderAccountsChanged() calls
    // never accumulate duplicates.
    row.addEventListener("dragstart", (e) => {
      if (state.accountBulkBusy) { e.preventDefault(); return; }
      dragName = row.dataset.username;
      e.dataTransfer.setData("text/plain", dragName);  // required by Firefox
      row.classList.add("dragging");
      e.dataTransfer.effectAllowed = "move";
    });
    row.addEventListener("dragend", () => {
      dragName = null;
      $$(".acc-row").forEach((r) => r.classList.remove("dragging", "drop-target"));
    });
    row.addEventListener("dragover", (e) => {
      e.preventDefault();
      if (row.dataset.username !== dragName) row.classList.add("drop-target");
    });
    row.addEventListener("dragleave", () => row.classList.remove("drop-target"));
    row.addEventListener("drop", async (e) => {
      e.preventDefault();
      row.classList.remove("drop-target");
      if (state.accountBulkBusy || !dragName || dragName === row.dataset.username) return;
      await moveAccount(dragName, row.dataset.username);
    });
    row.querySelectorAll("[data-move]").forEach((btn) => btn.addEventListener("click", async () => {
      closeRowMenus();
      const names = state.accounts.map((a) => a.username);
      const other = names[names.indexOf(acc.username) + Number(btn.dataset.move)];
      if (other && !state.accountBulkBusy) await moveAccount(acc.username, other);
    }));
    return row;
}

function closeRowMenus() {
  $$(".menu-trigger[aria-expanded='true']").forEach((btn) => {
    btn.setAttribute("aria-expanded", "false");
    const menu = btn.closest(".menu-wrap")?.querySelector(".menu");
    if (menu) menu.hidden = true;
  });
}

/* Move one account to another's place, by drag or from the row menu. */
async function moveAccount(fromName, toName) {
  const order = state.accounts.map((a) => a.username);
  const snapshot = state.accounts.slice();
  const from = order.indexOf(fromName);
  const to = order.indexOf(toName);
  order.splice(to, 0, order.splice(from, 1)[0]);
  state.accounts = order.map((n) => state.accounts.find((a) => a.username === n)).filter(Boolean);
  renderAccounts();
  renderStrip();
  renderWatchlist();
  try {
    await api("/api/accounts/reorder", { method: "POST", body: JSON.stringify({ order }) });
  } catch (e) {
    state.accounts = snapshot;
    renderAccounts(); renderStrip(); renderWatchlist();
    toast(e.message, "error");
  }
}

function openAccountDetailsEditor(acc, row) {
  closeRowMenus();
  $$(".acc-edit-row").forEach((el) => el.remove());
  const cp = Number(acc.cookie_profile ?? 0);
  const profiles = Array.isArray(state.cookieProfiles) ? state.cookieProfiles : [];
  let options = `<option value="0"${cp === 0 ? " selected" : ""}>Default (0)</option>`;
  profiles.forEach((p, i) => {
    const idx = Number(p.index ?? i);
    options += `<option value="${idx}"${idx === cp ? " selected" : ""}>${esc(p.name || `Profile ${idx}`)} (${idx})</option>`;
  });
  if (cp !== 0 && !profiles.some((p, i) => Number(p.index ?? i) === cp)) {
    options += `<option value="${cp}" selected>Profile ${cp}</option>`;
  }
  const editor = document.createElement("div");
  editor.className = "acc-edit-row";
  editor.dataset.for = acc.username;
  editor.innerHTML = `
    <div class="acc-edit-head"><strong>@${esc(acc.username)} details</strong><span class="muted">Stored on this PC only</span></div>
    <div class="acc-edit-fields">
      <label>Tags <input class="input input-sm" data-edit-field="tags" placeholder="gaming, tutorial" value="${esc((acc.tags || []).join(", "))}" /></label>
      <label>Priority <input class="input input-sm" data-edit-field="priority" type="number" min="0" max="100" value="${Number(acc.priority || 0)}" /></label>
      <label>Cookie profile <select class="input input-sm" data-edit-field="cookie_profile">${options}</select></label>
    </div>
    <label class="acc-edit-notes">Private note
      <textarea class="input" data-edit-field="notes" rows="2" maxlength="2000" placeholder="Optional note about this creator">${esc(acc.notes || "")}</textarea>
    </label>
    <div class="acc-edit-actions">
      <button class="btn btn-ghost btn-sm" type="button" data-edit-cancel>Cancel</button>
      <button class="btn btn-primary btn-sm" type="button" data-edit-save>Save details</button>
    </div>`;
  row.insertAdjacentElement("afterend", editor);
  const tagInput = editor.querySelector('[data-edit-field="tags"]');
  const priorityInput = editor.querySelector('[data-edit-field="priority"]');
  const cookieSel = editor.querySelector('[data-edit-field="cookie_profile"]');
  const notesInput = editor.querySelector('[data-edit-field="notes"]');
  const saveBtn = editor.querySelector("[data-edit-save]");
  const cancel = () => editor.remove();
  editor.querySelector("[data-edit-cancel]").addEventListener("click", cancel);
  saveBtn.addEventListener("click", async () => {
    if (saveBtn.disabled) return;
    const tags = tagInput.value.split(",").map((t) => t.trim()).filter(Boolean);
    const notes = notesInput.value || "";
    const priority = Math.max(0, Math.min(100, Number(priorityInput.value) || 0));
    const cookie_profile = Number(cookieSel.value) || 0;
    saveBtn.disabled = true;
    saveBtn.textContent = "Saving…";
    try {
      const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}`, {
        method: "PATCH",
        body: JSON.stringify({ tags, notes, priority, cookie_profile }),
      });
      const updated = res?.account || res || {};
      Object.assign(acc, { tags, notes, priority, cookie_profile }, updated.username ? updated : {});
      editor.remove();
      toast("Account details saved", "success");
      renderAccounts();
      renderWatchlist();
    } catch (e) {
      saveBtn.disabled = false;
      saveBtn.textContent = "Save details";
      toast(e.message, "error");
    }
  });
  editor.addEventListener("keydown", (e) => {
    if (e.key === "Escape") { e.stopPropagation(); cancel(); }
    if ((e.ctrlKey || e.metaKey) && e.key === "Enter") { e.preventDefault(); saveBtn.click(); }
  });
  tagInput.focus();
  tagInput.select();
}

function renderAccountsHint() {
  const hint = $("#accountsHint");
  if (!hint) return;
  const anyAuto = state.accounts.some((a) => a.auto_record);
  const master = !!state.settings.auto_record;
  const live = state.accounts.filter((a) => a.live).length;
  const auto = state.accounts.filter((a) => a.auto_record).length;
  if (anyAuto && !master) {
    hint.textContent = "Auto-record is on for some accounts, but the master switch is off in Settings";
    hint.classList.add("warn-text");
  } else {
    hint.textContent = "Choose which accounts should be recorded automatically";
    hint.classList.remove("warn-text");
  }
}

function renderAccounts() {
  pruneAccountSelection();
  const list = $("#accountsList");
  list.innerHTML = "";
  $("#accountsEmpty").classList.toggle("on", !state.accounts.length);
  updateNavBadges();
  renderAccountsHint();
  state.accounts.forEach((acc, idx) => list.appendChild(buildAccountRow(acc, idx)));
  updateAccountsSelectionUI();
}

// Job ticks (elapsed/bytes) tick the accounts payload without changing what a
// row displays (live, viewers, last check, tags, toggle). Only rows whose
// visible content changed are swapped in place — the whole list never
// rebuilds on the ~0.5s broadcast cadence, so the page no longer flashes
// while recording.
function renderAccountsChanged(prev, next) {
  pruneAccountSelection();
  const list = $("#accountsList");
  if (prev.length !== next.length || next.some((a, i) => a.username !== prev[i].username)) {
    renderAccounts();  // reorder/add/remove: in-place updates can no longer hold
    return;
  }
  const anyAutoPrev = prev.some((a) => a.auto_record);
  const anyAutoNext = next.some((a) => a.auto_record);
  const anyAutoChanged = anyAutoPrev !== anyAutoNext;
  if (anyAutoChanged) {
    renderAccounts();  // per-row `warn` classes depend on global anyAuto
    return;
  }
  const rows = new Map();
  for (const r of list.children) rows.set(userKey(r.dataset.username), r);
  next.forEach((acc, idx) => {
    if (accountRowDeltaKey(prev[idx]) === accountRowDeltaKey(acc)) return;
    const row = rows.get(userKey(acc.username));
    if (!row) return;  // partial state after add/remove: next render fixes order
    list.replaceChild(buildAccountRow(acc, idx), row);
  });
  renderAccountsHint();
  updateAccountsSelectionUI();
}

function replaceAccountRow(acc) {
  if (state.page !== "accounts") return;
  const list = $("#accountsList");
  const rows = new Map();
  for (const r of list.children) rows.set(userKey(r.dataset.username), r);
  const row = rows.get(userKey(acc.username));
  if (!row) return;  // a new account's row arrives with the next full render
  const idx = state.accounts.findIndex((a) => userKey(a.username) === userKey(acc.username));
  list.replaceChild(buildAccountRow(acc, idx), row);
  updateAccountsSelectionUI();
}

async function toggleRecord(acc) {
  const status = recStatus(acc);
  if (status === "stopping") {
    toast(`@${acc.username} is already stopping…`);
    return;
  }
  const recording = isRecording(acc);
  // Snapshot before optimistic updates so a rejected request can roll back
  // both start and stop without leaving a stuck button.
  const previous = { recording: acc.recording, job_status: acc.job_status };
  try {
    if (recording) {
      // optimistic: never leave the button saying "Stop" after a stop click
      acc.recording = false;
      acc.job_status = "stopping";
      renderAll();
      const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/stop`, { method: "POST" });
      if (res && res.account) Object.assign(acc, res.account);
      toast(`Stopping @${acc.username}…`);
    } else {
      // optimistic: flip to Stop on the same frame as the click instead of
      // waiting for the round trip and SSE broadcast
      acc.recording = true;
      acc.job_status = "starting";
      renderAll();
      const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/record`, { method: "POST" });
      if (res && res.account) Object.assign(acc, res.account);
      if (res && res.account && res.account.job_status === "converting") {
        toast(`Could not start @${acc.username}. Check Activity`, "warn");
      } else {
        toast(`Recording @${acc.username}`, "success");
      }
    }
  } catch (e) {
    Object.assign(acc, previous);  // the server refused the change
    toast(e.message, "error");
  } finally {
    renderAll();
  }
}

/* ---------------------------------------------------------------- sessions */
function sessionLabel(status) {
  return status === "converting" ? "converting"
    : status === "stopping" ? "stopping"
    : status === "starting" ? "starting" : "recording";
}

function buildSessionRow(acc, job, status) {
  const elapsed = job.elapsed ?? acc.elapsed ?? 0;
  const bytes = job.bytes_written ?? acc.bytes ?? 0;
  const conv = status === "converting" || status === "stopping";
  const el = document.createElement("div");
  el.className = "session";
  el.dataset.username = acc.username;
  el.dataset.skey = status;
  el.innerHTML = `
    <div class="session-top">
      <span class="session-name">@${esc(acc.username)}</span>
      <span class="session-state ${conv ? "conv" : "rec"}">${sessionLabel(status)}</span>
    </div>
    <div class="session-meta"><span>${fmtDur(elapsed)}</span><span>${fmtBytes(bytes)}</span></div>
    <div class="session-bar ${conv ? "" : "rec"}"><i style="${conv ? "width:100%" : ""}"></i></div>
    <div class="session-actions">
      <button class="mini-btn" data-hero>Preview</button>
      <button class="mini-btn danger" data-stop ${isBusy(acc) ? "disabled" : ""}>${status === "converting" ? "Converting" : status === "stopping" ? "Stopping" : "Stop"}</button>
    </div>`;
  el.querySelector("[data-hero]").addEventListener("click", () => {
    go("studio");
    if (acc.live) playHero(acc, 0);
  });
  el.querySelector("[data-stop]").addEventListener("click", () => toggleRecord(acc));
  return el;
}

function renderSessions() {
  const wrap = $("#sessions");
  const active = state.accounts.filter(
    (a) => isRecording(a) || recStatus(a) === "converting" || recStatus(a) === "stopping"
  );
  $("#sessionCount").textContent = `${active.length} active`;
  if (!active.length) {
    wrap.innerHTML = '<div class="empty-mini"><strong>No active recordings</strong><span>Start one from the hero or Accounts.</span></div>';
    return;
  }
  const rows = new Map();
  for (const r of wrap.children) rows.set(userKey(r.dataset.username), r);
  for (const acc of active) {
    const key = userKey(acc.username);
    const row = rows.get(key);
    rows.delete(key);
    const job = state.jobs[acc.username.toLowerCase()] || {};
    const status = recStatus(acc) === "idle" ? "recording" : recStatus(acc);
    if (row) {
      // In-place counter/status refresh: this fires twice a second while
      // recording, so only churning rows/data beats rebuilding the list.
      if (row.dataset.skey !== status) {
        row.dataset.skey = status;
        const conv = status === "converting" || status === "stopping";
        row.querySelector(".session-state").className = `session-state ${conv ? "conv" : "rec"}`;
        // The label text must follow the status too: rows are usually built
        // while the job is still "starting", and without this the row reads
        // STARTING for the whole recording (and through conversion).
        row.querySelector(".session-state").textContent = sessionLabel(status);
        row.querySelector(".session-bar").className = `session-bar ${conv ? "" : "rec"}`;
        const bar = row.querySelector(".session-bar i");
        if (bar) bar.style.width = conv ? "100%" : "";
        row.querySelector("[data-stop]").textContent =
          status === "converting" ? "Converting" : status === "stopping" ? "Stopping" : "Stop";
      }
      const meta = row.querySelector(".session-meta").children;
      meta[0].textContent = fmtDur(job.elapsed ?? acc.elapsed ?? 0);
      meta[1].textContent = fmtBytes(job.bytes_written ?? acc.bytes ?? 0);
      continue;
    }
    wrap.appendChild(buildSessionRow(acc, job, status));
  }
  for (const gone of rows.values()) gone.remove();  // finished or removed sessions
}

/* --------------------------------------------------------------- watchlist */
function renderWatchlist() {
  const wrap = $("#watchList");
  if (!wrap) return;
  const count = $("#watchCount");
  if (count) count.textContent = String(state.accounts.length);
  wrap.innerHTML = "";
  if (!state.accounts.length) {
    wrap.innerHTML = '<div class="empty-mini"><span>No accounts yet.</span></div>';
    return;
  }
  const sorted = state.accounts.slice().sort((a, b) =>
    (Number(b.live) - Number(a.live)) || ((b.priority || 0) - (a.priority || 0))
  );
  sorted.forEach((acc) => {
    const row = document.createElement("button");
    row.type = "button";
    row.className = "watch-row" + (state.hero?.username === acc.username ? " active" : "");
    row.setAttribute("aria-label", `${acc.username}, ${acc.live ? "live, play" : "offline, open Accounts"}`);
    const meta = acc.live
      ? `${fmtNum(acc.viewers)} watching`
      : (acc.last_checked ? fmtLastChecked(acc.last_checked) : "not checked");
    row.innerHTML = `
      <span class="watch-dot ${acc.live ? "live" : ""}" aria-hidden="true"></span>
      <span class="watch-name">@${esc(acc.username)}</span>
      ${acc.auto_record ? '<span class="watch-auto" aria-label="Auto-record on">Auto</span>' : ""}
      <span class="watch-meta">${esc(meta)}</span>`;
    row.addEventListener("click", () => {
      if (acc.live) { go("studio"); playHero(acc, 0); }
      else go("accounts");
    });
    wrap.appendChild(row);
  });
}

/* ---------------------------------------------------------------- cookies */
async function loadCookieProfiles() {
  const token = ++state.cookieToken;
  try {
    const data = await api("/api/cookie-profiles");
    if (token !== state.cookieToken) return;  // a newer navigation superseded this load
    state.cookieProfiles = data.profiles || [];
    renderCookieProfiles(state.cookieProfiles);
    applyCookieWarning();
  } catch (e) { if (token === state.cookieToken) toast(e.message, "error"); }
}

function renderCookieProfiles(profiles) {
  const wrap = $("#cookieList");
  const list = Array.isArray(profiles) ? profiles : [];
  const badge = $("#navCookies");
  if (badge) {
    badge.textContent = list.length ? String(list.length) : "!";
    badge.classList.toggle("is-warn", !list.length);
    badge.title = list.length
      ? `${list.length} cookie profile${list.length === 1 ? "" : "s"}`
      : "No cookie profiles — live detection may fail";
  }
  renderTopbarContext();
  wrap.innerHTML = "";
  if (!list.length) {
    wrap.innerHTML = '<div class="empty-mini">No cookie profiles yet. Add one below to get started.</div>';
    return;
  }
  list.forEach((p) => {
    const row = document.createElement("div");
    row.className = "cookie-row";
    // The public payload carries a key *count*, never cookie names (SEC-1),
    // and older payloads may carry neither — never read .length blindly.
    const keyCount = p.key_count ?? (Array.isArray(p.keys) ? p.keys.length : null);
    const accounts = Array.isArray(p.accounts) ? p.accounts : [];
    row.innerHTML = `
      <div>
        <div class="cookie-name">${esc(p.name)}</div>
        <div class="cookie-meta">${esc(p.source)}</div>
      </div>
      <div class="cookie-meta">${keyCount != null ? `${keyCount} keys · ` : ""}${p.has_session ? `session ${icon("check")}` : '<b class="warn-text">no session</b>'}</div>
      <div class="cookie-meta">${accounts.length ? esc(accounts.join(", ")) : "unassigned"}</div>
      <div class="row gap-8">
        <button class="mini-btn" data-edit>Edit</button>
        <button class="mini-btn danger" data-del>Delete</button>
      </div>`;
    row.querySelector("[data-edit]").addEventListener("click", async () => {
      resetCookieForm();
      // The list endpoint never ships secrets. Ask for them explicitly through
      // the guarded reveal route; a missing endpoint means read-only mode.
      let detail;
      try {
        detail = await api(`/api/cookie-profiles/${p.index}/reveal`, { method: "POST" });
      } catch (e) {
        if (state.remote) {
          $("#cookieName").value = p.name || "";
          $("#cookieFormTitle").textContent = `Edit profile: ${p.name} (leave cookies empty to keep them)`;
          $("#cookieAdd").textContent = "Save profile";
          $("#cookieAdd").disabled = false;
          $("#cookieAdd").dataset.editIndex = String(p.index);
          $("#cookieCancel").hidden = false;
          $("#cookieName").scrollIntoView({ block: "center" });
          return;
        }
        $("#cookieFormTitle").textContent = `${p.name} (values hidden, read-only)`;
        $("#cookieCancel").hidden = false;
        $("#cookieAdd").disabled = true;
        toast(`Cookie values for "${p.name}" are hidden here.`, "warn");
        return;
      }
      // Accept both the flat and profile-wrapped reveal response shapes.
      const revealed = detail?.profile || detail || {};
      const cookies = revealed.cookies;
      if (!cookies || typeof cookies !== "object" || Array.isArray(cookies)) {
        $("#cookieFormTitle").textContent = `${p.name} (values unavailable, read-only)`;
        $("#cookieCancel").hidden = false;
        $("#cookieAdd").disabled = true;
        toast(`Cookie values for "${p.name}" are unavailable here.`, "warn");
        return;
      }
      // Reuse the form below the list instead of a plain prompt full of tokens.
      $("#cookieName").value = p.name || "";
      $("#cookieJson").value = JSON.stringify(cookies, null, 2);
      $("#cookieFormTitle").textContent = `Edit profile: ${p.name}`;
      $("#cookieAdd").textContent = "Save profile";
      $("#cookieAdd").disabled = false;
      $("#cookieAdd").dataset.editIndex = String(p.index);
      $("#cookieCancel").hidden = false;
      $("#cookieJson").focus();
    });
    row.querySelector("[data-del]").addEventListener("click", async () => {
      if (!await askConfirm({
        title: `Delete "${p.name}"?`,
        text: "This removes the saved login from this PC. Accounts using it will switch to profile 0. This cannot be undone.",
        yes: "Delete profile",
      })) return;
      try {
        const res = await api(`/api/cookie-profiles/${p.index}`, { method: "DELETE" });
        state.cookieProfiles = res.profiles || [];
        renderCookieProfiles(state.cookieProfiles);
        applyCookieWarning();
        const accounts = await api("/api/accounts");
        state.accounts = accounts.accounts || [];
        renderAccounts();
        toast("Profile deleted", "success");
      } catch (e) { toast(e.message, "error"); }
    });
    wrap.appendChild(row);
  });
}

/* -------------------------------------------------------------- recordings */
let recSelectAnchorPath = "";
let pendingRecordingDeletePaths = [];
let pendingRecordingAction = null;

function recordingIsOpen(rec) {
  const path = typeof rec === "string" ? rec : rec?.path;
  if (!path) return false;
  if (state.playerRec?.path === path && $("#playerModal")?.classList.contains("open")) return true;
  if (state.editRec?.path === path && $("#editorModal")?.classList.contains("open")) return true;
  return false;
}

function openRecordingsDeleteModal(paths, opener = null) {
  if (state.recordingsBulkBusy) return;
  const recs = paths.map((path) => state.recordings.find((r) => r.path === path))
    .filter((r) => r && !r.recording);
  if (!recs.length) return;
  const modal = $("#recordingsDeleteModal");
  if (!modal) return;
  pendingRecordingDeletePaths = recs.map((r) => r.path);
  const count = recs.length;
  const open = recs.filter(recordingIsOpen);
  const openPaths = new Set(open.map((r) => r.path));
  $("#recDeleteTitle").textContent = count === 1 ? `Delete ${recs[0].name}?` : `Delete ${count} recordings?`;
  $("#recDeleteDesc").innerHTML = count === 1
    ? "This recording will be permanently removed from disk."
    : `These <b>${count} recordings</b> will be permanently removed from disk.`;
  const warning = $("#recDeleteWarning");
  if (warning) {
    warning.hidden = open.length === 0;
    if (open.length) {
      const names = open.map((r) => r.name);
      const shown = names.slice(0, 3);
      const more = open.length - shown.length;
      const who = shown.join(", ") + (more > 0 ? ` and ${more} more` : "");
      $("#recDeleteWarningText").textContent = open.length === 1
        ? `${who} is open in the player or editor and will be closed before deleting.`
        : `${who} are open in the player or editor and will be closed before deleting.`;
    }
  }
  const list = $("#recDeleteList");
  if (list) {
    list.innerHTML = recs.map((r) => {
      const isOpen = openPaths.has(r.path);
      return `<span role="listitem"${isOpen ? ' class="is-open"' : ""}>${esc(r.name)}${isOpen ? '<em class="file-flag">OPEN</em>' : ""}</span>`;
    }).join("");
    list.scrollTop = 0;
  }
  const confirmBtn = $("#recDeleteConfirm");
  if (confirmBtn) {
    confirmBtn.disabled = false;
    confirmBtn.textContent = count === 1 ? "Delete recording" : `Delete ${count} recordings`;
  }
  state.modalReturnFocus = opener?.isConnected ? opener : document.activeElement;
  document.querySelector(".app")?.setAttribute("inert", "");
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  $("#recDeleteCancel")?.focus();
}

function closeRecordingsDeleteModal(restoreFocus = true) {
  const modal = $("#recordingsDeleteModal");
  if (!modal) return;
  pendingRecordingDeletePaths = [];
  modal.classList.remove("open");
  document.querySelector(".app")?.removeAttribute("inert");
  const target = state.modalReturnFocus;
  state.modalReturnFocus = null;
  if (restoreFocus && target?.isConnected) target.focus();
  else if (modal.contains(document.activeElement)) document.activeElement.blur();
  modal.setAttribute("aria-hidden", "true");
}

function focusAfterRecordingDeletion() {
  const first = document.querySelector("#recTable .rec-row [data-select]");
  if (first && first.getClientRects().length) { first.focus(); return; }
  const emptyStudio = $("#recEmptyStudio");
  if (emptyStudio && emptyStudio.getClientRects().length) { emptyStudio.focus(); return; }
  $("#recSearch")?.focus();
}

async function deleteRecordings(paths, opener = null) {
  if (state.recordingsBulkBusy || !paths.length) return;
  const total = paths.length;
  state.recordingsBulkBusy = { total, done: 0 };
  const status = $("#recBulkStatus");
  if (status) status.textContent = `Deleting ${total} recording${total === 1 ? "" : "s"}…`;
  updateRecordingBulkActions();
  // Release in-flight media first: thumbnail loads (and any open
  // player/editor showing a selected file) hold files open on the server,
  // which blocks unlink() on Windows.
  const hadMedia = paths.map((path) => releaseRecordingMedia(path)).some(Boolean);
  if (hadMedia) await new Promise((r) => setTimeout(r, 250));
  let failed = 0;
  let pending = 0;
  let lastError = "";
  for (const path of paths) {
    try {
      const data = await api("/api/recordings/delete", { method: "POST", body: JSON.stringify({ path }) });
      if (data?.pending) pending++;  // held by another program; server finishes it
      state.selectedRecordings.delete(path);
      state.thumbnailCache.delete(path);
      const rec = state.recordings.find((r) => r.path === path);
      if (rec) state.filmstripCache.delete(filmstripKey(rec));
    } catch (e) {
      failed++;  // keep failures selected for a retry
      lastError = e?.message || "";
    }
    state.recordingsBulkBusy.done += 1;
    updateRecordingBulkActions();
  }
  state.recordingsBulkBusy = null;
  if (status) status.textContent = "";
  updateRecordingBulkActions();
  if (failed) {
    if (total === 1) {
      toast(`Could not delete recording${lastError ? `: ${lastError}` : ""}. Try again`, "error");
    } else {
      toast(`Could not delete ${failed} of ${total} recordings. They are still selected, so try again`, "error");
    }
  } else if (pending) {
    toast(total === 1
      ? "Deleted. The file was in use, so removal will finish automatically"
      : `Deleted ${total} selected recordings. ${pending} file${pending === 1 ? "" : "s"} in use elsewhere will finish removing automatically`,
      "info");
  } else if (total === 1) {
    toast("Deleted", "success");
  } else {
    toast(`Deleted ${total} selected recordings`, "success");
  }
  await loadRecordings();
  if (failed && opener?.isConnected && opener.getClientRects().length) opener.focus();
  else focusAfterRecordingDeletion();
}

function confirmRecordingsDelete() {
  if (state.recordingsBulkBusy) return;
  const modal = $("#recordingsDeleteModal");
  if (!modal?.classList.contains("open")) return;
  const paths = pendingRecordingDeletePaths.slice();
  const opener = state.modalReturnFocus;
  closeRecordingsDeleteModal(false);
  const existing = paths.filter((path) => state.recordings.some((r) => r.path === path));
  if (existing.length) deleteRecordings(existing, opener);
  else { loadRecordings(); focusAfterRecordingDeletion(); }
}

function openRecordingActionModal(rec, kind, opener = null) {
  if (state.recordingsBulkBusy || !rec || rec.recording) return;
  const modal = $("#recordingActionModal");
  if (!modal) return;
  pendingRecordingAction = { rec, kind };
  const repair = kind === "repair";
  $("#recActionTitle").textContent = repair ? "Repair recording?" : "Optimize for seeking?";
  $("#recActionDesc").innerHTML = repair
    ? `<b>${esc(rec.name)}</b> will be re-encoded to remove long frozen frames. This can take a few minutes.`
    : `<b>${esc(rec.name)}</b> will be remuxed so seeking works immediately. The video is not re-encoded.`;
  $("#recActionConfirm").textContent = repair ? "Repair recording" : "Optimize recording";
  state.modalReturnFocus = opener?.isConnected ? opener : document.activeElement;
  document.querySelector(".app")?.setAttribute("inert", "");
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  $("#recActionCancel")?.focus();
}

function closeRecordingActionModal(restoreFocus = true) {
  const modal = $("#recordingActionModal");
  if (!modal) return;
  pendingRecordingAction = null;
  modal.classList.remove("open");
  document.querySelector(".app")?.removeAttribute("inert");
  const target = state.modalReturnFocus;
  state.modalReturnFocus = null;
  if (restoreFocus && target?.isConnected) target.focus();
  else if (modal.contains(document.activeElement)) document.activeElement.blur();
  modal.setAttribute("aria-hidden", "true");
}

async function confirmRecordingAction() {
  if (state.recordingsBulkBusy) return;
  const modal = $("#recordingActionModal");
  if (!modal?.classList.contains("open") || !pendingRecordingAction) return;
  const action = pendingRecordingAction;
  const opener = state.modalReturnFocus;
  closeRecordingActionModal(false);
  if (opener?.isConnected && opener.getClientRects().length) opener.focus();
  const { rec, kind } = action;
  try {
    if (kind === "repair") {
      await api("/api/recordings/repair", { method: "POST", body: JSON.stringify({ path: rec.path }) });
      toast("Repair started. Check Activity for progress", "info");
      setTimeout(loadRecordings, 4000);
    } else {
      const res = await api("/api/recordings/optimize", { method: "POST", body: JSON.stringify({ path: rec.path }) });
      toast("Optimize started. Check Activity for progress", "info");
      const token = res?.job || res?.token;
      if (token) await pollOptimizeJob(token);
      toast("Optimized. Seeking should work now", "success");
      loadRecordings();
    }
  } catch (e) {
    toast(e.message, "error");
  }
}

async function loadRecordings() {
  // Overlapping refreshes (navigation, SSE, repair/optimize callbacks) must not
  // apply an older response after a newer one has already landed.
  const token = ++state.recordingsToken;
  try {
    const data = await api("/api/recordings");
    if (token !== state.recordingsToken) return;
    state.recordings = data.recordings || [];
    // Keep the Stats storage total live: it is only seeded at bootstrap, so
    // without this adds/deletes would not show until the next relaunch.
    state.storageBytes = state.recordings.reduce((s, r) => s + (Number(r.size) || 0), 0);
    // Drop selections for files that disappeared or started recording since
    // the last load.
    const selectable = new Set(state.recordings.filter((r) => !r.recording).map((r) => r.path));
    [...state.selectedRecordings].forEach((path) => {
      if (!selectable.has(path)) state.selectedRecordings.delete(path);
    });
    renderRecordings();
    updateNavBadges();
  } catch (e) {
    if (token === state.recordingsToken) toast(e.message, "error");
  }
}

function renderRecordings() {
  const q = ($("#recSearch").value || "").toLowerCase();
  const list = state.recordings
    .filter((r) => {
      if (!q) return true;
      const m = r.metadata || {};
      return [r.name, m.nickname, m.title].filter(Boolean).join(" ").toLowerCase().includes(q);
    })
    .sort((a, b) => {
      const sort = $("#recSort").value;
      if (sort === "oldest") return (a.mtime || 0) - (b.mtime || 0);
      if (sort === "largest") return (b.size || 0) - (a.size || 0);
      if (sort === "smallest") return (a.size || 0) - (b.size || 0);
      return (b.mtime || 0) - (a.mtime || 0);
    });
  const total = list.reduce((s, r) => s + (r.size || 0), 0);
  // The top bar already counts everything; only a filtered list needs its own.
  $("#recMeta").textContent = list.length === state.recordings.length ? ""
    : `${list.length} file${list.length === 1 ? "" : "s"} · ${fmtBytes(total)}`;
  // Bulk actions must never touch a recording hidden by the search filter or
  // one that is still being recorded.
  const selectable = new Set(list.filter((r) => !r.recording).map((r) => r.path));
  [...state.selectedRecordings].forEach((path) => {
    if (!selectable.has(path)) state.selectedRecordings.delete(path);
  });
  const table = $("#recTable");
  table.innerHTML = "";
  if (!list.length) {
    if (q) {
      table.innerHTML = `<div class="state-block is-compact">
        <div class="state-icon" aria-hidden="true">${icon("search")}</div>
        <strong>No recordings match “${esc($("#recSearch").value)}”</strong>
        <span>Search by filename, creator, or title.</span>
        <div class="state-actions"><button class="btn btn-ghost btn-sm" id="recClearSearch">Clear search</button></div>
      </div>`;
      $("#recClearSearch")?.addEventListener("click", () => {
        $("#recSearch").value = "";
        renderRecordings();
      });
    } else {
      table.innerHTML = `<div class="state-block">
        <div class="state-icon" aria-hidden="true">${icon("film")}</div>
        <strong>No recordings yet</strong>
        <span>Finished MP4s appear here. Start a recording in Studio.</span>
        <div class="state-actions">
          <button class="btn btn-primary btn-sm" id="recEmptyStudio">Go to Studio</button>
          <button class="btn btn-ghost btn-sm" id="recEmptyFolder">Open folder</button>
        </div>
      </div>`;
      $("#recEmptyStudio")?.addEventListener("click", () => go("studio"));
      $("#recEmptyFolder")?.addEventListener("click", async () => {
        try { await api("/api/open-folder", { method: "POST" }); }
        catch (e) { toast(e.message, "error"); }
      });
    }
    updateRecordingBulkActions();
    return;
  }
  list.forEach((rec) => {
    const locked = rec.recording === true;
    const row = document.createElement("div");
    const selected = !locked && state.selectedRecordings.has(rec.path);
    row.className = `rec-row${selected ? " is-selected" : ""}${locked ? " is-recording" : ""}`;
    row.dataset.path = rec.path;  // lets a finished thumbnail update only this row
    const when = new Date((rec.mtime || 0) * 1000).toLocaleString();
    // Server-side thumbnails (ffmpeg) are reliable and cached; fall back to the
    // on-demand thumb route when the list arrived before the sidecar finished.
    const thumbnail = rec.thumbnail
      || state.thumbnailCache.get(rec.path)
      || `/api/recordings/thumb?path=${encodeURIComponent(rec.path)}`;
    const thumbInner = thumbnail
      ? `<img src="${esc(thumbnail)}" alt="" width="80" height="46" loading="lazy" />`
      : icon("play");
    const meta = rec.metadata || {};
    const metaLine = [meta.nickname ? `@${meta.nickname}` : "", meta.title || ""]
      .filter(Boolean)
      .join(" · ");
    const folder = rec.path.split("\\").slice(-2, -1)[0] || "";
    const subParts = [when, metaLine, userKey(folder) === userKey(meta.nickname) ? "" : folder].filter(Boolean);
    const subLine = subParts.join(" · ");
    const seekable = rec.faststart !== false;
    if (locked) {
      row.innerHTML = `
      <label class="rec-check"><input type="checkbox" disabled aria-label="${esc(rec.name)} is recording"/></label>
      <div class="rec-thumb" aria-hidden="true">${thumbInner}</div>
      <div class="rec-id">
        <span class="rec-name" title="${esc(rec.path)}">${esc(rec.name)}</span>
        <div class="rec-sub" title="${esc(subLine)}">${esc(subLine)}</div>
      </div>
      <div class="rec-status"><span class="status-chip live"><span class="sdot"></span>Recording</span></div>
      <div class="num rec-size">${fmtBytes(rec.size)}</div>
      <div class="rec-actions" aria-hidden="true"></div>`;
    } else {
      row.innerHTML = `
      <label class="rec-check"><input type="checkbox" data-select ${selected ? "checked" : ""} ${state.recordingsBulkBusy ? "disabled" : ""} aria-label="Select ${esc(rec.name)}"/></label>
      <button class="rec-thumb" type="button" data-thumb title="Open player" aria-label="Open ${esc(rec.name)} in player">
        ${thumbInner}
      </button>
      <div class="rec-id">
        <button class="rec-name" type="button" data-open-title title="${esc(rec.path)}">${esc(rec.name)}</button>
        <div class="rec-sub" title="${esc(subLine)}">${esc(subLine)}</div>
      </div>
      <div class="rec-status">${seekable ? "" : `
        <span class="status-chip warn"><span class="sdot"></span>Not seekable</span>
        <button class="text-btn status-action" type="button" data-optimize title="Move the MP4 index to the front so seeking works">Optimize</button>`}
      </div>
      <div class="num rec-size">${fmtBytes(rec.size)}</div>
      <div class="rec-actions">
        <button class="icon-btn rec-open" type="button" data-play title="Open player" aria-label="Open ${esc(rec.name)} in player">
          ${icon("play")}
        </button>
        <button class="mini-btn rec-trim" type="button" data-edit title="Trim and save a new clip">Trim</button>
        <div class="menu-wrap">
          <button class="icon-btn menu-trigger" type="button" data-menu="recording" aria-haspopup="menu" aria-expanded="false" title="More actions" aria-label="More actions for ${esc(rec.name)}">${icon("more")}</button>
          <div class="menu" role="menu" hidden>
            <button class="menu-item" type="button" data-repair role="menuitem">${icon("wrench")}Repair<small>Re-encode frozen frames</small></button>
            ${rec.faststart === false ? `<button class="menu-item" type="button" data-optimize-menu role="menuitem">${icon("bolt")}Optimize for seeking</button>` : ""}
            <a class="menu-item phone-only" role="menuitem" href="/api/recordings/file?path=${encodeURIComponent(rec.path)}" download="${esc(rec.name)}">${icon("download")}Download to phone</a>
            <button class="menu-item" type="button" data-reveal role="menuitem">${icon("folder")}Reveal in folder</button>
            ${rec.has_chat ? `<button class="menu-item" type="button" data-export-chat role="menuitem">${icon("chat")}Export chat<small>CSV spreadsheet</small></button>` : ""}
            <div class="menu-sep" role="separator"></div>
            <button class="menu-item danger" type="button" data-del role="menuitem">${icon("trash")}Delete</button>
          </div>
        </div>
      </div>`;
      row.querySelector("[data-select]").addEventListener("click", (e) => {
        if (state.recordingsBulkBusy) {
          updateRecordingBulkActions();
          return;
        }
        const box = e.currentTarget;
        const on = box.checked;
        const anchor = recSelectAnchorPath;
        if (e.shiftKey && anchor && anchor !== rec.path) {
          const paths = [...table.querySelectorAll(".rec-row:not(.is-recording)")].map((r) => r.dataset.path);
          const from = paths.indexOf(anchor);
          const to = paths.indexOf(rec.path);
          if (from >= 0 && to >= 0) {
            const lo = Math.min(from, to), hi = Math.max(from, to);
            for (let i = lo; i <= hi; i++) {
              if (on) state.selectedRecordings.add(paths[i]);
              else state.selectedRecordings.delete(paths[i]);
            }
          } else if (on) state.selectedRecordings.add(rec.path);
          else state.selectedRecordings.delete(rec.path);
        } else if (on) state.selectedRecordings.add(rec.path);
        else state.selectedRecordings.delete(rec.path);
        recSelectAnchorPath = rec.path;
        updateRecordingBulkActions();
      });
      row.querySelector("[data-repair]").addEventListener("click", () => {
        openRecordingActionModal(rec, "repair", row.querySelector(".menu-trigger"));
      });
      const optimize = row.querySelector("[data-optimize]");
      if (optimize) optimize.addEventListener("click", () => openRecordingActionModal(rec, "optimize", optimize));
      row.querySelector("[data-optimize-menu]")?.addEventListener("click", () =>
        openRecordingActionModal(rec, "optimize", row.querySelector(".menu-trigger"))
      );
      row.querySelector("[data-edit]").addEventListener("click", () =>
        openRecordingEditor(rec)
      );
      row.querySelector("[data-play]").addEventListener("click", () =>
        openRecordingPlayer(rec)
      );
      row.querySelector("[data-thumb]").addEventListener("click", () => openRecordingPlayer(rec));
      row.querySelector("[data-open-title]").addEventListener("click", () => openRecordingPlayer(rec));
      row.querySelector("[data-reveal]").addEventListener("click", async () => {
        try {
          await api("/api/recordings/reveal", { method: "POST", body: JSON.stringify({ path: rec.path }) });
        } catch (e) { toast(e.message, "error"); }
      });
      row.querySelector("[data-export-chat]")?.addEventListener("click", () => {
        closeRowMenus();
        // A download link, so a failed export cannot navigate the app away.
        const link = document.createElement("a");
        link.href = `/api/recordings/chat?format=csv&path=${encodeURIComponent(rec.path)}`;
        link.download = "";
        link.click();
      });
      row.querySelector("[data-del]").addEventListener("click", () => {
        closeRowMenus();
        openRecordingsDeleteModal([rec.path], row.querySelector(".menu-trigger"));
      });
      const menuTrigger = row.querySelector(".menu-trigger");
      const menu = row.querySelector(".menu");
      if (menuTrigger && menu) {
        menuTrigger.addEventListener("click", (e) => {
          e.stopPropagation();
          const open = menu.hidden;
          closeRowMenus();
          if (open) {
            menu.hidden = false;
            menuTrigger.setAttribute("aria-expanded", "true");
          }
        });
      }
      row.querySelectorAll(".menu-item").forEach((item) => item.addEventListener("click", () => closeRowMenus()));
    }
    table.appendChild(row);
    // If the server-side (ffmpeg) thumbnail fails to load, fall back to the
    // in-browser generator so a preview still appears.
    const thumbImg = row.querySelector(".rec-thumb img");
    if (thumbImg) {
      thumbImg.addEventListener("error", () => {
        if (state.thumbnailPending.has(rec.path)) return;
        state.thumbnailPending.add(rec.path);
        createRecordingThumbnail(rec);
      }, { once: true });
    }
  });
  updateRecordingBulkActions();
}

function recordingUrl(rec) {
  return `/api/recordings/file?path=${encodeURIComponent(rec.path)}`;
}

function createRecordingThumbnail(rec) {
  const video = document.createElement("video");
  video.preload = "metadata";
  video.muted = true;
  video.src = recordingUrl(rec);
  state.thumbnailVideos.set(rec.path, video);
  let done = false;
  let stallTimer = 0;
  const cleanup = () => {
    if (done) return;
    done = true;
    clearTimeout(stallTimer);
    if (state.thumbnailVideos.get(rec.path) === video) state.thumbnailVideos.delete(rec.path);
    state.thumbnailPending.delete(rec.path);
    try { video.pause(); } catch (_) {}
    try { video.removeAttribute("src"); video.load(); } catch (_) {}
    try { video.remove(); } catch (_) {}
  };
  // A stalled load (slow seek, missing moov atom) must not hold its range
  // stream — and with it the file, against deletion — forever.
  stallTimer = setTimeout(cleanup, 15000);
  video.addEventListener("loadeddata", () => {
    try { video.currentTime = Math.min(1, Math.max(0, (video.duration || 2) / 10)); }
    catch (_) { cleanup(); }
  }, { once: true });
  video.addEventListener("seeked", () => {
    try {
      if (!(video.videoWidth > 0) || !(video.videoHeight > 0)) return;
      const canvas = document.createElement("canvas");
      canvas.width = 160;
      canvas.height = 90;
      const context = canvas.getContext("2d");
      if (!context) return;
      const scale = Math.min(canvas.width / video.videoWidth, canvas.height / video.videoHeight);
      const width = video.videoWidth * scale;
      const height = video.videoHeight * scale;
      if (!(width > 0) || !(height > 0) || !Number.isFinite(width) || !Number.isFinite(height)) return;
      context.fillStyle = "#08090a";
      context.fillRect(0, 0, canvas.width, canvas.height);
      context.drawImage(
        video,
        (canvas.width - width) / 2,
        (canvas.height - height) / 2,
        width,
        height
      );
      const dataUrl = canvas.toDataURL("image/jpeg", 0.72);
      state.thumbnailCache.set(rec.path, dataUrl);
      // Rebuilding the whole table for every generated thumbnail is O(n²).
      // Update just this row's cell; absent if page/filter changed.
      const cell = $(`.rec-row[data-path="${CSS.escape(rec.path)}"] .rec-thumb`);
      if (cell) cell.innerHTML = `<img src="${esc(dataUrl)}" alt="" />`;
    } catch (_) {
      state.thumbnailCache.delete(rec.path);
    } finally {
      cleanup();
    }
  }, { once: true });
  video.addEventListener("error", cleanup, { once: true });
  try { video.load(); } catch (_) { cleanup(); }
}

// Abort a recording's in-flight thumbnail load, closing its range stream
// so the server releases the file handle and the delete can proceed.
function abortRecordingThumbnail(path) {
  const video = state.thumbnailVideos.get(path);
  state.thumbnailVideos.delete(path);
  state.thumbnailPending.delete(path);
  if (!video) return;
  try { video.pause(); } catch (_) {}
  try { video.removeAttribute("src"); video.load(); } catch (_) {}
  try { video.remove(); } catch (_) {}
}

// Release every media element this UI holds against a recording before
// deleting it: thumbnail loaders, and — when the deleted recording is the
// one in an open player/editor (possible from a second window) — those
// modals too.  The server also force-releases its own streams on delete,
// so this is belt and braces that lets the unlink land immediately.
// Returns true when a modal had to be closed.
function releaseRecordingMedia(path) {
  abortRecordingThumbnail(path);
  let released = false;
  if (state.playerRec?.path === path && $("#playerModal")?.classList.contains("open")) {
    closeRecordingPlayer();
    released = true;
  }
  if (state.editRec?.path === path && $("#editorModal")?.classList.contains("open")) {
    closeRecordingEditor();
    released = true;
  }
  return released;
}

function updateRecordingBulkActions() {
  const busy = state.recordingsBulkBusy;
  const rows = [...document.querySelectorAll("#recTable .rec-row")];
  const selectableRows = rows.filter((r) => !r.classList.contains("is-recording"));
  const visible = new Set(selectableRows.map((r) => r.dataset.path));
  for (const path of [...state.selectedRecordings]) {
    if (!visible.has(path)) state.selectedRecordings.delete(path);
  }
  const selected = state.recordings.filter((r) => !r.recording && state.selectedRecordings.has(r.path) && visible.has(r.path));
  const count = selected.length;
  const selectedBytes = selected.reduce((sum, r) => sum + (Number(r.size) || 0), 0);
  rows.forEach((row) => {
    const locked = row.classList.contains("is-recording");
    const on = !locked && state.selectedRecordings.has(row.dataset.path);
    row.classList.toggle("is-selected", on);
    const cb = row.querySelector("[data-select]");
    if (cb) {
      cb.checked = on;
      cb.disabled = !!busy || locked;
    }
  });
  const all = $("#recSelectAll");
  if (all) {
    const total = selectableRows.length;
    all.disabled = total === 0 || !!busy;
    all.checked = total > 0 && count === total;
    all.indeterminate = count > 0 && count < total;
  }
  const toolbar = $("#recToolbar");
  if (toolbar) toolbar.classList.toggle("has-selection", count > 0 || !!busy);
  const meta = $("#recMeta");
  if (meta) meta.hidden = count > 0 || !!busy;
  const summary = $("#recSelection");
  if (summary) {
    summary.hidden = count === 0 && !busy;
    summary.textContent = busy
      ? `Deleting ${Math.min(busy.done + 1, busy.total)}/${busy.total}…`
      : (count ? `${count} selected` : "");
  }
  const detail = $("#recSelectionDetail");
  if (detail) {
    detail.hidden = count === 0 || !!busy;
    if (!busy && count) {
      const openCount = selected.filter(recordingIsOpen).length;
      detail.textContent = [fmtBytes(selectedBytes), openCount ? `${openCount} open` : ""].filter(Boolean).join(" · ");
      detail.classList.toggle("is-warn", openCount > 0);
    } else {
      detail.textContent = "";
      detail.classList.remove("is-warn");
    }
  }
  ["recClearSelection", "recBulkReveal", "recBulkDelete"].forEach((id) => {
    const el = document.getElementById(id);
    if (el) el.hidden = count === 0;
  });
  const clear = $("#recClearSelection");
  if (clear) clear.disabled = !!busy || count === 0;
  const reveal = $("#recBulkReveal");
  if (reveal) {
    reveal.textContent = `Reveal (${count})`;
    reveal.disabled = !!busy || count === 0;
  }
  const del = $("#recBulkDelete");
  if (del) del.disabled = !!busy || count === 0;
  const delLabel = $("#recBulkDeleteLabel");
  if (delLabel) delLabel.textContent = busy ? "Deleting…" : `Delete (${count})`;
}

function fmtClock(sec, precise = false) {
  sec = Math.max(0, Number(sec) || 0);
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  const pad = (x) => String(x).padStart(2, "0");
  const base = h ? `${h}:${pad(m)}:${pad(Math.floor(s))}` : `${pad(m)}:${pad(Math.floor(s))}`;
  return precise
    ? `${base}.${String(Math.floor((s % 1) * 1000)).padStart(3, "0")}`
    : base;
}

function playerDuration() {
  const v = $("#recordingPlayer");
  return Number.isFinite(v.duration) && v.duration > 0
    ? v.duration
    : (state.playerMeta?.duration || 0);
}

/* ---------------------------------------------------- frame presentation */
// One-shot callbacks waiting for the next presented frame of each element.
const PRESENTED_WAITERS = { main: [], proxy: [] };

function trackPresentedFrames(video, key) {
  if (!video || typeof video.requestVideoFrameCallback !== "function") return;
  const onFrame = (now, meta) => {
    state.presented[key] = meta.mediaTime;
    state.presentedSeq[key]++;
    const waiters = PRESENTED_WAITERS[key].splice(0);
    for (const fn of waiters) {
      try { fn(meta.mediaTime); } catch (_) {}
    }
    video.requestVideoFrameCallback(onFrame);
    // While paused the rAF scrub loop is parked, so refresh the badge from the
    // frame that was just presented (the picture and counter must agree).
    if (key === "main" && video.paused && $("#playerModal").classList.contains("open")) {
      updateScrubber();
    }
  };
  video.requestVideoFrameCallback(onFrame);
}

function waitForPresentedFrame(key, sinceSeq, timeoutMs, fn) {
  const video = key === "main" ? $("#recordingPlayer") : $("#scrubPreview");
  if (!video || typeof video.requestVideoFrameCallback !== "function"
      || state.presentedSeq[key] > sinceSeq) {
    fn(state.presented[key]);
    return;
  }
  let done = false;
  const finish = (pts) => {
    if (done) return;
    done = true;
    clearTimeout(timer);
    fn(pts);
  };
  const timer = setTimeout(() => finish(state.presented[key]), timeoutMs);
  PRESENTED_WAITERS[key].push(finish);
}

// Presentation time of the frame the visible element is showing, or null when
// the browser has not reported one yet.
function shownFrameTime() {
  const stage = $("#playerStage");
  const proxyShown = stage && stage.classList.contains("scrub-preview");
  const pts = proxyShown ? state.presented.proxy : state.presented.main;
  return Number.isFinite(pts) ? pts : null;
}

/* ---------------------------------------------------- frame-by-frame proxy */
function scrubProxyUrl(rec) {
  return `/api/recordings/scrub-proxy?path=${encodeURIComponent(rec.path)}`;
}

function resetScrubProxy() {
  const proxy = state.proxy;
  proxy.generation++;
  proxy.key = "";
  proxy.ready = false;
  proxy.pending = null;
  proxy.seeking = false;
  proxy.seekSeq = 0;
  proxy.settling = false;
  proxy.time = null;
  clearTimeout(proxy.prepareTimer);
  clearTimeout(proxy.pollTimer);
  clearTimeout(proxy.seekTimer);
  clearTimeout(proxy.settleTimer);
  proxy.prepareTimer = 0;
  proxy.pollTimer = 0;
  proxy.seekTimer = 0;
  proxy.settleTimer = 0;
  state.scrubPreviewMode = false;
  state.stepGoal = null;
  state.presented.main = null;
  state.presented.proxy = null;
  hideScrubPreview();
  const video = $("#scrubPreview");
  if (video) {
    try {
      video.pause();
      video.removeAttribute("src");
      video.load();
    } catch (_) {}
  }
}

function prepareScrubProxy(rec, token, delayMs = 700) {
  clearTimeout(state.proxy.prepareTimer);
  const generation = state.proxy.generation;
  state.proxy.prepareTimer = setTimeout(async () => {
    state.proxy.prepareTimer = 0;
    if (token !== state.scrubToken || generation !== state.proxy.generation) return;
    try {
      const data = await api("/api/recordings/scrub-proxy", {
        method: "POST",
        body: JSON.stringify({ path: rec.path }),
      });
      if (token !== state.scrubToken || generation !== state.proxy.generation) return;
      if (data.ready) activateScrubProxy(rec, token, generation);
      else if (data.job) pollScrubProxy(data.job, rec, token, generation);
    } catch (_) {
      // No proxy is only a missed optimisation; direct exact seeks still work.
    }
  }, delayMs);
}

function activateScrubProxy(rec, token, generation) {
  if (token !== state.scrubToken || generation !== state.proxy.generation) return;
  if (!state.playerRec || state.playerRec.path !== rec.path) return;
  const video = $("#scrubPreview");
  if (!video) return;
  clearTimeout(state.proxy.pollTimer);
  state.proxy.pollTimer = 0;
  const key = filmstripKey(rec);
  if (state.proxy.key === key && video.getAttribute("src")) return;
  state.proxy.key = key;
  video.addEventListener("loadedmetadata", () => {
    if (token === state.scrubToken && generation === state.proxy.generation) {
      state.proxy.ready = true;
    }
  }, { once: true });
  video.addEventListener("error", () => {
    if (generation === state.proxy.generation) {
      state.proxy.ready = false;
      hideScrubPreview();
    }
  }, { once: true });
  video.preload = "auto";
  video.src = scrubProxyUrl(rec);
  video.load();
}

function pollScrubProxy(jobToken, rec, token, generation) {
  const tick = async () => {
    if (token !== state.scrubToken || generation !== state.proxy.generation) return;
    try {
      const data = await api(`/api/heavy-job?id=${encodeURIComponent(jobToken)}`);
      if (token !== state.scrubToken || generation !== state.proxy.generation) return;
      const status = data?.job?.status;
      if (status === "done") {
        // A done job can still mean ffmpeg failed; the video error handler
        // then falls back to exact main-video seeks.
        activateScrubProxy(rec, token, generation);
        return;
      }
      if (status === "error") return;
    } catch (_) {
      // Transient poll failure: keep trying until the player closes.
    }
    if (token !== state.scrubToken || generation !== state.proxy.generation) return;
    state.proxy.pollTimer = setTimeout(tick, 1500);
  };
  state.proxy.pollTimer = setTimeout(tick, 500);
}

function showScrubPreview() {
  if (!state.proxy.ready) return false;
  $("#playerStage").classList.add("scrub-preview");
  applyZoom();
  return true;
}

function hideScrubPreview() {
  const stage = $("#playerStage");
  if (stage) stage.classList.remove("scrub-preview");
}

function revealScrubPreview() {
  if (!showScrubPreview()) return;
  updateScrubber();
}

function finishProxySeek(alreadyPresented = false) {
  clearTimeout(state.proxy.seekTimer);
  state.proxy.seekTimer = 0;
  state.proxy.seeking = false;
  if (state.proxy.pending != null) {
    pumpProxySeek();
    return;
  }
  if (state.proxy.time == null) return;
  const seq = state.proxy.seekSeq;
  const afterFrame = () => {
    if (state.proxy.time == null || state.proxy.seekSeq !== seq) return;
    if (state.proxy.seeking || state.proxy.pending != null) return;
    if (state.stepGoal) resolveStepGoal();
    else if (!state.proxy.settling) revealScrubPreview();
  };
  // Reveal the proxy only once it is actually showing the target frame; before
  // that it still paints the previous position and would flash a stale frame.
  if (alreadyPresented || state.presentedSeq.proxy > seq) afterFrame();
  else waitForPresentedFrame("proxy", seq, 120, afterFrame);
}

function pumpProxySeek() {
  const v = $("#scrubPreview");
  if (!v || state.proxy.seeking || state.proxy.pending == null) return;
  const target = state.proxy.pending;
  state.proxy.pending = null;
  state.proxy.seeking = true;
  if (Math.abs((v.currentTime || 0) - target) < 1e-6) {
    finishProxySeek(true);
    return;
  }
  state.proxy.seekSeq = state.presentedSeq.proxy;
  try {
    // Exact assignment: the proxy has frequent keyframes, so any frame is quick to reach.
    v.currentTime = target;
  } catch (_) {
    finishProxySeek();
    return;
  }
  clearTimeout(state.proxy.seekTimer);
  state.proxy.seekTimer = setTimeout(() => finishProxySeek(), 1000);
}

function seekProxyTo(t) {
  const target = Math.max(0, Math.min(playerDuration(), Number(t) || 0));
  if (!state.proxy.ready) {
    state.proxy.time = null;
    state.stepGoal = null;
    hideScrubPreview();
    return false;
  }
  // Do not reveal the proxy yet: it is still showing its previous frame until
  // the seek lands (finishProxySeek reveals it once the target frame is up).
  // Otherwise the first step after opening/jumping/playing flashes a stale frame.
  state.proxy.time = target;
  state.proxy.settling = false;
  state.proxy.pending = target;
  clearTimeout(state.proxy.settleTimer);
  state.proxy.settleTimer = 0;
  updateScrubber();
  ensureScrubLoop();
  pumpProxySeek();
  return true;
}

function scheduleProxySettle(delayMs = 300) {
  if (state.proxy.time == null) return;
  clearTimeout(state.proxy.settleTimer);
  state.proxy.settleTimer = setTimeout(settleProxyPreview, delayMs);
}

function settleProxyPreview() {
  state.proxy.settleTimer = 0;
  const target = state.proxy.time;
  if (target == null) return;
  if (!$("#playerModal").classList.contains("open") || !state.playerRec) return;
  if (!$("#recordingPlayer").paused || state.scrubbing) return;
  if (state.stepGoal) {
    scheduleProxySettle(100);
    return;
  }
  // Bring the full-quality frame in behind the proxy; hide the proxy only
  // once that seek has landed so the image never jumps backwards.
  state.proxy.settling = true;
  seekTo(target, true);
}

const FRAME_STEP_MAX_TRIES = 4;

// Called once the proxy has presented the frame for the current step target.
// A fixed 1/fps step can land on the same frame when the file is VFR or its
// timestamps are rounded to milliseconds; nudge forward until the picture
// actually moved to the next frame, then hand over to the main video.
function resolveStepGoal() {
  const goal = state.stepGoal;
  if (!goal) return;
  const pts = state.presented.proxy;
  const moved = Number.isFinite(pts)
    ? (goal.delta > 0 ? pts > goal.base + 1e-3 : pts < goal.base - 1e-3)
    : true;
  if (!moved && goal.tries < FRAME_STEP_MAX_TRIES) {
    goal.tries++;
    const next = Math.max(0, Math.min(playerDuration(), goal.target + goal.delta / goal.fps));
    if (Math.abs(next - goal.target) > 1e-4) {
      goal.target = next;
      if (seekProxyTo(next)) return;
      state.stepGoal = null;
      seekTo(next, true);
      return;
    }
  }
  state.stepGoal = null;
  revealScrubPreview();
  scheduleProxySettle();
}

function finishProxySettle() {
  state.proxy.settling = false;
  state.proxy.time = null;
  hideScrubPreview();
  updateScrubber();
}

function clearScrubPreview() {
  clearTimeout(state.proxy.settleTimer);
  state.proxy.settleTimer = 0;
  state.proxy.settling = false;
  state.proxy.time = null;
  state.proxy.pending = null;
  state.stepGoal = null;
  hideScrubPreview();
}

function playerDisplayTime() {
  // While a preview/proxy seek is active the media element may still report
  // the old position; the scrubber must track the requested frame instead.
  if (state.proxy.time != null) return state.proxy.time;
  if (state.pendingSeek) return state.pendingSeek.t;
  if (state.seekInFlight != null) return state.seekInFlight;
  return $("#recordingPlayer").currentTime || 0;
}

function playerFrameTime() {
  // Time of the frame actually on screen: the presentation timestamp reported
  // for the painted frame. Fall back to the requested time before the browser
  // has reported one (e.g. right after opening a recording).
  const presented = shownFrameTime();
  if (presented != null) return presented;
  if (state.proxy.time != null) return state.proxy.time;
  if (state.pendingSeek) return state.pendingSeek.t;
  if (state.seekInFlight != null) return state.seekInFlight;
  return $("#recordingPlayer").currentTime || 0;
}

// Browsers clamp currentTime to the media's seekable range (e.g. seeking to 0
// can land on the track's start offset), so compare targets after clamping.
function clampSeekTime(video, t) {
  let lo = 0;
  let hi = Number.isFinite(video.duration) && video.duration > 0 ? video.duration : Number(t) || 0;
  try {
    if (video.seekable && video.seekable.length) {
      lo = video.seekable.start(0);
      hi = video.seekable.end(video.seekable.length - 1);
    }
  } catch (_) {}
  return Math.max(lo, Math.min(hi, Number(t) || 0));
}

function clearPlayerSeek() {
  state.pendingSeek = null;
  state.seekInFlight = null;
  clearTimeout(state.seekTimer);
  state.seekTimer = 0;
}

function seekTo(t, precise = false) {
  const target = Math.max(0, Math.min(playerDuration(), Number(t) || 0));
  state.pendingSeek = { t: target, precise: !!precise };
  state.lastSeekAt = performance.now();
  updateScrubber();
  ensureScrubLoop();
  pumpPlayerSeek();
}

function pumpPlayerSeek() {
  const v = $("#recordingPlayer");
  if (state.seekInFlight != null || !state.pendingSeek) return;
  const pending = state.pendingSeek;
  state.pendingSeek = null;
  state.seekInFlight = pending.t;
  state.seekSeq = state.presentedSeq.main;
  state.lastSeekAt = performance.now();
  // A target even a fraction of a millisecond away can be on the next frame,
  // so only skip the seek when the element is already exactly there.
  if (Math.abs((v.currentTime || 0) - clampSeekTime(v, pending.t)) < 1e-6) {
    finishPlayerSeek(true);
    return;
  }
  try {
    // fastSeek is snappier for dragging; exact currentTime is used for stepping.
    if (!pending.precise && typeof v.fastSeek === "function") v.fastSeek(pending.t);
    else v.currentTime = pending.t;
  } catch (_) {
    try { v.currentTime = pending.t; } catch (_) { finishPlayerSeek(); return; }
  }
  clearTimeout(state.seekTimer);
  // `seeked` clears this immediately; the watchdog covers aborted/unsupported
  // seeks so a held arrow key can never wedge the queue.
  state.seekTimer = setTimeout(() => finishPlayerSeek(), 1500);
}

function finishPlayerSeek(atTarget = false) {
  clearTimeout(state.seekTimer);
  state.seekTimer = 0;
  state.seekInFlight = null;
  updateScrubber();
  ensureScrubLoop();
  if (state.pendingSeek) {
    pumpPlayerSeek();
    return;
  }
  if (!state.proxy.settling) return;
  // Keep the proxy up until the main video is really showing the settled
  // frame: `seeked` can fire before that frame is presented.
  const seq = state.seekSeq;
  const swap = () => {
    if (!state.proxy.settling || state.seekSeq !== seq) return;
    finishProxySettle();
  };
  if (atTarget || state.presentedSeq.main > seq) swap();
  else waitForPresentedFrame("main", seq, 120, swap);
}

function playerStepBase() {
  // Held arrow keys accumulate from the newest requested frame, not from the
  // element's lagging currentTime, so repeats don't collapse onto one frame.
  if (state.proxy.time != null) return state.proxy.time;
  if (state.pendingSeek) return state.pendingSeek.t;
  if (state.seekInFlight != null) return state.seekInFlight;
  return $("#recordingPlayer").currentTime || 0;
}

function stepFrames(delta) {
  const v = $("#recordingPlayer");
  v.pause();
  const fps = state.playerMeta?.fps || 30;
  const dir = delta > 0 ? 1 : -1;
  const idle = state.proxy.time == null && state.pendingSeek == null && state.seekInFlight == null;
  const shown = idle ? shownFrameTime() : null;
  state.stepGoal = null;
  // From idle, step from the frame that is actually on screen: land in the
  // middle of the next frame (1.5 frames forward), or just inside the previous
  // frame backward. Landing exactly on the next frame's timestamp is fragile
  // because fps is rounded (29.97 vs 30000/1001) and timestamps are quantized,
  // and a target inside a frame keeps the proxy and main video in agreement.
  // On ms-rounded or VFR files 1/fps is only an average, so a fixed step can
  // land on the same frame; resolveStepGoal retries in those cases. While a
  // step is queued (held keys), keep accumulating from the newest requested
  // time instead.
  const target = Math.max(0, Math.min(playerDuration(), shown != null
    ? shown + (dir > 0 ? 1.5 / fps : -0.55 / fps)
    : playerStepBase() + dir / fps));
  if (state.proxy.ready) {
    if (shown != null) {
      state.stepGoal = { delta: dir, base: shown, fps, target, tries: 0 };
    }
    if (!seekProxyTo(target)) {
      state.stepGoal = null;
      seekTo(target, true);
    }
    if (!state.stepGoal) scheduleProxySettle();
  } else {
    seekTo(target, true);
  }
  scheduleFilmstrip();
}

function stepSeconds(delta) {
  const v = $("#recordingPlayer");
  v.pause();
  state.stepGoal = null;
  const target = playerStepBase() + delta;
  if (!seekProxyTo(target)) seekTo(target, true);
  else scheduleProxySettle();
  scheduleFilmstrip();
}

function jumpTo(t) {
  const v = $("#recordingPlayer");
  v.pause();
  updatePlayToggle();
  clearScrubPreview();
  seekTo(t, true);
}

function updatePlayToggle() {
  const btn = $("#playToggle");
  if (!btn) return;
  const playing = !$("#recordingPlayer").paused;
  btn.dataset.playing = playing ? "true" : "false";
  btn.setAttribute("aria-label", playing ? "Pause" : "Play");
  btn.title = playing ? "Pause (Space)" : "Play (Space)";
}

function togglePlay() {
  const v = $("#recordingPlayer");
  if (v.paused) {
    if (state.proxy.time != null) {
      // Sync the full-quality decoder to the frame the proxy is showing before
      // playback starts, then drop the preview layer.
      try { v.currentTime = state.proxy.time; } catch (_) {}
      clearScrubPreview();
    }
    v.play().catch(() => {});
  } else {
    v.pause();
  }
  updatePlayToggle();
}

function updateScrubber() {
  const v = $("#recordingPlayer");
  const dur = playerDuration();
  const t = playerDisplayTime();
  const pct = dur ? Math.max(0, Math.min(100, (t / dur) * 100)) : 0;
  $("#scrubProgress").style.width = `${pct}%`;
  $("#scrubHead").style.left = `${pct}%`;
  // The viewer graph's marker moves with the bar, including while dragging.
  $("#viewerHead").style.left = `${pct}%`;
  if (!$("#viewerPlot").matches(":hover")) showViewers(t);
  const track = $("#scrubTrack");
  track.setAttribute("aria-valuenow", String(Math.round(pct)));
  track.setAttribute("aria-valuetext", `${fmtClock(t, true)} of ${fmtClock(dur)}`);
  $("#playerCurrent").textContent = fmtClock(t, true);
  $("#playerDuration").textContent = fmtClock(dur);
  const fps = state.playerMeta?.fps || 30;
  const total = state.playerMeta?.frames || Math.round(dur * fps);
  const frameStart = Number(state.playerMeta?.start_time) || 0;
  const frameNo = Math.max(0, Math.round((playerFrameTime() - frameStart) * fps));
  $("#frameBadge").textContent = `${frameNo} / ${total || "—"} · ${fps.toFixed(2)} fps`;
  let buffered = 0;
  try { if (v.buffered.length) buffered = v.buffered.end(v.buffered.length - 1); } catch (_) {}
  $("#scrubBuffered").style.width = dur ? `${Math.min(100, (buffered / dur) * 100)}%` : "0%";
}

/* ------------------------------------------------------------- video zoom */
const ZOOM_MIN = 1;
const ZOOM_MAX = 8;
const ZOOM_FACTOR = 1.25;

function zoomBaseSize() {
  const stage = $("#playerStage");
  const v = $("#recordingPlayer");
  // offsetWidth/Height ignore transforms, so this is the unzoomed fit size.
  const w = v.offsetWidth || v.videoWidth || stage.clientWidth;
  const h = v.offsetHeight || v.videoHeight || stage.clientHeight;
  return { w: Math.max(1, w), h: Math.max(1, h) };
}

function zoomPanLimits() {
  const stage = $("#playerStage");
  const base = zoomBaseSize();
  return {
    x: Math.max(0, (base.w * state.zoom.scale - stage.clientWidth) / 2),
    y: Math.max(0, (base.h * state.zoom.scale - stage.clientHeight) / 2),
  };
}

function applyZoom() {
  const z = state.zoom;
  const lim = zoomPanLimits();
  z.x = Math.max(-lim.x, Math.min(lim.x, z.x));
  z.y = Math.max(-lim.y, Math.min(lim.y, z.y));
  const transform =
    `translate(${z.x.toFixed(2)}px, ${z.y.toFixed(2)}px) scale(${z.scale.toFixed(4)})`;
  $("#recordingPlayer").style.transform = transform;
  const preview = $("#scrubPreview");
  if (preview) preview.style.transform = transform;
  $("#playerStage").classList.toggle("zoomed", z.scale > ZOOM_MIN + 1e-3);
  $("#zoomReset").textContent = `${Math.round(z.scale * 100)}%`;
  $("#zoomOut").disabled = z.scale <= ZOOM_MIN + 1e-3;
  $("#zoomIn").disabled = z.scale >= ZOOM_MAX - 1e-3;
}

function showZoomBadge() {
  const badge = $("#zoomBadge");
  badge.textContent = `${Math.round(state.zoom.scale * 100)}%`;
  badge.classList.add("show");
  clearTimeout(state.zoom.badgeTimer);
  state.zoom.badgeTimer = setTimeout(() => badge.classList.remove("show"), 900);
}

function setZoom(next, anchor = null, silent = false) {
  const z = state.zoom;
  const prev = z.scale;
  const target = Math.max(ZOOM_MIN, Math.min(ZOOM_MAX, next));
  if (Math.abs(target - prev) < 1e-4) { applyZoom(); return; }
  // Keep the content under the cursor/finger pinned while the scale changes.
  const rect = $("#playerStage").getBoundingClientRect();
  const ax = anchor ? anchor.x - rect.left - rect.width / 2 : 0;
  const ay = anchor ? anchor.y - rect.top - rect.height / 2 : 0;
  const ratio = target / prev;
  z.x = ax + ratio * (z.x - ax);
  z.y = ay + ratio * (z.y - ay);
  z.scale = target;
  applyZoom();
  if (!silent) showZoomBadge();
}

function zoomBy(factor, anchor = null) { setZoom(state.zoom.scale * factor, anchor); }

function resetZoom(silent = false) {
  const z = state.zoom;
  z.scale = ZOOM_MIN; z.x = 0; z.y = 0;
  z.pointers.clear(); z.pinch = null; z.dragging = false;
  $("#playerStage").classList.remove("panning");
  applyZoom();
  if (!silent) showZoomBadge();
}

function zoomToFill() {
  const stage = $("#playerStage");
  const base = zoomBaseSize();
  const fill = Math.min(ZOOM_MAX, Math.max(stage.clientWidth / base.w, stage.clientHeight / base.h));
  // Clicking Fill again returns to the fitted 1x view.
  const atFill = state.zoom.scale > ZOOM_MIN + 1e-3
    && Math.abs(state.zoom.scale - fill) < 0.02;
  if (atFill) resetZoom(); else setZoom(fill);
}

function initPlayerZoom() {
  const stage = $("#playerStage");
  const z = state.zoom;

  stage.addEventListener("wheel", (ev) => {
    if (!$("#playerModal").classList.contains("open")) return;
    ev.preventDefault();
    const unit = ev.deltaMode === 1 ? 16 : ev.deltaMode === 2 ? stage.clientHeight : 1;
    zoomBy(Math.exp(-ev.deltaY * unit * 0.0015), { x: ev.clientX, y: ev.clientY });
  }, { passive: false });

  stage.addEventListener("dblclick", (ev) => {
    if (!$("#playerModal").classList.contains("open")) return;
    if (z.scale > ZOOM_MIN + 1e-3) resetZoom();
    else setZoom(Math.min(ZOOM_MAX, 2), { x: ev.clientX, y: ev.clientY });
  });

  const midpoint = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });

  stage.addEventListener("pointerdown", (ev) => {
    if (ev.pointerType === "mouse" && ev.button !== 0) return;
    z.pointers.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    try { stage.setPointerCapture(ev.pointerId); } catch (_) {}
    if (z.pointers.size === 1) {
      z.dragging = z.scale > ZOOM_MIN + 1e-3;
      z.lastX = ev.clientX; z.lastY = ev.clientY;
      stage.classList.toggle("panning", z.dragging);
    } else if (z.pointers.size === 2) {
      const [a, b] = [...z.pointers.values()];
      z.dragging = false;
      stage.classList.remove("panning");
      z.pinch = {
        dist: Math.max(1, Math.hypot(a.x - b.x, a.y - b.y)),
        scale: z.scale,
        mid: midpoint(a, b),
        x: z.x, y: z.y,
      };
    }
  });

  stage.addEventListener("pointermove", (ev) => {
    if (!z.pointers.has(ev.pointerId)) return;
    z.pointers.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    if (z.pointers.size >= 2 && z.pinch) {
      const [a, b] = [...z.pointers.values()];
      const mid = midpoint(a, b);
      z.x = z.pinch.x + (mid.x - z.pinch.mid.x);
      z.y = z.pinch.y + (mid.y - z.pinch.mid.y);
      setZoom(z.pinch.scale * Math.max(1, Math.hypot(a.x - b.x, a.y - b.y)) / z.pinch.dist, mid, true);
      showZoomBadge();
    } else if (z.dragging) {
      z.x += ev.clientX - z.lastX;
      z.y += ev.clientY - z.lastY;
      z.lastX = ev.clientX; z.lastY = ev.clientY;
      applyZoom();
    }
  });

  const endPointer = (ev) => {
    z.pointers.delete(ev.pointerId);
    if (z.pointers.size < 2) z.pinch = null;
    if (z.pointers.size === 1) {
      const [p] = [...z.pointers.values()];
      z.dragging = z.scale > ZOOM_MIN + 1e-3;
      z.lastX = p.x; z.lastY = p.y;
      stage.classList.toggle("panning", z.dragging);
    } else if (!z.pointers.size) {
      z.dragging = false;
      stage.classList.remove("panning");
    }
  };
  stage.addEventListener("pointerup", endPointer);
  stage.addEventListener("pointercancel", endPointer);

  $("#zoomOut").addEventListener("click", () => zoomBy(1 / ZOOM_FACTOR));
  $("#zoomIn").addEventListener("click", () => zoomBy(ZOOM_FACTOR));
  $("#zoomReset").addEventListener("click", () => resetZoom());
  $("#zoomFill").addEventListener("click", zoomToFill);
  window.addEventListener("resize", () => {
    if ($("#playerModal").classList.contains("open")) applyZoom();
  });
}

function scrubLoop() {
  if (!$("#playerModal").classList.contains("open")) { state.scrubRAF = 0; return; }
  updateScrubber();
  const v = $("#recordingPlayer");
  // No 60 fps DOM writes while the recording is paused and nobody is dragging.
  if (!v.paused || state.scrubbing) state.scrubRAF = requestAnimationFrame(scrubLoop);
  else state.scrubRAF = 0;
}

function ensureScrubLoop() {
  if (!$("#playerModal").classList.contains("open")) return;
  const v = $("#recordingPlayer");
  if (!v.paused || state.scrubbing) {
    if (!state.scrubRAF) state.scrubRAF = requestAnimationFrame(scrubLoop);
  } else {
    updateScrubber();
  }
}

// All seeks of #scrubVideo go through one queue. The filmstrip builder and
// the hover preview used to attach their own `seeked` listeners to the same
// element, so a seek from one would resolve the other's promise prematurely.
function queueSeek(v, t) {
  const run = () => seekHidden(v, t);
  const job = state.seekQueue.then(run, run);
  state.seekQueue = job.catch(() => {});
  return job;
}

function seekHidden(v, t) {
  return new Promise((resolve) => {
    const target = Number(t) || 0;
    // Browsers don't fire `seeked` when the requested frame is already current.
    if (Math.abs((v.currentTime || 0) - target) <= 0.02) { resolve(); return; }
    let done = false;
    let timer = 0;
    const finish = () => {
      if (done) return;
      done = true;
      clearTimeout(timer);  // early success: don't leave the fallback timer running
      v.removeEventListener("seeked", onSeeked);
      resolve();
    };
    const onSeeked = () => {
      // Verify the media actually reached the requested time — a stale seek
      // event must not resolve this request (and paint the wrong frame).
      if (Math.abs((v.currentTime || 0) - target) > 0.25) return;
      finish();
    };
    v.addEventListener("seeked", onSeeked);
    try {
      // Exact assignment (fastSeek may land on a distant keyframe, which
      // would never satisfy the target check above).
      v.currentTime = target;
    } catch (_) { finish(); }
    timer = setTimeout(finish, 4000);
  });
}

function drawFrame(ctx, video, dx, dy, dw, dh) {
  const vw = video.videoWidth, vh = video.videoHeight;
  if (!vw || !vh) return;
  const scale = Math.min(dw / vw, dh / vh);
  const w = vw * scale, h = vh * scale;
  ctx.fillStyle = "#08090a";
  ctx.fillRect(dx, dy, dw, dh);
  ctx.drawImage(video, dx + (dw - w) / 2, dy + (dh - h) / 2, w, h);
}

const FILMSTRIP_FRAMES = 12;  // matches internal/recordings FilmstripFrames
const FILMSTRIP_CACHE_LIMIT = 40;

function filmstripKey(rec) {
  return `${rec.path}|${rec.mtime || 0}|${rec.size || 0}`;
}

function ensureFilmstripResize(el) {
  if (!el || el._filmstripResizeBound) return;
  el._filmstripResizeBound = true;
  if (typeof ResizeObserver !== "function") return;
  let lastW = 0, lastH = 0;
  const ro = new ResizeObserver(() => {
    const r = el.getBoundingClientRect();
    if (r.width === lastW && r.height === lastH) return;
    lastW = r.width;
    lastH = r.height;
    if (el._filmstripImage) drawFilmstripCanvas(el, el._filmstripImage);
  });
  ro.observe(el);
}

function drawFilmstripCanvas(el, img) {
  const rect = el.getBoundingClientRect();
  if (!img || !img.naturalWidth || !img.naturalHeight || rect.width < 1 || rect.height < 1) return;
  let canvas = el.querySelector("canvas");
  if (!canvas) {
    canvas = document.createElement("canvas");
    canvas.setAttribute("aria-hidden", "true");
    el.replaceChildren(canvas);
  }
  const dpr = Math.min(2, window.devicePixelRatio || 1);
  const cw = Math.max(1, Math.round(rect.width * dpr));
  const ch = Math.max(1, Math.round(rect.height * dpr));
  if (canvas.width !== cw || canvas.height !== ch) {
    canvas.width = cw;
    canvas.height = ch;
  }
  const ctx = canvas.getContext("2d");
  if (!ctx) return;
  ctx.fillStyle = "#0a0b0d";
  ctx.fillRect(0, 0, cw, ch);
  const frameW = img.naturalWidth / FILMSTRIP_FRAMES;
  const frameH = img.naturalHeight;
  const srcAspect = frameW / frameH;
  for (let i = 0; i < FILMSTRIP_FRAMES; i++) {
    const x0 = Math.round((i * cw) / FILMSTRIP_FRAMES);
    const x1 = Math.round(((i + 1) * cw) / FILMSTRIP_FRAMES);
    const tw = x1 - x0;
    if (tw <= 0) continue;
    const dstAspect = tw / ch;
    let sx = 0, sy = 0, sw = frameW, sh = frameH;
    if (srcAspect > dstAspect) {
      sw = frameH * dstAspect;
      sx = (frameW - sw) / 2;
    } else if (srcAspect < dstAspect) {
      sh = frameW / dstAspect;
      sy = (frameH - sh) / 2;
    }
    ctx.drawImage(img, i * frameW + sx, sy, sw, sh, x0, 0, tw, ch);
  }
}

function clearFilmstrip(el) {
  if (!el) return;
  el._filmstripSeq = (el._filmstripSeq || 0) + 1;
  el._filmstripImage = null;
  el.replaceChildren();
}

function paintFilmstrip(el, dataUrl) {
  if (!el) return;
  if (!dataUrl) {
    clearFilmstrip(el);
    return;
  }
  ensureFilmstripResize(el);
  const seq = (el._filmstripSeq || 0) + 1;
  el._filmstripSeq = seq;
  const img = new Image();
  img.onload = () => {
    if (el._filmstripSeq !== seq) return;
    el._filmstripImage = img;
    drawFilmstripCanvas(el, img);
  };
  img.src = dataUrl;
}

function applyCachedFilmstrip(rec) {
  const cached = rec ? state.filmstripCache.get(filmstripKey(rec)) : null;
  const el = $("#filmstrip");
  if (cached) paintFilmstrip(el, cached);
  else clearFilmstrip(el);
  return !!cached;
}

function rememberFilmstrip(rec, dataUrl) {
  const key = filmstripKey(rec);
  state.filmstripCache.delete(key);  // refresh the entry's LRU position
  state.filmstripCache.set(key, dataUrl);
  while (state.filmstripCache.size > FILMSTRIP_CACHE_LIMIT) {
    state.filmstripCache.delete(state.filmstripCache.keys().next().value);
  }
}

async function fetchFilmstripData(rec) {
  if (!rec) return null;
  const key = filmstripKey(rec);
  const cached = state.filmstripCache.get(key);
  if (cached) return cached;
  const pending = state.filmstripRequests.get(key);
  if (pending) return pending;
  const request = (async () => {
    try {
      const url = `/api/recordings/filmstrip?path=${encodeURIComponent(rec.path)}`;
      const resp = await fetch(url, { cache: "force-cache" });
      if (!resp.ok) return null;
      const blob = await resp.blob();
      const dataUrl = await new Promise((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => resolve(reader.result);
        reader.onerror = reject;
        reader.readAsDataURL(blob);
      });
      if (typeof dataUrl !== "string" || !dataUrl) return null;
      rememberFilmstrip(rec, dataUrl);
      return dataUrl;
    } catch (_) {
      return null;
    } finally {
      state.filmstripRequests.delete(key);
    }
  })();
  state.filmstripRequests.set(key, request);
  return request;
}

function unloadScrubVideo() {
  const v = $("#scrubVideo");
  if (!v) return;
  try {
    v.pause();
    v.preload = "none";
    if (!v.getAttribute("src") && v.readyState === 0) return;  // already idle
    v.removeAttribute("src");
    v.load();  // release the hidden decoder and its buffered ranges
  } catch (_) {}
}

function abortFilmstrip() {
  state.filmstripEpoch++;
  state.filmstripBuilding = false;
  clearTimeout(state.filmstripTimer);
  state.filmstripTimer = 0;
  unloadScrubVideo();
}

function scheduleFilmstrip() {
  clearTimeout(state.filmstripTimer);
  state.filmstripTimer = 0;
  if (!$("#playerModal").classList.contains("open") || !state.playerRec) return;
  const cached = state.filmstripCache.get(filmstripKey(state.playerRec));
  if (cached) {
    paintFilmstrip($("#filmstrip"), cached);
    return;
  }
  // The strip is a cached server image; fetch and paint it immediately even
  // while playback is running.
  buildFilmstrip(state.scrubToken, state.filmstripEpoch, state.playerRec);
}

async function buildFilmstrip(token, epoch, rec) {
  if (!rec || token !== state.scrubToken || epoch !== state.filmstripEpoch) return;
  const key = filmstripKey(rec);
  const cached = state.filmstripCache.get(key);
  if (cached) {
    paintFilmstrip($("#filmstrip"), cached);
    return;
  }
  if (state.filmstripBuilding) return;
  state.filmstripBuilding = true;
  try {
    const dataUrl = await fetchFilmstripData(rec);
    if (!dataUrl || token !== state.scrubToken || epoch !== state.filmstripEpoch) return;
    paintFilmstrip($("#filmstrip"), dataUrl);
  } finally {
    if (epoch === state.filmstripEpoch) state.filmstripBuilding = false;
  }
}

async function openRecordingPlayer(rec) {
  if (!rec || rec.recording) return;
  if ($("#editorModal")?.classList.contains("open")) closeRecordingEditor();
  const modal = $("#playerModal");
  const player = $("#recordingPlayer");
  abortFilmstrip();  // stop any preview work from the previous recording
  clearPlayerSeek();  // drop an in-flight seek from the previous recording
  resetScrubProxy();
  state.scrubToken++;
  state.seekQueue = Promise.resolve();  // drop queued seeks from the previous recording
  const token = state.scrubToken;
  state.playerRec = rec;
  state.playerMeta = null;
  resetPlayerChat();
  $("#playerCurrent").textContent = "0:00";
  $("#playerDuration").textContent = "0:00";
  $("#playerTitle").textContent = rec.name;
  $("#playerInfo").textContent = [
    rec.size ? fmtBytes(rec.size) : "",
    rec.mtime ? new Date(rec.mtime * 1000).toLocaleString() : "",
  ].filter(Boolean).join(" · ");

  const url = recordingUrl(rec);
  player.src = url;
  player.playbackRate = Number($("#playbackSpeed").value) || 1;
  state.modalReturnFocus = document.activeElement;
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  setModalInert(true);
  applyCachedFilmstrip(rec);
  $("#playToggle").focus();
  resetZoom(true);
  updatePlayToggle();
  cancelAnimationFrame(state.scrubRAF);
  state.scrubRAF = 0;
  ensureScrubLoop();
  player.play().catch(() => {});
  // Load the timeline strip right away; it paints as soon as it arrives.
  scheduleFilmstrip();
  // Build the scrub proxy in the background, after initial playback
  // has settled, so first-frame playback is not competing with the encoder.
  prepareScrubProxy(rec, token, 700);

  try {
    const meta = await api(`/api/recordings/metadata?path=${encodeURIComponent(rec.path)}`);
    if (token === state.scrubToken) state.playerMeta = meta;
  } catch (_) {}

  try {
    const { messages } = await api(`/api/recordings/chat?path=${encodeURIComponent(rec.path)}`);
    if (token !== state.scrubToken) return;
    playerViewers = messages.filter((m) => m.type === "viewers");
    renderViewerGraph();
    playerChat = messages.filter((m) => m.type !== "viewers");
    if (!playerChat.length) return;
    renderTopGifters();
    $("#playerChatCount").textContent = `${fmtNum(playerChat.length)} ${playerChat.length === 1 ? "message" : "messages"}`;
    $("#playerChat").hidden = false;
    renderPlayerChat();
  } catch (_) {}
}

let playerChat = [];
let playerChatShown = -1;

function resetPlayerChat() {
  playerChat = [];
  playerChatShown = -1;
  $("#playerChat").hidden = true;
  $("#playerChatList").replaceChildren();
  $("#playerGifters").hidden = true;
  playerViewers = [];
  $("#viewerGraph").hidden = true;
}

let playerViewers = [];

// Coins per sender, most first.
function renderTopGifters() {
  const totals = new Map();
  let all = 0;
  for (const m of playerChat) {
    if (m.type !== "gift" || !m.diamonds) continue;
    const user = m.user || "Someone";
    const total = totals.get(user) || { user, coins: 0 };
    total.coins += m.diamonds;
    total.avatar = m.avatar || total.avatar;
    totals.set(user, total);
    all += m.diamonds;
  }
  $("#playerGifters").hidden = !all;
  $("#playerGiftersTotal").textContent = `${fmtNum(all)} ${all === 1 ? "coin" : "coins"}`;
  $("#playerGiftersList").replaceChildren(...[...totals.values()].sort((a, b) => b.coins - a.coins).slice(0, 5).map((top) => {
    const li = document.createElement("li");
    const name = document.createElement("span");
    const sum = document.createElement("b");
    name.textContent = top.user;
    sum.textContent = fmtNum(top.coins);
    li.append(chatAvatar(top), name, sum);
    return li;
  }));
}

// The count at time t: by default, where the player bar is.
function showViewers(t = playerDisplayTime()) {
  if ($("#viewerGraph").hidden) return;
  const at = playerViewers.findLast((m) => m.t <= t) || playerViewers[0];
  $("#viewerNow").textContent = `${fmtNum(at.count)} watching`;
}

// Viewer count along the video's timeline. Needs the duration, so it also runs
// when the video reports one.
function renderViewerGraph() {
  const duration = $("#recordingPlayer").duration;
  const box = $("#viewerGraph");
  box.hidden = playerViewers.length < 2 || !Number.isFinite(duration) || !duration;
  if (box.hidden) return;
  const peak = playerViewers.reduce((a, b) => (b.count > a.count ? b : a));
  const points = playerViewers.map((m) =>
    `${(Math.min(m.t / duration, 1) * 1000).toFixed(1)},${(30 - (m.count / peak.count) * 28).toFixed(1)}`);
  $("#viewerLine").setAttribute("points", points.join(" "));
  const first = points[0].split(",")[0], last = points[points.length - 1].split(",")[0];
  $("#viewerArea").setAttribute("points", `${first},32 ${points.join(" ")} ${last},32`);
  const button = $("#viewerPeak");
  button.textContent = `Peak ${fmtNum(peak.count)} at ${fmtClock(peak.t)}`;
  updateScrubber();
  button.dataset.t = peak.t;
}

function chatAvatar(m) {
  const el = (tag, cls, text) => {
    const node = document.createElement(tag);
    node.className = cls;
    node.textContent = text;
    return node;
  };
  const user = m.user || "Someone";
  const avatar = el("span", "chat-avatar", [...user][0].toUpperCase());
  avatar.setAttribute("aria-hidden", "true");
  let hue = 0;
  for (const ch of user) hue = (hue * 31 + ch.codePointAt(0)) % 360;
  avatar.style.setProperty("--hue", hue);
  // The picture covers the letter. A proxy user's address must not reach TikTok directly.
  if (m.avatar && !state.settings.proxy) {
    const img = el("img", "", "");
    img.alt = "";
    img.loading = "lazy";
    img.referrerPolicy = "no-referrer";
    img.onerror = () => img.remove();
    img.src = m.avatar;
    avatar.append(img);
  }
  return avatar;
}

function chatLine(m) {
  const el = (tag, cls, text) => {
    const node = document.createElement(tag);
    node.className = cls;
    node.textContent = text;
    return node;
  };
  const user = m.user || "Someone";
  const gift = m.type === "gift";
  const line = el("div", gift ? "chat-line gift" : "chat-line", "");
  const avatar = chatAvatar(m);
  const body = el("div", "chat-body", "");
  body.append(el("span", "chat-user", user), el("time", "chat-time", m.t === null ? "" : fmtClock(m.t)));
  if (gift) {
    const text = el("div", "chat-text", `Sent ${m.gift || "a gift"} `);
    if (m.count > 1) text.append(el("b", "", `×${m.count}`));
    body.append(text);
    if (m.diamonds) body.append(el("div", "chat-diamonds", `${fmtNum(m.diamonds)} ${m.diamonds === 1 ? "coin" : "coins"}`));
  } else {
    body.append(el("div", "chat-text", m.text));
  }
  line.append(avatar, body);
  return line;
}

// Shows the latest messages up to the playback position.
function renderPlayerChat() {
  const now = $("#recordingPlayer").currentTime;
  let lo = 0, hi = playerChat.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (playerChat[mid].t <= now) lo = mid + 1;
    else hi = mid;
  }
  if (lo === playerChatShown) return;
  playerChatShown = lo;
  const box = $("#playerChatList");
  if (!lo) {
    const empty = document.createElement("p");
    empty.className = "chat-empty";
    empty.textContent = "Messages appear here as the video plays.";
    box.replaceChildren(empty);
    return;
  }
  box.replaceChildren(...playerChat.slice(Math.max(0, lo - 50), lo).map(chatLine));
  box.scrollTop = box.scrollHeight;
}

// Live chat by creator: the last messages of the chats connected now.
const LIVE_CHAT_MAX = 100;
const liveChats = new Map();
let liveChatShown = "";

function addLiveChat({ username, messages }) {
  const key = userKey(username);
  const t = state.jobs[key]?.elapsed;
  const viewers = messages.findLast((m) => m.type === "viewers")?.count;
  const acc = state.accounts.find((a) => userKey(a.username) === key);
  const likes = messages.findLast((m) => m.type === "likes")?.count;
  if (acc?.live && viewers) acc.viewers = viewers;
  // The total only grows, so a late event cannot lower it.
  if (acc?.live && likes) chatLikes.set(coinKey(acc), Math.max(likes, chatLikes.get(coinKey(acc)) || 0));
  if (acc?.live && (viewers || likes)) renderStudioLive();
  const added = messages.filter((m) => m.type !== "viewers" && m.type !== "likes").map((m) => ({ ...m, t: isRecording(acc || {}) ? t : null }));
  if (!added.length) return;
  addChatCoins(acc, added);
  liveChats.set(key, [...(liveChats.get(key) || []), ...added].slice(-LIVE_CHAT_MAX));
  if (key !== liveChatShown) return;
  const box = $("#liveChatList");
  if (!box.clientHeight) { liveChatShown = ""; return; }  // off screen: redraw on return
  // Follow new messages unless the user has scrolled up to read.
  const follow = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
  box.querySelector(".chat-empty")?.remove();
  box.append(...added.slice(-LIVE_CHAT_MAX).map(chatLine));
  while (box.childElementCount > LIVE_CHAT_MAX) box.firstElementChild.remove();
  if (follow) box.scrollTop = box.scrollHeight;
}

// Coins gifted per live (a new live has a new room).
// shortcut: counts only what arrived while this window was connected; keep the
// total in the app if people need it to survive a reload.
const chatCoins = new Map();
const chatLikes = new Map(); // the live's like total, by the same key
const coinKey = (acc) => `${userKey(acc.username)}|${acc.room_id || ""}`;

function addChatCoins(acc, messages) {
  const gifts = messages.filter((m) => m.type === "gift");
  if (!acc || !gifts.length) return;
  const total = chatCoins.get(coinKey(acc)) || { coins: 0, gifts: 0 };
  for (const g of gifts) {
    total.coins += g.diamonds || 0;
    total.gifts += g.count || 1;
  }
  chatCoins.set(coinKey(acc), total);
  if (userKey(acc.username) === liveChatShown) renderChatCoins(acc);
}

function renderChatCoins(acc) {
  const { coins, gifts } = (acc && chatCoins.get(coinKey(acc))) || { coins: 0, gifts: 0 };
  $("#liveChatCoins").textContent = coins.toLocaleString();
  $("#liveChatGifts").textContent = `${gifts.toLocaleString()} ${gifts === 1 ? "gift" : "gifts"}`;
}

// Chat for a creator who is on screen but not being recorded needs its own
// connection, which the app drops unless it is asked for again.
let chatWatched = "", chatWatchedAt = 0;

function syncChatWatch() {
  const acc = state.accounts.find((a) => a.username === state.hero?.username);
  const name = state.page === "studio" && !document.hidden && chatReady()
    && acc?.live && acc.save_chat && !isRecording(acc) ? acc.username : "";
  if (name === chatWatched && (!name || Date.now() - chatWatchedAt < 20000)) return;
  chatWatched = name;
  chatWatchedAt = Date.now();
  api("/api/chat/watch", { method: "POST", body: JSON.stringify({ username: name }) })
    .catch(() => { chatWatchedAt = 0; });
}
setInterval(renderLiveChat, 3000);

// Shows the chat of the creator on screen if it is live or being recorded, or
// else of the first one being recorded.
function renderLiveChat() {
  syncChatWatch();
  const active = chatReady() ? state.accounts.filter((a) => a.save_chat
    && (isRecording(a) || (a.live && a.username === state.hero?.username))) : [];
  // Lines last as long as the live, so switching creators does not lose them.
  for (const key of liveChats.keys()) {
    if (!state.accounts.some((a) => userKey(a.username) === key && a.save_chat
      && (a.live || isRecording(a)))) liveChats.delete(key);
  }
  const acc = active.find((a) => a.username === state.hero?.username) || active[0];
  const key = acc ? userKey(acc.username) : "";
  $("#liveChat").hidden = !acc;
  const box = $("#liveChatList");
  if (key === liveChatShown || (acc && !box.clientHeight)) return;
  liveChatShown = key;
  $("#liveChatUser").textContent = acc ? `@${acc.username}` : "";
  renderChatCoins(acc);
  const lines = (liveChats.get(key) || []).map(chatLine);
  if (!lines.length) {
    const empty = document.createElement("p");
    empty.className = "chat-empty";
    empty.textContent = "New messages appear here. If none do, check Activity.";
    lines.push(empty);
  }
  box.replaceChildren(...lines);
  box.scrollTop = box.scrollHeight;
}

function closeRecordingPlayer() {
  state.playerRec = null;
  resetPlayerChat();
  state.scrubToken++;
  abortFilmstrip();
  clearPlayerSeek();
  resetScrubProxy();
  state.seekQueue = Promise.resolve();  // abandon any in-flight/queued seek
  cancelAnimationFrame(state.scrubRAF);
  state.scrubRAF = 0;
  state.scrubSeeking = false;
  const player = $("#recordingPlayer");
  player.pause();
  player.removeAttribute("src");
  player.load();
  resetZoom(true);
  $("#playerModal").classList.remove("open");
  $("#playerModal").setAttribute("aria-hidden", "true");
  setModalInert(false);
  if (state.modalReturnFocus?.isConnected) state.modalReturnFocus.focus();
  state.modalReturnFocus = null;
  state.playerMeta = null;
  state.filmstripURL = null;
  state.scrubbing = false;
  state.lastHoverTime = -1;
}

function scrubFraction(ev) {
  const rect = $("#scrubTrack").getBoundingClientRect();
  if (!rect.width) return 0;
  const raw = (ev.clientX - rect.left) / rect.width;
  if (!Number.isFinite(raw)) return 0;
  return Math.max(0, Math.min(1, raw));
}

/* ------------------------------------------------------------ video editor */
const EDIT_MIN_LEN = 0.1;

function editDuration() {
  const v = $("#editVideo");
  if (Number.isFinite(v?.duration) && v.duration > 0) return v.duration;
  const d = Number(state.editMeta?.duration);
  return Number.isFinite(d) && d > 0 ? d : 0;
}
function editFps() {
  const fps = Number(state.editMeta?.fps);
  return Number.isFinite(fps) && fps > 0 ? fps : 30;
}
function snapEditTime(t) { return Math.round(Number(t) * editFps()) / editFps(); }
function formatEditTime(t) {
  const snapped = snapEditTime(Number(t) || 0);
  // String(Number) preserves frame-level precision; two-decimal formatting
  // silently changes 24/30/60/120 fps boundaries.
  return String(Number(snapped.toFixed(12)));
}

// Same pattern as queueSeek, but with its own queue so hover previews and the
// filmstrip never fight the recording player's #scrubVideo.
function queueEditSeek(v, t) {
  const run = () => seekHidden(v, t);
  const job = state.editSeekQueue.then(run, run);
  state.editSeekQueue = job.catch(() => {});
  return job;
}

function editFraction(ev) {
  const rect = $("#editTimeline").getBoundingClientRect();
  return rect.width ? Math.max(0, Math.min(1, (ev.clientX - rect.left) / rect.width)) : 0;
}

function editSeek(t, precise = false) {
  const v = $("#editVideo");
  const target = Math.max(0, Math.min(editDuration(), Number(t) || 0));
  try {
    if (!precise && typeof v.fastSeek === "function") v.fastSeek(target);
    else v.currentTime = target;
  } catch (_) { v.currentTime = target; }
  updateEditReadout();
  ensureEditLoop();
}

function editBounds(writeInputs = false) {
  const dur = editDuration();
  if (!dur) return { s: 0, e: 0, dur: 0 };
  let s = Number($("#editStart").value);
  let e = Number($("#editEnd").value);
  if (!Number.isFinite(s)) s = 0;
  if (!Number.isFinite(e)) e = dur;
  s = Math.max(0, Math.min(snapEditTime(s), dur));
  e = Math.max(0, Math.min(snapEditTime(e), dur));
  if (e <= s + EDIT_MIN_LEN) {
    if (e + EDIT_MIN_LEN <= dur) e = s + EDIT_MIN_LEN;
    else { e = dur; s = Math.max(0, e - EDIT_MIN_LEN); }
  }
  if (writeInputs) {
    $("#editStart").value = formatEditTime(s);
    $("#editEnd").value = formatEditTime(e);
  }
  return { s, e, dur };
}

function updateEditReadout() {
  const dur = editDuration();
  const t = $("#editVideo").currentTime || 0;
  $("#editCurrent").textContent = fmtClock(t, true);
  $("#editPlayhead").style.left = dur
    ? `${Math.max(0, Math.min(100, (t / dur) * 100))}%` : "0%";
  const fps = editFps();
  const total = state.editMeta?.frames || Math.round(dur * fps);
  $("#editPlayBadge").textContent = dur
    ? `${Math.round(t * fps)} / ${total || "—"} · ${fps.toFixed(2)} fps` : "—";
}

function updateEditSelection(writeInputs = false) {
  const { s, e, dur } = editBounds(writeInputs);
  const pct = (t) => (dur ? Math.max(0, Math.min(100, (t / dur) * 100)) : 0);
  const left = pct(s), right = pct(e);
  $("#editDimStart").style.width = `${left}%`;
  $("#editDimEnd").style.width = `${100 - right}%`;
  $("#editSelection").style.left = `${left}%`;
  $("#editSelection").style.width = `${right - left}%`;
  $("#editHandleStart").style.left = `${left}%`;
  $("#editHandleEnd").style.left = `${right}%`;
  $("#editHandleStart").setAttribute("aria-valuemin", "0");
  $("#editHandleStart").setAttribute("aria-valuemax", String(Math.round(dur * 100) / 100));
  $("#editHandleEnd").setAttribute("aria-valuemin", "0");
  $("#editHandleEnd").setAttribute("aria-valuemax", String(Math.round(dur * 100) / 100));
  $("#editHandleStart").setAttribute("aria-valuenow", s.toFixed(2));
  $("#editHandleEnd").setAttribute("aria-valuenow", e.toFixed(2));
  $("#editHandleStart").setAttribute("aria-valuetext", fmtClock(s, true));
  $("#editHandleEnd").setAttribute("aria-valuetext", fmtClock(e, true));
  $("#editLength").textContent = dur ? fmtClock(e - s, true) : "—";
  $("#editStartClock").textContent = dur ? fmtClock(s, true) : "—";
  $("#editEndClock").textContent = dur ? fmtClock(e, true) : "—";
  $("#editTotal").textContent = dur ? fmtClock(dur) : "—";
  $("#editRulerMid").textContent = dur ? fmtClock(dur / 2) : "—";
  $("#editRulerEnd").textContent = dur ? fmtClock(dur) : "—";
  $("#editTimeline").classList.toggle("no-meta", !dur);
  const metaText = $("#editMetaInfo").textContent;
  $("#editMetaInfo").textContent = dur
    ? `${editFps().toFixed(2)} fps · ${Math.round(dur * editFps())} frames`
    : (metaText === "Loading metadata…" ? metaText : "Metadata unavailable, so saving is disabled");
  $("#editSave").disabled = state.editBusy || !dur || !!state.editResult;
  updateEditReadout();
  return { s, e, dur };
}

function updateEditPlayToggle() {
  const btn = $("#editPlayToggle");
  if (!btn) return;
  const playing = !$("#editVideo").paused;
  btn.dataset.playing = playing ? "true" : "false";
  btn.setAttribute("aria-label", playing ? "Pause" : "Play");
  btn.title = playing ? "Pause (Space)" : "Play (Space)";
}
function editPause() {
  const v = $("#editVideo");
  if (!v.paused) v.pause();
  updateEditPlayToggle();
}
function editTogglePlay() {
  const v = $("#editVideo");
  if (v.paused) v.play().then(updateEditPlayToggle).catch(() => {});
  else v.pause();
  updateEditPlayToggle();
}
function editStepFrames(delta) {
  editPause();
  editSeek(($("#editVideo").currentTime || 0) + delta / editFps(), true);
}
function editMarkIn() {
  if (state.editBusy || !editDuration()) return;
  const { e } = editBounds();
  const t = snapEditTime($("#editVideo").currentTime || 0);
  $("#editStart").value = formatEditTime(Math.max(0, Math.min(t, Math.max(0, e - EDIT_MIN_LEN))));
  updateEditSelection(true);
}
function editMarkOut() {
  if (state.editBusy || !editDuration()) return;
  const { s, dur } = editBounds();
  const t = snapEditTime($("#editVideo").currentTime || 0);
  $("#editEnd").value = formatEditTime(Math.min(dur, Math.max(t, Math.min(dur, s + EDIT_MIN_LEN))));
  updateEditSelection(true);
}
function editPreviewSelection() {
  if (state.editBusy || !editDuration()) return;
  const { s, e } = editBounds();
  if (e - s < EDIT_MIN_LEN) { toast("Select a longer range first", "error"); return; }
  state.editPreviewing = true;
  $("#editVideo").currentTime = s;
  $("#editVideo").play().then(updateEditPlayToggle).catch(() => {});
}
// Mirrors naming.ClipStem: a clip of a clip counts up instead of stacking.
function clipStem(name) {
  const stem = String(name || "recording").replace(/\.[^.]+$/, "");
  const m = /^(.+) - clip(?:[ -](\d{1,4}))?$/.exec(stem);
  return m ? `${m[1]} - clip ${Number(m[2] || 1) + 1}` : `${stem} - clip`;
}
function editReset() {
  if (state.editBusy) return;
  const dur = editDuration();
  editPause();
  state.editPreviewing = false;
  state.editResult = null;
  editSeek(0, true);
  $("#editStart").value = "0";
  $("#editEnd").value = dur ? formatEditTime(dur) : "0";
  $("#editName").value = clipStem(state.editRec?.name);
  $("#editMode").value = "precise";
  $("#editOpenResult").hidden = true;
  $("#editCancel").textContent = "Cancel";
  hideEditProgress();
  updateEditSelection(true);
}

function editLoopTick() {
  if (!$("#editorModal").classList.contains("open")) { state.editRAF = 0; return; }
  const v = $("#editVideo");
  updateEditReadout();
  if (!v.paused && state.editPreviewing && !state.editDrag) {
    const { s, e } = editBounds();
    if (v.currentTime >= e - 0.02) {
      if ($("#editLoop").checked && e > s + EDIT_MIN_LEN) editSeek(s, true);
      else { state.editPreviewing = false; editPause(); }
    }
  }
  if (!v.paused || state.editDrag || state.editScrubbing) {
    state.editRAF = requestAnimationFrame(editLoopTick);
  } else {
    state.editRAF = 0;
  }
}

function ensureEditLoop() {
  if (!$("#editorModal").classList.contains("open")) return;
  const v = $("#editVideo");
  if (!v.paused || state.editDrag || state.editScrubbing) {
    if (!state.editRAF) state.editRAF = requestAnimationFrame(editLoopTick);
  } else {
    updateEditReadout();
  }
}

async function buildEditFilmstrip(token) {
  const rec = state.editRec;
  if (!rec) return;
  const dataUrl = await fetchFilmstripData(rec);
  if (!dataUrl || token !== state.editToken) return;
  state.editFilmstripURL = dataUrl;
  paintFilmstrip($("#editFilmstrip"), dataUrl);
}

function waitEditMetadata(v) {
  if (Number.isFinite(v.duration) && v.duration > 0) return Promise.resolve();
  return new Promise((resolve) => {
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      v.removeEventListener("loadedmetadata", finish);
      v.removeEventListener("error", finish);
      resolve();
    };
    const timer = setTimeout(finish, 6000);
    v.addEventListener("loadedmetadata", finish);
    v.addEventListener("error", finish);
  });
}

async function openRecordingEditor(rec) {
  if (!rec || rec.recording) return;
  // One modal at a time: the editor has its own scrub video and seek queue.
  if ($("#playerModal").classList.contains("open")) closeRecordingPlayer();
  state.editResult = null;  // so cancelEditSave() restores the "Cancel" label
  const token = cancelEditSave();  // invalidate any earlier metadata load / poll
  state.editRec = rec;
  state.editMeta = null;
  state.editSeekQueue = Promise.resolve();
  state.editFilmstripURL = null;
  state.editDrag = null;
  state.editSeeking = false;
  state.editScrubbing = false;
  state.editPreviewing = false;
  state.editLastHoverTime = -1;
  cancelAnimationFrame(state.editRAF);
  state.editRAF = 0;

  const v = $("#editVideo"), sv = $("#editScrubVideo");
  const url = recordingUrl(rec);
  v.pause(); sv.pause();
  v.src = url;
  sv.src = url;
  clearFilmstrip($("#editFilmstrip"));
  $("#editTooltip").classList.remove("show");
  $("#editTitle").textContent = rec.name;
  $("#editSubtitle").textContent = `${fmtBytes(rec.size)} · ${new Date((rec.mtime || 0) * 1000).toLocaleString()}`;
  $("#editName").value = clipStem(rec.name);
  $("#editMode").value = "precise";
  $("#editStart").value = "0";
  $("#editEnd").value = "0";
  $("#editLoop").checked = true;
  $("#editOpenResult").hidden = true;
  const modal = $("#editorModal");
  state.modalReturnFocus = document.activeElement;
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  setModalInert(true);
  $("#editPlayToggle").focus();
  updateEditPlayToggle();
  updateEditSelection();
  $("#editMetaInfo").textContent = "Loading metadata…";
  buildEditFilmstrip(token);

  try {
    const meta = await api(`/api/recordings/metadata?path=${encodeURIComponent(rec.path)}`);
    if (token === state.editToken) state.editMeta = meta;
  } catch (_) {}
  if (token !== state.editToken) return;
  await waitEditMetadata(v);
  if (token !== state.editToken) return;
  const dur = editDuration();
  if (!dur) {
    updateEditSelection();
    $("#editMetaInfo").textContent = "Metadata unavailable, so saving is disabled";
    editSeek(0, true);
    return;
  }
  $("#editEnd").value = formatEditTime(dur);
  updateEditSelection(true);
  cancelAnimationFrame(state.editRAF);
  state.editRAF = 0;
  ensureEditLoop();
}

function showEditProgress(p, msg, done = false) {
  const wrap = $("#editProgressWrap");
  wrap.hidden = false;
  $("#editProgressBar").style.width = `${Math.max(0, Math.min(100, Number(p) || 0))}%`;
  $("#editProgressBarTrack").classList.toggle("done", !!done);
  $("#editProgressText").textContent = msg || `${Math.round(Number(p) || 0)}%`;
}
function hideEditProgress() {
  $("#editProgressWrap").hidden = true;
  $("#editProgressBar").style.width = "0%";
  $("#editProgressBarTrack").classList.remove("done");
}
function setEditBusy(busy) {
  state.editBusy = !!busy;
  $("#editorModal").classList.toggle("busy", state.editBusy);
  [
    "editStart", "editEnd", "editMarkIn", "editMarkOut", "editPreview", "editReset",
    "editLoop", "editName", "editMode", "editHandleStart", "editHandleEnd", "editTimeline",
  ].forEach((id) => {
    const el = document.getElementById(id);
    if (el) el.disabled = state.editBusy;
  });
  $("#editSave").disabled = state.editBusy || !editDuration() || !!state.editResult;
  $("#editCancel").textContent = state.editResult ? "Done" : (state.editBusy ? "Stop" : "Cancel");
}
function cancelEditSave() {
  const token = ++state.editToken;  // stops any in-flight poll / filmstrip
  clearTimeout(state.editPollTimer);
  state.editPollTimer = 0;
  setEditBusy(false);
  hideEditProgress();
  return token;
}
function closeRecordingEditor() {
  if (!$("#editorModal").classList.contains("open")) return;
  cancelEditSave();
  cancelAnimationFrame(state.editRAF);
  state.editRAF = 0;
  const v = $("#editVideo"), sv = $("#editScrubVideo");
  v.pause(); v.removeAttribute("src"); v.load();
  sv.pause(); sv.removeAttribute("src"); sv.load();
  clearFilmstrip($("#editFilmstrip"));
  $("#editTooltip").classList.remove("show");
  $("#editOpenResult").hidden = true;
  $("#editorModal").classList.remove("open");
  $("#editorModal").setAttribute("aria-hidden", "true");
  setModalInert(false);
  if (state.modalReturnFocus?.isConnected) state.modalReturnFocus.focus();
  state.modalReturnFocus = null;
  state.editMeta = null;
  state.editRec = null;
  state.editResult = null;
  state.editFilmstripURL = null;
  state.editDrag = null;
  state.editSeeking = false;
  state.editScrubbing = false;
  state.editPreviewing = false;
  state.editLastHoverTime = -1;
  state.editSeekQueue = Promise.resolve();
  state.editBusy = false;
}

function openEditorResult() {
  const result = state.editResult;
  if (!result) return;
  // Prefer the refreshed list entry so the player shows real size/time.
  const rec = state.recordings.find((r) => r.path === result.path)
    || { path: result.path, name: result.name, size: 0, mtime: Date.now() / 1000 };
  closeRecordingEditor();
  openRecordingPlayer(rec);
}

function pollEditJob(jobId, token) {
  return new Promise((resolve, reject) => {
    // Backend TrimTimeout is 2h; keep the UI polling past it with queue margin.
    const deadline = Date.now() + 125 * 60 * 1000;
    let failures = 0;
    const finish = (fn, value) => {
      clearTimeout(state.editPollTimer);
      state.editPollTimer = 0;
      fn(value);
    };
    const tick = async () => {
      if (token !== state.editToken) { finish(reject, new Error("cancelled")); return; }
      if (Date.now() > deadline) { finish(reject, new Error("Trim timed out. Check Activity")); return; }
      try {
        const data = await api(`/api/video/job?id=${encodeURIComponent(jobId)}`);
        if (token !== state.editToken) { finish(reject, new Error("cancelled")); return; }
        failures = 0;
        const job = data.job || {};
        const progress = Math.max(0, Math.min(100, Number(job.progress) || 0));
        const msg = job.message || (job.status === "running" ? "Trimming…" : "Queued…");
        showEditProgress(progress, msg);
        if (job.status === "done") {
          showEditProgress(100, `Saved · ${fmtClock(job.duration || 0, true)}`, true);
          finish(resolve, data);
          return;
        }
        if (job.status === "error") { finish(reject, new Error(job.error || "Trim failed")); return; }
      } catch (e) {
        if (token !== state.editToken) { finish(reject, new Error("cancelled")); return; }
        if (++failures >= 5) { finish(reject, e); return; }
        showEditProgress(0, `Connection issue (${e.message}). Retrying…`);
      }
      state.editPollTimer = setTimeout(tick, 350);
    };
    tick();
  });
}

// A trim submitted while the bounded job pool is saturated returns 202 with a
// pollable heavy-job token instead of an immediate trim job id.  Wait for the
// job to be published so the normal progress poller can take over.
function waitForHeavyJob(heavyToken, editToken) {
  return new Promise((resolve, reject) => {
    // Server waits up to 30s for a heavy slot before reporting an error.
    const deadline = Date.now() + 45 * 1000;
    const tick = async () => {
      if (editToken !== state.editToken) { reject(new Error("cancelled")); return; }
      if (Date.now() > deadline) { reject(new Error("Trim is still queued. Check Activity")); return; }
      try {
        const data = await api(`/api/heavy-job?id=${encodeURIComponent(heavyToken)}`);
        // Cancellation/close/supersede can happen while this request is in
        // flight. Re-check before applying ANY result, rejection or UI update.
        if (editToken !== state.editToken) { reject(new Error("cancelled")); return; }
        const job = data?.job || {};
        if (job.job?.id) { resolve(job.job.id); return; }
        if (job.status === "error") { reject(new Error(job.error || "Trim failed")); return; }
        showEditProgress(0, "Queued, waiting for a trim slot…");
      } catch (e) {
        if (editToken !== state.editToken) { reject(new Error("cancelled")); return; }
        // Transient poll failure: keep waiting until the deadline.
      }
      if (editToken !== state.editToken) { reject(new Error("cancelled")); return; }
      setTimeout(tick, 350);
    };
    tick();
  });
}

/* Optimize endpoints answer 202 with a heavy-job token; the remux runs in
   the background and the job snapshot carries the real outcome. A finished
   job can still report ok:false (ffmpeg failed), so success requires a
   done status with ok not false. */
async function pollOptimizeJob(token) {
  // OptimizeTimeout is 30m plus up to 30s of heavy-slot queue time.
  const deadline = Date.now() + 35 * 60 * 1000;
  let failures = 0;
  for (;;) {
    if (Date.now() > deadline) throw new Error("Optimize timed out. Check Activity");
    let job;
    try {
      const data = await api(`/api/heavy-job?id=${encodeURIComponent(token)}`);
      failures = 0;
      job = data?.job || {};
    } catch (e) {
      if (++failures >= 5) throw e;
      await new Promise((r) => setTimeout(r, 1000));
      continue;
    }
    if (job.status === "done") {
      if (job.ok === false) throw new Error(job.error || "Optimize failed");
      return job;
    }
    if (job.status === "error") throw new Error(job.error || "Optimize failed");
    await new Promise((r) => setTimeout(r, 1000));
  }
}

async function saveEdit() {
  if (state.editBusy || !state.editRec) return;
  const dur = editDuration();
  if (!dur) { toast("Metadata unavailable, so saving is disabled", "error"); return; }
  const { s, e } = editBounds(true);
  if (e - s < EDIT_MIN_LEN) { toast("Select a longer range first", "error"); return; }
  const rec = state.editRec;
  const name = $("#editName").value.trim();
  const mode = $("#editMode").value === "fast" ? "fast" : "precise";
  const token = cancelEditSave();
  editPause();
  state.editPreviewing = false;
  setEditBusy(true);
  showEditProgress(0, "Starting trim…");

  try {
    const res = await api("/api/video/trim", {
      method: "POST",
      body: JSON.stringify({ path: rec.path, start: s, end: e, name, mode }),
    });
    if (token !== state.editToken) return;
    let jobId = res?.job?.id;
    if (!jobId && res?.status === "queued" && res?.token) {
      showEditProgress(0, "Queued, waiting for a trim slot…");
      jobId = await waitForHeavyJob(res.token, token);
      if (token !== state.editToken) return;
    }
    if (!jobId) throw new Error("Trim job was not created");
    const done = await pollEditJob(jobId, token);
    if (token !== state.editToken) return;
    const job = done.job || res.job || {};
    state.editResult = {
      path: done.path || job.output_path || res.path,
      name: done.name || job.output_name || res.name || "trimmed clip",
      duration: Number(job.duration) || (e - s),
    };
    setEditBusy(false);
    $("#editOpenResult").hidden = false;
    playCue("saved");
    $("#editSave").disabled = true;
    $("#editCancel").textContent = "Done";
    toast(`Saved ${state.editResult.name} · ${fmtClock(state.editResult.duration, true)}`, "success");
    loadRecordings();  // SSE also refreshes other open tabs
  } catch (err) {
    if (token !== state.editToken) return;  // closed or superseded — poll already stopped
    state.editResult = null;
    setEditBusy(false);
    hideEditProgress();
    toast(err.message || "Trim failed", "error");
  }
}

async function onEditHover(ev) {
  if (!$("#editorModal").classList.contains("open") || state.editBusy) return;
  const dur = editDuration();
  if (!dur) return;
  const t = editFraction(ev) * dur;
  const tip = $("#editTooltip");
  const rect = $("#editTimeline").getBoundingClientRect();
  tip.classList.add("show");
  tip.style.left = `${Math.max(0, Math.min(rect.width - 196, ev.clientX - rect.left - 96))}px`;
  $("#editTooltipTime").textContent = fmtClock(t, true);
  if (Math.abs(t - state.editLastHoverTime) < 0.5 / editFps()) return;
  state.editLastHoverTime = t;
  if (state.editSeeking) return;
  state.editSeeking = true;
  try {
    await queueEditSeek($("#editScrubVideo"), t);
    if (!$("#editorModal").classList.contains("open")) return;
    drawFrame($("#editTooltipCanvas").getContext("2d"), $("#editScrubVideo"), 0, 0, 192, 108);
  } finally {
    state.editSeeking = false;
  }
}

function applyEditDrag(ev) {
  const drag = state.editDrag;
  const dur = editDuration();
  if (!drag || !dur) return;
  const t = Math.max(0, Math.min(dur, editFraction(ev) * dur));
  if (drag.type === "seek") { editSeek(t); return; }
  const snapped = Math.round(t * editFps()) / editFps();
  const { s, e } = editBounds();
  if (drag.type === "start") {
    $("#editStart").value = formatEditTime(Math.min(snapped, Math.max(0, e - EDIT_MIN_LEN)));
  } else {
    $("#editEnd").value = formatEditTime(Math.max(snapped, Math.min(dur, s + EDIT_MIN_LEN)));
  }
  updateEditSelection();
}

function initVideoEditor() {
  const modal = $("#editorModal");
  if (!modal) return;
  $$("[data-close-editor]").forEach((el) => el.addEventListener("click", closeRecordingEditor));
  $("#editPlayToggle").addEventListener("click", editTogglePlay);
  $("#editJumpStart").addEventListener("click", () => { editPause(); editSeek(0, true); });
  $("#editJumpEnd").addEventListener("click", () => { editPause(); editSeek(editDuration(), true); });
  $("#editStepBack").addEventListener("click", () => editStepFrames(-1));
  $("#editStepFwd").addEventListener("click", () => editStepFrames(1));
  $("#editMarkIn").addEventListener("click", editMarkIn);
  $("#editMarkOut").addEventListener("click", editMarkOut);
  $("#editPreview").addEventListener("click", editPreviewSelection);
  $("#editReset").addEventListener("click", editReset);
  ["editStart", "editEnd"].forEach((id) => {
    const el = $("#" + id);
    el.addEventListener("input", () => updateEditSelection(false));
    el.addEventListener("change", () => updateEditSelection(true));
  });
  $("#editSave").addEventListener("click", saveEdit);
  $("#editOpenResult").addEventListener("click", openEditorResult);
  $("#editCancel").addEventListener("click", () => {
    if (state.editBusy) { cancelEditSave(); toast("Stopped waiting. The trim may still finish in the background", "info"); }
    else closeRecordingEditor();
  });
  ["timeupdate", "seeked", "loadedmetadata", "play", "pause"].forEach((evt) =>
    $("#editVideo").addEventListener(evt, () => {
      if (!modal.classList.contains("open")) return;
      updateEditReadout();
      updateEditPlayToggle();
      ensureEditLoop();
    })
  );

  const timeline = $("#editTimeline");
  timeline.addEventListener("pointerdown", (ev) => {
    if (!modal.classList.contains("open") || state.editBusy || !editDuration()) return;
    if (ev.button !== undefined && ev.button !== 0) return;
    state.editDrag = { type: "seek" };
    editPause();
    editSeek(editFraction(ev) * editDuration());
    $("#editTooltip").classList.remove("show");
    ev.preventDefault();
  });
  timeline.addEventListener("pointermove", (ev) => {
    if (state.editDrag || state.editBusy) return;
    onEditHover(ev);
  });
  timeline.addEventListener("pointerleave", () => {
    $("#editTooltip").classList.remove("show");
    state.editLastHoverTime = -1;
  });
  ["editHandleStart", "editHandleEnd"].forEach((id) => {
    $(`#${id}`).addEventListener("pointerdown", (ev) => {
      if (state.editBusy || !editDuration()) return;
      ev.preventDefault();
      ev.stopPropagation();  // don't start a seek drag from the timeline
      state.editDrag = { type: id === "editHandleStart" ? "start" : "end" };
      editPause();
      $("#editTooltip").classList.remove("show");
    });
  });
  window.addEventListener("pointermove", (ev) => {
    if (modal.classList.contains("open") && state.editDrag) applyEditDrag(ev);
  });
  window.addEventListener("pointerup", () => {
    if (!state.editDrag) return;
    state.editDrag = null;
    if (modal.classList.contains("open")) updateEditSelection(true);
  });

  document.addEventListener("keydown", (ev) => {
    if (!modal.classList.contains("open")) return;
    if (ev.key === "Escape") {
      ev.preventDefault(); ev.stopPropagation();
      if (state.editBusy) { cancelEditSave(); toast("Stopped waiting. The trim may still finish in the background", "info"); }
      else closeRecordingEditor();
      return;
    }
    // Let a focused button keep its native Space/Enter activation. Transport
    // and trim-handle controls are the explicit exceptions.
    const target = ev.target;
    if (/^(INPUT|TEXTAREA|SELECT|BUTTON)$/.test(target?.tagName || "") || target?.isContentEditable) {
      if (target?.id !== "editPlayToggle") return;
    }
    if (target?.getAttribute?.("role") === "button" && target?.id !== "editPlayToggle") return;
    if (ev.ctrlKey || ev.metaKey || ev.altKey || state.editBusy) return;
    const key = ev.key.toLowerCase();
    if (ev.key === " ") { ev.preventDefault(); ev.stopPropagation(); editTogglePlay(); }
    else if (ev.key === "ArrowLeft" || ev.key === "ArrowRight") {
      const id = ev.target?.id;
      if (id === "editHandleStart" || id === "editHandleEnd") {
        // Focused trim handle owns the arrow keys; Shift moves in 10-frame steps.
        ev.preventDefault(); ev.stopPropagation();
        const isStart = id === "editHandleStart";
        const step = (ev.shiftKey ? 10 : 1) / editFps();
        const { s, e, dur } = editBounds();
        const current = isStart ? s : e;
        const rawNext = current + (ev.key === "ArrowLeft" ? -step : step);
        let next;
        if (isStart) {
          next = Math.max(0, Math.min(e - EDIT_MIN_LEN, rawNext));
        } else {
          next = Math.max(s + EDIT_MIN_LEN, Math.min(dur, rawNext));
        }
        $(isStart ? "#editStart" : "#editEnd").value = formatEditTime(next);
        updateEditSelection(true);
      } else {
        ev.preventDefault(); ev.stopPropagation();
        editStepFrames(ev.key === "ArrowLeft" ? -1 : 1);
      }
    }
    else if (ev.key === "Home") { ev.preventDefault(); ev.stopPropagation(); editPause(); editSeek(0, true); }
    else if (ev.key === "End") { ev.preventDefault(); ev.stopPropagation(); editPause(); editSeek(editDuration(), true); }
    else if (key === "i") { ev.preventDefault(); ev.stopPropagation(); editMarkIn(); }
    else if (key === "o") { ev.preventDefault(); ev.stopPropagation(); editMarkOut(); }
  }, true);
}

/* ------------------------------------------------------------------- stats */
let sparkId = 0;
function sparkline(samples) {
  if (!samples || samples.length < 2) return null;
  const gid = `spark-${++sparkId}`;  // duplicate gradient ids break url(#id)
  const vals = samples.map((s) => Number(s[1]) || 0);
  const max = Math.max(...vals, 1);
  const min = Math.min(...vals, 0);
  const W = 280, H = 64, pad = 2;
  const span = Math.max(1, max - min);
  const pts = vals.map((v, i) => {
    const x = pad + (i / (vals.length - 1)) * (W - pad * 2);
    const y = H - pad - ((v - min) / span) * (H - pad * 2);
    return [x, y];
  });
  const line = pts.map((p) => `${p[0].toFixed(1)},${p[1].toFixed(1)}`).join(" ");
  const area = `${pad},${H} ${line} ${W - pad},${H}`;
  return `<svg viewBox="0 0 ${W} ${H}" preserveAspectRatio="none">
    <defs><linearGradient id="${gid}" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="var(--accent)"/><stop offset="1" stop-color="var(--accent)" stop-opacity="0"/>
    </linearGradient></defs>
    <polygon points="${area}" fill="url(#${gid})" stroke="none" opacity=".28"/>
    <polyline points="${line}" fill="none" stroke="var(--accent)" stroke-width="1.6" vector-effect="non-scaling-stroke"/>
  </svg>`;
}

function renderComparison(per) {
  const wrap = $("#compareChart");
  if (!wrap) return;
  const names = Object.keys(per).sort(
    (a, b) => (per[b].peak_viewers || 0) - (per[a].peak_viewers || 0)
  );
  wrap.innerHTML = "";
  if (!names.length) {
    wrap.innerHTML = '<div class="chart-empty">No comparison data yet.</div>';
    return;
  }
  const max = Math.max(1, ...names.map((n) => per[n].peak_viewers || 0));
  names.forEach((name) => {
    const d = per[name];
    const peak = d.peak_viewers || 0;
    const last = d.last_viewers || 0;
    const pct = (v) => `${Math.max(0, Math.min(100, (v / max) * 100))}%`;
    const row = document.createElement("div");
    row.className = "compare-row";
    row.innerHTML = `
      <span class="compare-name" title="@${esc(name)}">@${esc(name)}</span>
      <div class="compare-bars">
        <div class="compare-bar peak"><i style="width:${pct(peak)}"></i></div>
        <div class="compare-bar last"><i style="width:${pct(last)}"></i></div>
      </div>
      <span class="compare-val"><b>${fmtNum(peak)}</b> peak · <b>${fmtNum(last)}</b> last<br/><small>${fmtHours(d.seconds || 0)} recorded</small></span>`;
    wrap.appendChild(row);
  });
}

function renderSessionTimeline() {
  const wrap = $("#sessionTimeline");
  if (!wrap) return;
  const sessions = (state.stats.sessions_log || []).slice();
  $("#sessionStat").textContent = `${sessions.length} most recent session${sessions.length === 1 ? "" : "s"}`;
  wrap.innerHTML = "";
  if (!sessions.length) {
    wrap.innerHTML = '<div class="chart-empty">No finished recordings yet.</div>';
    return;
  }
  // Longest first, newest first on ties. Every bar starts at zero so its
  // length can be read directly against the scale below the header.
  sessions.sort((a, b) =>
    (Number(b.seconds) || 0) - (Number(a.seconds) || 0) ||
    (Number(b.start) || 0) - (Number(a.start) || 0));
  const max = Math.max(1, ...sessions.map((s) => Number(s.seconds) || 0));
  const axis = document.createElement("div");
  axis.className = "timeline-row timeline-axis";
  axis.innerHTML = `
    <span class="timeline-label">Account</span>
    <span class="timeline-when">Started</span>
    <div class="timeline-scale"><span>0</span><span>${fmtDur(max)}</span></div>
    <span class="timeline-meta">Length</span>`;
  wrap.appendChild(axis);
  sessions.forEach((s) => {
    const seconds = Number(s.seconds) || 0;
    const width = Math.max(1, (seconds / max) * 100);
    const started = fmtWhen(s.start);
    const ended = fmtWhen(s.end);
    const tip = `@${s.username || "?"} · ${fmtDur(seconds)}\n${started} → ${ended}\n${s.status || "finished"}`;
    const row = document.createElement("div");
    row.className = "timeline-row";
    row.innerHTML = `
      <span class="timeline-label" title="@${esc(s.username || "")}">@${esc(s.username || "?")}</span>
      <span class="timeline-when" title="${esc(new Date((s.start || 0) * 1000).toLocaleString())}">${esc(started)}</span>
      <div class="timeline-track" title="${esc(tip)}">
        <i class="${s.status === "error" ? "error" : ""}" style="width:${width}%"></i>
      </div>
      <span class="timeline-meta">${fmtDur(seconds)}</span>`;
    wrap.appendChild(row);
  });
}

async function loadRequestStats() {
  const token = ++state.requestStatsToken;
  try {
    const data = await api("/api/request-stats");
    if (token !== state.requestStatsToken) return;
    const counts = data.counts || {};
    const grid = $("#requestGrid");
    if (!grid) return;
    const cells = [
      ["Full checks", data.full_checks || 0, ""],
      ["Skipped by gate", data.skipped_checks || 0, ""],
      ["room/info", counts.room_info || 0, ""],
      ["Batch gate calls", counts.check_alive_batch || 0, ""],
      ["Room lookups", (counts.room_lookup_tiktok || 0) + (counts.room_lookup_legacy || 0) + (counts.room_lookup_page || 0), ""],
      ["CDN probes", counts.cdn_probe || 0, ""],
      ["tikrec calls", counts.tikrec || 0, ""],
      ["Rate-limit hits", data.rate_limit_hits || 0, ""],
      ["p95 latency (ms)", Math.round(data.p95_latency_ms || 0), ""],
      ["Adaptive factor", data.adaptive_factor ?? 1, ""],
      ["Outcomes tracked", data.outcome_count || 0, ""],
    ];
    grid.innerHTML = cells
      .map(([label, value, cls]) => `<div class="request-cell ${cls}"><span>${esc(label)}</span><strong>${fmtNum(value)}</strong></div>`)
      .join("");
    $("#requestInfo").textContent = data.estimated_saved
      ? "Saved = checks skipped by the gate, not work performed"
      : "Counters are zero. Run a few checks";
  } catch (e) { if (token === state.requestStatsToken) toast(e.message, "error"); }
}

function renderStats() {
  const per = state.stats.per_account || {};
  const names = Object.keys(per);
  const totalSec = state.stats.total_seconds || 0;
  $("#statHours").textContent = fmtHours(totalSec);
  $("#statSessions").textContent = fmtNum(state.stats.total_sessions || 0);
  $("#statPeak").textContent = fmtNum(state.stats.peak_viewers || 0);
  $("#statAccounts").textContent = fmtNum(state.accounts.length);
  const storage = state.storageBytes ?? state.recordings.reduce((s, r) => s + (r.size || 0), 0);
  $("#statStorage").textContent = fmtBytes(storage);
  renderComparison(per);
  renderSessionTimeline();

  const wrap = $("#charts");
  wrap.innerHTML = "";
  if (!names.length) {
    wrap.innerHTML = '<div class="chart-empty">No data yet. Check a live account to start sampling viewers.</div>';
    return;
  }
  names.forEach((name) => {
    const d = per[name];
    const samples = d.samples || [];
    const last = d.last_viewers || (samples.length ? samples[samples.length - 1][1] : 0);
    const chart = sparkline(samples);
    const el = document.createElement("div");
    el.className = "chart";
    el.innerHTML = `
      <div class="chart-head">
        <span class="chart-name">@${esc(name)}</span>
        <span class="chart-val">${fmtNum(last)} viewers · peak ${fmtNum(d.peak_viewers || 0)} · ${fmtHours(d.seconds || 0)}</span>
      </div>
      ${chart || '<div class="chart-empty">not enough samples</div>'}`;
    wrap.appendChild(el);
  });
}

/* ------------------------------------------------------------------ logs */
function fmtLastChecked(ts) {
  const value = Number(ts) || 0;
  if (!value) return "never";
  const seconds = Math.max(0, Math.floor(Date.now() / 1000 - value));
  if (seconds < 5) return "just now";
  if (seconds < 60) return `${seconds}s ago`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  return `${Math.floor(hours / 24)}d ago`;
}

function refreshLastChecked() {
  if (state.page !== "accounts") return;
  $$(".acc-checked").forEach((el) => {
    el.textContent = fmtLastChecked(el.dataset.checked);
  });
}

function clockTime(ts) {
  try {
    return new Date((ts || 0) * 1000).toLocaleTimeString([], {
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  } catch (_) {
    return "—";
  }
}

function renderLogs() {
  const wrap = $("#logList");
  if (!wrap) return;
  // Remember whether the user was at the bottom before replacing innerHTML;
  // otherwise one new log yanks them away from whatever they were reading.
  const atBottom = wrap.scrollHeight - wrap.scrollTop - wrap.clientHeight < 30;
  const logs = state.logs || [];
  const shown = Math.min(logs.length, 400);
  $("#logCount").textContent = logs.length > shown
    ? `${shown} of ${logs.length} events (newest)`
    : `${logs.length} event${logs.length === 1 ? "" : "s"}`;
  renderTopbarContext();
  if (!logs.length) {
    wrap.innerHTML = '<div class="empty-mini">No activity yet. Checks, recordings and errors show up here.</div>';
    return;
  }
  wrap.innerHTML = logs
    .slice(-400)
    .map((log) => {
      const level = String(log.level || "info").toLowerCase();
      return `<div class="log-row ${esc(level)}">
        <span class="log-time">${clockTime(log.ts)}</span>
        <span class="log-level">${esc(level.toUpperCase())}</span>
        <span class="log-msg">${esc(log.message)}</span>
      </div>`;
    })
    .join("");
  if (atBottom) wrap.scrollTop = wrap.scrollHeight;
}

/* ---------------------------------------------------------------- settings */
/* Window material is an opt-in addition: the original flat theme stays
   the default and exactly one material stylesheet (Liquid Glass or Mica)
   is attached, only while that material is selected. The dataset flags
   also gate the material scripts (glass.js pointer tracking stays inert
   unless dataset.glass is "on"). */
const WINDOW_MATERIAL_CSS = { liquid_glass: "/glass.css", mica: "/mica.css" };

function materialFromSettings(s) {
  const m = s && s.window_material;
  if (m === "liquid_glass" || m === "mica" || m === "flat") return m;
  return s && s.liquid_glass ? "liquid_glass" : "flat";
}

const LIGHT_THEMES = new Set(["light", "paper", "fog", "latte"]);

function applyTheme(theme) {
  document.body.dataset.theme = LIGHT_THEMES.has(theme) ? "light" : "dark";
  document.body.dataset.palette = theme;
}

function applyWindowMaterial(material) {
  // The window only shows Windows' own Mica once Mica is the saved choice;
  // a preview, and anything before Windows 11 22H2, uses the drawn version.
  document.body.dataset.micaNative =
    state.nativeMica && material === "mica" && materialFromSettings(state.settings) === "mica" ? "on" : "off";
  document.body.dataset.glass = material === "liquid_glass" ? "on" : "off";
  document.body.dataset.mica = material === "mica" ? "on" : "off";
  let link = document.getElementById("windowMaterialCss");
  const href = WINDOW_MATERIAL_CSS[material] || null;
  if (!href) {
    if (link) link.remove();
    return;
  }
  if (!link) {
    link = document.createElement("link");
    link.id = "windowMaterialCss";
    link.rel = "stylesheet";
    document.head.appendChild(link);
  }
  if (link.getAttribute("href") !== href) link.setAttribute("href", href);
}

function renderDiscordStatus() {
  const el = $("#discordStatus");
  if (!el) return;
  const d = state.discord || {};
  if (!d.enabled) { el.textContent = ""; return; }
  if (d.state === "connected") el.textContent = "Connected to Discord.";
  else if (d.state === "invalid") el.textContent = "Discord rejected that Application ID. Check the ID above.";
  else if (d.state === "no-id") el.textContent = "This build has no Discord app configured. Paste an Application ID above to turn on the status.";
  else el.textContent = "Waiting for Discord. The status connects automatically when Discord is running.";
}

function fillSettings() {
  const s = state.settings || {};
  $("#setOutput").value = s.output_dir || "";
  $("#setFilename").value = s.filename_template || DEFAULT_FILENAME_TEMPLATE;
  renderFilenamePreview();
  $("#setFfmpeg").value = s.ffmpeg_path || "ffmpeg";
  $("#setFfmpeg").disabled = !!state.remote;
  $("#setBitrate").value = s.bitrate || "";
  $("#setEncoder").value = s.encoder || "auto";
  $("#setAutoRecord").checked = !!s.auto_record;
  $("#setNotifyAllLive").checked = !!s.notify_all_live;
  $("#setPoll").value = s.poll_interval ?? 90;
  $("#setMax").value = s.max_concurrent ?? 9;
  $("#setCheckConc").value = s.check_concurrency ?? 3;
  $("#setGridMax").value = s.grid_max_tiles ?? 16;
  $("#setRateSaver").checked = s.rate_saver !== false;
  $("#setOfflineBackoff").value = s.offline_backoff_max ?? 900;
  loadPhoneAccess();
  $("#setUseTikrec").checked = s.use_tikrec !== false;
  $("#setProxy").value = s.proxy || "";
  $("#setWebhook").value = s.webhook_url || "";
  // Keep a key that is typed but not verified yet; read-only means it was saved.
  const eulerKey = $("#setEulerKey");
  if (s.euler_api_key || eulerKey.readOnly) eulerKey.value = s.euler_api_key || "";
  renderEulerKey();
  $("#setDiscordPresence").checked = !!s.discord_presence;
  $("#setDiscordClientId").value = s.discord_client_id || "";
  renderDiscordStatus();
  $("#setNotifyLive").checked = s.notify_on_live !== false;
  $("#setNotifyStart").checked = !!s.notify_on_start;
  $("#setNotifyFinish").checked = s.notify_on_finish !== false;
  $("#setNotifyError").checked = s.notify_on_error !== false;
  $("#setNotifySound").checked = s.notify_sound !== false;
  $("#setDuration").value = Math.round((s.max_recording_seconds || 0) / 60);
  $("#setMinFree").value = s.min_free_gb ?? 5;
  $("#setRetention").value = s.retention_days ?? 0;
  // Human-like requests (graceful defaults when a key is absent).
  $("#setFingerprintProfile").value = s.fingerprint_profile || "chrome136";
  $("#setLocale").value = s.locale || "en-US";
  $("#setHttp2").checked = s.http2_enabled !== false;
  $("#setTlsVersion").value = s.tls_version || "auto";
  $("#setTimeoutS").value = s.request_timeout_s ?? 15;
  $("#setMinGapMs").value = s.min_request_gap_ms ?? 500;
  $("#setGapJitterMs").value = s.gap_jitter_ms ?? 700;
  $("#setJitterProfile").value = s.jitter_profile || "lognormal";
  $("#setJitterCv").value = s.jitter_cv ?? 0.35;
  $("#setJitterMinS").value = s.jitter_min_s ?? 3;
  $("#setJitterMaxS").value = s.jitter_max_s ?? 25;
  $("#setPhaseSpread").checked = s.phase_spread !== false;
  $("#setSchedulerTick").value = s.scheduler_tick_s ?? 10;
  $("#setRespectRetryAfter").checked = s.respect_retry_after !== false;
  $("#setAdaptive").checked = s.adaptive_enabled !== false;
  $("#setMaxDetectDelay").value = s.max_detect_delay_s ?? 120;
  $("#setHumanWindow").checked = !!s.human_window_enabled;
  $("#setUpdateCheck").checked = s.update_check_enabled !== false;
  $("#setTelemetry").checked = s.telemetry_enabled !== false;
  const theme = s.theme || "dark";
  $("#setTheme").value = theme;
  $$("#themeGrid input").forEach((el) => { el.checked = el.value === theme; });
  applyTheme(theme);
  const windowMaterial = materialFromSettings(s);
  $("#setWindowMaterial").value = windowMaterial;
  applyWindowMaterial(windowMaterial);
  captureSettingsBaseline();
  updateSettingsDirty();
}

const DEFAULT_FILENAME_TEMPLATE = "{creator} - {date} {time}";
// Illustrative only; the server validates and renders the real name.
function renderFilenamePreview() {
  const now = new Date();
  const two = (n) => String(n).padStart(2, "0");
  const sample = {
    "{creator}": "creator",
    "{title}": "Live title",
    "{date}": `${now.getFullYear()}-${two(now.getMonth() + 1)}-${two(now.getDate())}`,
    "{time}": `${two(now.getHours())}-${two(now.getMinutes())}-${two(now.getSeconds())}`,
  };
  const template = $("#setFilename").value.trim() || DEFAULT_FILENAME_TEMPLATE;
  $("#filenamePreview").textContent = `Example: ${template.replace(/\{[a-z]+\}/g, (t) => sample[t] ?? t)}.mp4`;
}

function _numValue(id, fallback, lo, hi) {
  const raw = Number($(id).value);
  const n = Number.isFinite(raw) ? raw : fallback;
  return Math.max(lo, Math.min(hi, n));
}

let saveSettingsSeq = 0;
let saveSettingsAbort = null;
let saveSettingsBusy = false;
let settingsBaselineSnapshot = null;

function settingsFormSnapshot() {
  const out = {};
  $$("#page-settings input, #page-settings select, #page-settings textarea").forEach((el) => {
    if (!el.id || el.id === "settingsFilter" || el.id === "setPhoneAccess") return; // applies at once
    if (el.closest(".settings-savebar")) return;
    out[el.id] = el.type === "checkbox" ? (el.checked ? 1 : 0) : el.value;
  });
  return JSON.stringify(out);
}
function captureSettingsBaseline() {
  settingsBaselineSnapshot = settingsFormSnapshot();
}
function settingsIsDirty() {
  return settingsBaselineSnapshot !== null && settingsFormSnapshot() !== settingsBaselineSnapshot;
}
function updateSettingsDirty() {
  const dirty = settingsIsDirty();
  const status = $("#settingsDirty");
  if (status) status.textContent = dirty ? "Unsaved changes" : "";
  const discard = $("#discardSettings");
  if (discard) discard.disabled = !dirty;
  const save = $("#saveSettings");
  if (save && !saveSettingsBusy) save.disabled = !dirty;
  if (typeof renderTopbarContext === "function") renderTopbarContext();
  return dirty;
}

function renderEulerKey(error = "") {
  const saved = !!state.settings.euler_api_key;
  const input = $("#setEulerKey"), btn = $("#eulerKeyBtn"), status = $("#eulerKeyStatus");
  input.readOnly = saved;
  input.setAttribute("aria-invalid", String(!!error));
  btn.textContent = saved ? "Remove" : "Verify";
  btn.className = saved ? "btn btn-ghost danger-action" : "btn btn-primary";
  btn.disabled = !saved && !input.value.trim();
  $("#eulerKeyGet").hidden = saved;
  $("#eulerKeyCreators").hidden = !chatReady();
  $("#page-accounts").classList.toggle("chat-on", chatReady());
  status.className = `setting-status ${error ? "is-error" : chatReady() ? "is-ok" : "is-warn"}`;
  status.textContent = error || (!saved ? ""
    : chatReady() ? "Key verified"
      : "Key verified, but chat is off while a proxy is set.");
  loadEulerUsage();
}

let eulerUsageAt = 0;

// Euler allows about 10 of these reads a minute and each load makes two, so
// refresh every 5 minutes for the sidebar, or 30 seconds with the setting open.
async function loadEulerUsage() {
  const box = $("#eulerUsage"), quota = $("#engineQuota");
  if (!chatReady()) { box.hidden = quota.hidden = true; eulerUsageAt = 0; return; }
  if (document.hidden) return;
  const open = state.page === "settings" && $(".settings-tab.active")?.dataset.section === "integrations";
  if (Date.now() - eulerUsageAt < (open ? 30000 : 300000)) return;
  eulerUsageAt = Date.now();
  try {
    renderEulerUsage(await api("/api/euler-usage"));
    quota.hidden = !chatReady() || !quota.childElementCount;
  } catch (e) {
    const note = document.createElement("p");
    note.textContent = `Usage unavailable: ${e.message}`;
    box.replaceChildren(note);
  }
  box.hidden = !chatReady();
}

function usageLevel(q) {
  const share = (q.max - q.remaining) / q.max;
  return share >= 1 ? " is-full" : share >= 0.8 ? " is-high" : "";
}

function renderEulerUsage(usage) {
  const short = (n) => n < 10000 ? fmtNum(n) : new Intl.NumberFormat("en", { notation: "compact" }).format(n);
  $("#engineQuota").replaceChildren(...[["Chat lives", usage.rooms_day], ["Requests", usage.requests_day]]
    .filter(([, q]) => q?.max > 0).map(([label, q]) => {
      const used = Math.max(0, q.max - q.remaining);
      const gauge = document.createElement("span"), value = document.createElement("b"), num = document.createElement("strong");
      const bar = document.createElement("span"), fill = document.createElement("i");
      gauge.className = usageLevel(q).trim();
      num.textContent = short(used);
      value.append(num, `/ ${short(q.max)}`);
      bar.className = `usage-bar${usageLevel(q)}`;
      fill.style.width = `${Math.min(1, used / q.max) * 100}%`;
      bar.append(fill);
      gauge.append(label, value, bar);
      return gauge;
    }));
  const items = [
    ["Live rooms today", usage.rooms_day],
    ["Requests today", usage.requests_day],
    ["Requests this hour", usage.requests_hour],
  ].filter(([, q]) => q).map(([label, q]) => {
    const item = document.createElement("div");
    const value = document.createElement("strong");
    const used = Math.max(0, q.max - q.remaining);
    value.textContent = q.max > 0 ? `${fmtNum(used)} of ${fmtNum(q.max)}` : "No limit";
    item.append(label, value);
    if (q.max > 0) {
      const bar = document.createElement("div"), fill = document.createElement("i");
      const share = Math.min(1, used / q.max);
      bar.className = `usage-bar${usageLevel(q)}`;
      fill.style.width = `${share * 100}%`;
      bar.append(fill);
      item.append(bar);
    }
    return item;
  });
  const reset = usage.rooms_day?.reset_at && new Date(usage.rooms_day.reset_at);
  if (reset && !Number.isNaN(reset.getTime())) {
    const note = document.createElement("p");
    note.textContent = `Live rooms reset at ${reset.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}. Recording the same live again that day doesn't use another.`;
    items.push(note);
  }
  $("#eulerUsage").replaceChildren(...items);
}

async function submitEulerKey() {
  const input = $("#setEulerKey"), btn = $("#eulerKeyBtn");
  const key = state.settings.euler_api_key ? "" : input.value.trim();
  if (btn.disabled || (!key && !state.settings.euler_api_key)) return;
  btn.disabled = true;
  if (key) btn.textContent = "Checking…";
  let error = "";
  try {
    const res = await api("/api/euler-key", { method: "POST", body: JSON.stringify({ key }) });
    state.settings.euler_api_key = res.settings.euler_api_key;
    input.value = res.settings.euler_api_key;
    renderAccounts();
  } catch (e) { error = e.message; }
  btn.disabled = false;
  renderEulerKey(error);
}

async function saveSettings(savedMessage = "Settings saved") {
  // Guard against event objects leaking in from DOM handlers (click/change):
  // a PointerEvent/Event must never become the toast message or a setting value.
  if (typeof savedMessage !== "string") savedMessage = "Settings saved";
  const saveBtn = $("#saveSettings");
  if (saveSettingsBusy) return;
  saveSettingsBusy = true;
  const token = ++saveSettingsSeq;
  // Invalidate + abort an earlier retry/save. Only the newest response may
  // update shared settings or reset shared button state.
  if (saveSettingsAbort) {
    try { saveSettingsAbort.abort(); } catch (_) {}
  }
  const controller = new AbortController();
  saveSettingsAbort = controller;
  saveBtn.disabled = true;
  saveBtn.textContent = "Saving…";
  // Never await a permission prompt here: in WebView2 the native prompt can
  // open behind the window and block forever, leaving the button stuck on
  // "Saving…" even though nothing is actually being saved.
  const wantsNotifications = $("#setNotifyAllLive").checked;
  const jitterMin = _numValue("#setJitterMinS", 3, 0, 300);
  const payload = {
    output_dir: $("#setOutput").value.trim(),
    filename_template: $("#setFilename").value.trim(),
    ffmpeg_path: $("#setFfmpeg").value.trim() || "ffmpeg",
    bitrate: $("#setBitrate").value.trim(),
    encoder: $("#setEncoder").value,
    auto_record: $("#setAutoRecord").checked,
    notify_all_live: $("#setNotifyAllLive").checked,
    poll_interval: Math.max(65, Number($("#setPoll").value) || 90),
    max_concurrent: Math.max(1, Math.min(16, Number($("#setMax").value) || 9)),
    check_concurrency: Math.max(1, Math.min(8, Number($("#setCheckConc").value) || 3)),
    grid_max_tiles: Math.max(1, Math.min(36, Number($("#setGridMax").value) || 16)),
    rate_saver: $("#setRateSaver").checked,
    offline_backoff_max: Math.max(65, Math.min(7200, Number($("#setOfflineBackoff").value) || 900)),
    use_tikrec: $("#setUseTikrec").checked,
    proxy: ($("#setProxy").value || "").trim(),
    webhook_url: ($("#setWebhook").value || "").trim(),
    discord_presence: $("#setDiscordPresence").checked,
    discord_client_id: ($("#setDiscordClientId").value || "").trim(),
    notify_on_live: $("#setNotifyLive").checked,
    notify_on_start: $("#setNotifyStart").checked,
    notify_on_finish: $("#setNotifyFinish").checked,
    notify_on_error: $("#setNotifyError").checked,
    notify_sound: $("#setNotifySound").checked,
    max_recording_seconds: Math.max(0, Number($("#setDuration").value) || 0) * 60,
    min_free_gb: Math.max(0, Number($("#setMinFree").value) || 0),
    retention_days: Math.max(0, Number($("#setRetention").value) || 0),
    fingerprint_profile: $("#setFingerprintProfile").value || "chrome136",
    locale: ($("#setLocale").value || "en-US").trim() || "en-US",
    http2_enabled: $("#setHttp2").checked,
    tls_version: $("#setTlsVersion").value || "auto",
    request_timeout_s: _numValue("#setTimeoutS", 15, 1, 120),
    min_request_gap_ms: Math.round(_numValue("#setMinGapMs", 500, 0, 5000)),
    gap_jitter_ms: Math.round(_numValue("#setGapJitterMs", 700, 0, 5000)),
    jitter_profile: $("#setJitterProfile").value || "lognormal",
    jitter_cv: _numValue("#setJitterCv", 0.35, 0, 2),
    jitter_min_s: jitterMin,
    jitter_max_s: Math.max(jitterMin, _numValue("#setJitterMaxS", 25, 0, 3600)),
    phase_spread: $("#setPhaseSpread").checked,
    scheduler_tick_s: Math.round(_numValue("#setSchedulerTick", 10, 1, 120)),
    respect_retry_after: $("#setRespectRetryAfter").checked,
    adaptive_enabled: $("#setAdaptive").checked,
    max_detect_delay_s: _numValue("#setMaxDetectDelay", 120, 65, 600),
    human_window_enabled: $("#setHumanWindow").checked,
    update_check_enabled: $("#setUpdateCheck").checked,
    telemetry_enabled: $("#setTelemetry").checked,
    telemetry_endpoint: ((state.settings && state.settings.telemetry_endpoint) || ""),
    theme: $("#setTheme").value,
    window_material: $("#setWindowMaterial").value,
    liquid_glass: $("#setWindowMaterial").value === "liquid_glass",
  };
  // Safety net: never leave the button wedged on "Saving…" if a request hangs.
  const guard = setTimeout(() => {
    if (token !== saveSettingsSeq || !saveBtn.disabled) return;
    // Invalidate before releasing retry; abort the stale in-flight request so
    // a late response cannot overwrite a newer save.
    saveSettingsSeq += 1;
    saveSettingsBusy = false;
    if (saveSettingsAbort) {
      try { saveSettingsAbort.abort(); } catch (_) {}
      saveSettingsAbort = null;
    }
    saveBtn.disabled = false;
    saveBtn.textContent = "Save changes";
    toast("Saving took too long. Check Activity and try again.", "warn");
  }, 15000);
  try {
    const res = await api("/api/settings", {
      method: "PUT",
      body: JSON.stringify(payload),
      signal: controller.signal,
    });
    if (token !== saveSettingsSeq) return;
    state.settings = res.settings;
    refreshTelemetryStatus();
    fillSettings();  // show canonical (clamped) server-accepted values
    renderAccounts();
    $("#settingsDirty").textContent = "";
    toast(savedMessage, "success");
    // Ask for notification permission only after settings are saved, but only
    // for a still-current request; never block on a native prompt.
    if (wantsNotifications && "Notification" in window
        && Notification.permission === "default") {
      Promise.resolve(Notification.requestPermission()).catch(() => {});
    }
  } catch (e) {
    if (token !== saveSettingsSeq) return;
    toast(e.message, "error");
  } finally {
    clearTimeout(guard);
    saveSettingsBusy = false;
    if (token === saveSettingsSeq) {
      if (saveSettingsAbort === controller) saveSettingsAbort = null;
      saveBtn.textContent = "Save changes";
      updateSettingsDirty();
    }
  }
}

/* ----------------------------------------------------------------- engine */
// Rolling activity history for the sidebar bars: heights come from real
// signals (recording byte throughput + live viewer totals on each SSE
// tick), the CSS transition animates between samples. Idle settles low.
// Each bar is shaped off its sample (fixed EQ silhouette + a travelling
// wave scaled by the level) so steady load reads as a dancing row instead
// of eight bars flatlining at one height; idle stays low because the
// shaping scales with the level itself.
const engineHistory = [22, 30, 24, 34, 26, 30, 22, 28];
const engineBarShapes = [0.8, 1.08, 0.9, 1.14, 0.96, 1.1, 0.84, 1.02];
let engineLastBytes = null;
let engineTick = 0;

function renderEngine() {
  const live = state.accounts.filter((a) => a.live).length;
  const rec = state.accounts.filter((a) => isRecording(a)).length;
  $("#engineLabel").textContent = rec ? "Recording" : live ? "Watching live" : "Engine ready";
  $("#engineMeta").textContent = `${rec} recording · ${live} live`;
  $("#engineDot").className = "dot " + (rec ? "live" : live ? "ok" : "");
  $(".engine-card").classList.toggle("on", rec > 0 || live > 0);

  let bytes = 0;
  let viewers = 0;
  state.accounts.forEach((a) => {
    if (isRecording(a)) bytes += Number(a.bytes) || 0;
    else if (a.live) viewers += Number(a.viewers) || 0;
  });
  const delta = engineLastBytes == null ? 0 : Math.max(0, bytes - engineLastBytes);
  engineLastBytes = bytes;
  let level = 20;
  if (rec > 0 || live > 0) {
    level = Math.min(
      96,
      36 + rec * 14 + live * 5
        + Math.min(28, delta / 6000)
        + Math.min(14, viewers / 100),
    );
  }
  // Idle means idle everywhere at once: without snapping the rolling
  // history, each bar keeps a stale high sample until eight more engine
  // renders happen — which, once nothing is recording or live, can take
  // minutes of sparse account checks. The bars should calm down now.
  if (!rec && !live) engineHistory.fill(level);
  engineHistory.push(level);
  engineHistory.shift();
  engineTick += 1;
  $$(".engine-bars i").forEach((bar, i) => {
    const base = engineHistory[i] ?? 24;
    const wave = Math.sin(engineTick * 0.85 + i * 1.85) * 9
      + Math.sin(engineTick * 0.37 + i * 3.4) * 5;
    const shaped = base * (engineBarShapes[i] ?? 1) + wave * (base / 100);
    bar.style.height = `${Math.round(Math.max(10, Math.min(100, shaped)))}%`;
  });
  renderTopbarContext();
}

/* ------------------------------------------------------------------ render */
function updateNavBadges() {
  const n = state.accounts.length;
  const live = state.accounts.filter((a) => a.live).length;
  const badge = $("#navAccounts");
  if (badge) {
    badge.textContent = live ? `${live} live` : String(n);
    badge.classList.toggle("is-live", live > 0);
  }
  renderTopbarContext();
}

function renderAll() {
  renderHero();
  renderStrip();
  updateNavBadges();
  if (state.page === "accounts") renderAccounts();
  renderSessions();
  renderWatchlist();
  renderEngine();
  if (state.page === "stats") renderStats();
}

/* -------------------------------------------------------------------- SSE */
const SSE_RETRY_BASE_MS = 1000;
const SSE_RETRY_MAX_MS = 30000;
let es = null;
let sseReconnectTimer = 0;
let sseFailures = 0;
let sseConnectedOnce = false;
let sseGeneration = 0;
let sseResyncToken = 0;

function sseRetryDelay(n) {
  const exp = Math.min(SSE_RETRY_MAX_MS, SSE_RETRY_BASE_MS * Math.pow(1.7, Math.min(n, 10)));
  // Fast initial reconnect (~0.65–1s), then bounded full-ish jitter up to 30s.
  return Math.round(exp * (0.65 + 0.35 * Math.random()));
}

function setConnStatus(text, off) {
  const conn = $("#conn");
  if (conn) {
    conn.classList.toggle("off", off);
    conn.title = text;
    conn.setAttribute("aria-label", text);
  }
  const label = $("#connLabel");
  if (label) label.textContent = text;
}

// SSE is fire-and-forget: after a sleep, network blip or server restart, pull
// authoritative state so live/recording flags and settings cannot stay stale.
async function resyncState() {
  const token = ++sseResyncToken;
  const [accounts, settings] = await Promise.all([
    api("/api/accounts").catch(() => null),
    api("/api/settings").catch(() => null),
  ]);
  if (token !== sseResyncToken) return;
  if (accounts?.accounts) {
    handleEvent({ type: "accounts", accounts: accounts.accounts });
    // Rebuild the job map from account fields so a recording that ended or
    // started while disconnected is reflected in active sessions.
    const jobs = {};
    state.accounts.forEach((a) => {
      const status = a.job_status || (a.recording ? "recording" : "idle");
      if (status !== "idle") {
        jobs[userKey(a.username)] = {
          status, elapsed: a.elapsed, bytes_written: a.bytes,
        };
      }
    });
    state.jobs = jobs;
    renderSessions();
    syncUpdateRecordingWarning();
  }
  if (settings?.settings) {
    state.settings = settings.settings;
    // Never clobber a form the user is actively editing.
    if (!($("#settingsDirty")?.textContent) || state.page !== "settings") fillSettings();
    renderTopbarContext();
  }
  loadRecordings();
  // If the hero was pruned while the connection was down, bring it back on
  // the visible hero view; an active retry loop keeps its own schedule.
  if (studioVisible() && state.view === "hero" && state.heroNeedsResume) resumeHero();
}

function connectSSE(initial = true) {
  clearTimeout(sseReconnectTimer);
  sseReconnectTimer = 0;
  const gen = ++sseGeneration;
  if (es) {
    // Detach handlers before closing so a late error cannot schedule another
    // reconnect while a new EventSource is already active.
    es.onopen = es.onerror = es.onmessage = null;
    try { es.close(); } catch (_) {}
    es = null;
  }
  const source = new EventSource("/api/events");
  es = source;
  source.onopen = () => {
    if (gen !== sseGeneration || es !== source) return;
    const wasReconnect = !initial && sseConnectedOnce && sseFailures > 0;
    sseFailures = 0;
    sseConnectedOnce = true;
    setConnStatus("Connected", false);
    if (wasReconnect) resyncState();
  };
  source.onerror = () => {
    if (gen !== sseGeneration || es !== source) return;
    setConnStatus("Reconnecting…", true);
    source.onopen = source.onerror = source.onmessage = null;
    try { source.close(); } catch (_) {}
    es = null;
    sseFailures += 1;
    const delay = sseRetryDelay(sseFailures - 1);
    sseReconnectTimer = setTimeout(() => {
      sseReconnectTimer = 0;
      if (gen === sseGeneration) connectSSE(false);
    }, delay);
  };
  source.onmessage = (ev) => {
    let msg;
    try { msg = JSON.parse(ev.data); } catch (_) { return; }
    handleEvent(msg);
  };
}

// SSE can fire while any page is visible. Only touch the DOM of the page the
// user is actually looking at; hidden pages are rendered when navigated to.
// The sidebar engine card is the exception: it is visible on every page, so
// it renders on every tick or its bars freeze off-Studio.
function renderStudioLive() {
  renderEngine();
  if (state.page !== "studio") return;
  renderStrip();
  renderWatchlist();
  renderSessions();
  renderLiveChat();
  renderHero();
}

function handleEvent(msg) {
  switch (msg.type) {
    case "chat":
      addLiveChat(msg);
      break;
    case "settings": // saved here or on another device
      resyncState();
      break;
    case "euler_key_removed":
      state.settings.euler_api_key = "";
      $("#setEulerKey").value = "";
      renderEulerKey("Euler Stream no longer accepts this key. Add a new one.");
      renderAccounts();
      break;
    case "live_notification": {
      const title = msg.title || "TikTok LIVE";
      const body = msg.message || `@${msg.username || "creator"} is live.`;
      playCue("live");
      if ("Notification" in window && Notification.permission === "granted") {
        new Notification(title, { body });
      } else {
        toast(body, "success");
      }
      break;
    }
    case "cookie_notification": {
      if (state.settings?.notify_on_error === false) break;
      playCue("error");
      toast(msg.message, "warn");
      if ("Notification" in window && Notification.permission === "granted") {
        new Notification(msg.title, { body: msg.message });
      }
      break;
    }
    case "accounts": {
      const prevList = state.accounts;
      state.accounts = msg.accounts || state.accounts;
      pruneHeroStream();  // hero went offline or disappeared from the account list
      if (state.page === "accounts") renderAccountsChanged(prevList, state.accounts);
      updateNavBadges();
      renderStudioLive();
      syncUpdateRecordingWarning();
      break;
    }
    case "account": {
      const acc = msg.account;
      if (!acc) break;
      const i = state.accounts.findIndex((a) => a.username === acc.username);
      if (i >= 0) state.accounts[i] = acc; else state.accounts.push(acc);
      pruneHeroStream();  // don't keep playing a stream for an offline hero
      if (state.page === "accounts") replaceAccountRow(acc);
      updateNavBadges();
      renderStudioLive();
      if (state.hero?.username === acc.username && acc.live && !heroStreamActive()
          && !state.heroRetryTimer && studioVisible() && state.view === "hero") playHero(acc, 0);
      syncUpdateRecordingWarning();
      break;
    }
    case "job": {
      const name = (msg.username || "").toLowerCase();
      const acc = state.accounts.find((a) => a.username.toLowerCase() === name);
      const prevJob = state.jobs[name];
      const nextStatus = msg.job?.status || "";
      // A first "starting" is always news. acc already says "starting" when the
      // Record button set it, which used to silence the cue.
      const prevStatus = prevJob?.status || (nextStatus === "starting" ? "" : acc?.job_status) || "";
      const prevOutput = prevJob?.output_file || "";
      if (msg.job) state.jobs[name] = msg.job;
      const nextOutput = msg.job?.output_file || "";
      if (acc && msg.job) {
        acc.job_status = nextStatus;
        acc.elapsed = msg.job.elapsed;
        acc.bytes = msg.job.bytes_written;
        acc.recording = ["starting", "recording"].includes(nextStatus);
        if (nextStatus !== prevStatus) {
          if (["starting", "recording"].includes(nextStatus) && !["starting", "recording"].includes(prevStatus)) {
            playCue("record");
          }
          else if (nextStatus === "done") playCue("saved");
          else if (nextStatus === "error") playCue("error");
          else if (["starting", "recording"].includes(prevStatus) && !["starting", "recording"].includes(nextStatus)) playCue("stop");
        }
      }
      if (state.page === "recordings" && acc && msg.job && (prevStatus !== nextStatus || prevOutput !== nextOutput)) loadRecordings();
      renderStudioLive();
      syncUpdateRecordingWarning();
      break;
    }
    case "recordings":
      loadRecordings();
      break;
    case "stats":
      state.stats = msg.stats || state.stats;
      if (state.page === "stats") renderStats();
      break;
    case "update_status":
      applyUpdateStatus(msg.update);
      break;
    case "update_available": {
      const sameDismissed = msg.update?.latest === updateDismissedVersion;
      if (!sameDismissed) {
        updateDismissed = false;
        toast(`New update: v${msg.update?.latest || msg.update?.tag || ""}. See what's new`, "success");
      }
      applyUpdateStatus(msg.update);
      break;
    }
    case "update_ready":
      updateDismissed = false;
      applyUpdateStatus(msg.update);
      playCue("ready");
      toast("Update downloaded. Restart when your recordings are done.", "success");
      break;
    case "update_progress":
      updateProgress = { downloaded: Number(msg.downloaded) || 0, total: Number(msg.total) || 0 };
      renderUpdateBanner();
      break;
    case "log": {
      const log = msg.log;
      if (!log) break;
      state.logs.push(log);
      if (state.logs.length > 600) state.logs = state.logs.slice(-600);
      if (log.level === "error") toast(log.message, "error");
      if (state.page === "activity") renderLogs();
      break;
    }
  }
}

/* --------------------------------------------------------------- feedback */
const FEEDBACK_MIN_CHARS = 10;
const FEEDBACK_MAX_CHARS = 1000;

function feedbackEnabled() {
  const t = state.telemetry || {};
  const settingOff = state.settings && state.settings.telemetry_enabled === false;
  return !t.disabled_by_build && t.enabled_setting !== false
    && !settingOff && !!t.install_id;
}

function setFeedbackCategory(cat) {
  if (!["bug", "idea", "question", "other"].includes(cat)) cat = "other";
  state.feedbackCategory = cat;
  const hidden = $("#feedbackCategory");
  if (hidden) hidden.value = cat;
  $$("#feedbackCategoryGrid .feedback-cat").forEach((el) => {
    const on = el.dataset.category === cat;
    el.classList.toggle("selected", on);
    const radio = $("input", el);
    if (radio) radio.checked = on;
  });
}

function updateFeedbackCounter() {
  const msg = $("#feedbackMessage");
  const counter = $("#feedbackCounter");
  if (!msg || !counter) return;
  const n = msg.value.length;
  counter.textContent = `${n} / ${FEEDBACK_MAX_CHARS}`;
  counter.classList.toggle("near", n >= FEEDBACK_MAX_CHARS - 100);
}

function setFeedbackError(msg) {
  const box = $("#feedbackResult");
  const text = $("#feedbackResultText");
  const field = $("#feedbackMessage");
  if (!box || !text) return;
  text.textContent = msg || "";
  box.hidden = !msg;
  if (field) field.classList.toggle("invalid", !!msg);
}

function renderFeedbackState() {
  const disabled = $("#feedbackDisabled");
  const formWrap = $("#feedbackFormWrap");
  const success = $("#feedbackSuccess");
  const aside = $("#feedbackAside");
  const pill = $("#feedbackStatusPill");
  if (!disabled || !formWrap) return;
  const t = state.telemetry || {};
  const enabled = feedbackEnabled();
  const isTest = !!state.testBuild || !!t.disabled_by_build;
  if (!enabled) state.feedbackSent = false;
  disabled.hidden = enabled;
  formWrap.hidden = !enabled || state.feedbackSent;
  if (success) success.hidden = !enabled || !state.feedbackSent;
  if (aside) aside.hidden = !enabled;
  if (pill) {
    pill.classList.toggle("is-on", enabled);
    pill.classList.toggle("is-off", !enabled);
    $("span", pill).textContent = enabled ? "Usage telemetry on"
      : isTest ? "Telemetry off in test builds" : "Telemetry off";
  }
  if (!enabled) {
    const title = $("#feedbackDisabledTitle");
    const text = $("#feedbackDisabledText");
    const settingsBtn = $("#feedbackOpenSettings");
    if (title) title.textContent = isTest ? "Feedback is off in test builds" : "Feedback needs telemetry";
    if (text) text.textContent = isTest
      ? "Test builds never send telemetry, so this form can't send anything. Use GitHub Issues instead."
      : "Usage telemetry is turned off, so this form can't send anything. Turn it on in Settings, or use GitHub Issues instead.";
    if (settingsBtn) settingsBtn.hidden = isTest;
  }
  renderFeedbackReplies();
}

const FEEDBACK_LAST_REPLY_KEY = "tk.feedback_last_reply_id";
function feedbackLastSeen() {
  try { return Number(localStorage.getItem(FEEDBACK_LAST_REPLY_KEY)) || 0; } catch (_) { return 0; }
}
function setFeedbackLastSeen(id) {
  try { localStorage.setItem(FEEDBACK_LAST_REPLY_KEY, String(id)); } catch (_) {}
}
function setFeedbackNavBadge(show) {
  const badge = $("#navFeedback");
  if (badge) badge.hidden = !show;
}

function renderFeedbackReplies() {
  const card = $("#feedbackRepliesCard");
  const body = $("#feedbackRepliesBody");
  if (!card || !body) return;
  const enabled = feedbackEnabled();
  card.hidden = !enabled;
  if (!enabled) {
    setFeedbackNavBadge(false);
    return;
  }
  const replies = state.feedbackReplies || [];
  if (!replies.length) {
    body.innerHTML = '<p class="feedback-replies-empty">Replies to your feedback will appear here.</p>';
    return;
  }
  body.innerHTML = replies.map((r) => {
    const isNew = state.feedbackNewIds.has(r.id);
    return `<div class="feedback-reply${isNew ? " is-new" : ""}">`
      + `<div class="feedback-reply-head">${isNew ? '<span class="feedback-reply-new">New</span>' : ""}`
      + `<span class="feedback-reply-time">${esc(fmtRelative(r.created_at))}</span></div>`
      + `<p class="feedback-reply-msg">${esc(r.message)}</p></div>`;
  }).join("");
}

async function loadFeedbackReplies() {
  if (state.feedbackRepliesBusy || !feedbackEnabled()) return;
  state.feedbackRepliesBusy = true;
  try {
    const data = await api("/api/feedback/replies");
    const list = Array.isArray(data?.replies) ? data.replies : [];
    const replies = list
      .filter((r) => r && Number(r.id) > 0 && typeof r.message === "string" && r.message.trim())
      .map((r) => ({
        id: Number(r.id),
        feedback_id: Number(r.feedback_id) || 0,
        message: String(r.message).trim(),
        created_at: Number(r.created_at) || 0,
      }))
      .sort((a, b) => b.id - a.id)
      .slice(0, 25);
    // First poll on an install that already has replies: accept them silently
    // instead of announcing old answers as new.
    if (!state.feedbackPollSeeded) {
      state.feedbackPollSeeded = true;
      const top = replies.length ? replies[0].id : 0;
      if (!feedbackLastSeen() && top > 0) {
        setFeedbackLastSeen(top);
        state.feedbackNotifiedMax = top;
      }
    }
    const seen = feedbackLastSeen();
    const newlyArrived = replies.filter((r) => r.id > seen);
    newlyArrived.forEach((r) => state.feedbackNewIds.add(r.id));
    const onFeedback = state.page === "feedback";
    const brandNew = newlyArrived.some((r) => r.id > state.feedbackNotifiedMax);
    state.feedbackReplies = replies;
    if (onFeedback) {
      renderFeedbackReplies();
      setFeedbackNavBadge(false);
      const top = replies.length ? replies[0].id : 0;
      if (top > seen) setFeedbackLastSeen(top);
      state.feedbackNotifiedMax = top;
    } else if (brandNew) {
      setFeedbackNavBadge(true);
      state.feedbackNotifiedMax = Math.max(state.feedbackNotifiedMax, ...newlyArrived.map((r) => r.id));
      toast("You got a reply to your feedback", "info");
    }
  } catch (_) {}
  finally {
    state.feedbackRepliesBusy = false;
  }
}

async function refreshTelemetryStatus() {
  try {
    const t = await api("/api/telemetry/status");
    state.telemetry = t || {};
    const el = $("#telemetryStatus");
    if (el) {
      if (t.disabled_by_build) el.textContent = "Off in test builds.";
      else if (t.install_id) el.textContent = `Installation ID ${t.install_id.slice(0, 8)}… · ${t.queued || 0} queued`;
      else el.textContent = "Turned off.";
    }
    renderFeedbackState();
  } catch (_) {}
}

async function submitFeedback() {
  if (state.feedbackBusy) return;
  const msgEl = $("#feedbackMessage");
  const btn = $("#feedbackSubmit");
  const label = $(".feedback-submit-label", btn);
  const message = (msgEl.value || "").trim();
  if (!message) {
    setFeedbackError("Write a message first.");
    msgEl.focus();
    return;
  }
  if (message.length < FEEDBACK_MIN_CHARS) {
    setFeedbackError(`Please write at least ${FEEDBACK_MIN_CHARS} characters.`);
    msgEl.focus();
    return;
  }
  state.feedbackBusy = true;
  btn.disabled = true;
  if (label) label.textContent = "Sending…";
  setFeedbackError("");
  try {
    await api("/api/feedback", {
      method: "POST",
      body: JSON.stringify({ category: $("#feedbackCategory").value, message }),
    });
    msgEl.value = "";
    updateFeedbackCounter();
    state.feedbackSent = true;
    renderFeedbackState();
    toast("Feedback sent. Thanks!", "success");
  } catch (e) {
    setFeedbackError(`${e.message || "Could not send feedback."} Try again, or use GitHub Issues.`);
    if (e.data?.error === "Feedback needs telemetry enabled.") await refreshTelemetryStatus();
  } finally {
    state.feedbackBusy = false;
    btn.disabled = false;
    if (label) label.textContent = "Send feedback";
  }
}

function resetFeedbackForm() {
  const msg = $("#feedbackMessage");
  if (msg) msg.value = "";
  state.feedbackSent = false;
  setFeedbackCategory("bug");
  updateFeedbackCounter();
  setFeedbackError("");
  renderFeedbackState();
  msg?.focus();
}

/* --------------------------------------------------------------- bootstrap */
async function bootstrap() {
  try {
    const data = await api("/api/bootstrap");
    state.accounts = data.accounts || [];
    state.settings = data.settings || {};
    state.stats = data.stats || state.stats;
    state.recordings = data.recordings || [];
    state.storageBytes = data.storage_bytes;
    state.logs = data.logs || [];
    state.telemetry = data.telemetry || null;
    $("#version").textContent = data.version || "9.8.1";
    applyUpdateStatus(data.update);
    applyTestBuild(data.test_build);
    state.nativeMica = !!data.native_mica;
    state.remote = !!data.remote; // a paired phone
    document.body.classList.toggle("remote", state.remote);
    if (state.remote) $(".side-foot").firstChild.textContent = "Phone · v";
    state.discord = data.discord || {};
    if (data.telemetry) {
      const el = $("#telemetryStatus");
      if (el) {
        if (data.telemetry.disabled_by_build) el.textContent = "Off in test builds.";
        else if (data.telemetry.install_id) el.textContent = `Installation ID ${data.telemetry.install_id.slice(0, 8)}… · ${data.telemetry.queued || 0} queued`;
        else el.textContent = "Turned off.";
      }
    }
    fillSettings();
    renderAll();
    renderLogs();
    loadCookieProfiles();  // keep the nav badge accurate before the page is visited
    // A user who already chose "continue without cookies" (or set one up)
    // should not be warned again on every launch.
    cookieWarningDismissed = !!state.settings.cookie_gate_ack;
    applyCookieWarning();
    renderFeedbackState();
    starReady = true;
    syncStarBanner();
    setInterval(syncStarBanner, 60 * 1000);
    setView(state.view);
    // After an update restarts into a new version, welcome the user with the
    // release notes once (the server consumes the flag on bootstrap).
    if (data.whats_new) {
      setTimeout(() => openReleaseNotes({
        mode: "post", version: data.whats_new.version, notes: data.whats_new.notes,
      }), 600);
    }
    connectSSE();
    startUiHeartbeat();
    loadFeedbackReplies();
    setInterval(loadFeedbackReplies, 2 * 60 * 1000);
    setInterval(refreshLastChecked, 10000);
    setInterval(loadEulerUsage, 60 * 1000);
    maybeShowCookieGate();
    const firstLive = state.accounts.find((a) => a.live);
    // setView("grid") tears the hero down (styles.css hides it in multiview),
    // so starting a hidden stream here would waste bandwidth. Grid tiles own
    // playback in that view.
    if (firstLive && studioVisible() && state.view === "hero") playHero(firstLive, 0);
  } catch (e) {
    toast(`Cannot reach the recorder: ${e.message}`, "error");
  }
}

/* ------------------------------------------------------------------ wiring */
$$(".nav-item").forEach((b) => b.addEventListener("click", () => go(b.dataset.page)));
$$("#viewSeg .seg-btn").forEach((b) => b.addEventListener("click", () => setView(b.dataset.view)));
$("#manageAccounts").addEventListener("click", () => go("accounts"));
$("#addBtnCompact")?.addEventListener("click", () => {
  go("accounts");
  setTimeout(() => $("#quickAdd")?.focus(), 60);
});
$("#watchAdd")?.addEventListener("click", () => {
  const q = $("#quickAdd");
  if (q && q.offsetParent !== null) q.focus();
  else { go("accounts"); setTimeout(() => $("#quickAdd")?.focus(), 60); }
});
$("#accountsEmptyAdd")?.addEventListener("click", () => $("#quickAdd")?.focus());
$("#accountsEmptyCookies")?.addEventListener("click", () => go("cookies"));
$("#accSelectAll")?.addEventListener("change", (e) => {
  if (state.accountBulkBusy) {
    updateAccountsSelectionUI();
    return;
  }
  if (e.target.checked) {
    state.accounts.forEach((a) => state.selectedAccounts.add(userKey(a.username)));
  } else {
    state.selectedAccounts.clear();
  }
  accountSelectAnchorKey = "";
  updateAccountsSelectionUI();
});
$("#accClearSelection")?.addEventListener("click", () => {
  state.selectedAccounts.clear();
  accountSelectAnchorKey = "";
  updateAccountsSelectionUI();
});
$("#accBulkAutoOn")?.addEventListener("click", () => bulkSetAutoRecord(true));
$("#accBulkAutoOff")?.addEventListener("click", () => bulkSetAutoRecord(false));
$("#accBulkDelete")?.addEventListener("click", () => openAccountsDeleteModal());
$("#accDeleteCancel")?.addEventListener("click", () => closeAccountsDeleteModal());
$$("[data-close-accdelete]").forEach((el) => el.addEventListener("click", () => closeAccountsDeleteModal()));
$("#accDeleteConfirm")?.addEventListener("click", confirmAccountsDelete);
$("#recClearSelection")?.addEventListener("click", () => {
  if (state.recordingsBulkBusy) return;
  state.selectedRecordings.clear();
  recSelectAnchorPath = "";
  updateRecordingBulkActions();
});
document.addEventListener("click", () => closeRowMenus());
$("#heroEmptyActions")?.addEventListener("click", (e) => {
  const btn = e.target.closest("[data-hero-action]");
  if (!btn) return;
  const action = btn.dataset.heroAction;
  if (action === "add") $("#quickAdd")?.focus();
  else if (action === "cookies") go("cookies");
  else if (action === "accounts") go("accounts");
  else if (action === "checkall") { const b = $("#checkAllBtn"); if (b) checkAllAccounts(b); }
  else if (action === "check") $("#heroCheck")?.click();
  else if (action === "tiktok") $("#heroTiktok")?.click();
  else if (action === "retry") { const a = currentHero(); if (a) playHero(a, state.quality, true); }
});

let addingAccount = false;
async function addAccount() {
  if (addingAccount) return;
  const input = $("#quickAdd");
  const value = input.value.trim();
  if (!value) return;
  addingAccount = true;
  $("#addBtn").disabled = true;
  try {
    const res = await api("/api/accounts", { method: "POST", body: JSON.stringify({ username: value }) });
    input.value = "";
    toast(`Added @${res.account?.username || value}`, "success");
    setTimeout(async () => {
      try { await api(`/api/accounts/${encodeURIComponent(res.account.username)}/check`, { method: "POST" }); } catch (_) {}
    }, 600);
  } catch (e) {
    toast(e.message, "error");
  } finally {
    addingAccount = false;
    $("#addBtn").disabled = false;
    input.focus();
  }
}
$("#addBtn").addEventListener("click", addAccount);
$("#quickAdd").addEventListener("keydown", (e) => { if (e.key === "Enter") addAccount(); });

function mvAddBusy(busy) {
  const input = $("#mvAddInput");
  const btn = $("#mvAddBtn");
  if (!input || !btn) return;
  input.disabled = busy;
  btn.disabled = busy;
  btn.textContent = busy ? "Adding…" : "Add";
  $("#mvAdd")?.classList.toggle("is-busy", busy);
  $("#mvAdd")?.setAttribute("aria-busy", busy ? "true" : "false");
}

/* Add an account without leaving Multiview. The backend resolves live status
   synchronously; a placeholder tile appears immediately so the wait is visible. */
async function quickAdd() {
  if (!studioVisible()) return;
  const input = $("#mvAddInput");
  const btn = $("#mvAddBtn");
  if (!input || !btn || btn.disabled) return;
  const raw = (input.value || "").trim();
  const key = userKey(raw);
  if (!key) return;
  if (state.pendingAdds.has(key)) {
    toast(`@${key} is already being checked…`, "warn");
    return;
  }
  const controller = new AbortController();
  controller.cancelToken = (
    window.crypto?.randomUUID
      ? window.crypto.randomUUID()
      : `${Date.now()}-${Math.random().toString(36).slice(2)}`
  );
  state.addControllers.set(key, controller);
  state.pendingAdds.add(key);
  mvAddBusy(true);
  renderStrip();

  // Cancel deletes this token and aborts the fetch. Any late response or
  // AbortError is then ignored: no upsert, no input clearing, no toast.
  const isCurrent = () => state.addControllers.get(key) === controller;
  let addedKey = key;
  try {
    const res = await api("/api/accounts/quick-add", {
      method: "POST",
      body: JSON.stringify({ username: raw, cancel_token: controller.cancelToken }),
      signal: controller.signal,  // api() forwards fetch options to fetch()
    });
    if (!isCurrent()) return;
    const acc = res?.account || null;
    addedKey = acc?.username ? userKey(acc.username) : key;
    if (acc) upsertAccount(acc);
    input.value = "";  // only clear after the backend accepted the account
    if (res?.live) {
      state.queuedAdds.delete(key);
      state.queuedAdds.delete(addedKey);
    } else if (acc) {
      state.queuedAdds.add(addedKey);  // offline, but visible as a queued tile
    }
    // Offline resolution keeps the same grid member, so settle the existing
    // tile instead of rebuilding (which would restart every live player).
    if (acc && !res?.live) settlePlaceholderTile([key, addedKey], acc.username);
    renderAccounts();
    renderWatchlist();
    renderEngine();
    const name = `@${acc?.username || key}`;
    if (res?.live) {
      toast(`${name} is live (${res.added ? "added to" : "already in"} Multiview)`, "success");
    } else {
      const note = res?.error ? ` (${res.error})` : "";
      toast(`${name} ${res.added ? "added, currently offline" : "already tracked, offline"}${note}. Queued in Multiview`, "warn");
    }
  } catch (e) {
    if (!isCurrent()) return;  // an abort is expected after Cancel
    toast(e.message, "error");
  } finally {
    if (!isCurrent()) return;  // a newer add (or Cancel) owns the cleanup now
    state.addControllers.delete(key);
    state.pendingAdds.delete(key);
    state.pendingAdds.delete(addedKey);
    mvAddBusy(state.addControllers.size > 0);
    renderStrip();
    if (studioVisible()) input.focus();
  }
}

// Cancel a resolving tile immediately: mark it stale, abort the in-flight
// request, and remove the placeholder by re-rendering the grid.
function cancelQuickAdd(key) {
  const controller = state.addControllers.get(key);
  state.addControllers.delete(key);
  if (controller) {
    try { controller.abort(); } catch (_) {}
    if (controller.cancelToken) {
      api("/api/accounts/quick-add-cancel", {
        method: "POST",
        body: JSON.stringify({ cancel_token: controller.cancelToken }),
      }).catch(() => {});
    }
  }
  state.pendingAdds.delete(key);
  mvAddBusy(state.addControllers.size > 0);
  renderStrip();
}

// Turn a "RESOLVING…" placeholder into the queued/offline variant in place,
// wiring the same Check/Remove handlers as a freshly rendered queued tile.
function settlePlaceholderTile(keys, username) {
  const tile = [...new Set(keys.filter(Boolean))]
    .map((k) => $(`.tile.video.is-pending[data-user="${CSS.escape(k)}"]`))
    .find(Boolean);
  if (!tile) return;
  tile.classList.remove("is-pending");
  tile.classList.add("is-queued");
  if (username) tile.dataset.user = username;
  tile.querySelector(".tile-spinner")?.remove();
  const badge = tile.querySelector(".tile-badge");
  if (badge) {
    badge.classList.remove("pending");
    badge.classList.add("offline");
    badge.innerHTML = "<i></i>OFFLINE";
  }
  const meta = tile.querySelector(".tile-meta");
  if (meta) meta.textContent = "Added, not live yet";
  const actions = tile.querySelector(".tile-actions");
  if (actions) {
    const key = userKey(username) || keys[0];
    actions.innerHTML =
      '<button data-check title="Check live status again">Check</button>' +
      '<button data-remove title="Remove this account">Remove</button>';
    actions.querySelector("[data-check]").addEventListener("click", (e) => {
      e.stopPropagation();
      checkQueuedAccount(key);
    });
    actions.querySelector("[data-remove]").addEventListener("click", (e) => {
      e.stopPropagation();
      removeQueuedAccount(key);
    });
  }
}

$("#mvAddBtn").addEventListener("click", quickAdd);
$("#mvAddInput").addEventListener("keydown", (e) => {
  if (e.key === "Enter") { e.preventDefault(); quickAdd(); }
});

async function checkQueuedAccount(key) {
  const acc = findAccount(key);
  if (!acc) return;
  // Update this tile in place: a retry must not tear down the other live
  // players in the grid.
  const tile = $(`.tile.video.is-queued[data-user="${CSS.escape(acc.username)}"]`);
  if (!tile || tile.classList.contains("is-pending")) return;
  const badge = tile.querySelector(".tile-badge");
  const meta = tile.querySelector(".tile-meta");
  tile.classList.add("is-pending");
  tile.insertAdjacentHTML("beforeend", '<div class="tile-spinner" aria-hidden="true"></div>');
  if (badge) badge.innerHTML = "<i></i>CHECKING…";
  if (meta) meta.textContent = "Checking TikTok…";
  tile.querySelectorAll("button").forEach((b) => { b.disabled = true; });
  toast(`Checking @${acc.username}…`);
  try {
    const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/check`, { method: "POST" });
    const fresh = res?.account || null;
    if (fresh) upsertAccount(fresh);
    const live = fresh ? !!fresh.live : !!res?.live;
    if (live) {
      state.queuedAdds.delete(key);
      toast(`@${acc.username} is live. Added to Multiview`, "success");
    } else {
      toast(`@${acc.username} is still offline`, "warn");
    }
    renderAccounts();
    renderWatchlist();
    renderEngine();
  } catch (e) {
    toast(e.message, "error");
  } finally {
    if (tile.isConnected) {
      tile.classList.remove("is-pending");
      tile.querySelector(".tile-spinner")?.remove();
      if (badge) badge.innerHTML = "<i></i>OFFLINE";
      if (meta) meta.textContent = "Added, not live yet";
      tile.querySelectorAll("button").forEach((b) => { b.disabled = false; });
    }
    renderStrip();  // only rebuilds when membership actually changed
  }
}

async function removeQueuedAccount(key) {
  state.pendingAdds.delete(key);
  state.queuedAdds.delete(key);
  renderStrip();  // optimistic: the tile disappears immediately
  const acc = findAccount(key);
  if (!acc) return;
  try {
    await api(`/api/accounts/${encodeURIComponent(acc.username)}`, { method: "DELETE" });
  } catch (e) {
    state.queuedAdds.add(key);
    renderStrip();
    toast(e.message, "error");
    return;
  }
  state.accounts = state.accounts.filter((a) => userKey(a.username) !== key);
  if (state.hero && userKey(state.hero.username) === key) {
    destroyPlayer();
    state.hero = null;
    renderHero();
  }
  renderAccounts();
  renderWatchlist();
  renderEngine();
  renderStrip();
  toast(`Removed @${acc.username}`);
}

function resetCookieForm() {
  $("#cookieName").value = "";
  $("#cookieJson").value = "";
  $("#cookieFormTitle").textContent = "Add a profile";
  $("#cookieAdd").textContent = "Add profile";
  $("#cookieAdd").disabled = false;
  delete $("#cookieAdd").dataset.editIndex;
  $("#cookieCancel").hidden = true;
}

$("#cookieCancel").addEventListener("click", resetCookieForm);

$("#cookieAdd").addEventListener("click", async () => {
  const name = ($("#cookieName").value || "").trim();
  const raw = ($("#cookieJson").value || "").trim();
  const idx = $("#cookieAdd").dataset.editIndex;
  const renameOnly = state.remote && idx && !raw;
  if (!name || (!raw && !renameOnly)) { toast("Enter a name and cookies JSON", "warn"); return; }
  let cookies;
  try { if (!renameOnly) cookies = JSON.parse(raw); }
  catch (e) { toast("Cookies must be valid JSON", "error"); return; }
  // Cookie-Editor's JSON export is an array of {name, value, ...}; Studio's
  // API accepts a simple name→value object. Convert both exports faithfully.
  if (Array.isArray(cookies)) {
    cookies = Object.fromEntries(
      cookies
        .filter((item) => item && typeof item === "object")
        .filter((item) => typeof item.name === "string" && item.name)
        .map((item) => [item.name, item.value == null ? "" : String(item.value)])
        .filter(([, value]) => value !== ""),
    );
  }
  if (!renameOnly && (!cookies || typeof cookies !== "object" || !Object.keys(cookies).length)) {
    toast("Cookies must be a non-empty JSON object or Cookie-Editor export", "error");
    return;
  }
  try {
    const res = await api(idx ? `/api/cookie-profiles/${idx}` : "/api/cookie-profiles", {
      method: idx ? "PATCH" : "POST",
      body: JSON.stringify({ name, cookies }),
    });
    resetCookieForm();
    state.cookieProfiles = res.profiles || [];
    renderCookieProfiles(state.cookieProfiles);
    applyCookieWarning();
    toast(`Profile "${name}" ${idx ? "updated" : "added"}. Assign it to your accounts on the Accounts page`, "success");
  } catch (e) { toast(e.message, "error"); }
});

$("#heroRecord").addEventListener("click", () => {
  const acc = currentHero();
  if (acc) toggleRecord(acc);
});
$("#heroCheck").addEventListener("click", async () => {
  const acc = currentHero();
  const btn = $("#heroCheck");
  if (!acc || btn.disabled) return;
  btn.disabled = true;
  const label = btn.textContent;
  btn.textContent = "Checking…";
  toast(`Checking @${acc.username}…`);
  try {
    const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/check`, { method: "POST" });
    if (res.account?.live) playHero(res.account, 0, true);
  } catch (e) { toast(e.message, "error"); }
  finally {
    btn.disabled = false;
    btn.textContent = label;
  }
});
$("#heroTiktok").addEventListener("click", () => {
  const acc = currentHero();
  if (acc) window.open(`https://www.tiktok.com/@${encodeURIComponent(acc.username)}/live`, "_blank");
});
$("#quality").addEventListener("change", (e) => {
  const acc = currentHero();
  if (acc) playHero(acc, Number(e.target.value) || 0, true);
});
$("#audioToggle").addEventListener("click", async () => {
  const video = $("#hero");
  if (!state.audioEnabled) {
    state.audioEnabled = true;
    video.muted = false;
    video.volume = state.audioVolume;
    const live = !!video.currentSrc && $("#heroStage").classList.contains("playing");
    const q = $("#quality").selectedOptions[0]?.textContent?.split(" · ")[0] || "Auto";
    $("#heroHint").textContent = live ? `${q} · audio on` : "Audio on · applies when the stream starts";
    renderHero();
    // No loaded preview -> play() rejects with NotSupportedError, which is not
    // an autoplay-policy block. Keep the setting so the next stream is audible.
    // In grid mode the hero is deliberately destroyed/paused, so don't restart it.
    if (!live || state.view === "grid" || state.page !== "studio") return;
    try {
      await video.play();
    } catch (e) {
      state.audioEnabled = false;
      video.muted = true;
      renderHero();
      toast("The browser blocked audio playback. Click the speaker again when the stream is playing.", "warn");
    }
  } else {
    state.audioEnabled = false;
    video.muted = true;
    $("#heroHint").textContent = "Muted preview · click the speaker to listen";
    renderHero();
  }
});
$("#fullscreenBtn").addEventListener("click", () => {
  // Fullscreen the whole card so the quality/audio/record controls stay usable.
  const hero = $(".hero");
  if (document.fullscreenElement) document.exitFullscreen();
  else if (hero.requestFullscreen) hero.requestFullscreen().catch(() => {});
  else $("#hero").webkitEnterFullscreen?.();
});
// Fullscreen state settles asynchronously; drive aria-pressed from the event
// rather than from a snapshot taken before the request resolves.
document.addEventListener("fullscreenchange", () => {
  $("#fullscreenBtn").setAttribute("aria-pressed", String(!!document.fullscreenElement));
});
async function checkAllAccounts(button) {
  const buttons = [$("#checkAllBtn"), $("#checkAllBtn2")].filter(Boolean);
  if (buttons.some((item) => item.disabled)) return;
  buttons.forEach((item) => { item.disabled = true; });
  try {
    await api("/api/check-all", { method: "POST" });
    toast(`Checking ${state.accounts.length} account${state.accounts.length === 1 ? "" : "s"}…`, "success");
    const until = Date.now() + 65000;
    const updateCooldown = () => {
      const remaining = Math.max(0, Math.ceil((until - Date.now()) / 1000));
      buttons.forEach((item) => {
        item.textContent = remaining ? `Check all (${remaining}s)` : "Check all";
      });
      if (remaining) {
        window.setTimeout(updateCooldown, 250);
      } else {
        buttons.forEach((item) => { item.disabled = false; });
      }
    };
    updateCooldown();
  } catch (e) {
    toast(`Check all failed: ${e.message}`, "error");
    buttons.forEach((item) => { item.disabled = false; });
  }
}
$("#checkAllBtn").addEventListener("click", (e) => checkAllAccounts(e.currentTarget));
$("#checkAllBtn2").addEventListener("click", (e) => checkAllAccounts(e.currentTarget));
$("#openFolder").addEventListener("click", async () => {
  try { await api("/api/open-folder", { method: "POST" }); }
  catch (e) { toast(e.message, "error"); }
});
$("#recOptimizeAll").addEventListener("click", async () => {
  try {
    const res = await api("/api/recordings/optimize-all", { method: "POST" });
    toast("Optimizing recordings in the background…", "info");
    const token = res?.job || res?.token;
    if (token) await pollOptimizeJob(token);
    toast("Recordings optimized", "success");
    loadRecordings();
  } catch (e) { toast(e.message, "error"); }
});
$("#exportRecs").addEventListener("click", () => { window.location.href = "/api/recordings/export"; });
$("#recSort").addEventListener("change", renderRecordings);
$("#recSelectAll").addEventListener("change", (e) => {
  if (state.recordingsBulkBusy) {
    updateRecordingBulkActions();
    return;
  }
  const paths = [...document.querySelectorAll("#recTable .rec-row:not(.is-recording)")].map((r) => r.dataset.path);
  paths.forEach((path) => e.target.checked
    ? state.selectedRecordings.add(path)
    : state.selectedRecordings.delete(path));
  recSelectAnchorPath = "";
  updateRecordingBulkActions();
});
$("#recBulkReveal").addEventListener("click", async () => {
  const paths = [...state.selectedRecordings];
  for (const path of paths) {
    try { await api("/api/recordings/reveal", { method: "POST", body: JSON.stringify({ path }) }); }
    catch (e) { toast(e.message, "error"); }
  }
  if (paths.length) toast(`Revealed ${paths.length} recording${paths.length === 1 ? "" : "s"}`, "success");
});
$("#recBulkDelete").addEventListener("click", (e) => {
  openRecordingsDeleteModal([...state.selectedRecordings], e.currentTarget);
});
$("#recDeleteCancel")?.addEventListener("click", () => closeRecordingsDeleteModal());
$$("[data-close-recdelete]").forEach((el) => el.addEventListener("click", () => closeRecordingsDeleteModal()));
$("#recDeleteConfirm")?.addEventListener("click", confirmRecordingsDelete);
$("#recActionCancel")?.addEventListener("click", () => closeRecordingActionModal());
$$("[data-close-recaction]").forEach((el) => el.addEventListener("click", () => closeRecordingActionModal()));
$("#recActionConfirm")?.addEventListener("click", confirmRecordingAction);
$("#playbackSpeed").addEventListener("change", (e) => {
  $("#recordingPlayer").playbackRate = Number(e.target.value) || 1;
});

/* ---------------------------------------------------------- scrub controls */
$("#jumpStart").addEventListener("click", () => jumpTo(0));
$("#jumpEnd").addEventListener("click", () => jumpTo(playerDuration()));
$("#stepBack").addEventListener("click", () => stepFrames(-1));
$("#stepFwd").addEventListener("click", () => stepFrames(1));
$("#secondBack").addEventListener("click", () => stepSeconds(-1));
$("#secondFwd").addEventListener("click", () => stepSeconds(1));
$("#playToggle").addEventListener("click", togglePlay);
initPlayerZoom();
initVideoEditor();
trackPresentedFrames($("#recordingPlayer"), "main");
trackPresentedFrames($("#scrubPreview"), "proxy");
["play", "pause", "seeked", "timeupdate", "loadedmetadata"].forEach((evt) =>
  $("#recordingPlayer").addEventListener(evt, () => { updateScrubber(); ensureScrubLoop(); })
);
$("#recordingPlayer").addEventListener("timeupdate", renderPlayerChat);
$("#recordingPlayer").addEventListener("durationchange", renderViewerGraph);
$("#viewerPlot").addEventListener("pointermove", (ev) => {
  const rect = ev.currentTarget.getBoundingClientRect();
  showViewers((ev.clientX - rect.left) / rect.width * $("#recordingPlayer").duration);
});
$("#viewerPlot").addEventListener("pointerleave", () => showViewers());
$("#viewerPeak").addEventListener("click", (ev) => jumpTo(Number(ev.currentTarget.dataset.t)));
$("#viewerPlot").addEventListener("click", (ev) => {
  const rect = ev.currentTarget.getBoundingClientRect();
  jumpTo((ev.clientX - rect.left) / rect.width * $("#recordingPlayer").duration);
});
$("#recordingPlayer").addEventListener("seeked", () => {
  // A newer seek already started before this event ran: it must not complete
  // the current seek/step early.
  if ($("#recordingPlayer").seeking) return;
  finishPlayerSeek();
});
$("#scrubPreview").addEventListener("seeked", () => finishProxySeek());
$("#recordingPlayer").addEventListener("play", () => {
  // Playback drops the paused-frame proxy overlay; the cached timeline strip
  // stays independent and keeps loading while the video plays.
  clearScrubPreview();
  updatePlayToggle();
});
$("#recordingPlayer").addEventListener("pause", () => {
  updatePlayToggle();
  scheduleFilmstrip();
});

const scrubTrack = $("#scrubTrack");
scrubTrack.addEventListener("mouseleave", () => {
  state.lastHoverTime = -1;
});
scrubTrack.addEventListener("pointerdown", (ev) => {
  if (ev.pointerType === "mouse" && ev.button !== 0) return;
  state.scrubbing = true;
  state.stepGoal = null;
  try { scrubTrack.setPointerCapture(ev.pointerId); } catch (_) {}
  $("#recordingPlayer").pause();
  updatePlayToggle();
  const target = scrubFraction(ev) * playerDuration();
  // The scrub proxy follows every pointer move frame by frame; without it
  // fall back to exact (not keyframe) seeks on the main video.
  state.scrubPreviewMode = seekProxyTo(target);
  if (!state.scrubPreviewMode) seekTo(target, true);
  ensureScrubLoop();
  ev.preventDefault();
});
scrubTrack.addEventListener("pointermove", (ev) => {
  if (!state.scrubbing) return;
  const target = scrubFraction(ev) * playerDuration();
  if (state.scrubPreviewMode) {
    if (!seekProxyTo(target)) {
      state.scrubPreviewMode = false;
      seekTo(target, true);
    }
  } else {
    seekTo(target, true);
  }
});
const endScrub = () => {
  if (!state.scrubbing) return;
  state.scrubbing = false;
  if (state.scrubPreviewMode) {
    state.scrubPreviewMode = false;
    scheduleProxySettle(300);
  }
  ensureScrubLoop();
  scheduleFilmstrip();
};
scrubTrack.addEventListener("pointerup", endScrub);
scrubTrack.addEventListener("pointercancel", endScrub);

document.addEventListener("keydown", (e) => {
  if (!$("#playerModal").classList.contains("open")) return;
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  // A focused button must keep its native Space/Enter behaviour. #playToggle is
  // the intentional transport exception; the trim handles are not buttons.
  const target = e.target;
  if (/^(INPUT|TEXTAREA|SELECT|BUTTON)$/.test(target?.tagName || "") || target?.isContentEditable) {
    if (target?.id !== "playToggle") return;
  }
  if (target?.getAttribute?.("role") === "button" && target?.id !== "playToggle") return;
  const v = $("#recordingPlayer");
  const key = e.key.toLowerCase();
  if (e.key === " ") { e.preventDefault(); togglePlay(); }
  else if (e.key === "ArrowLeft") { e.preventDefault(); e.shiftKey ? stepSeconds(-1) : stepFrames(-1); }
  else if (e.key === "ArrowRight") { e.preventDefault(); e.shiftKey ? stepSeconds(1) : stepFrames(1); }
  else if (key === "j") stepSeconds(-1);
  else if (key === "k") { v.pause(); updatePlayToggle(); }
  else if (key === "l") stepSeconds(1);
  else if (e.key === ",") stepFrames(-1);
  else if (e.key === ".") stepFrames(1);
  else if (e.key === "Home") { e.preventDefault(); jumpTo(0); }
  else if (e.key === "End") { e.preventDefault(); jumpTo(playerDuration()); }
  else if (e.key === "+" || e.key === "=") { e.preventDefault(); zoomBy(ZOOM_FACTOR); }
  else if (e.key === "-" || e.key === "_") { e.preventDefault(); zoomBy(1 / ZOOM_FACTOR); }
  else if (e.key === "0") { e.preventDefault(); resetZoom(); }
  else if (key === "f") { e.preventDefault(); zoomToFill(); }
}, true);

$$("[data-close-player]").forEach((el) => el.addEventListener("click", closeRecordingPlayer));
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && $("#playerModal").classList.contains("open")) closeRecordingPlayer();
});
$("#exportStats").addEventListener("click", () => {
  const kind = $("#exportStatsKind").value;
  window.location.href = `/api/stats/export?kind=${encodeURIComponent(kind)}`;
  toast(`${$("#exportStatsKind").selectedOptions[0].textContent} CSV download started`, "success");
});
$("#resetRequests").addEventListener("click", async () => {
  try {
    await api("/api/request-stats/reset", { method: "POST" });
    loadRequestStats();
    toast("Request counters reset", "success");
  } catch (e) { toast(e.message, "error"); }
});
$("#refreshRecs").addEventListener("click", loadRecordings);
let recSearchTimer = 0;
$("#recSearch").addEventListener("input", () => {
  clearTimeout(recSearchTimer);
  recSearchTimer = setTimeout(renderRecordings, 120);
});
$("#saveSettings").addEventListener("click", () => saveSettings());
$("#setFilename").addEventListener("input", renderFilenamePreview);
// The key has its own Verify button, so it is not part of the Save form.
["input", "change"].forEach((evt) => $("#setEulerKey").addEventListener(evt, (e) => {
  e.stopPropagation();
  if (evt === "input") renderEulerKey();
}));
$("#eulerKeyCreators").addEventListener("click", () => go("accounts"));
$("#setEulerKey").addEventListener("keydown", (e) => { if (e.key === "Enter") submitEulerKey(); });
$("#eulerKeyBtn").addEventListener("click", submitEulerKey);
function renderPhoneAccess(p) {
  $("#setPhoneAccess").checked = !!p.enabled;
  $("#phonePair").hidden = !p.enabled;
  $("#phoneQr").hidden = !p.qr;
  $("#phoneHow").hidden = !p.url;
  if (p.qr) $("#phoneQr").src = p.qr;
  $("#phoneUrl").textContent = (p.url || "").split("#")[0];
  $("#phoneCode").textContent = p.code || "";
  $("#phoneStatus").textContent = p.error
    || (p.locked ? "Pairing is locked after 5 wrong codes. Turn Phone access off and on."
    : p.other_urls?.length ? "If that address does not open, try " + p.other_urls.join(" or ")
    : "Windows may ask to let the app through the firewall. Allow it on private networks.");
}
async function loadPhoneAccess() {
  if (state.remote) return; // pairing is managed on the PC
  try { renderPhoneAccess(await api("/api/phone")); } catch (_) {}
}
$("#setPhoneAccess").addEventListener("change", async (e) => {
  const box = e.target, enabled = box.checked;
  box.disabled = true;
  try {
    renderPhoneAccess(await api("/api/phone", { method: "POST", body: JSON.stringify({ enabled }) }));
  } catch (err) {
    box.checked = !enabled;
    toast(err.message || "Could not change Phone access.", "error");
  } finally {
    box.disabled = false;
  }
});
const markSettingsDirty = (e) => {
  if (e.target.matches("input, select, textarea") && e.target.id !== "settingsFilter") updateSettingsDirty();
};
$("#page-settings").addEventListener("input", markSettingsDirty);
$("#page-settings").addEventListener("change", markSettingsDirty);
$("#discardSettings")?.addEventListener("click", () => {
  fillSettings();
  toast("Changes discarded");
});
$("#browseOutput")?.addEventListener("click", async () => {
  const btn = $("#browseOutput");
  const input = $("#setOutput");
  if (!btn || !input || btn.disabled) return;
  const label = btn.querySelector("span");
  btn.disabled = true;
  if (label) label.textContent = "Choosing…";
  try {
    const res = await api("/api/pick-folder", {
      method: "POST",
      body: JSON.stringify({ initial: input.value.trim() }),
    });
    if (res?.path) {
      input.value = res.path;
      input.dispatchEvent(new Event("input", { bubbles: true }));
    }
  } catch (e) {
    toast(e.message || "Could not open the folder picker.", "error");
  } finally {
    btn.disabled = false;
    if (label) label.textContent = "Browse…";
  }
});
let settingsSection = "recording";
function showSettingsSection(name) {
  const changedSection = settingsSection !== name;
  settingsSection = name;
  if (changedSection) playCue("tick");
  $$(".settings-tab").forEach((tab) => {
    const on = tab.dataset.section === name;
    tab.classList.toggle("active", on);
    tab.setAttribute("aria-selected", String(on));
    tab.tabIndex = on ? 0 : -1;
  });
  $$(".settings-panel").forEach((panel) => panel.classList.toggle("active", panel.dataset.panel === name));
  loadEulerUsage();
  if (name === "integrations") loadPhoneAccess();
}
function applySettingsFilter() {
  const input = $("#settingsFilter");
  if (!input) return;
  const q = input.value.trim().toLowerCase();
  const noRes = $("#settingsNoResults");
  if (!q) {
    noRes.hidden = true;
    $$(".settings-panel").forEach((panel) => {
      panel.hidden = false;
      panel.classList.toggle("active", panel.dataset.panel === settingsSection);
    });
    $$(".setting-row, .setting-details").forEach((el) => { el.hidden = false; });
    $$(".setting-details").forEach((d) => {
      if (d.dataset.wasOpen !== undefined) {
        d.open = d.dataset.wasOpen === "1";
        delete d.dataset.wasOpen;
      }
    });
    return;
  }
  let matches = 0;
  $$(".settings-panel").forEach((panel) => {
    let panelMatches = 0;
    panel.querySelectorAll(".setting-details").forEach((d) => {
      const summaryMatch = d.querySelector("summary")?.textContent.toLowerCase().includes(q);
      if (summaryMatch && d.dataset.wasOpen === undefined) d.dataset.wasOpen = d.open ? "1" : "0";
    });
    panel.querySelectorAll(".setting-row").forEach((row) => {
      const match = row.textContent.toLowerCase().includes(q);
      row.hidden = !match;
      if (match) {
        panelMatches++;
        const d = row.closest(".setting-details");
        if (d) {
          if (d.dataset.wasOpen === undefined) d.dataset.wasOpen = d.open ? "1" : "0";
          d.open = true;
        }
      }
    });
    panel.querySelectorAll(".setting-details").forEach((d) => {
      const summaryMatch = d.querySelector("summary")?.textContent.toLowerCase().includes(q);
      const hasVisibleRow = !!d.querySelector(".setting-row:not([hidden])");
      d.hidden = !(summaryMatch || hasVisibleRow);
      if (summaryMatch && !hasVisibleRow) {
        // A summary match shows its matching content rows too.
        d.querySelectorAll(".setting-row").forEach((row) => { row.hidden = false; });
        panelMatches += 1;
      } else if (hasVisibleRow) {
        panelMatches += 1;
      }
    });
    panel.hidden = panelMatches === 0;
    panel.classList.toggle("active", panelMatches > 0);
    matches += panelMatches;
  });
  noRes.hidden = matches > 0;
}
$$(".settings-tab").forEach((tab) => {
  tab.addEventListener("click", () => {
    const f = $("#settingsFilter");
    if (f && f.value) { f.value = ""; applySettingsFilter(); }
    showSettingsSection(tab.dataset.section);
  });
  tab.addEventListener("keydown", (e) => {
    const tabs = $$(".settings-tab");
    const i = tabs.indexOf(tab);
    let next = -1;
    if (e.key === "ArrowDown") next = (i + 1) % tabs.length;
    else if (e.key === "ArrowUp") next = (i - 1 + tabs.length) % tabs.length;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = tabs.length - 1;
    if (next >= 0) { e.preventDefault(); tabs[next].focus(); tabs[next].click(); }
  });
});
$("#settingsFilter")?.addEventListener("input", applySettingsFilter);
$("#settingsFilterClear")?.addEventListener("click", () => {
  const f = $("#settingsFilter");
  if (f) { f.value = ""; applySettingsFilter(); f.focus(); }
});
$("#page-settings")?.addEventListener("click", (e) => {
  const btn = e.target.closest("[data-sound-preview]");
  if (!btn) return;
  if (state.settings.notify_sound === false) {
    toast("Turn on Play sound effects to hear cues during alerts", "warn");
    return;
  }
  playCue(btn.dataset.soundPreview);
});
document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s" && state.page === "settings") {
    e.preventDefault();
    if (settingsIsDirty()) saveSettings();
  }
});
$("#healthBtn").addEventListener("click", async () => {
  try {
    const h = await api("/api/health");
    $("#healthText").textContent = `${h.free_gb} GB free · FFmpeg ${h.ffmpeg_available ? "ready" : "missing"} · ${h.encoder || "cpu"} · ${h.recording_jobs} recording`;
  } catch (e) { toast(e.message, "error"); }
});
$("#backupBtn").addEventListener("click", async () => {
  try { const r = await api("/api/backup", { method: "POST" }); toast(`Backup saved to ${r.path}`, "success"); }
  catch (e) { toast(e.message, "error"); }
});
$("#clearLogs").addEventListener("click", async () => {
  const previous = state.logs;
  state.logs = [];
  renderLogs();
  try { await api("/api/logs/clear", { method: "POST" }); }
  catch (e) { state.logs = previous; renderLogs(); toast(e.message, "error"); }
});
$("#resetSettings").addEventListener("click", async () => {
  if (!await askConfirm({
    title: "Reset all settings?",
    text: "Every setting goes back to its default and is saved right away. Your accounts, recordings and cookies are kept.",
    yes: "Reset settings",
  })) return;
  $("#setOutput").value = "";
  $("#setFilename").value = DEFAULT_FILENAME_TEMPLATE;
  renderFilenamePreview();
  $("#setFfmpeg").value = "ffmpeg";
  $("#setBitrate").value = "";
  $("#setEncoder").value = "auto";
  $("#setAutoRecord").checked = false;
  $("#setNotifyAllLive").checked = false;
  $("#setPoll").value = 90;
  $("#setMax").value = 9;
  $("#setCheckConc").value = 3;
  $("#setGridMax").value = 16;
  $("#setRateSaver").checked = true;
  $("#setOfflineBackoff").value = 900;
  $("#setUseTikrec").checked = true;
  $("#setProxy").value = "";
  $("#setWebhook").value = "";
  $("#setDiscordPresence").checked = false;
  $("#setDiscordClientId").value = "";
  $("#setNotifyLive").checked = true;
  $("#setNotifyStart").checked = false;
  $("#setNotifyFinish").checked = true;
  $("#setNotifyError").checked = true;
  $("#setNotifySound").checked = true;
  $("#setDuration").value = 0;
  $("#setMinFree").value = 5;
  $("#setRetention").value = 0;
  $("#setFingerprintProfile").value = "chrome136";
  $("#setLocale").value = "en-US";
  $("#setHttp2").checked = true;
  $("#setTlsVersion").value = "auto";
  $("#setTimeoutS").value = 15;
  $("#setMinGapMs").value = 500;
  $("#setGapJitterMs").value = 700;
  $("#setJitterProfile").value = "lognormal";
  $("#setJitterCv").value = 0.35;
  $("#setJitterMinS").value = 3;
  $("#setJitterMaxS").value = 25;
  $("#setPhaseSpread").checked = true;
  $("#setSchedulerTick").value = 10;
  $("#setRespectRetryAfter").checked = true;
  $("#setAdaptive").checked = true;
  $("#setMaxDetectDelay").value = 120;
  $("#setHumanWindow").checked = false;
  $("#setUpdateCheck").checked = true;
  $("#setTelemetry").checked = true;
  // No endpoint field exists in the DOM; saveSettings carries the endpoint
  // from state.settings, so clearing it there is what resets it.
  if (state.settings) state.settings.telemetry_endpoint = "";
  $("#setTheme").value = "dark";
  $("#setWindowMaterial").value = "flat";
  await saveSettings("Settings reset to defaults");
});
$("#themeGrid").addEventListener("change", (e) => { $("#setTheme").value = e.target.value; applyTheme(e.target.value); });
$("#setWindowMaterial").addEventListener("change", (e) => applyWindowMaterial(e.target.value));
$("#checkUpdateBtn").addEventListener("click", checkForUpdates);
$("#settingsNotesBtn").addEventListener("click", () => openReleaseNotes({ mode: "current" }));
$("#updateNotesBtn").addEventListener("click", () => openReleaseNotes({ mode: "upcoming" }));
$("#updateInstallBtn").addEventListener("click", () => installUpdate(false));
$("#notesInstallBtn").addEventListener("click", () => installUpdate(false));
$("#notesCloseBtn").addEventListener("click", closeReleaseNotes);
$("#showcaseSetup").addEventListener("click", openShowcaseSetup);
$("#engineQuota").addEventListener("click", openChatSettings);
$$("[data-close-notes]").forEach((el) => el.addEventListener("click", closeReleaseNotes));
$("#askDialog").addEventListener("click", (e) => { if (e.target === e.currentTarget) e.currentTarget.close(); });
$("#recUpdateWait").addEventListener("click", closeRecordingsWarning);
$$("[data-close-recupdate]").forEach((el) => el.addEventListener("click", closeRecordingsWarning));
$("#recUpdateAnyway").addEventListener("click", () => installUpdate(true));
document.addEventListener("keydown", (e) => {
  for (const [id, close] of [
    ["#recordingsDeleteModal", closeRecordingsDeleteModal],
    ["#recordingActionModal", closeRecordingActionModal],
    ["#accountsDeleteModal", closeAccountsDeleteModal],
  ]) {
    const modal = $(id);
    if (!modal?.classList.contains("open")) continue;
    if (e.key === "Tab") { trapModalFocus(e, modal); return; }
    if (e.key === "Escape") { e.stopImmediatePropagation(); close(); return; }  // keep the returned focus
  }
  if (e.key !== "Escape") return;
  if ($("#updateRecordingsModal").classList.contains("open")) closeRecordingsWarning();
  else if ($("#releaseNotesModal").classList.contains("open")) closeReleaseNotes();
});
$("#updateDismissBtn").addEventListener("click", () => {
  updateDismissedVersion = state.update?.latest || "";
  updateDismissed = true;
  $("#updateBanner").hidden = true;
  syncStarBanner();
});
$("#starBannerDismiss").addEventListener("click", dismissStarBanner);
$("#starBanner .btn-star").addEventListener("click", thankForStar);
$$('#feedbackCategoryGrid input[type="radio"]').forEach((r) => {
  r.addEventListener("change", () => setFeedbackCategory(r.value));
});
setFeedbackCategory(state.feedbackCategory);
updateFeedbackCounter();
$("#feedbackMessage").addEventListener("input", () => {
  updateFeedbackCounter();
  if (!$("#feedbackResult").hidden) setFeedbackError("");
});
$("#feedbackSubmit").addEventListener("click", submitFeedback);
$("#feedbackAnother").addEventListener("click", resetFeedbackForm);
$("#feedbackOpenSettings").addEventListener("click", () => go("settings"));
$("#feedbackMessage").addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "Enter") submitFeedback();
});
$("#cookieBannerSetup").addEventListener("click", openCookieHelper);
$("#cookieBannerLater").addEventListener("click", () => {
  cookieWarningDismissed = true;
  applyCookieWarning();
  toast("Without cookies, some live streams may be unavailable.", "warn");
});
$("#cookieHelperStart").addEventListener("click", openCookieHelper);
$("#cookieHelperCancel").addEventListener("click", async () => {
  closeCookieHelper();
  try { await api("/api/cookie-import/cancel", { method: "POST", body: "{}" }); } catch (_) {}
});
$("#cookieHelperSave").addEventListener("click", async () => {
  const btn = $("#cookieHelperSave");
  btn.disabled = true;
  setCookieHelperStatus("Saving cookies…", "");
  try {
    const res = await api("/api/cookie-import/finish", {
      method: "POST",
      body: JSON.stringify({ name: ($("#cookieHelperName").value || "TikTok login").trim() }),
    });
    state.cookieProfiles = res.profiles || [];
    renderCookieProfiles(state.cookieProfiles);
    state.accounts = await api("/api/accounts").then((d) => d.accounts || []);
    renderAccounts();
    applyCookieWarning();
    closeCookieHelper();
    cookieWarningDismissed = true;
    applyCookieWarning();
    toast(`Cookies saved and applied to ${res.assigned} account(s). Re-checking them now…`, "success");
    $$('[data-act="check"]').forEach((b) => b.click());
  } catch (e) {
    setCookieHelperStatus(`Could not save cookies: ${e.message}`, "err");
    btn.disabled = false;
  }
});
$("[data-close-helper]")?.addEventListener("click", () => {
  closeCookieHelper();
  api("/api/cookie-import/cancel", { method: "POST", body: "{}" }).catch(() => {});
});
$("#cookieGateSetup").addEventListener("click", ackCookieGateForHelper);
$("#cookieGateContinue").addEventListener("click", () => ackCookieGate(false));
document.addEventListener("keydown", (e) => {
  if ($("#playerModal").classList.contains("open") || $("#editorModal").classList.contains("open")) return;
  const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName || "")
    || document.activeElement?.isContentEditable;
  if (e.key === "/" && !typing) {
    e.preventDefault();
    // In Multiview the top bar is hidden, so focus the inline add box — but
    // only while Studio is actually visible; state.view persists on other pages.
    if (state.page !== "studio" && state.page !== "accounts") go("accounts");
    const target = (state.page === "studio" && state.view === "grid")
      ? $("#mvAddInput") : $("#quickAdd");
    if (target) target.focus();
  }
  if (e.key === "Escape") {
    document.activeElement?.blur();
  }
  if (e.altKey && e.key >= "1" && e.key <= "8") {
    if ($("#cookieGate")?.classList.contains("open") || $("#cookieHelper")?.classList.contains("open") || $("#askDialog").open) return;
    const btn = document.querySelector(`.nav-item[data-hotkey="${Number(e.key)}"]`);
    if (btn) go(btn.dataset.page);
  }
});

// Keep keyboard focus inside an open dialog so Tab can't walk into the page
// behind the overlay.
document.addEventListener("keydown", (ev) => {
  if (ev.key !== "Tab") return;
  const modal = $("#cookieHelper")?.classList.contains("open") ? $("#cookieHelper")
    : $("#cookieGate")?.classList.contains("open") ? $("#cookieGate")
    : $("#playerModal").classList.contains("open") ? $("#playerModal")
    : $("#editorModal").classList.contains("open") ? $("#editorModal") : null;
  if (!modal) return;
  const focusable = $$('button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])', modal)
    .filter((el) => el.offsetParent !== null);
  if (!focusable.length) return;
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  if (ev.shiftKey && document.activeElement === first) { ev.preventDefault(); last.focus(); }
  else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
});

bootstrap();
