import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { fileURLToPath } from "node:url";
import { describe, expect, it, vi } from "vitest";
import type { Client, InStatement, ResultSet } from "@libsql/client/web";
import { eventDedupeKey } from "../src/dedupe";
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

    expect(await store.publicStats(NOW)).toEqual({
      generated_at: NOW,
      window_days: 7,
      recordings_started: 1,
      recordings_completed: 1,
      average_recording_seconds: 100,
      data_recorded_mb: 12.5,
      active_installs: 1,
      countries: 1,
    });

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
        ip_country: "SG",
      }),
    ]);
    expect(merged.installs_merged).toBe(1);
    const overview = await store.overview(NOW);
    expect(overview.installs.total).toBe(1);
    expect(overview.events_24h).toBe(2);
  });

  it("keeps later snapshot-less events on the canonical install via alias", async () => {
    const { store, client } = openStore();
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    await store.ingest([event({ event_id: "00000000-0000-4000-8000-000000000010" })]);

    const started = await store.ingest([
      event({
        event_id: "00000000-0000-4000-8000-000000000011",
        install_id: other,
        type: "app_started",
        occurred_at: NOW - 90,
        received_at: NOW - 90,
      }),
    ]);
    expect(started).toEqual({ accepted: 1, duplicates: 0, installs_merged: 1 });

    // recording_started has no snapshot: it must still resolve through the
    // alias instead of creating a second installation row.
    const recording = await store.ingest([
      event({
        event_id: "00000000-0000-4000-8000-000000000012",
        install_id: other,
        type: "recording_started",
        occurred_at: NOW - 30,
        received_at: NOW - 30,
        snapshot: null,
        username: "alice",
      }),
    ]);
    expect(recording).toEqual({ accepted: 1, duplicates: 0, installs_merged: 0 });

    const installs = await client.execute("SELECT install_id FROM installations");
    expect(installs.rows.map((r) => r[0])).toEqual([INSTALL_A]);
    const events = await client.execute("SELECT DISTINCT install_id FROM events");
    expect(events.rows.map((r) => r[0])).toEqual([INSTALL_A]);
    const alias = await client.execute({
      sql: "SELECT canonical_install_id FROM install_aliases WHERE install_id = ?",
      args: [other],
    });
    expect(alias.rows[0]?.[0]).toBe(INSTALL_A);
  });

  it("merges session-split installs, drops duplicate events and stores the alias", async () => {
    const { store, client } = openStore();
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    const first = event({ event_id: "00000000-0000-4000-8000-000000000030" });
    await store.ingest([first]);

    const dup = event({
      event_id: "00000000-0000-4000-8000-000000000031",
      install_id: other,
    });
    await client.execute({
      sql: `INSERT INTO installations (
              install_id, first_seen_at, last_seen_at, app_version, os, arch, account_count_last)
            VALUES (?, ?, ?, ?, ?, ?, ?)`,
      args: [other, NOW - 60, NOW - 60, "8.3.0", "windows", "x86_64", 1],
    });
    await client.execute({
      sql: `INSERT INTO events (
              event_id, install_id, event_type, occurred_at, received_at,
              app_version, session_id, dedupe_key)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
      args: [
        dup.event_id,
        other,
        dup.type,
        dup.occurred_at,
        dup.received_at,
        dup.app_version,
        dup.session_id,
        eventDedupeKey(dup),
      ],
    });

    const result = await store.dedupeInstalls();
    expect(result).toEqual({ events_removed: 1, installs_merged: 1 });

    const installs = await client.execute("SELECT install_id FROM installations");
    expect(installs.rows.map((r) => r[0])).toEqual([INSTALL_A]);
    const events = await client.execute("SELECT install_id FROM events");
    expect(events.rows.map((r) => r[0])).toEqual([INSTALL_A]);
    const alias = await client.execute({
      sql: "SELECT canonical_install_id FROM install_aliases WHERE install_id = ?",
      args: [other],
    });
    expect(alias.rows[0]?.[0]).toBe(INSTALL_A);
  });

  it("does not merge snapshot-less fragments by country alone", async () => {
    const { store, client } = openStore();
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    await store.ingest([event({ event_id: "00000000-0000-4000-8000-000000000040" })]);
    const dup = event({
      event_id: "00000000-0000-4000-8000-000000000041",
      install_id: other,
      occurred_at: NOW - 60,
      received_at: NOW - 60,
      session_id: "00000000-0000-4000-8000-000000000098",
    });
    await client.execute({
      sql: `INSERT INTO installations (
              install_id, first_seen_at, last_seen_at, app_version, os, arch,
              account_count_last, ip_country, ip_country_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      args: [other, NOW - 60, NOW - 60, "8.3.0", "windows", "x86_64", 1, "SG", NOW - 60],
    });
    await client.execute({
      sql: `INSERT INTO events (
              event_id, install_id, event_type, occurred_at, received_at,
              app_version, session_id, dedupe_key)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
      args: [
        dup.event_id, other, dup.type, dup.occurred_at, dup.received_at,
        dup.app_version, dup.session_id, eventDedupeKey(dup),
      ],
    });

    const result = await store.dedupeInstalls();
    expect(result).toEqual({ events_removed: 0, installs_merged: 0 });
    const installs = await client.execute("SELECT install_id FROM installations ORDER BY install_id");
    expect(installs.rows.map((r) => r[0])).toEqual([INSTALL_A, other]);
    const insights = await store.insights(NOW);
    expect(insights.geography).toEqual({
      countries: [{ country: "SG", installs: 2, active_30d: 2 }],
      unknown_installs: 0,
    });
  });

  it("splits migration 0010/0011 so rollout is safe and then drops last_ip", async () => {
    const sqlite = new DatabaseSync(":memory:");
    const dir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../migrations");
    for (const file of readdirSync(dir).filter((f) => f.endsWith(".sql") && f <= "0009_install_aliases.sql").sort()) {
      sqlite.exec(readFileSync(path.join(dir, file), "utf8"));
    }
    const installCols = () =>
      (sqlite.prepare("PRAGMA table_info(installations)").all() as unknown as { name: string }[]).map((r) => r.name);
    sqlite.prepare("INSERT INTO installations (install_id, first_seen_at, last_seen_at, last_ip, ip_country, last_ip_at) VALUES (?, ?, ?, ?, ?, ?)").run(
      INSTALL_A, NOW - 100, NOW - 10, "203.0.113.10", "SG", NOW - 10,
    );

    sqlite.exec(readFileSync(path.join(dir, "0010_add_ip_country_at.sql"), "utf8"));
    expect(installCols()).toEqual(expect.arrayContaining(["ip_country_at", "last_ip", "last_ip_at"]));
    const backfilled = sqlite.prepare("SELECT ip_country, ip_country_at FROM installations WHERE install_id = ?").get(INSTALL_A) as Record<string, unknown>;
    expect(backfilled).toEqual({ ip_country: "SG", ip_country_at: NOW - 10 });

    // Old Worker still serving during rollout writes raw IP + newer timestamp.
    sqlite.prepare("UPDATE installations SET last_ip = ?, ip_country = ?, last_ip_at = ? WHERE install_id = ?").run(
      "203.0.113.11", "DE", NOW - 5, INSTALL_A,
    );
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    sqlite.prepare("INSERT INTO installations (install_id, first_seen_at, last_seen_at, last_ip, ip_country, last_ip_at) VALUES (?, ?, ?, ?, ?, ?)").run(
      other, NOW - 15, NOW - 5, "203.0.113.12", "NL", NOW - 5,
    );

    sqlite.exec(readFileSync(path.join(dir, "0011_drop_last_ip.sql"), "utf8"));
    const cols = installCols();
    expect(cols).toContain("ip_country_at");
    expect(cols).not.toContain("last_ip");
    expect(cols).not.toContain("last_ip_at");
    const rows = sqlite.prepare("SELECT install_id, ip_country, ip_country_at FROM installations ORDER BY install_id").all() as unknown as Record<string, unknown>[];
    expect(rows).toEqual([
      { install_id: INSTALL_A, ip_country: "DE", ip_country_at: NOW - 5 },
      { install_id: other, ip_country: "NL", ip_country_at: NOW - 5 },
    ]);
    const indexes = (sqlite.prepare("PRAGMA index_list(installations)").all() as unknown as { name: string }[]).map((r) => r.name);
    expect(indexes).not.toContain("idx_installations_last_ip");
  });

  it("forgets aliases, feedback, replies and install-keyed rate buckets", async () => {
    const { store, client } = openStore();
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    await store.ingest([event({ event_id: "00000000-0000-4000-8000-000000000050" })]);
    await client.execute({
      sql: "INSERT INTO install_aliases (install_id, canonical_install_id) VALUES (?, ?)",
      args: [other, INSTALL_A],
    });
    await client.execute({
      sql: "INSERT INTO rate_limits (bucket_key, window_start, count) VALUES (?, ?, ?), (?, ?, ?), (?, ?, ?)",
      args: [`i:${INSTALL_A}`, NOW, 5, `fb:${other}`, NOW, 2, "ip:shortlivedhash", NOW, 9],
    });
    await store.submitFeedback({ install_id: INSTALL_A, category: "bug", message: "Help", created_at: NOW });
    const feedback = await store.feedback(5);
    await store.addFeedbackReply(feedback[0]!.id, "Answered", NOW + 1);

    expect(await store.forgetInstall(other)).toBe(true);
    for (const table of ["installations", "events", "feedback", "feedback_replies", "install_aliases"]) {
      const rs = await client.execute(`SELECT COUNT(*) AS n FROM ${table}`);
      expect(Number(rs.rows[0]?.[0])).toBe(0);
    }
    const rates = await client.execute("SELECT bucket_key FROM rate_limits");
    expect(rates.rows.map((r) => String(r[0]))).toEqual(["ip:shortlivedhash"]);
  });
  it("merges existing duplicate installations and re-keys their events via dedupeInstalls()", async () => {
    const { store, client } = openStore();
    const other = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
    const snap = JSON.stringify(event().snapshot);
    const installSql = `INSERT INTO installations (
        install_id, first_seen_at, last_seen_at, last_heartbeat_at, last_session_id,
        app_version, os, arch, account_count_last, snapshot_json, snapshot_at,
        ip_country, ip_country_at, machine_key)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`;
    await client.batch(
      [
        {
          sql: installSql,
          args: [INSTALL_A, NOW - 1000, NOW - 1000, NOW - 1000, "session-a",
            "8.2.9", "windows", "x86_64", 1, snap, NOW - 1000,
            "PH", NOW - 1000, null],
        },
        {
          sql: installSql,
          args: [other, NOW - 500, NOW - 500, NOW - 500, "session-b",
            "8.3.0", "windows", "x86_64", 2, snap, NOW - 500,
            "PH", NOW - 500, null],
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

  async function explain(client: Client, sql: string, args: (string | number | null)[] = []): Promise<string[]> {
    const rs = await client.execute({ sql: `EXPLAIN QUERY PLAN ${sql}`, args });
    return rs.rows.map((row) => String(row[rs.columns.indexOf("detail")]));
  }

  function insertEventSql(
    eventId: string,
    type: string,
    occurredAt: number,
    extra: {
      duration_sec?: number | null;
      recording_seconds?: number | null;
      file_size_mb?: number | null;
      error_kind?: string | null;
      error_stage?: string | null;
      error_detail?: string | null;
    } = {},
  ) {
    return {
      sql: `INSERT INTO events (
              event_id, install_id, event_type, occurred_at, received_at,
              duration_sec, recording_seconds, file_size_mb,
              error_kind, error_stage, error_detail, dedupe_key)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      args: [
        eventId, INSTALL_A, type, occurredAt, occurredAt,
        extra.duration_sec ?? null,
        extra.recording_seconds ?? null,
        extra.file_size_mb ?? null,
        extra.error_kind ?? null,
        extra.error_stage ?? null,
        extra.error_detail ?? null,
        `dedupe-${eventId}`,
      ] as (string | number | null)[],
    };
  }

  it("applies migration 0008 and uses its covering indexes for dashboard range scans", async () => {
    const { client } = openStore();
    const indexes = await client.execute(
      "SELECT name FROM sqlite_master WHERE type = 'index' AND name IN ('idx_events_series', 'idx_events_error_group') ORDER BY name",
    );
    expect(indexes.rows.map((r) => String(r[0]))).toEqual(["idx_events_error_group", "idx_events_series"]);

    const dayAgo = NOW - 86400;
    const seriesPlan = await explain(
      client,
      `SELECT CAST(occurred_at / ? AS INTEGER) * CAST(? AS INTEGER) AS bucket,
              COUNT(*) AS total, COUNT(DISTINCT install_id) AS active_installs,
              COALESCE(SUM(event_type = 'recording_started'), 0) AS recordings_started
       FROM events WHERE occurred_at >= ? GROUP BY bucket ORDER BY bucket`,
      [86400, 86400, dayAgo],
    );
    expect(seriesPlan.join(" ")).toContain("COVERING INDEX idx_events_series");
    expect(seriesPlan.join(" ")).not.toContain("TABLE events");

    const dayPlan = await explain(
      client,
      `SELECT COUNT(*) AS events,
              COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN file_size_mb END), 0) AS total_mb
       FROM events WHERE occurred_at >= ?`,
      [dayAgo],
    );
    expect(dayPlan.join(" ")).toContain("COVERING INDEX idx_events_series");

    // With table statistics available the planner chooses the covering error
    // index instead of idx_events_type_time + per-row table lookups.
    await client.execute({
      sql: "INSERT INTO installations (install_id, first_seen_at, last_seen_at) VALUES (?, ?, ?)",
      args: [INSTALL_A, NOW - 100, NOW - 100],
    });
    await client.execute(insertEventSql("e1", "app_error", NOW - 10, { error_kind: "net", error_detail: "timeout" }));
    await client.execute("ANALYZE");
    const errorPlan = await explain(
      client,
      `SELECT COALESCE(error_kind, 'other') AS error_kind,
              MAX(COALESCE(error_stage, 'app')) AS error_stage,
              NULLIF(NULLIF(error_detail, ''), 'unclassified') AS error_detail,
              COUNT(*) AS count, MAX(occurred_at) AS last_seen_at
       FROM events
       WHERE occurred_at >= ? AND event_type IN ('app_error', 'recording_failed')
       GROUP BY COALESCE(error_kind, 'other'), NULLIF(NULLIF(error_detail, ''), 'unclassified')
       ORDER BY count DESC LIMIT ?`,
      [dayAgo, 20],
    );
    expect(errorPlan.join(" ")).toContain("COVERING INDEX idx_events_error_group");
  });

  it("overview returns numerically identical metrics to the six-scan version", async () => {
    const { store, client } = openStore();

    // Reference implementation of the pre-optimization overview queries.
    const one = async (sql: string, args: (string | number | null)[] = []) => {
      const rs = await client.execute({ sql, args });
      const obj: Record<string, unknown> = {};
      rs.columns.forEach((c, i) => { obj[c] = rs.rows[0]?.[i]; });
      return obj;
    };
    const ref = (row: Record<string, unknown>, key: string) =>
      typeof row[key] === "number" && Number.isFinite(row[key]) ? (row[key] as number) : 0;

    const referenceOverview = async (now: number) => {
      const dayAgo = now - 86400;
      const weekAgo = now - 7 * 86400;
      const inst = await one(
        `SELECT COUNT(*) AS total,
                COALESCE(SUM(last_seen_at >= ?), 0) AS active_1h,
                COALESCE(SUM(last_seen_at >= ?), 0) AS active_24h,
                COALESCE(SUM(last_seen_at >= ?), 0) AS active_7d,
                COALESCE(SUM(last_seen_at >= ?), 0) AS active_30d
         FROM installations`,
        [now - 3600, dayAgo, weekAgo, now - 30 * 86400],
      );
      const events24h = ref(await one("SELECT COUNT(*) AS n FROM events WHERE occurred_at >= ?", [dayAgo]), "n");
      const errors24h = ref(
        await one("SELECT COUNT(*) AS n FROM events WHERE occurred_at >= ? AND event_type IN ('app_error', 'recording_failed')", [dayAgo]),
        "n",
      );
      const recordingCounts = async (since: number) => {
        const row = await one(
          `SELECT COALESCE(SUM(event_type = 'recording_started'), 0) AS started,
                  COALESCE(SUM(event_type = 'recording_completed'), 0) AS completed,
                  COALESCE(SUM(event_type = 'recording_failed'), 0) AS failed,
                  COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN recording_seconds END), 0) AS seconds,
                  COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN file_size_mb END), 0) AS total_mb
           FROM events WHERE occurred_at >= ?`,
          [since],
        );
        const completed = ref(row, "completed");
        const failed = ref(row, "failed");
        const seconds = ref(row, "seconds");
        const decided = completed + failed;
        return {
          started: ref(row, "started"),
          completed,
          failed,
          seconds: Math.round(seconds * 1000) / 1000,
          avg_seconds: completed ? seconds / completed : null,
          success_rate: decided ? completed / decided : null,
          total_mb: Math.round(ref(row, "total_mb") * 1000) / 1000,
        };
      };
      const rec7 = await recordingCounts(weekAgo);
      const rec24 = await recordingCounts(dayAgo);
      const avgSession = (await one(
        "SELECT AVG(duration_sec) AS avg_s FROM events WHERE event_type = 'app_shutdown' AND occurred_at >= ? AND duration_sec IS NOT NULL",
        [weekAgo],
      )).avg_s;
      return {
        generated_at: now,
        installs: {
          total: ref(inst, "total"),
          active_24h: ref(inst, "active_24h"),
          active_7d: ref(inst, "active_7d"),
          active_30d: ref(inst, "active_30d"),
          active_1h: ref(inst, "active_1h"),
        },
        events_24h: events24h,
        heartbeats_24h: ref(await one("SELECT COUNT(*) AS n FROM events WHERE occurred_at >= ? AND event_type = 'heartbeat'", [dayAgo]), "n"),
        sessions_24h: ref(await one("SELECT COUNT(*) AS n FROM events WHERE occurred_at >= ? AND event_type = 'app_started'", [dayAgo]), "n"),
        recordings_24h: { started: rec24.started, completed: rec24.completed, failed: rec24.failed, success_rate: rec24.success_rate },
        recordings_7d: rec7,
        errors_24h: errors24h,
        error_rate_24h: events24h ? errors24h / events24h : null,
        avg_session_seconds_7d: typeof avgSession === "number" && Number.isFinite(avgSession) ? avgSession : null,
      };
    };

    expect(await store.overview(NOW)).toEqual(await referenceOverview(NOW));

    await client.execute({
      sql: "INSERT INTO installations (install_id, first_seen_at, last_seen_at) VALUES (?, ?, ?)",
      args: [INSTALL_A, NOW - 8 * 86400, NOW - 100],
    });
    const rows = [
      insertEventSql("e01", "heartbeat", NOW - 3600),
      insertEventSql("e02", "heartbeat", NOW - 100),
      insertEventSql("e03", "app_started", NOW - 7200),
      insertEventSql("e04", "app_shutdown", NOW - 7000, { duration_sec: 180 }),
      insertEventSql("e05", "recording_started", NOW - 6000),
      insertEventSql("e06", "recording_started", NOW - 5000),
      insertEventSql("e07", "recording_completed", NOW - 4500, { recording_seconds: 100.1234, file_size_mb: 12.3456 }),
      insertEventSql("e08", "recording_completed", NOW - 4000, { recording_seconds: 50.5, file_size_mb: 3.25 }),
      insertEventSql("e09", "recording_completed", NOW - 3500, { recording_seconds: 0.0004, file_size_mb: 0.0004 }),
      insertEventSql("e10", "recording_failed", NOW - 3000, { error_kind: "network", error_stage: "download", error_detail: "timeout" }),
      insertEventSql("e11", "app_error", NOW - 2500, { error_kind: "network", error_detail: "timeout" }),
      insertEventSql("e12", "recording_started", NOW - 2 * 86400),
      insertEventSql("e13", "recording_completed", NOW - 2 * 86400 - 10, { recording_seconds: 20.1111, file_size_mb: 1.5 }),
      insertEventSql("e14", "recording_completed", NOW - 3 * 86400, { recording_seconds: 10, file_size_mb: 0.5 }),
      insertEventSql("e15", "recording_failed", NOW - 4 * 86400, { error_kind: "disk", error_stage: "write", error_detail: "full" }),
      insertEventSql("e16", "app_shutdown", NOW - 5 * 86400, { duration_sec: 120 }),
      insertEventSql("e17", "recording_completed", NOW - 9 * 86400, { recording_seconds: 9999, file_size_mb: 9999 }),
      insertEventSql("e18", "app_shutdown", NOW - 9 * 86400, { duration_sec: 9999 }),
    ];
    for (const row of rows) await client.execute(row);

    const overview = await store.overview(NOW);
    expect(overview).toEqual(await referenceOverview(NOW));
    expect(overview.installs).toEqual({ total: 1, active_1h: 1, active_24h: 1, active_7d: 1, active_30d: 1 });
    expect(overview.events_24h).toBe(11);
    expect(overview.errors_24h).toBe(2);
    expect(overview.error_rate_24h).toBe(2 / 11);
    expect(overview.heartbeats_24h).toBe(2);
    expect(overview.sessions_24h).toBe(1);
    expect(overview.recordings_24h).toEqual({ started: 2, completed: 3, failed: 1, success_rate: 0.75 });
    expect(overview.recordings_7d).toEqual({
      started: 3, completed: 5, failed: 2,
      seconds: 180.735, avg_seconds: 180.7349 / 5, success_rate: 5 / 7,
      total_mb: 17.596,
    });
    expect(overview.avg_session_seconds_7d).toBe(150);
  });
});
