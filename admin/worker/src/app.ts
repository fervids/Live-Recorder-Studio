// Live Recorder Studio telemetry Worker.
//
// Public:    POST /api/telemetry            (desktop clients, rate limited)
//            POST /api/telemetry/forget     (installation erasure request)
//            GET  /api/health
// Admin:     POST /api/admin/login|logout   (ADMIN_TOKEN secret -> HMAC cookie)
//            GET  /api/admin/{me,overview,versions,activity,recording,
//                              errors,feed,installations,health}

import {
  ADMIN_HEADER,
  authenticate,
  clearCookieHeader,
  sessionCookieHeader,
  signSession,
  tokenMatches,
} from "./auth";
import {
  INSTALL_LIMIT_PER_WINDOW,
  INSTALL_WINDOW_S,
  IP_LIMIT_PER_WINDOW,
  IP_WINDOW_S,
  LOGIN_LIMIT_PER_WINDOW,
  LOGIN_WINDOW_S,
  clientCountry,
  clientIp,
  hashKey,
  normalizeClientIp,
  retryAfterSeconds,
  windowStart,
} from "./ratelimit";
import { D1Store } from "./store";
import type { Env, Store, ValidEvent } from "./types";
import { MAX_BATCH_EVENTS, MAX_BODY_BYTES, isUuid, validateEvent } from "./validate";

export const EVENT_RETENTION_S = 90 * 86400;
const DAY_S = 86400;

export interface HandlerDeps {
  store?: Store;
  nowS?: () => number;
}

function jsonResponse(data: unknown, status = 200, extraHeaders: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json; charset=utf-8", ...extraHeaders },
  });
}

function errorResponse(message: string, status: number, extraHeaders: Record<string, string> = {}): Response {
  return jsonResponse({ error: message }, status, extraHeaders);
}

function allowedOrigins(env: Env): string[] {
  if (env.ADMIN_ORIGIN) return env.ADMIN_ORIGIN.split(",").map((s) => s.trim()).filter(Boolean);
  return ["http://localhost:5173", "http://127.0.0.1:5173"];
}

function corsHeaders(request: Request, env: Env): Record<string, string> {
  const origin = request.headers.get("Origin");
  if (!origin || !allowedOrigins(env).includes(origin)) return {};
  return {
    "Access-Control-Allow-Origin": origin,
    "Access-Control-Allow-Credentials": "true",
    "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
    "Access-Control-Allow-Headers": "Content-Type, Authorization, X-TLR-Admin",
    Vary: "Origin",
  };
}

async function readJsonBody(request: Request): Promise<{ value: unknown } | { error: Response }> {
  const text = await request.text();
  if (new TextEncoder().encode(text).length > MAX_BODY_BYTES) {
    return { error: errorResponse("request body too large", 413) };
  }
  try {
    return { value: JSON.parse(text) as unknown };
  } catch {
    return { error: errorResponse("request body must be valid JSON", 400) };
  }
}

function pepper(env: Env): string {
  return env.RATE_LIMIT_SALT || env.ADMIN_TOKEN || "unset-pepper";
}

async function checkIpRate(
  request: Request,
  env: Env,
  store: Store,
  nowS: number,
  amount: number,
): Promise<Response | null> {
  const hashed = await hashKey(clientIp(request), pepper(env));
  const start = windowStart(nowS, IP_WINDOW_S);
  const count = await store.rateHit(`ip:${hashed}`, start, amount);
  if (count > IP_LIMIT_PER_WINDOW) {
    return errorResponse("rate limit exceeded", 429, {
      "Retry-After": String(retryAfterSeconds(nowS, start, IP_WINDOW_S)),
    });
  }
  return null;
}

async function handleTelemetry(
  request: Request,
  env: Env,
  store: Store,
  nowS: number,
  headers: Record<string, string>,
): Promise<Response> {
  const contentType = request.headers.get("Content-Type") ?? "";
  if (contentType && !contentType.toLowerCase().includes("application/json")) {
    return errorResponse("Content-Type must be application/json", 400);
  }
  const body = await readJsonBody(request);
  if ("error" in body) return body.error;

  let rawEvents: unknown[] | null = null;
  const value = body.value;
  if (Array.isArray(value)) rawEvents = value;
  else if (typeof value === "object" && value !== null && Array.isArray((value as { events?: unknown }).events)) {
    rawEvents = (value as { events: unknown[] }).events;
  } else if (typeof value === "object" && value !== null && "type" in value) {
    rawEvents = [value];
  }
  if (!rawEvents) return errorResponse("expected {events: [...]}", 400);
  if (rawEvents.length > MAX_BATCH_EVENTS) return errorResponse("batch too large", 413);
  if (rawEvents.length === 0) return errorResponse("events must not be empty", 400);

  const valid: ValidEvent[] = [];
  const rejected: { index: number; error: string }[] = [];
  rawEvents.forEach((raw, index) => {
    const result = validateEvent(raw, nowS, nowS);
    if (result.ok) valid.push(result.event);
    else rejected.push({ index, error: result.error });
  });
  if (!valid.length) {
    return jsonResponse({ error: "no valid events", rejected }, 400, headers);
  }

  const ipLimited = await checkIpRate(request, env, store, nowS, valid.length);
  if (ipLimited) return ipLimited;

  const perInstall = new Map<string, number>();
  for (const event of valid) perInstall.set(event.install_id, (perInstall.get(event.install_id) ?? 0) + 1);
  const installWindow = windowStart(nowS, INSTALL_WINDOW_S);
  for (const [installId, amount] of perInstall) {
    const count = await store.rateHit(`i:${installId}`, installWindow, amount);
    if (count > INSTALL_LIMIT_PER_WINDOW) {
      return errorResponse("rate limit exceeded for this installation", 429, {
        "Retry-After": String(retryAfterSeconds(nowS, installWindow, INSTALL_WINDOW_S)),
      });
    }
  }

  // Last-seen public IP/country for the admin installations view. Derived
  // from this connection server-side (clients cannot send or spoof it
  // beyond their real egress address) and stored only on the installation
  // row — events/rate-limit rows never carry the raw address.
  const seenIp = normalizeClientIp(clientIp(request));
  const seenCountry = clientCountry(request);
  for (const event of valid) {
    event.client_ip = seenIp;
    event.ip_country = seenCountry;
  }

  const accepted = await store.ingest(valid);
  return jsonResponse(
    { ok: true, accepted, rejected_count: rejected.length, rejected: rejected.slice(0, 20) },
    200,
    headers,
  );
}

async function handleForget(
  request: Request,
  env: Env,
  store: Store,
  nowS: number,
  headers: Record<string, string>,
): Promise<Response> {
  const body = await readJsonBody(request);
  if ("error" in body) return body.error;
  const installId = (body.value as { install_id?: unknown } | null)?.install_id;
  if (!isUuid(installId)) return errorResponse("install_id must be a UUID", 400);
  const ipLimited = await checkIpRate(request, env, store, nowS, 1);
  if (ipLimited) return ipLimited;
  const found = await store.forgetInstall(installId.toLowerCase());
  return jsonResponse({ ok: true, found }, 200, headers);
}

type RequireResult = { via: "bearer" | "cookie" } | { response: Response };

async function requireAdmin(request: Request, env: Env, nowS: number): Promise<RequireResult> {
  if (!env.ADMIN_TOKEN) return { response: errorResponse("admin authentication is not configured", 503) };
  const via = await authenticate(request, env.ADMIN_TOKEN, nowS);
  if (!via) return { response: errorResponse("authentication required", 401) };
  return { via };
}

const RANGES = { "24h": DAY_S, "7d": 7 * DAY_S, "30d": 30 * DAY_S } as const;
type RangeName = keyof typeof RANGES;

function parseRange(url: URL): RangeName {
  const raw = url.searchParams.get("range");
  return raw === "24h" || raw === "30d" ? raw : "7d";
}

function parseLimit(url: URL, fallback: number, max: number): number {
  const parsed = Number.parseInt(url.searchParams.get("limit") ?? "", 10);
  if (!Number.isFinite(parsed)) return fallback;
  return Math.max(1, Math.min(max, parsed));
}

export async function handleRequest(request: Request, env: Env, deps: HandlerDeps = {}): Promise<Response> {
  const nowS = Math.floor(deps.nowS ? deps.nowS() : Date.now() / 1000);
  const url = new URL(request.url);
  const path = url.pathname.replace(/\/+$/, "") || "/";
  const cors = corsHeaders(request, env);

  if (request.method === "OPTIONS") {
    return new Response(null, { status: 204, headers: cors });
  }

  const store: Store | null =
    deps.store ?? (env.DB ? new D1Store(env.DB) : null);

  try {
    if (request.method === "GET" && path === "/") {
      return jsonResponse({ service: "live-recorder-studio-telemetry", ok: true }, 200, cors);
    }

    if (request.method === "GET" && path === "/api/health") {
      if (!store) return errorResponse("database not configured", 503);
      const dbOk = await store.ping();
      return jsonResponse({ ok: dbOk, time: nowS }, dbOk ? 200 : 503, cors);
    }

    if (request.method === "POST" && path === "/api/telemetry") {
      if (!store) return errorResponse("database not configured", 503);
      return await handleTelemetry(request, env, store, nowS, cors);
    }

    if (request.method === "POST" && path === "/api/telemetry/forget") {
      if (!store) return errorResponse("database not configured", 503);
      return await handleForget(request, env, store, nowS, cors);
    }

    if (request.method === "POST" && path === "/api/admin/login") {
      if (!env.ADMIN_TOKEN) return errorResponse("admin authentication is not configured", 503);
      if (!store) return errorResponse("database not configured", 503);
      // Login has its own tighter bucket (generic IP bucket is for telemetry).
      const hashed = await hashKey(clientIp(request), pepper(env));
      const start = windowStart(nowS, LOGIN_WINDOW_S);
      const attempts = await store.rateHit(`login:${hashed}`, start, 1);
      if (attempts > LOGIN_LIMIT_PER_WINDOW) {
        return errorResponse("too many login attempts", 429, {
          "Retry-After": String(retryAfterSeconds(nowS, start, LOGIN_WINDOW_S)),
        });
      }
      const body = await readJsonBody(request);
      if ("error" in body) return body.error;
      const token = (body.value as { token?: unknown } | null)?.token;
      if (typeof token !== "string" || !(await tokenMatches(token, env.ADMIN_TOKEN))) {
        return errorResponse("invalid credentials", 401);
      }
      const session = await signSession(env.ADMIN_TOKEN, nowS);
      return jsonResponse({ ok: true }, 200, { ...cors, "Set-Cookie": sessionCookieHeader(session) });
    }

    if (request.method === "POST" && path === "/api/admin/logout") {
      const auth = await requireAdmin(request, env, nowS);
      if ("response" in auth) return auth.response;
      if (auth.via === "cookie" && request.headers.get(ADMIN_HEADER) !== "1") {
        return errorResponse("missing admin request header", 403);
      }
      return jsonResponse({ ok: true }, 200, { ...cors, "Set-Cookie": clearCookieHeader() });
    }

    if (path.startsWith("/api/admin/")) {
      if (request.method !== "GET") return errorResponse("method not allowed", 405);
      const auth = await requireAdmin(request, env, nowS);
      if ("response" in auth) return auth.response;
      if (!store) return errorResponse("database not configured", 503);

      switch (path) {
        case "/api/admin/me":
          return jsonResponse({ authenticated: true, via: auth.via }, 200, cors);
        case "/api/admin/overview":
          return jsonResponse(await store.overview(nowS), 200, cors);
        case "/api/admin/versions": {
          const versions = await store.versions();
          const total = versions.reduce((sum, v) => sum + v.installs, 0);
          return jsonResponse({ versions, total_installs: total }, 200, cors);
        }
        case "/api/admin/activity": {
          const range = parseRange(url);
          const bucketSeconds = range === "24h" ? 3600 : DAY_S;
          const rangeSeconds = RANGES[range];
          const firstBucket = Math.floor((nowS - rangeSeconds) / bucketSeconds) * bucketSeconds;
          const rows = await store.series(firstBucket, bucketSeconds);
          const byBucket = new Map(rows.map((r) => [r.bucket, r]));
          const series = [];
          for (let b = firstBucket; b <= nowS; b += bucketSeconds) {
            series.push(
              byBucket.get(b) ?? {
                bucket: b, total: 0, active_installs: 0, recordings_started: 0,
                recordings_completed: 0, recordings_failed: 0, errors: 0, heartbeats: 0,
              },
            );
          }
          return jsonResponse({ range, bucket_seconds: bucketSeconds, series }, 200, cors);
        }
        case "/api/admin/recording": {
          const range = parseRange(url);
          return jsonResponse({ range, stats: await store.recordingStats(nowS - RANGES[range]) }, 200, cors);
        }
        case "/api/admin/errors": {
          const range = parseRange(url);
          return jsonResponse(
            { range, groups: await store.errorsGrouped(nowS - RANGES[range], 30) },
            200,
            cors,
          );
        }
        case "/api/admin/feed":
          return jsonResponse({ feed: await store.feed(parseLimit(url, 50, 200)) }, 200, cors);
        case "/api/admin/insights":
          return jsonResponse(await store.insights(nowS), 200, cors);
        case "/api/admin/installations": {
          const limit = parseLimit(url, 25, 100);
          const offsetRaw = Number.parseInt(url.searchParams.get("offset") ?? "", 10);
          const offset = Number.isFinite(offsetRaw) ? Math.max(0, offsetRaw) : 0;
          const { rows, total } = await store.installations(limit, offset);
          return jsonResponse({ installations: rows, total, limit, offset }, 200, cors);
        }
        case "/api/admin/health":
          return jsonResponse(await store.health(nowS), 200, cors);
        default:
          return errorResponse("not found", 404);
      }
    }

    return errorResponse("not found", 404);
  } catch {
    return errorResponse("internal error", 500);
  }
}

export async function pruneStore(store: Store, nowS: number): Promise<{ eventsDeleted: number; rateDeleted: number }> {
  return store.prune(nowS - EVENT_RETENTION_S, nowS - 2 * 3600);
}
