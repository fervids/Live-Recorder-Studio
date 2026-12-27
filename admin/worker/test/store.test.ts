import { describe, expect, it } from "vitest";
import { D1Store } from "../src/store";
import type { D1Like, D1Prepared } from "../src/types";

describe("D1Store.series", () => {
  it("buckets with integer division (D1 binds JS numbers as REAL)", async () => {
    const seen: { sql: string; binds: unknown[] }[] = [];
    const prepared: D1Prepared = {
      bind: (...values: unknown[]) => {
        seen[seen.length - 1]!.binds = values;
        return prepared;
      },
      all: async <T = Record<string, unknown>>() => ({
        results: [
          {
            bucket: 1797206400, total: 3, active_installs: 2,
            recordings_started: 1, recordings_completed: 1, recordings_failed: 0,
            errors: 0, heartbeats: 2,
          },
        ] as unknown as T[],
      }),
      first: async () => null,
      run: async () => ({}),
    };
    const db: D1Like = {
      prepare: (sql: string) => {
        seen.push({ sql, binds: [] });
        return prepared;
      },
      batch: async () => [],
    };

    const rows = await new D1Store(db).series(1796601600, 86400);

    expect(seen).toHaveLength(1);
    expect(seen[0]!.sql).toContain("CAST(occurred_at / ? AS INTEGER) * CAST(? AS INTEGER)");
    expect(seen[0]!.binds).toEqual([86400, 86400, 1796601600]);
    expect(rows).toEqual([
      {
        bucket: 1797206400, total: 3, active_installs: 2,
        recordings_started: 1, recordings_completed: 1, recordings_failed: 0,
        errors: 0, heartbeats: 2,
      },
    ]);
  });
});

describe("D1Store.feedback", () => {
  it("derives version/os from the installation row and reads newest first with a limit", async () => {
    const seen: { sql: string; binds: unknown[] }[] = [];
    let installRow: Record<string, unknown> | null = { app_version: "7.8.1", os: "windows" };
    const prepared: D1Prepared = {
      bind: (...values: unknown[]) => {
        seen[seen.length - 1]!.binds = values;
        return prepared;
      },
      all: async <T = Record<string, unknown>>() => ({
        results: [
          {
            id: 2, install_short: "aaaaaaaa", category: "idea",
            message: "Please add a dark theme", app_version: "7.8.1", os: "windows",
            created_at: 1800000060, reply_count: 2, last_reply_at: 1800000090,
          },
          {
            id: 1, install_short: "bbbbbbbb", category: "bug",
            message: "Unknown version message", app_version: null, os: null,
            created_at: 1800000000, reply_count: 0, last_reply_at: null,
          },
        ] as unknown as T[],
      }),
      first: async <T = Record<string, unknown>>() => installRow as T | null,
      run: async () => ({}),
    };
    const db: D1Like = {
      prepare: (sql: string) => {
        seen.push({ sql, binds: [] });
        return prepared;
      },
      batch: async () => [],
    };
    const store = new D1Store(db);

    await store.submitFeedback({
      install_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
      category: "idea",
      message: "Please add a dark theme",
      created_at: 1800000060,
    });
    expect(seen[0]!.sql).toContain("FROM installations WHERE install_id = ?");
    expect(seen[1]!.sql).toContain("INSERT INTO feedback");
    expect(seen[1]!.binds).toEqual([
      "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
      "idea",
      "Please add a dark theme",
      "7.8.1",
      "windows",
      1800000060,
    ]);

    installRow = null;
    await store.submitFeedback({
      install_id: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
      category: "bug",
      message: "Unknown version message",
      created_at: 1800000000,
    });
    expect(seen[3]!.binds).toEqual([
      "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
      "bug",
      "Unknown version message",
      null,
      null,
      1800000000,
    ]);

    const rows = await store.feedback(2);
    expect(seen[4]!.sql).toContain("ORDER BY f.created_at DESC, f.id DESC LIMIT ?");
    expect(seen[4]!.sql).toContain("FROM feedback_replies GROUP BY feedback_id");
    expect(seen[4]!.binds).toEqual([2]);
    expect(rows).toEqual([
      {
        id: 2, install_short: "aaaaaaaa", category: "idea",
        message: "Please add a dark theme", app_version: "7.8.1", os: "windows",
        created_at: 1800000060, reply_count: 2, last_reply_at: 1800000090,
      },
      {
        id: 1, install_short: "bbbbbbbb", category: "bug",
        message: "Unknown version message", app_version: null, os: null,
        created_at: 1800000000, reply_count: 0, last_reply_at: null,
      },
    ]);
  });
});

describe("D1Store replies", () => {
  const INSTALL_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";

  function makeDb(overrides: {
    first?: () => Record<string, unknown> | null;
    all?: () => Record<string, unknown>[];
    batches?: unknown[][];
    changes?: number;
  } = {}) {
    const seen: { sql: string; binds: unknown[] }[] = [];
    const batches: unknown[][] = [];
    const db: D1Like = {
      prepare: (sql: string) => {
        seen.push({ sql, binds: [] });
        const record = seen[seen.length - 1]!;
        const prepared: D1Prepared & { sql: string } = {
          sql,
          bind: (...values: unknown[]) => {
            record.binds = values;
            return prepared;
          },
          all: async <T = Record<string, unknown>>() => ({
            results: (overrides.all ? overrides.all() : []) as unknown as T[],
          }),
          first: async <T = Record<string, unknown>>() =>
            (overrides.first ? overrides.first() : null) as T | null,
          run: async () => ({ meta: { changes: overrides.changes ?? 1, last_row_id: 7 } }),
        };
        return prepared;
      },
      batch: async (statements) => {
        batches.push(statements as unknown[]);
        return overrides.batches ?? statements.map(() => ({ meta: { changes: 1 } }));
      },
    };
    return { db, seen, batches };
  }

  it("inserts a reply with the feedback row's install_id and returns the ReplyItem", async () => {
    const { db, seen } = makeDb({ first: () => ({ install_id: INSTALL_A }) });
    const store = new D1Store(db);
    const reply = await store.addFeedbackReply(3, "https://example.com/help", 1800000120);
    expect(reply).toEqual({ id: 7, feedback_id: 3, message: "https://example.com/help", created_at: 1800000120 });
    expect(seen[0]!.sql).toBe("SELECT install_id FROM feedback WHERE id = ?");
    expect(seen[0]!.binds).toEqual([3]);
    expect(seen[1]!.sql).toContain("INSERT INTO feedback_replies (feedback_id, install_id, message, created_at)");
    expect(seen[1]!.binds).toEqual([3, INSTALL_A, "https://example.com/help", 1800000120]);
  });

  it("returns null when the feedback row is missing", async () => {
    const { db, seen } = makeDb();
    expect(await new D1Store(db).addFeedbackReply(99, "Hello", 1800000120)).toBeNull();
    expect(seen).toHaveLength(1);
  });

  it("reads at most 25 replies for one install newest first", async () => {
    const { db, seen } = makeDb({
      all: () => [
        { id: 2, feedback_id: 3, message: "Latest", created_at: 1800000120 },
        { id: 1, feedback_id: 1, message: "Earlier", created_at: 1800000000 },
      ],
    });
    const rows = await new D1Store(db).repliesForInstall(INSTALL_A);
    expect(seen[0]!.sql).toContain("WHERE install_id = ? ORDER BY created_at DESC, id DESC LIMIT ?");
    expect(seen[0]!.binds).toEqual([INSTALL_A, 25]);
    expect(rows).toEqual([
      { id: 2, feedback_id: 3, message: "Latest", created_at: 1800000120 },
      { id: 1, feedback_id: 1, message: "Earlier", created_at: 1800000000 },
    ]);
  });

  it("erases replies on forget and counts pruned replies", async () => {
    const { db, seen, batches } = makeDb({ changes: 4, first: () => ({ n: 1 }) });
    const store = new D1Store(db);
    expect(await store.forgetInstall(INSTALL_A)).toBe(true);
    expect(batches[0]!.map((s) => (s as D1Prepared & { sql?: string }).sql ?? "")).toContain(
      "DELETE FROM feedback_replies WHERE install_id = ?",
    );

    const pruned = await store.prune(1800000000, 1799988000);
    expect(pruned).toEqual({ eventsDeleted: 4, rateDeleted: 4, feedbackDeleted: 4, repliesDeleted: 4 });
    expect(seen.map((s) => s.sql)).toContain("DELETE FROM feedback_replies WHERE created_at < ?");
  });
});
