// Worker entry point. Kept intentionally thin: the Workers runtime treats
// every export of the entry module as a handler, so all logic (and every
// named export) lives in app.ts.

import { handleRequest, pruneStore } from "./app";
import { AdminResponseCache } from "./cache";
import { createStore } from "./turso";
import type { Env } from "./types";

const adminCache = new AdminResponseCache();

export default {
  fetch(request: Request, env: Env): Promise<Response> {
    return handleRequest(request, env, { cache: adminCache });
  },
  async scheduled(_controller: unknown, env: Env, ctx: { waitUntil(p: Promise<unknown>): void }): Promise<void> {
    const store = createStore(env);
    if (!store) return;
    ctx.waitUntil(pruneStore(store, Math.floor(Date.now() / 1000)));
  },
};
