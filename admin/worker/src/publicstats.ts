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
  const updated = new Date(stats.generated_at * 1000).toISOString().slice(0, 16).replace("T", " ") + " UTC";
  const label = `Live stats: ${started} recordings started, average length ${average}, ${recorded} recorded in the last 7 days`;
  return `<svg xmlns="http://www.w3.org/2000/svg" width="900" height="164" viewBox="0 0 900 164" role="img" aria-label="${xmlEscape(label)}">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="#0E151D"/>
      <stop offset="55%" stop-color="#0B1017"/>
      <stop offset="100%" stop-color="#101A24"/>
    </linearGradient>
    <radialGradient id="glow" cx="0.83" cy="0.1" r="0.55">
      <stop offset="0%" stop-color="#58D6E8" stop-opacity="0.18"/>
      <stop offset="100%" stop-color="#58D6E8" stop-opacity="0"/>
    </radialGradient>
  </defs>
  <rect x="0.5" y="0.5" width="899" height="163" rx="18" fill="url(#bg)" stroke="#263442"/>
  <rect x="0.5" y="0.5" width="899" height="163" rx="18" fill="url(#glow)"/>
  <circle cx="34" cy="32" r="5" fill="#39D98A"/>
  <circle cx="34" cy="32" r="9" fill="none" stroke="#39D98A" stroke-opacity="0.35"/>
  <text x="50" y="36" font-family="Archivo, 'Segoe UI', Arial, sans-serif" font-size="11" font-weight="700" letter-spacing="1.3" fill="#39D98A">LIVE FROM OPTED-IN INSTALLS</text>
  <text x="872" y="36" text-anchor="end" font-family="'Segoe UI', Arial, sans-serif" font-size="11" fill="#8B9BAC">LAST 7 DAYS &#183; ${fmtInt(stats.active_installs)} ACTIVE INSTALLS &#183; ${fmtInt(stats.countries)} COUNTRIES</text>
  <line x1="24" y1="54" x2="876" y2="54" stroke="#1E2A36"/>
  <line x1="300" y1="68" x2="300" y2="128" stroke="#1E2A36"/>
  <line x1="600" y1="68" x2="600" y2="128" stroke="#1E2A36"/>
  <text x="162" y="94" text-anchor="middle" font-family="Archivo, 'Segoe UI', Arial, sans-serif" font-size="32" font-weight="800" fill="#F3F5F7">${started}</text>
  <text x="162" y="120" text-anchor="middle" font-family="'Segoe UI', Arial, sans-serif" font-size="11" font-weight="700" letter-spacing="1.2" fill="#8B9BAC">RECORDINGS STARTED</text>
  <text x="450" y="94" text-anchor="middle" font-family="Archivo, 'Segoe UI', Arial, sans-serif" font-size="32" font-weight="800" fill="#F3F5F7">${average}</text>
  <text x="450" y="120" text-anchor="middle" font-family="'Segoe UI', Arial, sans-serif" font-size="11" font-weight="700" letter-spacing="1.2" fill="#8B9BAC">AVERAGE LENGTH</text>
  <text x="738" y="94" text-anchor="middle" font-family="Archivo, 'Segoe UI', Arial, sans-serif" font-size="32" font-weight="800" fill="#F3F5F7">${recorded}</text>
  <text x="738" y="120" text-anchor="middle" font-family="'Segoe UI', Arial, sans-serif" font-size="11" font-weight="700" letter-spacing="1.2" fill="#8B9BAC">DATA RECORDED</text>
  <text x="24" y="148" font-family="'Segoe UI', Arial, sans-serif" font-size="10.5" fill="#6E8093">Anonymous totals from the desktop app. No recordings, URLs or IP addresses are stored.</text>
  <text x="876" y="148" text-anchor="end" font-family="'Segoe UI', Arial, sans-serif" font-size="10.5" fill="#6E8093">Updated ${updated}</text>
</svg>`;
}
