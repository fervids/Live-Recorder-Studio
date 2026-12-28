// Shared helpers for the admin/scripts maintenance commands.

import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

/** Load KEY="value" lines from admin/.dev.vars without overriding real env vars. */
export function loadDevVars(file = path.join(root, ".dev.vars")) {
  if (!existsSync(file)) return;
  for (const raw of readFileSync(file, "utf8").split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    if (eq === -1) continue;
    const key = line.slice(0, eq).trim();
    let value = line.slice(eq + 1).trim();
    if (
      (value.startsWith('"') && value.endsWith('"')) ||
      (value.startsWith("'") && value.endsWith("'"))
    ) {
      value = value.slice(1, -1);
    }
    if (!(key in process.env)) process.env[key] = value;
  }
}

/** Turso URL + token from the environment (falling back to admin/.dev.vars). */
export function tursoConfig() {
  loadDevVars();
  const url = process.env.TURSO_DATABASE_URL;
  if (!url) {
    throw new Error("TURSO_DATABASE_URL is required (environment or admin/.dev.vars)");
  }
  return { url, authToken: process.env.TURSO_AUTH_TOKEN };
}
