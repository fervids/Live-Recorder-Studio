// Worker entry point. Kept intentionally thin: the Workers runtime treats
// every export of the entry module as a handler, so all logic (and every
// named export) lives in app.ts.

import { handleRequest, pruneStore } from "./app";
import { D1Store } from "./store";
import type { Env } from "./types";

export default {
  fetch(request: Request, env: Env): Promise<Response> {
    return handleRequest(request, env);
  },
  async scheduled(_controller: unknown, env: Env, ctx: { waitUntil(p: Promise<unknown>): void }): Promise<void> {
    if (!env.DB) return;
    ctx.waitUntil(pruneStore(new D1Store(env.DB), Math.floor(Date.now() / 1000)));
  },
};
