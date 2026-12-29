import { useState } from "react";
import { countryFlag, countryInfo, countryName } from "../countries";
import { fmtInt } from "../format";
import type { CountryGeoRow } from "../types";
import { MAP_HEIGHT, MAP_WIDTH, WORLD_OUTLINES, project } from "../worldMap";

export function WorldInstallMap({
  countries,
  unknownInstalls,
}: {
  countries: CountryGeoRow[];
  unknownInstalls: number;
}) {
  const [hovered, setHovered] = useState<string | null>(null);
  const known = countries.filter((c) => countryInfo(c.country));
  const active = known.filter((c) => c.active_30d > 0);
  const maxActive = Math.max(1, ...active.map((c) => c.active_30d));
  const selected = active.find((c) => c.country === hovered) ?? null;

  return (
    <div>
      <div className="relative overflow-hidden rounded-lg border border-line-soft bg-canvas">
        <svg
          viewBox={`0 0 ${MAP_WIDTH} ${MAP_HEIGHT}`}
          role="img"
          aria-label="World map of installations active in the last 30 days"
          className="block w-full"
        >
          <defs>
            <radialGradient id="install-blob">
              <stop offset="0%" stopColor="#5eead4" stopOpacity="0.75" />
              <stop offset="55%" stopColor="#5eead4" stopOpacity="0.28" />
              <stop offset="100%" stopColor="#5eead4" stopOpacity="0" />
            </radialGradient>
          </defs>
          {WORLD_OUTLINES.map((d, i) => (
            <path key={i} d={d} fill="#1c1c21" stroke="#303038" strokeWidth="0.6" />
          ))}
          {active.map((row) => {
            const info = countryInfo(row.country)!;
            const { x, y } = project(info.lon, info.lat);
            const radius = 5 + 22 * Math.sqrt(row.active_30d / maxActive);
            return (
              <g
                key={row.country}
                tabIndex={0}
                role="button"
                aria-label={`${countryName(row.country)}: ${fmtInt(row.active_30d)} active installs in 30 days, ${fmtInt(row.installs)} total`}
                onMouseEnter={() => setHovered(row.country)}
                onMouseLeave={() => setHovered(null)}
                onFocus={() => setHovered(row.country)}
                onBlur={() => setHovered(null)}
                className="cursor-pointer outline-none"
              >
                <circle cx={x} cy={y} r={radius} fill="url(#install-blob)" />
                <circle cx={x} cy={y} r={Math.min(2.5, radius * 0.25)} fill="#5eead4" opacity="0.9" />
              </g>
            );
          })}
        </svg>
        {selected && (
          <div className="pointer-events-none absolute left-3 top-3 flex items-center gap-2 rounded-md border border-line bg-surface/95 px-3 py-2 text-xs shadow-lg">
            <img src={countryFlag(selected.country)!} alt="" className="h-3 w-4 rounded-[2px] object-cover" />
            <span className="font-medium text-ink">{countryName(selected.country)}</span>
            <span className="num text-ink-muted">
              {fmtInt(selected.active_30d)} active (30d) · {fmtInt(selected.installs)} total
            </span>
          </div>
        )}
      </div>
      <p className="mt-2 text-[11px] text-ink-muted">
        Country derived server-side from Cloudflare's edge headers; no IP addresses are stored. Blob area scales with
        installs active in the last 30 days (square-root scale, minimum size visible).
        {unknownInstalls > 0 ? ` ${fmtInt(unknownInstalls)} install(s) have no country.` : ""}
      </p>
      <details className="mt-3">
        <summary className="cursor-pointer text-xs text-ink-soft">Country distribution ({known.length})</summary>
        <ul className="mt-2 grid gap-x-6 gap-y-1.5 sm:grid-cols-2 lg:grid-cols-3">
          {known.map((row) => (
            <li key={row.country} className="flex items-center justify-between gap-3 text-xs">
              <span className="flex min-w-0 items-center gap-2">
                <img src={countryFlag(row.country)!} alt="" className="h-3 w-4 shrink-0 rounded-[2px] object-cover" />
                <span className="truncate text-ink-soft" title={countryName(row.country)}>{countryName(row.country)}</span>
              </span>
              <span className="shrink-0 num text-ink-muted">
                {fmtInt(row.active_30d)} active · {fmtInt(row.installs)} total
              </span>
            </li>
          ))}
        </ul>
        {!known.length && <p className="mt-2 text-xs text-ink-muted">No country data yet.</p>}
      </details>
    </div>
  );
}
