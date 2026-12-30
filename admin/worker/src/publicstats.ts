import type { PublicStats } from "./types";

const intFmt = new Intl.NumberFormat("en-US");

function fmtInt(value: number): string {
  return intFmt.format(Math.round(value));
}

function fmtDuration(seconds: number | null): string {
  if (seconds === null || !Number.isFinite(seconds)) return "0m";
  const total = Math.max(0, Math.round(seconds));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${String(s).padStart(2, "0")}s`;
  return `${s}s`;
}

function fmtSize(mb: number): string {
  if (!mb) return "0 MB";
  const gb = mb / 1024;
  if (gb >= 1024) return `${(gb / 1024).toFixed(2)} TB`;
  if (mb >= 1024) return `${gb.toFixed(1)} GB`;
  return `${Math.round(mb)} MB`;
}

function xmlEscape(text: string): string {
  return text.replace(/[<>&"]/g, (ch) => ({ "<": "&lt;", ">": "&gt;", "&": "&amp;", "\"": "&quot;" }[ch]!));
}

export function buildPublicStatsSvg(stats: PublicStats): string {
  const started = fmtInt(stats.recordings_started);
  const average = fmtDuration(stats.average_recording_seconds);
  const recorded = fmtSize(stats.data_recorded_mb);
  const reach = `${fmtInt(stats.active_installs)} active installs \u00b7 ${fmtInt(stats.countries)} countries`;
  // Dated because GitHub may keep showing a cached copy.
  const day = new Date(stats.generated_at * 1000).toLocaleDateString("en-US", { month: "short", day: "numeric", timeZone: "UTC" });
  const label = `Recorded with Studio in the last 7 days: ${started} recordings started, average length ${average}, ${recorded} saved to PCs. ${reach}, from installs with telemetry on, as of ${day}`;
  const figure = (x: number, value: string, name: string) =>
    `<text x="${x}" y="73" font-size="36" font-weight="800" letter-spacing="-1" fill="#62D8EF">${value}</text><text x="${x + 1}" y="97" font-size="14.5" fill="#B4BDC8">${name}</text>`;
  // Same surface, border, cyan and font as assets/badges/*.svg, so it sits with them in the README.
  return `<svg xmlns="http://www.w3.org/2000/svg" width="840" height="132" viewBox="0 0 840 132" role="img" aria-label="${xmlEscape(label)}" font-family="Segoe UI, -apple-system, Helvetica Neue, Arial, sans-serif">
  <rect width="840" height="132" rx="14" fill="#161B22"/>
  <rect x="0.5" y="0.5" width="839" height="131" rx="13.5" fill="#62D8EF" fill-opacity="0.05" stroke="#62D8EF" stroke-opacity="0.4"/>
  <text x="28" y="44" font-size="19" font-weight="700" fill="#F2F6FA">Recorded with Studio</text>
  <text x="28" y="68" font-size="19" font-weight="700" fill="#F2F6FA">in the last 7 days</text>
  <text x="28" y="92" font-size="13" fill="#B4BDC8">${reach}</text>
  <text x="28" y="110" font-size="13" fill="#B4BDC8">with telemetry on, as of ${day}</text>
  <path d="M284 30v72" stroke="#62D8EF" stroke-opacity="0.3"/>
  ${figure(314, started, "recordings started")}
  ${figure(468, average, "average length")}
  ${figure(646, recorded, "saved to PCs")}
</svg>`;
}
