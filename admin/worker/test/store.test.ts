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
