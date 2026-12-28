import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { handleRequest } from "../src/app";
import { ADMIN_CACHE_TTL_MS, AdminResponseCache } from "../src/cache";
import { MemoryStore } from "../src/memory";
import type { Env } from "../src/types";

const NOW = 1_800_000_000;
const SECRET = "test-admin-secret-value";
const ORIGIN = "http://localhost:5173";
const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";

function setup() {
  const store = new MemoryStore();
  const cache = new AdminResponseCache();
  const env: Env = { ADMIN_TOKEN: SECRET, ADMIN_ORIGIN: ORIGIN };
  const deps = { store, cache, nowS: () => NOW };
  return { store, cache, env, deps };
}

const adminGet = (path: string, headers: Record<string, string> = {}, token = SECRET) =>
  new Request(`http://worker.test${path}`, {
    headers: { Authorization: `Bearer ${token}`, Origin: ORIGIN, ...headers },
  });

const post = (path: string, body: unknown, headers: Record<string, string> = {}) =>
  new Request(`http://worker.test${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Origin: ORIGIN, ...headers },
    body: JSON.stringify(body),
  });

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(NOW * 1000);
});

afterEach(() => {
  vi.useRealTimers();
});

describe("admin GET response cache", () => {
  it("reuses a cached GET until the TTL expires", async () => {
    const { store, env, deps } = setup();
    const spy = vi.spyOn(store, "overview");

    const first = await handleRequest(adminGet("/api/admin/overview"), env, deps);
    expect(first.status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(first.headers.get("Access-Control-Allow-Origin")).toBe(ORIGIN);
    expect(first.headers.get("Access-Control-Allow-Credentials")).toBe("true");
    const firstBody = await first.text();

    const second = await handleRequest(adminGet("/api/admin/overview"), env, deps);
    expect(second.status).toBe(200);
    expect(await second.text()).toBe(firstBody);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(second.headers.get("Access-Control-Allow-Origin")).toBe(ORIGIN);
    expect(second.headers.get("Access-Control-Allow-Credentials")).toBe("true");

    vi.setSystemTime(NOW * 1000 + ADMIN_CACHE_TTL_MS + 1);
    const third = await handleRequest(adminGet("/api/admin/overview"), env, deps);
    expect(third.status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(2);
    expect(await third.text()).toBe(firstBody);
  });

  it("clears the cache on an admin mutation", async () => {
    const { store, env, deps } = setup();
    const spy = vi.spyOn(store, "overview");

    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(1);

    const mutation = await handleRequest(
      post("/api/admin/dedupe", {}, { Authorization: `Bearer ${SECRET}`, "X-TLR-Admin": "1" }),
      env,
      deps,
    );
    expect(mutation.status).toBe(200);

    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(2);
  });

  it("clears the cache on feedback and forget, but not on telemetry ingestion", async () => {
    const { store, env, deps } = setup();
    const spy = vi.spyOn(store, "overview");

    const event = {
      event_id: "00000000-0000-4000-8000-000000000001",
      install_id: INSTALL_A,
      session_id: "00000000-0000-4000-8000-000000000002",
      type: "heartbeat",
      ts: new Date((NOW - 60) * 1000).toISOString(),
      app_version: "8.2.9",
      os: "windows",
    };

    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect((await handleRequest(post("/api/telemetry", { events: [event] }), env, deps)).status).toBe(200);
    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(1);

    const feedback = await handleRequest(
      post("/api/telemetry/feedback", { install_id: INSTALL_A, category: "bug", message: "Cache check" }),
      env,
      deps,
    );
    expect(feedback.status).toBe(200);
    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(2);

    const forget = await handleRequest(post("/api/telemetry/forget", { install_id: INSTALL_A }), env, deps);
    expect(forget.status).toBe(200);
    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(3);
  });

  it("checks authentication before serving a cached response", async () => {
    const { store, env, deps } = setup();
    const spy = vi.spyOn(store, "overview");

    expect((await handleRequest(adminGet("/api/admin/overview"), env, deps)).status).toBe(200);
    expect(spy).toHaveBeenCalledTimes(1);

    const anon = await handleRequest(
      new Request("http://worker.test/api/admin/overview", { headers: { Origin: ORIGIN } }),
      env,
      deps,
    );
    expect(anon.status).toBe(401);
    expect(anon.headers.get("Access-Control-Allow-Origin")).toBe(ORIGIN);
    expect(spy).toHaveBeenCalledTimes(1);

    const wrong = await handleRequest(adminGet("/api/admin/overview", {}, "wrong-token"), env, deps);
    expect(wrong.status).toBe(401);
    expect(spy).toHaveBeenCalledTimes(1);
  });

  it("never caches /api/admin/me", async () => {
    const { env, deps } = setup();

    const login = await handleRequest(post("/api/admin/login", { token: SECRET }), env, deps);
    expect(login.status).toBe(200);
    const cookieValue = (login.headers.get("Set-Cookie") ?? "").split(";")[0]!;

    const bearerFirst = await handleRequest(adminGet("/api/admin/me"), env, deps);
    expect(bearerFirst.status).toBe(200);
    expect(await bearerFirst.json()).toMatchObject({ authenticated: true, via: "bearer" });

    const cookieMe = await handleRequest(
      new Request("http://worker.test/api/admin/me", {
        headers: { Cookie: cookieValue, Origin: ORIGIN },
      }),
      env,
      deps,
    );
    expect(cookieMe.status).toBe(200);
    expect(await cookieMe.json()).toMatchObject({ authenticated: true, via: "cookie" });

    const bearerAgain = await handleRequest(adminGet("/api/admin/me"), env, deps);
    expect(await bearerAgain.json()).toMatchObject({ authenticated: true, via: "bearer" });
  });

  it("keys cached responses by path and query string", async () => {
    const { store, env, deps } = setup();
    const spy = vi.spyOn(store, "series");

    const day = await handleRequest(adminGet("/api/admin/activity?range=24h"), env, deps);
    const week = await handleRequest(adminGet("/api/admin/activity?range=7d"), env, deps);
    expect(day.status).toBe(200);
    expect(week.status).toBe(200);
    expect((await day.json() as { range: string }).range).toBe("24h");
    expect((await week.json() as { range: string }).range).toBe("7d");
    expect(spy).toHaveBeenCalledTimes(2);

    const dayHit = await handleRequest(adminGet("/api/admin/activity?range=24h"), env, deps);
    expect((await dayHit.json() as { range: string }).range).toBe("24h");
    expect(spy).toHaveBeenCalledTimes(2);
  });
});

describe("AdminResponseCache", () => {
  it("expires entries and evicts the oldest when full", () => {
    const cache = new AdminResponseCache();
    cache.set("a", 1, 1000);
    expect(cache.get("a", 1000 + ADMIN_CACHE_TTL_MS - 1)).toBe(1);
    expect(cache.get("a", 1000 + ADMIN_CACHE_TTL_MS)).toBeNull();

    for (let i = 0; i < 101; i++) cache.set(`k${i}`, i, 2000);
    expect(cache.get("k0", 2000)).toBeNull();
    expect(cache.get("k100", 2000)).toBe(100);
    cache.clear();
    expect(cache.get("k100", 2000)).toBeNull();
  });
});
