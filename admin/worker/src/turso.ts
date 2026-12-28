// libSQL/Turso adapter for the D1-shaped Store.
//
// The telemetry Worker was written against Cloudflare D1 (D1Like in types.ts).
// Turso speaks the same SQLite dialect over the libSQL HTTP protocol, so
// wrapping @libsql/client in the tiny D1Like surface lets D1Store run unchanged
// while avoiding D1's free-tier daily row-read limit.
//
// Configure with:
//   wrangler secret put TURSO_DATABASE_URL   # libsql://<db>-<org>.<region>.turso.io
//   wrangler secret put TURSO_AUTH_TOKEN
// When TURSO_DATABASE_URL is set it takes precedence over the D1 binding.

import { createClient } from "@libsql/client/web";
import type { Client, InValue, ResultSet } from "@libsql/client/web";
import { D1Store } from "./store";
import type { D1Like, D1Prepared, Env, Store } from "./types";

interface Statement {
  sql: string;
  args: InValue[];
}

function rowsOf<T>(rs: ResultSet): T[] {
  return rs.rows.map((row) => {
    const out: Record<string, unknown> = {};
    for (let i = 0; i < rs.columns.length; i++) {
      const column = rs.columns[i];
      if (column !== undefined) out[column] = row[i];
    }
    return out as T;
  });
}

function metaOf(rs: ResultSet): { changes: number; last_row_id: number } {
  return {
    changes: rs.rowsAffected,
    last_row_id: rs.lastInsertRowid === undefined ? 0 : Number(rs.lastInsertRowid),
  };
}

function resultOf(rs: ResultSet) {
  return { success: true, results: rowsOf<Record<string, unknown>>(rs), meta: metaOf(rs) };
}

class TursoPrepared implements D1Prepared {
  constructor(
    private readonly client: Client,
    private readonly sql: string,
    private readonly args: InValue[] = [],
  ) {}

  bind(...values: unknown[]): D1Prepared {
    return new TursoPrepared(this.client, this.sql, values as InValue[]);
  }

  statement(): Statement {
    return { sql: this.sql, args: this.args };
  }

  private execute(): Promise<ResultSet> {
    return this.client.execute({ sql: this.sql, args: this.args });
  }

  async all<T = Record<string, unknown>>(): Promise<{ results: T[] }> {
    return { results: rowsOf<T>(await this.execute()) };
  }

  async first<T = Record<string, unknown>>(): Promise<T | null> {
    const rows = rowsOf<T>(await this.execute());
    return rows[0] ?? null;
  }

  async run(): Promise<unknown> {
    return resultOf(await this.execute());
  }
}

export class TursoDatabase implements D1Like {
  constructor(private readonly client: Client) {}

  prepare(sql: string): D1Prepared {
    return new TursoPrepared(this.client, sql);
  }

  async batch(statements: D1Prepared[]): Promise<unknown[]> {
    if (!statements.length) return [];
    const compiled = statements.map((stmt) => {
      if (!(stmt instanceof TursoPrepared)) {
        throw new TypeError("TursoDatabase.batch requires statements created by TursoDatabase.prepare");
      }
      return stmt.statement();
    });
    const results = await this.client.batch(compiled, "write");
    return results.map(resultOf);
  }
}

/** Pick the database backend for this request: Turso when configured, else D1. */
export function createStore(env: Env, makeClient: typeof createClient = createClient): Store | null {
  if (env.TURSO_DATABASE_URL) {
    const client = makeClient({ url: env.TURSO_DATABASE_URL, authToken: env.TURSO_AUTH_TOKEN });
    return new D1Store(new TursoDatabase(client));
  }
  return env.DB ? new D1Store(env.DB) : null;
}
