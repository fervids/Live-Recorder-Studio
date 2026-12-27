import { describe, expect, it } from "vitest";
import { handleRequest } from "../src/app";
import { MemoryStore } from "../src/memory";
import type { Env, FeedbackItem } from "../src/types";

const NOW = 1_800_000_000;
const SECRET = "test-admin-secret-value";
const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const INSTALL_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";

const iso = (epoch: number) => new Date(epoch * 1000).toISOString();
const uuid = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;

function setup() {
  const store = new MemoryStore();
  const env: Env = { ADMIN_TOKEN: SECRET, ADMIN_ORIGIN: "http://localhost:5173" };
  const deps = { store, nowS: () => NOW };
  return { store, env, deps };
}

const postFeedback = (body: unknown, headers: Record<string, string> = {}) =>
  new Request("http://worker.test/api/telemetry/feedback", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "User-Agent": "LiveRecorderStudio-Telemetry/1",
      ...headers,
    },
    body: JSON.stringify(body),
  });

const feedbackBody = (overrides: Record<string, unknown> = {}) => ({
  install_id: INSTALL_A,
  category: "bug",
  message: "Recording stops after two minutes",
  ...overrides,
});

const adminGet = (path: string, token = SECRET) =>
  new Request(`http://worker.test${path}`, { headers: { Authorization: `Bearer ${token}` } });

describe("feedback ingestion", () => {
  it("accepts feedback and redacts URLs, emails, tokens and control characters", async () => {
    const { env, deps, store } = setup();
    const res = await handleRequest(
      postFeedback(feedbackBody({
        category: "idea",
        message: "Hi\u0007 see https://example.com/room/123 or write me@test.org key abcdef0123456789abcdef0123456789 \nthanks",
      })),
      env,
      deps,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ ok: true });

    const listRes = await handleRequest(adminGet("/api/admin/feedback"), env, deps);
    expect(listRes.status).toBe(200);
    const list = await listRes.json() as { feedback: FeedbackItem[] };
    expect(list.feedback).toHaveLength(1);
    const item = list.feedback[0]!;
    expect(item).toEqual({
      id: 1,
      install_short: INSTALL_A.slice(0, 8),
      category: "idea",
      message: "Hi see [redacted] or write [redacted] key [redacted] thanks",
      app_version: null,
      os: null,
      created_at: NOW,
      reply_count: 0,
      last_reply_at: null,
    });
    expect(store.feedbackItems[0]!.install_id).toBe(INSTALL_A);
    expect(JSON.stringify(list)).not.toContain("example.com");
    expect(JSON.stringify(list)).not.toContain("me@test.org");
    expect(JSON.stringify(list)).not.toContain("abcdef0123456789");
    expect(JSON.stringify(list)).not.toContain(INSTALL_A);
  });

  it("derives app_version and os from the installation row, never the request", async () => {
    const { env, deps } = setup();
    const spoofed = await handleRequest(
      postFeedback({
        install_id: INSTALL_A,
        category: "bug",
        message: "Version 7.8.1 fails to start",
        app_version: "9.9.9",
        os: "spoofed-os",
      }),
      env,
      deps,
    );
    expect(spoofed.status).toBe(400);

    // Ingest a real event first so the installation row carries the metadata.
    const eventRes = await handleRequest(
      new Request("http://worker.test/api/telemetry", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          events: [{
            event_id: uuid(1),
            install_id: INSTALL_A,
            type: "heartbeat",
            ts: iso(NOW - 60),
            app_version: "7.8.1",
            os: "windows",
          }],
        }),
      }),
      env,
      deps,
    );
    expect(eventRes.status).toBe(200);

    expect((await handleRequest(
      postFeedback({ install_id: INSTALL_A, category: "question", message: "How do I export?" }),
      env,
      deps,
    )).status).toBe(200);

    const after = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(after.feedback[0]).toMatchObject({
      app_version: "7.8.1",
      os: "windows",
      category: "question",
      message: "How do I export?",
    });
  });

  it("rejects invalid category, empty or too-long messages, bad UUIDs and extra fields", async () => {
    const { env, deps, store } = setup();
    const cases: unknown[] = [
      feedbackBody({ category: "complaint" }),
      feedbackBody({ category: 123 }),
      feedbackBody({ message: "   \u0000\u001f  " }),
      feedbackBody({ message: "x".repeat(1001) }),
      feedbackBody({ message: 42 }),
      feedbackBody({ install_id: "not-a-uuid" }),
      feedbackBody({ app_version: "9.9.9" }),
      feedbackBody({ os: "linux" }),
      null,
    ];
    for (const body of cases) {
      const res = await handleRequest(postFeedback(body), env, deps);
      expect(res.status).toBe(400);
      expect((await res.json() as { error: string }).error).toBeTruthy();
    }
    expect(store.feedbackItems).toHaveLength(0);
    expect(store.rate.size).toBe(0);
  });

  it("accepts a message at the 1000 char limit and never rejects because of a URL", async () => {
    const { env, deps } = setup();
    const res = await handleRequest(postFeedback(feedbackBody({ message: "x".repeat(1000) })), env, deps);
    expect(res.status).toBe(200);
    const longUrl = `Before https://example.com/${"a".repeat(1200)} after`;
    const urlRes = await handleRequest(postFeedback(feedbackBody({ message: longUrl })), env, deps);
    expect(urlRes.status).toBe(200);
    const list = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(list.feedback[0]!.message).toBe("Before [redacted] after");
    expect(list.feedback[1]!.message).toHaveLength(1000);
  });

  it("drops test builds with 200 and stores or counts nothing", async () => {
    const { env, deps, store } = setup();
    const res = await handleRequest(
      postFeedback(feedbackBody(), { "X-TLR-Test-Build": "1" }),
      env,
      deps,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ ok: true, dropped_test_build: true });
    expect(store.feedbackItems).toHaveLength(0);
    expect(store.rate.size).toBe(0);
  });

  it("rate limits to 5 submissions per install per hour", async () => {
    const { env, deps, store } = setup();
    for (let i = 0; i < 5; i++) {
      const res = await handleRequest(postFeedback(feedbackBody({ message: `Note ${i}` })), env, deps);
      expect(res.status).toBe(200);
    }
    const limited = await handleRequest(postFeedback(feedbackBody()), env, deps);
    expect(limited.status).toBe(429);
    expect(limited.headers.get("Retry-After")).toBeTruthy();
    expect((await limited.json() as { error: string }).error).toContain("rate limit");
    expect(store.feedbackItems).toHaveLength(5);
  });

  it("rate limits rotating install ids by hashed IP", async () => {
    const { env, deps, store } = setup();
    for (let i = 1; i <= 20; i++) {
      const res = await handleRequest(
        postFeedback(feedbackBody({ install_id: uuid(i), message: `Note ${i}` }), { "CF-Connecting-IP": "203.0.113.9" }),
        env,
        deps,
      );
      expect(res.status).toBe(200);
    }
    const limited = await handleRequest(
      postFeedback(feedbackBody({ install_id: uuid(99) }), { "CF-Connecting-IP": "203.0.113.9" }),
      env,
      deps,
    );
    expect(limited.status).toBe(429);
    expect(limited.headers.get("Retry-After")).toBeTruthy();
    expect(store.feedbackItems).toHaveLength(20);
  });

  it("returns 503 when no database is configured", async () => {
    const res = await handleRequest(postFeedback(feedbackBody()), { ADMIN_TOKEN: SECRET }, { nowS: () => NOW });
    expect(res.status).toBe(503);
  });

  it("forgets feedback along with the installation", async () => {
    const { env, deps } = setup();
    await handleRequest(postFeedback(feedbackBody()), env, deps);
    await handleRequest(post("/api/telemetry/forget", { install_id: INSTALL_A }), env, deps);
    const list = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(list.feedback).toHaveLength(0);
  });
});

const post = (path: string, body: unknown) =>
  new Request(`http://worker.test${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });

describe("admin feedback endpoint", () => {
  it("requires admin authentication", async () => {
    const { env, deps } = setup();
    expect((await handleRequest(new Request("http://worker.test/api/admin/feedback"), env, deps)).status).toBe(401);
    expect((await handleRequest(adminGet("/api/admin/feedback", "wrong"), env, deps)).status).toBe(401);
  });

  it("returns newest first and respects limit with sensible bounds", async () => {
    const { env, deps } = setup();
    for (let i = 0; i < 4; i++) {
      const res = await handleRequest(
        postFeedback({ install_id: i % 2 ? INSTALL_B : INSTALL_A, category: "other", message: `Note ${i}` }),
        env,
        { ...deps, nowS: () => NOW - (4 - i) * 60 },
      );
      expect(res.status).toBe(200);
    }
    const all = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(all.feedback.map((f) => f.message)).toEqual(["Note 3", "Note 2", "Note 1", "Note 0"]);
    expect(all.feedback[0]!.install_short).toBe(INSTALL_B.slice(0, 8));

    const limited = await (await handleRequest(adminGet("/api/admin/feedback?limit=2"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(limited.feedback.map((f) => f.message)).toEqual(["Note 3", "Note 2"]);

    const clamped = await (await handleRequest(adminGet("/api/admin/feedback?limit=999"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(clamped.feedback).toHaveLength(4);
  });

  it("prunes feedback older than the retention window", async () => {
    const store = new MemoryStore();
    store.feedbackItems.push(
      { id: 1, install_id: INSTALL_A, install_short: INSTALL_A.slice(0, 8), category: "bug",
        message: "old", app_version: "8.2.9", os: "windows", created_at: NOW - 91 * 86400,
        reply_count: 0, last_reply_at: null },
      { id: 2, install_id: INSTALL_B, install_short: INSTALL_B.slice(0, 8), category: "idea",
        message: "new", app_version: "8.2.9", os: "windows", created_at: NOW - 3600,
        reply_count: 0, last_reply_at: null },
    );
    const result = await store.prune(NOW - 90 * 86400, NOW - 7200);
    expect(result.feedbackDeleted).toBe(1);
    expect(store.feedbackItems.map((f) => f.message)).toEqual(["new"]);
  });
});
