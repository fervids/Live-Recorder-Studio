import { Fragment, useState } from "react";
import type { DashboardData } from "../App";
import { countryName } from "../countries";
import { fmtDateTime, fmtDuration, fmtGb, fmtHours, fmtInt, fmtPct, fmtRelative, fmtSize } from "../format";
import type { Installation } from "../types";
import { CountryLabel, EmptyState, KeyValues, PageHead } from "../ui";

export const PAGE_SIZE = 25;
/** Installs check in every 5 minutes; allow one to be missed. */
const ONLINE_S = 11 * 60;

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
      "Location and dates",
      [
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
      "Settings",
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
    <div className="sticky left-0 w-[100cqw] px-6 py-5">
      <p className="mb-4 text-sm break-all text-ink-muted">Install ID <span className="font-mono text-ink-soft">{inst.install_id}</span></p>
      <div className="gap-x-10 @2xl:columns-2 @5xl:columns-3">
        {groups.map(([title, rows]) => (
          <div key={title} className="mb-6 break-inside-avoid">
            <h3 className="mb-1 font-bold">{title}</h3>
            <KeyValues rows={rows} />
          </div>
        ))}
      </div>
      {!snap && <p className="mt-4 text-sm text-ink-muted">Hardware and settings appear after this install next checks in, every 5 minutes while the app is open.</p>}
    </div>
  );
}

export function InstallsView({ data, offset, setOffset }: { data: DashboardData; offset: number; setOffset: (n: number) => void }) {
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState<string | null>(null);
  const q = query.trim().toLowerCase();
  const rows = q
    ? data.installations.filter((i) =>
        [i.install_id, i.app_version ?? "", i.os ?? "", i.ip_country ?? "", countryName(i.ip_country)].join(" ").toLowerCase().includes(q))
    : data.installations;
  const now = Date.now() / 1000;
  const total = data.installsTotal;

  return (
    <>
      <PageHead
        title="Installs"
        lead={q ? `${fmtInt(rows.length)} of the ${fmtInt(data.installations.length)} on this page match.` : `${fmtInt(total)} in total, most recently seen first.`}
        actions={
          <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Filter this page by ID, version or country"
            aria-label="Filter installs on this page" className="field sm:w-80" />
        }
      />
      <div className="panel overflow-hidden">
        {data.installations.length ? (
          <>
            <div className="@container relative overflow-x-auto">
              <table className="w-full min-w-[960px] text-left">
                <thead className="text-sm text-ink-muted">
                  <tr className="border-b border-line">
                    <th className="px-6 py-3 font-semibold">Last seen</th>
                    <th className="px-3 py-3 font-semibold">Install</th>
                    <th className="px-3 py-3 font-semibold">Country</th>
                    <th className="px-3 py-3 font-semibold">Version</th>
                    <th className="px-3 py-3 font-semibold">Computer</th>
                    <th className="px-3 py-3 text-right font-semibold">Finished</th>
                    <th className="px-3 py-3 text-right font-semibold">Failed</th>
                    <th className="px-3 py-3 text-right font-semibold">Errors</th>
                    <th className="py-3 pr-6 pl-3"><span className="sr-only">Details</span></th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((inst) => {
                    const snap = inst.snapshot;
                    const ram = snapNum(snap, "ram_total_gb");
                    const computer = [snapStr(snap, "gpu_model"), ram !== null ? fmtGb(ram) : null].filter(Boolean).join(" · ");
                    const expanded = open === inst.install_id;
                    const online = now - inst.last_seen_at < ONLINE_S;
                    return (
                      <Fragment key={inst.install_id}>
                        <tr className={`border-b border-line-soft align-top ${expanded ? "bg-surface-2/60" : "hover:bg-surface-2/40"}`}>
                          <td className="px-6 py-3 whitespace-nowrap" title={fmtDateTime(inst.last_seen_at)}>
                            {online ? (
                              <span className="flex items-center gap-2 font-semibold text-good"><span className="size-2 rounded-full bg-good" />Online</span>
                            ) : fmtRelative(inst.last_seen_at)}
                          </td>
                          <td className="px-3 py-3" title={inst.install_id}>
                            <span className="font-mono text-sm">{inst.install_short}</span>
                            <span className="block text-sm whitespace-nowrap text-ink-muted">since {fmtRelative(inst.first_seen_at)}</span>
                          </td>
                          <td className="max-w-44 px-3 py-3"><CountryLabel code={inst.ip_country} /></td>
                          <td className="num px-3 py-3">{inst.app_version ?? "—"}</td>
                          <td className="px-3 py-3">
                            <span className="block max-w-64 truncate" title={snapStr(snap, "cpu_model") ?? undefined}>{snapStr(snap, "cpu_model") ?? `${inst.os ?? "?"} · ${inst.arch ?? "?"}`}</span>
                            {computer && <span className="block max-w-64 truncate text-sm text-ink-muted" title={computer}>{computer}</span>}
                          </td>
                          <td className="num px-3 py-3 text-right">{fmtInt(inst.recordings_completed)}</td>
                          <td className={`num px-3 py-3 text-right ${inst.recordings_failed ? "text-bad" : "text-ink-muted"}`}>{fmtInt(inst.recordings_failed)}</td>
                          <td className={`num px-3 py-3 text-right ${inst.errors ? "text-bad" : "text-ink-muted"}`}>{fmtInt(inst.errors)}</td>
                          <td className={`sticky right-0 py-2 pr-4 pl-3 text-right sm:pr-6 ${expanded ? "bg-surface-2" : "bg-surface"}`}>
                            <button type="button" onClick={() => setOpen(expanded ? null : inst.install_id)} aria-expanded={expanded}
                              aria-label={`${expanded ? "Hide" : "Show"} details for ${inst.install_short}`} className="btn">
                              {expanded ? "Hide" : "Details"}
                            </button>
                          </td>
                        </tr>
                        {expanded && (
                          <tr className="border-b border-line-soft bg-canvas/50"><td colSpan={9} className="p-0"><InstallationDetail inst={inst} /></td></tr>
                        )}
                      </Fragment>
                    );
                  })}
                </tbody>
              </table>
              {!rows.length && <EmptyState title="Nothing on this page matches" hint="The filter only looks at the installs on this page." />}
            </div>
            {total > PAGE_SIZE && (
              <div className="flex flex-wrap items-center justify-between gap-3 px-6 py-4 text-ink-muted">
                <span className="num">{fmtInt(offset + 1)}–{fmtInt(Math.min(offset + PAGE_SIZE, total))} of {fmtInt(total)}</span>
                <div className="flex gap-2">
                  <button type="button" onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))} disabled={offset === 0} className="btn">Previous</button>
                  <button type="button" onClick={() => setOffset(offset + PAGE_SIZE)} disabled={offset + PAGE_SIZE >= total} className="btn">Next</button>
                </div>
              </div>
            )}
          </>
        ) : <EmptyState title="No installs yet" hint="They appear once the app checks in for the first time." />}
      </div>
    </>
  );
}
