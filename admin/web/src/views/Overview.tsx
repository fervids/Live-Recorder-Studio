import type { DashboardData, View } from "../App";
import { ActivityChart } from "../components/charts";
import { fmtDateTime, fmtDuration, fmtHours, fmtInt, fmtPct, fmtRelative, fmtSize } from "../format";
import type { FeedItem, RangeName } from "../types";
import { BarRow, EmptyState, Figure, KeyValues, PageHead, Panel, RangePicker, ShowAll, detailLabel } from "../ui";
import { useState } from "react";

const FEED_META: Record<string, { label: string; dot: string }> = {
  app_started: { label: "App started", dot: "bg-ink-muted" },
  app_shutdown: { label: "App closed", dot: "bg-line" },
  heartbeat: { label: "Checked in", dot: "bg-line" },
  recording_started: { label: "Recording started", dot: "bg-accent" },
  recording_completed: { label: "Recording finished", dot: "bg-good" },
  recording_failed: { label: "Recording failed", dot: "bg-mark-bad" },
  app_error: { label: "App error", dot: "bg-mark-bad" },
};

function feedLabel(item: FeedItem): string {
  const base = FEED_META[item.event_type]?.label ?? item.event_type;
  if (item.event_type === "recording_completed" && item.recording_seconds) return `${base}, ${fmtDuration(item.recording_seconds)}`;
  if (item.error_kind) {
    const kind = item.error_kind.replace(/_/g, " ");
    const detail = detailLabel(item.error_detail);
    return `${base}: ${kind}${detail && detail !== kind ? ` (${detail})` : ""}`;
  }
  return base;
}

function headline(data: DashboardData): string {
  switch (data.health?.status) {
    case "healthy": return "Everything looks fine";
    case "idle": return "Quiet for the last hour";
    case "client_errors": return "More errors than usual";
    default: return "Overview";
  }
}

function BandFigure({ value, label, sub }: { value: string; label: string; sub: string }) {
  return (
    <div>
      <div className="num font-display text-[clamp(2.1rem,4vw,3.2rem)] leading-none font-extrabold tracking-[-0.035em]">{value}</div>
      <div className="mt-2 font-bold">{label}</div>
      <div>{sub}</div>
    </div>
  );
}

export function OverviewView({ data, range, setRange, go }: {
  data: DashboardData;
  range: RangeName;
  setRange: (r: RangeName) => void;
  go: (v: View) => void;
}) {
  const [allVersions, setAllVersions] = useState(false);
  const { overview: o, recording: rec } = data;
  const waiting = data.feedback.filter((f) => f.reply_count === 0).length;
  const unfinished = rec ? rec.started - rec.completed - rec.failed : 0;

  return (
    <>
      <PageHead
        title={headline(data)}
        lead={waiting ? (
          <button type="button" onClick={() => go("feedback")} className="cursor-pointer text-accent underline underline-offset-4">
            {waiting === 1 ? "1 message is waiting for a reply" : `${fmtInt(waiting)} messages are waiting for a reply`}
          </button>
        ) : undefined}
      />

      <div className="grid grid-cols-2 gap-x-8 gap-y-7 rounded-2xl bg-accent px-6 py-7 text-accent-ink sm:px-8 xl:grid-cols-4">
        <BandFigure value={o ? fmtInt(o.installs.active_24h) : "—"} label="active in 24 hours" sub={o ? `${fmtInt(o.installs.active_7d)} in the last 7 days` : ""} />
        <BandFigure value={o ? fmtInt(o.recordings_24h.completed) : "—"} label="recordings in 24 hours" sub={o ? `${fmtInt(o.recordings_24h.started)} started` : ""} />
        <BandFigure value={o ? fmtInt(o.errors_24h) : "—"} label={o?.errors_24h === 1 ? "error in 24 hours" : "errors in 24 hours"} sub={o?.error_rate_24h != null ? `${fmtPct(o.error_rate_24h)} of all events` : ""} />
        <BandFigure value={o ? fmtInt(o.installs.total) : "—"} label="installs in total" sub={o ? `${fmtInt(o.installs.active_30d)} active in 30 days` : ""} />
      </div>

      <div className="mt-10 mb-4 flex flex-wrap items-center justify-between gap-3">
        <h2 className="font-display text-xl font-bold tracking-[-0.02em]">Over time</h2>
        <RangePicker range={range} onChange={setRange} />
      </div>
      <div className="grid gap-5 xl:grid-cols-3">
        <section className="panel p-6 xl:col-span-2" aria-label="Activity chart">
          {data.series.length ? (
            <ActivityChart series={data.series} bucketSeconds={data.bucketSeconds} />
          ) : (
            <EmptyState title="Nothing to chart yet" hint="Installs show up here after they first check in." />
          )}
        </section>
        <Panel title="Recordings">
          {rec ? (
            <>
              <div className="grid grid-cols-2 gap-5">
                <Figure value={fmtInt(rec.completed)} label="finished" />
                <Figure value={fmtInt(rec.failed)} label="failed" bad={rec.failed > 0} />
              </div>
              <div className="mt-4">
                <KeyValues rows={[
                  ["Success rate", fmtPct(rec.success_rate, 0)],
                  ["Started", fmtInt(rec.started)],
                  ...(unfinished > 0 ? [["Started, no result reported", fmtInt(unfinished)] as [string, string]] : []),
                  ["Recorded time", fmtHours(rec.seconds)],
                  ["Average length", fmtDuration(rec.avg_seconds)],
                  ["Saved to disk", fmtSize(rec.total_mb)],
                ]} />
              </div>
            </>
          ) : <EmptyState title="No recordings in this period" />}
        </Panel>
      </div>

      <h2 className="mt-10 mb-4 font-display text-xl font-bold tracking-[-0.02em]">Right now</h2>
      <div className="grid gap-5 xl:grid-cols-3">
        <Panel title="Latest activity" className="xl:col-span-2" flush>
          {data.feed.length ? (
            <ul className="max-h-[460px] overflow-y-auto px-6 pb-4" tabIndex={0} aria-label="Latest activity">
              {data.feed.map((item) => (
                <li key={item.id} className="flex items-baseline gap-3 border-t border-line-soft py-2.5 first:border-0">
                  <span className={`size-2 shrink-0 -translate-y-px rounded-full ${FEED_META[item.event_type]?.dot ?? "bg-line"}`} />
                  <span className="min-w-0 flex-1">
                    {feedLabel(item)}
                    {item.occurrences > 1 && <span className="num text-ink-muted"> ×{item.occurrences}</span>}
                    <span className="block text-sm text-ink-muted sm:ml-2 sm:inline">{item.install_short} · v{item.app_version ?? "?"}</span>
                  </span>
                  <time className="shrink-0 text-sm text-ink-muted" title={fmtDateTime(item.occurred_at)}>{fmtRelative(item.occurred_at)}</time>
                </li>
              ))}
            </ul>
          ) : <EmptyState title="No activity yet" hint="Events from installs appear here as they arrive." />}
        </Panel>
        <Panel title="Versions in use" subtitle={`${fmtInt(data.versionsTotal)} installs reporting`}>
          {data.versions.length ? (
            <>
              <ul className="space-y-4">
                {(allVersions ? data.versions : data.versions.slice(0, 6)).map((v) => (
                  <BarRow key={v.app_version} label={`v${v.app_version}`} share={v.share} value={`${fmtInt(v.installs)} · ${fmtPct(v.share, 0)}`}
                    sub={v.last_seen_at ? `Last seen ${fmtRelative(v.last_seen_at)}` : "Never seen"} />
                ))}
              </ul>
              {data.versions.length > 6 && <ShowAll open={allVersions} count={data.versions.length} noun="versions" onToggle={() => setAllVersions(!allVersions)} />}
            </>
          ) : <EmptyState title="No versions reported yet" />}
        </Panel>
      </div>
    </>
  );
}
