import { describe, expect, it } from "vitest";
import { handleRequest } from "../src/app";
import { MemoryStore } from "../src/memory";
import type { Env } from "../src/types";
import { validateEvent } from "../src/validate";

const NOW = 1_800_000_000;
const SECRET = "test-admin-secret-value";
const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const INSTALL_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const iso = (epoch: number) => new Date(epoch * 1000).toISOString();
let seq = 0;
const uuid = () => `00000000-0000-4000-8000-${String(++seq).padStart(12, "0")}`;

function setup() {
  const store = new MemoryStore();
  const env: Env = { ADMIN_TOKEN: SECRET, ADMIN_ORIGIN: "http://localhost:5173" };
  const deps = { store, nowS: () => NOW };
  return { store, env, deps };
}

const post = (path: string, body: unknown, headers: Record<string, string> = {}) =>
  new Request(`http://worker.test${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", "CF-Connecting-IP": "203.0.113.10", ...headers },
    body: JSON.stringify(body),
  });

const admin = (path: string, method = "GET", headers: Record<string, string> = {}) =>
  new Request(`http://worker.test${path}`, {
    method,
    headers: { Authorization: `Bearer ${SECRET}`, "X-TLR-Admin": "1", ...headers },
    body: method === "POST" ? "{}" : undefined,
  });

const snapshot = {
  cpu_model: "Ryzen 7 5800X",
  gpu_model: "RTX 3070",
  ram_total_gb: 32,
  os_version: "10.0.26100",
  locale_primary: "en",
};

function event(overrides: Record<string, unknown> = {}) {
  return {
    event_id: uuid(),
    install_id: INSTALL_A,
    session_id: uuid(),
    type: "heartbeat",
    ts: iso(NOW - 60),
    app_version: "8.2.9",
    os: "windows",
    arch: "x86_64",
    ...overrides,
  };
}

describe("deduplication and telemetry quality", () => {
  it("drops logically identical events that arrive with a fresh event_id", async () => {
    const { env, deps, store } = setup();
    const first = event({ type: "app_error", error_kind: "network", error_stage: "recording", error_detail: "winerror_2" });
    const duplicate = { ...first, event_id: uuid(), session_id: uuid() };
    const res = await handleRequest(post("/api/telemetry", { events: [first, duplicate] }), env, deps);
    const body = await res.json() as { accepted: number; duplicates_dropped: number };
    expect(body.accepted).toBe(1);
    expect(body.duplicates_dropped).toBe(1);
    expect(store.events).toHaveLength(1);
  });

  it("merges a regenerated install id for the same machine", async () => {
    const { env, deps, store } = setup();
    const first = event({ snapshot, ts: iso(NOW - 3600) });
    await handleRequest(post("/api/telemetry", { events: [first] }), env, deps);
    // Same public IP (default test IP) + same hardware snapshot, new install id.
    const second = event({ install_id: INSTALL_B, snapshot, ts: iso(NOW - 30), app_version: "8.3.0" });
    const res = await handleRequest(post("/api/telemetry", { events: [second] }), env, deps);
    const body = await res.json() as { accepted: number; installs_merged: number };
    expect(body.accepted).toBe(1);
    expect(body.installs_merged).toBe(1);
    expect([...store.installs.keys()]).toEqual([INSTALL_A]);
    expect(store.events.every((e) => e.install_id === INSTALL_A)).toBe(true);
    expect(store.installs.get(INSTALL_A)?.app_version).toBe("8.3.0");
  });

  it("merges the same machine across IPv4/IPv6 without gpu_model (Go client)", async () => {
    const { env, deps, store } = setup();
    const goSnapshot = {
      cpu_model: "13th Gen Intel Core i5-13450HX",
      ram_total_gb: 7.78,
      os_version: "10.0.26300",
      os_release: "windows11",
      locale_primary: "en",
      cpu_physical_cores: 16,
      cpu_logical_cores: 16,
    };
    await handleRequest(
      post(
        "/api/telemetry",
        { events: [event({ snapshot: goSnapshot, ts: iso(NOW - 3600) })] },
        { "CF-Connecting-IP": "180.195.17.220" },
      ),
      env,
      deps,
    );
    const res = await handleRequest(
      post(
        "/api/telemetry",
        { events: [event({ install_id: INSTALL_B, snapshot: goSnapshot, ts: iso(NOW - 30), app_version: "8.3.0" })] },
        { "CF-Connecting-IP": "2a09:bac5:4fcb:16d2::246:9a" },
      ),
      env,
      deps,
    );
    const body = await res.json() as { accepted: number; installs_merged: number };
    expect(body.accepted).toBe(1);
    expect(body.installs_merged).toBe(1);
    expect([...store.installs.keys()]).toEqual([INSTALL_A]);
    expect(store.events.every((e) => e.install_id === INSTALL_A)).toBe(true);
  });

  it("does not merge distinct machines that happen to share an IP", async () => {
    const { env, deps, store } = setup();
    await handleRequest(post("/api/telemetry", { events: [event({ snapshot })] }), env, deps);
    await handleRequest(post("/api/telemetry", { events: [
      event({ install_id: INSTALL_B, snapshot: { ...snapshot, cpu_model: "Intel i9-13900K" } }),
    ] }), env, deps);
    expect(store.installs.size).toBe(2);
  });

  it("groups the same error once regardless of stage or unclassified detail", async () => {
    const { env, deps } = setup();
    await handleRequest(post("/api/telemetry", { events: [
      event({ type: "app_error", error_kind: "network", error_stage: "app", error_detail: "unclassified" }),
      event({ type: "recording_failed", error_kind: "network", error_stage: "recording", ts: iso(NOW - 40) }),
      event({ type: "app_error", error_kind: "network", error_stage: "app", ts: iso(NOW - 20) }),
    ] }), env, deps);
    const res = await handleRequest(admin("/api/admin/errors?range=24h"), env, deps);
    const body = await res.json() as { groups: { error_kind: string; error_detail: string | null; count: number }[] };
    expect(body.groups).toHaveLength(1);
    expect(body.groups[0]).toMatchObject({ error_kind: "network", error_detail: null, count: 3 });
  });

  it("collapses consecutive duplicate events in the feed with an occurrence count", async () => {
    const { env, deps } = setup();
    await handleRequest(post("/api/telemetry", { events: [
      event({ type: "app_error", error_kind: "network", error_stage: "recording", error_detail: "timeout", ts: iso(NOW - 120) }),
      event({ type: "app_error", error_kind: "network", error_stage: "recording", error_detail: "timeout", ts: iso(NOW - 110) }),
      event({ type: "heartbeat", ts: iso(NOW - 100) }),
    ] }), env, deps);
    const res = await handleRequest(admin("/api/admin/feed?limit=30"), env, deps);
    const body = await res.json() as { feed: { event_type: string; occurrences: number }[] };
    expect(body.feed).toHaveLength(2);
    expect(body.feed.find((r) => r.event_type === "app_error")).toMatchObject({ occurrences: 2 });
    expect(body.feed.find((r) => r.event_type === "heartbeat")).toMatchObject({ occurrences: 1 });
  });

  it("reports honest health status instead of calling a small sample degraded", async () => {
    const { env, deps } = setup();
    const idle = await (await handleRequest(admin("/api/admin/health"), env, deps)).json() as { status: string };
    expect(idle.status).toBe("idle");

    await handleRequest(post("/api/telemetry", { events: [
      event({ type: "heartbeat" }),
      event({ type: "app_error", error_kind: "network", error_stage: "app", ts: iso(NOW - 30) }),
      event({ type: "heartbeat", ts: iso(NOW - 20) }),
      event({ type: "heartbeat", ts: iso(NOW - 10) }),
    ] }), env, deps);
    const small = await (await handleRequest(admin("/api/admin/health"), env, deps)).json() as { status: string };
    expect(small.status).toBe("healthy");

    const many = Array.from({ length: 12 }, (_, i) =>
      event({ type: i < 10 ? "app_error" : "heartbeat", error_kind: i < 10 ? "network" : undefined,
        error_stage: i < 10 ? "app" : undefined, ts: iso(NOW - 600 + i * 10) }));
    await handleRequest(post("/api/telemetry", { events: many }), env, deps);
    const elevated = await (await handleRequest(admin("/api/admin/health"), env, deps)).json() as { status: string; status_reason: string };
    expect(elevated.status).toBe("client_errors");
    expect(elevated.status_reason).toContain("client errors");
  });

  it("exposes an authenticated cleanup endpoint", async () => {
    const { env, deps } = setup();
    const forbidden = await handleRequest(post("/api/admin/dedupe", {}), env, deps);
    expect(forbidden.status).toBe(401);
    const ok = await handleRequest(admin("/api/admin/dedupe", "POST"), env, deps);
    expect(ok.status).toBe(200);
    expect(await ok.json()).toMatchObject({ events_removed: 0, installs_merged: 0 });
  });

  it("normalizes the unclassified detail slug to null", () => {
    const res = validateEvent(event({ type: "app_error", error_kind: "network", error_detail: "unclassified" }), NOW, NOW);
    expect(res.ok).toBe(true);
    if (res.ok) expect(res.event.error_detail).toBeNull();
  });
});
