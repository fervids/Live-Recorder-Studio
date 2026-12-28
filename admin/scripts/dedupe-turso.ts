// Backfill dedupe keys, remove duplicate events and merge duplicate
// installations in the Turso/libSQL database.
//
// Usage:
//   npm run db:dedupe:turso

import { createClient } from "@libsql/client/web";
import { D1Store } from "../worker/src/store";
import { TursoDatabase } from "../worker/src/turso";
import { tursoConfig } from "./env.mjs";

const { url, authToken } = tursoConfig();
const client = createClient({ url, authToken });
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
    `pass ${pass}: removed ${result.events_removed} event(s), merged ${result.installs_merged} install(s), ` +
      `${left} event(s) left without dedupe_key`,
  );
  if (left === 0) break;
}

const installs = await client.execute("SELECT COUNT(*) AS n FROM installations");
const events = await client.execute("SELECT COUNT(*) AS n FROM events");
const dupGroups = await client.execute(
  `SELECT COUNT(*) AS n FROM (
     SELECT machine_key FROM installations WHERE machine_key IS NOT NULL
     GROUP BY machine_key HAVING COUNT(*) > 1
   )`,
);
console.log(
  `total: removed ${removed} event(s), merged ${merged} installation(s); ` +
    `${installs.rows[0]?.n} installation(s), ${events.rows[0]?.n} event(s), ` +
    `${dupGroups.rows[0]?.n} duplicate machine group(s)`,
);
