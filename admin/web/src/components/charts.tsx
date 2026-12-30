import { useState } from "react";
import { fmtBucket, fmtInt } from "../format";
import type { SeriesRow } from "../types";

type Metric = {
  id: string;
  label: string;
  /** Bottom-to-top stack. */
  parts: Array<{ key: keyof SeriesRow; label: string; bad?: boolean }>;
};

const METRICS: Metric[] = [
  { id: "recordings", label: "Recordings", parts: [{ key: "recordings_completed", label: "Finished" }, { key: "recordings_failed", label: "Failed", bad: true }] },
  { id: "installs", label: "Active installs", parts: [{ key: "active_installs", label: "Active installs" }] },
  { id: "errors", label: "Errors", parts: [{ key: "errors", label: "Errors", bad: true }] },
  { id: "events", label: "All events", parts: [{ key: "total", label: "Events" }] },
];

/** Smallest round axis maximum whose half is also a whole number. */
export function niceMax(value: number): number {
  for (let magnitude = 1; ; magnitude *= 10) {
    for (const step of [2, 4, 6, 10]) if (step * magnitude >= value) return step * magnitude;
  }
}

export function ActivityChart({ series, bucketSeconds }: { series: SeriesRow[]; bucketSeconds: number }) {
  const [metricId, setMetricId] = useState("recordings");
  const [active, setActive] = useState<number | null>(null);
  const metric = METRICS.find((m) => m.id === metricId)!;
  const sum = (row: SeriesRow) => metric.parts.reduce((n, p) => n + row[p.key], 0);
  const max = niceMax(Math.max(1, ...series.map(sum)));
  const current = active === null ? null : series[active] ?? null;
  const every = Math.max(1, Math.ceil(series.length / 7));

  function pick(clientX: number, box: DOMRect) {
    setActive(Math.max(0, Math.min(series.length - 1, Math.floor(((clientX - box.left) / box.width) * series.length))));
  }

  return (
    <div>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="seg" role="group" aria-label="What the chart shows">
          {METRICS.map((m) => (
            <button key={m.id} type="button" className="seg-btn" aria-pressed={m.id === metricId} onClick={() => setMetricId(m.id)}>
              {m.label}
            </button>
          ))}
        </div>
        {metric.parts.length > 1 && (
          <div className="flex gap-4 text-sm text-ink-soft">
            {metric.parts.map((p) => (
              <span key={p.key} className="flex items-center gap-2">
                <span className={`size-2.5 rounded-[3px] ${p.bad ? "bg-mark-bad" : "bg-mark"}`} />
                {p.label}
              </span>
            ))}
          </div>
        )}
      </div>

      <div className="mt-6 flex gap-3">
        <div className="num -my-[6.5px] flex h-[calc(14rem+13px)] shrink-0 flex-col justify-between text-right text-[13px] leading-none text-ink-muted">
          {[max, max / 2, 0].map((n) => <span key={n}>{fmtInt(n)}</span>)}
        </div>
        <div className="min-w-0 flex-1">
          <div
            className="relative h-56 touch-pan-y rounded-sm"
            role="group"
            tabIndex={0}
            aria-label={`${metric.label} chart. Use the left and right arrow keys to read each bar.`}
            onPointerMove={(e) => pick(e.clientX, e.currentTarget.getBoundingClientRect())}
            onPointerDown={(e) => pick(e.clientX, e.currentTarget.getBoundingClientRect())}
            onPointerLeave={() => setActive(null)}
            onBlur={() => setActive(null)}
            onKeyDown={(e) => {
              const step = e.key === "ArrowLeft" ? -1 : e.key === "ArrowRight" ? 1 : 0;
              if (!step) return;
              e.preventDefault();
              setActive((i) => (i === null ? (step > 0 ? 0 : series.length - 1) : Math.max(0, Math.min(series.length - 1, i + step))));
            }}
          >
            {[0, 50, 100].map((line) => (
              <div key={line} className={`absolute inset-x-0 border-t ${line ? "border-line-soft" : "border-line"}`} style={{ bottom: `${line}%` }} />
            ))}
            <div className="absolute inset-0 flex items-end">
              {series.map((row, i) => {
                const parts = metric.parts.filter((p) => row[p.key] > 0);
                return (
                  <div key={row.bucket} className={`flex h-full flex-1 flex-col-reverse items-center gap-[2px] rounded-sm ${active === i ? "bg-white/[0.06]" : ""}`}>
                    {parts.map((p, k) => (
                      <div
                        key={p.key}
                        className={`w-[72%] max-w-9 shrink-0 ${p.bad ? "bg-mark-bad" : "bg-mark"} ${k === parts.length - 1 ? "rounded-t" : ""}`}
                        style={{ height: `calc(${(row[p.key] / max) * 100}% - ${k ? 2 : 0}px)`, minHeight: 2 }}
                      />
                    ))}
                  </div>
                );
              })}
            </div>
            {current && active !== null && (
              <div
                role="status"
                className="pointer-events-none absolute top-0 z-10 w-max rounded-lg border border-line bg-surface-2 px-3 py-2 text-sm shadow-xl"
                style={{ left: `${((active + 0.5) / series.length) * 100}%`, transform: `translateX(${active < series.length / 2 ? "12px" : "calc(-100% - 12px)"})` }}
              >
                <div className="text-ink-muted">{fmtBucket(current.bucket, bucketSeconds)}</div>
                {metric.parts.map((p) => (
                  <div key={p.key} className="flex justify-between gap-5">
                    <span className="text-ink-soft">{p.label}</span>
                    <span className="num font-bold">{fmtInt(current[p.key])}</span>
                  </div>
                ))}
              </div>
            )}
          </div>
          <div className="mt-2 flex text-[13px] text-ink-muted">
            {series.map((row, i) => (
              <div key={row.bucket} className="flex min-w-0 flex-1 justify-center whitespace-nowrap">
                {i % every === 0 && <span className={(i / every) % 2 ? "max-sm:hidden" : ""}>{fmtBucket(row.bucket, bucketSeconds)}</span>}
              </div>
            ))}
          </div>
        </div>
      </div>

      <details className="mt-4">
        <summary className="cursor-pointer text-sm font-semibold text-ink-muted hover:text-ink">Show as a table</summary>
        <div className="mt-3 max-h-72 overflow-auto">
          <table className="num w-full text-sm">
            <thead className="sticky top-0 bg-surface text-ink-muted">
              <tr>
                <th className="py-2 text-left font-semibold">Time</th>
                {metric.parts.map((p) => <th key={p.key} className="py-2 text-right font-semibold">{p.label}</th>)}
              </tr>
            </thead>
            <tbody>
              {series.map((row) => (
                <tr key={row.bucket} className="border-t border-line-soft">
                  <td className="py-1.5">{fmtBucket(row.bucket, bucketSeconds)}</td>
                  {metric.parts.map((p) => <td key={p.key} className="py-1.5 text-right">{fmtInt(row[p.key])}</td>)}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </div>
  );
}
