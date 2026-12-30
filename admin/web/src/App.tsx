import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { ApiError, api } from "./api";
import { ActivityChart, ShareBar } from "./components/charts";
import { WorldInstallMap } from "./components/worldMap";
import { countryFlag, countryName } from "./countries";
import { fmtDateTime, fmtDuration, fmtGb, fmtHours, fmtInt, fmtPct, fmtRelative, fmtSize } from "./format";
import type {
  DistributionRow,
  ErrorGroup,
  FeedbackItem,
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
const FEED_LIMIT = 30;
const FEEDBACK_LIMIT = 50;
const AUTO_REFRESH_MS = 5 * 60_000;

function messageOf(err: unknown): string {
  return err instanceof ApiError ? err.message : "Request failed";
}

function BrandMark({ className = "text-accent" }: { className?: string }) {
  return (
    <svg className={className} width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" aria-hidden>
      <circle cx="12" cy="12" r="3" fill="currentColor" stroke="none" />
      <path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.2 2.2M16.9 16.9l2.2 2.2M19.1 4.9l-2.2 2.2M7.1 16.9l-2.2 2.2" />
    </svg>
  );
}

function Panel({
  id,
  title,
  subtitle,
  actions,
  children,
  className = "",
  bodyClassName = "panel-body",
}: {
  id?: string;
  title?: string;
  subtitle?: string;
  actions?: React.ReactNode;
  children: React.ReactNode;
  className?: string;
  bodyClassName?: string;
}) {
  return (
    <section id={id} className={`panel ${className}`}>
      {(title || actions) && (
        <div className="panel-head">
          <div className="min-w-0">
            {title && <h3 className="panel-title">{title}</h3>}
            {subtitle && <p className="panel-subtitle">{subtitle}</p>}
          </div>
          {actions && <div className="flex items-center gap-2">{actions}</div>}
        </div>
      )}
      <div className={bodyClassName}>{children}</div>
    </section>
  );
}

function Section({
  id,
  title,
  subtitle,
  actions,
  children,
}: {
  id?: string;
  title: string;
  subtitle?: string;
  actions?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <section id={id} className="scroll-mt-20">
      <div className="section-head">
        <div>
          <h2 className="section-title">{title}</h2>
          {subtitle && <p className="section-subtitle">{subtitle}</p>}
        </div>
        {actions && <div className="flex items-center gap-2">{actions}</div>}
      </div>
      <div className="space-y-4">{children}</div>
    </section>
  );
}

function KpiCard({ label, value, sub, alert = false }: { label: string; value: string; sub?: string; alert?: boolean }) {
  return (
    <div className="panel px-5 py-4">
      <div className="eyebrow">{label}</div>
      <div className={`mt-2 text-[28px] leading-none font-semibold tracking-[-0.02em] num ${alert ? "text-rose-300" : "text-ink"}`}>
        {value}
      </div>
      {sub && <div className="mt-2 text-xs text-ink-muted">{sub}</div>}
    </div>
  );
}

function MiniStat({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div className="px-5 py-3">
      <div className="text-[11px] text-ink-muted">{label}</div>
      <div className="mt-0.5 flex items-baseline gap-2">
        <span className="text-sm font-semibold num text-ink">{value}</span>
        {sub && <span className="truncate text-[11px] text-ink-muted">{sub}</span>}
      </div>
    </div>
  );
}

function Metric({ label, value, alert = false }: { label: string; value: string; alert?: boolean }) {
  return (
    <div>
      <div className="text-xs text-ink-muted">{label}</div>
      <div className={`mt-1 text-xl font-semibold tracking-[-0.02em] num ${alert ? "text-rose-300" : "text-ink"}`}>{value}</div>
    </div>
  );
}

function EmptyState({ title, hint }: { title: string; hint?: string }) {
  return (
    <div className="empty">
      <p className="text-xs font-medium text-ink-soft">{title}</p>
      {hint && <p className="max-w-sm text-xs text-ink-muted">{hint}</p>}
    </div>
  );
}

function LoadingDashboard() {
  return (
    <div className="space-y-8" aria-busy="true" aria-label="Loading dashboard">
      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {[0, 1, 2, 3].map((i) => (
          <div key={i} className="panel px-5 py-4">
            <div className="skeleton h-3 w-24" />
            <div className="skeleton mt-3 h-7 w-20" />
            <div className="skeleton mt-3 h-3 w-36" />
          </div>
        ))}
      </div>
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="panel p-5 lg:col-span-2">
          <div className="skeleton h-3 w-28" />
          <div className="skeleton mt-5 h-44 w-full" />
        </div>
        <div className="panel p-5">
          <div className="skeleton h-3 w-28" />
          <div className="skeleton mt-5 h-44 w-full" />
        </div>
      </div>
      <div className="grid gap-4 lg:grid-cols-3">
        {[0, 1, 2].map((i) => (
          <div key={i} className="panel p-5">
            <div className="skeleton h-3 w-28" />
            <div className="skeleton mt-5 h-36 w-full" />
          </div>
        ))}
      </div>
    </div>
  );
}

const HEALTH_BADGE: Record<HealthDiag["status"], { label: string; cls: string }> = {
  healthy: { label: "Healthy", cls: "badge-good" },
  idle: { label: "Idle", cls: "badge-neutral" },
  client_errors: { label: "Client errors", cls: "badge-warn" },
};

const FEED_META: Record<string, { label: string; dot: string }> = {
  app_started: { label: "App started", dot: "bg-zinc-500" },
  app_shutdown: { label: "App shut down", dot: "bg-zinc-500" },
  heartbeat: { label: "Heartbeat", dot: "bg-zinc-500" },
  recording_started: { label: "Recording started", dot: "bg-accent-dim" },
  recording_completed: { label: "Recording completed", dot: "bg-emerald-400" },
  recording_failed: { label: "Recording failed", dot: "bg-rose-400" },
  app_error: { label: "App error", dot: "bg-rose-400" },
};

const FEEDBACK_CATEGORY: Record<FeedbackItem["category"], { label: string; cls: string }> = {
  bug: { label: "Bug", cls: "badge-bad" },
  idea: { label: "Idea", cls: "badge-info" },
  question: { label: "Question", cls: "badge-violet" },
  other: { label: "Other", cls: "badge-neutral" },
};

const DISTRIBUTIONS: Array<[string, string]> = [
  ["os_release", "OS"],
  ["cpu_model", "CPU"],
  ["gpu_model", "GPU"],
  ["encoder_setting", "Encoder"],
  ["preview_quality", "Preview"],
  ["theme", "Theme"],
  ["fingerprint_profile", "Browser"],
  ["python_version", "Python"],
  ["locale_primary", "Locale"],
];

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
    return `${base} (${fmtDuration(item.recording_seconds)})`;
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
      setError(messageOf(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="flex min-h-screen items-center justify-center px-4 py-10">
      <form onSubmit={submit} className="panel w-full max-w-sm p-6">
        <div className="flex items-center gap-2.5">
          <BrandMark />
          <div>
            <h1 className="text-sm font-semibold tracking-[-0.01em]">Live Recorder Studio</h1>
            <p className="text-xs text-ink-muted">Telemetry admin</p>
          </div>
        </div>
        <p className="mt-5 text-xs leading-relaxed text-ink-soft">
          Enter the admin token configured on the Worker to view opted-in installation telemetry.
        </p>
        <label className="mt-5 block text-xs font-medium text-ink-soft" htmlFor="token">
          Admin token
        </label>
        <input
          id="token"
          type="password"
          autoComplete="current-password"
          value={token}
          onChange={(e) => setToken(e.target.value)}
          placeholder="ADMIN_TOKEN"
          className="mt-1.5 w-full rounded-md border border-line bg-canvas px-3 py-2 text-xs text-ink placeholder:text-ink-muted focus:border-accent/60 focus:outline-none"
        />
        {error && (
          <p role="alert" className="mt-3 rounded-md border border-rose-500/25 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">
            {error}
          </p>
        )}
        <button type="submit" disabled={busy || !token.trim()} className="btn btn-primary mt-4 w-full py-2">
          {busy ? "Signing in" : "Sign in"}
        </button>
        <p className="mt-5 border-t border-line-soft pt-4 text-[11px] leading-relaxed text-ink-muted">
          Telemetry includes tracked creator usernames, recording counts and durations per creator, app version,
          launch and heartbeat times, coarse error types, coarse hardware details and the country code the collector
          sees, from opted-in installs. No IP addresses, stream URLs, filenames, cookies or recording content.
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
  feedback: FeedbackItem[];
  installations: Installation[];
  installsTotal: number;
  health: HealthDiag | null;
  insights: Insights | null;
}

function CountryLabel({ code }: { code: string | null }) {
  const flag = countryFlag(code);
  if (!flag) return <span className="text-ink-muted">—</span>;
  return (
    <span className="inline-flex items-center gap-1.5" title={`${countryName(code)} (${code})`}>
      <img src={flag} alt="" className="h-3 w-4 shrink-0 rounded-[2px] object-cover" />
      <span>{countryName(code)}</span>
    </span>
  );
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
  const groups: Array<[string, Array<[string, React.ReactNode]>]> = [
    [
      "Network and identity",
      [
        ["Install ID", inst.install_id],
        ["Country", <CountryLabel code={inst.ip_country} />],
        ["Country seen", inst.ip_country_at ? `${fmtRelative(inst.ip_country_at)} · ${fmtDateTime(inst.ip_country_at)}` : "—"],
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
      "App and library",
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
        ["Tracked creators", trackedList.length ? `@${trackedList.join(", @")}` : "—"],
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
    <div className="grid gap-x-8 gap-y-5 px-5 py-4 sm:grid-cols-2 xl:grid-cols-4">
      {groups.map(([title, rows]) => (
        <div key={title}>
          <h4 className="eyebrow mb-2">{title}</h4>
          <dl>
            {rows.map(([label, value]) => (
              <div key={label} className="kv-row">
                <dt className="shrink-0 text-[11px] text-ink-muted">{label}</dt>
                <dd
                  className={`min-w-0 text-right text-xs break-words ${label === "Install ID" ? "mono text-[11px] text-ink-soft" : "text-ink"}`}
                  title={typeof value === "string" ? value : undefined}
                >
                  {value}
                </dd>
              </div>
            ))}
          </dl>
        </div>
      ))}
      {!snap && (
        <p className="text-xs text-ink-muted sm:col-span-2 xl:col-span-4">
          No heartbeat snapshot yet. Hardware and settings appear after this install's next heartbeat, every 5 minutes while running.
        </p>
      )}
    </div>
  );
}

function DistributionPanel({ rows }: { rows: DistributionRow[] }) {
  return (
    <div>
      {rows.length ? (
        <ul className="space-y-3">
          {rows.map((row) => (
            <li key={row.value}>
              <div className="flex items-baseline justify-between gap-3 text-xs">
                <span className="mono truncate text-ink-soft" title={row.value}>{row.value}</span>
                <span className="shrink-0 text-ink-muted">
                  {fmtInt(row.installs)} · {fmtPct(row.share, 0)}
                </span>
              </div>
              <div className="mt-1.5">
                <ShareBar share={row.share} tone="neutral" />
              </div>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-xs text-ink-muted">No data yet.</p>
      )}
    </div>
  );
}

export default function App() {
  const [auth, setAuth] = useState<"unknown" | "in" | "out">("unknown");
  const [data, setData] = useState<DashboardData>({
    overview: null, versions: [], versionsTotal: 0, series: [], bucketSeconds: 86400,
    recording: null, errors: [], feed: [], feedback: [], installations: [], installsTotal: 0, health: null, insights: null,
  });
  const [range, setRange] = useState<RangeName>("7d");
  const [offset, setOffset] = useState(0);
  const [expandedInstall, setExpandedInstall] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [feedbackError, setFeedbackError] = useState("");
  const [refreshingFeedback, setRefreshingFeedback] = useState(false);
  const [replyingTo, setReplyingTo] = useState<number | null>(null);
  const [replyDraft, setReplyDraft] = useState("");
  const [replyError, setReplyError] = useState("");
  const [replySending, setReplySending] = useState(false);
  const [replySentFor, setReplySentFor] = useState<number | null>(null);
  const replyBusyRef = useRef(false);
  const [loading, setLoading] = useState(false);
  const [cleaning, setCleaning] = useState(false);
  const [updatedAt, setUpdatedAt] = useState<number | null>(null);
  const [showAllErrors, setShowAllErrors] = useState(false);
  const [showAllVersions, setShowAllVersions] = useState(false);
  const [showFleetMetrics, setShowFleetMetrics] = useState(false);
  const [showAllCreators, setShowAllCreators] = useState(false);
  const [distKey, setDistKey] = useState("os_release");
  const rangeRef = useRef(range);
  rangeRef.current = range;
  const offsetRef = useRef(offset);
  offsetRef.current = offset;
  const lastSuccessAtRef = useRef(0);
  const loadInFlightRef = useRef(false);

  const load = useCallback(async () => {
    loadInFlightRef.current = true;
    setLoading(true);
    try {
      const r = rangeRef.current;
      const off = offsetRef.current;
      // For 7d the overview response already includes recordings_7d, so skip the duplicate recording endpoint.
      const results = await Promise.allSettled([
        api.overview(),
        api.versions(),
        api.activity(r),
        r === "7d" ? Promise.resolve(null) : api.recording(r),
        api.errors(r),
        api.feed(FEED_LIMIT),
        api.feedback(FEEDBACK_LIMIT),
        api.installations(PAGE_SIZE, off),
        api.health(),
        api.insights(),
      ]);
      const [overviewR, versionsR, activityR, recordingR, errorsR, feedR, feedbackR, installsR, healthR, insightsR] = results;

      const unauthorized = results.some(
        (res) => res.status === "rejected" && res.reason instanceof ApiError && res.reason.status === 401,
      );
      if (unauthorized) {
        setAuth("out");
        return;
      }

      setData((prev) => ({
        overview: overviewR.status === "fulfilled" ? overviewR.value : prev.overview,
        versions: versionsR.status === "fulfilled" ? versionsR.value.versions : prev.versions,
        versionsTotal: versionsR.status === "fulfilled" ? versionsR.value.total_installs : prev.versionsTotal,
        series: activityR.status === "fulfilled" ? activityR.value.series : prev.series,
        bucketSeconds: activityR.status === "fulfilled" ? activityR.value.bucket_seconds : prev.bucketSeconds,
        recording: r === "7d"
          ? (overviewR.status === "fulfilled" ? overviewR.value.recordings_7d : prev.recording)
          : (recordingR.status === "fulfilled" && recordingR.value ? recordingR.value.stats : prev.recording),
        errors: errorsR.status === "fulfilled" ? errorsR.value.groups : prev.errors,
        feed: feedR.status === "fulfilled" ? feedR.value.feed : prev.feed,
        feedback: feedbackR.status === "fulfilled" ? feedbackR.value.feedback : prev.feedback,
        installations: installsR.status === "fulfilled" ? installsR.value.installations : prev.installations,
        installsTotal: installsR.status === "fulfilled" ? installsR.value.total : prev.installsTotal,
        health: healthR.status === "fulfilled" ? healthR.value : prev.health,
        insights: insightsR.status === "fulfilled" ? insightsR.value : prev.insights,
      }));

      setFeedbackError(feedbackR.status === "rejected" ? messageOf(feedbackR.reason) : "");
      const failures = results.filter((res, i) => res.status === "rejected" && i !== 6) as PromiseRejectedResult[];
      if (failures.length) {
        setError(failures.length === 1 ? messageOf(failures[0]?.reason) : `${failures.length} requests failed. Showing the data that loaded.`);
      } else {
        setError("");
      }
      if (results.some((res, i) => res.status === "fulfilled" && !(r === "7d" && i === 3))) {
        const now = Date.now();
        lastSuccessAtRef.current = now;
        setUpdatedAt(Math.floor(now / 1000));
      }
    } finally {
      loadInFlightRef.current = false;
      setLoading(false);
    }
  }, []);

  const refreshFeedback = useCallback(async () => {
    setRefreshingFeedback(true);
    try {
      const r = await api.feedback(FEEDBACK_LIMIT);
      setData((prev) => ({ ...prev, feedback: r.feedback }));
      setFeedbackError("");
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setAuth("out");
      } else {
        setFeedbackError(messageOf(err));
      }
    } finally {
      setRefreshingFeedback(false);
    }
  }, []);

  function closeReply() {
    setReplyingTo(null);
    setReplyDraft("");
    setReplyError("");
  }

  function openReply(id: number) {
    if (replyingTo === id) {
      closeReply();
      return;
    }
    setReplyingTo(id);
    setReplyDraft("");
    setReplyError("");
    setReplySentFor(null);
  }

  async function sendReply(id: number) {
    const message = replyDraft;
    if (!message.trim() || replyBusyRef.current) return;
    replyBusyRef.current = true;
    setReplySending(true);
    setReplyError("");
    setReplySentFor(null);
    try {
      const r = await api.replyToFeedback(id, message);
      setData((prev) => ({
        ...prev,
        feedback: prev.feedback.map((item) =>
          item.id === id
            ? {
                ...item,
                reply_count: item.reply_count + 1,
                last_reply_at: r.reply?.created_at ?? Math.floor(Date.now() / 1000),
              }
            : item,
        ),
      }));
      closeReply();
      setReplySentFor(id);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setAuth("out");
      } else {
        setReplyError(messageOf(err));
      }
    } finally {
      replyBusyRef.current = false;
      setReplySending(false);
    }
  }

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
    const timer = setInterval(() => {
      if (document.hidden || loadInFlightRef.current) return;
      void load();
    }, AUTO_REFRESH_MS);
    const onVisibilityChange = () => {
      if (document.hidden || loadInFlightRef.current) return;
      if (Date.now() - lastSuccessAtRef.current >= AUTO_REFRESH_MS) {
        void load();
      }
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisibilityChange);
    };
  }, [auth, load, range, offset]);

  async function cleanDuplicates() {
    setCleaning(true);
    setNotice("");
    try {
      const r = await api.dedupe();
      setNotice(`Cleaned ${r.events_removed} duplicate event(s) and merged ${r.installs_merged} duplicate installation(s).`);
      await load();
    } catch (err) {
      setNotice(messageOf(err));
    } finally {
      setCleaning(false);
    }
  }

  async function logout() {
    try { await api.logout(); } catch { /* session cookie is cleared server-side best effort */ }
    setAuth("out");
  }

  if (auth === "unknown") {
    return (
      <main className="flex min-h-screen items-center justify-center text-xs text-ink-muted" aria-busy="true">
        Checking session
      </main>
    );
  }
  if (auth === "out") {
    return <LoginScreen onLogin={() => setAuth("in")} />;
  }

  const o = data.overview;
  const rec = data.recording;
  const ins = data.insights;
  const avg = ins?.averages ?? {};
  const healthBadge = data.health ? HEALTH_BADGE[data.health.status] : null;
  const apiStatus = error && !data.health ? "unreachable" : data.health?.status ?? null;
  const apiLabel = apiStatus === "healthy" ? "API healthy"
    : apiStatus === "idle" ? "No recent events"
    : apiStatus === "client_errors" ? "Elevated client errors"
    : apiStatus === "unreachable" ? "API unreachable"
    : null;
  const apiDetail = apiStatus === "unreachable" ? error : data.health?.status_reason ?? "";
  const maxErrorCount = Math.max(1, ...data.errors.map((g) => g.count));
  const totalErrorGroups = data.errors.reduce((sum, g) => sum + g.count, 0);

  const fleetGroups: Array<[string, Array<[string, string]>]> = [
    [
      "Features and settings",
      [
        ["Auto-record on", fmtPct(avg.auto_record_enabled)],
        ["FFmpeg detected", fmtPct(avg.ffmpeg_available)],
        ["Rate-limit saver", fmtPct(avg.rate_saver_enabled)],
        ["Update checks on", fmtPct(avg.update_check_enabled)],
        ["Tikrec enabled", fmtPct(avg.use_tikrec_enabled)],
        ["Poll interval (avg)", avg.poll_interval_sec != null ? `${Math.round(avg.poll_interval_sec)}s` : "—"],
      ],
    ],
    [
      "Accounts and storage",
      [
        ["Accounts tracked (avg)", avg.accounts_tracked != null ? fmtInt(avg.accounts_tracked) : "—"],
        ["Live now (avg)", avg.accounts_live_now != null ? fmtInt(avg.accounts_live_now) : "—"],
        ["Cookie profiles (avg)", avg.cookie_profile_count != null ? fmtInt(avg.cookie_profile_count) : "—"],
        ["With cookie profile", fmtPct(avg.cookie_profiles_present_pct)],
        ["Recordings on disk (avg)", avg.recordings_local_count != null ? fmtInt(avg.recordings_local_count) : "—"],
        ["Library size (avg)", avg.recordings_local_size_mb != null ? fmtSize(avg.recordings_local_size_mb) : "—"],
        ["Disk free (avg)", avg.output_free_gb != null ? `${fmtInt(avg.output_free_gb)} GB` : "—"],
        ["Recorded all-time (avg)", avg.local_total_recording_seconds != null ? fmtHours(avg.local_total_recording_seconds) : "—"],
        ["Sessions all-time (avg)", avg.local_total_sessions != null ? fmtInt(avg.local_total_sessions) : "—"],
        ["Checks this session (avg)", avg.checks_full_total != null ? fmtInt(avg.checks_full_total) : "—"],
        ["Rate-limit hits (avg)", avg.rate_limit_hits_total != null ? fmtInt(avg.rate_limit_hits_total) : "—"],
        ["CDN failover (7d)", fmtPct(ins?.recordings.failover_pct)],
      ],
    ],
    [
      "Hardware and latency",
      [
        ["RAM total (avg)", avg.ram_total_gb != null ? fmtGb(avg.ram_total_gb) : "—"],
        ["CPU cores (avg)", avg.cpu_logical_cores != null ? avg.cpu_logical_cores.toFixed(1) : "—"],
        ["GPUs per install (avg)", avg.gpu_count != null ? avg.gpu_count.toFixed(1) : "—"],
        ["GPU VRAM (avg)", avg.gpu_vram_mb != null ? `${fmtInt(avg.gpu_vram_mb)} MB` : "—"],
        ["Request p95 (avg)", avg.p95_latency_ms != null ? `${fmtInt(avg.p95_latency_ms)} ms` : "—"],
        ["Heartbeats", "every 5 min"],
      ],
    ],
  ];

  const visibleErrors = showAllErrors ? data.errors : data.errors.slice(0, 6);
  const visibleVersions = showAllVersions ? data.versions : data.versions.slice(0, 6);
  const visibleCreators = showAllCreators ? (ins?.top_creators ?? []).slice(0, 30) : (ins?.top_creators ?? []).slice(0, 8);
  const distRows = ins?.distributions[distKey] ?? [];
  const filteredInstalls = query.trim()
    ? data.installations.filter((inst) =>
        [inst.install_short, inst.install_id, inst.app_version ?? "", inst.os ?? "", inst.ip_country ?? "", countryName(inst.ip_country)]
          .join(" ")
          .toLowerCase()
          .includes(query.trim().toLowerCase()),
      )
    : data.installations;

  return (
    <div className="min-h-screen">
      <header className="sticky top-0 z-20 border-b border-line bg-canvas/90 backdrop-blur">
        <div className="mx-auto flex h-14 max-w-[1440px] items-center gap-3 px-5 sm:px-8">
          <BrandMark />
          <div className="flex items-baseline gap-2.5">
            <span className="text-[13px] font-semibold tracking-[-0.01em]">Live Recorder Studio</span>
            <span className="hidden text-xs text-ink-muted sm:inline">Telemetry</span>
          </div>
          <nav className="ml-5 hidden items-center gap-5 md:flex" aria-label="Sections">
            {[
              ["Overview", "overview"],
              ["Activity", "activity"],
              ["Fleet", "fleet"],
              ["Live activity", "live-activity"],
              ["Installations", "installations"],
            ].map(([label, anchor]) => (
              <a key={anchor} href={`#${anchor}`} className="text-xs text-ink-muted transition-colors hover:text-ink">
                {label}
              </a>
            ))}
          </nav>
          <div className="ml-auto flex items-center gap-2">
            {apiLabel && (
              <span
                className={`hidden items-center gap-1.5 text-xs sm:flex ${
                  apiStatus === "healthy" ? "text-emerald-300"
                    : apiStatus === "idle" ? "text-ink-muted" : "text-amber-300"
                }`}
                title={apiDetail}
              >
                <span className={`h-1.5 w-1.5 rounded-full ${
                  apiStatus === "healthy" ? "bg-emerald-400"
                    : apiStatus === "idle" ? "bg-zinc-500" : "bg-amber-400"
                }`} />
                {apiLabel}
              </span>
            )}
            <span className="hidden text-xs text-ink-muted lg:inline">
              {updatedAt ? `Updated ${fmtRelative(updatedAt)}` : ""}
            </span>
            <button onClick={() => void load()} disabled={loading} className="btn btn-sm">
              {loading ? "Refreshing" : "Refresh"}
            </button>
            <button onClick={() => void logout()} className="btn btn-sm">
              Sign out
            </button>
          </div>
        </div>
      </header>

      <main className="mx-auto max-w-[1440px] space-y-8 px-5 py-6 sm:px-8 sm:py-8">
        {error && (
          <div role="alert" className="flex items-start justify-between gap-4 rounded-lg border border-rose-500/25 bg-rose-500/10 px-4 py-3 text-xs text-rose-300">
            <span>{error}</span>
            <button type="button" onClick={() => setError("")} className="shrink-0 text-rose-300/70 hover:text-rose-200" aria-label="Dismiss error">
              Dismiss
            </button>
          </div>
        )}
        {notice && (
          <div role="status" className="flex items-start justify-between gap-4 rounded-lg border border-accent/25 bg-accent/10 px-4 py-3 text-xs text-accent">
            <span>{notice}</span>
            <button type="button" onClick={() => setNotice("")} className="shrink-0 text-accent/70 hover:text-accent" aria-label="Dismiss notice">
              Dismiss
            </button>
          </div>
        )}

        {loading && updatedAt === null ? (
          <LoadingDashboard />
        ) : (
          <>
            <Section id="overview" title="Overview" subtitle="Last 24 hours across opted-in installs">
              <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
                <KpiCard
                  label="Active installations"
                  value={o ? fmtInt(o.installs.active_24h) : "—"}
                  sub={o ? `${fmtInt(o.installs.active_1h)} in the last hour · ${fmtInt(o.installs.active_7d)} in 7d` : undefined}
                />
                <KpiCard
                  label="Recordings completed"
                  value={o ? fmtInt(o.recordings_24h.completed) : "—"}
                  sub={o ? `${fmtInt(o.recordings_24h.started)} started · ${fmtPct(o.recordings_24h.success_rate, 0)} success` : undefined}
                />
                <KpiCard
                  label="Errors"
                  value={o ? fmtInt(o.errors_24h) : "—"}
                  sub={o ? `${fmtPct(o.error_rate_24h)} of events` : undefined}
                  alert={Boolean(o?.errors_24h)}
                />
                <KpiCard
                  label="Total installations"
                  value={o ? fmtInt(o.installs.total) : "—"}
                  sub={o ? `${fmtInt(o.installs.active_30d)} active in 30d · ${fmtInt(data.versionsTotal)} reporting a version` : undefined}
                />
              </div>
              <div className="panel grid grid-cols-2 divide-y divide-line-soft sm:grid-cols-4 sm:divide-x sm:divide-y-0">
                <MiniStat label="Heartbeats 24h" value={o ? fmtInt(o.heartbeats_24h) : "—"} />
                <MiniStat
                  label="Sessions 24h"
                  value={o ? fmtInt(o.sessions_24h) : "—"}
                  sub={o?.avg_session_seconds_7d ? `avg ${fmtDuration(o.avg_session_seconds_7d)} (7d)` : undefined}
                />
                <MiniStat label="Events 24h" value={o ? fmtInt(o.events_24h) : "—"} />
                <MiniStat
                  label="Recorded time 7d"
                  value={o ? fmtHours(o.recordings_7d.seconds) : "—"}
                  sub={o ? `${fmtInt(o.recordings_7d.completed)} completed` : undefined}
                />
              </div>
            </Section>

            <Section
              id="activity"
              title="Activity and reliability"
              subtitle="Events, recording outcomes and error groups"
              actions={
                <div className="flex items-center gap-2">
                  <span className="eyebrow">Range</span>
                  <div className="seg" role="group" aria-label="Time range">
                    {(["24h", "7d", "30d"] as RangeName[]).map((r) => (
                      <button
                        key={r}
                        type="button"
                        onClick={() => setRange(r)}
                        aria-pressed={range === r}
                        className={`seg-btn ${range === r ? "seg-btn-active" : ""}`}
                      >
                        {r}
                      </button>
                    ))}
                  </div>
                </div>
              }
            >
              <div className="grid gap-4 lg:grid-cols-3">
                <Panel
                  title="Activity"
                  subtitle={`Event volume over ${range} · hover a bar for details`}
                  className="lg:col-span-2"
                >
                  {data.series.length ? (
                    <ActivityChart series={data.series} bucketSeconds={data.bucketSeconds} />
                  ) : (
                    <EmptyState title="No telemetry yet" hint="Opted-in installs will appear here after their next heartbeat." />
                  )}
                </Panel>

                <Panel title="Version adoption" subtitle={`${fmtInt(data.versionsTotal)} installs reporting`}>
                  {visibleVersions.length ? (
                    <>
                      <ul className="space-y-4">
                        {visibleVersions.map((v) => (
                          <li key={v.app_version}>
                            <div className="mb-1.5 flex items-baseline justify-between gap-3 text-xs">
                              <span className="mono text-ink">v{v.app_version}</span>
                              <span className="text-ink-muted">
                                {fmtInt(v.installs)} · {fmtPct(v.share, 0)}
                              </span>
                            </div>
                            <ShareBar share={v.share} />
                            <div className="mt-1 text-[11px] text-ink-muted">
                              last seen {v.last_seen_at ? fmtRelative(v.last_seen_at) : "never"}
                            </div>
                          </li>
                        ))}
                      </ul>
                      {data.versions.length > 6 && (
                        <button
                          type="button"
                          onClick={() => setShowAllVersions(!showAllVersions)}
                          className="btn btn-sm mt-4 w-full"
                        >
                          {showAllVersions ? "Show fewer versions" : `Show all ${data.versions.length} versions`}
                        </button>
                      )}
                    </>
                  ) : (
                    <EmptyState title="No versions reporting yet" />
                  )}
                </Panel>
              </div>

              <div className="grid gap-4 lg:grid-cols-3">
                <Panel title="Recording" subtitle={`Outcomes over ${range}`}>
                  {rec ? (
                    <>
                      <div className="grid grid-cols-2 gap-x-6 gap-y-5">
                        <Metric label="Completed" value={fmtInt(rec.completed)} />
                        <Metric label="Success rate" value={fmtPct(rec.success_rate, 0)} />
                        <Metric label="Failed" value={fmtInt(rec.failed)} alert={Boolean(rec.failed)} />
                        <Metric label="Recorded time" value={fmtHours(rec.seconds)} />
                      </div>
                      <dl className="mt-5 border-t border-line-soft pt-1 text-xs">
                        <div className="kv-row"><dt className="text-ink-muted">Started</dt><dd className="num text-ink-soft">{fmtInt(rec.started)}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Average length</dt><dd className="num text-ink-soft">{fmtDuration(rec.avg_seconds)}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Data recorded</dt><dd className="num text-ink-soft">{fmtSize(rec.total_mb)}</dd></div>
                      </dl>
                    </>
                  ) : (
                    <EmptyState title="No recording data in this range" />
                  )}
                </Panel>

                <Panel title="Errors" subtitle={`${range} · ${fmtInt(totalErrorGroups)} grouped occurrences`}>
                  {visibleErrors.length ? (
                    <>
                      <ul className="space-y-3.5">
                        {visibleErrors.map((g) => {
                          const kind = g.error_kind.replace(/_/g, " ");
                          const detail = detailLabel(g.error_detail);
                          const title = `${kind}${detail && detail !== kind ? ` · ${detail}` : ""} · ${g.error_stage}`;
                          return (
                            <li key={`${g.error_kind}-${g.error_detail ?? ""}-${g.error_stage}`} title={title}>
                              <div className="flex items-baseline justify-between gap-3 text-xs">
                                <span className="min-w-0 truncate text-ink-soft">
                                  <span className="text-rose-300">{kind}</span>
                                  {detail && detail !== kind && <span className="mono ml-1 text-ink-soft">{detail}</span>}
                                  <span className="ml-1.5 text-ink-muted">{g.error_stage}</span>
                                </span>
                                <span className="shrink-0 num text-ink">{fmtInt(g.count)}</span>
                              </div>
                              <div className="mt-1.5 h-1 w-full overflow-hidden rounded-full bg-line-soft">
                                <div className="h-full rounded-full bg-rose-400/70" style={{ width: `${(g.count / maxErrorCount) * 100}%` }} />
                              </div>
                              <div className="mt-1 text-[11px] text-ink-muted">
                                last {g.last_seen_at ? fmtRelative(g.last_seen_at) : "never"}
                              </div>
                            </li>
                          );
                        })}
                      </ul>
                      {data.errors.length > 6 && (
                        <button
                          type="button"
                          onClick={() => setShowAllErrors(!showAllErrors)}
                          className="btn btn-sm mt-5 w-full"
                        >
                          {showAllErrors ? "Show fewer groups" : `Show all ${data.errors.length} groups`}
                        </button>
                      )}
                    </>
                  ) : (
                    <EmptyState title="No errors reported in this range" />
                  )}
                </Panel>

                <Panel
                  title="API health"
                  subtitle="Ingestion in the last hour"
                  actions={healthBadge && <span className={`badge ${healthBadge.cls}`}>{healthBadge.label}</span>}
                >
                  {data.health ? (
                    <>
                      <p className="mb-3 text-xs text-ink-soft">{data.health.status_reason}</p>
                      <dl className="text-xs">
                        <div className="kv-row"><dt className="text-ink-muted">Events ingested</dt><dd className="num text-ink">{fmtInt(data.health.events_last_hour)}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Client error rate</dt><dd className={`num ${data.health.errors_last_hour ? "text-rose-300" : "text-emerald-300"}`}>{fmtPct(data.health.error_rate_last_hour, 1)}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Active installs (1h)</dt><dd className="num text-ink">{fmtInt(data.health.installs_active_1h)}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Stored events</dt><dd className="num text-ink">{fmtInt(data.health.events_total)}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Newest event</dt><dd className="text-ink-soft">{data.health.newest_event_at ? `${fmtRelative(data.health.newest_event_at)} · ${fmtDateTime(data.health.newest_event_at)}` : "—"}</dd></div>
                        <div className="kv-row"><dt className="text-ink-muted">Oldest retained</dt><dd className="text-ink-soft">{fmtDateTime(data.health.oldest_event_at)}</dd></div>
                      </dl>
                      <div className="mt-5 border-t border-line-soft pt-4">
                        <div className="mb-2.5 flex items-baseline justify-between gap-3">
                          <span className="eyebrow">Maintenance</span>
                          <span className="text-xs text-ink-muted">
                            <span className="num text-ink-soft">{fmtInt(data.health.duplicate_installs)}</span> duplicate installs
                          </span>
                        </div>
                        <button
                          type="button"
                          onClick={() => void cleanDuplicates()}
                          disabled={cleaning || loading}
                          className="btn w-full"
                        >
                          {cleaning ? "Cleaning duplicates" : "Clean duplicates now"}
                        </button>
                      </div>
                    </>
                  ) : (
                    <EmptyState title="Health data unavailable" />
                  )}
                </Panel>
              </div>
            </Section>

            <Section
              id="fleet"
              title="Fleet"
              subtitle={
                ins
                  ? `${fmtInt(ins.fleet.with_snapshot)} of ${fmtInt(ins.fleet.total)} installs reporting a snapshot (${fmtPct(ins.fleet.coverage, 0)} coverage)${ins.fleet.latest_snapshot_at ? ` · newest ${fmtRelative(ins.fleet.latest_snapshot_at)}` : ""}`
                  : "Latest heartbeat per install"
              }
            >
              {ins ? (
                <>
                  <Panel
                    title="Fleet averages"
                    subtitle="From the latest heartbeat per install"
                    actions={
                      <button type="button" onClick={() => setShowFleetMetrics(!showFleetMetrics)} className="btn btn-sm">
                        {showFleetMetrics ? "Hide details" : "Show all metrics"}
                      </button>
                    }
                  >
                    {showFleetMetrics ? (
                      <div className="grid gap-x-8 gap-y-6 lg:grid-cols-3">
                        {fleetGroups.map(([title, rows]) => (
                          <div key={title}>
                            <h4 className="eyebrow mb-2">{title}</h4>
                            <dl>
                              {rows.map(([label, value]) => (
                                <div key={label} className="kv-row">
                                  <dt className="text-xs text-ink-muted">{label}</dt>
                                  <dd className="num text-xs text-ink">{value}</dd>
                                </div>
                              ))}
                            </dl>
                          </div>
                        ))}
                      </div>
                    ) : (
                      <div className="grid grid-cols-2 divide-y divide-line-soft sm:grid-cols-4 sm:divide-x sm:divide-y-0">
                        <MiniStat label="Auto-record on" value={fmtPct(avg.auto_record_enabled)} />
                        <MiniStat label="FFmpeg detected" value={fmtPct(avg.ffmpeg_available)} />
                        <MiniStat
                          label="Accounts tracked (avg)"
                          value={avg.accounts_tracked != null ? fmtInt(avg.accounts_tracked) : "—"}
                        />
                        <MiniStat
                          label="Request p95 (avg)"
                          value={avg.p95_latency_ms != null ? `${fmtInt(avg.p95_latency_ms)} ms` : "—"}
                        />
                      </div>
                    )}
                  </Panel>

                  <Panel
                    title="Where installs are"
                    subtitle="Active installs by country (last 30 days) · hover or focus a blob for details"
                  >
                    <WorldInstallMap
                      countries={ins.geography.countries}
                      unknownInstalls={ins.geography.unknown_installs}
                    />
                  </Panel>

                  <div className="grid gap-4 lg:grid-cols-3">
                    <Panel title="Configuration" subtitle="Share of installs reporting each setting" className="lg:col-span-2">
                      <div className="seg mb-5 flex flex-wrap gap-0.5" role="group" aria-label="Configuration category">
                        {DISTRIBUTIONS.map(([key, label]) => (
                          <button
                            key={key}
                            type="button"
                            onClick={() => setDistKey(key)}
                            aria-pressed={distKey === key}
                            className={`seg-btn ${distKey === key ? "seg-btn-active" : ""}`}
                          >
                            {label}
                          </button>
                        ))}
                      </div>
                      <DistributionPanel rows={distRows} />
                    </Panel>

                    <Panel title="Most tracked creators" subtitle="By number of installs tracking">
                      {visibleCreators.length ? (
                        <>
                          <ul className="divide-y divide-line-soft">
                            {visibleCreators.map((c) => (
                              <li key={c.username} className="flex items-baseline justify-between gap-3 py-2 text-xs">
                                <span className="mono truncate text-ink" title={`@${c.username}`}>@{c.username}</span>
                                <span className="shrink-0 text-ink-muted">
                                  {fmtInt(c.installs_tracking)} tracking · {fmtInt(c.recordings_completed)} recorded
                                </span>
                              </li>
                            ))}
                          </ul>
                          {(ins.top_creators?.length ?? 0) > 8 && (
                            <button
                              type="button"
                              onClick={() => setShowAllCreators(!showAllCreators)}
                              className="btn btn-sm mt-4 w-full"
                            >
                              {showAllCreators ? "Show fewer" : `Show all ${ins.top_creators.length}`}
                            </button>
                          )}
                        </>
                      ) : (
                        <EmptyState title="No tracked creators yet" />
                      )}
                    </Panel>
                  </div>
                </>
              ) : (
                <Panel>
                  <EmptyState title="Waiting for snapshots" hint="Snapshots arrive with the 5-minute heartbeat." />
                </Panel>
              )}
            </Section>

            <Section id="live-activity" title="Live activity" subtitle="Recent events and messages from installs">
              <div className="grid gap-4 lg:grid-cols-2">
                <Panel title="Recent activity" subtitle={`Latest ${FEED_LIMIT} events`}>
                  {data.feed.length ? (
                    <ul className="scroll-area max-h-[420px] divide-y divide-line-soft">
                      {data.feed.map((item) => (
                        <li key={item.id} className="flex items-start gap-3 py-2.5">
                          <span className={`mt-1.5 h-1.5 w-1.5 shrink-0 rounded-full ${FEED_META[item.event_type]?.dot ?? "bg-zinc-500"}`} />
                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-baseline gap-x-2 text-xs text-ink">
                              <span>{feedLabel(item)}</span>
                              {item.occurrences > 1 && (
                                <span className="badge badge-neutral num">×{item.occurrences}</span>
                              )}
                            </div>
                            <div className="mono mt-0.5 truncate text-[11px] text-ink-muted">
                              {item.install_short} · v{item.app_version ?? "?"} · {item.os ?? "?"}
                            </div>
                          </div>
                          <span className="shrink-0 text-[11px] whitespace-nowrap text-ink-muted" title={fmtDateTime(item.occurred_at)}>
                            {fmtRelative(item.occurred_at)}
                          </span>
                        </li>
                      ))}
                    </ul>
                  ) : (
                    <EmptyState title="No activity yet" hint="Events from opted-in installs will appear here." />
                  )}
                </Panel>

                <Panel
                  id="feedback"
                  title="User feedback"
                  subtitle="Recent messages submitted from the app"
                  actions={
                    <button
                      type="button"
                      onClick={() => void refreshFeedback()}
                      disabled={refreshingFeedback}
                      className="btn btn-sm"
                    >
                      {refreshingFeedback ? "Refreshing" : "Refresh"}
                    </button>
                  }
                >
                  {feedbackError ? (
                    <div role="alert" className="flex items-start justify-between gap-3 rounded-lg border border-rose-500/25 bg-rose-500/10 px-3.5 py-3 text-xs text-rose-300">
                      <span>Could not load feedback: {feedbackError}</span>
                      <button type="button" onClick={() => void refreshFeedback()} className="shrink-0 underline underline-offset-2">
                        Retry
                      </button>
                    </div>
                  ) : data.feedback.length ? (
                    <ul className="scroll-area max-h-[420px] divide-y divide-line-soft">
                      {data.feedback.map((item) => {
                        const cat = FEEDBACK_CATEGORY[item.category] ?? FEEDBACK_CATEGORY.other;
                        const open = replyingTo === item.id;
                        return (
                          <li key={item.id} className="py-3">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex items-center gap-1.5">
                                <span className={`badge ${cat.cls}`}>{cat.label}</span>
                                {item.reply_count > 0 && (
                                  <span
                                    className="badge badge-good num"
                                    title={item.last_reply_at ? `Last reply ${fmtDateTime(item.last_reply_at)}` : undefined}
                                  >
                                    Replied · {item.reply_count}
                                  </span>
                                )}
                              </div>
                              <span className="text-[11px] whitespace-nowrap text-ink-muted" title={fmtDateTime(item.created_at)}>
                                {fmtRelative(item.created_at)}
                              </span>
                            </div>
                            <p className="mt-2 text-xs leading-relaxed whitespace-pre-wrap break-words text-ink">{item.message}</p>
                            <div className="mt-1.5 flex items-center justify-between gap-3">
                              <div className="mono min-w-0 truncate text-[11px] text-ink-muted">
                                {item.install_short} · v{item.app_version ?? "?"} · {item.os ?? "?"}
                                {item.reply_count > 0 && item.last_reply_at && (
                                  <span className="ml-1.5">· last reply {fmtRelative(item.last_reply_at)}</span>
                                )}
                              </div>
                              <button
                                type="button"
                                onClick={() => openReply(item.id)}
                                aria-expanded={open}
                                className="btn btn-sm shrink-0"
                              >
                                Reply
                              </button>
                            </div>
                            {open && (
                              <form
                                onSubmit={(e) => {
                                  e.preventDefault();
                                  void sendReply(item.id);
                                }}
                                className="mt-3 rounded-lg border border-line bg-canvas/70 p-3"
                              >
                                <label htmlFor={`reply-${item.id}`} className="sr-only">
                                  Reply to feedback from {item.install_short}
                                </label>
                                <textarea
                                  id={`reply-${item.id}`}
                                  value={replyDraft}
                                  onChange={(e) => {
                                    setReplyDraft(e.target.value);
                                    if (replyError) setReplyError("");
                                  }}
                                  onKeyDown={(e) => {
                                    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
                                      e.preventDefault();
                                      void sendReply(item.id);
                                    }
                                  }}
                                  maxLength={1000}
                                  rows={3}
                                  autoFocus
                                  disabled={replySending}
                                  placeholder="Write a reply..."
                                  className="w-full resize-y rounded-md border border-line bg-surface px-3 py-2 text-xs leading-relaxed text-ink placeholder:text-ink-muted focus:border-accent/60 focus:outline-none disabled:opacity-60"
                                />
                                <div className="mt-2 flex flex-wrap items-center justify-between gap-2">
                                  <span className="text-[11px] num text-ink-muted">{replyDraft.length} / 1000</span>
                                  <div className="flex items-center gap-2">
                                    <button type="button" onClick={closeReply} disabled={replySending} className="btn btn-sm">
                                      Cancel
                                    </button>
                                    <button
                                      type="submit"
                                      disabled={replySending || !replyDraft.trim()}
                                      className="btn btn-primary btn-sm"
                                    >
                                      {replySending ? "Sending" : "Send reply"}
                                    </button>
                                  </div>
                                </div>
                                {replyError && (
                                  <p role="alert" className="mt-2 text-[11px] text-rose-300">{replyError}</p>
                                )}
                              </form>
                            )}
                            {replySentFor === item.id && (
                              <p role="status" className="mt-2 text-[11px] text-emerald-300">
                                Reply sent. They'll see it in the app.
                              </p>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                  ) : (
                    <EmptyState title="No feedback yet" hint="Messages submitted from the app will show up here." />
                  )}
                </Panel>
              </div>
            </Section>

            <Section id="installations" title="Installations" subtitle="Opted-in installs, most recently seen first">
              <Panel
                title="All installations"
                subtitle={query.trim() ? `Filtering the ${data.installations.length} loaded rows` : `${fmtInt(data.installsTotal)} total installations`}
                actions={
                  <input
                    type="search"
                    value={query}
                    onChange={(e) => setQuery(e.target.value)}
                    placeholder="Filter this page"
                    aria-label="Filter installations on this page"
                    className="w-44 rounded-md border border-line bg-canvas px-2.5 py-1.5 text-xs text-ink placeholder:text-ink-muted focus:border-accent/60 focus:outline-none sm:w-56"
                  />
                }
                bodyClassName="p-0"
              >
                {data.installations.length ? (
                  <>
                    <div className="overflow-x-auto">
                      <table className="w-full min-w-[980px] text-left text-xs">
                        <thead>
                          <tr className="table-head">
                            <th className="px-5 py-3 font-medium">Install</th>
                            <th className="px-3 py-3 font-medium">Version</th>
                            <th className="px-3 py-3 font-medium">Platform</th>
                            <th className="px-3 py-3 font-medium">Country</th>
                            <th className="px-3 py-3 font-medium">Hardware</th>
                            <th className="px-3 py-3 font-medium">Last seen</th>
                            <th className="px-3 py-3 text-right font-medium">Events</th>
                            <th className="px-3 py-3 text-right font-medium">Recordings</th>
                            <th className="px-3 py-3 text-right font-medium">Errors</th>
                            <th className="w-10 px-5 py-3"><span className="sr-only">Details</span></th>
                          </tr>
                        </thead>
                        <tbody>
                          {filteredInstalls.map((inst) => {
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
                                <tr className="table-row">
                                  <td className="px-5 py-3 align-top" title={inst.install_id}>
                                    <span className="mono text-ink">{inst.install_short}…</span>
                                    <span className="mt-0.5 block text-[11px] whitespace-nowrap text-ink-muted">
                                      since {fmtRelative(inst.first_seen_at)}
                                    </span>
                                  </td>
                                  <td className="px-3 py-3 align-top mono text-ink-soft">v{inst.app_version ?? "?"}</td>
                                  <td className="px-3 py-3 align-top whitespace-nowrap text-ink-soft">
                                    {inst.os ?? "?"} · {inst.arch ?? "?"}
                                    {snapStr(snap, "os_release") && (
                                      <span className="mt-0.5 block text-[11px] text-ink-muted">
                                        {snapStr(snap, "os_release")}
                                        {snapStr(snap, "os_version") ? ` · ${snapStr(snap, "os_version")}` : ""}
                                      </span>
                                    )}
                                  </td>
                                  <td className="px-3 py-3 align-top whitespace-nowrap">
                                    <CountryLabel code={inst.ip_country} />
                                  </td>
                                  <td className="px-3 py-3 align-top">
                                    {cpu || hardwareLine2 ? (
                                      <>
                                        <span className="block max-w-[230px] truncate text-ink-soft" title={[cpu, logical !== null ? `${fmtInt(logical)} threads` : null].filter(Boolean).join(" · ")}>
                                          {cpu ?? "—"}
                                          {logical !== null && <span className="text-ink-muted"> · {fmtInt(logical)}c</span>}
                                        </span>
                                        {hardwareLine2 && (
                                          <span className="mt-0.5 block max-w-[230px] truncate text-[11px] text-ink-muted" title={hardwareLine2}>
                                            {hardwareLine2}
                                          </span>
                                        )}
                                      </>
                                    ) : (
                                      <span className="text-ink-muted">—</span>
                                    )}
                                  </td>
                                  <td className="px-3 py-3 align-top whitespace-nowrap text-ink-soft" title={fmtDateTime(inst.last_seen_at)}>
                                    {fmtRelative(inst.last_seen_at)}
                                  </td>
                                  <td className="px-3 py-3 text-right align-top num text-ink-soft">{fmtInt(inst.events)}</td>
                                  <td className="px-3 py-3 text-right align-top num">
                                    <span className="text-ink">{fmtInt(inst.recordings_completed)}</span>
                                    <span className="text-ink-muted"> / </span>
                                    <span className={inst.recordings_failed ? "text-rose-300" : "text-ink-muted"}>{fmtInt(inst.recordings_failed)}</span>
                                  </td>
                                  <td className={`px-3 py-3 text-right align-top num ${inst.errors ? "text-rose-300" : "text-ink-muted"}`}>
                                    {fmtInt(inst.errors)}
                                  </td>
                                  <td className="px-5 py-3 text-right align-top">
                                    <button
                                      type="button"
                                      onClick={() => setExpandedInstall(expanded ? null : inst.install_id)}
                                      aria-expanded={expanded}
                                      aria-label={expanded ? "Hide details" : "Show details"}
                                      className="btn btn-sm px-2 py-1"
                                    >
                                      <svg
                                        width="12"
                                        height="12"
                                        viewBox="0 0 12 12"
                                        fill="none"
                                        stroke="currentColor"
                                        strokeWidth="1.5"
                                        className={`transition-transform ${expanded ? "rotate-180" : ""}`}
                                        aria-hidden
                                      >
                                        <path d="M2.5 4.5 6 8l3.5-3.5" />
                                      </svg>
                                    </button>
                                  </td>
                                </tr>
                                {expanded && (
                                  <tr className="border-b border-line-soft bg-canvas/70 last:border-0">
                                    <td colSpan={10} className="p-0">
                                      <InstallationDetail inst={inst} />
                                    </td>
                                  </tr>
                                )}
                              </Fragment>
                            );
                          })}
                          {!filteredInstalls.length && (
                            <tr>
                              <td colSpan={10} className="px-5 py-10 text-center text-xs text-ink-muted">
                                No rows match this filter.
                              </td>
                            </tr>
                          )}
                        </tbody>
                      </table>
                    </div>
                    <div className="flex flex-wrap items-center justify-between gap-3 border-t border-line-soft px-5 py-3 text-xs text-ink-muted">
                      <span>
                        {data.installsTotal
                          ? `Showing ${fmtInt(offset + 1)}–${fmtInt(Math.min(offset + PAGE_SIZE, data.installsTotal))} of ${fmtInt(data.installsTotal)}`
                          : ""}
                      </span>
                      <div className="flex gap-2">
                        <button
                          type="button"
                          onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
                          disabled={offset === 0}
                          className="btn btn-sm"
                        >
                          Previous
                        </button>
                        <button
                          type="button"
                          onClick={() => setOffset(offset + PAGE_SIZE)}
                          disabled={offset + PAGE_SIZE >= data.installsTotal}
                          className="btn btn-sm"
                        >
                          Next
                        </button>
                      </div>
                    </div>
                  </>
                ) : (
                  <div className="p-5">
                    <EmptyState title="No installations reporting yet" />
                  </div>
                )}
              </Panel>
            </Section>

            <footer className="border-t border-line-soft pt-6 pb-4 text-[11px] leading-relaxed text-ink-muted">
              Events are retained for 90 days, then pruned daily. Installation rows, including tracked creator handles
              and a server-derived country code (never an IP address), are kept until opt-out; no stream URLs or
              filenames are stored.
              Desktop clients have telemetry on by default and can turn it off in Settings or with TLR_TELEMETRY=0.
            </footer>
          </>
        )}
      </main>
    </div>
  );
}
