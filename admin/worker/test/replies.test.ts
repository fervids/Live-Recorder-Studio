import { describe, expect, it } from "vitest";
import { handleRequest, pruneStore } from "../src/app";
import { MemoryStore } from "../src/memory";
import { ipRateBucket, IP_WINDOW_S, windowStart } from "../src/ratelimit";
import type { Env, FeedbackItem, ReplyItem } from "../src/types";

const NOW = 1_800_000_000;
const SECRET = "test-admin-secret-value";
const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const INSTALL_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";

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

const adminPost = (path: string, body: unknown, token = SECRET) =>
  post(path, body, { Authorization: `Bearer ${token}` });

const adminGet = (path: string, token = SECRET) =>
  new Request(`http://worker.test${path}`, { headers: { Authorization: `Bearer ${token}` } });

const getReplies = (installId: string, headers: Record<string, string> = {}) =>
  new Request(`http://worker.test/api/telemetry/replies?install_id=${installId}`, { headers });

async function submitFeedback(
  env: Env,
  deps: { store: MemoryStore; nowS: () => number },
  installId: string,
  message = "Question about exports",
  at = NOW,
) {
  const res = await handleRequest(
    post("/api/telemetry/feedback", { install_id: installId, category: "question", message }),
    env,
    { ...deps, nowS: () => at },
  );
  expect(res.status).toBe(200);
  const list = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
    feedback: FeedbackItem[];
  };
  return list.feedback.find((f) => f.message === message.replace(/[\u0000-\u001f\u007f-\u009f]/g, "").trim())!;
}

describe("admin reply creation", () => {
  it("creates a reply on a feedback item and reports reply stats", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    expect(feedback.reply_count).toBe(0);
    expect(feedback.last_reply_at).toBeNull();

    const res = await handleRequest(
      adminPost(`/api/admin/feedback/${feedback.id}/reply`, {
        message: "  See https://example.com/guide\u0007 for details  ",
      }),
      env,
      deps,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({
      ok: true,
      reply: { id: 1, feedback_id: feedback.id, message: "See https://example.com/guide for details", created_at: NOW },
    });
    expect(store.replyItems[0]!.install_id).toBe(INSTALL_A);

    const list = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(list.feedback[0]).toMatchObject({ reply_count: 1, last_reply_at: NOW });
  });

  it("uses the feedback row's install id, never one supplied in the body", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    const res = await handleRequest(
      adminPost(`/api/admin/feedback/${feedback.id}/reply`, {
        message: "Try the export menu",
        install_id: INSTALL_B,
      }),
      env,
      deps,
    );
    expect(res.status).toBe(400);
    expect((await res.json() as { error: string }).error).toBeTruthy();
    expect(store.replyItems).toHaveLength(0);

    const valid = await handleRequest(
      adminPost(`/api/admin/feedback/${feedback.id}/reply`, { message: "Try the export menu" }),
      env,
      deps,
    );
    expect(valid.status).toBe(200);
    expect(store.replyItems[0]!.install_id).toBe(INSTALL_A);
  });

  it("returns 404 when the feedback id does not exist", async () => {
    const { env, deps, store } = setup();
    const res = await handleRequest(
      adminPost("/api/admin/feedback/999/reply", { message: "Hello" }),
      env,
      deps,
    );
    expect(res.status).toBe(404);
    expect((await res.json() as { error: string }).error).toBeTruthy();
    expect(store.replyItems).toHaveLength(0);
  });

  it("rejects invalid messages and malformed bodies with 400", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    const path = `/api/admin/feedback/${feedback.id}/reply`;
    const cases: unknown[] = [
      {},
      { message: 42 },
      { message: null },
      { message: "" },
      { message: "  \u0000\u001f\t  " },
      { message: "x".repeat(1001) },
      { message: "hello", reply_count: 99 },
      null,
    ];
    for (const body of cases) {
      const res = await handleRequest(adminPost(path, body), env, deps);
      expect(res.status).toBe(400);
      expect((await res.json() as { error: string }).error).toBeTruthy();
    }
    const badJson = await handleRequest(post(path, "not-json", { Authorization: `Bearer ${SECRET}` }), env, deps);
    expect(badJson.status).toBe(400);
    expect(store.replyItems).toHaveLength(0);
  });

  it("accepts a 1000 char message and keeps admin-authored links intact", async () => {
    const { env, deps } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    const message = `Open https://example.com/help?token=abc123 or email support@example.org ${"x".repeat(830)}`;
    expect(message.length).toBeLessThanOrEqual(1000);
    const res = await handleRequest(
      adminPost(`/api/admin/feedback/${feedback.id}/reply`, { message }),
      env,
      deps,
    );
    expect(res.status).toBe(200);
    const body = await res.json() as { reply: ReplyItem };
    expect(body.reply.message).toBe(message);
    expect(body.reply.message).toContain("https://example.com/help?token=abc123");
    expect(body.reply.message).toContain("support@example.org");
  });

  it("requires admin auth and the X-TLR-Admin header on cookie auth", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    const path = `/api/admin/feedback/${feedback.id}/reply`;
    const body = { message: "We fixed this" };

    expect((await handleRequest(post(path, body), env, deps)).status).toBe(401);
    expect((await handleRequest(adminPost(path, body, "wrong"), env, deps)).status).toBe(401);

    const login = await handleRequest(post("/api/admin/login", { token: SECRET }), env, deps);
    const cookie = (login.headers.get("Set-Cookie") ?? "").split(";")[0]!;
    const cookieHeaders = { Cookie: cookie, "Content-Type": "application/json" };
    const withoutHeader = await handleRequest(post(path, body, cookieHeaders), env, deps);
    expect(withoutHeader.status).toBe(403);
    const withHeader = await handleRequest(
      post(path, body, { ...cookieHeaders, "X-TLR-Admin": "1" }),
      env,
      deps,
    );
    expect(withHeader.status).toBe(200);
    expect(store.replyItems).toHaveLength(1);
  });

  it("returns 503 when no database is configured", async () => {
    const res = await handleRequest(
      adminPost("/api/admin/feedback/1/reply", { message: "Hi" }),
      { ADMIN_TOKEN: SECRET },
      { nowS: () => NOW },
    );
    expect(res.status).toBe(503);
  });
});

describe("public replies endpoint", () => {
  it("returns replies for one install newest first, capped at 25", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    for (let i = 0; i < 30; i++) {
      expect(await store.addFeedbackReply(feedback.id, `Answer ${i}`, NOW + i)).not.toBeNull();
    }
    const res = await handleRequest(getReplies(INSTALL_A), env, deps);
    expect(res.status).toBe(200);
    const body = await res.json() as { replies: ReplyItem[] };
    expect(body.replies).toHaveLength(25);
    expect(body.replies[0]).toMatchObject({ message: "Answer 29", feedback_id: feedback.id });
    expect(body.replies[24]).toMatchObject({ message: "Answer 5" });
    expect(JSON.stringify(body)).not.toContain(INSTALL_A);
  });

  it("isolates installs and normalizes uppercase install ids", async () => {
    const { env, deps, store } = setup();
    const fbA = await submitFeedback(env, deps, INSTALL_A, "Question A");
    const fbB = await submitFeedback(env, deps, INSTALL_B, "Question B");
    await store.addFeedbackReply(fbA.id, "Only for A", NOW + 10);
    await store.addFeedbackReply(fbB.id, "Only for B", NOW + 20);

    const a = await (await handleRequest(getReplies(INSTALL_A.toUpperCase()), env, deps)).json() as {
      replies: ReplyItem[];
    };
    expect(a.replies).toEqual([
      { id: 1, feedback_id: fbA.id, message: "Only for A", created_at: NOW + 10 },
    ]);
    const b = await (await handleRequest(getReplies(INSTALL_B), env, deps)).json() as {
      replies: ReplyItem[];
    };
    expect(b.replies.map((r) => r.message)).toEqual(["Only for B"]);
    const other = "cccccccc-cccc-4ccc-8ccc-cccccccccccc";
    const c = await (await handleRequest(getReplies(other), env, deps)).json() as {
      replies: ReplyItem[];
    };
    expect(c.replies).toEqual([]);
  });

  it("updates reply_count and last_reply_at from the newest reply", async () => {
    const { env, deps, store } = setup();
    const fbA = await submitFeedback(env, deps, INSTALL_A, "Question A");
    await submitFeedback(env, deps, INSTALL_B, "Question B");
    await store.addFeedbackReply(fbA.id, "First", NOW + 100);
    await store.addFeedbackReply(fbA.id, "Second", NOW + 300);

    const list = await (await handleRequest(adminGet("/api/admin/feedback"), env, deps)).json() as {
      feedback: FeedbackItem[];
    };
    expect(list.feedback.find((f) => f.id === fbA.id)).toMatchObject({
      reply_count: 2,
      last_reply_at: NOW + 300,
    });
    expect(list.feedback.find((f) => f.install_short === INSTALL_B.slice(0, 8))).toMatchObject({
      reply_count: 0,
      last_reply_at: null,
    });
  });

  it("validates install_id, returns empty replies on test builds and rate limits by IP", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A);
    await store.addFeedbackReply(feedback.id, "Private answer", NOW);

    for (const bad of ["", "not-a-uuid", INSTALL_A.slice(0, 20)]) {
      const res = await handleRequest(getReplies(bad), env, deps);
      expect(res.status).toBe(400);
      expect((await res.json() as { error: string }).error).toBeTruthy();
    }
    const noQuery = await handleRequest(new Request("http://worker.test/api/telemetry/replies"), env, deps);
    expect(noQuery.status).toBe(400);

    const rateBefore = store.rate.size;
    const testBuild = await handleRequest(
      getReplies(INSTALL_A, { "X-TLR-Test-Build": "1" }),
      env,
      deps,
    );
    expect(testBuild.status).toBe(200);
    expect(await testBuild.json()).toEqual({ replies: [] });
    expect(store.rate.size).toBe(rateBefore);

    const ip = "203.0.113.77";
    const request = getReplies(INSTALL_A, { "CF-Connecting-IP": ip });
    const bucket = await ipRateBucket("telemetry", windowStart(NOW, IP_WINDOW_S), request, env.ADMIN_TOKEN!);
    store.rate.set(`${bucket}|${windowStart(NOW, IP_WINDOW_S)}`, 3000);
    const limited = await handleRequest(request, env, deps);
    expect(limited.status).toBe(429);
    expect(limited.headers.get("Retry-After")).toBeTruthy();
  });

  it("returns 503 when no database is configured, except on test builds", async () => {
    const env: Env = { ADMIN_TOKEN: SECRET };
    const deps = { nowS: () => NOW };
    const res = await handleRequest(getReplies(INSTALL_A), env, deps);
    expect(res.status).toBe(503);
    const testBuild = await handleRequest(
      getReplies(INSTALL_A, { "X-TLR-Test-Build": "1" }),
      env,
      deps,
    );
    expect(testBuild.status).toBe(200);
    expect(await testBuild.json()).toEqual({ replies: [] });
  });
});

describe("reply erasure and retention", () => {
  it("forgets replies with the installation", async () => {
    const { env, deps, store } = setup();
    const fbA = await submitFeedback(env, deps, INSTALL_A, "Question A");
    const fbB = await submitFeedback(env, deps, INSTALL_B, "Question B");
    await store.addFeedbackReply(fbA.id, "Answer A", NOW);
    await store.addFeedbackReply(fbB.id, "Answer B", NOW);

    const res = await handleRequest(post("/api/telemetry/forget", { install_id: INSTALL_A }), env, deps);
    expect(res.status).toBe(200);
    expect(store.replyItems.map((r) => r.message)).toEqual(["Answer B"]);
    const a = await (await handleRequest(getReplies(INSTALL_A), env, deps)).json() as {
      replies: ReplyItem[];
    };
    expect(a.replies).toEqual([]);
    const b = await (await handleRequest(getReplies(INSTALL_B), env, deps)).json() as {
      replies: ReplyItem[];
    };
    expect(b.replies).toHaveLength(1);
  });

  it("prunes replies older than the retention window", async () => {
    const { env, deps, store } = setup();
    const feedback = await submitFeedback(env, deps, INSTALL_A, "Old question", NOW - 91 * 86400);
    await store.addFeedbackReply(feedback.id, "Old answer", NOW - 91 * 86400);
    const recent = await submitFeedback(env, deps, INSTALL_B, "Recent question");
    await store.addFeedbackReply(recent.id, "Recent answer", NOW - 3600);

    const result = await pruneStore(store, NOW);
    expect(result.repliesDeleted).toBe(1);
    expect(result.feedbackDeleted).toBe(1);
    expect(store.replyItems.map((r) => r.message)).toEqual(["Recent answer"]);
  });
});
