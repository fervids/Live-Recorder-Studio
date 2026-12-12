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
