import { useState } from "react";
import { fmtBucket, fmtInt } from "../format";
import type { SeriesRow } from "../types";

function niceMax(value: number): number {
  if (value <= 5) return 5;
  const magnitude = 10 ** Math.floor(Math.log10(value));
  const normalized = value / magnitude;
  const step = normalized <= 1 ? 1 : normalized <= 2 ? 2 : normalized <= 5 ? 5 : 10;
  return step * magnitude;
}

function pct(count: number, max: number): string {
  if (count <= 0) return "0%";
  return `${Math.max(0.9, (count / max) * 100)}%`;
}

export function ActivityChart({ series, bucketSeconds }: { series: SeriesRow[]; bucketSeconds: number }) {
  const [active, setActive] = useState<number | null>(null);
  const axisMax = niceMax(Math.max(1, ...series.map((r) => r.total)));
  const totals = series.reduce(
    (acc, r) => ({
      total: acc.total + r.total,
      completed: acc.completed + r.recordings_completed,
      errors: acc.errors + r.errors,
    }),
    { total: 0, completed: 0, errors: 0 },
  );
  const current = active !== null ? series[active] : null;
  const labelEvery = Math.max(1, Math.ceil(series.length / 7));

  return (
    <div>
      <div className="mb-4 flex flex-wrap items-center justify-between gap-x-6 gap-y-2 rounded-lg border border-line-soft bg-canvas px-3.5 py-2.5">
        <div className="flex items-center gap-2 text-xs text-ink-soft">
          <span className="eyebrow">{current ? fmtBucket(current.bucket, bucketSeconds) : "Range total"}</span>
          {current && (
            <button type="button" onClick={() => setActive(null)} className="text-[11px] text-ink-muted hover:text-ink">
              Clear
            </button>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-ink-muted">
          <span><span className="num text-ink">{fmtInt(current ? current.total : totals.total)}</span> events</span>
          <span className="flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-[2px] bg-accent-dim" />
            <span className="num text-ink-soft">{fmtInt(current ? current.recordings_completed : totals.completed)}</span> done
          </span>
          <span className="flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-[2px] bg-rose-400/80" />
            <span className="num text-ink-soft">{fmtInt(current ? current.errors : totals.errors)}</span> errors
          </span>
        </div>
      </div>

      <div className="flex gap-2">
        <div className="flex h-44 w-9 shrink-0 flex-col justify-between pb-0.5 text-right font-mono text-[10px] text-ink-muted">
          <span>{fmtInt(axisMax)}</span>
          <span>{Number.isInteger(axisMax / 2) ? fmtInt(axisMax / 2) : (axisMax / 2).toLocaleString()}</span>
          <span>0</span>
        </div>
        <div className="min-w-0 flex-1">
          <div className="relative flex h-44 items-end gap-[2px]">
            {[100, 50, 0].map((line) => (
              <div
                key={line}
                className="pointer-events-none absolute inset-x-0 border-t border-line-soft"
                style={{ bottom: `${line}%` }}
              />
            ))}
            {series.map((row, i) => {
              const title = `${fmtBucket(row.bucket, bucketSeconds)}: ${fmtInt(row.total)} events, ${fmtInt(row.active_installs)} active installs, ${fmtInt(row.recordings_completed)} recordings done, ${fmtInt(row.errors)} errors`;
              return (
                <button
                  key={row.bucket}
                  type="button"
                  onMouseEnter={() => setActive(i)}
                  onMouseLeave={() => setActive(null)}
                  onFocus={() => setActive(i)}
                  onBlur={() => setActive(null)}
                  title={title}
                  aria-label={title}
                  className={`relative z-10 flex h-full min-w-[2px] flex-1 flex-col justify-end rounded-sm transition-colors ${active === i ? "bg-white/[0.06]" : "hover:bg-white/[0.03]"}`}
                >
                  {row.total - row.recordings_completed - row.errors > 0 && (
                    <div className="w-full shrink-0 bg-zinc-600" style={{ height: pct(row.total - row.recordings_completed - row.errors, axisMax) }} />
                  )}
                  {row.recordings_completed > 0 && (
                    <div className="w-full shrink-0 bg-accent-dim" style={{ height: pct(row.recordings_completed, axisMax) }} />
                  )}
                  {row.errors > 0 && (
                    <div className="w-full shrink-0 rounded-t-[2px] bg-rose-400/80" style={{ height: pct(row.errors, axisMax) }} />
                  )}
                </button>
              );
            })}
          </div>
          <div className="mt-2 flex gap-[2px]">
            {series.map((row, i) => (
              <div key={row.bucket} className="min-w-[2px] flex-1 text-center font-mono text-[10px] text-ink-muted">
                {i % labelEvery === 0 || (i === series.length - 1 && (series.length - 1) % labelEvery > Math.ceil(labelEvery / 2))
                  ? fmtBucket(row.bucket, bucketSeconds)
                  : ""}
              </div>
            ))}
          </div>
        </div>
      </div>

      <div className="mt-4 flex flex-wrap gap-x-5 gap-y-1.5 border-t border-line-soft pt-3 text-xs text-ink-muted">
        <span className="flex items-center gap-1.5"><span className="h-2 w-2 rounded-[2px] bg-zinc-600" /> Other events</span>
        <span className="flex items-center gap-1.5"><span className="h-2 w-2 rounded-[2px] bg-accent-dim" /> Recordings done</span>
        <span className="flex items-center gap-1.5"><span className="h-2 w-2 rounded-[2px] bg-rose-400/80" /> Errors</span>
      </div>
    </div>
  );
}

export function ShareBar({ share, tone = "accent" }: { share: number; tone?: "accent" | "neutral" }) {
  return (
    <div className="h-1.5 w-full overflow-hidden rounded-full bg-line-soft">
      <div
        className={`h-full rounded-full ${tone === "accent" ? "bg-accent-dim" : "bg-zinc-500"}`}
        style={{ width: `${Math.max(share ? 1.5 : 0, Math.min(1, share) * 100)}%` }}
      />
    </div>
  );
}
