// Live Recorder Studio telemetry Worker.
//
// Public:    POST /api/telemetry            (desktop clients, rate limited)
//            POST /api/telemetry/feedback   (redacted user feedback)
//            GET  /api/telemetry/replies    (answers for one install id)
//            POST /api/telemetry/forget     (installation erasure request)
//            GET  /api/health
// Admin:     POST /api/admin/login|logout   (ADMIN_TOKEN secret -> HMAC cookie)
//            POST /api/admin/feedback/:id/reply (answer one feedback item)
//            GET  /api/admin/{me,overview,versions,activity,recording,
//                              errors,feed,feedback,installations,health}

import { AdminResponseCache } from "./cache";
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
  ipRateBucket,
  retryAfterSeconds,
  windowStart,
} from "./ratelimit";
import { buildPublicStatsSvg } from "./publicstats";
import { createStore } from "./turso";
import type { Env, PublicStats, Store, ValidEvent } from "./types";
import { MAX_BATCH_EVENTS, MAX_BODY_BYTES, isUuid, validateEvent, validateFeedback, validateReplyBody } from "./validate";

export const EVENT_RETENTION_S = 90 * 86400;
const DAY_S = 86400;
const FEEDBACK_WINDOW_S = 3600;
const FEEDBACK_LIMIT_PER_INSTALL = 5;
const FEEDBACK_LIMIT_PER_IP = 20;

export interface HandlerDeps {
  store?: Store;
  nowS?: () => number;
  cache?: AdminResponseCache;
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
  const declared = Number(request.headers.get("Content-Length"));
  if (Number.isFinite(declared) && declared > MAX_BODY_BYTES) {
    return { error: errorResponse("request body too large", 413) };
  }
  const body = request.body;
  if (!body) return { error: errorResponse("request body must be valid JSON", 400) };
  const reader = body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      total += value.byteLength;
      if (total > MAX_BODY_BYTES) {
        await reader.cancel().catch(() => {});
        return { error: errorResponse("request body too large", 413) };
      }
      chunks.push(value);
    }
  } catch {
    await reader.cancel().catch(() => {});
    return { error: errorResponse("could not read request body", 400) };
  }
  const bytes = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  const text = new TextDecoder("utf-8").decode(bytes);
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
  const start = windowStart(nowS, IP_WINDOW_S);
  const bucket = await ipRateBucket("telemetry", start, request, pepper(env));
  const count = await store.rateHit(bucket, start, amount);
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
  // Last line of defense: a test build that somehow bypasses the client-side
  // block is discarded here before touching D1 or rate-limit counters.
  if (request.headers.get("X-TLR-Test-Build") === "1") {
    return jsonResponse({ ok: true, accepted: 0, dropped_test_build: true }, 200, headers);
  }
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

  // Country code derived server-side from this connection (clients cannot
  // send or spoof it); no raw IP is stored anywhere.
  const seenCountry = clientCountry(request);
  for (const event of valid) {
    event.ip_country = seenCountry;
  }

  const result = await store.ingest(valid);
  return jsonResponse(
    {
      ok: true,
      accepted: result.accepted,
      duplicates_dropped: result.duplicates,
      installs_merged: result.installs_merged,
      rejected_count: rejected.length,
      rejected: rejected.slice(0, 20),
    },
    200,
    headers,
  );
}

async function handleFeedback(
  request: Request,
  env: Env,
  store: Store,
  nowS: number,
  headers: Record<string, string>,
): Promise<Response> {
  // Same test-build defense as /api/telemetry: drop before rate counters or D1.
  if (request.headers.get("X-TLR-Test-Build") === "1") {
    return jsonResponse({ ok: true, dropped_test_build: true }, 200, headers);
  }
  const contentType = request.headers.get("Content-Type") ?? "";
  if (contentType && !contentType.toLowerCase().includes("application/json")) {
    return errorResponse("Content-Type must be application/json", 400);
  }
  const body = await readJsonBody(request);
  if ("error" in body) return body.error;
  const result = validateFeedback(body.value, nowS);
  if (!result.ok) return errorResponse(result.error, 400);

  // Feedback gets its own tighter buckets so a flood cannot fill the telemetry
  // IP bucket or write unlimited rows. Raw IPs are never stored, only hashes.
  const start = windowStart(nowS, FEEDBACK_WINDOW_S);
  const retryAfter = String(retryAfterSeconds(nowS, start, FEEDBACK_WINDOW_S));
  const installCount = await store.rateHit(`fb:${result.feedback.install_id}`, start, 1);
  if (installCount > FEEDBACK_LIMIT_PER_INSTALL) {
    return errorResponse("rate limit exceeded for this installation", 429, { "Retry-After": retryAfter });
  }
  const ipBucket = await ipRateBucket("feedback", start, request, pepper(env));
  const ipCount = await store.rateHit(ipBucket, start, 1);
  if (ipCount > FEEDBACK_LIMIT_PER_IP) {
    return errorResponse("rate limit exceeded", 429, { "Retry-After": retryAfter });
  }
  const ipLimited = await checkIpRate(request, env, store, nowS, 1);
  if (ipLimited) return ipLimited;

  await store.submitFeedback(result.feedback);
  return jsonResponse({ ok: true }, 200, headers);
}

async function handleReplies(
  request: Request,
  env: Env,
  store: Store | null,
  nowS: number,
  headers: Record<string, string>,
): Promise<Response> {
  // Test builds have no install id and must not consume rate counters.
  if (request.headers.get("X-TLR-Test-Build") === "1") {
    return jsonResponse({ replies: [] }, 200, headers);
  }
  const installId = new URL(request.url).searchParams.get("install_id");
  if (!isUuid(installId)) return errorResponse("install_id must be a UUID", 400);
  if (!store) return errorResponse("database not configured", 503);
  const ipLimited = await checkIpRate(request, env, store, nowS, 1);
  if (ipLimited) return ipLimited;
  // The random install UUID is the only capability needed to read replies.
  return jsonResponse({ replies: await store.repliesForInstall(installId.toLowerCase()) }, 200, headers);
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

async function handleRequestInner(request: Request, env: Env, deps: HandlerDeps = {}): Promise<Response> {
  const nowS = Math.floor(deps.nowS ? deps.nowS() : Date.now() / 1000);
  const url = new URL(request.url);
  const path = url.pathname.replace(/\/+$/, "") || "/";
  const cors = corsHeaders(request, env);

  if (request.method === "OPTIONS") {
    return new Response(null, { status: 204, headers: cors });
  }

  const store: Store | null = deps.store ?? createStore(env);

  // Mutations invalidate cached admin reads. Regular telemetry ingestion is
  // intentionally excluded: it is high frequency, and the 60s TTL bounds
  // staleness without wiping the cache on every client heartbeat.
  if (
    request.method === "POST" &&
    (path === "/api/telemetry/feedback" ||
      path === "/api/telemetry/forget" ||
      path.startsWith("/api/admin/"))
  ) {
    deps.cache?.clear();
  }

  try {
    if (request.method === "GET" && path === "/") {
      return jsonResponse({ service: "live-recorder-studio-telemetry", ok: true }, 200, cors);
    }

    if (request.method === "GET" && path === "/api/health") {
      if (!store) return errorResponse("database not configured", 503);
      const dbOk = await store.ping();
      return jsonResponse({ ok: dbOk, time: nowS }, dbOk ? 200 : 503, cors);
    }

    if (request.method === "GET" && (path === "/api/stats" || path === "/api/stats.svg")) {
      if (!store) return errorResponse("database not configured", 503);
      let stats = deps.cache?.get("public:stats") as PublicStats | null | undefined;
      if (stats === null || stats === undefined) {
        stats = await store.publicStats(nowS);
        deps.cache?.set("public:stats", stats);
      }
      const publicHeaders = {
        "Access-Control-Allow-Origin": "*",
        "Cache-Control": "public, max-age=60, s-maxage=300",
      };
      if (path === "/api/stats") return jsonResponse(stats, 200, publicHeaders);
      return new Response(buildPublicStatsSvg(stats), {
        status: 200,
        headers: { "Content-Type": "image/svg+xml; charset=utf-8", ...publicHeaders },
      });
    }

    if (request.method === "POST" && path === "/api/telemetry") {
      if (!store) return errorResponse("database not configured", 503);
      return await handleTelemetry(request, env, store, nowS, cors);
    }

    if (request.method === "POST" && path === "/api/telemetry/feedback") {
      if (!store) return errorResponse("database not configured", 503);
      return await handleFeedback(request, env, store, nowS, cors);
    }

    if (request.method === "GET" && path === "/api/telemetry/replies") {
      return await handleReplies(request, env, store, nowS, cors);
    }

    if (request.method === "POST" && path === "/api/telemetry/forget") {
      if (!store) return errorResponse("database not configured", 503);
      return await handleForget(request, env, store, nowS, cors);
    }

    if (request.method === "POST" && path === "/api/admin/login") {
      if (!env.ADMIN_TOKEN) return errorResponse("admin authentication is not configured", 503);
      if (!store) return errorResponse("database not configured", 503);
      // Login has its own tighter bucket (generic IP bucket is for telemetry).
      const start = windowStart(nowS, LOGIN_WINDOW_S);
      const ipBucket = await ipRateBucket("login", start, request, pepper(env));
      const attempts = await store.rateHit(ipBucket, start, 1);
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

    if (request.method === "POST" && path === "/api/admin/dedupe") {
      const auth = await requireAdmin(request, env, nowS);
      if ("response" in auth) return auth.response;
      if (!store) return errorResponse("database not configured", 503);
      if (auth.via === "cookie" && request.headers.get(ADMIN_HEADER) !== "1") {
        return errorResponse("missing admin request header", 403);
      }
      return jsonResponse(await store.dedupeInstalls(), 200, cors);
    }

    if (request.method === "POST" && /^\/api\/admin\/feedback\/[0-9]+\/reply$/.test(path)) {
      const auth = await requireAdmin(request, env, nowS);
      if ("response" in auth) return auth.response;
      if (!store) return errorResponse("database not configured", 503);
      if (auth.via === "cookie" && request.headers.get(ADMIN_HEADER) !== "1") {
        return errorResponse("missing admin request header", 403);
      }
      const feedbackId = Number(path.split("/")[4]);
      const body = await readJsonBody(request);
      if ("error" in body) return body.error;
      const result = validateReplyBody(body.value);
      if (!result.ok) return errorResponse(result.error, 400);
      // install_id comes from the feedback row, never from the request body.
      const reply = await store.addFeedbackReply(feedbackId, result.message, nowS);
      if (!reply) return errorResponse("feedback not found", 404);
      return jsonResponse({ ok: true, reply }, 200, cors);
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

      // Never cache /me: it reflects how the caller authenticated.
      if (path === "/api/admin/me") {
        return jsonResponse({ authenticated: true, via: auth.via }, 200, cors);
      }

      const cacheKey = `${path}${url.search}`;
      const hit = deps.cache?.get(cacheKey);
      if (hit !== null && hit !== undefined) {
        return jsonResponse(hit, 200, cors);
      }

      let payload: unknown;
      switch (path) {
        case "/api/admin/overview":
          payload = await store.overview(nowS);
          break;
        case "/api/admin/versions": {
          const versions = await store.versions();
          const total = versions.reduce((sum, v) => sum + v.installs, 0);
          payload = { versions, total_installs: total };
          break;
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
          payload = { range, bucket_seconds: bucketSeconds, series };
          break;
        }
        case "/api/admin/recording": {
          const range = parseRange(url);
          payload = { range, stats: await store.recordingStats(nowS - RANGES[range]) };
          break;
        }
        case "/api/admin/errors": {
          const range = parseRange(url);
          payload = { range, groups: await store.errorsGrouped(nowS - RANGES[range], 30) };
          break;
        }
        case "/api/admin/feed":
          payload = { feed: await store.feed(parseLimit(url, 50, 200)) };
          break;
        case "/api/admin/feedback":
          payload = { feedback: await store.feedback(parseLimit(url, 50, 100)) };
          break;
        case "/api/admin/insights":
          payload = await store.insights(nowS);
          break;
        case "/api/admin/installations": {
          const limit = parseLimit(url, 25, 100);
          const offsetRaw = Number.parseInt(url.searchParams.get("offset") ?? "", 10);
          const offset = Number.isFinite(offsetRaw) ? Math.max(0, offsetRaw) : 0;
          const { rows, total } = await store.installations(limit, offset);
          payload = { installations: rows, total, limit, offset };
          break;
        }
        case "/api/admin/health":
          payload = await store.health(nowS);
          break;
        default:
          return errorResponse("not found", 404);
      }

      deps.cache?.set(cacheKey, payload);
      return jsonResponse(payload, 200, cors);
    }

    return errorResponse("not found", 404);
  } catch {
    return errorResponse("internal error", 500);
  }
}

// Every response, including 401/403/500 errors, needs CORS headers for the
// separate admin origin. Adding them here avoids missing one on an error path
// and turning a real "invalid credentials" into "could not reach the API".
export async function handleRequest(request: Request, env: Env, deps: HandlerDeps = {}): Promise<Response> {
  const response = await handleRequestInner(request, env, deps);
  const cors = corsHeaders(request, env);
  if (!Object.keys(cors).length) return response;
  const headers = new Headers(response.headers);
  for (const [key, value] of Object.entries(cors)) headers.set(key, value);
  return new Response(response.body, {
    status: response.status,
    statusText: response.statusText,
    headers,
  });
}

export async function pruneStore(
  store: Store,
  nowS: number,
): Promise<{ eventsDeleted: number; rateDeleted: number; feedbackDeleted: number; repliesDeleted: number }> {
  return store.prune(nowS - EVENT_RETENTION_S, nowS - 2 * 3600);
}
