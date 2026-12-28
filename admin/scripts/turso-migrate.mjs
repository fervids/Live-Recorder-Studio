// Apply admin/migrations/*.sql to a Turso/libSQL database.
//
// Usage:
//   npm run db:migrate:turso
// Reads TURSO_DATABASE_URL + TURSO_AUTH_TOKEN from the environment, falling
// back to admin/.dev.vars for local runs. Applied migrations are recorded in
// _turso_migrations so reruns are idempotent (ALTER TABLE ADD COLUMN is not).

import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { createClient } from "@libsql/client/web";
import { root, tursoConfig } from "./env.mjs";

const { url, authToken } = tursoConfig();
const client = createClient({ url, authToken });

await client.execute(
  "CREATE TABLE IF NOT EXISTS _turso_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)",
);
const existing = await client.execute("SELECT name FROM _turso_migrations");
const applied = new Set(existing.rows.map((row) => String(row[0])));

const dir = path.join(root, "migrations");
const files = readdirSync(dir).filter((f) => f.endsWith(".sql")).sort();
let count = 0;
for (const file of files) {
  if (applied.has(file)) {
    console.log(`skip ${file}`);
    continue;
  }
  const sql = readFileSync(path.join(dir, file), "utf8");
  await client.executeMultiple(sql);
  await client.execute({
    sql: "INSERT INTO _turso_migrations (name, applied_at) VALUES (?, ?)",
    args: [file, Math.floor(Date.now() / 1000)],
  });
  console.log(`applied ${file}`);
  count++;
}
console.log(`done: ${count} migration(s) applied, ${files.length} total`);
