import { fmtBucket, fmtInt } from "../format";
import type { SeriesRow } from "../types";

function StackedBar({ row, max, bucketSeconds }: { row: SeriesRow; max: number; bucketSeconds: number }) {
  const heightPct = max ? (row.total / max) * 100 : 0;
  const completedPct = row.total ? (row.recordings_completed / row.total) * 100 : 0;
  const errorPct = row.total ? (row.errors / row.total) * 100 : 0;
  const title = `${fmtBucket(row.bucket, bucketSeconds)} · ${fmtInt(row.total)} events · ${fmtInt(row.active_installs)} installs · ${fmtInt(row.recordings_completed)} recordings done · ${fmtInt(row.errors)} errors`;
  return (
    <div className="flex min-w-0 flex-1 flex-col items-center justify-end gap-1" title={title} role="img" aria-label={title}>
      <div className="flex h-40 w-full items-end justify-center">
        <div
          className="relative w-full max-w-6 overflow-hidden rounded-t bg-zinc-700"
          style={{ height: `${Math.max(2, heightPct)}%` }}
        >
          <div className="absolute bottom-0 w-full bg-rose-400" style={{ height: `${errorPct}%` }} />
          <div className="absolute w-full bg-teal-400" style={{ height: `${completedPct}%`, bottom: `${errorPct}%` }} />
        </div>
      </div>
    </div>
  );
}

export function ActivityChart({ series, bucketSeconds }: { series: SeriesRow[]; bucketSeconds: number }) {
  const max = Math.max(1, ...series.map((r) => r.total));
  const labelEvery = Math.max(1, Math.ceil(series.length / 8));
  return (
    <div>
      <div className="flex items-end gap-[3px] border-b border-zinc-800">
        {series.map((row) => (
          <StackedBar key={row.bucket} row={row} max={max} bucketSeconds={bucketSeconds} />
        ))}
      </div>
      <div className="mt-1 flex gap-[3px]">
        {series.map((row, i) => (
          <div key={row.bucket} className="min-w-0 flex-1 text-center text-[10px] text-zinc-500">
            {i % labelEvery === 0 || i === series.length - 1 ? fmtBucket(row.bucket, bucketSeconds) : ""}
          </div>
        ))}
      </div>
      <div className="mt-3 flex flex-wrap gap-x-4 gap-y-1 text-xs text-zinc-400">
        <span className="flex items-center gap-1.5"><span className="inline-block h-2.5 w-2.5 rounded-sm bg-zinc-500" /> All events</span>
        <span className="flex items-center gap-1.5"><span className="inline-block h-2.5 w-2.5 rounded-sm bg-teal-400" /> Recordings completed</span>
        <span className="flex items-center gap-1.5"><span className="inline-block h-2.5 w-2.5 rounded-sm bg-rose-400" /> Errors</span>
      </div>
    </div>
  );
}

export function ShareBar({ share }: { share: number }) {
  return (
    <div className="h-1.5 w-full overflow-hidden rounded bg-zinc-800">
      <div className="h-full bg-teal-400" style={{ width: `${Math.max(share ? 1.5 : 0, share * 100)}%` }} />
    </div>
  );
}
