// In-memory Store implementation: test double with the same semantics as
// the D1 store, so handler tests exercise real aggregation logic.

import { SNAPSHOT_ENUM_FIELDS, SNAPSHOT_NUMERIC_BOUNDS, SNAPSHOT_TEXT_FIELDS } from "./validate";
import type {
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

interface InstallRec {
  install_id: string;
  first_seen_at: number;
  last_seen_at: number;
  last_heartbeat_at: number | null;
  last_session_id: string | null;
  app_version: string | null;
  os: string | null;
  arch: string | null;
  account_count_last: number | null;
  snapshot: Record<string, number | string | string[]> | null;
  snapshot_at: number | null;
  last_ip: string | null;
  ip_country: string | null;
  last_ip_at: number | null;
}

function recordings(events: ValidEvent[], since: number): Overview["recordings_7d"] {
  let started = 0, completed = 0, failed = 0, seconds = 0, totalMb = 0;
  for (const e of events) {
    if (e.occurred_at < since) continue;
    if (e.type === "recording_started") started++;
    else if (e.type === "recording_completed") {
      completed++;
      seconds += e.recording_seconds ?? e.duration_sec ?? 0;
      totalMb += e.file_size_mb ?? 0;
    } else if (e.type === "recording_failed") failed++;
  }
  const decided = completed + failed;
  return {
    started,
    completed,
    failed,
    seconds: Math.round(seconds * 1000) / 1000,
    avg_seconds: completed ? seconds / completed : null,
    success_rate: decided ? completed / decided : null,
    total_mb: Math.round(totalMb * 1000) / 1000,
  };
}

export class MemoryStore implements Store {
  events: ValidEvent[] = [];
  installs = new Map<string, InstallRec>();
  rate = new Map<string, number>();
  private eventIds = new Set<string>();

  async ping(): Promise<boolean> {
    return true;
  }

  async ingest(events: ValidEvent[]): Promise<number> {
    let accepted = 0;
    for (const e of events) {
      const existing = this.installs.get(e.install_id);
      const rec: InstallRec = existing ?? {
        install_id: e.install_id,
        first_seen_at: e.occurred_at,
        last_seen_at: e.occurred_at,
        last_heartbeat_at: null,
        last_session_id: null,
        app_version: null,
        os: null,
        arch: null,
        account_count_last: null,
        snapshot: null,
        snapshot_at: null,
        last_ip: null,
        ip_country: null,
        last_ip_at: null,
      };
      rec.first_seen_at = Math.min(rec.first_seen_at, e.occurred_at);
      if (e.occurred_at >= rec.last_seen_at) {
        rec.last_seen_at = e.occurred_at;
        rec.last_session_id = e.session_id;
        rec.app_version = e.app_version ?? rec.app_version;
        rec.os = e.os ?? rec.os;
        rec.arch = e.arch ?? rec.arch;
        rec.account_count_last = e.account_count ?? rec.account_count_last;
      }
      if (e.type === "heartbeat") {
        rec.last_heartbeat_at = Math.max(rec.last_heartbeat_at ?? 0, e.occurred_at);
      }
      if (e.snapshot && (rec.snapshot_at === null || e.occurred_at >= rec.snapshot_at)) {
        rec.snapshot = e.snapshot;
        rec.snapshot_at = e.occurred_at;
      }
      if (e.client_ip) {
        rec.last_ip = e.client_ip;
        rec.ip_country = e.ip_country;
        rec.last_ip_at = e.received_at;
      }
      this.installs.set(e.install_id, rec);
      if (!this.eventIds.has(e.event_id)) {
        this.eventIds.add(e.event_id);
        this.events.push(e);
        accepted++;
      }
    }
    return accepted;
  }

  async forgetInstall(installId: string): Promise<boolean> {
    const existed = this.installs.delete(installId);
    this.events = this.events.filter((e) => {
      if (e.install_id === installId) this.eventIds.delete(e.event_id);
      return e.install_id !== installId;
    });
    return existed;
  }

  async rateHit(key: string, windowStart: number, amount: number): Promise<number> {
    const mapKey = `${key}|${windowStart}`;
    const next = (this.rate.get(mapKey) ?? 0) + amount;
    this.rate.set(mapKey, next);
    return next;
  }

  async overview(now: number): Promise<Overview> {
    const dayAgo = now - DAY_S;
    const weekAgo = now - 7 * DAY_S;
    const monthAgo = now - 30 * DAY_S;
    const counted = (since: number, pred?: (e: ValidEvent) => boolean) =>
      this.events.filter((e) => e.occurred_at >= since && (!pred || pred(e))).length;
    const events24h = counted(dayAgo);
    const errors24h = counted(dayAgo, (e) => e.type === "app_error" || e.type === "recording_failed");
    const rec7 = recordings(this.events, weekAgo);
    const sessions7 = this.events.filter(
      (e) => e.type === "app_shutdown" && e.occurred_at >= weekAgo && e.duration_sec !== null,
    );
    const installs = [...this.installs.values()];
    const active = (since: number) => installs.filter((i) => i.last_seen_at >= since).length;
    return {
      generated_at: now,
      installs: {
        total: installs.length,
        active_24h: active(dayAgo),
        active_7d: active(weekAgo),
        active_30d: active(monthAgo),
        active_1h: active(now - 3600),
      },
      events_24h: events24h,
      heartbeats_24h: counted(dayAgo, (e) => e.type === "heartbeat"),
      sessions_24h: counted(dayAgo, (e) => e.type === "app_started"),
      recordings_24h: (() => {
        const r = recordings(this.events, dayAgo);
        return { started: r.started, completed: r.completed, failed: r.failed, success_rate: r.success_rate };
      })(),
      recordings_7d: rec7,
      errors_24h: errors24h,
      error_rate_24h: events24h ? errors24h / events24h : null,
      avg_session_seconds_7d: sessions7.length
        ? sessions7.reduce((sum, e) => sum + (e.duration_sec ?? 0), 0) / sessions7.length
        : null,
    };
  }

  async versions(): Promise<VersionRow[]> {
    const groups = new Map<string, { installs: number; last: number | null }>();
    for (const i of this.installs.values()) {
      const version = i.app_version ?? "unknown";
      const group = groups.get(version) ?? { installs: 0, last: null };
      group.installs++;
      group.last = Math.max(group.last ?? 0, i.last_seen_at);
      groups.set(version, group);
    }
    const total = this.installs.size;
    return [...groups.entries()]
      .map(([app_version, g]) => ({
        app_version,
        installs: g.installs,
        share: total ? g.installs / total : 0,
        last_seen_at: g.last,
      }))
      .sort((a, b) => b.installs - a.installs);
  }

  async series(since: number, bucketSeconds: number): Promise<SeriesRow[]> {
    const buckets = new Map<number, SeriesRow & { seen: Set<string> }>();
    for (const e of this.events) {
      if (e.occurred_at < since) continue;
      const bucket = Math.floor(e.occurred_at / bucketSeconds) * bucketSeconds;
      let row = buckets.get(bucket);
      if (!row) {
        row = {
          bucket, total: 0, active_installs: 0, recordings_started: 0,
          recordings_completed: 0, recordings_failed: 0, errors: 0, heartbeats: 0,
          seen: new Set(),
        };
        buckets.set(bucket, row);
      }
      row.total++;
      row.seen.add(e.install_id);
      if (e.type === "recording_started") row.recordings_started++;
      else if (e.type === "recording_completed") row.recordings_completed++;
      else if (e.type === "recording_failed") { row.recordings_failed++; row.errors++; }
      else if (e.type === "app_error") row.errors++;
      else if (e.type === "heartbeat") row.heartbeats++;
    }
    return [...buckets.values()]
      .sort((a, b) => a.bucket - b.bucket)
      .map(({ seen, ...row }) => ({ ...row, active_installs: seen.size }));
  }

  async recordingStats(since: number) {
    return recordings(this.events, since);
  }

  async errorsGrouped(since: number, limit = 20): Promise<ErrorGroupRow[]> {
    const groups = new Map<string, ErrorGroupRow>();
    for (const e of this.events) {
      if (e.occurred_at < since) continue;
      if (e.type !== "app_error" && e.type !== "recording_failed") continue;
      const kind = e.error_kind ?? "other";
      const stage = e.error_stage ?? "app";
      const detail = e.error_detail ?? null;
      const key = `${kind}|${detail ?? ""}|${stage}`;
      const row = groups.get(key) ?? { error_kind: kind, error_stage: stage, error_detail: detail, count: 0, last_seen_at: null };
      row.count++;
      row.last_seen_at = Math.max(row.last_seen_at ?? 0, e.occurred_at);
      groups.set(key, row);
    }
    return [...groups.values()].sort((a, b) => b.count - a.count).slice(0, limit);
  }

  async feed(limit: number): Promise<FeedRow[]> {
    return this.events
      .slice(-limit)
      .reverse()
      .map((e, idx) => ({
        id: this.events.length - idx,
        install_short: e.install_id.slice(0, 8),
        event_type: e.type,
        occurred_at: e.occurred_at,
        received_at: e.received_at,
        app_version: e.app_version,
        os: e.os,
        error_kind: e.error_kind,
        error_detail: e.error_detail,
        recording_seconds: e.recording_seconds,
      }));
  }

  async installations(limit: number, offset: number): Promise<{ rows: InstallationRow[]; total: number }> {
    const sorted = [...this.installs.values()].sort((a, b) => b.last_seen_at - a.last_seen_at);
    const rows = sorted.slice(offset, offset + limit).map((i) => {
      const mine = this.events.filter((e) => e.install_id === i.install_id);
      const rec = recordings(mine, 0);
      return {
        install_id: i.install_id,
        install_short: i.install_id.slice(0, 8),
        first_seen_at: i.first_seen_at,
        last_seen_at: i.last_seen_at,
        last_heartbeat_at: i.last_heartbeat_at,
        app_version: i.app_version,
        os: i.os,
        arch: i.arch,
        events: mine.length,
        recordings_started: rec.started,
        recordings_completed: rec.completed,
        recordings_failed: rec.failed,
        recording_seconds_total: rec.seconds,
        errors: mine.filter((e) => e.type === "app_error" || e.type === "recording_failed").length,
        account_count_last: i.account_count_last,
        last_ip: i.last_ip,
        ip_country: i.ip_country,
        last_ip_at: i.last_ip_at,
        snapshot_at: i.snapshot_at,
        snapshot: i.snapshot ? { ...i.snapshot } : null,
      };
    });
    return { rows, total: sorted.length };
  }

  async insights(now: number): Promise<Insights> {
    const installs = [...this.installs.values()];
    const withSnap = installs.filter((i) => i.snapshot);
    const distributions: Record<string, DistributionRow[]> = {};
    for (const key of [...SNAPSHOT_ENUM_FIELDS, ...SNAPSHOT_TEXT_FIELDS]) {
      const counts = new Map<string, number>();
      for (const inst of withSnap) {
        const value = inst.snapshot?.[key];
        if (typeof value !== "string") continue;
        counts.set(value, (counts.get(value) ?? 0) + 1);
      }
      const reporting = [...counts.values()].reduce((a, b) => a + b, 0);
      distributions[key] = [...counts.entries()]
        .map(([value, n]) => ({ value, installs: n, share: reporting ? n / reporting : 0 }))
        .sort((a, b) => b.installs - a.installs)
        .slice(0, 8);
    }
    const averages: Record<string, number | null> = {};
    for (const key of Object.keys(SNAPSHOT_NUMERIC_BOUNDS)) {
      const values = withSnap
        .map((i) => i.snapshot?.[key])
        .filter((v): v is number => typeof v === "number");
      averages[key] = values.length ? values.reduce((a, b) => a + b, 0) / values.length : null;
    }
    averages.cookie_profiles_present_pct = withSnap.length
      ? withSnap.filter((i) => Number(i.snapshot?.cookie_profile_count ?? 0) >= 1).length / withSnap.length
      : null;
    const weekAgo = now - 7 * DAY_S;
    const completed = this.events.filter(
      (e) => e.type === "recording_completed" && e.occurred_at >= weekAgo && e.cdn_index !== null,
    );
    return {
      generated_at: now,
      fleet: {
        total: installs.length,
        with_snapshot: withSnap.length,
        coverage: installs.length ? withSnap.length / installs.length : 0,
        latest_snapshot_at: withSnap.length
          ? Math.max(...withSnap.map((i) => i.snapshot_at ?? 0))
          : null,
      },
      averages,
      distributions,
      recordings: {
        failover_pct: completed.length
          ? completed.filter((e) => (e.cdn_index ?? 0) > 0).length / completed.length
          : null,
        cdn_index_avg: completed.length
          ? completed.reduce((sum, e) => sum + (e.cdn_index ?? 0), 0) / completed.length
          : null,
      },
      top_creators: (() => {
        const byName = new Map<string, { installs: Set<string>; done: number }>();
        for (const inst of withSnap) {
          const names = inst.snapshot?.tracked_usernames;
          if (!Array.isArray(names)) continue;
          for (const name of names) {
            const row = byName.get(name) ?? { installs: new Set(), done: 0 };
            row.installs.add(inst.install_id);
            byName.set(name, row);
          }
        }
        for (const e of this.events) {
          if (e.type !== "recording_completed" || !e.username) continue;
          const row = byName.get(e.username) ?? { installs: new Set(), done: 0 };
          row.done++;
          byName.set(e.username, row);
        }
        return [...byName.entries()]
          .map(([username, row]) => ({
            username,
            installs_tracking: row.installs.size,
            recordings_completed: row.done,
          }))
          .sort((a, b) => b.installs_tracking - a.installs_tracking || b.recordings_completed - a.recordings_completed)
          .slice(0, 25);
      })(),
    };
  }

  async health(now: number): Promise<HealthDiag> {
    const hourAgo = now - 3600;
    const lastHour = this.events.filter((e) => e.occurred_at >= hourAgo);
    const errors = lastHour.filter((e) => e.type === "app_error" || e.type === "recording_failed").length;
    return {
      generated_at: now,
      events_total: this.events.length,
      events_last_hour: lastHour.length,
      errors_last_hour: errors,
      error_rate_last_hour: lastHour.length ? errors / lastHour.length : null,
      installs_active_1h: [...this.installs.values()].filter((i) => i.last_seen_at >= hourAgo).length,
      oldest_event_at: this.events.length ? Math.min(...this.events.map((e) => e.occurred_at)) : null,
      newest_event_at: this.events.length ? Math.max(...this.events.map((e) => e.occurred_at)) : null,
    };
  }

  async prune(eventOlderThan: number, rateOlderThan: number) {
    const before = this.events.length;
    this.events = this.events.filter((e) => {
      if (e.occurred_at < eventOlderThan) {
        this.eventIds.delete(e.event_id);
        return false;
      }
      return true;
    });
    let rateDeleted = 0;
    for (const key of [...this.rate.keys()]) {
      if (Number(key.split("|").pop()) < rateOlderThan) {
        this.rate.delete(key);
        rateDeleted++;
      }
    }
    return { eventsDeleted: before - this.events.length, rateDeleted };
  }
}
