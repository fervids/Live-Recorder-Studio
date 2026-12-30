import type { ReactNode } from "react";
import { ApiError } from "./api";
import { countryFlag, countryName } from "./countries";
import type { RangeName } from "./types";

export function messageOf(err: unknown): string {
  return err instanceof ApiError ? err.message : "Request failed";
}

/** Error slugs that merely restate the kind (or say nothing loaded) add no signal. */
export function detailLabel(detail: string | null | undefined): string | null {
  if (!detail || detail === "unclassified") return null;
  return detail.replace(/_/g, " ");
}

/** The Live Recorder Studio logo, simplified for small sizes. */
export function Logo({ size = 30 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 512 512" fill="none" aria-hidden>
      <defs>
        <linearGradient id="ring" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#22D3EE" />
          <stop offset="1" stopColor="#F43F7A" />
        </linearGradient>
      </defs>
      <g stroke="url(#ring)" strokeWidth="24" strokeLinecap="round" opacity="0.6">
        <path d="M96 176A120 120 0 0 0 96 336M416 176A120 120 0 0 1 416 336" />
      </g>
      <circle cx="256" cy="256" r="118" stroke="url(#ring)" strokeWidth="30" />
      <circle cx="256" cy="256" r="72" fill="#E11D48" />
      <path d="M236 224L292 256L236 288Z" fill="#fff" />
    </svg>
  );
}

export function Panel({
  title,
  subtitle,
  actions,
  children,
  className = "",
  flush = false,
}: {
  title: string;
  subtitle?: string;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
  flush?: boolean;
}) {
  return (
    <section className={`panel ${className}`}>
      <div className="panel-head">
        <div className="min-w-0">
          <h2 className="panel-title">{title}</h2>
          {subtitle && <p className="panel-subtitle">{subtitle}</p>}
        </div>
        {actions}
      </div>
      <div className={flush ? "pt-4" : "px-6 pt-4 pb-6"}>{children}</div>
    </section>
  );
}

export function PageHead({ title, lead, actions }: { title: string; lead?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="mb-6 flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
      <div className="min-w-0">
        <h1 className="font-display text-[clamp(1.75rem,3.4vw,2.4rem)] leading-tight font-extrabold tracking-[-0.03em] text-balance">{title}</h1>
        {lead && <p className="mt-1 max-w-[65ch] text-ink-muted">{lead}</p>}
      </div>
      {actions}
    </div>
  );
}

export function RangePicker({ range, onChange }: { range: RangeName; onChange: (r: RangeName) => void }) {
  const options: Array<[RangeName, string]> = [["24h", "24 hours"], ["7d", "7 days"], ["30d", "30 days"]];
  return (
    <div className="seg" role="group" aria-label="Time range">
      {options.map(([value, label]) => (
        <button key={value} type="button" className="seg-btn" aria-pressed={range === value} onClick={() => onChange(value)}>
          {label}
        </button>
      ))}
    </div>
  );
}

export function Figure({ label, value, sub, bad = false }: { label: string; value: string; sub?: string; bad?: boolean }) {
  return (
    <div>
      <div className={`num font-display text-2xl leading-tight font-extrabold tracking-[-0.02em] ${bad ? "text-bad" : ""}`}>{value}</div>
      <div className="text-sm text-ink-soft">{label}</div>
      {sub && <div className="text-sm text-ink-muted">{sub}</div>}
    </div>
  );
}

export function KeyValues({ rows }: { rows: Array<[string, ReactNode]> }) {
  return (
    <dl className="text-sm">
      {rows.map(([label, value]) => (
        <div key={label} className="kv-row">
          <dt className="text-ink-muted">{label}</dt>
          <dd className="num min-w-0 text-right break-words">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** A labelled horizontal bar. `share` is 0..1. */
export function BarRow({ label, value, share, sub, bad = false }: { label: ReactNode; value: ReactNode; share: number; sub?: string; bad?: boolean }) {
  return (
    <li>
      <div className="flex items-baseline justify-between gap-4 text-sm">
        <span className="min-w-0 truncate" title={typeof label === "string" ? label : undefined}>{label}</span>
        <span className="num shrink-0 text-ink-soft">{value}</span>
      </div>
      <div className="mt-1.5 h-2 overflow-hidden rounded bg-line-soft">
        <div className={`h-full rounded ${bad ? "bg-mark-bad" : "bg-mark"}`} style={{ width: `${Math.max(share ? 1.5 : 0, Math.min(1, share) * 100)}%` }} />
      </div>
      {sub && <div className="mt-1 text-sm text-ink-muted">{sub}</div>}
    </li>
  );
}

export function EmptyState({ title, hint }: { title: string; hint?: string }) {
  return (
    <div className="flex flex-col items-center gap-1 px-4 py-10 text-center">
      <p className="font-semibold text-ink-soft">{title}</p>
      {hint && <p className="max-w-[44ch] text-sm text-ink-muted">{hint}</p>}
    </div>
  );
}

export function ShowAll({ open, count, noun, onToggle }: { open: boolean; count: number; noun: string; onToggle: () => void }) {
  return (
    <button type="button" className="btn mt-5 w-full" aria-expanded={open} onClick={onToggle}>
      {open ? "Show fewer" : `Show all ${count} ${noun}`}
    </button>
  );
}

export function Banner({ kind, children, action, onAction }: { kind: "error" | "notice"; children: ReactNode; action: string; onAction: () => void }) {
  return (
    <div
      role={kind === "error" ? "alert" : "status"}
      className={`mb-5 flex items-start justify-between gap-4 rounded-xl px-4 py-3 ${kind === "error" ? "bg-bad/12 text-bad" : "bg-accent/12 text-accent"}`}
    >
      <span>{children}</span>
      <button type="button" onClick={onAction} className="shrink-0 cursor-pointer font-semibold underline underline-offset-4">{action}</button>
    </div>
  );
}

export function CountryLabel({ code }: { code: string | null }) {
  const flag = countryFlag(code);
  if (!flag) return <span className="text-ink-muted">—</span>;
  return (
    <span className="inline-flex min-w-0 items-center gap-2">
      <img src={flag} alt="" className="h-3.5 w-[18px] shrink-0 rounded-[2px] object-cover" />
      <span className="truncate">{countryName(code)}</span>
    </span>
  );
}
