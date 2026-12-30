import { useState } from "react";
import { countryInfo, countryName } from "../countries";
import { fmtInt } from "../format";
import type { CountryGeoRow } from "../types";
import { CountryLabel, EmptyState, ShowAll } from "../ui";
import { MAP_WIDTH, WORLD_OUTLINES, project } from "../worldMap";

const TOP = 8;

export function WorldInstallMap({ countries, unknownInstalls }: { countries: CountryGeoRow[]; unknownInstalls: number }) {
  const [selected, setSelected] = useState<string | null>(null);
  const [all, setAll] = useState(false);
  const known = countries.filter((c) => countryInfo(c.country)).sort((a, b) => b.active_30d - a.active_30d || b.installs - a.installs);
  const active = known.filter((c) => c.active_30d > 0);
  const maxActive = Math.max(1, ...active.map((c) => c.active_30d));
  const current = active.find((c) => c.country === selected) ?? null;

  if (!known.length) return <EmptyState title="No countries yet" hint="They appear once installs start reporting." />;
  return (
    <div className="grid items-start gap-x-10 gap-y-6 xl:grid-cols-[minmax(0,1fr)_300px]">
      <div>
        {/* Cropped to leave out Antarctica. */}
        <svg viewBox={`0 12 ${MAP_WIDTH} 400`} role="group" aria-label="World map of installs active in the last 30 days" className="block w-full">
          {WORLD_OUTLINES.map((d, i) => <path key={i} d={d} className="fill-line stroke-surface" strokeWidth="0.8" />)}
          {active.map((row) => {
            const info = countryInfo(row.country)!;
            const { x, y } = project(info.lon, info.lat);
            const radius = 5 + 13 * Math.sqrt(row.active_30d / maxActive);
            const on = selected === row.country;
            return (
              <g
                key={row.country}
                tabIndex={0}
                role="img"
                aria-label={`${countryName(row.country)}: ${fmtInt(row.active_30d)} active in 30 days, ${fmtInt(row.installs)} in total`}
                onPointerEnter={() => setSelected(row.country)}
                onPointerLeave={() => setSelected(null)}
                onFocus={() => setSelected(row.country)}
                onBlur={() => setSelected(null)}
                className="outline-none"
              >
                <circle cx={x} cy={y} r={Math.max(radius, 13)} fill="transparent" />
                <circle cx={x} cy={y} r={radius} className="fill-accent stroke-surface" fillOpacity={on ? 1 : 0.72} strokeWidth="2" />
                {on && <circle cx={x} cy={y} r={radius + 4} fill="none" className="stroke-ink" strokeWidth="2" />}
              </g>
            );
          })}
        </svg>
        <p className="mt-3 min-h-6 text-sm text-ink-muted">
          {current ? (
            <span className="text-ink">
              <b>{countryName(current.country)}</b>: {fmtInt(current.active_30d)} active in 30 days, {fmtInt(current.installs)} in total
            </span>
          ) : (
            <>Bigger dots mean more active installs. Only the country is stored, never an IP address.{unknownInstalls > 0 && ` ${fmtInt(unknownInstalls)} without a country.`}</>
          )}
        </p>
      </div>
      <div>
        <div className="flex justify-between pb-2 text-sm text-ink-muted"><span>Country</span><span>Active / total</span></div>
        <ol>
          {(all ? known : known.slice(0, TOP)).map((row) => (
            <li
              key={row.country}
              onPointerEnter={() => setSelected(row.country)}
              onPointerLeave={() => setSelected(null)}
              className={`-mx-2 flex items-center justify-between gap-3 rounded-md px-2 py-1.5 ${selected === row.country ? "bg-surface-2" : ""}`}
            >
              <CountryLabel code={row.country} />
              <span className="num shrink-0"><b>{fmtInt(row.active_30d)}</b> <span className="text-ink-muted">/ {fmtInt(row.installs)}</span></span>
            </li>
          ))}
        </ol>
        {known.length > TOP && <ShowAll open={all} count={known.length} noun="countries" onToggle={() => setAll(!all)} />}
      </div>
    </div>
  );
}
