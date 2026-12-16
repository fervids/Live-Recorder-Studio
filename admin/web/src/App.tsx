import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { ApiError, api } from "./api";
import { ActivityChart, ShareBar } from "./components/charts";
import { fmtDateTime, fmtDuration, fmtGb, fmtHours, fmtInt, fmtPct, fmtRelative, fmtSize } from "./format";
import type {
  DistributionRow,
  ErrorGroup,
  FeedItem,
  HealthDiag,
  Insights,
  Installation,
  Overview,
  RangeName,
  RecordingStats,
  SeriesRow,
  VersionRow,
} from "./types";

const PAGE_SIZE = 25;

function Card({ title, children, className = "" }: { title?: string; children: React.ReactNode; className?: string }) {
  return (
    <section className={`rounded-lg border border-zinc-800 bg-zinc-900 p-4 ${className}`}>
      {title && <h2 className="mb-3 text-sm font-medium text-zinc-200">{title}</h2>}
      {children}
    </section>
  );
}

function Kpi({ label, value, sub, tone = "text-zinc-50" }: { label: string; value: string; sub?: string; tone?: string }) {
  return (
    <div className="bg-zinc-900 p-4">
      <div className="text-xs text-zinc-500">{label}</div>
      <div className={`mt-1 text-2xl font-semibold tabular-nums ${tone}`}>{value}</div>
      {sub && <div className="mt-1 text-xs text-zinc-400">{sub}</div>}
    </div>
  );
}

const FEED_META: Record<string, { label: string; dot: string }> = {
  app_started: { label: "App started", dot: "bg-zinc-500" },
  app_shutdown: { label: "App shut down", dot: "bg-zinc-500" },
  heartbeat: { label: "Heartbeat", dot: "bg-zinc-500" },
  recording_started: { label: "Recording started", dot: "bg-zinc-500" },
  recording_completed: { label: "Recording completed", dot: "bg-zinc-500" },
  recording_failed: { label: "Recording failed", dot: "bg-rose-400" },
  app_error: { label: "App error", dot: "bg-rose-400" },
};

function detailLabel(detail: string | null | undefined): string | null {
  // Slugs that merely restate the kind (or say nothing loaded) add no signal.
  if (!detail || detail === "unclassified") return null;
  return detail.replace(/_/g, " ");
}

type SnapshotMap = Record<string, number | string | string[] | undefined> | null | undefined;

function snapNum(snap: SnapshotMap, key: string): number | null {
  const value = snap?.[key];
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function snapStr(snap: SnapshotMap, key: string): string | null {
  const value = snap?.[key];
  return typeof value === "string" && value ? value : null;
}

function fmtOffsetMinutes(minutes: number | null): string {
  if (minutes === null) return "—";
  const sign = minutes < 0 ? "-" : "+";
  const abs = Math.abs(minutes);
  return `UTC${sign}${Math.floor(abs / 60)}:${String(abs % 60).padStart(2, "0")}`;
}

function feedLabel(item: FeedItem): string {
  const base = FEED_META[item.event_type]?.label ?? item.event_type;
  if (item.event_type === "recording_completed" && item.recording_seconds) {
    return `${base} · ${fmtDuration(item.recording_seconds)}`;
  }
  if (item.error_kind) {
    const detail = detailLabel(item.error_detail);
    const kind = item.error_kind.replace(/_/g, " ");
    return detail && detail !== kind ? `${base} · ${kind} · ${detail}` : `${base} · ${kind}`;
  }
  return base;
}

function LoginScreen({ onLogin }: { onLogin: () => void }) {
  const [token, setToken] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      await api.login(token.trim());
      onLogin();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Login failed");
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="flex min-h-screen items-center justify-center px-4">
      <form onSubmit={submit} className="w-full max-w-sm rounded-lg border border-zinc-800 bg-zinc-900 p-6">
        <div className="mb-1 flex items-center gap-2">
          <svg className="text-teal-300" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden>
            <circle cx="12" cy="12" r="3" fill="currentColor" stroke="none" />
            <path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.2 2.2M16.9 16.9l2.2 2.2M19.1 4.9l-2.2 2.2M7.1 16.9l-2.2 2.2" />
          </svg>
          <h1 className="text-base font-semibold">Recorder Monitoring</h1>
        </div>
        <p className="mb-4 text-sm text-zinc-400">
          Private admin dashboard for Live Recorder Studio telemetry. Enter the admin token configured on the Worker.
        </p>
        <label className="block text-xs font-medium text-zinc-400" htmlFor="token">
          Admin token
        </label>
        <input
          id="token"
          type="password"
          autoComplete="current-password"
          value={token}
          onChange={(e) => setToken(e.target.value)}
          placeholder="ADMIN_TOKEN"
          className="mt-1 w-full rounded-md border border-zinc-700 bg-zinc-950 px-3 py-2 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-teal-400 focus:ring-1 focus:ring-teal-400 focus:outline-none"
        />
        {error && (
          <p role="alert" className="mt-3 rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-sm text-rose-300">
            {error}
          </p>
        )}
        <button
          type="submit"
          disabled={busy || !token.trim()}
          className="mt-4 w-full rounded-md bg-zinc-100 px-4 py-2 text-sm font-semibold text-zinc-900 transition hover:bg-white disabled:cursor-not-allowed disabled:opacity-50"
        >
          {busy ? "Signing in…" : "Sign in"}
        </button>
        <p className="mt-4 text-xs leading-relaxed text-zinc-500">
          Telemetry contains tracked creator usernames and recording counts/durations per creator, plus app version,
          launch/heartbeat, coarse error types, coarse hardware (CPU/GPU model, cores, RAM) and the public
          IP/country the collector sees, from opted-in installs. No stream URLs, filenames, cookies or
          recording content.
        </p>
      </form>
    </main>
  );
}

interface DashboardData {
  overview: Overview | null;
  versions: VersionRow[];
  versionsTotal: number;
  series: SeriesRow[];
  bucketSeconds: number;
  recording: RecordingStats | null;
  errors: ErrorGroup[];
  feed: FeedItem[];
  installations: Installation[];
  installsTotal: number;
  health: HealthDiag | null;
  insights: Insights | null;
}

function InstallationDetail({ inst }: { inst: Installation }) {
  const snap = inst.snapshot;
  const physical = snapNum(snap, "cpu_physical_cores");
  const logical = snapNum(snap, "cpu_logical_cores");
  const cores =
    physical !== null || logical !== null
      ? [
          physical !== null ? `${fmtInt(physical)} physical` : null,
          logical !== null ? `${fmtInt(logical)} logical` : null,
        ]
          .filter(Boolean)
          .join(" · ")
      : "—";
  const tracked = snap?.tracked_usernames;
  const trackedList = Array.isArray(tracked) ? tracked : [];
  const yesNo = (v: number | null) => (v === null ? "—" : v ? "on" : "off");
  const groups: Array<[string, Array<[string, string]>]> = [
    [
      "Network & identity",
      [
        ["Install ID", inst.install_id],
        ["Public IP", inst.last_ip ?? "—"],
        ["Country", inst.ip_country ?? "—"],
        ["IP last seen", inst.last_ip_at ? `${fmtRelative(inst.last_ip_at)} · ${fmtDateTime(inst.last_ip_at)}` : "—"],
        ["First seen", `${fmtRelative(inst.first_seen_at)} · ${fmtDateTime(inst.first_seen_at)}`],
        ["Last heartbeat", inst.last_heartbeat_at ? `${fmtRelative(inst.last_heartbeat_at)} · ${fmtDateTime(inst.last_heartbeat_at)}` : "—"],
        ["Snapshot at", inst.snapshot_at ? `${fmtRelative(inst.snapshot_at)} · ${fmtDateTime(inst.snapshot_at)}` : "—"],
      ],
    ],
    [
      "Hardware",
      [
        ["CPU", snapStr(snap, "cpu_model") ?? "—"],
        ["CPU cores", cores],
        ["RAM total", fmtGb(snapNum(snap, "ram_total_gb"))],
        ["RAM available", fmtGb(snapNum(snap, "ram_available_gb"))],
        ["RAM used", snapNum(snap, "ram_used_pct") !== null ? fmtPct((snapNum(snap, "ram_used_pct") ?? 0) / 100, 0) : "—"],
        ["GPU", snapStr(snap, "gpu_model") ?? "—"],
        ["GPUs", snapNum(snap, "gpu_count") !== null ? fmtInt(snapNum(snap, "gpu_count") ?? 0) : "—"],
        ["GPU VRAM", snapNum(snap, "gpu_vram_mb") !== null ? `${fmtInt(snapNum(snap, "gpu_vram_mb") ?? 0)} MB` : "—"],
        ["OS", [snapStr(snap, "os_release"), snapStr(snap, "os_version")].filter(Boolean).join(" · ") || "—"],
        ["Python", snapStr(snap, "python_version") ?? "—"],
        ["Locale", snapStr(snap, "locale_primary") ?? "—"],
        ["System uptime", fmtDuration(snapNum(snap, "system_uptime_sec"))],
        ["Timezone", fmtOffsetMinutes(snapNum(snap, "tz_offset_minutes"))],
      ],
    ],
    [
      "App & library",
      [
        ["Accounts tracked", snapNum(snap, "accounts_tracked") !== null ? fmtInt(snapNum(snap, "accounts_tracked") ?? 0) : inst.account_count_last !== null ? fmtInt(inst.account_count_last) : "—"],
        ["Live now", snapNum(snap, "accounts_live_now") !== null ? fmtInt(snapNum(snap, "accounts_live_now") ?? 0) : "—"],
        ["Recording now", snapNum(snap, "accounts_recording_now") !== null ? fmtInt(snapNum(snap, "accounts_recording_now") ?? 0) : "—"],
        ["Auto-record accounts", snapNum(snap, "accounts_auto_record") !== null ? fmtInt(snapNum(snap, "accounts_auto_record") ?? 0) : "—"],
        ["Recordings started (all time)", fmtInt(inst.recordings_started)],
        ["Recorded time (all time)", fmtHours(inst.recording_seconds_total)],
        ["Recordings on disk", snapNum(snap, "recordings_local_count") !== null ? `${fmtInt(snapNum(snap, "recordings_local_count") ?? 0)} · ${fmtSize(snapNum(snap, "recordings_local_size_mb") ?? 0)}` : "—"],
        ["Output disk", snapNum(snap, "output_total_gb") !== null ? `${fmtGb(snapNum(snap, "output_free_gb"))} free of ${fmtGb(snapNum(snap, "output_total_gb"))}` : snapNum(snap, "output_free_gb") !== null ? `${fmtGb(snapNum(snap, "output_free_gb"))} free` : "—"],
        ["Cookie profiles", snapNum(snap, "cookie_profile_count") !== null ? fmtInt(snapNum(snap, "cookie_profile_count") ?? 0) : "—"],
        ["Sessions (all time)", snapNum(snap, "local_total_sessions") !== null ? fmtInt(snapNum(snap, "local_total_sessions") ?? 0) : "—"],
        ["This session: done / failed / errors", [
          snapNum(snap, "session_recordings_completed"),
          snapNum(snap, "session_recordings_failed"),
          snapNum(snap, "session_errors"),
        ].every((v) => v !== null) ? `${fmtInt(snapNum(snap, "session_recordings_completed") ?? 0)} / ${fmtInt(snapNum(snap, "session_recordings_failed") ?? 0)} / ${fmtInt(snapNum(snap, "session_errors") ?? 0)}` : "—"],
        ["Checks this session", snapNum(snap, "checks_full_total") !== null ? fmtInt(snapNum(snap, "checks_full_total") ?? 0) : "—"],
        ["Rate-limit hits (session)", snapNum(snap, "rate_limit_hits_total") !== null ? fmtInt(snapNum(snap, "rate_limit_hits_total") ?? 0) : "—"],
        ["Request p95", snapNum(snap, "p95_latency_ms") !== null ? `${fmtInt(snapNum(snap, "p95_latency_ms") ?? 0)} ms` : "—"],
        ["Tracked creators", trackedList.length ? `${fmtInt(trackedList.length)} — @${trackedList.join(", @")}` : "—"],
      ],
    ],
    [
      "Settings (latest snapshot)",
      [
        ["Encoder", snapStr(snap, "encoder_setting") ?? "—"],
        ["FFmpeg detected", yesNo(snapNum(snap, "ffmpeg_available"))],
        ["Preview quality", snapStr(snap, "preview_quality") ?? "—"],
        ["Theme", snapStr(snap, "theme") ?? "—"],
        ["Browser profile", snapStr(snap, "fingerprint_profile") ?? "—"],
        ["Poll interval", snapNum(snap, "poll_interval_sec") !== null ? `${fmtInt(snapNum(snap, "poll_interval_sec") ?? 0)}s` : "—"],
        ["Auto-record", yesNo(snapNum(snap, "auto_record_enabled"))],
        ["Rate-limit saver", yesNo(snapNum(snap, "rate_saver_enabled"))],
        ["Update checks", yesNo(snapNum(snap, "update_check_enabled"))],
        ["Tikrec", yesNo(snapNum(snap, "use_tikrec_enabled"))],
      ],
    ],
  ];
  return (
    <div className="grid gap-x-6 gap-y-4 py-3 sm:grid-cols-2">
      {groups.map(([title, rows]) => (
        <div key={title}>
          <h3 className="mb-1.5 text-xs font-medium text-zinc-400">{title}</h3>
          <dl className="space-y-1 text-sm">
            {rows.map(([label, value]) => (
              <div key={label} className="flex items-baseline justify-between gap-3">
                <dt className="shrink-0 text-xs text-zinc-500">{label}</dt>
                <dd
                  className={`min-w-0 text-right text-xs break-words ${label === "Install ID" ? "font-mono" : "font-medium text-zinc-200"}`}
                  title={value}
                >
                  {value}
                </dd>
              </div>
            ))}
          </dl>
        </div>
      ))}
      {!snap && (
        <p className="text-xs text-zinc-500 sm:col-span-2">
          No heartbeat snapshot yet — hardware and settings appear after this install's next heartbeat (every 5 minutes while running).
        </p>
      )}
    </div>
  );
}

function DistributionPanel({ title, rows }: { title: string; rows: DistributionRow[] }) {
  return (
    <div>
      <h3 className="mb-2 text-xs font-medium text-zinc-400">{title}</h3>
      {rows.length ? (
        <ul className="space-y-2">
          {rows.map((row) => (
            <li key={row.value}>
              <div className="flex items-baseline justify-between gap-2 text-sm">
                <span className="truncate font-mono text-zinc-200">{row.value}</span>
                <span className="shrink-0 text-xs text-zinc-400">
                  {fmtInt(row.installs)} · {fmtPct(row.share, 0)}
                </span>
              </div>
              <div className="mt-0.5">
                <ShareBar share={row.share} />
              </div>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-sm text-zinc-500">No data</p>
      )}
    </div>
  );
}

export default function App() {
  const [auth, setAuth] = useState<"unknown" | "in" | "out">("unknown");
  const [data, setData] = useState<DashboardData>({
    overview: null, versions: [], versionsTotal: 0, series: [], bucketSeconds: 86400,
    recording: null, errors: [], feed: [], installations: [], installsTotal: 0, health: null, insights: null,
  });
  const [range, setRange] = useState<RangeName>("7d");
  const [offset, setOffset] = useState(0);
  const [expandedInstall, setExpandedInstall] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [updatedAt, setUpdatedAt] = useState<number | null>(null);
  const rangeRef = useRef(range);
  rangeRef.current = range;
  const offsetRef = useRef(offset);
  offsetRef.current = offset;

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const r = rangeRef.current;
      const off = offsetRef.current;
      const [overview, versions, activity, recording, errors, feed, installs, health, insights] = await Promise.all([
        api.overview(),
        api.versions(),
        api.activity(r),
        api.recording(r),
        api.errors(r),
        api.feed(30),
        api.installations(PAGE_SIZE, off),
        api.health(),
        api.insights(),
      ]);
      setData({
        overview,
        versions: versions.versions,
        versionsTotal: versions.total_installs,
        series: activity.series,
        bucketSeconds: activity.bucket_seconds,
        recording: recording.stats,
        errors: errors.groups,
        feed: feed.feed,
        installations: installs.installations,
        installsTotal: installs.total,
        health,
        insights,
      });
      setError("");
      setUpdatedAt(Math.floor(Date.now() / 1000));
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setAuth("out");
        return;
      }
      setError(err instanceof ApiError ? err.message : "Failed to load dashboard data");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        await api.me();
        if (!cancelled) setAuth("in");
      } catch {
        if (!cancelled) setAuth("out");
      }
    })();
    return () => { cancelled = true; };
  }, []);

  useEffect(() => {
    if (auth !== "in") return;
    void load();
    const timer = setInterval(() => void load(), 30_000);
    return () => clearInterval(timer);
  }, [auth, load, range, offset]);

  async function logout() {
    try { await api.logout(); } catch { /* session cookie is cleared server-side best effort */ }
    setAuth("out");
  }

  if (auth === "unknown") {
    return <main className="flex min-h-screen items-center justify-center text-zinc-400">Checking session…</main>;
  }
  if (auth === "out") {
    return <LoginScreen onLogin={() => setAuth("in")} />;
  }

  const o = data.overview;
  const rec = data.recording;
  const ins = data.insights;
  const avg = ins?.averages ?? {};
  const fleetStats: Array<[string, string]> = [
    ["Auto-record on", fmtPct(avg.auto_record_enabled)],
    ["FFmpeg detected", fmtPct(avg.ffmpeg_available)],
    ["Rate-limit saver", fmtPct(avg.rate_saver_enabled)],
    ["Update checks on", fmtPct(avg.update_check_enabled)],
    ["Tikrec enabled", fmtPct(avg.use_tikrec_enabled)],
    ["Poll interval (avg)", avg.poll_interval_sec != null ? `${Math.round(avg.poll_interval_sec)}s` : "—"],
    ["Accounts tracked (avg)", avg.accounts_tracked != null ? fmtInt(avg.accounts_tracked) : "—"],
    ["Live now (avg)", avg.accounts_live_now != null ? fmtInt(avg.accounts_live_now) : "—"],
    ["Cookie profiles (avg)", avg.cookie_profile_count != null ? fmtInt(avg.cookie_profile_count) : "—"],
    ["With cookie profile", fmtPct(avg.cookie_profiles_present_pct)],
    ["Recordings on disk (avg)", avg.recordings_local_count != null ? fmtInt(avg.recordings_local_count) : "—"],
    ["Library size (avg)", avg.recordings_local_size_mb != null ? fmtSize(avg.recordings_local_size_mb) : "—"],
    ["Disk free (avg)", avg.output_free_gb != null ? `${fmtInt(avg.output_free_gb)} GB` : "—"],
    ["RAM total (avg)", avg.ram_total_gb != null ? fmtGb(avg.ram_total_gb) : "—"],
    ["CPU cores (avg)", avg.cpu_logical_cores != null ? avg.cpu_logical_cores.toFixed(1) : "—"],
    ["GPUs per install (avg)", avg.gpu_count != null ? avg.gpu_count.toFixed(1) : "—"],
    ["GPU VRAM (avg)", avg.gpu_vram_mb != null ? `${fmtInt(avg.gpu_vram_mb)} MB` : "—"],
    ["Recorded all-time (avg)", avg.local_total_recording_seconds != null ? fmtHours(avg.local_total_recording_seconds) : "—"],
    ["Sessions all-time (avg)", avg.local_total_sessions != null ? fmtInt(avg.local_total_sessions) : "—"],
    ["Checks this session (avg)", avg.checks_full_total != null ? fmtInt(avg.checks_full_total) : "—"],
    ["Rate-limit hits (avg)", avg.rate_limit_hits_total != null ? fmtInt(avg.rate_limit_hits_total) : "—"],
    ["Request p95 (avg)", avg.p95_latency_ms != null ? `${fmtInt(avg.p95_latency_ms)} ms` : "—"],
    ["CDN failover (7d)", fmtPct(ins?.recordings.failover_pct)],
    ["Heartbeats", "every 5 min"],
  ];
  const distributionPanels: Array<[string, string]> = [
    ["encoder_setting", "Encoder setting"],
    ["preview_quality", "Preview quality"],
    ["theme", "Theme"],
    ["fingerprint_profile", "Browser profile"],
    ["python_version", "Python"],
    ["os_release", "Windows / OS"],
    ["locale_primary", "Locale"],
    ["cpu_model", "CPU model"],
    ["gpu_model", "GPU model"],
  ];
  const maxErrorCount = Math.max(1, ...data.errors.map((g) => g.count));
  const apiHealthy = data.health ? (data.health.error_rate_last_hour ?? 0) < 0.2 : null;

  return (
    <div className="min-h-screen">
      <header className="sticky top-0 z-10 border-b border-zinc-800 bg-zinc-950">
        <div className="mx-auto flex max-w-7xl flex-wrap items-center gap-3 px-4 py-3">
          <svg className="text-teal-300" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden>
            <circle cx="12" cy="12" r="3" fill="currentColor" stroke="none" />
            <path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.2 2.2M16.9 16.9l2.2 2.2M19.1 4.9l-2.2 2.2M7.1 16.9l-2.2 2.2" />
          </svg>
          <div className="mr-auto">
            <h1 className="text-sm leading-tight font-semibold">Live Recorder Studio</h1>
            <p className="text-xs text-zinc-500">TikTok live recordings · anonymous telemetry</p>
          </div>
          {apiHealthy !== null && (
            <span
              className={`flex items-center gap-1.5 text-xs ${
                apiHealthy ? "text-emerald-300" : "text-amber-300"
              }`}
              title="Error rate over the last hour"
            >
              <span className={`h-1.5 w-1.5 rounded-full ${apiHealthy ? "bg-emerald-400" : "bg-amber-400"}`} />
              API {apiHealthy ? "healthy" : "degraded"}
            </span>
          )}
          <span className="text-xs text-zinc-500">{updatedAt ? `Updated ${fmtRelative(updatedAt)}` : ""}</span>
          <button
            onClick={() => void load()}
            disabled={loading}
            className="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs font-medium text-zinc-300 transition hover:border-zinc-600 hover:text-zinc-100 disabled:opacity-50"
          >
            {loading ? "Refreshing…" : "Refresh"}
          </button>
          <button
            onClick={() => void logout()}
            className="rounded-md border border-zinc-700 bg-zinc-900 px-3 py-1.5 text-xs font-medium text-zinc-300 transition hover:border-zinc-600 hover:text-zinc-100"
          >
            Sign out
          </button>
        </div>
      </header>

      <main className="mx-auto max-w-7xl space-y-4 px-4 py-4">
        {error && (
          <p role="alert" className="rounded-md border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-sm text-rose-300">
            {error}
          </p>
        )}

        <div className="grid grid-cols-2 gap-px overflow-hidden rounded-lg border border-zinc-800 bg-zinc-800 lg:grid-cols-6">
          <Kpi label="Installations" value={o ? fmtInt(o.installs.total) : "—"} sub={data.versionsTotal ? `${fmtInt(data.versionsTotal)} reporting` : undefined} />
          <Kpi label="Active 24h" value={o ? fmtInt(o.installs.active_24h) : "—"} sub={o ? `${fmtInt(o.installs.active_7d)} in 7d · ${fmtInt(o.installs.active_30d)} in 30d` : undefined} />
          <Kpi label="Heartbeats 24h" value={o ? fmtInt(o.heartbeats_24h) : "—"} sub={o ? `${fmtInt(o.events_24h)} events total` : undefined} />
          <Kpi label="Sessions 24h" value={o ? fmtInt(o.sessions_24h) : "—"} sub={o?.avg_session_seconds_7d ? `avg session ${fmtDuration(o.avg_session_seconds_7d)} (7d)` : undefined} />
          <Kpi
            label="Recordings 24h"
            value={o ? fmtInt(o.recordings_24h.completed) : "—"}
            sub={o ? `${fmtInt(o.recordings_24h.failed)} failed · ${fmtPct(o.recordings_24h.success_rate, 0)} success` : undefined}
           
          />
          <Kpi
            label="Errors 24h"
            value={o ? fmtInt(o.errors_24h) : "—"}
            sub={o ? `${fmtPct(o.error_rate_24h)} of events` : undefined}
            tone={o && o.errors_24h ? "text-rose-300" : undefined}
          />
        </div>

        <div className="grid gap-4 lg:grid-cols-3">
          <Card className="lg:col-span-2">
            <div className="mb-3 flex flex-wrap items-center gap-2">
              <h2 className="mr-auto text-sm font-medium text-zinc-200">Activity</h2>
              {(["24h", "7d", "30d"] as RangeName[]).map((r) => (
                <button
                  key={r}
                  onClick={() => setRange(r)}
                  className={`rounded-md px-2.5 py-1 text-xs font-medium transition ${
                    range === r ? "bg-zinc-100 text-zinc-900" : "border border-zinc-700 bg-zinc-900 text-zinc-400 hover:border-zinc-600 hover:text-zinc-100"
                  }`}
                >
                  {r}
                </button>
              ))}
            </div>
            {data.series.length ? (
              <ActivityChart series={data.series} bucketSeconds={data.bucketSeconds} />
            ) : (
              <p className="py-10 text-center text-sm text-zinc-500">No telemetry yet. Opted-in installs will appear here after their next heartbeat.</p>
            )}
          </Card>

          <Card title="Version adoption">
            {data.versions.length ? (
              <ul className="space-y-3">
                {data.versions.map((v) => (
                  <li key={v.app_version}>
                    <div className="mb-1 flex items-baseline justify-between text-sm">
                      <span className="font-mono font-semibold text-zinc-100">v{v.app_version}</span>
                      <span className="text-zinc-400">
                        {fmtInt(v.installs)} · {fmtPct(v.share, 0)}
                      </span>
                    </div>
                    <ShareBar share={v.share} />
                    <div className="mt-0.5 text-xs text-zinc-500">last seen {fmtRelative(v.last_seen_at)}</div>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-sm text-zinc-500">No installations reporting yet.</p>
            )}
          </Card>
        </div>

        <div className="grid gap-4 lg:grid-cols-3">
          <Card title={`Recording usage (${range})`}>
            {rec ? (
              <dl className="grid grid-cols-2 gap-x-4 gap-y-3 text-sm">
                <div><dt className="text-xs text-zinc-500">Started</dt><dd className="text-lg font-semibold tabular-nums">{fmtInt(rec.started)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Completed</dt><dd className="text-lg font-semibold text-zinc-100 tabular-nums">{fmtInt(rec.completed)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Failed</dt><dd className="text-lg font-semibold text-rose-300 tabular-nums">{fmtInt(rec.failed)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Success rate</dt><dd className="text-lg font-semibold tabular-nums">{fmtPct(rec.success_rate, 0)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Recorded time</dt><dd className="font-semibold tabular-nums">{fmtHours(rec.seconds)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Avg recording</dt><dd className="font-semibold tabular-nums">{fmtDuration(rec.avg_seconds)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Data recorded</dt><dd className="font-semibold tabular-nums">{fmtSize(rec.total_mb)}</dd></div>
                <div><dt className="text-xs text-zinc-500">Last 7 days</dt><dd className="font-semibold tabular-nums">{o ? `${fmtInt(o.recordings_7d.completed)} done · ${fmtHours(o.recordings_7d.seconds)}` : "—"}</dd></div>
              </dl>
            ) : (
              <p className="text-sm text-zinc-500">Loading…</p>
            )}
          </Card>

          <Card title={`Errors (${range})`}>
            {data.errors.length ? (
              <ul className="space-y-2.5">
                {data.errors.map((g) => (
                  <li key={`${g.error_kind}-${g.error_detail ?? ""}-${g.error_stage}`}>
                    <div className="flex items-baseline justify-between gap-2 text-sm">
                      <span
                        className="min-w-0"
                        title={`${g.error_kind}${g.error_detail ? ` / ${g.error_detail}` : ""} · ${g.error_stage}`}
                      >
                        <span className="font-medium text-rose-200">{g.error_kind.replace(/_/g, " ")}</span>
                        {detailLabel(g.error_detail) && detailLabel(g.error_detail) !== g.error_kind.replace(/_/g, " ") && (
                          <span className="ml-1.5 font-mono text-xs text-zinc-200">{detailLabel(g.error_detail)}</span>
                        )}{" "}
                        <span className="text-xs text-zinc-500">{g.error_stage}</span>
                      </span>
                      <span className="tabular-nums text-zinc-300">{fmtInt(g.count)}</span>
                    </div>
                    <div className="mt-1 h-1.5 w-full overflow-hidden rounded bg-zinc-800">
                      <div className="h-full bg-rose-400" style={{ width: `${(g.count / maxErrorCount) * 100}%` }} />
                    </div>
                    <div className="mt-0.5 text-xs text-zinc-500">last {fmtRelative(g.last_seen_at)}</div>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-sm text-zinc-500">No errors reported in this range.</p>
            )}
          </Card>

          <Card title="API health (last hour)">
            {data.health ? (
              <dl className="space-y-2.5 text-sm">
                <div className="flex justify-between"><dt className="text-zinc-400">Events ingested</dt><dd className="font-semibold tabular-nums">{fmtInt(data.health.events_last_hour)}</dd></div>
                <div className="flex justify-between"><dt className="text-zinc-400">Error rate</dt><dd className={`font-semibold tabular-nums ${data.health.errors_last_hour ? "text-rose-300" : "text-emerald-300"}`}>{fmtPct(data.health.error_rate_last_hour, 1)}</dd></div>
                <div className="flex justify-between"><dt className="text-zinc-400">Active installs</dt><dd className="font-semibold tabular-nums">{fmtInt(data.health.installs_active_1h)}</dd></div>
                <div className="flex justify-between"><dt className="text-zinc-400">Stored events</dt><dd className="font-semibold tabular-nums">{fmtInt(data.health.events_total)}</dd></div>
                <div className="flex justify-between gap-2"><dt className="text-zinc-400">Newest event</dt><dd className="text-right font-medium">{data.health.newest_event_at ? `${fmtRelative(data.health.newest_event_at)} · ${fmtDateTime(data.health.newest_event_at)}` : "—"}</dd></div>
                <div className="flex justify-between gap-2"><dt className="text-zinc-400">Oldest retained</dt><dd className="text-right font-medium">{fmtDateTime(data.health.oldest_event_at)}</dd></div>
              </dl>
            ) : (
              <p className="text-sm text-zinc-500">Loading…</p>
            )}
            <p className="mt-3 border-t border-zinc-800 pt-3 text-xs leading-relaxed text-zinc-500">
              Events are retained for 90 days, then pruned by a daily cron. The last public IP + country per
              installation is kept on its installation row (admin-only, erased on opt-out); no stream URLs or
              filenames are stored.
            </p>
          </Card>
        </div>

        <Card title="Fleet snapshot — latest heartbeat per install">
          {ins ? (
            <>
              <p className="mb-3 text-xs text-zinc-400">
                {fmtInt(ins.fleet.with_snapshot)} of {fmtInt(ins.fleet.total)} installs reporting a snapshot (
                {fmtPct(ins.fleet.coverage, 0)} coverage)
                {ins.fleet.latest_snapshot_at ? ` · newest ${fmtRelative(ins.fleet.latest_snapshot_at)}` : ""}
              </p>
              <dl className="mb-4 grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-3 lg:grid-cols-5">
                {fleetStats.map(([label, value]) => (
                  <div key={label}>
                    <dt className="text-xs text-zinc-500">{label}</dt>
                    <dd className="text-base font-semibold tabular-nums">{value}</dd>
                  </div>
                ))}
              </dl>
              <div className="grid gap-4 border-t border-zinc-800 pt-4 sm:grid-cols-2 lg:grid-cols-4">
                {distributionPanels.map(([key, title]) => (
                  <DistributionPanel key={key} title={title} rows={ins.distributions[key] ?? []} />
                ))}
              </div>
              {ins.top_creators?.length ? (
                <div className="mt-4 border-t border-zinc-800 pt-4">
                  <h3 className="mb-2 text-xs font-medium text-zinc-400">
                    Most tracked creators
                  </h3>
                  <ul className="grid gap-x-6 gap-y-1.5 sm:grid-cols-2 lg:grid-cols-3">
                    {ins.top_creators.slice(0, 18).map((c) => (
                      <li key={c.username} className="flex items-baseline justify-between gap-2 text-sm">
                        <span className="truncate font-mono text-zinc-100">@{c.username}</span>
                        <span className="shrink-0 text-xs whitespace-nowrap text-zinc-400">
                          {fmtInt(c.installs_tracking)} tracking · {fmtInt(c.recordings_completed)} recorded
                        </span>
                      </li>
                    ))}
                  </ul>
                </div>
              ) : null}
            </>
          ) : (
            <p className="text-sm text-zinc-500">
              Loading… (snapshots arrive with the 5-minute heartbeat)
            </p>
          )}
        </Card>

        <div className="grid gap-4 lg:grid-cols-5">
          <Card title="Recent activity" className="lg:col-span-2">
            {data.feed.length ? (
              <ul className="max-h-[420px] space-y-1 overflow-y-auto pr-1">
                {data.feed.map((item) => (
                  <li key={item.id} className="flex items-start gap-2.5 rounded-lg px-2 py-1.5 hover:bg-zinc-800/60">
                    <span className={`mt-1.5 h-2 w-2 shrink-0 rounded-full ${FEED_META[item.event_type]?.dot ?? "bg-zinc-400"}`} />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-sm text-zinc-200">{feedLabel(item)}</span>
                      <span className="block font-mono text-xs text-zinc-500">
                        install {item.install_short} · v{item.app_version ?? "?"} · {item.os ?? "?"}
                      </span>
                    </span>
                    <span className="shrink-0 text-xs whitespace-nowrap text-zinc-500">{fmtRelative(item.occurred_at)}</span>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-sm text-zinc-500">No activity yet.</p>
            )}
          </Card>

          <Card title="Installations" className="lg:col-span-3">
            {data.installations.length ? (
              <>
                <div className="overflow-x-auto">
                  <table className="w-full text-left text-sm">
                    <thead>
                      <tr className="border-b border-zinc-800 text-xs text-zinc-500">
                        <th className="py-2 pr-3 font-medium">Install</th>
                        <th className="py-2 pr-3 font-medium">Version</th>
                        <th className="py-2 pr-3 font-medium">Platform</th>
                        <th className="py-2 pr-3 font-medium">IP / country</th>
                        <th className="py-2 pr-3 font-medium">Hardware</th>
                        <th className="py-2 pr-3 font-medium">Last seen</th>
                        <th className="py-2 pr-3 text-right font-medium">Events</th>
                        <th className="py-2 pr-3 text-right font-medium">Recordings ✓/✗</th>
                        <th className="py-2 pr-3 text-right font-medium">Errors</th>
                        <th className="py-2 font-medium"><span className="sr-only">Details</span></th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.installations.map((inst) => {
                        const snap = inst.snapshot;
                        const cpu = snapStr(snap, "cpu_model");
                        const gpu = snapStr(snap, "gpu_model");
                        const logical = snapNum(snap, "cpu_logical_cores");
                        const ram = snapNum(snap, "ram_total_gb");
                        const hardwareLine2 = [
                          ram !== null ? fmtGb(ram) : null,
                          gpu,
                        ].filter(Boolean).join(" · ");
                        const expanded = expandedInstall === inst.install_id;
                        return (
                          <Fragment key={inst.install_id}>
                            <tr className="border-b border-zinc-800/60 last:border-0">
                              <td className="py-2 pr-3" title={inst.install_id}>
                                <span className="font-mono text-xs text-zinc-200">{inst.install_short}…</span>
                                <span className="block text-[11px] whitespace-nowrap text-zinc-500">since {fmtRelative(inst.first_seen_at)}</span>
                              </td>
                              <td className="py-2 pr-3 font-mono text-xs">v{inst.app_version ?? "?"}</td>
                              <td className="py-2 pr-3 text-xs whitespace-nowrap text-zinc-400">
                                {inst.os ?? "?"} · {inst.arch ?? "?"}
                                {snapStr(snap, "os_release") && (
                                  <span className="block text-[11px] text-zinc-500">
                                    {snapStr(snap, "os_release")}
                                    {snapStr(snap, "os_version") ? ` · ${snapStr(snap, "os_version")}` : ""}
                                  </span>
                                )}
                              </td>
                              <td className="py-2 pr-3 text-xs whitespace-nowrap">
                                {inst.last_ip ? (
                                  <>
                                    <span className="font-mono text-zinc-200" title={inst.last_ip_at ? `Last seen ${fmtDateTime(inst.last_ip_at)}` : inst.last_ip}>
                                      {inst.last_ip}
                                    </span>
                                    {inst.ip_country && (
                                      <span className="ml-1.5 rounded border border-zinc-700 bg-zinc-800 px-1 py-px font-mono text-[10px] text-zinc-300" title="Country (from collector IP)">
                                        {inst.ip_country}
                                      </span>
                                    )}
                                  </>
                                ) : (
                                  <span className="text-zinc-500">—</span>
                                )}
                              </td>
                              <td className="py-2 pr-3 text-xs">
                                {cpu || hardwareLine2 ? (
                                  <>
                                    <span className="block max-w-[240px] truncate text-zinc-200" title={[cpu, logical !== null ? `${fmtInt(logical)} threads` : null].filter(Boolean).join(" · ")}>
                                      {cpu ?? "—"}
                                      {logical !== null && <span className="text-zinc-500"> · {fmtInt(logical)}c</span>}
                                    </span>
                                    {hardwareLine2 && (
                                      <span className="block max-w-[240px] truncate text-[11px] text-zinc-500" title={hardwareLine2}>{hardwareLine2}</span>
                                    )}
                                  </>
                                ) : (
                                  <span className="text-zinc-500">—</span>
                                )}
                              </td>
                              <td className="py-2 pr-3 text-xs whitespace-nowrap text-zinc-400" title={fmtDateTime(inst.last_seen_at)}>{fmtRelative(inst.last_seen_at)}</td>
                              <td className="py-2 pr-3 text-right tabular-nums">{fmtInt(inst.events)}</td>
                              <td className="py-2 pr-3 text-right tabular-nums">
                                <span className="text-zinc-100">{fmtInt(inst.recordings_completed)}</span>
                                <span className="text-zinc-500"> / </span>
                                <span className={inst.recordings_failed ? "text-rose-300" : "text-zinc-400"}>{fmtInt(inst.recordings_failed)}</span>
                              </td>
                              <td className={`py-2 pr-3 text-right tabular-nums ${inst.errors ? "text-rose-300" : "text-zinc-400"}`}>{fmtInt(inst.errors)}</td>
                              <td className="py-2 text-right">
                                <button
                                  onClick={() => setExpandedInstall(expanded ? null : inst.install_id)}
                                  aria-expanded={expanded}
                                  className="rounded-md border border-zinc-700 px-2 py-0.5 text-[11px] font-medium text-zinc-300 transition hover:border-zinc-600 hover:text-zinc-100"
                                >
                                  {expanded ? "Hide" : "Details"}
                                </button>
                              </td>
                            </tr>
                            {expanded && (
                              <tr className="border-b border-zinc-800/60 bg-zinc-950/60 last:border-0">
                                <td colSpan={10} className="px-1 pb-2">
                                  <InstallationDetail inst={inst} />
                                </td>
                              </tr>
                            )}
                          </Fragment>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
                <div className="mt-3 flex items-center justify-between text-xs text-zinc-400">
                  <span>{data.installsTotal ? `${fmtInt(Math.min(offset + PAGE_SIZE, data.installsTotal))} of ${fmtInt(data.installsTotal)}` : ""}</span>
                  <span className="flex gap-2">
                    <button
                      onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
                      disabled={offset === 0}
                      className="rounded-md border border-zinc-700 px-2.5 py-1 font-medium text-zinc-200 transition hover:border-zinc-600 disabled:cursor-not-allowed disabled:opacity-40"
                    >
                      Previous
                    </button>
                    <button
                      onClick={() => setOffset(offset + PAGE_SIZE)}
                      disabled={offset + PAGE_SIZE >= data.installsTotal}
                      className="rounded-md border border-zinc-700 px-2.5 py-1 font-medium text-zinc-200 transition hover:border-zinc-600 disabled:cursor-not-allowed disabled:opacity-40"
                    >
                      Next
                    </button>
                  </span>
                </div>
              </>
            ) : (
              <p className="text-sm text-zinc-500">No installations reporting yet.</p>
            )}
          </Card>
        </div>

        <footer className="pb-4 text-xs text-zinc-600">
          Anonymous telemetry only · 90-day retention · Source: Cloudflare D1 · Desktop clients are opt-in (Settings checkbox, off by default) and can turn it off anytime or with TLR_TELEMETRY=0
        </footer>
      </main>
    </div>
  );
}
