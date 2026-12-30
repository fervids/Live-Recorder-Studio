import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, api } from "./api";
import { fmtInt, fmtRelative } from "./format";
import type { ErrorGroup, FeedbackItem, FeedItem, HealthDiag, Insights, Installation, Overview, RangeName, RecordingStats, SeriesRow, VersionRow } from "./types";
import { Banner, Logo, PageHead, messageOf } from "./ui";
import { AudienceView } from "./views/Audience";
import { FeedbackView } from "./views/Feedback";
import { HEALTH_BADGE, HealthView } from "./views/Health";
import { InstallsView, PAGE_SIZE } from "./views/Installs";
import { LoginScreen } from "./views/Login";
import { OverviewView } from "./views/Overview";

const FEED_LIMIT = 30;
const FEEDBACK_LIMIT = 50;
const AUTO_REFRESH_MS = 5 * 60_000;

const VIEWS = [
  { id: "overview", label: "Overview", icon: "M3 10.5 10 4l7 6.5V17h-5v-4H8v4H3z" },
  { id: "health", label: "Health", icon: "M2 10h4l2-5 4 10 2-5h4" },
  { id: "audience", label: "Audience", icon: "M10 2.5a7.5 7.5 0 1 0 0 15 7.5 7.5 0 0 0 0-15ZM2.5 10h15M10 2.5c-5 5-5 10 0 15 5-5 5-10 0-15Z" },
  { id: "installs", label: "Installs", icon: "M2.5 4h15v9.5h-15zM7 17h6M10 13.5V17" },
  { id: "feedback", label: "Feedback", icon: "M3 4h14v10H9l-4 3v-3H3z" },
] as const;
export type View = (typeof VIEWS)[number]["id"];

function viewFromHash(): View {
  const id = location.hash.slice(1);
  return VIEWS.find((v) => v.id === id)?.id ?? "overview";
}

export interface DashboardData {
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

function LoadingDashboard() {
  return (
    <div aria-busy="true" aria-label="Loading dashboard">
      <div className="skeleton h-10 w-72 max-w-full" />
      <div className="skeleton mt-6 h-36" />
      <div className="mt-10 grid gap-5 xl:grid-cols-3">
        <div className="skeleton h-80 xl:col-span-2" />
        <div className="skeleton h-80" />
      </div>
    </div>
  );
}

export default function App() {
  const [auth, setAuth] = useState<"unknown" | "in" | "out">("unknown");
  const [view, setView] = useState<View>(viewFromHash);
  const [data, setData] = useState<DashboardData>({
    overview: null, versions: [], versionsTotal: 0, series: [], bucketSeconds: 86400,
    recording: null, errors: [], feed: [], feedback: [], installations: [], installsTotal: 0, health: null, insights: null,
  });
  const [range, setRange] = useState<RangeName>("7d");
  const [offset, setOffset] = useState(0);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [feedbackError, setFeedbackError] = useState("");
  const [refreshingFeedback, setRefreshingFeedback] = useState(false);
  const [loading, setLoading] = useState(false);
  const [cleaning, setCleaning] = useState(false);
  const [updatedAt, setUpdatedAt] = useState<number | null>(null);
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

  useEffect(() => {
    const onHash = () => { setView(viewFromHash()); window.scrollTo(0, 0); };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);

  useEffect(() => {
    document.title = `${VIEWS.find((v) => v.id === view)!.label} · Studio admin`;
  }, [view]);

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

  const unreachable = Boolean(error) && !data.health;
  const status = unreachable
    ? { label: "Server unreachable", dot: "bg-mark-bad" }
    : data.health ? HEALTH_BADGE[data.health.status] : null;
  const waiting = data.feedback.filter((f) => f.reply_count === 0).length;

  return (
    <div className="lg:grid lg:min-h-screen lg:grid-cols-[232px_minmax(0,1fr)]">
      <aside className="sticky top-0 z-20 bg-side lg:flex lg:h-screen lg:flex-col lg:p-4">
        <div className="flex items-center justify-between gap-3 px-4 pt-3 lg:px-2 lg:pt-2">
          <span className="flex items-center gap-2.5 font-display text-[17px] font-extrabold tracking-[-0.02em]"><Logo />Studio admin</span>
          <button type="button" onClick={() => void logout()} className="cursor-pointer py-2 text-sm font-semibold text-ink-muted hover:text-ink lg:hidden">Sign out</button>
        </div>
        <nav aria-label="Pages" className="flex justify-between gap-0.5 overflow-x-auto px-2 py-2 sm:justify-start lg:mt-6 lg:flex-col lg:p-0">
          {VIEWS.map((v) => (
            <a key={v.id} href={`#${v.id}`} aria-current={view === v.id ? "page" : undefined} className="nav-link">
              <svg width="20" height="20" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinejoin="round" strokeLinecap="round" className="hidden shrink-0 sm:block" aria-hidden><path d={v.icon} /></svg>
              {v.label}
              {v.id === "feedback" && waiting > 0 && (
                <span className="num ml-auto rounded-md bg-accent px-1.5 text-[13px] font-bold text-accent-ink" aria-label={`${waiting} waiting for a reply`}>{fmtInt(waiting)}</span>
              )}
            </a>
          ))}
        </nav>
        <div className="mt-auto hidden space-y-3 px-3 pb-2 text-sm text-ink-muted lg:block">
          {status && (
            <a href="#health" className="flex items-center gap-2 text-ink-soft hover:text-ink" title={unreachable ? error : data.health?.status_reason}>
              <span className={`size-2 rounded-full ${status.dot}`} />{status.label}
            </a>
          )}
          <button type="button" onClick={() => void logout()} className="cursor-pointer font-semibold hover:text-ink">Sign out</button>
        </div>
      </aside>

      <main className="mx-auto w-full max-w-[1320px] min-w-0 px-4 pt-5 pb-14 sm:px-8 lg:pt-7">
        <div className="mb-5 flex items-center justify-end gap-3 text-sm text-ink-muted">
          {updatedAt !== null && <span>Updated {fmtRelative(updatedAt)}</span>}
          <button type="button" onClick={() => void load()} disabled={loading} className="btn">{loading ? "Refreshing…" : "Refresh"}</button>
        </div>
        {error && updatedAt !== null && <Banner kind="error" action="Try again" onAction={() => void load()}>{error}</Banner>}
        {notice && <Banner kind="notice" action="Dismiss" onAction={() => setNotice("")}>{notice}</Banner>}

        {loading && updatedAt === null ? (
          <LoadingDashboard />
        ) : updatedAt === null && error ? (
          <div role="alert">
            <PageHead title="Can't reach the telemetry server" lead="Nothing has loaded, so there are no numbers to show. Press Refresh to try again." />
          </div>
        ) : view === "health" ? (
          <HealthView data={data} range={range} setRange={setRange} cleaning={cleaning} busy={loading} onClean={() => void cleanDuplicates()} />
        ) : view === "audience" ? (
          <AudienceView data={data} />
        ) : view === "installs" ? (
          <InstallsView data={data} offset={offset} setOffset={setOffset} />
        ) : view === "feedback" ? (
          <FeedbackView
            items={data.feedback}
            error={feedbackError}
            refreshing={refreshingFeedback}
            onRefresh={() => void refreshFeedback()}
            onReplied={(id, at) => setData((prev) => ({
              ...prev,
              feedback: prev.feedback.map((f) => (f.id === id ? { ...f, reply_count: f.reply_count + 1, last_reply_at: at } : f)),
            }))}
            onSignedOut={() => setAuth("out")}
          />
        ) : (
          <OverviewView data={data} range={range} setRange={setRange} go={(v) => { location.hash = v; }} />
        )}

        <footer className="mt-14 max-w-[80ch] text-sm text-ink-muted">
          Events are deleted after 90 days. Install details, including tracked creators and country, are kept until that person turns telemetry off. IP addresses, stream links and file names are never stored. Telemetry is on by default in the app.
        </footer>
      </main>
    </div>
  );
}
