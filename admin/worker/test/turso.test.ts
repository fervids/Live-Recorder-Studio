import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { fileURLToPath } from "node:url";
import { describe, expect, it, vi } from "vitest";
import type { Client, InStatement, ResultSet } from "@libsql/client/web";
import { D1Store } from "../src/store";
import { TursoDatabase, createStore } from "../src/turso";
import type { Env, ValidEvent } from "../src/types";

function resultSet(
  columns: string[],
  rows: unknown[][],
  rowsAffected = 0,
  lastInsertRowid?: bigint,
): ResultSet {
  return {
    columns,
    columnTypes: columns.map(() => "TEXT"),
    rows: rows as unknown as ResultSet["rows"],
    rowsAffected,
    lastInsertRowid,
    toJSON: () => ({ columns, rows }),
  };
}

describe("TursoDatabase", () => {
  it("maps prepared statements onto the libSQL client API", async () => {
    const seen: { sql: string; args: unknown[] }[] = [];
    const client = {
      execute: vi.fn(async (stmt: InStatement) => {
        const { sql, args } = stmt as { sql: string; args: unknown[] };
        seen.push({ sql, args });
        if (sql.startsWith("SELECT")) {
          return resultSet(["id", "name"], [[1, "a"], [2, "b"]]);
        }
        return resultSet([], [], 3, 7n);
      }),
      batch: vi.fn(async () => []),
    } as unknown as Client;
    const db = new TursoDatabase(client);

    const all = await db.prepare("SELECT id, name FROM t WHERE id > ?").bind(0).all<{ id: number; name: string }>();
    expect(seen[0]).toEqual({ sql: "SELECT id, name FROM t WHERE id > ?", args: [0] });
    expect(all.results).toEqual([{ id: 1, name: "a" }, { id: 2, name: "b" }]);

    const first = await db.prepare("SELECT id, name FROM t").bind(5).first<{ id: number; name: string }>();
    expect(first).toEqual({ id: 1, name: "a" });

    const run = await db.prepare("UPDATE t SET name = ? WHERE id = ?").bind("x", 1).run() as {
      success: boolean;
      meta: { changes: number; last_row_id: number };
    };
    expect(run.success).toBe(true);
    expect(run.meta).toEqual({ changes: 3, last_row_id: 7 });
    expect(seen[2]).toEqual({ sql: "UPDATE t SET name = ? WHERE id = ?", args: ["x", 1] });
  });

  it("returns null from first() when the result set is empty", async () => {
    const client = {
      execute: vi.fn(async () => resultSet(["id"], [])),
      batch: vi.fn(async () => []),
    } as unknown as Client;
    expect(await new TursoDatabase(client).prepare("SELECT id FROM t").first()).toBeNull();
  });

  it("batches statements atomically in write mode and keeps per-statement meta", async () => {
    let captured: { stmts: InStatement[]; mode: string | undefined } | null = null;
    const client = {
      execute: vi.fn(),
      batch: vi.fn(async (stmts: InStatement[], mode?: string) => {
        captured = { stmts, mode };
        return [
          resultSet([], [], 1, 10n),
          resultSet([], [], 0, undefined),
          resultSet([], [], 2, 11n),
        ];
      }),
    } as unknown as Client;
    const db = new TursoDatabase(client);

    const results = await db.batch([
      db.prepare("INSERT INTO a (x) VALUES (?)").bind(1),
      db.prepare("INSERT OR IGNORE INTO a (x) VALUES (?)").bind(2),
      db.prepare("UPDATE a SET x = ? WHERE x > ?").bind(3, 0),
    ]) as { meta: { changes: number; last_row_id: number } }[];

    expect(captured).toEqual({
      stmts: [
        { sql: "INSERT INTO a (x) VALUES (?)", args: [1] },
        { sql: "INSERT OR IGNORE INTO a (x) VALUES (?)", args: [2] },
        { sql: "UPDATE a SET x = ? WHERE x > ?", args: [3, 0] },
      ],
      mode: "write",
    });
    expect(results.map((r) => r.meta)).toEqual([
      { changes: 1, last_row_id: 10 },
      { changes: 0, last_row_id: 0 },
      { changes: 2, last_row_id: 11 },
    ]);
  });

  it("rejects statements created by another database adapter in batch()", async () => {
    const client = {
      execute: vi.fn(),
      batch: vi.fn(async () => []),
    } as unknown as Client;
    const db = new TursoDatabase(client);
    const foreign = {
      bind: () => foreign,
      all: async () => ({ results: [] }),
      first: async () => null,
      run: async () => ({}),
    };
    await expect(db.batch([foreign])).rejects.toThrow(/TursoDatabase\.prepare/);
    expect(client.batch).not.toHaveBeenCalled();
  });
});

describe("createStore", () => {
  const d1 = {
    prepare: () => { throw new Error("not used"); },
    batch: async () => [],
  };

  it("returns null when neither Turso nor D1 is configured", () => {
    expect(createStore({})).toBeNull();
  });

  it("uses D1 when no Turso URL is set", () => {
    const store = createStore({ DB: d1 });
    expect(store).toBeInstanceOf(D1Store);
  });

  it("prefers Turso when TURSO_DATABASE_URL is set", () => {
    const makeClient = vi.fn(() => ({
      execute: vi.fn(),
      batch: vi.fn(async () => []),
    }) as unknown as Client);
    const env: Env = {
      DB: d1,
      TURSO_DATABASE_URL: "libsql://example.turso.io",
      TURSO_AUTH_TOKEN: "secret-token",
    };
    const store = createStore(env, makeClient as never);
    expect(store).toBeInstanceOf(D1Store);
    expect(makeClient).toHaveBeenCalledWith({
      url: "libsql://example.turso.io",
      authToken: "secret-token",
    });
  });
});

describe("D1Store over TursoDatabase (in-memory SQLite)", () => {
  const migrationsDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../migrations");

  function openStore(): { store: D1Store; client: Client } {
    const sqlite = new DatabaseSync(":memory:");
    let client: Client | undefined;
    client = {
      execute: async (input: InStatement) => {
        const sql = typeof input === "string" ? input : input.sql;
        const args = (typeof input === "string" ? [] : (input.args ?? [])) as (
          | string
          | number
          | bigint
          | null
        )[];
        if (/^\s*(select|with|pragma|explain)/i.test(sql)) {
          const rows = sqlite.prepare(sql).all(...args) as Record<string, unknown>[];
          const columns = rows.length ? Object.keys(rows[0]!) : [];
          return resultSet(
            columns,
            rows.map((row) => columns.map((c) => row[c])),
          );
        }
        const info = sqlite.prepare(sql).run(...args);
        return resultSet([], [], Number(info.changes), BigInt(info.lastInsertRowid));
      },
      batch: async (stmts: InStatement[]) => {
        const results: ResultSet[] = [];
        for (const stmt of stmts) results.push(await client!.execute(stmt));
        return results;
      },
    } as unknown as Client;

    for (const file of readdirSync(migrationsDir).filter((f) => f.endsWith(".sql")).sort()) {
      sqlite.exec(readFileSync(path.join(migrationsDir, file), "utf8"));
    }
    return { store: new D1Store(new TursoDatabase(client)), client };
  }

  const NOW = 1_800_000_000;
  const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";

  function event(overrides: Partial<ValidEvent> = {}): ValidEvent {
    return {
      event_id: "00000000-0000-4000-8000-000000000001",
      install_id: INSTALL_A,
      session_id: "00000000-0000-4000-8000-000000000099",
      type: "heartbeat",
      occurred_at: NOW - 120,
      received_at: NOW - 120,
      app_version: "8.3.0",
      os: "windows",
      arch: "x86_64",
      duration_sec: null,
      recording_seconds: null,
      file_size_mb: null,
      automatic: null,
      concurrent_recordings: null,
      account_count: 2,
      error_kind: null,
      error_stage: null,
      error_detail: null,
      cdn_index: null,
      cdn_count: null,
      username: null,
      snapshot: {
        cpu_model: "Test CPU",
        ram_total_gb: 16,
        os_version: "10.0.26300",
        os_release: "windows11",
        locale_primary: "en",
        cpu_physical_cores: 8,
        cpu_logical_cores: 16,
        cookie_profile_count: 1,
        tracked_usernames: ["alice"],
      },
      client_ip: "203.0.113.10",
      ip_country: "SG",
      ...overrides,
    };
  }

  it("runs migrations and the full ingest/read/feedback/prune path", async () => {
    const { store } = openStore();
    expect(await store.ping()).toBe(true);

    const started = event({
      event_id: "00000000-0000-4000-8000-000000000002",
      type: "recording_started",
      occurred_at: NOW - 300,
      received_at: NOW - 300,
    });
    const completed = event({
      event_id: "00000000-0000-4000-8000-000000000003",
      type: "recording_completed",
      occurred_at: NOW - 200,
      received_at: NOW - 200,
      recording_seconds: 100,
      file_size_mb: 12.5,
      username: "alice",
    });
    const first = await store.ingest([started, completed, completed]);
    expect(first).toEqual({ accepted: 2, duplicates: 1, installs_merged: 0 });
    const second = await store.ingest([event({ event_id: "00000000-0000-4000-8000-000000000004" })]);
    expect(second).toEqual({ accepted: 1, duplicates: 0, installs_merged: 0 });

    const overview = await store.overview(NOW);
    expect(overview.installs.total).toBe(1);
    expect(overview.events_24h).toBe(3);
    expect(overview.recordings_24h).toMatchObject({ started: 1, completed: 1, failed: 0 });
    expect(overview.recordings_7d.seconds).toBe(100);

    expect(await store.rateHit("ip:test", 1799996400, 1)).toBe(1);
    expect(await store.rateHit("ip:test", 1799996400, 2)).toBe(3);

    await store.submitFeedback({
      install_id: INSTALL_A,
      category: "idea",
      message: "Add dark mode",
      created_at: NOW,
    });
    const feedback = await store.feedback(5);
    expect(feedback).toHaveLength(1);
    expect(feedback[0]).toMatchObject({ category: "idea", app_version: "8.3.0", os: "windows", reply_count: 0 });
    const reply = await store.addFeedbackReply(feedback[0]!.id, "Done", NOW + 10);
    expect(reply).not.toBeNull();
    expect(await store.repliesForInstall(INSTALL_A)).toHaveLength(1);

    const health = await store.health(NOW);
    expect(health.events_total).toBe(3);
    expect(health.installs_active_1h).toBe(1);

    const pruned = await store.prune(NOW + 100, NOW + 1);
    expect(pruned.eventsDeleted).toBe(3);
    expect(pruned.feedbackDeleted).toBe(1);
    expect(pruned.repliesDeleted).toBe(1);
    expect((await store.health(NOW)).events_total).toBe(0);
  });

  it("merges a reinstalled install id with the same machine fingerprint", async () => {
    const { store } = openStore();
    await store.ingest([event({ event_id: "00000000-0000-4000-8000-000000000010" })]);
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    const merged = await store.ingest([
      event({
        event_id: "00000000-0000-4000-8000-000000000011",
        install_id: other,
        occurred_at: NOW - 60,
        received_at: NOW - 60,
        client_ip: "203.0.113.11",
      }),
    ]);
    expect(merged.installs_merged).toBe(1);
    const overview = await store.overview(NOW);
    expect(overview.installs.total).toBe(1);
    expect(overview.events_24h).toBe(2);
  });

  it("merges existing duplicate installations and re-keys their events via dedupeInstalls()", async () => {
    const { store, client } = openStore();
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    const snap = JSON.stringify(event().snapshot);
    const installSql = `INSERT INTO installations (
        install_id, first_seen_at, last_seen_at, last_heartbeat_at, last_session_id,
        app_version, os, arch, account_count_last, snapshot_json, snapshot_at,
        last_ip, ip_country, last_ip_at, machine_key)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`;
    await client.batch(
      [
        {
          sql: installSql,
          args: [INSTALL_A, NOW - 1000, NOW - 1000, NOW - 1000, "session-a",
            "8.2.9", "windows", "x86_64", 1, snap, NOW - 1000,
            "180.195.17.220", "PH", NOW - 1000, null],
        },
        {
          sql: installSql,
          args: [other, NOW - 500, NOW - 500, NOW - 500, "session-b",
            "8.3.0", "windows", "x86_64", 2, snap, NOW - 500,
            "2a09:bac5:4fcb:16d2::246:9a", "PH", NOW - 500, null],
        },
        {
          sql: `INSERT INTO events (event_id, install_id, event_type, occurred_at, received_at, dedupe_key)
                VALUES (?, ?, ?, ?, ?, ?)`,
          args: ["00000000-0000-4000-8000-000000000021", INSTALL_A, "heartbeat", NOW - 1000, NOW - 1000, "key-a"],
        },
        {
          sql: `INSERT INTO events (event_id, install_id, event_type, occurred_at, received_at, dedupe_key)
                VALUES (?, ?, ?, ?, ?, ?)`,
          args: ["00000000-0000-4000-8000-000000000022", other, "heartbeat", NOW - 500, NOW - 500, "key-b"],
        },
      ],
      "write",
    );

    const result = await store.dedupeInstalls();
    expect(result).toEqual({ events_removed: 0, installs_merged: 1 });

    const installs = await client.execute("SELECT install_id FROM installations");
    expect(installs.rows.map((r) => r[0])).toEqual([INSTALL_A]);
    const events = await client.execute("SELECT install_id FROM events ORDER BY occurred_at");
    expect(events.rows.map((r) => r[0])).toEqual([INSTALL_A, INSTALL_A]);
    const canonical = await client.execute({
      sql: "SELECT machine_key, app_version, last_seen_at, snapshot_at FROM installations WHERE install_id = ?",
      args: [INSTALL_A],
    });
    expect(canonical.rows[0]?.[0]).toBeTruthy();
    expect(canonical.rows[0]?.[1]).toBe("8.3.0");
    expect(Number(canonical.rows[0]?.[2])).toBe(NOW - 500);
    expect(Number(canonical.rows[0]?.[3])).toBe(NOW - 500);
  });
});
