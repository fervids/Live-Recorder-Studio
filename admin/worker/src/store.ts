// D1-backed Store. The `events` table is the source of truth for every
// metric; `installations` holds only last-seen/version roll-up per install.

import { eventDedupeKey, machineKey, machineKeyFromRow } from "./dedupe";
import { MAX_REPLIES } from "./types";
import { FEEDBACK_CATEGORIES, SNAPSHOT_ENUM_FIELDS, SNAPSHOT_NUMERIC_BOUNDS, SNAPSHOT_TEXT_FIELDS } from "./validate";
import type {
  D1Like,
  D1Prepared,
  DedupeResult,
  DistributionRow,
  ErrorGroupRow,
  FeedbackCategory,
  FeedbackItem,
  FeedRow,
  HealthDiag,
  IngestResult,
  InstallationRow,
  Insights,
  Overview,
  ReplyItem,
  SeriesRow,
  Store,
  ValidEvent,
  ValidFeedback,
  VersionRow,
} from "./types";

const DAY_S = 86400;

function num(row: Record<string, unknown> | null | undefined, key: string, fallback = 0): number {
  const value = row?.[key];
  return typeof value === "number" && Number.isFinite(value) ? value : fallback;
}

function fmtRoundPct(value: number | null): string {
  return `${Math.round((value ?? 0) * 100)}%`;
}

function changesOf(result: unknown): number {
  const meta = (result as { meta?: { changes?: unknown } } | null)?.meta;
  return typeof meta?.changes === "number" ? meta.changes : 0;
}

function lastRowId(result: unknown): number {
  return num((result as { meta?: Record<string, unknown> } | null)?.meta, "last_row_id");
}

export class D1Store implements Store {
  constructor(private db: D1Like) {}

  async ping(): Promise<boolean> {
    try {
      await this.db.prepare("SELECT 1 AS ok").first();
      return true;
    } catch {
      return false;
    }
  }

  async ingest(events: ValidEvent[]): Promise<IngestResult> {
    if (!events.length) return { accepted: 0, duplicates: 0, installs_merged: 0 };

    // A machine that regenerates its local install UUID (reinstall, cleared
    // app data, opt-out) would otherwise show up as a second installation.
    // Merge into the oldest installation with the same machine fingerprint.
    const canonical = new Map<string, string>();
    const keysToCheck = new Set<string>();
    for (const e of events) {
      const key = machineKey(e.snapshot);
      if (key) keysToCheck.add(key);
    }
    for (const key of keysToCheck) {
      const { results } = await this.db
        .prepare(
          "SELECT install_id FROM installations WHERE machine_key = ? ORDER BY first_seen_at ASC, install_id ASC LIMIT 1",
        )
        .bind(key)
        .all<Record<string, unknown>>();
      const canonicalId = typeof results[0]?.install_id === "string" ? results[0].install_id : null;
      if (!canonicalId) continue;
      for (const e of events) {
        if (e.install_id !== canonicalId && machineKey(e.snapshot) === key) {
          canonical.set(e.install_id, canonicalId);
        }
      }
    }

    const statements: D1Prepared[] = [];
    const eventIndexes: number[] = [];
    const seenEventIds = new Set<string>();
    const seenKeys = new Set<string>();
    let batchDuplicates = 0;

    for (const e of events) {
      const installId = canonical.get(e.install_id) ?? e.install_id;
      const ev: ValidEvent = installId === e.install_id ? e : { ...e, install_id: installId };
      const dedupeKey = eventDedupeKey(ev);
      if (seenEventIds.has(ev.event_id) || seenKeys.has(dedupeKey)) {
        batchDuplicates++;
        continue;
      }
      seenEventIds.add(ev.event_id);
      seenKeys.add(dedupeKey);
      statements.push(this.installationUpsert(ev, machineKey(ev.snapshot)));
      statements.push(this.eventInsert(ev, dedupeKey));
      eventIndexes.push(statements.length - 1);
    }
    if (!statements.length) {
      return { accepted: 0, duplicates: batchDuplicates, installs_merged: canonical.size };
    }

    const results = await this.db.batch(statements);
    let accepted = 0;
    let dbDuplicates = 0;
    for (const idx of eventIndexes) {
      if (changesOf(results[idx]) > 0) accepted++;
      else dbDuplicates++;
    }

    // Re-key any older events of merged installs before deleting the rows.
    for (const [dupId, canonicalId] of canonical) {
      await this.db
        .prepare("UPDATE OR IGNORE events SET install_id = ? WHERE install_id = ?")
        .bind(canonicalId, dupId)
        .run();
      await this.db.prepare("DELETE FROM events WHERE install_id = ?").bind(dupId).run();
      await this.db.prepare("DELETE FROM installations WHERE install_id = ?").bind(dupId).run();
    }

    return {
      accepted,
      duplicates: batchDuplicates + dbDuplicates,
      installs_merged: canonical.size,
    };
  }

  private installationUpsert(e: ValidEvent, mKey: string | null) {
    return this.db
      .prepare(
        `INSERT INTO installations (
           install_id, first_seen_at, last_seen_at, last_heartbeat_at,
           last_session_id, app_version, os, arch, account_count_last,
           snapshot_json, snapshot_at, last_ip, ip_country, last_ip_at, machine_key)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
           last_ip = CASE
             WHEN excluded.last_ip IS NULL THEN last_ip
             ELSE excluded.last_ip
           END,
           ip_country = CASE
             WHEN excluded.last_ip IS NULL THEN ip_country
             ELSE excluded.ip_country
           END,
           last_ip_at = CASE
             WHEN excluded.last_ip IS NULL THEN last_ip_at
             ELSE excluded.last_ip_at
           END,
           machine_key = CASE
             WHEN excluded.machine_key IS NULL THEN machine_key
             ELSE excluded.machine_key
           END`,
      )
      .bind(
        e.install_id,
        e.occurred_at,
        e.occurred_at,
        e.type === "heartbeat" ? e.occurred_at : null,
        e.session_id,
        e.app_version,
        e.os,
        e.arch,
        e.account_count,
        e.snapshot ? JSON.stringify(e.snapshot) : null,
        e.snapshot ? e.occurred_at : null,
        e.client_ip,
        e.ip_country,
        e.client_ip ? e.received_at : null,
        mKey,
      );
  }

  private eventInsert(e: ValidEvent, dedupeKey: string) {
    return this.db
      .prepare(
        `INSERT OR IGNORE INTO events (
           event_id, install_id, event_type, occurred_at, received_at,
           app_version, os, arch, session_id, duration_sec,
           recording_seconds, file_size_mb, automatic,
           concurrent_recordings, account_count, error_kind, error_stage,
           error_detail, cdn_index, cdn_count, snapshot_json, username, dedupe_key)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      )
      .bind(
        e.event_id, e.install_id, e.type, e.occurred_at, e.received_at,
        e.app_version, e.os, e.arch, e.session_id, e.duration_sec,
        e.recording_seconds, e.file_size_mb, e.automatic,
        e.concurrent_recordings, e.account_count, e.error_kind, e.error_stage,
        e.error_detail, e.cdn_index, e.cdn_count,
        e.snapshot ? JSON.stringify(e.snapshot) : null,
        e.username,
        dedupeKey,
      );
  }

  // Backfill for rows written before migration 0005: assign dedupe keys,
  // remove duplicate events, then merge installations with the same machine.
  async dedupeInstalls(): Promise<DedupeResult> {
    let eventsRemoved = 0;
    for (let pass = 0; pass < 20; pass++) {
      const { results } = await this.db
        .prepare(
          `SELECT id, install_id, event_type, occurred_at, error_kind, error_stage,
                  error_detail, username, recording_seconds, file_size_mb, automatic
           FROM events WHERE dedupe_key IS NULL ORDER BY id ASC LIMIT 50`,
        )
        .all<Record<string, unknown>>();
      if (!results.length) break;
      const statements: D1Prepared[] = [];
      for (const r of results) {
        const key = eventDedupeKey({
          install_id: String(r.install_id),
          type: r.event_type as ValidEvent["type"],
          occurred_at: num(r, "occurred_at"),
          error_kind: (r.error_kind as string | null) ?? null,
          error_stage: (r.error_stage as string | null) ?? null,
          error_detail: (r.error_detail as string | null) ?? null,
          username: (r.username as string | null) ?? null,
          recording_seconds: typeof r.recording_seconds === "number" ? r.recording_seconds : null,
          file_size_mb: typeof r.file_size_mb === "number" ? r.file_size_mb : null,
          automatic: typeof r.automatic === "number" ? r.automatic : null,
        } as ValidEvent);
        statements.push(
          this.db.prepare("UPDATE OR IGNORE events SET dedupe_key = ? WHERE id = ? AND dedupe_key IS NULL")
            .bind(key, num(r, "id")),
          this.db.prepare("DELETE FROM events WHERE id = ? AND dedupe_key IS NULL")
            .bind(num(r, "id")),
        );
      }
      const out = await this.db.batch(statements);
      for (let i = 0; i < results.length; i++) {
        if (changesOf(out[i * 2 + 1]) > 0) eventsRemoved++;
      }
      if (results.length < 50) break;
    }

    const { results: installs } = await this.db
      .prepare(
        `SELECT install_id, first_seen_at, last_seen_at, last_heartbeat_at,
                last_session_id, app_version, os, arch, account_count_last,
                snapshot_json, snapshot_at, last_ip, ip_country, last_ip_at, machine_key
         FROM installations ORDER BY first_seen_at ASC, install_id ASC`,
      )
      .all<Record<string, unknown>>();
    const byMachine = new Map<string, Record<string, unknown>>();
    let installsMerged = 0;
    for (const row of installs) {
      // Recompute from the snapshot when possible so existing rows pick up
      // the current fingerprint version after a machineKey change.
      const computed = machineKeyFromRow(row.snapshot_json);
      const key = computed ?? (typeof row.machine_key === "string" && row.machine_key ? row.machine_key : null);
      if (!key) continue;
      const canonical = byMachine.get(key);
      if (!canonical) {
        if (row.machine_key !== key) {
          await this.db.prepare("UPDATE installations SET machine_key = ? WHERE install_id = ?")
            .bind(key, String(row.install_id)).run();
        }
        byMachine.set(key, row);
        continue;
      }
      const dupId = String(row.install_id);
      const canonId = String(canonical.install_id);
      await this.db.prepare("UPDATE OR IGNORE events SET install_id = ? WHERE install_id = ?")
        .bind(canonId, dupId).run();
      await this.db.prepare("DELETE FROM events WHERE install_id = ?").bind(dupId).run();
      await this.db
        .prepare(
          `UPDATE installations SET
             first_seen_at = MIN(first_seen_at, ?),
             last_seen_at = MAX(last_seen_at, ?),
             last_heartbeat_at = CASE
               WHEN ? IS NULL THEN last_heartbeat_at
               ELSE MAX(COALESCE(last_heartbeat_at, 0), ?)
             END,
             app_version = COALESCE(?, app_version),
             os = COALESCE(?, os),
             arch = COALESCE(?, arch),
             account_count_last = COALESCE(?, account_count_last),
             snapshot_json = CASE
               WHEN ? IS NULL THEN snapshot_json
               WHEN snapshot_at IS NULL OR ? >= snapshot_at THEN ?
               ELSE snapshot_json
             END,
             snapshot_at = CASE
               WHEN ? IS NULL THEN snapshot_at
               WHEN snapshot_at IS NULL OR ? >= snapshot_at THEN ?
               ELSE snapshot_at
             END,
             last_ip = CASE
               WHEN ? IS NULL THEN last_ip
               WHEN last_ip_at IS NULL OR ? >= last_ip_at THEN ?
               ELSE last_ip
             END,
             ip_country = CASE
               WHEN ? IS NULL THEN ip_country
               WHEN last_ip_at IS NULL OR ? >= last_ip_at THEN ?
               ELSE ip_country
             END,
             last_ip_at = CASE
               WHEN ? IS NULL THEN last_ip_at
               ELSE MAX(COALESCE(last_ip_at, 0), ?)
             END
           WHERE install_id = ?`,
        )
        .bind(
          num(row, "first_seen_at"),
          num(row, "last_seen_at"),
          typeof row.last_heartbeat_at === "number" ? row.last_heartbeat_at : null,
          typeof row.last_heartbeat_at === "number" ? row.last_heartbeat_at : null,
          (row.app_version as string | null) ?? null,
          (row.os as string | null) ?? null,
          (row.arch as string | null) ?? null,
          typeof row.account_count_last === "number" ? row.account_count_last : null,
          (row.snapshot_json as string | null) ?? null,
          typeof row.snapshot_at === "number" ? row.snapshot_at : null,
          (row.snapshot_json as string | null) ?? null,
          typeof row.snapshot_at === "number" ? row.snapshot_at : null,
          typeof row.snapshot_at === "number" ? row.snapshot_at : null,
          typeof row.snapshot_at === "number" ? row.snapshot_at : null,
          (row.last_ip as string | null) ?? null,
          typeof row.last_ip_at === "number" ? row.last_ip_at : null,
          (row.last_ip as string | null) ?? null,
          (row.ip_country as string | null) ?? null,
          typeof row.last_ip_at === "number" ? row.last_ip_at : null,
          (row.ip_country as string | null) ?? null,
          typeof row.last_ip_at === "number" ? row.last_ip_at : null,
          typeof row.last_ip_at === "number" ? row.last_ip_at : null,
          canonId,
        )
        .run();
      await this.db.prepare("DELETE FROM installations WHERE install_id = ?").bind(dupId).run();
      installsMerged++;
    }
    return { events_removed: eventsRemoved, installs_merged: installsMerged };
  }

  async forgetInstall(installId: string): Promise<boolean> {
    const before = await this.db
      .prepare("SELECT COUNT(*) AS n FROM installations WHERE install_id = ?")
      .bind(installId)
      .first<Record<string, unknown>>();
    await this.db.batch([
      this.db.prepare("DELETE FROM events WHERE install_id = ?").bind(installId),
      this.db.prepare("DELETE FROM installations WHERE install_id = ?").bind(installId),
      this.db.prepare("DELETE FROM feedback WHERE install_id = ?").bind(installId),
      this.db.prepare("DELETE FROM feedback_replies WHERE install_id = ?").bind(installId),
    ]);
    return num(before, "n") > 0;
  }

  async rateHit(key: string, windowStart: number, amount: number): Promise<number> {
    await this.db
      .prepare(
        `INSERT INTO rate_limits (bucket_key, window_start, count) VALUES (?, ?, ?)
         ON CONFLICT(bucket_key, window_start)
         DO UPDATE SET count = count + excluded.count`,
      )
      .bind(key, windowStart, amount)
      .run();
    const row = await this.db
      .prepare("SELECT count FROM rate_limits WHERE bucket_key = ? AND window_start = ?")
      .bind(key, windowStart)
      .first<Record<string, unknown>>();
    return num(row, "count");
  }

  private async countSince(table: string, column: string, since: number, extra = ""): Promise<number> {
    const row = await this.db
      .prepare(`SELECT COUNT(*) AS n FROM ${table} WHERE ${column} >= ? ${extra}`)
      .bind(since)
      .first<Record<string, unknown>>();
    return num(row, "n");
  }

  private async recordingCounts(since: number) {
    const row = await this.db
      .prepare(
        `SELECT
           COALESCE(SUM(event_type = 'recording_started'), 0) AS started,
           COALESCE(SUM(event_type = 'recording_completed'), 0) AS completed,
           COALESCE(SUM(event_type = 'recording_failed'), 0) AS failed,
           COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN recording_seconds END), 0) AS seconds,
           COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN file_size_mb END), 0) AS total_mb
         FROM events WHERE occurred_at >= ?`,
      )
      .bind(since)
      .first<Record<string, unknown>>();
    const completed = num(row, "completed");
    const failed = num(row, "failed");
    const seconds = num(row, "seconds");
    const decided = completed + failed;
    return {
      started: num(row, "started"),
      completed,
      failed,
      seconds: Math.round(seconds * 1000) / 1000,
      avg_seconds: completed ? seconds / completed : null,
      success_rate: decided ? completed / decided : null,
      total_mb: Math.round(num(row, "total_mb") * 1000) / 1000,
    };
  }

  // One covering-index scan replaces six separate 24h event scans.
  // idx_events_series(occurred_at, event_type, install_id, ...) covers every
  // column below, so Turso reads range rows once with no table lookups.
  private async eventsSummarySince(since: number) {
    const row = await this.db
      .prepare(
        `SELECT
           COUNT(*) AS events,
           COALESCE(SUM(event_type IN ('app_error', 'recording_failed')), 0) AS errors,
           COALESCE(SUM(event_type = 'heartbeat'), 0) AS heartbeats,
           COALESCE(SUM(event_type = 'app_started'), 0) AS sessions,
           COALESCE(SUM(event_type = 'recording_started'), 0) AS started,
           COALESCE(SUM(event_type = 'recording_completed'), 0) AS completed,
           COALESCE(SUM(event_type = 'recording_failed'), 0) AS failed,
           COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN recording_seconds END), 0) AS seconds,
           COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN file_size_mb END), 0) AS total_mb
         FROM events WHERE occurred_at >= ?`,
      )
      .bind(since)
      .first<Record<string, unknown>>();
    const completed = num(row, "completed");
    const failed = num(row, "failed");
    const decided = completed + failed;
    return {
      events: num(row, "events"),
      errors: num(row, "errors"),
      heartbeats: num(row, "heartbeats"),
      sessions: num(row, "sessions"),
      started: num(row, "started"),
      completed,
      failed,
      seconds: Math.round(num(row, "seconds") * 1000) / 1000,
      total_mb: Math.round(num(row, "total_mb") * 1000) / 1000,
      success_rate: decided ? completed / decided : null,
    };
  }

  async overview(now: number): Promise<Overview> {
    const dayAgo = now - DAY_S;
    const weekAgo = now - 7 * DAY_S;
    const inst = await this.db
      .prepare(
        `SELECT
           COUNT(*) AS total,
           COALESCE(SUM(last_seen_at >= ?), 0) AS active_1h,
           COALESCE(SUM(last_seen_at >= ?), 0) AS active_24h,
           COALESCE(SUM(last_seen_at >= ?), 0) AS active_7d,
           COALESCE(SUM(last_seen_at >= ?), 0) AS active_30d
         FROM installations`,
      )
      .bind(now - 3600, dayAgo, weekAgo, now - 30 * DAY_S)
      .first<Record<string, unknown>>();

    const day = await this.eventsSummarySince(dayAgo);
    const rec7 = await this.recordingCounts(weekAgo);
    const sessionRow = await this.db
      .prepare(
        "SELECT AVG(duration_sec) AS avg_s FROM events WHERE event_type = 'app_shutdown' AND occurred_at >= ? AND duration_sec IS NOT NULL",
      )
      .bind(weekAgo)
      .first<Record<string, unknown>>();
    const avgSession = sessionRow?.avg_s;

    return {
      generated_at: now,
      installs: {
        total: num(inst, "total"),
        active_24h: num(inst, "active_24h"),
        active_7d: num(inst, "active_7d"),
        active_30d: num(inst, "active_30d"),
        active_1h: num(inst, "active_1h"),
      },
      events_24h: day.events,
      heartbeats_24h: day.heartbeats,
      sessions_24h: day.sessions,
      recordings_24h: { started: day.started, completed: day.completed, failed: day.failed, success_rate: day.success_rate },
      recordings_7d: rec7,
      errors_24h: day.errors,
      error_rate_24h: day.events ? day.errors / day.events : null,
      avg_session_seconds_7d: typeof avgSession === "number" && Number.isFinite(avgSession) ? avgSession : null,
    };
  }

  async versions(): Promise<VersionRow[]> {
    const { results } = await this.db
      .prepare(
        `SELECT COALESCE(app_version, 'unknown') AS app_version,
                COUNT(*) AS installs, MAX(last_seen_at) AS last_seen_at
         FROM installations GROUP BY app_version ORDER BY installs DESC`,
      )
      .all<Record<string, unknown>>();
    const total = results.reduce((sum, r) => sum + num(r, "installs"), 0);
    return results.map((r) => {
      const installs = num(r, "installs");
      const last = r.last_seen_at;
      return {
        app_version: String(r.app_version ?? "unknown"),
        installs,
        share: total ? installs / total : 0,
        last_seen_at: typeof last === "number" ? last : null,
      };
    });
  }

  async series(since: number, bucketSeconds: number): Promise<SeriesRow[]> {
    // CASTs are load-bearing: D1 binds JS numbers as REAL, so without them
    // occurred_at / ? is float division and the bucket is the raw timestamp,
    // which never matches the aligned buckets the handler zero-fills.
    const { results } = await this.db
      .prepare(
        `SELECT CAST(occurred_at / ? AS INTEGER) * CAST(? AS INTEGER) AS bucket,
           COUNT(*) AS total,
           COUNT(DISTINCT install_id) AS active_installs,
           COALESCE(SUM(event_type = 'recording_started'), 0) AS recordings_started,
           COALESCE(SUM(event_type = 'recording_completed'), 0) AS recordings_completed,
           COALESCE(SUM(event_type = 'recording_failed'), 0) AS recordings_failed,
           COALESCE(SUM(event_type IN ('app_error', 'recording_failed')), 0) AS errors,
           COALESCE(SUM(event_type = 'heartbeat'), 0) AS heartbeats
         FROM events WHERE occurred_at >= ? GROUP BY bucket ORDER BY bucket`,
      )
      .bind(bucketSeconds, bucketSeconds, since)
      .all<Record<string, unknown>>();
    return results.map((r) => ({
      bucket: num(r, "bucket"),
      total: num(r, "total"),
      active_installs: num(r, "active_installs"),
      recordings_started: num(r, "recordings_started"),
      recordings_completed: num(r, "recordings_completed"),
      recordings_failed: num(r, "recordings_failed"),
      errors: num(r, "errors"),
      heartbeats: num(r, "heartbeats"),
    }));
  }

  async recordingStats(since: number) {
    return this.recordingCounts(since);
  }

  async errorsGrouped(since: number, limit = 20): Promise<ErrorGroupRow[]> {
    // Group by kind + detail only: splitting by stage produced two identical
    // rows for the same error when app_error and recording_failed share a kind.
    const { results } = await this.db
      .prepare(
        `SELECT COALESCE(error_kind, 'other') AS error_kind,
                MAX(COALESCE(error_stage, 'app')) AS error_stage,
                NULLIF(NULLIF(error_detail, ''), 'unclassified') AS error_detail,
                COUNT(*) AS count, MAX(occurred_at) AS last_seen_at
         FROM events
         WHERE occurred_at >= ? AND event_type IN ('app_error', 'recording_failed')
         GROUP BY COALESCE(error_kind, 'other'), NULLIF(NULLIF(error_detail, ''), 'unclassified')
         ORDER BY count DESC LIMIT ?`,
      )
      .bind(since, limit)
      .all<Record<string, unknown>>();
    return results.map((r) => ({
      error_kind: String(r.error_kind),
      error_stage: String(r.error_stage),
      error_detail: (r.error_detail as string | null) ?? null,
      count: num(r, "count"),
      last_seen_at: typeof r.last_seen_at === "number" ? r.last_seen_at : null,
    }));
  }

  async feed(limit: number): Promise<FeedRow[]> {
    // Fetch a wider window and collapse identical consecutive events within
    // 60s, so a client retrying or erroring repeatedly doesn't flood the feed.
    const { results } = await this.db
      .prepare(
        `SELECT id, substr(install_id, 1, 8) AS install_short, event_type,
                occurred_at, received_at, app_version, os, error_kind, error_detail, recording_seconds
         FROM events ORDER BY id DESC LIMIT ?`,
      )
      .bind(Math.min(limit * 4, 400))
      .all<Record<string, unknown>>();
    const out: FeedRow[] = [];
    let lastKey = "";
    for (const r of results) {
      const detail = r.error_detail === "unclassified" ? null : ((r.error_detail as string | null) ?? null);
      const row: FeedRow = {
        id: num(r, "id"),
        install_short: String(r.install_short ?? ""),
        event_type: String(r.event_type ?? ""),
        occurred_at: num(r, "occurred_at"),
        received_at: num(r, "received_at"),
        app_version: (r.app_version as string | null) ?? null,
        os: (r.os as string | null) ?? null,
        error_kind: (r.error_kind as string | null) ?? null,
        error_detail: detail,
        recording_seconds: typeof r.recording_seconds === "number" ? r.recording_seconds : null,
        occurrences: 1,
      };
      const key = [row.install_short, row.event_type, row.error_kind, row.error_detail,
        row.recording_seconds, row.app_version].join("\x1f");
      const prev = out[out.length - 1];
      if (prev && key === lastKey && Math.abs(prev.occurred_at - row.occurred_at) <= 60) {
        prev.occurrences++;
        continue;
      }
      out.push(row);
      lastKey = key;
      if (out.length >= limit) break;
    }
    return out;
  }

  async submitFeedback(feedback: ValidFeedback): Promise<void> {
    // Version and OS come from the installation row, never from the client.
    const install = await this.db
      .prepare("SELECT app_version, os FROM installations WHERE install_id = ?")
      .bind(feedback.install_id)
      .first<Record<string, unknown>>();
    const appVersion = typeof install?.app_version === "string" ? install.app_version : null;
    const os = typeof install?.os === "string" ? install.os : null;
    await this.db
      .prepare(
        `INSERT INTO feedback (install_id, category, message, app_version, os, created_at)
         VALUES (?, ?, ?, ?, ?, ?)`,
      )
      .bind(feedback.install_id, feedback.category, feedback.message, appVersion, os, feedback.created_at)
      .run();
  }

  async feedback(limit: number): Promise<FeedbackItem[]> {
    const { results } = await this.db
      .prepare(
        `SELECT f.id, substr(f.install_id, 1, 8) AS install_short, f.category, f.message,
                f.app_version, f.os, f.created_at,
                COALESCE(r.reply_count, 0) AS reply_count, r.last_reply_at
         FROM feedback f
         LEFT JOIN (
           SELECT feedback_id, COUNT(*) AS reply_count, MAX(created_at) AS last_reply_at
           FROM feedback_replies GROUP BY feedback_id
         ) r ON r.feedback_id = f.id
         ORDER BY f.created_at DESC, f.id DESC LIMIT ?`,
      )
      .bind(limit)
      .all<Record<string, unknown>>();
    return results.map((r) => ({
      id: num(r, "id"),
      install_short: String(r.install_short ?? ""),
      category: (FEEDBACK_CATEGORIES.has(String(r.category)) ? String(r.category) : "other") as FeedbackCategory,
      message: String(r.message ?? ""),
      app_version: (r.app_version as string | null) ?? null,
      os: (r.os as string | null) ?? null,
      created_at: num(r, "created_at"),
      reply_count: num(r, "reply_count"),
      last_reply_at: typeof r.last_reply_at === "number" ? r.last_reply_at : null,
    }));
  }

  async addFeedbackReply(feedbackId: number, message: string, now: number): Promise<ReplyItem | null> {
    const feedbackRow = await this.db
      .prepare("SELECT install_id FROM feedback WHERE id = ?")
      .bind(feedbackId)
      .first<Record<string, unknown>>();
    const installId = typeof feedbackRow?.install_id === "string" ? feedbackRow.install_id : null;
    if (!installId) return null;
    const result = await this.db
      .prepare(
        "INSERT INTO feedback_replies (feedback_id, install_id, message, created_at) VALUES (?, ?, ?, ?)",
      )
      .bind(feedbackId, installId, message, now)
      .run();
    return { id: lastRowId(result), feedback_id: feedbackId, message, created_at: now };
  }

  async repliesForInstall(installId: string): Promise<ReplyItem[]> {
    const { results } = await this.db
      .prepare(
        `SELECT id, feedback_id, message, created_at FROM feedback_replies
         WHERE install_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`,
      )
      .bind(installId, MAX_REPLIES)
      .all<Record<string, unknown>>();
    return results.map((r) => ({
      id: num(r, "id"),
      feedback_id: num(r, "feedback_id"),
      message: String(r.message ?? ""),
      created_at: num(r, "created_at"),
    }));
  }

  async installations(limit: number, offset: number): Promise<{ rows: InstallationRow[]; total: number }> {
    const totalRow = await this.db
      .prepare("SELECT COUNT(*) AS n FROM installations")
      .first<Record<string, unknown>>();
    const { results } = await this.db
      .prepare(
        `SELECT i.install_id, i.first_seen_at, i.last_seen_at, i.last_heartbeat_at,
                i.app_version, i.os, i.arch, i.account_count_last,
                i.last_ip, i.ip_country, i.last_ip_at, i.snapshot_at, i.snapshot_json,
                COALESCE(a.events, 0) AS events,
                COALESCE(a.started, 0) AS recordings_started,
                COALESCE(a.completed, 0) AS recordings_completed,
                COALESCE(a.failed, 0) AS recordings_failed,
                COALESCE(a.seconds_total, 0) AS recording_seconds_total,
                COALESCE(a.errors, 0) AS errors
         FROM installations i
         LEFT JOIN (
           SELECT install_id,
             COUNT(*) AS events,
             COALESCE(SUM(event_type = 'recording_started'), 0) AS started,
             COALESCE(SUM(event_type = 'recording_completed'), 0) AS completed,
             COALESCE(SUM(event_type = 'recording_failed'), 0) AS failed,
             COALESCE(SUM(CASE WHEN event_type = 'recording_completed' THEN recording_seconds END), 0) AS seconds_total,
             COALESCE(SUM(event_type IN ('app_error', 'recording_failed')), 0) AS errors
           FROM events GROUP BY install_id
         ) a ON a.install_id = i.install_id
         ORDER BY i.last_seen_at DESC LIMIT ? OFFSET ?`,
      )
      .bind(limit, offset)
      .all<Record<string, unknown>>();
    const asNum = (v: unknown) => (typeof v === "number" ? v : null);
    const parseSnapshot = (v: unknown): Record<string, number | string | string[]> | null => {
      if (typeof v !== "string" || !v) return null;
      try {
        const parsed = JSON.parse(v) as unknown;
        return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
          ? (parsed as Record<string, number | string | string[]>)
          : null;
      } catch {
        return null;
      }
    };
    return {
      total: num(totalRow, "n"),
      rows: results.map((r) => ({
        install_id: String(r.install_id),
        install_short: String(r.install_id).slice(0, 8),
        first_seen_at: num(r, "first_seen_at"),
        last_seen_at: num(r, "last_seen_at"),
        last_heartbeat_at: asNum(r.last_heartbeat_at),
        app_version: (r.app_version as string | null) ?? null,
        os: (r.os as string | null) ?? null,
        arch: (r.arch as string | null) ?? null,
        events: num(r, "events"),
        recordings_started: num(r, "recordings_started"),
        recordings_completed: num(r, "recordings_completed"),
        recordings_failed: num(r, "recordings_failed"),
        recording_seconds_total: num(r, "recording_seconds_total"),
        errors: num(r, "errors"),
        account_count_last: asNum(r.account_count_last),
        last_ip: (r.last_ip as string | null) ?? null,
        ip_country: (r.ip_country as string | null) ?? null,
        last_ip_at: asNum(r.last_ip_at),
        snapshot_at: asNum(r.snapshot_at),
        snapshot: parseSnapshot(r.snapshot_json),
      })),
    };
  }

  async insights(now: number): Promise<Insights> {
    const fleetRow = await this.db
      .prepare(
        `SELECT COUNT(*) AS total,
                COALESCE(SUM(snapshot_json IS NOT NULL), 0) AS with_snapshot,
                MAX(snapshot_at) AS latest
         FROM installations`,
      )
      .first<Record<string, unknown>>();
    const total = num(fleetRow, "total");
    const withSnapshot = num(fleetRow, "with_snapshot");

    const distributions: Record<string, DistributionRow[]> = {};
    for (const key of [...SNAPSHOT_ENUM_FIELDS, ...SNAPSHOT_TEXT_FIELDS]) {
      const { results } = await this.db
        .prepare(
          `SELECT COALESCE(json_extract(snapshot_json, '$.${key}'), 'unknown') AS v,
                  COUNT(*) AS n
           FROM installations WHERE snapshot_json IS NOT NULL
           GROUP BY v ORDER BY n DESC LIMIT 8`,
        )
        .all<Record<string, unknown>>();
      const reporting = results.reduce((sum, r) => sum + num(r, "n"), 0);
      distributions[key] = results.map((r) => {
        const n = num(r, "n");
        return { value: String(r.v ?? "unknown"), installs: n, share: reporting ? n / reporting : 0 };
      });
    }

    const avgKeys = Object.keys(SNAPSHOT_NUMERIC_BOUNDS);
    const avgSql = avgKeys
      .map((k) => `AVG(json_extract(snapshot_json, '$.${k}')) AS "${k}"`)
      .join(", ");
    const avgRow = await this.db
      .prepare(
        `SELECT ${avgSql},
                AVG(CASE WHEN json_extract(snapshot_json, '$.cookie_profile_count') >= 1 THEN 1 ELSE 0 END) AS cookie_profiles_present_pct
         FROM installations WHERE snapshot_json IS NOT NULL`,
      )
      .first<Record<string, unknown>>();
    const averages: Record<string, number | null> = {};
    for (const key of [...avgKeys, "cookie_profiles_present_pct"]) {
      const value = avgRow?.[key];
      averages[key] = typeof value === "number" && Number.isFinite(value) ? value : null;
    }

    const cdnRow = await this.db
      .prepare(
        `SELECT AVG(cdn_index > 0) AS failover_pct, AVG(cdn_index) AS cdn_avg
         FROM events
         WHERE event_type = 'recording_completed' AND cdn_index IS NOT NULL AND occurred_at >= ?`,
      )
      .bind(now - 7 * DAY_S)
      .first<Record<string, unknown>>();

    return {
      generated_at: now,
      fleet: {
        total,
        with_snapshot: withSnapshot,
        coverage: total ? withSnapshot / total : 0,
        latest_snapshot_at: typeof fleetRow?.latest === "number" ? fleetRow.latest : null,
      },
      averages,
      distributions,
      recordings: {
        failover_pct: typeof cdnRow?.failover_pct === "number" ? cdnRow.failover_pct : null,
        cdn_index_avg: typeof cdnRow?.cdn_avg === "number" ? cdnRow.cdn_avg : null,
      },
      top_creators: await this.topCreators(),
    };
  }

  private async topCreators() {
    const byName = new Map<string, { installs: number; done: number }>();
    const tracked = await this.db
      .prepare(
        `SELECT je.value AS username, COUNT(DISTINCT i.install_id) AS installs
         FROM installations i, json_each(i.snapshot_json, '$.tracked_usernames') je
         WHERE i.snapshot_json IS NOT NULL
         GROUP BY je.value`,
      )
      .all<Record<string, unknown>>();
    for (const r of tracked.results) {
      byName.set(String(r.username), { installs: num(r, "installs"), done: 0 });
    }
    const done = await this.db
      .prepare(
        `SELECT username, COUNT(*) AS n FROM events
         WHERE event_type = 'recording_completed' AND username IS NOT NULL
         GROUP BY username`,
      )
      .all<Record<string, unknown>>();
    for (const r of done.results) {
      const name = String(r.username);
      const row = byName.get(name) ?? { installs: 0, done: 0 };
      row.done = num(r, "n");
      byName.set(name, row);
    }
    return [...byName.entries()]
      .map(([username, row]) => ({
        username,
        installs_tracking: row.installs,
        recordings_completed: row.done,
      }))
      .sort((a, b) => b.installs_tracking - a.installs_tracking || b.recordings_completed - a.recordings_completed)
      .slice(0, 25);
  }

  async health(now: number): Promise<HealthDiag> {
    const hourAgo = now - 3600;
    // One covering-index range scan for both 1h counts.
    const lastHour = await this.db
      .prepare(
        `SELECT COUNT(*) AS events,
                COALESCE(SUM(event_type IN ('app_error', 'recording_failed')), 0) AS errors
         FROM events WHERE occurred_at >= ?`,
      )
      .bind(hourAgo)
      .first<Record<string, unknown>>();
    const eventsLastHour = num(lastHour, "events");
    const errorsLastHour = num(lastHour, "errors");
    // Exact COUNT/MIN/MAX over the whole events table still needs one entry
    // per event (even index-only). Avoiding it would require a maintained
    // counter table kept in sync across ingest, dedupe, forget and prune.
    const bounds = await this.db
      .prepare("SELECT COUNT(*) AS total, MIN(occurred_at) AS oldest, MAX(occurred_at) AS newest FROM events")
      .first<Record<string, unknown>>();
    const errorRate = eventsLastHour ? errorsLastHour / eventsLastHour : null;
    // "API degraded" used to mean any >=20% error share, including one error
    // out of four events. Require a real signal before calling it out.
    const status: HealthDiag["status"] = eventsLastHour === 0
      ? "idle"
      : (errorsLastHour >= 5 && errorRate !== null && errorRate >= 0.2)
        ? "client_errors"
        : "healthy";
    const status_reason = status === "idle"
      ? "No events in the last hour"
      : status === "client_errors"
        ? `${fmtRoundPct(errorRate)} of ${eventsLastHour} events were client errors in the last hour`
        : "Ingestion is receiving events without an elevated client error rate";
    const dupRow = await this.db
      .prepare(
        `SELECT COALESCE(SUM(n - 1), 0) AS duplicates FROM (
           SELECT COUNT(*) AS n FROM installations
           WHERE machine_key IS NOT NULL GROUP BY machine_key HAVING n > 1
         )`,
      )
      .first<Record<string, unknown>>();
    return {
      generated_at: now,
      status,
      status_reason,
      events_total: num(bounds, "total"),
      events_last_hour: eventsLastHour,
      errors_last_hour: errorsLastHour,
      error_rate_last_hour: errorRate,
      installs_active_1h: await this.countSince("installations", "last_seen_at", hourAgo),
      duplicate_installs: num(dupRow, "duplicates"),
      oldest_event_at: typeof bounds?.oldest === "number" ? bounds.oldest : null,
      newest_event_at: typeof bounds?.newest === "number" ? (bounds.newest as number) : null,
    };
  }

  async prune(eventOlderThan: number, rateOlderThan: number) {
    const eventsResult = await this.db
      .prepare("DELETE FROM events WHERE occurred_at < ?")
      .bind(eventOlderThan)
      .run();
    const rateResult = await this.db
      .prepare("DELETE FROM rate_limits WHERE window_start < ?")
      .bind(rateOlderThan)
      .run();
    // Delete replies before feedback so their own deletions are counted here
    // (feedback deletion also cascades to any remaining replies).
    const replyResult = await this.db
      .prepare("DELETE FROM feedback_replies WHERE created_at < ?")
      .bind(eventOlderThan)
      .run();
    const feedbackResult = await this.db
      .prepare("DELETE FROM feedback WHERE created_at < ?")
      .bind(eventOlderThan)
      .run();
    return {
      eventsDeleted: changesOf(eventsResult),
      rateDeleted: changesOf(rateResult),
      feedbackDeleted: changesOf(feedbackResult),
      repliesDeleted: changesOf(replyResult),
    };
  }
}
