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
  page: "studio",
  hero: null,
  heroToken: 0,
  heroNeedsResume: false,
  heroStreamFailed: false,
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
  // X broadcast chooser + persistent platform switcher. Platforms come from
  // GET /api/platforms; the transient preview is never an account.
  platforms: [],
  platformDefault: "tiktok",
  accountFilter: "all",
  sourceInfo: null,        // {raw, id} while the detected-source hint is shown
  sourceHintTimer: 0,
  choiceRaw: "",
  choiceId: "",
  choiceController: null,  // AbortController for /api/accounts/preview-source
  choiceState: "idle",
  choicePreview: null,     // read-only preview-source result (never an account)
  choiceIndex: 0,
  choiceBusy: false,
  recordingBusy: false,
  audioEnabled: false,
  audioVolume: 1,
  selectedRecordings: new Set(),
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
  filmstripTimer: 0,
  filmstripEpoch: 0,
  filmstripBuilding: false,
  filmstripRebuild: false,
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
    settleTimer: 0,
    settling: false,
    time: null,
  },
  scrubPreviewMode: false,
  scrubRAF: 0,
  scrubToken: 0,
  scrubSeeking: false,
  seekQueue: Promise.resolve(),
  heroController: null,
  tileControllers: {},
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
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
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
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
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
  banner.hidden = !needed;
  const title = $("#cookieBannerTitle");
  if (title) {
    title.textContent = !state.cookieProfiles || !state.cookieProfiles.length
      ? "Cookies are needed for reliable live detection"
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
    toast("Continuing without cookies — some live streams may be unavailable.", "warn");
  }
}

/* --------------------------------------------------------------- updates */
let updateDismissed = false;
// A manual "check now" is answered asynchronously (the POST returns while
// the check runs in the background), so remember the click until a terminal
// state arrives over SSE and surface that outcome as a toast.
let updateCheckRequested = false;

function applyUpdateStatus(update) {
  if (!update) return;
  state.update = update;
  if (update.state === "error" && updateCheckRequested) {
    updateCheckRequested = false;
    toast(update.error || "Could not check for updates. Try again later.", "error");
  } else if (update.state === "up_to_date" && updateCheckRequested) {
    updateCheckRequested = false;
    toast("You're up to date", "success");
  } else if (update.state === "available") {
    updateCheckRequested = false;
  }
  const banner = $("#updateBanner");
  if (!banner) return;
  if (!update.available || updateDismissed) {
    banner.hidden = true;
    return;
  }
  banner.hidden = false;
  banner.classList.remove("is-error");
  const kind = update.upgrade_type ? ` (${update.upgrade_type})` : "";
  $("#updateTitle").textContent = `New update: v${update.latest || update.tag || ""}${kind}`;
  $("#updateDetail").textContent = update.state === "installing"
    ? "Installing the signed update…"
    : "Install and restart applies the signed update; Open release downloads it manually.";
  $("#updateOpenBtn").href = update.url
    || "https://github.com/fervids/Live-Recorder-Studio/releases/latest";
}

async function installUpdate() {
  const btn = $("#updateInstallBtn");
  const openBtn = $("#updateOpenBtn");
  if (btn) btn.disabled = true;
  if (openBtn) openBtn.style.pointerEvents = "none";
  $("#updateDetail").textContent = "Downloading the signed update…";
  try {
    await api("/api/update/install", { method: "POST", body: "{}" });
    toast("Update installed — restarting…", "success");
  } catch (e) {
    if (btn) btn.disabled = false;
    if (openBtn) openBtn.style.pointerEvents = "";
    $("#updateDetail").textContent = "A newer version is available.";
    // Builds without signed updates (development/portable without the
    // updater) fall back to the manual release download.
    if (/not available in this build/i.test(e.message || "")) {
      toast("Signed install isn't available in this build — opening the release page.", "warn");
      const url = state.update?.url || openBtn?.href;
      if (url) window.open(url, "_blank", "noopener");
    } else {
      toast(e.message || "Update install failed.", "error");
    }
  }
}

async function refreshUpdateStatus() {
  try { applyUpdateStatus((await api("/api/update/status")).update); } catch (_) {}
}

async function checkForUpdates() {
  updateCheckRequested = true;
  toast("Checking for updates…", "info");
  try {
    applyUpdateStatus((await api("/api/update/check", { method: "POST" })).update);
  } catch (e) { updateCheckRequested = false; toast(e.message, "error"); }
}

/* -------------------------------------------------------------- test build */
// A test build (testing branch / TLR_TEST_BUILD=1) announces itself: sidebar
// tag + persistent banner + window title. Nothing here can be dismissed: the
// point is that nobody mistakes a test build for a release.
const TEST_BUILD_TITLE = "TEST BUILD — TikTok Live Recorder — Studio";
const RELEASE_TITLE = "TikTok Live Recorder — Studio";

function applyTestBuild(isTest) {
  const tag = $("#testBuildTag");
  if (tag) tag.hidden = !isTest;
  const banner = $("#testBuildBanner");
  if (banner) banner.hidden = !isTest;
  document.title = isTest ? TEST_BUILD_TITLE : RELEASE_TITLE;
}

let audioCtx = null;
function playBeep(kind = "info") {
  if (state.settings.notify_sound === false) return;
  try {
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return;
    audioCtx = audioCtx || new AC();
    if (audioCtx.state === "suspended") audioCtx.resume();
    const osc = audioCtx.createOscillator();
    const gain = audioCtx.createGain();
    osc.type = "sine";
    osc.frequency.value = kind === "error" ? 330 : kind === "live" ? 880 : 660;
    const now = audioCtx.currentTime;
    gain.gain.setValueAtTime(0.0001, now);
    gain.gain.exponentialRampToValueAtTime(0.12, now + 0.02);
    gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.28);
    osc.connect(gain); gain.connect(audioCtx.destination);
    osc.start(now); osc.stop(now + 0.3);
  } catch (_) {}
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
function recButtonText(acc) {
  const s = recStatus(acc);
  if (s === "stopping") return "Stopping…";
  if (s === "converting") return "Converting…";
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
};

// The fullscreen Multiview shell belongs to the Studio page only. Leaving it
// in "mv" on other pages hides navigation and makes them impossible to exit.
function syncShell() {
  document.body.classList.toggle("mv", state.page === "studio" && state.view === "grid");
}

function go(page) {
  if (state.page === "settings" && page !== "settings"
      && $("#settingsDirty")?.textContent
      && !confirm("Settings have unsaved changes. Leave without saving?")) return;
  state.page = page;
  $$(".nav-item").forEach((b) => {
    const active = b.dataset.page === page;
    b.classList.toggle("active", active);
    if (active) b.setAttribute("aria-current", "page");
    else b.removeAttribute("aria-current");
  });
  $$(".page").forEach((p) => p.classList.toggle("active", p.id === `page-${page}`));
  $(".content").scrollTop = 0;
  syncShell();
  const [title, sub] = PAGE_META[page] || ["", ""];
  $("#pageTitle").textContent = title;
  $("#pageSub").textContent = sub;
  if (page === "accounts") renderAccounts();
  if (page === "recordings") loadRecordings();
  if (page === "cookies") { resetCookieForm(); loadCookieProfiles(); }
  if (page === "stats") { renderStats(); loadRequestStats(); }
  if (page === "activity") renderLogs();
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
  if (document.hidden || state.page !== "studio") return;
  if (state.view === "grid") {
    gridSignature = "";
    renderStrip();
  } else {
    renderHero();
    renderStrip();
    if (state.hero && (state.heroNeedsResume || (!heroStreamActive() && currentHero()?.live))) {
      resumeHero();
    }
  }
});

/* ------------------------------------------------------------------ player */
function destroyPlayer() {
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
  $("#heroStage").classList.remove("playing", "portrait", "connecting");
  $("#heroSpinner").classList.remove("on");
}

// One preview config per transport, shared by the hero and every Multiview
// tile. Keeping latency chasing on the FLV loader and the low-latency HLS
// tuning in one place avoids drifting behaviour between the two views.
const PREVIEW_RETRY_MAX = 6;
const previewRetryDelay = (retries) => Math.min(8000, 400 * Math.pow(1.6, retries));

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

function hlsPreviewConfig() {
  return {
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
}

function startFlv(url, retries = 0) {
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
    if (type !== mpegts.ErrorTypes.NETWORK_ERROR || state.player !== player) return;
    $("#heroHint").textContent = "Stream error · reconnecting…";
    setTimeout(() => {
      if (state.player !== player || !studioVisible() || state.view !== "hero") return;
      destroyPlayer();  // detach the old loader before creating a new one
      const acc = currentHero();
      if (!acc || !acc.live || retries >= PREVIEW_RETRY_MAX) {
        $("#heroSpinner").classList.remove("on");
        $("#heroStage").classList.remove("connecting");
        state.heroStreamFailed = true;
        $("#heroHint").textContent = "No playable stream — check again";
        renderHero();
        return;
      }
      // Re-fetch /api/preview instead of replaying the same CDN URL: a stream
      // that ended needs fresh URLs, and the old loader is already gone.
      playHero(acc, state.quality, true, retries + 1);
    }, previewRetryDelay(retries));
  });
}

function startHls(url, retries = 0) {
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
      if (!data.fatal || state.hls !== hls) return;
      $("#heroHint").textContent = "HLS error · retrying…";
      setTimeout(() => {
        if (state.hls !== hls || !studioVisible() || state.view !== "hero") return;
        destroyPlayer();  // detach the old loader before creating a new one
        const acc = currentHero();
        if (!acc || !acc.live || retries >= PREVIEW_RETRY_MAX) {
          $("#heroSpinner").classList.remove("on");
          $("#heroStage").classList.remove("connecting");
          state.heroStreamFailed = true;
          $("#heroHint").textContent = "No playable stream — check again";
          renderHero();
          return;
        }
        playHero(acc, state.quality, true, retries + 1);
      }, previewRetryDelay(retries));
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
    if (res.mode === "flv") startFlv(res.url, retries);
    else if (res.mode === "hls") startHls(res.url, retries);
    else throw new Error("Unsupported preview mode");
    $("#heroHint").textContent = `${res.quality || "Auto"} · ${res.mode.toUpperCase()} · ${state.audioEnabled ? "audio on" : "muted"}`;
    if (res.qualities) renderQualities(res.qualities, quality);
  } catch (e) {
    if (e?.name === "AbortError" || gen !== state.heroToken || state.heroController !== controller) return;
    // A synchronous failure after startFlv/startHls may have created a partial
    // stream; always tear it down before presenting no playable stream.
    if (gen === state.heroToken && state.heroController === controller) {
      destroyPlayer();
    }
    $("#heroSpinner").classList.remove("on");
    $("#heroStage").classList.remove("connecting");
    state.heroStreamFailed = true;
    $("#heroHint").textContent = "No playable stream — check again";
    renderHero();
    toast(`Preview: ${e?.message || "playback failed"}`, "warn");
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
  $("#heroPill").textContent = "LIVE";
  $("#heroPill").classList.add("on");
  $("#heroStage").classList.add("playing");
  $("#heroStage").classList.remove("connecting");
  $("#heroSpinner").classList.remove("on");
  fitHeroStage();
});
$("#hero").addEventListener("waiting", () => $("#heroSpinner").classList.add("on"));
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

function renderHero() {
  const acc = currentHero();
  const pill = $("#heroPill");
  const stage = $("#heroStage");
  const ambient = acc ? (acc.cover || acc.avatar || "") : "";
  if (ambient) {
    stage.style.setProperty("--ambient", `url(${JSON.stringify(ambient)})`);
    stage.classList.add("has-ambient");
  } else {
    stage.style.removeProperty("--ambient");
    stage.classList.remove("has-ambient");
  }
  if (!acc) {
    $("#heroName").textContent = "No stream selected";
    $("#heroSub").textContent = "Add an account and check if they are live";
    pill.textContent = "OFFLINE";
    pill.classList.remove("on");
    ["heroRecord", "heroCheck", "heroTiktok", "quality", "fullscreenBtn"]
      .forEach((id) => { $(`#${id}`).disabled = true; });
    $("#heroTiktok").title = "";
    $("#heroHint").textContent = "Muted preview · click the speaker to listen";
    $("#ovViewers").textContent = "0";
    $("#ovLikes").textContent = "0";
    $("#ovQuality").textContent = "—";
    stage.classList.remove("connecting");
    $("#heroSpinner").classList.remove("on");
    return;
  }
  ["heroRecord", "heroCheck", "heroTiktok", "quality", "fullscreenBtn"]
    .forEach((id) => { $(`#${id}`).disabled = false; });
  pill.textContent = state.heroStreamFailed ? "NO SIGNAL" : acc.live ? "LIVE" : "OFFLINE";
  pill.classList.toggle("on", !!acc.live && !state.heroStreamFailed);
  $("#heroName").textContent = `@${acc.username}`;
  $("#heroSub").textContent = acc.title || (acc.live ? "Live now" : acc.error || "Not live right now");
  $("#ovViewers").textContent = fmtNum(acc.viewers);
  $("#ovLikes").textContent = fmtNum(acc.likes);
  $("#ovQuality").textContent = $("#quality").selectedOptions[0]?.textContent?.split(" · ")[0] || "—";

  const btn = $("#heroRecord");
  const audio = $("#audioToggle");
  audio.textContent = state.audioEnabled ? "🔊" : "🔇";
  audio.title = state.audioEnabled ? "Mute live audio" : "Enable live audio";
  audio.setAttribute("aria-label", audio.title);
  audio.setAttribute("aria-pressed", String(state.audioEnabled));
  audio.classList.toggle("active", state.audioEnabled);
  const recording = isRecording(acc);
  const busy = isBusy(acc);
  const status = recStatus(acc);
  btn.disabled = busy || (!acc.live && !recording);
  btn.title = !acc.live && !recording ? "Account is offline — check live first" : "";
  btn.classList.toggle("recording", recording);
  btn.classList.toggle("busy", busy);
  // Job ticks call renderHero several times a second. Replacing innerHTML
  // recreates the button's children on every tick and can swallow a click.
  const btnHtml = busy
    ? `<span class="rec-dot"></span> ${status === "stopping" ? "Stopping…" : "Converting…"}`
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

function setView(view) {
  state.view = view;
  try { localStorage.setItem("tk.view", view); } catch (_) {}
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
    if (state.heroNeedsResume) {
      resumeHero();
    } else if (state.hero) {
      try { $("#hero").play().catch(() => {}); } catch (_) {}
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

function destroyGridPlayers() {
  Object.values(state.gridPlayers || {}).forEach((p) => {
    try { p.pause(); p.unload(); p.detachMediaElement(); p.destroy(); } catch (_) {}
  });
  state.gridPlayers = {};
  // Cancel preview fetches that were still in flight for tiles being torn down.
  Object.values(state.tileControllers || {}).forEach((c) => {
    try { c.abort(); } catch (_) {}
  });
  state.tileControllers = {};
}

// The number of Multiview tiles allowed to *autoplay* at once. Every player
// decodes a live feed and lays claim to GPU/surface memory; beyond a machine-
// specific count the Chromium renderer itself can die — and with it the whole
// window, since the app shuts its API down when the UI closes. Live accounts
// past this cap still render as click-to-play placeholders, so the cap is
// about concurrent decoders, not about how many feeds you can see.
function gridPlayerLimit() {
  const raw = Number(state.settings && state.settings.grid_max_tiles) || 4;
  return Math.max(1, Math.min(9, raw));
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
  // hero feed), so it stays at the old decorative display cap of 9.
  const live = allLive.slice(0, 9);

  const sig = live.length
    ? live.map((a) => userKey(a.username)).sort().join("|")
    : (state.accounts.length ? "empty:offline" : "empty:no-accounts");
  const orderSig = live.map((a) => userKey(a.username)).join("|");
  const hasStrip = strip.querySelector(".tile:not(.video), .strip-empty");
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
    return;
  }
  stripSig = sig;
  stripOrderSig = orderSig;

  destroyGridPlayers();
  strip.innerHTML = "";
  if (!state.accounts.length) {
    strip.innerHTML = `<div class="strip-empty">No accounts yet — add a @username in the top bar.</div>`;
    return;
  }
  if (!live.length) {
    strip.innerHTML = `<div class="strip-empty">No one is live right now. Enable auto-record and the recorder will catch them.</div>`;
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
      <div class="tile-meta">${pending ? "Checking TikTok…" : "Added — not live yet"}</div>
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
      <button data-play title="Play this live feed (pauses the weakest tile)">▶</button>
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
    n.addEventListener("click", () => {
      setView("hero");
      playHero(acc, 0, true);
    })
  );
  return el;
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
  // then free the slot so the next render draws it as a paused placeholder.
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

function isGridPaused(name) {
  return state.gridPaused.has(userKey(name));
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
    strip.innerHTML = `<div class="strip-empty">No one is live right now. Add an @username above to check them here — Multiview plays up to ${gridPlayerLimit()} live feeds at once, further feeds stay paused until clicked.</div>`;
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
        <button data-pause title="Pause this feed">❚ ❚</button>
        <button data-rec class="${isRecording(acc) ? "rec" : ""}" ${isBusy(acc) ? "disabled" : ""}>${recButtonText(acc)}</button>
        <button data-expand>Expand</button>
      </div>
      <div class="expand-hint" data-expand title="Open in hero player"></div>
      <div class="tile-body">
        <div class="tile-name">@${esc(acc.username)}</div>
        <div class="tile-meta">${fmtNum(acc.viewers)} watching</div>
      </div>`;
    strip.appendChild(el);

    el.querySelectorAll("[data-expand]").forEach((n) =>
      n.addEventListener("click", () => {
        setView("hero");
        playHero(acc, 0, true);
      })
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
    startTilePlayer(acc, el.querySelector("video"), el);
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
      rec.disabled = isBusy(acc);
    }
    const badge = el.querySelector(".tile-badge");
    if (badge && !el.classList.contains("is-reconnecting") && !el.classList.contains("is-error")) {
      badge.classList.toggle("rec", isRecording(acc));
      badge.innerHTML = `<i></i>${isRecording(acc) ? "REC" : "LIVE"}`;
    }
    el.classList.toggle("active", state.hero?.username === acc.username);
  });
}

async function startTilePlayer(acc, video, tile, retries = 0) {
  if (!studioVisible()) return;
  const gen = gridSignature;
  const controller = new AbortController();
  state.tileControllers[acc.username] = controller;
  const current = () => state.tileControllers[acc.username] === controller;
  try {
    const res = await api(`/api/preview/${encodeURIComponent(acc.username)}?q=0`,
      { signal: controller.signal });
    // The strip may have been rebuilt while the preview request was in flight.
    if (gen !== gridSignature || !tile.isConnected || !current()) return;
    if (res.error) throw new Error(res.error);
    if (res.mode === "hls") {
      if (window.Hls && Hls.isSupported()) {
        const hls = new Hls(hlsPreviewConfig());
        hls.loadSource(res.url);
        hls.attachMedia(video);
        hls.on(Hls.Events.MANIFEST_PARSED, () => video.play().catch(() => {}));
        const entry = { destroy: () => hls.destroy(), pause: () => video.pause(), unload: () => {}, detachMediaElement: () => {} };
        state.gridPlayers[acc.username] = entry;
        hls.on(Hls.Events.ERROR, (_e, data) => {
          if (!data.fatal || state.gridPlayers[acc.username] !== entry || !tile.isConnected || !current()) return;
          tileStatus(tile, "reconnecting…");
          setTimeout(() => {
            if (state.gridPlayers[acc.username] !== entry || !tile.isConnected || !current()) return;
            try { hls.destroy(); } catch (_) {}
            delete state.gridPlayers[acc.username];
            if (retries >= 5) { tileStatus(tile, "no signal", true); return; }
            startTilePlayer(acc, video, tile, retries + 1);
          }, previewRetryDelay(retries));
        });
      } else {
        video.src = res.url;
        video.play().catch(() => {});
        state.gridPlayers[acc.username] = { destroy: () => {}, pause: () => video.pause(), unload: () => {}, detachMediaElement: () => {} };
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
      // The proxy reconnects upstream itself, but a dead CDN URL or a client
      // that gave up still needs a fresh preview URL rather than a frozen tile.
      player.on(mpegts.Events.ERROR, (type) => {
        if (type !== mpegts.ErrorTypes.NETWORK_ERROR) return;
        if (state.gridPlayers[acc.username] !== player || !tile.isConnected || !current()) return;
        tileStatus(tile, "reconnecting…");
        setTimeout(() => {
          if (state.gridPlayers[acc.username] !== player || !tile.isConnected || !current()) return;
          try { player.pause(); player.unload(); player.detachMediaElement(); player.destroy(); } catch (_) {}
          delete state.gridPlayers[acc.username];
          if (retries >= 5) {
            tileStatus(tile, "no signal", true);
            return;
          }
          startTilePlayer(acc, video, tile, retries + 1);
        }, previewRetryDelay(retries));
      });
    }
    video.addEventListener("loadedmetadata", () => {
      if (video.videoWidth && video.videoHeight) {
        tile.classList.toggle("portrait", video.videoHeight > video.videoWidth * 1.05);
      }
    });
    video.addEventListener("playing", () => {
      const fb = tile.querySelector(".tile-fallback");
      if (fb) fb.style.display = "none";
      tile.classList.remove("is-reconnecting", "is-error");
      const badge = tile.querySelector(".tile-badge");
      if (badge) { badge.classList.remove("rec"); badge.innerHTML = "<i></i>LIVE"; }
    });
  } catch (e) {
    if (e?.name === "AbortError" || gen !== gridSignature || !tile.isConnected || !current()) return;
    tileStatus(tile, "no signal", true);
    // Keep the controller alive on success: the error handlers below use it to
    // ignore events from a player that has since been superseded.
    if (current()) delete state.tileControllers[acc.username];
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

function accountRowDeltaKey(acc) {
  // Exactly the fields a row renders. Job ticks stream elapsed/bytes through
  // the accounts payload; those are not in the key, so a recording in
  // progress no longer makes the accounts page rebuild rows every ~0.5s.
  return [
    acc.nickname, acc.title, acc.room_id, Boolean(acc.live),
    Number(acc.viewers || 0), Number(acc.last_checked || 0),
    (acc.tags || []).join(), String(acc.notes || ""), Number(acc.priority || 0),
    Number(acc.cookie_profile ?? 0), Boolean(acc.auto_record), acc.avatar_cached || "", acc.avatar || "",
    acc.cookie_status || "", acc.platform || "",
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
    return `<span class="cookie-chip bad" data-act="cookies" role="button" tabindex="0" title="Cookies need attention — auto-record is paused. Click to re-check cookies">${label}</span>`;
  }
  return `<span class="cookie-chip dim" title="Cookie status could not be determined">cookie ?</span>`;
}

function buildAccountRow(acc, idx) {
  const row = document.createElement("div");
  row.className = "acc-row";
  row.draggable = true;
  row.dataset.username = acc.username;
  row.dataset.idx = String(idx);
  const recording = isRecording(acc);
  const anyAuto = state.accounts.some((a) => a.auto_record);
  const master = !!state.settings.auto_record;
  row.innerHTML = `
      <div class="acc-grip" title="Drag to reorder">
        <svg viewBox="0 0 16 16"><path d="M6 4h.01M6 8h.01M6 12h.01M10 4h.01M10 8h.01M10 12h.01" stroke-width="2"/></svg>
      </div>
      <div class="acc-id">
        <div class="avatar">${avatarHtml(acc)}</div>
        <div class="acc-text">
          <div class="acc-name">@${esc(acc.username)} ${cookieBadge(acc)} ${platformChip(acc)}</div>
          <div class="acc-sub">${esc(acc.nickname || acc.title || (acc.room_id ? `room ${acc.room_id}` : "not checked yet"))}</div>
        </div>
      </div>
      <div>
        <span class="status-chip ${acc.live ? "live" : ""}">
          <span class="sdot"></span>${acc.live ? "LIVE" : "offline"}
        </span>
      </div>
      <div class="num">${acc.live ? fmtNum(acc.viewers) : "—"}</div>
      <div class="acc-sub acc-checked" data-checked="${Number(acc.last_checked) || 0}"
           title="${Number(acc.last_checked) ? esc(new Date(Number(acc.last_checked) * 1000).toLocaleString()) : "Never checked"}">${fmtLastChecked(acc.last_checked)}</div>
      <div class="acc-sub account-details" tabindex="0" role="button"
           title="${esc(acc.notes || "")}${acc.notes ? " · " : ""}Double-click to edit tags, notes &amp; priority"
           aria-label="Edit tags, notes and priority for @${esc(acc.username)}">${esc((acc.tags || []).join(" · ") || "no tags")} · P${Number(acc.priority || 0)} · CP${Number(acc.cookie_profile ?? 0)} <span class="acc-edit-hint">✎</span></div>
      <div>
        <label class="switch${anyAuto && !master && acc.auto_record ? " warn" : ""}"
               title="${anyAuto && !master && acc.auto_record ? "Master auto-record is OFF in Settings — this toggle will not record" : "Auto-record when live"}">
          <input type="checkbox" ${acc.auto_record ? "checked" : ""} data-auto="${esc(acc.username)}"/>
          <i></i>
        </label>
      </div>
      <div class="acc-actions">
        <button class="mini-btn" data-act="check">Check</button>
        <button class="mini-btn ${recording ? "danger" : ""}" data-act="record" ${isBusy(acc) ? "disabled" : ""}>
          ${recButtonText(acc)}
        </button>
        <button class="mini-btn danger" data-act="remove" aria-label="Remove @${esc(acc.username)}">✕</button>
      </div>`;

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
    row.querySelector('[data-act="remove"]').addEventListener("click", async () => {
      if (!confirm(`Remove @${acc.username} from tracking? This cannot be undone.`)) return;
      try {
        await api(`/api/accounts/${encodeURIComponent(acc.username)}`, { method: "DELETE" });
      } catch (e) { toast(e.message, "error"); return; }
      if (state.hero?.username === acc.username) { destroyPlayer(); state.hero = null; renderHero(); }
      toast(`Removed @${acc.username}`);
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
    const details = row.querySelector(".account-details");
    details.addEventListener("dblclick", editAccountDetails);
    details.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); editAccountDetails(); }
    });
    async function editAccountDetails() {
      const tags = prompt("Tags (comma separated):", (acc.tags || []).join(", "));
      if (tags === null) return;
      const notes = prompt("Private note:", acc.notes || "");
      if (notes === null) return;
      const priorityRaw = prompt("Priority (0-100):", String(acc.priority || 0));
      if (priorityRaw === null) return;  // cancelling must not wipe priority
      const priority = Math.max(0, Math.min(100, Number(priorityRaw) || 0));
      try {
        await api(`/api/accounts/${encodeURIComponent(acc.username)}`, {
          method: "PATCH",
          body: JSON.stringify({
            tags: tags.split(",").map((t) => t.trim()).filter(Boolean),
            notes,
            priority,
          }),
        });
        toast("Account details saved", "success");
      } catch (e) { toast(e.message, "error"); }
    }

    // Row wiring that incremental updates rely on: each freshly built row
    // carries its own handlers, so repeated renderAccountsChanged() calls
    // never accumulate duplicates.
    row.addEventListener("dragstart", (e) => {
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
      if (!dragName || dragName === row.dataset.username) return;
      const order = state.accounts.map((a) => a.username);
      const snapshot = state.accounts.slice();
      const from = order.indexOf(dragName);
      const to = order.indexOf(row.dataset.username);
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
    });
    return row;
}

function renderAccountsHint() {
  const anyAuto = state.accounts.some((a) => a.auto_record);
  const master = !!state.settings.auto_record;
  const hint = $("#accountsHint");
  if (!hint) return;
  hint.textContent =
    anyAuto && !master
      ? "Auto-record is on for some accounts — enable the master switch in Settings."
      : "Choose which accounts should be recorded automatically";
  hint.classList.toggle("warn-text", anyAuto && !master);
}

function renderAccounts() {
  const list = $("#accountsList");
  if (!list) return;
  renderPlatformFilters();
  list.innerHTML = "";
  const filter = state.accountFilter;
  const visible = filter === "all"
    ? state.accounts
    : state.accounts.filter((a) => (a.platform || "tiktok") === filter);
  const empty = $("#accountsEmpty");
  empty.classList.toggle("on", !visible.length);
  if (!visible.length && filter !== "all" && state.accounts.length) {
    empty.innerHTML = "<strong>No accounts on this platform</strong><span>Choose “All” to see every account.</span>";
  } else {
    empty.innerHTML = "<strong>No accounts yet</strong><span>Add a @username above to start tracking.</span>";
  }
  updateNavBadges();
  renderAccountsHint();
  visible.forEach((acc, idx) => list.appendChild(buildAccountRow(acc, idx)));
}

// Job ticks (elapsed/bytes) tick the accounts payload without changing what a
// row displays (live, viewers, last check, tags, toggle). Only rows whose
// visible content changed are swapped in place — the whole list never
// rebuilds on the ~0.5s broadcast cadence, so the page no longer flashes
// while recording.
function renderAccountsChanged(prev, next) {
  const list = $("#accountsList");
  // A platform filter shows a subset: incremental index-based updates cannot
  // reliably map a hidden/revealed row, so rebuild while filtered.
  if (state.accountFilter !== "all") { renderAccounts(); return; }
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
}

async function toggleRecord(acc) {
  const status = recStatus(acc);
  if (status === "stopping") {
    toast(`@${acc.username} is already stopping…`);
    return;
  }
  if (status === "converting") {
    toast(`@${acc.username} is still converting the last file…`);
    return;
  }
  const recording = isRecording(acc);
  let previous = null;
  try {
    if (recording) {
      // optimistic: never leave the button saying "Stop" after a stop click
      previous = { recording: acc.recording, job_status: acc.job_status };
      acc.recording = false;
      acc.job_status = "stopping";
      renderAll();
      const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/stop`, { method: "POST" });
      if (res && res.account) Object.assign(acc, res.account);
      toast(`Stopping @${acc.username}…`);
    } else {
      const res = await api(`/api/accounts/${encodeURIComponent(acc.username)}/record`, { method: "POST" });
      if (res && res.account) Object.assign(acc, res.account);
      if (res && res.account && res.account.job_status === "converting") {
        toast(`@${acc.username} is still converting the last file…`);
      } else {
        toast(`Recording @${acc.username}`, "success");
      }
    }
  } catch (e) {
    if (previous) Object.assign(acc, previous);  // the server never stopped it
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
    wrap.innerHTML = '<div class="empty-mini">No active recordings.<br/>Pick a live account and hit record.</div>';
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
  wrap.innerHTML = "";
  if (!state.accounts.length) {
    wrap.innerHTML = '<div class="empty-mini">Add an account to watch it here.</div>';
    return;
  }
  state.accounts.forEach((acc) => {
    const row = document.createElement("button");
    row.type = "button";
    row.className = "watch-row" + (state.hero?.username === acc.username ? " active" : "");
    row.setAttribute("aria-label", `${acc.username}, ${acc.live ? "live, play" : "offline"}`);
    row.innerHTML = `
      <span class="watch-dot ${acc.live ? "live" : ""}" aria-hidden="true"></span>
      <span class="watch-name">@${esc(acc.username)}</span>
      <span class="watch-viewers">${acc.live ? fmtNum(acc.viewers) : ""}</span>`;
    row.addEventListener("click", () => {
      go("studio");
      if (acc.live) playHero(acc, 0);
      else toast(`@${acc.username} is offline`, "warn");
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
  $("#navCookies").textContent = String(list.length);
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
      <div class="cookie-meta">${keyCount != null ? `${keyCount} keys · ` : ""}${p.has_session ? "session ✓" : '<b class="warn-text">no session</b>'}</div>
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
        $("#cookieFormTitle").textContent = `${p.name} — values hidden (read-only)`;
        $("#cookieCancel").hidden = false;
        $("#cookieAdd").disabled = true;
        toast(`Cookies for "${p.name}" cannot be displayed here — read-only.`, "warn");
        return;
      }
      // Accept both the flat and profile-wrapped reveal response shapes.
      const revealed = detail?.profile || detail || {};
      const cookies = revealed.cookies;
      if (!cookies || typeof cookies !== "object" || Array.isArray(cookies)) {
        $("#cookieFormTitle").textContent = `${p.name} — values unavailable (read-only)`;
        $("#cookieCancel").hidden = false;
        $("#cookieAdd").disabled = true;
        toast(`Cookies for "${p.name}" are unavailable — read-only.`, "warn");
        return;
      }
      // Reuse the form below the list instead of a plain prompt full of tokens.
      $("#cookieName").value = p.name || "";
      $("#cookieJson").value = JSON.stringify(cookies, null, 2);
      $("#cookieFormTitle").textContent = `Edit profile — ${p.name}`;
      $("#cookieAdd").textContent = "Save profile";
      $("#cookieAdd").disabled = false;
      $("#cookieAdd").dataset.editIndex = String(p.index);
      $("#cookieCancel").hidden = false;
      $("#cookieJson").focus();
    });
    row.querySelector("[data-del]").addEventListener("click", async () => {
      if (!confirm(`Delete cookie profile "${p.name}"? Accounts using it will move to profile 0.`)) return;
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
    // Drop selections for files that disappeared on disk since the last load.
    const paths = new Set(state.recordings.map((r) => r.path));
    [...state.selectedRecordings].forEach((path) => {
      if (!paths.has(path)) state.selectedRecordings.delete(path);
    });
    renderRecordings();
  } catch (e) {
    if (token === state.recordingsToken) toast(e.message, "error");
  }
}

function renderRecordings() {
  const q = ($("#recSearch").value || "").toLowerCase();
  const list = state.recordings
    .filter((r) => r.name.toLowerCase().includes(q))
    .sort((a, b) => {
      const sort = $("#recSort").value;
      if (sort === "oldest") return (a.mtime || 0) - (b.mtime || 0);
      if (sort === "largest") return (b.size || 0) - (a.size || 0);
      if (sort === "smallest") return (a.size || 0) - (b.size || 0);
      return (b.mtime || 0) - (a.mtime || 0);
    });
  const total = list.reduce((s, r) => s + (r.size || 0), 0);
  $("#recMeta").textContent = `${list.length} files · ${fmtBytes(total)}`;
  // Bulk actions must never touch a recording hidden by the search filter.
  const visible = new Set(list.map((r) => r.path));
  [...state.selectedRecordings].forEach((path) => {
    if (!visible.has(path)) state.selectedRecordings.delete(path);
  });
  $("#recSelectAll").checked = list.length > 0 && list.every((r) => state.selectedRecordings.has(r.path));
  updateRecordingBulkActions();
  const table = $("#recTable");
  table.innerHTML = "";
  if (!list.length) {
    table.innerHTML = q
      ? `<div class="empty-mini">No recordings match “${esc($("#recSearch").value)}”. <button class="mini-btn" id="recClearSearch">Clear search</button></div>`
      : '<div class="empty-mini">No recordings yet.</div>';
    $("#recClearSearch")?.addEventListener("click", () => {
      $("#recSearch").value = "";
      renderRecordings();
    });
    return;
  }
  list.forEach((rec) => {
    const row = document.createElement("div");
    row.className = "rec-row";
    row.dataset.path = rec.path;  // lets a finished thumbnail update only this row
    const when = new Date((rec.mtime || 0) * 1000).toLocaleString();
    const selected = state.selectedRecordings.has(rec.path);
    // Server-side thumbnails (ffmpeg) are reliable and cached; fall back to the
    // on-demand thumb route when the list arrived before the sidecar finished.
    const thumbnail = rec.thumbnail
      || state.thumbnailCache.get(rec.path)
      || `/api/recordings/thumb?path=${encodeURIComponent(rec.path)}`;
    const meta = rec.metadata || {};
    const metaLine = [meta.nickname ? `@${meta.nickname}` : "", meta.title || ""]
      .filter(Boolean)
      .join(" · ");
    row.innerHTML = `
      <label class="rec-check"><input type="checkbox" data-select ${selected ? "checked" : ""}/></label>
      <div class="rec-thumb">${thumbnail ? `<img src="${esc(thumbnail)}" alt="" width="64" height="48" />` : '<span>▶</span>'}</div>
      <div>
        <div class="rec-name">${esc(rec.name)}</div>
        <div class="rec-sub">${esc(when)}${metaLine ? ` · ${esc(metaLine)}` : ""}${rec.faststart === false ? ' · <b class="warn-text">not seekable</b>' : ""}</div>
      </div>
      <div class="num">${fmtBytes(rec.size)}</div>
      <div class="rec-sub">${esc(rec.path.split("\\").slice(-2, -1)[0] || "")}</div>
      <div class="rec-actions">
        <button class="mini-btn" data-repair title="Re-encode to remove long frozen frames caused by timestamp jumps">Repair</button>
        ${rec.faststart === false ? '<button class="mini-btn" data-optimize title="Remux without re-encoding so seeking works">Optimize</button>' : ""}
        <button class="mini-btn edit-action" data-edit title="Trim and save a new clip">Edit</button>
        <button class="mini-btn" data-play>Open</button>
        <button class="mini-btn" data-reveal>Reveal</button>
        <button class="mini-btn danger" data-del>Delete</button>
      </div>`;
    row.querySelector("[data-select]").addEventListener("change", (e) => {
      if (e.target.checked) state.selectedRecordings.add(rec.path);
      else state.selectedRecordings.delete(rec.path);
      updateRecordingBulkActions();
    });
    row.querySelector("[data-repair]").addEventListener("click", async () => {
      if (!confirm(`Repair ${rec.name}? This re-encodes the file to remove long frozen frames and may take a few minutes.`)) return;
      try {
        await api("/api/recordings/repair", { method: "POST", body: JSON.stringify({ path: rec.path }) });
        toast("Repair started — check Activity for progress", "info");
        setTimeout(loadRecordings, 4000);
      } catch (e) { toast(e.message, "error"); }
    });
    const optimize = row.querySelector("[data-optimize]");
    if (optimize) optimize.addEventListener("click", async () => {
      if (!confirm(`Optimize ${rec.name} for seeking? This remuxes the file without re-encoding.`)) return;
      try {
        const res = await api("/api/recordings/optimize", { method: "POST", body: JSON.stringify({ path: rec.path }) });
        toast("Optimize started — check Activity for progress", "info");
        const token = res?.job || res?.token;
        if (token) await pollOptimizeJob(token);
        toast("Optimized — seeking should work now", "success");
        loadRecordings();
      } catch (e) { toast(e.message, "error"); }
    });
    row.querySelector("[data-edit]").addEventListener("click", () =>
      openRecordingEditor(rec)
    );
    row.querySelector("[data-play]").addEventListener("click", () =>
      openRecordingPlayer(rec)
    );
    row.querySelector("[data-reveal]").addEventListener("click", async () => {
      try {
        await api("/api/recordings/reveal", { method: "POST", body: JSON.stringify({ path: rec.path }) });
      } catch (e) { toast(e.message, "error"); }
    });
    row.querySelector("[data-del]").addEventListener("click", async () => {
      if (!confirm(`Delete ${rec.name}?`)) return;
      const hadMedia = releaseRecordingMedia(rec.path);  // release the file before deleting it
      if (hadMedia) await new Promise((r) => setTimeout(r, 250));
      let data;
      try {
        data = await api("/api/recordings/delete", { method: "POST", body: JSON.stringify({ path: rec.path }) });
      } catch (e) { toast(e.message, "error"); return; }
      state.selectedRecordings.delete(rec.path);  // don't keep a deleted path selected
      state.thumbnailCache.delete(rec.path);
      state.filmstripCache.delete(filmstripKey(rec));
      // "pending": another program still holds the file open.  It is gone
      // from the list; the server finishes removing it automatically.
      toast(data?.pending
        ? "Deleted — file was in use; removal will finish automatically"
        : "Deleted", data?.pending ? "info" : "success");
      loadRecordings();
    });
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
  const count = state.selectedRecordings.size;
  $("#recBulkReveal").disabled = count === 0;
  $("#recBulkDelete").disabled = count === 0;
  $("#recBulkReveal").textContent = count ? `Reveal selected (${count})` : "Reveal selected";
  $("#recBulkDelete").textContent = count ? `Delete selected (${count})` : "Delete selected";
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
      if (state.playerRec) state.filmstripCache.delete(filmstripKey(state.playerRec));
      if (state.filmstripBuilding) state.filmstripRebuild = true;
      else scheduleFilmstrip();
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

function finishProxySeek() {
  clearTimeout(state.proxy.seekTimer);
  state.proxy.seekTimer = 0;
  state.proxy.seeking = false;
  if (state.proxy.pending != null) pumpProxySeek();
}

function pumpProxySeek() {
  const v = $("#scrubPreview");
  if (!v || state.proxy.seeking || state.proxy.pending == null) return;
  const target = state.proxy.pending;
  state.proxy.pending = null;
  state.proxy.seeking = true;
  if (Math.abs((v.currentTime || 0) - target) < 1e-3) {
    finishProxySeek();
    return;
  }
  try {
    // Exact assignment: the proxy is all-intra, so every frame is seekable.
    v.currentTime = target;
  } catch (_) {
    finishProxySeek();
    return;
  }
  clearTimeout(state.proxy.seekTimer);
  state.proxy.seekTimer = setTimeout(finishProxySeek, 1000);
}

function seekProxyTo(t) {
  const target = Math.max(0, Math.min(playerDuration(), Number(t) || 0));
  if (!showScrubPreview()) {
    state.proxy.time = null;
    hideScrubPreview();
    return false;
  }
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
  // Bring the full-quality frame in behind the proxy; hide the proxy only
  // once that seek has landed so the image never jumps backwards.
  state.proxy.settling = true;
  seekTo(target, true);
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
  state.lastSeekAt = performance.now();
  if (Math.abs((v.currentTime || 0) - pending.t) < 1e-3) {
    finishPlayerSeek();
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
  state.seekTimer = setTimeout(finishPlayerSeek, 1500);
}

function finishPlayerSeek() {
  clearTimeout(state.seekTimer);
  state.seekTimer = 0;
  state.seekInFlight = null;
  updateScrubber();
  ensureScrubLoop();
  if (state.pendingSeek) {
    pumpPlayerSeek();
    return;
  }
  if (state.proxy.settling) finishProxySettle();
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
  // Preview generation yields immediately to frame stepping; it restarts once
  // the user stops and the player has been quiet for a moment.
  abortFilmstrip();
  v.pause();
  const target = playerStepBase() + delta / (state.playerMeta?.fps || 30);
  if (!seekProxyTo(target)) seekTo(target, true);
  else scheduleProxySettle();
  scheduleFilmstrip();
}

function stepSeconds(delta) {
  const v = $("#recordingPlayer");
  abortFilmstrip();
  v.pause();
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
  const track = $("#scrubTrack");
  track.setAttribute("aria-valuenow", String(Math.round(pct)));
  track.setAttribute("aria-valuetext", `${fmtClock(t, true)} of ${fmtClock(dur)}`);
  $("#playerCurrent").textContent = fmtClock(t, true);
  $("#playerDuration").textContent = fmtClock(dur);
  const fps = state.playerMeta?.fps || 30;
  const total = state.playerMeta?.frames || Math.round(dur * fps);
  $("#frameBadge").textContent = `${Math.round(t * fps)} / ${total || "—"} · ${fps.toFixed(2)} fps`;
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

const FILMSTRIP_FRAMES = 24;
const FILMSTRIP_CACHE_LIMIT = 40;
const FILMSTRIP_DELAY_MS = 400;
const FILMSTRIP_IDLE_MS = 700;

function playerSeekIdle() {
  return !state.pendingSeek && state.seekInFlight == null
    && performance.now() - state.lastSeekAt >= FILMSTRIP_IDLE_MS;
}

function filmstripKey(rec) {
  return `${rec.path}|${rec.mtime || 0}|${rec.size || 0}`;
}

function applyCachedFilmstrip(rec) {
  const cached = rec ? state.filmstripCache.get(filmstripKey(rec)) : null;
  $("#filmstrip").style.backgroundImage = cached ? `url(${cached})` : "";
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

function waitVideoMetadata(v, timeoutMs = 4000) {
  if (v.readyState >= 1 && Number.isFinite(v.duration) && v.duration > 0) {
    return Promise.resolve(true);
  }
  return new Promise((resolve) => {
    let done = false;
    const finish = (ok) => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      v.removeEventListener("loadedmetadata", onReady);
      v.removeEventListener("error", onError);
      resolve(ok);
    };
    const onReady = () => finish(true);
    const onError = () => finish(false);
    const timer = setTimeout(() => finish(v.readyState >= 1), timeoutMs);
    v.addEventListener("loadedmetadata", onReady);
    v.addEventListener("error", onError);
  });
}

function waitVideoFrame(v, timeoutMs = 1000) {
  if (!v || v.readyState >= 2) return Promise.resolve();
  return new Promise((resolve) => {
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      v.removeEventListener("loadeddata", onLoaded);
      resolve();
    };
    const onLoaded = () => finish();
    const timer = setTimeout(finish, timeoutMs);
    v.addEventListener("loadeddata", onLoaded, { once: true });
  });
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
  // Drop any seek that was queued for the abandoned strip so the next pause
  // does not wait for its 4 s timeout before starting a fresh build.
  state.seekQueue = Promise.resolve();
  unloadScrubVideo();
}

function scheduleFilmstrip() {
  clearTimeout(state.filmstripTimer);
  state.filmstripTimer = 0;
  if (!$("#playerModal").classList.contains("open") || !state.playerRec) return;
  // The hidden filmstrip decoder must never compete with playback: build the
  // strip only while the main player is paused and the user is not dragging.
  if (!$("#recordingPlayer").paused || state.scrubbing) return;
  state.filmstripTimer = setTimeout(() => {
    state.filmstripTimer = 0;
    if (!$("#playerModal").classList.contains("open") || !state.playerRec) return;
    if (!$("#recordingPlayer").paused || state.scrubbing) return;
    if (!playerSeekIdle()) {
      // Wait for held arrow keys / an in-flight seek to settle before starting
      // 24 preview seeks of our own.
      scheduleFilmstrip();
      return;
    }
    buildFilmstrip(state.scrubToken, state.filmstripEpoch, state.playerRec);
  }, FILMSTRIP_DELAY_MS);
}

async function buildFilmstrip(token, epoch, rec) {
  if (!rec || token !== state.scrubToken || epoch !== state.filmstripEpoch) return;
  const key = filmstripKey(rec);
  const cached = state.filmstripCache.get(key);
  if (cached) {
    $("#filmstrip").style.backgroundImage = `url(${cached})`;
    return;
  }
  if (state.filmstripBuilding) return;
  state.filmstripBuilding = true;
  const url = `/api/recordings/filmstrip?path=${encodeURIComponent(rec.path)}`;
  try {
    const resp = await fetch(url, { cache: "force-cache" });
    if (!resp.ok) return;
    const blob = await resp.blob();
    if (token !== state.scrubToken || epoch !== state.filmstripEpoch) return;
    const dataUrl = await new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result);
      reader.onerror = reject;
      reader.readAsDataURL(blob);
    });
    if (token !== state.scrubToken || epoch !== state.filmstripEpoch) return;
    rememberFilmstrip(rec, dataUrl);
    $("#filmstrip").style.backgroundImage = `url(${dataUrl})`;
  } catch (_) {
    // A preview failure must never break playback.
  } finally {
    if (epoch === state.filmstripEpoch) {
      state.filmstripBuilding = false;
      if (state.filmstripRebuild) {
        state.filmstripRebuild = false;
        state.filmstripCache.delete(key);
        scheduleFilmstrip();
      }
    }
  }
}

async function openRecordingPlayer(rec) {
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
  applyCachedFilmstrip(rec);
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
  $("#playToggle").focus();
  resetZoom(true);
  updatePlayToggle();
  cancelAnimationFrame(state.scrubRAF);
  state.scrubRAF = 0;
  ensureScrubLoop();
  player.play().catch(() => {});
  // Autoplay may be blocked; the strip still builds once the player pauses.
  scheduleFilmstrip();
  // Build the all-intra scrub proxy in the background, after initial playback
  // has settled, so first-frame playback is not competing with the encoder.
  prepareScrubProxy(rec, token, 700);

  try {
    const meta = await api(`/api/recordings/metadata?path=${encodeURIComponent(rec.path)}`);
    if (token === state.scrubToken) state.playerMeta = meta;
  } catch (_) {}
}

function closeRecordingPlayer() {
  state.playerRec = null;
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
    : (metaText === "Loading metadata…" ? metaText : "Metadata unavailable — saving disabled");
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
function editReset() {
  if (state.editBusy) return;
  const dur = editDuration();
  editPause();
  state.editPreviewing = false;
  state.editResult = null;
  editSeek(0, true);
  $("#editStart").value = "0";
  $("#editEnd").value = dur ? formatEditTime(dur) : "0";
  $("#editName").value = `${String(state.editRec?.name || "clip").replace(/\.[^.]+$/, "")}_trim`;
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
  const v = $("#editScrubVideo");
  const dur = editDuration();
  if (!dur) return;
  const count = 24;
  const canvas = document.createElement("canvas");
  canvas.width = 160 * count;
  canvas.height = 90;
  const ctx = canvas.getContext("2d");
  ctx.fillStyle = "#0a0b0d";
  ctx.fillRect(0, 0, canvas.width, canvas.height);
  for (let i = 0; i < count; i++) {
    if (token !== state.editToken) return;
    await queueEditSeek(v, (dur * i) / (count - 1));
    if (token !== state.editToken) return;
    drawFrame(ctx, v, i * 160, 0, 160, 90);
  }
  if (token !== state.editToken) return;
  state.editFilmstripURL = canvas.toDataURL("image/jpeg", 0.7);
  $("#editFilmstrip").style.backgroundImage = `url(${state.editFilmstripURL})`;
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
  if (!rec) return;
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
  $("#editFilmstrip").style.backgroundImage = "";
  $("#editTooltip").classList.remove("show");
  $("#editTitle").textContent = rec.name;
  $("#editSubtitle").textContent = `${fmtBytes(rec.size)} · ${new Date((rec.mtime || 0) * 1000).toLocaleString()}`;
  const stem = String(rec.name || "clip").replace(/\.[^.]+$/, "");
  $("#editName").value = `${stem}_trim`;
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
    $("#editMetaInfo").textContent = "Metadata unavailable — saving disabled";
    editSeek(0, true);
    return;
  }
  $("#editEnd").value = formatEditTime(dur);
  updateEditSelection(true);
  cancelAnimationFrame(state.editRAF);
  state.editRAF = 0;
  ensureEditLoop();
  buildEditFilmstrip(token);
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
  $("#editFilmstrip").style.backgroundImage = "";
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
    const deadline = Date.now() + 10 * 60 * 1000;
    let failures = 0;
    const finish = (fn, value) => {
      clearTimeout(state.editPollTimer);
      state.editPollTimer = 0;
      fn(value);
    };
    const tick = async () => {
      if (token !== state.editToken) { finish(reject, new Error("cancelled")); return; }
      if (Date.now() > deadline) { finish(reject, new Error("Trim timed out — check Activity")); return; }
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
        showEditProgress(0, `Connection issue (${e.message}) — retrying…`);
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
    const deadline = Date.now() + 20 * 1000;
    const tick = async () => {
      if (editToken !== state.editToken) { reject(new Error("cancelled")); return; }
      if (Date.now() > deadline) { reject(new Error("Trim is still queued — check Activity")); return; }
      try {
        const data = await api(`/api/heavy-job?id=${encodeURIComponent(heavyToken)}`);
        // Cancellation/close/supersede can happen while this request is in
        // flight. Re-check before applying ANY result, rejection or UI update.
        if (editToken !== state.editToken) { reject(new Error("cancelled")); return; }
        const job = data?.job || {};
        if (job.id) { resolve(job.id); return; }
        if (job.status === "error") { reject(new Error(job.error || "Trim failed")); return; }
        showEditProgress(0, "Queued — waiting for a trim slot…");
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
  const deadline = Date.now() + 10 * 60 * 1000;
  let failures = 0;
  for (;;) {
    if (Date.now() > deadline) throw new Error("Optimize timed out — check Activity");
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
  if (!dur) { toast("Metadata unavailable — cannot save", "error"); return; }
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
      showEditProgress(0, "Queued — waiting for a trim slot…");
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
    if (state.editBusy) { cancelEditSave(); toast("Stopped waiting — trim may still finish in background", "info"); }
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
      if (state.editBusy) { cancelEditSave(); toast("Stopped waiting — trim may still finish in background", "info"); }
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
      <stop offset="0" stop-color="#6e79e0"/><stop offset="1" stop-color="#6e79e0" stop-opacity="0"/>
    </linearGradient></defs>
    <polygon points="${area}" fill="url(#${gid})" opacity=".28"/>
    <polyline points="${line}" fill="none" stroke="#7d88ea" stroke-width="1.6"/>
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
      : "Counters are zero — run a few checks";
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
    wrap.innerHTML = '<div class="chart-empty">No data yet — check a live account to start sampling viewers.</div>';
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

function applyWindowMaterial(material) {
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
  else if (d.state === "invalid") el.textContent = "Discord rejected that Application ID — double-check the ID above.";
  else if (d.state === "no-id") el.textContent = "No Discord app is configured in this build yet — paste an Application ID above to switch the status on.";
  else el.textContent = "Waiting for Discord — the status connects automatically when Discord is running.";
}

function fillSettings() {
  const s = state.settings || {};
  $("#setOutput").value = s.output_dir || "";
  $("#setFfmpeg").value = s.ffmpeg_path || "ffmpeg";
  $("#setBitrate").value = s.bitrate || "";
  $("#setEncoder").value = s.encoder || "auto";
  $("#setTelegram").checked = !!s.telegram;
  $("#setAutoRecord").checked = !!s.auto_record;
  $("#setNotifyAllLive").checked = !!s.notify_all_live;
  $("#setPoll").value = s.poll_interval ?? 90;
  $("#setMax").value = s.max_concurrent ?? 9;
  $("#setCheckConc").value = s.check_concurrency ?? 3;
  $("#setGridMax").value = s.grid_max_tiles ?? 4;
  $("#setRateSaver").checked = s.rate_saver !== false;
  $("#setOfflineBackoff").value = s.offline_backoff_max ?? 900;
  $("#setUseTikrec").checked = s.use_tikrec !== false;
  $("#setProxy").value = s.proxy || "";
  $("#setWebhook").value = s.webhook_url || "";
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
  $("#setTheme").value = s.theme || "dark";
  document.body.dataset.theme = s.theme || "dark";
  if ($("#setDefaultPlatform")) $("#setDefaultPlatform").value = s.default_platform || "tiktok";
  if ($("#setPlatformChoiceAutoshow")) $("#setPlatformChoiceAutoshow").checked = s.platform_choice_autoshow !== false;
  const windowMaterial = materialFromSettings(s);
  $("#setWindowMaterial").value = windowMaterial;
  applyWindowMaterial(windowMaterial);
}

function _numValue(id, fallback, lo, hi) {
  const raw = Number($(id).value);
  const n = Number.isFinite(raw) ? raw : fallback;
  return Math.max(lo, Math.min(hi, n));
}

let saveSettingsSeq = 0;
let saveSettingsAbort = null;

async function saveSettings(savedMessage = "Settings saved") {
  // Guard against event objects leaking in from DOM handlers (click/change):
  // a PointerEvent/Event must never become the toast message or a setting value.
  if (typeof savedMessage !== "string") savedMessage = "Settings saved";
  const saveBtn = $("#saveSettings");
  if (saveBtn.disabled) return;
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
    ffmpeg_path: $("#setFfmpeg").value.trim() || "ffmpeg",
    bitrate: $("#setBitrate").value.trim(),
    encoder: $("#setEncoder").value,
    telegram: $("#setTelegram").checked,
    auto_record: $("#setAutoRecord").checked,
    notify_all_live: $("#setNotifyAllLive").checked,
    poll_interval: Math.max(65, Number($("#setPoll").value) || 90),
    max_concurrent: Math.max(1, Math.min(16, Number($("#setMax").value) || 9)),
    check_concurrency: Math.max(1, Math.min(8, Number($("#setCheckConc").value) || 3)),
    grid_max_tiles: Math.max(1, Math.min(9, Number($("#setGridMax").value) || 4)),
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
    theme: $("#setTheme").value === "light" ? "light" : "dark",
    window_material: $("#setWindowMaterial").value,
    liquid_glass: $("#setWindowMaterial").value === "liquid_glass",
    default_platform: ($("#setDefaultPlatform")?.value || "tiktok"),
    platform_choice_autoshow: $("#setPlatformChoiceAutoshow")
      ? $("#setPlatformChoiceAutoshow").checked : true,
  };
  // Safety net: never leave the button wedged on "Saving…" if a request hangs.
  const guard = setTimeout(() => {
    if (token !== saveSettingsSeq || !saveBtn.disabled) return;
    // Invalidate before releasing retry; abort the stale in-flight request so
    // a late response cannot overwrite a newer save.
    saveSettingsSeq += 1;
    if (saveSettingsAbort) {
      try { saveSettingsAbort.abort(); } catch (_) {}
      saveSettingsAbort = null;
    }
    saveBtn.disabled = false;
    saveBtn.textContent = "Save changes";
    toast("Saving took too long — check Activity and try again.", "warn");
  }, 15000);
  try {
    const res = await api("/api/settings", {
      method: "PUT",
      body: JSON.stringify(payload),
      signal: controller.signal,
    });
    if (token !== saveSettingsSeq) return;
    state.settings = res.settings;
    document.body.dataset.theme = state.settings.theme || "dark";
    applyDefaultPlatform(state.settings.default_platform || "tiktok");
    // Keep the dedicated endpoint in sync with the settings save so the
    // topbar chooser and the settings select never disagree after a save.
    try {
      await api("/api/platforms/default", {
        method: "POST",
        body: JSON.stringify({ id: state.settings.default_platform || "tiktok" }),
      });
    } catch (_) {}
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
    if (token === saveSettingsSeq) {
      if (saveSettingsAbort === controller) saveSettingsAbort = null;
      saveBtn.disabled = false;
      saveBtn.textContent = "Save changes";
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
}

/* ------------------------------------------------------------------ render */
function updateNavBadges() {
  $("#navAccounts").textContent = String(state.accounts.length);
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
let es = null;
let sseReconnectTimer = 0;
function connectSSE() {
  clearTimeout(sseReconnectTimer);
  sseReconnectTimer = 0;
  if (es) try { es.close(); } catch (_) {}
  es = new EventSource("/api/events");
  es.onopen = () => {
    const conn = $("#conn");
    conn.classList.remove("off");
    conn.title = "Live connection";
    conn.setAttribute("aria-label", "Live connection");
  };
  es.onerror = () => {
    const conn = $("#conn");
    conn.classList.add("off");
    conn.title = "Reconnecting…";
    conn.setAttribute("aria-label", "Reconnecting…");
    try { es.close(); } catch (_) {}
    clearTimeout(sseReconnectTimer);
    sseReconnectTimer = setTimeout(connectSSE, 2500);
  };
  es.onmessage = (ev) => {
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
  renderHero();
}

function handleEvent(msg) {
  switch (msg.type) {
    case "live_notification": {
      const title = msg.title || "TikTok LIVE";
      const body = msg.message || `@${msg.username || "creator"} is live.`;
      playBeep("live");
      if ("Notification" in window && Notification.permission === "granted") {
        new Notification(title, { body });
      } else {
        toast(body, "success");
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
          && state.view === "hero" && state.page === "studio") playHero(acc, 0);
      break;
    }
    case "job": {
      const name = (msg.username || "").toLowerCase();
      if (msg.job) state.jobs[name] = msg.job;
      const acc = state.accounts.find((a) => a.username.toLowerCase() === name);
      if (acc && msg.job) {
        acc.job_status = msg.job.status;
        acc.elapsed = msg.job.elapsed;
        acc.bytes = msg.job.bytes_written;
        acc.recording = ["starting", "recording"].includes(msg.job.status);
        if (msg.job.status === "done") playBeep("info");
        else if (msg.job.status === "error") playBeep("error");
      }
      renderStudioLive();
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
    case "update_available":
      updateDismissed = false;
      applyUpdateStatus(msg.update);
      toast(`New update: v${msg.update?.latest || msg.update?.tag || ""}`, "success");
      break;
    case "update_progress": {
      const detail = $("#updateDetail");
      if (detail && msg.total > 0) {
        const pct = Math.min(100, Math.round((msg.downloaded / msg.total) * 100));
        detail.textContent = `Installing the signed update… ${pct}%`;
      }
      break;
    }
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
    $("#version").textContent = data.version || "7.9.11";
    applyUpdateStatus(data.update);
    applyTestBuild(data.test_build);
    state.discord = data.discord || {};
    if (data.telemetry && data.telemetry.install_id) {
      const el = $("#telemetryStatus");
      if (el) el.textContent = `Installation ID ${data.telemetry.install_id.slice(0, 8)}… · ${data.telemetry.queued || 0} queued`;
    }
    fillSettings();
    renderAll();
    loadPlatforms();  // feed the switcher, filters and settings select
    renderLogs();
    loadCookieProfiles();  // keep the nav badge accurate before the page is visited
    // A user who already chose "continue without cookies" (or set one up)
    // should not be warned again on every launch.
    cookieWarningDismissed = !!state.settings.cookie_gate_ack;
    applyCookieWarning();
    setView(state.view);
    connectSSE();
    startUiHeartbeat();
    setInterval(refreshLastChecked, 10000);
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

/* -------------------------------------------- platform chooser / switcher */
// The platform list is always driven by GET /api/platforms. The small fallback
// map below is only used for labels/icons when that call has not succeeded (or
// failed), so the app never loses the ability to add an account.
const PLATFORM_FALLBACK = {
  tiktok: { display_name: "TikTok", short: "TikTok" },
  x: { display_name: "X (Twitter)", short: "X" },
  kick: { display_name: "Kick", short: "Kick" },
};
let platformsLoaded = false;
let platformMenuSig = "";
let platformFiltersSig = "";

function platformById(id) {
  return state.platforms.find((p) => p && p.id === id) || null;
}
function platformLabel(id) {
  const p = platformById(id);
  return (p && p.display_name) || (PLATFORM_FALLBACK[id] && PLATFORM_FALLBACK[id].display_name) || String(id || "Unknown");
}
function platformShort(id) {
  if (id === "x") return "X";
  return (PLATFORM_FALLBACK[id] && PLATFORM_FALLBACK[id].short) || platformLabel(id).split(" ")[0];
}
function platformPlaceholder(id) {
  if (id === "x") return "Paste an X broadcast link…";
  if (id === "kick") return "Paste a Kick channel URL…";
  return "Add @username or live URL…";
}
function platformGlyph(id) {
  return id === "x" ? "𝕏" : id === "kick" ? "▶" : "♪";
}

function friendlyChoiceError(msg) {
  const text = String(msg || "");
  if (/proxyconnect|no such host|dial tcp|connection refused|i\/o timeout|context deadline|certificate/i.test(text)) {
    return "Can't reach X. Check your connection or the proxy in Settings → Proxy.";
  }
  return text;
}

// Accept x.com|twitter.com/i/broadcasts/<id> (with optional protocol/host
// prefix and query/fragment) and bare broadcast IDs. "@handle" never matches.
function detectXInput(raw) {
  const value = String(raw || "").trim();
  const m = /^(?:https?:\/\/)?(?:www\.|mobile\.)?(?:x|twitter)\.com\/i\/broadcasts\/([A-Za-z0-9_-]{8,32})(?:\/?[?#].*)?$/i.exec(value);
  if (m) return { raw: value, id: m[1] };
  if (/^[12][A-Za-z0-9]{10,20}$/.test(value)) return { raw: value, id: value };
  return null;
}

function applyDefaultPlatform(id, opts = {}) {
  const pid = PLATFORM_FALLBACK[id] ? id : "tiktok";
  const label = platformLabel(pid);
  state.settings.default_platform = pid;
  state.platformDefault = pid;
  const input = $("#quickAdd");
  if (input) {
    input.placeholder = platformPlaceholder(pid);
    input.setAttribute("aria-label", `Add ${label} account or live URL`);
  }
  const sw = $("#platformSwitch");
  if (sw) {
    const lbl = $("#platformSwitchLabel");
    if (lbl) lbl.textContent = platformShort(pid);
    // The glyph must track the default too: the button previously kept a
    // static TikTok SVG while the label said X/Kick.
    const glyph = $("#platformSwitchGlyph");
    if (glyph) {
      glyph.textContent = platformGlyph(pid);
      glyph.dataset.platform = pid;
    }
    sw.setAttribute("aria-label", `Default platform: ${label}. Choose platform`);
  }
  if (opts.forceFilter || (state.accountFilter !== "all" && state.accountFilter !== pid)) {
    state.accountFilter = pid;
  }
  renderPlatformMenu();
  renderPlatformFilters();
  if (state.page === "accounts") renderAccounts();
  const sel = $("#setDefaultPlatform");
  if (sel) sel.value = pid;
  if (opts.toastMsg) toast(opts.toastMsg, "success");
}

async function setDefaultPlatform(id, message = "Default platform updated") {
  try {
    const res = await api("/api/platforms/default", { method: "POST", body: JSON.stringify({ id }) });
    applyDefaultPlatform(res?.platform || id, { toastMsg: message, forceFilter: true });
  } catch (e) {
    toast(e.message, "error");
  }
}

function refreshSettingsPlatformOptions() {
  const sel = $("#setDefaultPlatform");
  if (!sel) return;
  const current = state.settings.default_platform || "tiktok";
  if (state.platforms.length) {
    sel.innerHTML = state.platforms
      .map((p) => `<option value="${esc(p.id)}">${esc(p.display_name || p.id)}</option>`)
      .join("");
  }
  if (Array.from(sel.options).some((o) => o.value === current)) sel.value = current;
  else if (sel.options.length) sel.value = sel.options[0].value;
}

async function loadPlatforms() {
  try {
    const list = await api("/api/platforms");
    state.platforms = Array.isArray(list) ? list.filter((p) => p && p.id) : [];
    platformsLoaded = state.platforms.length > 0;
  } catch (_) {
    state.platforms = [];
    platformsLoaded = false;
  }
  // When the endpoint is unavailable, hide the chooser UI rather than show a
  // dead control. Plain add still works against /api/accounts.
  const swWrap = $("#platformSwitch")?.closest(".platform-switch-wrap");
  if (swWrap) swWrap.hidden = !platformsLoaded;
  const switchChoice = $("#pcChoiceSwitch");
  if (switchChoice) switchChoice.classList.toggle("is-disabled", !platformsLoaded);
  const switchList = $("#pcSwitchList");
  if (switchList) delete switchList.dataset.ready;
  platformMenuSig = "";
  platformFiltersSig = "";
  renderPlatformMenu();
  renderPlatformFilters();
  refreshSettingsPlatformOptions();
  applyDefaultPlatform(state.settings.default_platform || "tiktok");
}

function renderPlatformMenu() {
  const menu = $("#platformMenu");
  if (!menu) return;
  const sig = state.platforms.map((p) => `${p.id}:${Number(p.account_count || 0)}`).join("|") + "#" + state.platformDefault;
  if (sig === platformMenuSig) return;
  platformMenuSig = sig;
  menu.innerHTML = state.platforms.map((p) => {
    const checked = p.id === state.platformDefault;
    const count = Number(p.account_count || 0);
    return `<button type="button" class="pm-item" role="menuitemradio" aria-checked="${checked}" data-platform="${esc(p.id)}">
      <span class="pm-glyph" aria-hidden="true">${platformGlyph(p.id)}</span>
      <span class="pm-copy"><strong>${esc(p.display_name || p.id)}</strong><small>${esc(p.description || "")}</small></span>
      <span class="pm-meta">${count} account${count === 1 ? "" : "s"}</span>
      <span class="pm-check" aria-hidden="true">${checked ? "✓" : ""}</span>
    </button>`;
  }).join("");
}

function togglePlatformMenu(force) {
  const btn = $("#platformSwitch");
  const menu = $("#platformMenu");
  if (!btn || !menu || menu.hidden && force === false) return;
  const open = typeof force === "boolean" ? force : menu.hidden;
  menu.hidden = !open;
  btn.setAttribute("aria-expanded", String(open));
  if (open) {
    renderPlatformMenu();
    menu.querySelector('[aria-checked="true"]')?.focus();
  }
}

function renderPlatformFilters() {
  const host = $("#platformFilters");
  if (!host) return;
  const ids = state.platforms.map((p) => p.id);
  state.accounts.forEach((a) => { if (a.platform && !ids.includes(a.platform)) ids.push(a.platform); });
  const order = ["tiktok", "x", "kick"].filter((id) => ids.includes(id));
  ids.filter((id) => !order.includes(id)).forEach((id) => order.push(id));
  const sig = order.join("|") + "#" + state.accountFilter;
  if (sig === platformFiltersSig) return;
  platformFiltersSig = sig;
  const chips = [{ id: "all", label: "All" }].concat(order.map((id) => ({ id, label: platformLabel(id) })));
  host.innerHTML = chips.map((c) => {
    const active = state.accountFilter === c.id;
    return `<button type="button" class="seg-btn ${active ? "active" : ""}" data-filter="${esc(c.id)}" aria-pressed="${active}">${esc(c.label)}</button>`;
  }).join("");
}

// Hide the chip for the default TikTok platform — every legacy account is
// TikTok, so showing it on each row is just noise.
function platformChip(acc) {
  const id = acc?.platform || "tiktok";
  if (id === "tiktok") return "";
  return `<span class="platform-chip ${esc(id)}" title="${esc(platformLabel(id))} account">${esc(platformShort(id))}</span>`;
}

/* --------------------------- detected-source hint ------------------------ */
function showSourceHint(info) {
  state.sourceInfo = info;
  const hint = $("#sourceHint");
  if (!hint) return;
  const sub = $("#sourceHintSub");
  if (sub) sub.textContent = info?.id ? `Broadcast ${info.id}` : "Review before adding";
  hint.hidden = false;
}
function hideSourceHint() {
  state.sourceInfo = null;
  const hint = $("#sourceHint");
  if (hint) hint.hidden = true;
}
function scheduleSourceDetection() {
  clearTimeout(state.sourceHintTimer);
  state.sourceHintTimer = setTimeout(() => {
    const info = detectXInput($("#quickAdd")?.value);
    if (info) showSourceHint(info);
    else hideSourceHint();
  }, 200);
}

/* ----------------------------- decision sheet ---------------------------- */
function setChoiceTabStops() {
  $$("#pcChoices > .platform-choice").forEach((c, i) => {
    const active = i === state.choiceIndex;
    c.tabIndex = active ? 0 : -1;
    c.setAttribute("aria-checked", String(active));
    c.dataset.selected = String(active);
  });
}

function openPlatformChoice(info) {
  if (!info) return;
  const modal = $("#platformChoiceModal");
  if (!modal) return;  // graceful degradation: sheet markup missing → plain add
  modal.classList.add("open");
  modal.setAttribute("aria-hidden", "false");
  setModalInert(true);
  state.choiceRaw = info.raw;
  state.choiceId = info.id || "";
  state.choicePreview = null;
  state.choiceIndex = 0;
  setChoiceTabStops();
  setPlatformChoiceState("resolving");
  const list = $("#pcSwitchList");
  if (list) { list.hidden = true; delete list.dataset.ready; }
  $("#pcChoiceSwitch")?.setAttribute("aria-expanded", "false");
  $("#platformChoiceClose")?.focus();
  resolveChoiceSource(info);
}

function cancelChoiceResolution() {
  const controller = state.choiceController;
  state.choiceController = null;
  if (!controller) return;
  try { controller.abort(); } catch (_) {}
  if (controller.cancelToken) {
    // Best-effort cancellation for slow resolutions, mirroring quick-add.
    api("/api/accounts/preview-source-cancel", {
      method: "POST",
      body: JSON.stringify({ cancel_token: controller.cancelToken }),
    }).catch(() => {});
  }
}

function closePlatformChoice() {
  const modal = $("#platformChoiceModal");
  if (!modal || !modal.classList.contains("open")) return;
  cancelChoiceResolution();
  modal.classList.remove("open");
  modal.setAttribute("aria-hidden", "true");
  setModalInert(false);
  state.choiceState = "idle";
  hideSourceHint();
  const input = $("#quickAdd");
  if (input) setTimeout(() => { try { input.focus(); } catch (_) {} }, 0);
}

function pcThumbError(img) {
  img.hidden = true;
  const fallback = $("#pcThumbFallback");
  if (fallback) fallback.hidden = false;
}

function setPlatformChoiceState(kind, errorMsg = "") {
  state.choiceState = kind;
  const preview = state.choicePreview || {};
  const resolving = kind === "resolving";
  const errored = kind === "error";
  const ended = kind === "ended";
  const upcoming = ended && String(preview.state || "").toUpperCase() === "NOT_STARTED";

  // Thumbnail: skeleton → remote image → "X" gradient fallback.
  const img = $("#pcThumbImg"), fallback = $("#pcThumbFallback"), skeleton = $("#pcThumbSkeleton");
  if (resolving) {
    if (skeleton) skeleton.hidden = false;
    if (fallback) fallback.hidden = true;
    if (img) img.hidden = true;
  } else if (preview.thumbnail && !errored) {
    if (skeleton) skeleton.hidden = true;
    if (fallback) fallback.hidden = true;
    if (img) {
      img.hidden = false;
      if (img.getAttribute("src") !== preview.thumbnail) img.src = preview.thumbnail;
    }
  } else {
    if (skeleton) skeleton.hidden = true;
    if (fallback) fallback.hidden = false;
    if (img) img.hidden = true;
  }

  const liveChip = $("#pcLiveChip"), stateChip = $("#pcStateChip"), viewers = $("#pcViewers");
  if (liveChip) liveChip.hidden = kind !== "live";
  if (kind === "live") $("#pcLiveText").textContent = "Live now";
  if (stateChip) {
    stateChip.hidden = resolving || errored || kind === "live";
    stateChip.textContent = upcoming ? "Not started yet" : ended ? "Broadcast ended" : "";
  }
  if (viewers) viewers.textContent = kind === "live"
    ? `${fmtNum(preview.viewers)} watching`
    : ended && preview.viewers ? `${fmtNum(preview.viewers)} were watching` : "";

  if ($("#pcTitle")) {
    $("#pcTitle").textContent = resolving ? "Checking broadcast…"
      : errored ? "Couldn't check this broadcast"
      : ended ? (preview.title || (upcoming ? "Broadcast not started" : "Replay available"))
      : preview.title || "X broadcast";
  }
  if ($("#pcBroadcastId")) $("#pcBroadcastId").textContent = state.choiceId ? `Broadcast ${state.choiceId}` : "";
  if ($("#pcError")) $("#pcError").hidden = !errored;
  if (errored && $("#pcErrorText")) {
    $("#pcErrorText").textContent = errorMsg
      ? `Couldn't check this broadcast · ${errorMsg}` : "Couldn't check this broadcast";
  }

  const recordLabel = $("#pcRecordLabel"), recordDesc = $("#pcRecordDesc"), recordNote = $("#pcRecordNote");
  if (recordLabel) recordLabel.textContent = ended ? "Record replay (VOD)" : "Record this broadcast";
  if (recordDesc) recordDesc.textContent = ended
    ? "Add it to Studio and save the replay as an MP4."
    : "Add it to Studio, start recording now and open the player.";
  if (recordNote) {
    recordNote.hidden = !ended;
    recordNote.textContent = upcoming
      ? "This broadcast hasn't started yet — there may be nothing to record."
      : "This is a replay, not a live broadcast.";
  }

  // Choices stay visible in every state; only their availability changes.
  const setDisabled = (id, disabled) => {
    const el = $(id);
    if (!el) return;
    el.classList.toggle("is-disabled", disabled);
    el.setAttribute("aria-disabled", String(disabled));
  };
  setDisabled("#pcChoiceRecord", resolving || errored);
  setDisabled("#pcChoiceSwitch", resolving || !platformsLoaded);
  setDisabled("#pcChoiceBack", resolving);
  if ($("#pcPreviewNoAdd")) $("#pcPreviewNoAdd").disabled = resolving || errored || !preview.stream_url;
  if ($("#pcRetry")) $("#pcRetry").hidden = !errored;
}

async function resolveChoiceSource(info) {
  cancelChoiceResolution();
  const controller = new AbortController();
  controller.cancelToken = window.crypto?.randomUUID
    ? window.crypto.randomUUID()
    : `${Date.now()}-${Math.random().toString(36).slice(2)}`;
  state.choiceController = controller;
  setPlatformChoiceState("resolving");
  try {
    const res = await api("/api/accounts/preview-source", {
      method: "POST",
      body: JSON.stringify({ input: info.raw, cancel_token: controller.cancelToken }),
      signal: controller.signal,
    });
    if (state.choiceController !== controller) return;  // sheet closed or retried
    state.choicePreview = res || {};
    const st = String(res?.state || "").toUpperCase();
    if (st === "RUNNING" || (!st && res?.live === true)) setPlatformChoiceState("live");
    else if (st === "ENDED" || st === "NOT_STARTED") setPlatformChoiceState("ended");
    else setPlatformChoiceState("error", friendlyChoiceError(res?.error || ""));
  } catch (e) {
    if (state.choiceController !== controller || e?.name === "AbortError") return;
    setPlatformChoiceState("error", friendlyChoiceError(e?.message || ""));
  } finally {
    if (state.choiceController === controller) state.choiceController = null;
  }
}

function toggleSwitchList() {
  const list = $("#pcSwitchList");
  const btn = $("#pcChoiceSwitch");
  if (!list || !btn) return;
  const open = list.hidden;
  list.hidden = !open;
  btn.setAttribute("aria-expanded", String(open));
  if (!open) return;
  if (!list.dataset.ready) {
    list.innerHTML = state.platforms.map((p) => {
      const canRecord = !p.capabilities || p.capabilities.record !== false;
      const count = Number(p.account_count || 0);
      return `<button type="button" class="switch-row" role="menuitemradio" aria-checked="${p.id === state.platformDefault}" data-platform="${esc(p.id)}"${canRecord ? "" : ' disabled aria-disabled="true"'}>
        <span class="pm-glyph" aria-hidden="true">${platformGlyph(p.id)}</span>
        <span class="pm-copy"><strong>${esc(p.display_name || p.id)}</strong><small>${canRecord ? esc(p.description || "") : "Not available in this build"}</small></span>
        <span class="pm-meta">${count} account${count === 1 ? "" : "s"}</span>
        <span class="pm-check" aria-hidden="true">${p.id === state.platformDefault ? "✓" : ""}</span>
      </button>`;
    }).join("");
    list.dataset.ready = "1";
  }
  list.querySelector(".switch-row:not([disabled])")?.focus();
}

async function recordChosenBroadcast() {
  if (state.choiceBusy) return;
  state.choiceBusy = true;
  const btn = $("#pcChoiceRecord");
  if (btn) btn.classList.add("is-busy");
  const raw = state.choiceRaw || $("#quickAdd")?.value?.trim();
  try {
    const res = await api("/api/accounts", { method: "POST", body: JSON.stringify({ username: raw }) });
    const acc = res?.account || null;
    if (acc) upsertAccount(acc);
    const username = acc?.username || raw;
    const enc = encodeURIComponent(username);
    // Same check → record sequence the normal UI uses, but explicit here.
    try {
      const checked = await api(`/api/accounts/${enc}/check`, { method: "POST" });
      if (checked?.account) upsertAccount(checked.account);
    } catch (_) {}
    const rec = await api(`/api/accounts/${enc}/record`, { method: "POST" });
    if (rec?.account) upsertAccount(rec.account);
    closePlatformChoice();
    const finalAcc = findAccount(username) || acc;
    toast(`Recording ${platformLabel(finalAcc?.platform || "x")} broadcast`, "success");
    renderAccounts();
    renderStrip();
    renderWatchlist();
    renderEngine();
    const input = $("#quickAdd");
    if (input) input.value = "";
    // Open the player where practical.
    if (finalAcc) {
      go("studio");
      if (state.view !== "hero") setView("hero");
      playHero(finalAcc, 0);
    }
  } catch (e) {
    toast(e.message, "error");
    closePlatformChoice();  // never leave the user trapped in a failed sheet
  } finally {
    state.choiceBusy = false;
    if (btn) btn.classList.remove("is-busy");
  }
}

// Preview without adding: use the read-only stream_url directly in the
// existing HLS player. The transient object is a player label only — it is
// never inserted into state.accounts and never sent to the server.
async function previewTransient() {
  const info = state.choicePreview || {};
  const url = info.stream_url;
  const id = state.choiceId;
  closePlatformChoice();
  if (!url) { toast("Preview is available after adding", "info"); return; }
  if (state.page !== "studio") go("studio");
  if (state.view !== "hero") setView("hero");
  const transient = {
    username: info.account_key || `x_${id || "broadcast"}`,
    platform: "x",
    nickname: info.title || "X broadcast preview",
    title: info.title || "",
    room_id: id || "",
    live: !!info.live,
    viewers: Number(info.viewers || 0),
    avatar: info.thumbnail || "",
    cover: info.thumbnail || "",
    auto_record: false,
    recording: false,
  };
  destroyPlayer();
  state.hero = transient;
  state.heroNeedsResume = false;
  renderHero();
  $("#heroHint").textContent = "X broadcast preview · HLS";

  // Route through the app's own HLS proxy. Playing the CDN URL directly
  // from the WebView is usually CORS-blocked; a short-lived token makes
  // the same path used by tracked accounts work without adding an account.
  let playURL = url;
  try {
    const res = await api("/api/preview-url", {
      method: "POST", body: JSON.stringify({ url }),
    });
    if (res?.url) playURL = res.url;
  } catch (_) { /* fall back to the direct URL */ }
  startHls(playURL);
  toast("Previewing X broadcast — not added to your accounts", "info");
}

async function copyChoiceLink() {
  const raw = state.choiceRaw || $("#quickAdd")?.value?.trim() || "";
  try {
    if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(raw);
    else {
      const ta = document.createElement("textarea");
      ta.value = raw; document.body.appendChild(ta); ta.select();
      document.execCommand("copy"); ta.remove();
    }
    toast("Broadcast link copied", "success");
  } catch (_) { toast("Couldn't copy the link", "error"); }
}

function backToTiktok() {
  closePlatformChoice();
  setDefaultPlatform("tiktok", "Default set to TikTok — your accounts are unchanged");
  const input = $("#quickAdd");
  if (input) { input.value = ""; input.focus(); }
}

function activateChoice(name) {
  if (name === "record") {
    if ($("#pcChoiceRecord")?.classList.contains("is-disabled")) return;
    recordChosenBroadcast();
  } else if (name === "switch") {
    if ($("#pcChoiceSwitch")?.classList.contains("is-disabled")) {
      toast("Platform list isn't available right now", "warn");
      return;
    }
    toggleSwitchList();
  } else if (name === "back") {
    if ($("#pcChoiceBack")?.classList.contains("is-disabled")) return;
    backToTiktok();
  }
}

function onChoiceKeydown(e) {
  const modal = $("#platformChoiceModal");
  if (!modal || !modal.classList.contains("open")) return;
  if (e.key === "Escape") {
    e.preventDefault();
    e.stopImmediatePropagation();  // don't blur or trigger page shortcuts
    closePlatformChoice();
    return;
  }
  const nav = e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Home" || e.key === "End";
  if (!nav || !e.target.closest?.("#pcChoices > .platform-choice")) return;
  const choices = $$("#pcChoices > .platform-choice");
  let i = choices.indexOf(e.target);
  if (e.key === "Home") i = 0;
  else if (e.key === "End") i = choices.length - 1;
  else i = (i + (e.key === "ArrowDown" ? 1 : -1) + choices.length) % choices.length;
  e.preventDefault();
  state.choiceIndex = i;
  setChoiceTabStops();
  choices[i].focus();
}

/* --------------------------------------------- chooser/switcher listeners */
$("#quickAdd")?.addEventListener("input", scheduleSourceDetection);
$("#quickAdd")?.addEventListener("paste", scheduleSourceDetection);
$("#sourceReviewBtn")?.addEventListener("click", () => {
  const info = state.sourceInfo || detectXInput($("#quickAdd")?.value);
  if (info) { showSourceHint(info); openPlatformChoice(info); }
});
$("#platformSwitch")?.addEventListener("click", () => togglePlatformMenu());
$("#platformMenu")?.addEventListener("click", (e) => {
  const item = e.target.closest("[data-platform]");
  if (!item) return;
  togglePlatformMenu(false);
  setDefaultPlatform(item.dataset.platform, `${platformLabel(item.dataset.platform)} is now the default`);
  $("#quickAdd")?.focus();
});
$("#platformMenu")?.addEventListener("keydown", (e) => {
  const items = $$("#platformMenu [data-platform]");
  if (e.key === "Escape") {
    e.preventDefault(); e.stopPropagation();
    togglePlatformMenu(false); $("#platformSwitch")?.focus();
  } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    e.preventDefault();
    const i = items.indexOf(document.activeElement);
    items[(i + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus();
  }
});
document.addEventListener("click", (e) => {
  const menu = $("#platformMenu");
  if (!menu || menu.hidden || e.target.closest(".platform-switch-wrap")) return;
  togglePlatformMenu(false);
});
document.addEventListener("keydown", onChoiceKeydown);
$("#platformChoiceModal [data-close-choice]")?.addEventListener("click", closePlatformChoice);
$("#platformChoiceClose")?.addEventListener("click", closePlatformChoice);
$("#pcCancel")?.addEventListener("click", closePlatformChoice);
$("#pcChoiceRecord")?.addEventListener("click", () => activateChoice("record"));
$("#pcChoiceSwitch")?.addEventListener("click", () => activateChoice("switch"));
$("#pcChoiceBack")?.addEventListener("click", () => activateChoice("back"));
$("#pcPreviewNoAdd")?.addEventListener("click", previewTransient);
$("#pcCopyLink")?.addEventListener("click", copyChoiceLink);
$("#pcRetry")?.addEventListener("click", () => {
  if (state.choiceRaw) resolveChoiceSource({ raw: state.choiceRaw, id: state.choiceId });
});
$("#pcSwitchList")?.addEventListener("click", (e) => {
  const row = e.target.closest("[data-platform]");
  if (!row || row.disabled) return;
  const id = row.dataset.platform;
  closePlatformChoice();
  setDefaultPlatform(id, `${platformLabel(id)} is now the default platform`);
  const input = $("#quickAdd");
  if (input) { input.value = ""; input.focus(); }
});
$("#pcSwitchList")?.addEventListener("keydown", (e) => {
  if (e.key !== "Escape") return;
  e.preventDefault();
  $("#pcChoiceSwitch")?.focus();
});
$("#platformFilters")?.addEventListener("click", (e) => {
  const chip = e.target.closest("[data-filter]");
  if (!chip) return;
  state.accountFilter = chip.dataset.filter;
  renderPlatformFilters();
  if (state.page === "accounts") renderAccounts();
});

/* ------------------------------------------------------------------ wiring */
$$(".nav-item").forEach((b) => b.addEventListener("click", () => go(b.dataset.page)));
$$("#viewSeg .seg-btn").forEach((b) => b.addEventListener("click", () => setView(b.dataset.view)));
$("#manageAccounts").addEventListener("click", () => go("accounts"));

let addingAccount = false;
async function addAccount() {
  if (addingAccount) return;
  const input = $("#quickAdd");
  const value = input.value.trim();
  if (!value) return;
  // A detected X broadcast opens the decision sheet instead of silently
  // creating an account. Non-X input keeps the one-click add unchanged.
  const detected = detectXInput(value);
  if (detected && state.settings.platform_choice_autoshow !== false && $("#platformChoiceModal")) {
    showSourceHint(detected);
    openPlatformChoice(detected);
    return;
  }
  addingAccount = true;
  $("#addBtn").disabled = true;
  try {
    const res = await api("/api/accounts", { method: "POST", body: JSON.stringify({ username: value }) });
    input.value = "";
    hideSourceHint();  // a programmatic clear does not fire an input event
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
      toast(`${name} is live — ${res.added ? "added to" : "already in"} Multiview`, "success");
    } else {
      const note = res?.error ? ` (${res.error})` : "";
      toast(`${name} ${res.added ? "added, currently offline" : "already tracked, offline"}${note} — queued in Multiview`, "warn");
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
  if (meta) meta.textContent = "Added — not live yet";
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
      toast(`@${acc.username} is live — added to Multiview`, "success");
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
      if (meta) meta.textContent = "Added — not live yet";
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
  if (!name || !raw) { toast("Enter a name and cookies JSON", "warn"); return; }
  let cookies;
  try { cookies = JSON.parse(raw); }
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
  if (!cookies || typeof cookies !== "object" || !Object.keys(cookies).length) {
    toast("Cookies must be a non-empty JSON object or Cookie-Editor export", "error");
    return;
  }
  const idx = $("#cookieAdd").dataset.editIndex;
  try {
    const res = await api(idx ? `/api/cookie-profiles/${idx}` : "/api/cookie-profiles", {
      method: idx ? "PATCH" : "POST",
      body: JSON.stringify({ name, cookies }),
    });
    resetCookieForm();
    state.cookieProfiles = res.profiles || [];
    renderCookieProfiles(state.cookieProfiles);
    applyCookieWarning();
    toast(`Profile "${name}" ${idx ? "updated" : "added"} — assign it to your accounts on the Accounts page`, "success");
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
  else hero.requestFullscreen?.().catch?.(() => {});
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
  const visible = state.recordings.filter((r) =>
    r.name.toLowerCase().includes(($("#recSearch").value || "").toLowerCase())
  );
  visible.forEach((rec) => e.target.checked
    ? state.selectedRecordings.add(rec.path)
    : state.selectedRecordings.delete(rec.path));
  renderRecordings();
});
$("#recBulkReveal").addEventListener("click", async () => {
  const paths = [...state.selectedRecordings];
  for (const path of paths) {
    try { await api("/api/recordings/reveal", { method: "POST", body: JSON.stringify({ path }) }); }
    catch (e) { toast(e.message, "error"); }
  }
  if (paths.length) toast(`Revealed ${paths.length} recording${paths.length === 1 ? "" : "s"}`, "success");
});
$("#recBulkDelete").addEventListener("click", async () => {
  const paths = [...state.selectedRecordings];
  if (!paths.length || !confirm(`Delete ${paths.length} selected recording${paths.length === 1 ? "" : "s"}?`)) return;
  const btn = $("#recBulkDelete");
  btn.disabled = true;
  // Release in-flight media first: thumbnail loads (and any open
  // player/editor showing a selected file) hold files open on the server,
  // which blocks unlink() on Windows.
  const hadMedia = paths.map((path) => releaseRecordingMedia(path)).some(Boolean);
  if (hadMedia) await new Promise((r) => setTimeout(r, 250));
  const failed = [];
  let pending = 0;
  for (const path of paths) {
    try {
      const data = await api("/api/recordings/delete", { method: "POST", body: JSON.stringify({ path }) });
      if (data?.pending) pending++;  // held by another program; server finishes it
      state.selectedRecordings.delete(path);
      state.thumbnailCache.delete(path);
    } catch (_) { failed.push(path); }  // keep failures selected for a retry
  }
  btn.disabled = false;
  updateRecordingBulkActions();
  if (failed.length) {
    toast(`Could not delete ${failed.length} of ${paths.length} recording${paths.length === 1 ? "" : "s"} — still selected, try again`, "error");
  } else if (pending) {
    toast(`Deleted ${paths.length} selected recording${paths.length === 1 ? "" : "s"} — ${pending} file${pending === 1 ? "" : "s"} in use elsewhere will finish removing automatically`, "info");
  } else {
    toast(`Deleted ${paths.length} selected recording${paths.length === 1 ? "" : "s"}`, "success");
  }
  loadRecordings();
});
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
["play", "pause", "seeked", "timeupdate", "loadedmetadata"].forEach((evt) =>
  $("#recordingPlayer").addEventListener(evt, () => { updateScrubber(); ensureScrubLoop(); })
);
$("#recordingPlayer").addEventListener("seeked", finishPlayerSeek);
$("#scrubPreview").addEventListener("seeked", finishProxySeek);
$("#recordingPlayer").addEventListener("play", () => {
  // Playback always wins: abandon filmstrip seeks and release the hidden
  // decoder so it cannot steal CPU or bandwidth from the visible video.
  abortFilmstrip();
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
  // A drag outranks preview generation; restart the strip when the drag ends.
  abortFilmstrip();
  try { scrubTrack.setPointerCapture(ev.pointerId); } catch (_) {}
  $("#recordingPlayer").pause();
  updatePlayToggle();
  const target = scrubFraction(ev) * playerDuration();
  // The all-intra proxy follows every pointer move frame by frame; without it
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
const markSettingsDirty = (e) => {
  if (e.target.matches("input, select, textarea")) $("#settingsDirty").textContent = "Unsaved changes";
};
$("#page-settings").addEventListener("input", markSettingsDirty);
$("#page-settings").addEventListener("change", markSettingsDirty);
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
  if (!confirm("Reset all settings to defaults? This overwrites and saves your current configuration immediately.")) return;
  $("#setOutput").value = "";
  $("#setFfmpeg").value = "ffmpeg";
  $("#setBitrate").value = "";
  $("#setEncoder").value = "auto";
  $("#setTelegram").checked = false;
  $("#setAutoRecord").checked = false;
  $("#setNotifyAllLive").checked = false;
  $("#setPoll").value = 90;
  $("#setMax").value = 9;
  $("#setCheckConc").value = 3;
  $("#setGridMax").value = 4;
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
$("#checkUpdateBtn").addEventListener("click", checkForUpdates);
$("#updateInstallBtn").addEventListener("click", installUpdate);
$("#updateDismissBtn").addEventListener("click", () => {
  updateDismissed = true;
  $("#updateBanner").hidden = true;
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
  if ($("#platformChoiceModal")?.classList.contains("open")) return;
  const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName || "")
    || document.activeElement?.isContentEditable;
  if (e.key === "/" && !typing) {
    e.preventDefault();
    // In Multiview the top bar is hidden, so focus the inline add box — but
    // only while Studio is actually visible; state.view persists on other pages.
    const target = (state.page === "studio" && state.view === "grid")
      ? $("#mvAddInput") : $("#quickAdd");
    if (target) target.focus();
  }
  if (e.key === "Escape") {
    document.activeElement?.blur();
  }
  if (e.altKey && e.key >= "1" && e.key <= "7") {
    if ($("#cookieGate")?.classList.contains("open") || $("#cookieHelper")?.classList.contains("open")) return;
    // Keep in sync with the nav order in index.html (Alt+3 = Cookies).
    const pages = ["studio", "accounts", "cookies", "recordings", "stats", "activity", "settings"];
    go(pages[Number(e.key) - 1]);
  }
});

// Keep keyboard focus inside an open dialog so Tab can't walk into the page
// behind the overlay.
document.addEventListener("keydown", (ev) => {
  if (ev.key !== "Tab") return;
  const modal = $("#platformChoiceModal")?.classList.contains("open") ? $("#platformChoiceModal")
    : $("#cookieHelper")?.classList.contains("open") ? $("#cookieHelper")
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
