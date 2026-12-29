// Fixed-window rate limiting on top of the Store counters.
//
// Limits are expressed in *events* per window. A healthy desktop install
// sends at most a handful of events per minute (heartbeat every 15 min), so
// these ceilings only ever trip on bugs or abuse. Revise them only with
// evidence from /api/admin/health.

export const INSTALL_WINDOW_S = 60;
export const INSTALL_LIMIT_PER_WINDOW = 120;
export const IP_WINDOW_S = 3600;
export const IP_LIMIT_PER_WINDOW = 3000;
export const LOGIN_WINDOW_S = 900;
export const LOGIN_LIMIT_PER_WINDOW = 10;

/** Officially assigned ISO 3166-1 alpha-2 codes (excludes XX/T1 and other pseudo codes). */
export const ISO_COUNTRY_CODES: ReadonlySet<string> = new Set(
  ("AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ " +
   "BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ " +
   "CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ " +
   "DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR " +
   "GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY " +
   "HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP " +
   "KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY " +
   "MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ " +
   "NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY " +
   "QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ " +
   "TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ " +
   "VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW").split(" "),
);

export function windowStart(nowS: number, windowSeconds: number): number {
  return Math.floor(nowS / windowSeconds) * windowSeconds;
}

export function retryAfterSeconds(nowS: number, windowStartS: number, windowSeconds: number): number {
  return Math.max(1, windowStartS + windowSeconds - Math.floor(nowS));
}

/** SHA-256 hex of `value + pepper`; used so raw IPs are never stored. */
export async function hashKey(value: string, pepper: string): Promise<string> {
  const data = new TextEncoder().encode(`${pepper}:${value}`);
  const digest = await crypto.subtle.digest("SHA-256", data as BufferSource);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("");
}

export function clientIp(request: Request): string {
  return (
    request.headers.get("CF-Connecting-IP") ??
    (request.headers.get("X-Forwarded-For") ?? "").split(",")[0]?.trim() ??
    "unknown"
  );
}

/**
 * Route- and window-scoped salted IP bucket. Including the route scope and
 * window start in the hash makes stored `rate_limits` keys unlinkable across
 * windows and routes while preserving per-window abuse limits.
 */
export async function ipRateBucket(
  scope: string,
  windowStartS: number,
  request: Request,
  pepper: string,
): Promise<string> {
  return `ip:${await hashKey(`${scope}:${windowStartS}:${clientIp(request)}`, pepper)}`;
}

/** ISO 3166-1 alpha-2 country code Cloudflare reports for the connecting IP. */
export function clientCountry(request: Request): string | null {
  const fromHeader = request.headers.get("CF-IPCountry");
  if (fromHeader && ISO_COUNTRY_CODES.has(fromHeader)) return fromHeader;
  const cf = (request as Request & { cf?: { country?: unknown } }).cf;
  const fromCf = cf?.country;
  return typeof fromCf === "string" && ISO_COUNTRY_CODES.has(fromCf) ? fromCf : null;
}
