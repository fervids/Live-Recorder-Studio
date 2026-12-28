import { describe, expect, it } from "vitest";
import { handleRequest } from "../src/app";
import { MemoryStore } from "../src/memory";
import type { Env } from "../src/types";

const SECRET = "test-admin-secret-value";
const MAX = 64 * 1024;

function setup() {
  const store = new MemoryStore();
  const env: Env = { ADMIN_TOKEN: SECRET };
  return { store, env, deps: { store } };
}

function post(path: string, body: BodyInit, headers: Record<string, string> = {}) {
  return new Request(`http://worker.test${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...headers },
    body,
    duplex: "half",
  } as RequestInit);
}

function chunkedStream(totalBytes: number, chunkBytes = 16 * 1024) {
  let sent = 0;
  let cancelled = false;
  const stream = new ReadableStream<Uint8Array>({
    pull(controller) {
      if (sent >= totalBytes) {
        controller.close();
        return;
      }
      const size = Math.min(chunkBytes, totalBytes - sent);
      sent += size;
      controller.enqueue(new Uint8Array(size));
    },
    cancel() {
      cancelled = true;
    },
  }, { highWaterMark: 0 });
  return { stream, bytesRead: () => sent, wasCancelled: () => cancelled };
}

describe("JSON body size cap", () => {
  it("rejects an oversized Content-Length before reading the body on public endpoints", async () => {
    for (const path of [
      "/api/telemetry",
      "/api/telemetry/feedback",
      "/api/telemetry/forget",
      "/api/admin/login",
    ]) {
      const { env, deps } = setup();
      const { stream, bytesRead } = chunkedStream(MAX + 1024);
      const res = await handleRequest(
        post(path, stream, { "Content-Length": String(MAX + 1) }),
        env,
        deps,
      );
      expect(res.status, path).toBe(413);
      expect(await res.json(), path).toEqual({ error: "request body too large" });
      expect(bytesRead(), path).toBe(0);
    }
  });

  it("caps a streamed body when Content-Length is absent", async () => {
    const { env, deps, store } = setup();
    const { stream, bytesRead, wasCancelled } = chunkedStream(4 * MAX);
    const res = await handleRequest(post("/api/telemetry", stream), env, deps);
    expect(res.status).toBe(413);
    expect(bytesRead()).toBeLessThanOrEqual(MAX + 16 * 1024);
    expect(wasCancelled()).toBe(true);
    expect(store.events).toHaveLength(0);
  });

  it("caps a streamed body when Content-Length understates its size", async () => {
    const { env, deps } = setup();
    const { stream, bytesRead } = chunkedStream(2 * MAX);
    const res = await handleRequest(
      post("/api/telemetry/forget", stream, { "Content-Length": "10" }),
      env,
      deps,
    );
    expect(res.status).toBe(413);
    expect(bytesRead()).toBeLessThanOrEqual(MAX + 16 * 1024);
  });

  it("accepts valid UTF-8 JSON within the cap", async () => {
    const { env, deps } = setup();
    const payload = JSON.stringify({ token: SECRET, pad: "é".repeat(1000) });
    const res = await handleRequest(
      post("/api/admin/login", new TextEncoder().encode(payload) as BodyInit),
      env,
      deps,
    );
    expect(res.status).toBe(200);
  });
});
