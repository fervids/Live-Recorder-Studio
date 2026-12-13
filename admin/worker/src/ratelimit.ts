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
 * Validate a connecting IP for storage on the installation row (admin-only
 * display). Returns the normalized address, or null for anything that is
 * not a well-formed IPv4/IPv6 literal — the raw header value is never
 * stored unchecked. Rate-limit buckets keep using the salted hash instead.
 */
export function normalizeClientIp(value: string | null | undefined): string | null {
  if (!value) return null;
  const ip = value.trim().toLowerCase();
  if (ip.length < 3 || ip.length > 45 || ip === "unknown") return null;
  const isV4 = (text: string): boolean =>
    /^\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(text) &&
    text.split(".").every((octet) => Number(octet) <= 255);
  if (isV4(ip)) return ip;
  if (!ip.includes(":")) return null;
  let body = ip;
  let v4TailLength = 0; // an embedded IPv4 tail counts as two groups
  const lastColon = ip.lastIndexOf(":");
  const tail = ip.slice(lastColon + 1);
  if (tail.includes(".")) {
    if (!isV4(tail)) return null;
    body = ip.slice(0, lastColon);
    v4TailLength = 2;
  }
  const compressed = body.includes("::");
  if (compressed && (body.match(/::/g) ?? []).length > 1) return null;
  const groups = body.split(":");
  if (!groups.every((group) => /^[0-9a-f]{0,4}$/.test(group))) return null;
  const groupCount = groups.filter((group) => group !== "").length + v4TailLength;
  if (compressed ? groupCount > 7 : groupCount !== 8) return null;
  return ip;
}

/** Two-letter country code Cloudflare reports for the connecting IP. */
export function clientCountry(request: Request): string | null {
  const fromHeader = request.headers.get("CF-IPCountry");
  if (fromHeader && /^[A-Z]{2}$/.test(fromHeader) && fromHeader !== "XX" && fromHeader !== "T1") {
    return fromHeader;
  }
  const cf = (request as Request & { cf?: { country?: unknown } }).cf;
  const fromCf = cf?.country;
  return typeof fromCf === "string" && /^[A-Z]{2}$/.test(fromCf) && fromCf !== "XX" && fromCf !== "T1"
    ? fromCf
    : null;
}
