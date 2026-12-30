import { useState } from "react";
import type { DashboardData } from "../App";
import { fmtDateTime, fmtDuration, fmtInt, fmtPct, fmtRelative } from "../format";
import type { HealthDiag, RangeName } from "../types";
import { BarRow, EmptyState, Figure, KeyValues, PageHead, Panel, RangePicker, ShowAll, detailLabel } from "../ui";

export const HEALTH_BADGE: Record<HealthDiag["status"], { label: string; cls: string; dot: string }> = {
  healthy: { label: "Healthy", cls: "badge-good", dot: "bg-good" },
  idle: { label: "No recent events", cls: "badge-neutral", dot: "bg-ink-muted" },
  client_errors: { label: "Many client errors", cls: "badge-warn", dot: "bg-warn" },
};

export function HealthView({ data, range, setRange, cleaning, busy, onClean }: {
  data: DashboardData;
  range: RangeName;
  setRange: (r: RangeName) => void;
  cleaning: boolean;
  busy: boolean;
  onClean: () => void;
}) {
  const [showAll, setShowAll] = useState(false);
  const { errors, health, overview: o } = data;
  const max = Math.max(1, ...errors.map((g) => g.count));
  const total = errors.reduce((sum, g) => sum + g.count, 0);
  const badge = health ? HEALTH_BADGE[health.status] : null;

  return (
    <>
      <PageHead title="Health" lead="What is going wrong in the app, and whether the server is receiving events." actions={<RangePicker range={range} onChange={setRange} />} />
      <div className="grid items-start gap-5 xl:grid-cols-3">
        <Panel title="Errors by cause" subtitle={errors.length ? `${fmtInt(total)} in this period` : undefined} className="xl:col-span-2">
          {errors.length ? (
            <>
              <ul className="space-y-5">
                {(showAll ? errors : errors.slice(0, 8)).map((g) => {
                  const kind = g.error_kind.replace(/_/g, " ");
                  const detail = detailLabel(g.error_detail);
                  return (
                    <BarRow
                      key={`${g.error_kind}-${g.error_detail ?? ""}-${g.error_stage}`}
                      bad
                      label={<><b className="inline-block first-letter:uppercase">{kind}</b>{detail && detail !== kind && <span className="text-ink-soft"> · {detail}</span>}</>}
                      value={<b className="text-ink">{fmtInt(g.count)}</b>}
                      share={g.count / max}
                      sub={`During ${g.error_stage}, last ${g.last_seen_at ? fmtRelative(g.last_seen_at) : "never"}`}
                    />
                  );
                })}
              </ul>
              {errors.length > 8 && <ShowAll open={showAll} count={errors.length} noun="causes" onToggle={() => setShowAll(!showAll)} />}
            </>
          ) : <EmptyState title="No errors in this period" />}
        </Panel>

        <div className="grid gap-5 md:grid-cols-2 xl:grid-cols-1">
          <Panel title="Telemetry server" actions={badge && <span className={`badge ${badge.cls}`}>{badge.label}</span>}>
            {health ? (
              <>
                <p className="mb-3 text-ink-soft">{health.status_reason}.</p>
                <KeyValues rows={[
                  ["Events in the last hour", fmtInt(health.events_last_hour)],
                  ["Errors in the last hour", `${fmtInt(health.errors_last_hour)} (${fmtPct(health.error_rate_last_hour)})`],
                  ["Active installs, last hour", fmtInt(health.installs_active_1h)],
                  ["Events stored", fmtInt(health.events_total)],
                  ["Newest event", <span title={fmtDateTime(health.newest_event_at)}>{fmtRelative(health.newest_event_at)}</span>],
                  ["Oldest event kept", fmtDateTime(health.oldest_event_at)],
                ]} />
              </>
            ) : <EmptyState title="Server details didn't load" />}
          </Panel>
          <Panel title="Last 24 hours">
            <div className="grid grid-cols-2 gap-5">
              <Figure value={o ? fmtInt(o.events_24h) : "—"} label="events" />
              <Figure value={o ? fmtInt(o.heartbeats_24h) : "—"} label="check-ins" />
              <Figure value={o ? fmtInt(o.sessions_24h) : "—"} label="sessions" />
              <Figure value={fmtDuration(o?.avg_session_seconds_7d)} label="average session, 7 days" />
            </div>
          </Panel>
          <Panel title="Duplicate installs">
            <p className="text-ink-soft">
              {health ? (health.duplicate_installs ? `${fmtInt(health.duplicate_installs)} installs look like duplicates.` : "None found.") : "Unknown."} Cleaning merges them and removes repeated events.
            </p>
            <button type="button" onClick={onClean} disabled={cleaning || busy} className="btn mt-4 w-full">
              {cleaning ? "Cleaning…" : "Clean duplicates"}
            </button>
          </Panel>
        </div>
      </div>
    </>
  );
}
