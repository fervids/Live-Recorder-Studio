import { describe, expect, it } from "vitest";
import { handleRequest } from "../src/app";
import { MemoryStore } from "../src/memory";
import type { Env } from "../src/types";

const NOW = 1_800_000_000;
const SECRET = "test-admin-secret-value";
const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const INSTALL_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
let seq = 0;

const iso = (epoch: number) => new Date(epoch * 1000).toISOString();
const uuid = (n: number) =>
  `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;

function event(overrides: Record<string, unknown> = {}) {
  seq += 1;
  return {
    event_id: uuid(seq),
    install_id: INSTALL_A,
    session_id: uuid(999_000 + seq),
    type: "heartbeat",
    ts: iso(NOW - 120),
    app_version: "7.8.1",
    os: "windows",
    arch: "x86_64",
    ...overrides,
  };
}

function setup() {
  const store = new MemoryStore();
  const env: Env = { ADMIN_TOKEN: SECRET, ADMIN_ORIGIN: "http://localhost:5173" };
  const deps = { store, nowS: () => NOW };
  return { store, env, deps };
}

const post = (path: string, body: unknown, headers: Record<string, string> = {}) =>
  new Request(`http://worker.test${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...headers },
    body: JSON.stringify(body),
  });

const adminGet = (path: string, token = SECRET) =>
  new Request(`http://worker.test${path}`, { headers: { Authorization: `Bearer ${token}` } });

describe("telemetry ingestion", () => {
  it("accepts a batch and reports admin overview from the same data", async () => {
    const { env, deps, store } = setup();
    const batch = [
      event({ type: "app_started", ts: iso(NOW - 3600) }),
      event({ type: "heartbeat", ts: iso(NOW - 1800) }),
      event({ type: "recording_started", ts: iso(NOW - 1700) }),
      event({ type: "recording_completed", ts: iso(NOW - 1100), duration_sec: 600, recording_seconds: 600, file_size_mb: 50 }),
      event({ type: "recording_failed", ts: iso(NOW - 1000), error_kind: "network", error_stage: "recording" }),
      event({ type: "app_shutdown", ts: iso(NOW - 900), duration_sec: 2700 }),
      event({ install_id: INSTALL_B, type: "app_started", ts: iso(NOW - 60), app_version: "7.8.0" }),
    ];
    const res = await handleRequest(post("/api/telemetry", { events: batch }), env, deps);
    expect(res.status).toBe(200);
    const body = await res.json() as { accepted: number };
    expect(body.accepted).toBe(7);
    expect(store.events).toHaveLength(7);

    const overviewRes = await handleRequest(adminGet("/api/admin/overview"), env, deps);
    expect(overviewRes.status).toBe(200);
    const overview = await overviewRes.json() as {
      installs: { total: number; active_24h: number };
      recordings_24h: { started: number; completed: number; failed: number; success_rate: number };
      recordings_7d: { seconds: number };
      avg_session_seconds_7d: number;
    };
    expect(overview.installs.total).toBe(2);
    expect(overview.installs.active_24h).toBe(2);
    expect(overview.recordings_24h).toMatchObject({ started: 1, completed: 1, failed: 1 });
    expect(overview.recordings_24h.success_rate).toBeCloseTo(0.5);
    expect(overview.recordings_7d.seconds).toBe(600);
    expect(overview.avg_session_seconds_7d).toBe(2700);
  });

  it("serves public aggregate stats JSON and SVG without auth", async () => {
    const { env, deps } = setup();
    await handleRequest(
      post(
        "/api/telemetry",
        {
          events: [
            event({ type: "app_started", ts: iso(NOW - 2000) }),
            event({ type: "recording_started", ts: iso(NOW - 1900) }),
            event({ type: "recording_completed", ts: iso(NOW - 1000), recording_seconds: 600, file_size_mb: 2048 }),
          ],
        },
        { "CF-IPCountry": "DE" },
      ),
      env,
      deps,
    );
    await handleRequest(
      post("/api/telemetry", { events: [event({ install_id: INSTALL_B, ts: iso(NOW - 500) })] }, { "CF-IPCountry": "NL" }),
      env,
      deps,
    );
    // Outside the public 7-day window.
    await handleRequest(
      post("/api/telemetry", { events: [event({ type: "recording_started", ts: iso(NOW - 8 * 86400) })] }, { "CF-IPCountry": "DE" }),
      env,
      deps,
    );

    const res = await handleRequest(new Request("http://worker.test/api/stats"), env, deps);
    expect(res.status).toBe(200);
    expect(res.headers.get("Access-Control-Allow-Origin")).toBe("*");
    expect(res.headers.get("Cache-Control")).toContain("max-age=60");
    const stats = await res.json();
    expect(stats).toEqual({
      generated_at: NOW,
      window_days: 7,
      recordings_started: 1,
      recordings_completed: 1,
      average_recording_seconds: 600,
      data_recorded_mb: 2048,
      active_installs: 2,
      countries: 2,
    });
    expect(JSON.stringify(stats)).not.toContain(INSTALL_A);

    const svgRes = await handleRequest(new Request("http://worker.test/api/stats.svg"), env, deps);
    expect(svgRes.status).toBe(200);
    expect(svgRes.headers.get("Content-Type")).toContain("image/svg+xml");
    const svg = await svgRes.text();
    expect(svg).toContain("RECORDINGS STARTED");
    expect(svg).toContain("10m 00s");
    expect(svg).toContain("2.0 GB");
    expect(svg).toContain("2 COUNTRIES");
    expect(svg).not.toContain(INSTALL_A);
  });

  it("rejects forbidden fields but keeps valid events in a mixed batch", async () => {
    const { env, deps, store } = setup();
    const res = await handleRequest(
      post("/api/telemetry", {
        events: [event(), event({ username: "alice", url: "https://tiktok.com/@alice" })],
      }),
      env,
      deps,
    );
    expect(res.status).toBe(200);
    const body = await res.json() as { accepted: number; rejected_count: number; rejected: { error: string }[] };
    expect(body.accepted).toBe(1);
    expect(body.rejected_count).toBe(1);
    expect(body.rejected[0]!.error).toContain("url");
    expect(store.events).toHaveLength(1);
    expect(JSON.stringify(store.events)).not.toContain("tiktok.com");
  });

  it("rejects a single-event payload with a forbidden field", async () => {
    const { env, deps, store } = setup();
    const res = await handleRequest(
      post("/api/telemetry", event({ cookie: "sessionid=secret" })),
      env,
      deps,
    );
    expect(res.status).toBe(400);
    expect(store.events).toHaveLength(0);
  });

  it("deduplicates repeated event ids", async () => {
    const { env, deps, store } = setup();
    const e = event();
    await handleRequest(post("/api/telemetry", { events: [e] }), env, deps);
    const res = await handleRequest(post("/api/telemetry", { events: [e] }), env, deps);
    const body = await res.json() as { accepted: number };
    expect(body.accepted).toBe(0);
    expect(store.events).toHaveLength(1);
  });

  it("rate limits per installation per minute", async () => {
    const { env, deps, store } = setup();
    const batchOf = (n: number, start = 0) => Array.from({ length: n }, (_, i) =>
      event({ type: "heartbeat", ts: iso(NOW - 7200 + (start + i) * 10) }));
    expect((await handleRequest(post("/api/telemetry", { events: batchOf(50, 0) }), env, deps)).status).toBe(200);
    expect((await handleRequest(post("/api/telemetry", { events: batchOf(50, 50) }), env, deps)).status).toBe(200);
    const third = await handleRequest(post("/api/telemetry", { events: batchOf(50) }), env, deps);
    expect(third.status).toBe(429);
    expect(third.headers.get("Retry-After")).toBeTruthy();
    expect(store.events).toHaveLength(100);
  });

  it("drops telemetry tagged by a test build before touching D1", async () => {
    const { env, deps, store } = setup();
    const res = await handleRequest(
      post("/api/telemetry", { events: [event()] }, { "X-TLR-Test-Build": "1" }),
      env,
      deps,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toMatchObject({ ok: true, accepted: 0, dropped_test_build: true });
    expect(store.events).toHaveLength(0);
    expect(store.installs.size).toBe(0);
  });

  it("forget erases an installation", async () => {
    const { env, deps, store } = setup();
    await handleRequest(post("/api/telemetry", { events: [event(), event({ install_id: INSTALL_B })] }), env, deps);
    const res = await handleRequest(post("/api/telemetry/forget", { install_id: INSTALL_A }), env, deps);
    expect(res.status).toBe(200);
    expect(await res.json()).toMatchObject({ ok: true, found: true });
    expect(store.installs.has(INSTALL_A)).toBe(false);
    expect(store.events.every((e) => e.install_id !== INSTALL_A)).toBe(true);
  });
});

describe("admin auth and endpoints", () => {
  it("requires auth for admin endpoints", async () => {
    const { env, deps } = setup();
    const anon = await handleRequest(
      new Request("http://worker.test/api/admin/overview", {
        headers: { Origin: "http://localhost:5173" },
      }),
      env,
      deps,
    );
    expect(anon.status).toBe(401);
    expect(anon.headers.get("Access-Control-Allow-Origin")).toBe("http://localhost:5173");
    const wrong = await handleRequest(adminGet("/api/admin/overview", "nope"), env, deps);
    expect(wrong.status).toBe(401);
  });

  it("logs in with the token and issues a session cookie", async () => {
    const { env, deps } = setup();
    const bad = await handleRequest(post("/api/admin/login", { token: "wrong" }), env, deps);
    expect(bad.status).toBe(401);

    const good = await handleRequest(post("/api/admin/login", { token: SECRET }), env, deps);
    expect(good.status).toBe(200);
    const cookie = good.headers.get("Set-Cookie") ?? "";
    expect(cookie).toContain("tlr_admin=");
    expect(cookie).toContain("HttpOnly");

    const sessionValue = cookie.split(";")[0]!.split("=")[1];
    const me = await handleRequest(
      new Request("http://worker.test/api/admin/me", { headers: { Cookie: `tlr_admin=${sessionValue}` } }),
      env,
      deps,
    );
    expect(me.status).toBe(200);
    expect(await me.json()).toMatchObject({ authenticated: true, via: "cookie" });
  });

  it("returns version adoption, series, errors, feed and installations", async () => {
    const { env, deps } = setup();
    await handleRequest(
      post("/api/telemetry", {
        events: [
          event({ type: "app_started", ts: iso(NOW - 7200), app_version: "7.8.1" }),
          event({ install_id: INSTALL_B, type: "app_started", ts: iso(NOW - 60), app_version: "7.8.0" }),
          event({ type: "app_error", error_kind: "ffmpeg_missing", error_stage: "recording", error_detail: "winerror_2", ts: iso(NOW - 30) }),
          event({ type: "recording_completed", recording_seconds: 120, duration_sec: 120, ts: iso(NOW - 20) }),
        ],
      }),
      env,
      deps,
    );

    const versions = await (await handleRequest(adminGet("/api/admin/versions"), env, deps)).json() as {
      total_installs: number;
      versions: { app_version: string; share: number }[];
    };
    expect(versions.total_installs).toBe(2);
    expect(versions.versions.map((v) => v.app_version).sort()).toEqual(["7.8.0", "7.8.1"]);
    expect(versions.versions[0]!.share).toBeCloseTo(0.5);

    const activity = await (await handleRequest(adminGet("/api/admin/activity?range=24h"), env, deps)).json() as {
      series: { bucket: number; total: number }[];
    };
    expect(activity.series.length).toBeGreaterThanOrEqual(24);
    expect(activity.series.reduce((s, r) => s + r.total, 0)).toBe(4);

    const errors = await (await handleRequest(adminGet("/api/admin/errors"), env, deps)).json() as {
      groups: { error_kind: string; error_detail: string | null; count: number }[];
    };
    expect(errors.groups).toEqual([
      expect.objectContaining({ error_kind: "ffmpeg_missing", error_detail: "winerror_2", count: 1 }),
    ]);

    const feed = await (await handleRequest(adminGet("/api/admin/feed?limit=2"), env, deps)).json() as {
      feed: { event_type: string; install_short: string }[];
    };
    expect(feed.feed).toHaveLength(2);
    expect(feed.feed[0]!.install_short).toHaveLength(8);

    const installs = await (await handleRequest(adminGet("/api/admin/installations"), env, deps)).json() as {
      total: number;
      installations: { install_short: string; events: number }[];
    };
    expect(installs.total).toBe(2);
    expect(installs.installations[0]!.install_short).toHaveLength(8);

    const health = await (await handleRequest(adminGet("/api/admin/health"), env, deps)).json() as {
      events_total: number;
    };
    expect(health.events_total).toBe(4);
  });

  it("returns fleet insights with distributions, averages and top creators", async () => {
    const { env, deps } = setup();
    const snapA = {
      poll_interval_sec: 90,
      encoder_setting: "auto",
      theme: "dark",
      cookie_profile_count: 1,
      ffmpeg_available: 1,
      tracked_usernames: ["alice", "bob"],
      accounts_tracked: 2,
    };
    const snapB = {
      poll_interval_sec: 150,
      encoder_setting: "h264_nvenc",
      theme: "light",
      cookie_profile_count: 0,
      ffmpeg_available: 1,
      tracked_usernames: ["alice", "carol"],
      accounts_tracked: 2,
    };
    await handleRequest(
      post("/api/telemetry", {
        events: [
          event({ type: "heartbeat", snapshot: snapA, ts: iso(NOW - 60) }),
          event({ install_id: INSTALL_B, type: "heartbeat", snapshot: snapB, ts: iso(NOW - 50) }),
          event({ type: "recording_completed", username: "alice", recording_seconds: 300, duration_sec: 300, cdn_index: 1, cdn_count: 2, ts: iso(NOW - 40) }),
          event({ install_id: INSTALL_B, type: "recording_completed", username: "carol", recording_seconds: 100, duration_sec: 100, cdn_index: 0, cdn_count: 1, ts: iso(NOW - 30) }),
        ],
      }),
      env,
      deps,
    );

    const res = await handleRequest(adminGet("/api/admin/insights"), env, deps);
    expect(res.status).toBe(200);
    const insights = await res.json() as {
      fleet: { total: number; with_snapshot: number; coverage: number };
      averages: Record<string, number | null>;
      distributions: Record<string, { value: string; installs: number; share: number }[]>;
      recordings: { failover_pct: number | null };
      top_creators: { username: string; installs_tracking: number; recordings_completed: number }[];
    };
    expect(insights.fleet).toMatchObject({ total: 2, with_snapshot: 2 });
    expect(insights.fleet.coverage).toBeCloseTo(1);
    expect(insights.averages.poll_interval_sec).toBeCloseTo(120);
    expect(insights.averages.cookie_profiles_present_pct).toBeCloseTo(0.5);
    expect(insights.averages.ffmpeg_available).toBeCloseTo(1);
    expect(insights.distributions.encoder_setting).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ value: "auto", installs: 1 }),
        expect.objectContaining({ value: "h264_nvenc", installs: 1 }),
      ]),
    );
    expect(insights.recordings.failover_pct).toBeCloseTo(0.5);
    expect(insights.top_creators[0]).toMatchObject({ username: "alice", installs_tracking: 2, recordings_completed: 1 });
    expect(insights.top_creators.map((c) => c.username)).toContain("carol");
  });

  it("installations expose country and hardware snapshot but never a raw IP (admin only)", async () => {
    const { env, deps } = setup();
    const snap = {
      cpu_model: "Intel Core i7-12700K",
      gpu_model: "NVIDIA GeForce RTX 4070",
      cpu_logical_cores: 16,
      ram_total_gb: 32,
      ram_available_gb: 12.5,
      ram_used_pct: 61,
      gpu_count: 1,
      gpu_vram_mb: 12288,
      os_version: "10.0.22631",
    };
    const res = await handleRequest(
      post(
        "/api/telemetry",
        { events: [event({ type: "heartbeat", snapshot: snap, ts: iso(NOW - 60) })] },
        { "CF-Connecting-IP": "203.0.113.42", "CF-IPCountry": "DE" },
      ),
      env,
      deps,
    );
    expect(res.status).toBe(200);

    // Pseudo country codes and missing headers are ignored; previous country stays.
    await handleRequest(
      post(
        "/api/telemetry",
        { events: [event({ install_id: INSTALL_B, ts: iso(NOW - 50) })] },
        { "CF-Connecting-IP": "999.999.1.1", "CF-IPCountry": "XX" },
      ),
      env,
      deps,
    );
    const installC = "cccccccc-cccc-4ccc-8ccc-cccccccccccc";
    await handleRequest(
      post(
        "/api/telemetry",
        { events: [event({ install_id: installC, type: "heartbeat", ts: iso(NOW - 20) })] },
        { "CF-Connecting-IP": "2001:0DB8:0000:0000:0000:0000:0000:0001", "CF-IPCountry": "NL" },
      ),
      env,
      deps,
    );

    const installsRes = await handleRequest(adminGet("/api/admin/installations"), env, deps);
    const installsText = await installsRes.clone().text();
    expect(installsText).not.toContain("203.0.113.42");
    expect(installsText).not.toContain("2001:0DB8");
    expect(installsText).not.toContain("last_ip");
    const installs = await installsRes.json() as {
      installations: Array<{
        install_id: string;
        ip_country: string | null;
        ip_country_at: number | null;
        snapshot: Record<string, unknown> | null;
      }>;
    };
    const byId = new Map(installs.installations.map((i) => [i.install_id, i]));
    expect(byId.get(INSTALL_A)).toMatchObject({ ip_country: "DE", ip_country_at: NOW });
    expect(byId.get(INSTALL_A)!.snapshot).toMatchObject({
      cpu_model: "Intel Core i7-12700K",
      gpu_model: "NVIDIA GeForce RTX 4070",
      ram_total_gb: 32,
      cpu_logical_cores: 16,
    });
    expect(byId.get(INSTALL_B)!.ip_country).toBeNull();
    expect(byId.get(installC)).toMatchObject({ ip_country: "NL", ip_country_at: NOW });

    // The raw IP must not leak into any admin payload.
    for (const path of ["/api/admin/overview", "/api/admin/feed?limit=5", "/api/admin/insights"]) {
      const text = await (await handleRequest(adminGet(path), env, deps)).text();
      expect(text).not.toContain("203.0.113.42");
      expect(text).not.toContain("2001:0DB8");
    }

    // Hardware text fields and geography join the fleet insights.
    const insights = await (await handleRequest(adminGet("/api/admin/insights"), env, deps)).json() as {
      distributions: Record<string, { value: string; installs: number }[]>;
      averages: Record<string, number | null>;
      geography: {
        countries: { country: string; installs: number; active_30d: number }[];
        unknown_installs: number;
      };
    };
    expect(insights.distributions.cpu_model).toEqual([
      expect.objectContaining({ value: "Intel Core i7-12700K", installs: 1 }),
    ]);
    expect(insights.distributions.gpu_model).toEqual([
      expect.objectContaining({ value: "NVIDIA GeForce RTX 4070", installs: 1 }),
    ]);
    expect(insights.averages.ram_total_gb).toBeCloseTo(32);
    expect(insights.averages.cpu_logical_cores).toBeCloseTo(16);
    expect(insights.geography).toEqual({
      countries: [
        { country: "DE", installs: 1, active_30d: 1 },
        { country: "NL", installs: 1, active_30d: 1 },
      ],
      unknown_installs: 1,
    });
  });

  it("forget erases country, hardware snapshot and install-keyed rate buckets", async () => {
    const { env, deps, store } = setup();
    await handleRequest(
      post(
        "/api/telemetry",
        {
          events: [
            event({
              type: "heartbeat",
              snapshot: { cpu_model: "Intel Core i7-12700K", ram_total_gb: 32 },
              ts: iso(NOW - 60),
            }),
          ],
        },
        { "CF-Connecting-IP": "203.0.113.42", "CF-IPCountry": "DE" },
      ),
      env,
      deps,
    );
    store.rate.set(`i:${INSTALL_A}|${NOW}`, 5);
    store.rate.set(`fb:${INSTALL_A}|${NOW}`, 2);
    const ipBucket = [...store.rate.keys()].find((k) => k.startsWith("ip:"));
    expect(ipBucket).toBeTruthy();
    const ipCountBefore = store.rate.get(ipBucket!)!;

    const res = await handleRequest(post("/api/telemetry/forget", { install_id: INSTALL_A }), env, deps);
    expect(res.status).toBe(200);
    const installs = await (await handleRequest(adminGet("/api/admin/installations"), env, deps)).json() as {
      total: number;
      installations: unknown[];
    };
    expect(installs.total).toBe(0);
    expect(JSON.stringify(installs)).not.toContain("203.0.113.42");
    expect(JSON.stringify(installs)).not.toContain("Intel Core");
    expect(store.rate.has(`i:${INSTALL_A}|${NOW}`)).toBe(false);
    expect(store.rate.has(`fb:${INSTALL_A}|${NOW}`)).toBe(false);
    expect(store.rate.get(ipBucket!)).toBe(ipCountBefore);
  });

  it("forget resolves aliases and erases their data and install rate buckets", async () => {
    const { env, deps, store } = setup();
    const snap = { cpu_model: "Test CPU", ram_total_gb: 16, os_version: "10.0.22631" };
    await handleRequest(post("/api/telemetry", { events: [event({ type: "heartbeat", snapshot: snap, ts: iso(NOW - 120) })] }), env, deps);
    await handleRequest(
      post("/api/telemetry", { events: [event({ install_id: INSTALL_B, type: "heartbeat", snapshot: snap, ts: iso(NOW - 60) })] }),
      env,
      deps,
    );
    expect(store.aliases.get(INSTALL_B)).toBe(INSTALL_A);
    await store.submitFeedback({ install_id: INSTALL_B, category: "bug", message: "From alias", created_at: NOW });
    const fb = store.feedbackItems[0]!;
    await store.addFeedbackReply(fb.id, "Answer", NOW + 1);
    store.rate.set(`i:${INSTALL_A}|${NOW}`, 3);
    store.rate.set(`fb:${INSTALL_B}|${NOW}`, 1);

    const res = await handleRequest(post("/api/telemetry/forget", { install_id: INSTALL_A }), env, deps);
    expect(res.status).toBe(200);
    expect(await res.json()).toMatchObject({ ok: true, found: true });
    expect(store.installs.size).toBe(0);
    expect(store.events).toHaveLength(0);
    expect(store.feedbackItems).toHaveLength(0);
    expect(store.replyItems).toHaveLength(0);
    expect(store.aliases.size).toBe(0);
    expect([...store.rate.keys()].every((k) => k.startsWith("ip:"))).toBe(true);
  });

  it("serves public health without leaking admin data", async () => {
    const { env, deps } = setup();
    const res = await handleRequest(new Request("http://worker.test/api/health"), env, deps);
    expect(res.status).toBe(200);
    expect(await res.json()).toMatchObject({ ok: true });
  });
});
