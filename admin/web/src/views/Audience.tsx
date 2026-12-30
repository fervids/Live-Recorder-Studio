import { useState } from "react";
import type { DashboardData } from "../App";
import { WorldInstallMap } from "../components/worldMap";
import { fmtGb, fmtHours, fmtInt, fmtPct, fmtRelative, fmtSize } from "../format";
import { BarRow, EmptyState, KeyValues, PageHead, Panel, ShowAll } from "../ui";

const DISTRIBUTIONS: Array<[string, string]> = [
  ["os_release", "Windows"],
  ["cpu_model", "Processor"],
  ["gpu_model", "Graphics card"],
  ["encoder_setting", "Encoder"],
  ["preview_quality", "Preview quality"],
  ["theme", "Theme"],
  ["fingerprint_profile", "Browser profile"],
  ["python_version", "Python"],
  ["locale_primary", "Language"],
];
const TOP_CREATORS = 10;

export function AudienceView({ data }: { data: DashboardData }) {
  const [distKey, setDistKey] = useState("os_release");
  const [allCreators, setAllCreators] = useState(false);
  const ins = data.insights;
  if (!ins) {
    return (
      <>
        <PageHead title="Audience" />
        <div className="panel"><EmptyState title="Nothing here yet" hint="Installs send these details with their check-in, every 5 minutes while the app is open." /></div>
      </>
    );
  }
  const avg = ins.averages;
  const whole = (key: string, unit = "") => (avg[key] != null ? `${fmtInt(avg[key]!)}${unit}` : "—");
  const decimal = (key: string) => (avg[key] != null ? avg[key]!.toFixed(1) : "—");
  const dists = DISTRIBUTIONS.filter(([key]) => ins.distributions[key]?.length);
  const dist = dists.find(([key]) => key === distKey) ?? dists[0];
  const creators = ins.top_creators.slice(0, 30);

  const groups: Array<[string, Array<[string, string]>]> = [
    ["Settings turned on", [
      ["Auto-record", fmtPct(avg.auto_record_enabled, 0)],
      ["Update checks", fmtPct(avg.update_check_enabled, 0)],
      ["Rate-limit saver", fmtPct(avg.rate_saver_enabled, 0)],
      ["Tikrec", fmtPct(avg.use_tikrec_enabled, 0)],
      ["FFmpeg found", fmtPct(avg.ffmpeg_available, 0)],
      ["Has a cookie profile", fmtPct(avg.cookie_profiles_present_pct, 0)],
      ["Switched stream server (7 days)", fmtPct(ins.recordings.failover_pct)],
    ]],
    ["Average use", [
      ["Creators tracked", whole("accounts_tracked")],
      ["Creators live now", whole("accounts_live_now")],
      ["Cookie profiles", whole("cookie_profile_count")],
      ["Recordings on disk", whole("recordings_local_count")],
      ["Library size", avg.recordings_local_size_mb != null ? fmtSize(avg.recordings_local_size_mb) : "—"],
      ["Recorded, all time", avg.local_total_recording_seconds != null ? fmtHours(avg.local_total_recording_seconds) : "—"],
      ["Sessions, all time", whole("local_total_sessions")],
      ["Free disk space", fmtGb(avg.output_free_gb)],
    ]],
    ["Average computer and network", [
      ["Memory", fmtGb(avg.ram_total_gb)],
      ["Processor threads", decimal("cpu_logical_cores")],
      ["Graphics cards", decimal("gpu_count")],
      ["Graphics memory", whole("gpu_vram_mb", " MB")],
      ["Slowest 5% of requests", whole("p95_latency_ms", " ms or more")],
      ["Checks this session", whole("checks_full_total")],
      ["Rate-limit hits this session", whole("rate_limit_hits_total")],
      ["Time between checks", whole("poll_interval_sec", " s")],
    ]],
  ];

  return (
    <>
      <PageHead
        title="Audience"
        lead={`${fmtInt(ins.fleet.with_snapshot)} of ${fmtInt(ins.fleet.total)} installs have shared these details${ins.fleet.latest_snapshot_at ? `, most recently ${fmtRelative(ins.fleet.latest_snapshot_at)}` : ""}.`}
      />
      <div className="grid gap-5">
        <Panel title="Where people are">
          <WorldInstallMap countries={ins.geography.countries} unknownInstalls={ins.geography.unknown_installs} />
        </Panel>
        <div className="grid gap-5 xl:grid-cols-2">
          <Panel title="Most tracked creators">
            {creators.length ? (
              <>
                <ol>
                  {(allCreators ? creators : creators.slice(0, TOP_CREATORS)).map((c) => (
                    <li key={c.username} className="flex items-baseline justify-between gap-4 border-b border-line-soft py-2 last:border-0">
                      <span className="min-w-0 truncate font-semibold" title={`@${c.username}`}>@{c.username}</span>
                      <span className="num shrink-0 text-sm text-ink-muted">
                        {fmtInt(c.installs_tracking)} tracking · {fmtInt(c.recordings_completed)} recorded
                      </span>
                    </li>
                  ))}
                </ol>
                {creators.length > TOP_CREATORS && <ShowAll open={allCreators} count={creators.length} noun="creators" onToggle={() => setAllCreators(!allCreators)} />}
              </>
            ) : <EmptyState title="No tracked creators yet" />}
          </Panel>
          <Panel title="What people use">
            {dist ? (
              <>
                <div className="seg mb-6" role="group" aria-label="What to compare">
                  {dists.map(([key, label]) => (
                    <button key={key} type="button" className="seg-btn" aria-pressed={dist[0] === key} onClick={() => setDistKey(key)}>{label}</button>
                  ))}
                </div>
                <ul className="space-y-4">
                  {ins.distributions[dist[0]]!.map((row) => (
                    <BarRow key={row.value} label={row.value} share={row.share} value={`${fmtInt(row.installs)} · ${fmtPct(row.share, 0)}`} />
                  ))}
                </ul>
              </>
            ) : <EmptyState title="No details yet" />}
          </Panel>
        </div>
        <Panel title="The typical install">
          <div className="grid gap-x-10 gap-y-6 lg:grid-cols-3">
            {groups.map(([title, rows]) => (
              <div key={title}>
                <h3 className="mb-1 font-bold">{title}</h3>
                <KeyValues rows={rows} />
              </div>
            ))}
          </div>
        </Panel>
      </div>
    </>
  );
}
