// D1-backed Store. The `events` table is the source of truth for every
// metric; `installations` holds only last-seen/version roll-up per install.

import { SNAPSHOT_ENUM_FIELDS, SNAPSHOT_NUMERIC_BOUNDS, SNAPSHOT_TEXT_FIELDS } from "./validate";
import type {
  D1Like,
  DistributionRow,
  ErrorGroupRow,
  FeedRow,
  HealthDiag,
  InstallationRow,
  Insights,
  Overview,
  SeriesRow,
  Store,
  ValidEvent,
  VersionRow,
} from "./types";

const DAY_S = 86400;

function num(row: Record<string, unknown> | null | undefined, key: string, fallback = 0): number {
  const value = row?.[key];
  return typeof value === "number" && Number.isFinite(value) ? value : fallback;
}

function changesOf(result: unknown): number {
  const meta = (result as { meta?: { changes?: unknown } } | null)?.meta;
  return typeof meta?.changes === "number" ? meta.changes : 0;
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

  async ingest(events: ValidEvent[]): Promise<number> {
    if (!events.length) return 0;
    const statements = [];
    for (const e of events) {
      statements.push(
        this.db
          .prepare(
            `INSERT INTO installations (
               install_id, first_seen_at, last_seen_at, last_heartbeat_at,
               last_session_id, app_version, os, arch, account_count_last,
               snapshot_json, snapshot_at, last_ip, ip_country, last_ip_at)
             VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
                 ELSE excluded.snapshot_json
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
          ),
      );
      statements.push(
        this.db
          .prepare(
            `INSERT OR IGNORE INTO events (
               event_id, install_id, event_type, occurred_at, received_at,
               app_version, os, arch, session_id, duration_sec,
               recording_seconds, file_size_mb, automatic,
               concurrent_recordings, account_count, error_kind, error_stage,
               error_detail, cdn_index, cdn_count, snapshot_json, username)
             VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
          )
          .bind(
            e.event_id, e.install_id, e.type, e.occurred_at, e.received_at,
            e.app_version, e.os, e.arch, e.session_id, e.duration_sec,
            e.recording_seconds, e.file_size_mb, e.automatic,
            e.concurrent_recordings, e.account_count, e.error_kind, e.error_stage,
            e.error_detail, e.cdn_index, e.cdn_count,
            e.snapshot ? JSON.stringify(e.snapshot) : null,
            e.username,
          ),
      );
    }
    await this.db.batch(statements);
    return events.length;
  }

  async forgetInstall(installId: string): Promise<boolean> {
    const before = await this.db
      .prepare("SELECT COUNT(*) AS n FROM installations WHERE install_id = ?")
      .bind(installId)
      .first<Record<string, unknown>>();
    await this.db.batch([
      this.db.prepare("DELETE FROM events WHERE install_id = ?").bind(installId),
      this.db.prepare("DELETE FROM installations WHERE install_id = ?").bind(installId),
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

    const events24h = await this.countSince("events", "occurred_at", dayAgo);
    const errors24h = await this.countSince(
      "events", "occurred_at", dayAgo, "AND event_type IN ('app_error', 'recording_failed')",
    );
    const rec7 = await this.recordingCounts(weekAgo);
    const rec24 = await this.recordingCounts(dayAgo);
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
      events_24h: events24h,
      heartbeats_24h: await this.countSince("events", "occurred_at", dayAgo, "AND event_type = 'heartbeat'"),
      sessions_24h: await this.countSince("events", "occurred_at", dayAgo, "AND event_type = 'app_started'"),
      recordings_24h: { started: rec24.started, completed: rec24.completed, failed: rec24.failed, success_rate: rec24.success_rate },
      recordings_7d: rec7,
      errors_24h: errors24h,
      error_rate_24h: events24h ? errors24h / events24h : null,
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
    const { results } = await this.db
      .prepare(
        `SELECT COALESCE(error_kind, 'other') AS error_kind,
                COALESCE(error_stage, 'app') AS error_stage,
                NULLIF(error_detail, '') AS error_detail,
                COUNT(*) AS count, MAX(occurred_at) AS last_seen_at
         FROM events
         WHERE occurred_at >= ? AND event_type IN ('app_error', 'recording_failed')
         GROUP BY error_kind, error_detail, error_stage ORDER BY count DESC LIMIT ?`,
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
    const { results } = await this.db
      .prepare(
        `SELECT id, substr(install_id, 1, 8) AS install_short, event_type,
                occurred_at, received_at, app_version, os, error_kind, error_detail, recording_seconds
         FROM events ORDER BY id DESC LIMIT ?`,
      )
      .bind(limit)
      .all<Record<string, unknown>>();
    return results.map((r) => ({
      id: num(r, "id"),
      install_short: String(r.install_short ?? ""),
      event_type: String(r.event_type ?? ""),
      occurred_at: num(r, "occurred_at"),
      received_at: num(r, "received_at"),
      app_version: (r.app_version as string | null) ?? null,
      os: (r.os as string | null) ?? null,
      error_kind: (r.error_kind as string | null) ?? null,
      error_detail: (r.error_detail as string | null) ?? null,
      recording_seconds: typeof r.recording_seconds === "number" ? r.recording_seconds : null,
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
    const eventsLastHour = await this.countSince("events", "occurred_at", hourAgo);
    const errorsLastHour = await this.countSince(
      "events", "occurred_at", hourAgo, "AND event_type IN ('app_error', 'recording_failed')",
    );
    const bounds = await this.db
      .prepare("SELECT COUNT(*) AS total, MIN(occurred_at) AS oldest, MAX(occurred_at) AS newest FROM events")
      .first<Record<string, unknown>>();
    return {
      generated_at: now,
      events_total: num(bounds, "total"),
      events_last_hour: eventsLastHour,
      errors_last_hour: errorsLastHour,
      error_rate_last_hour: eventsLastHour ? errorsLastHour / eventsLastHour : null,
      installs_active_1h: await this.countSince("installations", "last_seen_at", hourAgo),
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
    return { eventsDeleted: changesOf(eventsResult), rateDeleted: changesOf(rateResult) };
  }
}
