// Copy telemetry rows from the legacy Cloudflare D1 database into Turso and
// deduplicate them.
//
// Usage:
//   npm run db:import:d1              # export, import, dedupe, report
//   npm run db:import:d1 -- --dry-run # export + analysis only, no writes
//
// Why `wrangler d1 export` instead of SELECTs: the export path still works
// while the database is over D1's free-tier daily row-read limit. The SQL
// dump is loaded into an in-memory SQLite database, current Turso rows
// (written since the cutover) are snapshotted, Turso is rebuilt from the
// export, the snapshot is replayed on top, and finally
// D1Store.dedupeInstalls() backfills dedupe keys, drops duplicate events and
// merges duplicate installations.

import { execFileSync } from "node:child_process";
import { mkdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { createClient } from "@libsql/client/web";
import type { Client, InValue } from "@libsql/client/web";
import { D1Store } from "../worker/src/store";
import { TursoDatabase } from "../worker/src/turso";
import { root, tursoConfig } from "./env.mjs";

type Row = Record<string, unknown>;

const D1_DATABASE = "live-recorder-telemetry";
const WRANGLER_BIN = path.join(root, "node_modules", "wrangler", "bin", "wrangler.js");
const EXPORT_DIR = path.join(root, ".wrangler");
const EXPORT_PATH = path.join(EXPORT_DIR, "d1-export.sql");
const BATCH_SIZE = 50;
const DRY_RUN = process.argv.includes("--dry-run");

const { url, authToken } = tursoConfig();
const client: Client = createClient({ url, authToken });

// Matches D1Store.installationUpsert in worker/src/store.ts so post-cutover
// Turso state (last_seen_at etc.) survives the replay.
const INSTALL_COLUMNS = [
  "install_id", "first_seen_at", "last_seen_at", "last_heartbeat_at",
  "last_session_id", "app_version", "os", "arch", "account_count_last",
  "snapshot_json", "snapshot_at", "ip_country", "ip_country_at", "machine_key",
];
const INSTALL_UPSERT = `INSERT INTO installations (${INSTALL_COLUMNS.join(", ")})
 VALUES (${INSTALL_COLUMNS.map(() => "?").join(", ")})
 ON CONFLICT(install_id) DO UPDATE SET
   first_seen_at = MIN(first_seen_at, excluded.first_seen_at),
   last_seen_at = MAX(last_seen_at, excluded.last_seen_at),
   last_heartbeat_at = CASE
     WHEN excluded.last_heartbeat_at IS NULL THEN last_heartbeat_at
     ELSE MAX(COALESCE(last_heartbeat_at, 0), excluded.last_heartbeat_at)
   END,
   last_session_id = excluded.last_session_id,
   app_version = COALESCE(excluded.app_version, app_version),
   os = COALESCE(excluded.os, os),
   arch = COALESCE(excluded.arch, arch),
   account_count_last = COALESCE(excluded.account_count_last, account_count_last),
   snapshot_json = CASE
     WHEN excluded.snapshot_json IS NULL THEN snapshot_json
     WHEN snapshot_at IS NULL OR excluded.snapshot_at >= snapshot_at THEN excluded.snapshot_json
     ELSE snapshot_json
   END,
   snapshot_at = CASE
     WHEN excluded.snapshot_at IS NULL THEN snapshot_at
     WHEN snapshot_at IS NULL OR excluded.snapshot_at >= snapshot_at THEN excluded.snapshot_at
     ELSE snapshot_at
   END,
   ip_country = CASE
     WHEN excluded.ip_country IS NULL THEN ip_country
     WHEN ip_country_at IS NULL OR excluded.ip_country_at >= ip_country_at THEN excluded.ip_country
     ELSE ip_country
   END,
   ip_country_at = CASE
     WHEN excluded.ip_country_at IS NULL THEN ip_country_at
     WHEN ip_country_at IS NULL OR excluded.ip_country_at >= ip_country_at THEN excluded.ip_country_at
     ELSE ip_country_at
   END,
   machine_key = CASE WHEN excluded.machine_key IS NULL THEN machine_key ELSE excluded.machine_key END`;

function argsOf(row: Row, columns: string[]): InValue[] {
  return columns.map((column) => (row[column] === undefined ? null : row[column]) as InValue);
}

// Old D1 exports still carry last_ip/last_ip_at; map the timestamp to
// ip_country_at and discard the raw address so no IP reaches Turso.
function mapInstallationRows(sourceColumns: string[], rows: Row[]): { columns: string[]; rows: Row[] } {
  const has = (name: string) => sourceColumns.includes(name);
  const legacyTimestamp = has("last_ip_at") && !has("ip_country_at");
  const columns = sourceColumns
    .filter((c) => c !== "last_ip" && c !== "last_ip_at")
    .concat(legacyTimestamp ? ["ip_country_at"] : []);
  return {
    columns,
    rows: rows.map((row) => {
      const mapped: Row = {};
      for (const column of columns) {
        mapped[column] = column === "ip_country_at" && legacyTimestamp
          ? (row.last_ip_at ?? null)
          : (row[column] ?? null);
      }
      return mapped;
    }),
  };
}

function exportD1ToSqlite(): DatabaseSync {
  mkdirSync(EXPORT_DIR, { recursive: true });
  console.log("Exporting D1 with `wrangler d1 export --remote` ...");
  try {
    execFileSync(
      process.execPath,
      [WRANGLER_BIN, "d1", "export", D1_DATABASE, "--remote", "--output", EXPORT_PATH],
      { cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
    );
  } catch (error) {
    const err = error as { stderr?: string; stdout?: string };
    const detail = `${err.stderr ?? ""}\n${err.stdout ?? ""}`.trim();
    throw new Error(`wrangler d1 export failed:\n${detail || String(error)}`);
  }
  const sqlite = new DatabaseSync(":memory:");
  sqlite.exec(readFileSync(EXPORT_PATH, "utf8"));
  return sqlite;
}

function tableColumns(db: DatabaseSync, table: string): string[] {
  return (db.prepare(`PRAGMA table_info(${table})`).all() as unknown as { name: string }[]).map((r) => r.name);
}

function selectRows(db: DatabaseSync, table: string, orderBy: string): Row[] {
  return db.prepare(`SELECT * FROM ${table} ORDER BY ${orderBy}`).all() as unknown as Row[];
}

async function snapshotTable(table: string): Promise<Row[]> {
  const rs = await client.execute(`SELECT * FROM ${table} ORDER BY rowid`);
  return rs.rows.map((row) => Object.fromEntries(rs.columns.map((column, i) => [column, row[i]])));
}

async function insertMany(
  table: string,
  rows: Row[],
  columns: string[],
  mode: "insert" | "ignore" = "insert",
): Promise<void> {
  if (!rows.length) return;
  const verb = mode === "ignore" ? "INSERT OR IGNORE" : "INSERT";
  const sql = `${verb} INTO ${table} (${columns.join(", ")}) VALUES (${columns.map(() => "?").join(", ")})`;
  for (let i = 0; i < rows.length; i += BATCH_SIZE) {
    const chunk = rows.slice(i, i + BATCH_SIZE);
    await client.batch(
      chunk.map((row) => ({ sql, args: argsOf(row, columns) })),
      "write",
    );
  }
}

function analyzeD1(rows: {
  installations: Row[];
  events: Row[];
  feedback: Row[];
  feedback_replies: Row[];
}): void {
  const types = new Map<string, number>();
  let minT = Number.POSITIVE_INFINITY;
  let maxT = Number.NEGATIVE_INFINITY;
  let nullDedupe = 0;
  const installs = new Set<string>();
  for (const event of rows.events) {
    const type = String(event.event_type);
    types.set(type, (types.get(type) ?? 0) + 1);
    const occurred = Number(event.occurred_at);
    minT = Math.min(minT, occurred);
    maxT = Math.max(maxT, occurred);
    installs.add(String(event.install_id));
    if (event.dedupe_key === null || event.dedupe_key === undefined) nullDedupe++;
  }
  console.log("D1 EXPORT ANALYSIS");
  console.log(
    JSON.stringify(
      {
        installations: rows.installations.length,
        events: rows.events.length,
        feedback: rows.feedback.length,
        feedback_replies: rows.feedback_replies.length,
        distinct_event_installs: installs.size,
        event_range: rows.events.length
          ? { from: new Date(minT * 1000).toISOString(), to: new Date(maxT * 1000).toISOString() }
          : null,
        events_without_dedupe_key: nullDedupe,
        event_types: Object.fromEntries([...types.entries()].sort((a, b) => b[1] - a[1])),
      },
      null,
      2,
    ),
  );
}

async function finalReport(store: D1Store): Promise<void> {
  const counts: Record<string, number> = {};
  for (const table of ["installations", "events", "feedback", "feedback_replies", "rate_limits"]) {
    const rs = await client.execute(`SELECT COUNT(*) AS n FROM ${table}`);
    counts[table] = Number(rs.rows[0]?.n ?? 0);
  }
  const nullDedupe = await client.execute("SELECT COUNT(*) AS n FROM events WHERE dedupe_key IS NULL");
  const dupDedupe = await client.execute(
    `SELECT COUNT(*) AS n FROM (
       SELECT dedupe_key FROM events WHERE dedupe_key IS NOT NULL
       GROUP BY dedupe_key HAVING COUNT(*) > 1
     )`,
  );
  const dupEventId = await client.execute(
    `SELECT COUNT(*) AS n FROM (
       SELECT event_id FROM events GROUP BY event_id HAVING COUNT(*) > 1
     )`,
  );
  const now = Math.floor(Date.now() / 1000);
  const overview = await store.overview(now);
  const versions = await store.versions();
  console.log("TURSO FINAL STATE");
  console.log(JSON.stringify({
    counts,
    events_without_dedupe_key: Number(nullDedupe.rows[0]?.n ?? 0),
    duplicate_dedupe_keys: Number(dupDedupe.rows[0]?.n ?? 0),
    duplicate_event_ids: Number(dupEventId.rows[0]?.n ?? 0),
  }, null, 2));
  console.log("ADMIN OVERVIEW");
  console.log(JSON.stringify(overview, null, 2));
  console.log("TOP VERSIONS");
  console.log(JSON.stringify(versions.slice(0, 5), null, 2));
}

async function main(): Promise<void> {
  const sqlite = exportD1ToSqlite();
  const columns = {
    installations: tableColumns(sqlite, "installations"),
    events: tableColumns(sqlite, "events"),
    feedback: tableColumns(sqlite, "feedback"),
    feedback_replies: tableColumns(sqlite, "feedback_replies"),
  };
  const d1Rows = {
    installations: selectRows(sqlite, "installations", "rowid"),
    events: selectRows(sqlite, "events", "id"),
    feedback: selectRows(sqlite, "feedback", "id"),
    feedback_replies: selectRows(sqlite, "feedback_replies", "id"),
  };
  analyzeD1(d1Rows);

  const snapshot = {
    installations: await snapshotTable("installations"),
    events: await snapshotTable("events"),
    feedback: await snapshotTable("feedback"),
    feedback_replies: await snapshotTable("feedback_replies"),
  };
  console.log(
    `Turso snapshot to replay: ${snapshot.installations.length} installations, ` +
      `${snapshot.events.length} events, ${snapshot.feedback.length} feedback, ` +
      `${snapshot.feedback_replies.length} replies`,
  );

  if (DRY_RUN) {
    console.log("--dry-run: no writes performed");
    return;
  }

  console.log("Rebuilding Turso from the D1 export...");
  await client.batch(
    [
      { sql: "DELETE FROM events" },
      { sql: "DELETE FROM feedback_replies" },
      { sql: "DELETE FROM feedback" },
      { sql: "DELETE FROM installations" },
      { sql: "DELETE FROM rate_limits" },
      { sql: "DELETE FROM sqlite_sequence" },
    ],
    "write",
  );
  const installations = mapInstallationRows(columns.installations, d1Rows.installations);
  await insertMany("installations", installations.rows, installations.columns);
  await insertMany("events", d1Rows.events, columns.events);
  await insertMany("feedback", d1Rows.feedback, columns.feedback);
  await insertMany("feedback_replies", d1Rows.feedback_replies, columns.feedback_replies);
  console.log("D1 rows imported.");

  console.log("Replaying the post-cutover Turso snapshot...");
  for (const row of snapshot.installations) {
    await client.execute({ sql: INSTALL_UPSERT, args: argsOf(row, INSTALL_COLUMNS) });
  }
  const eventColumnsNoId = columns.events.filter((column) => column !== "id");
  await insertMany("events", snapshot.events, eventColumnsNoId, "ignore");

  const feedbackColumnsNoId = columns.feedback.filter((column) => column !== "id");
  const feedbackIdMap = new Map<number, number>();
  for (const row of snapshot.feedback) {
    const oldId = Number(row.id);
    const existing = await client.execute({
      sql: "SELECT install_id, category, message, created_at FROM feedback WHERE id = ?",
      args: [oldId],
    });
    const current = existing.rows[0];
    if (current) {
      const same =
        String(current.install_id) === String(row.install_id) &&
        String(current.category) === String(row.category) &&
        String(current.message) === String(row.message) &&
        Number(current.created_at) === Number(row.created_at);
      if (same) {
        feedbackIdMap.set(oldId, oldId);
        continue;
      }
      const result = await client.execute({
        sql: `INSERT INTO feedback (${feedbackColumnsNoId.join(", ")}) VALUES (${feedbackColumnsNoId.map(() => "?").join(", ")})`,
        args: argsOf(row, feedbackColumnsNoId),
      });
      feedbackIdMap.set(oldId, Number(result.lastInsertRowid));
    } else {
      await client.execute({
        sql: `INSERT OR IGNORE INTO feedback (id, ${feedbackColumnsNoId.join(", ")}) VALUES (?, ${feedbackColumnsNoId.map(() => "?").join(", ")})`,
        args: [oldId, ...argsOf(row, feedbackColumnsNoId)],
      });
      feedbackIdMap.set(oldId, oldId);
    }
  }
  for (const row of snapshot.feedback_replies) {
    const feedbackId = feedbackIdMap.get(Number(row.feedback_id)) ?? Number(row.feedback_id);
    await client.execute({
      sql: `INSERT INTO feedback_replies (feedback_id, install_id, message, created_at)
            SELECT ?, ?, ?, ?
            WHERE NOT EXISTS (
              SELECT 1 FROM feedback_replies
              WHERE feedback_id = ? AND install_id = ? AND message = ? AND created_at = ?
            )`,
      args: [
        feedbackId, row.install_id as InValue, row.message as InValue, row.created_at as InValue,
        feedbackId, row.install_id as InValue, row.message as InValue, row.created_at as InValue,
      ],
    });
  }
  console.log("Snapshot replayed.");

  const store = new D1Store(new TursoDatabase(client));
  let removed = 0;
  let merged = 0;
  for (let pass = 1; pass <= 50; pass++) {
    const result = await store.dedupeInstalls();
    removed += result.events_removed;
    merged += result.installs_merged;
    const leftRs = await client.execute("SELECT COUNT(*) AS n FROM events WHERE dedupe_key IS NULL");
    const left = Number(leftRs.rows[0]?.n ?? 0);
    console.log(
      `dedupe pass ${pass}: removed ${result.events_removed} event(s), ` +
        `merged ${result.installs_merged} install(s), ${left} event(s) left without dedupe_key`,
    );
    if (left === 0) break;
  }
  console.log(`dedupe total: removed ${removed} duplicate event(s), merged ${merged} duplicate installation(s)`);

  await finalReport(store);
  console.log("done");
}

main().catch((error) => {
  console.error(error);
  process.exit(1);
});
