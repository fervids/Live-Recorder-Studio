// In-memory Store implementation: test double with the same semantics as
// the D1 store, so handler tests exercise real aggregation logic.

import { eventDedupeKey, machineKey } from "./dedupe";
import { ISO_COUNTRY_CODES } from "./ratelimit";
import { MAX_REPLIES } from "./types";
import { SNAPSHOT_ENUM_FIELDS, SNAPSHOT_NUMERIC_BOUNDS, SNAPSHOT_TEXT_FIELDS } from "./validate";
import type {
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
  PublicStats,
  ReplyItem,
  SeriesRow,
  Store,
  ValidEvent,
  ValidFeedback,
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
  ip_country: string | null;
  ip_country_at: number | null;
}

interface FeedbackRec extends FeedbackItem {
  install_id: string;
}

interface ReplyRec extends ReplyItem {
  install_id: string;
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
  feedbackItems: FeedbackRec[] = [];
  replyItems: ReplyRec[] = [];
  rate = new Map<string, number>();
  private replySeq = 0;
  private eventIds = new Set<string>();
  private eventKeys = new Set<string>();
  machineKeys = new Map<string, string>();
  aliases = new Map<string, string>();

  async ping(): Promise<boolean> {
    return true;
  }

  async ingest(events: ValidEvent[]): Promise<IngestResult> {
    let accepted = 0;
    let duplicates = 0;
    let installsMerged = 0;
    const rawIds = [...new Set(events.map((e) => e.install_id))];
    const keysByInstall = new Map<string, string>();
    for (const e of events) {
      const key = machineKey(e.snapshot);
      if (key) keysByInstall.set(e.install_id, key);
    }
    const canonical = new Map<string, string>();
    const newlyAliased: string[] = [];
    for (const rawId of rawIds) {
      const existingAlias = this.aliases.get(rawId);
      if (existingAlias && this.installs.has(existingAlias)) {
        canonical.set(rawId, existingAlias);
        continue;
      }
      const key = keysByInstall.get(rawId);
      if (!key) continue;
      let target = this.machineKeys.get(key);
      if (!target) {
        target = rawId;
        this.machineKeys.set(key, rawId);
      }
      if (target !== rawId) {
        canonical.set(rawId, target);
        this.aliases.set(rawId, target);
        newlyAliased.push(rawId);
      }
    }
    for (const dupId of newlyAliased) {
      const targetId = canonical.get(dupId)!;
      const old = this.installs.get(dupId);
      const target = this.installs.get(targetId);
      if (old && target) {
        target.first_seen_at = Math.min(target.first_seen_at, old.first_seen_at);
        target.last_seen_at = Math.max(target.last_seen_at, old.last_seen_at);
        if (old.last_heartbeat_at !== null) {
          target.last_heartbeat_at = Math.max(target.last_heartbeat_at ?? 0, old.last_heartbeat_at);
        }
        target.app_version = target.app_version ?? old.app_version;
        target.os = target.os ?? old.os;
        target.arch = target.arch ?? old.arch;
        if (old.snapshot && (target.snapshot_at === null || old.snapshot_at! >= target.snapshot_at)) {
          target.snapshot = old.snapshot;
          target.snapshot_at = old.snapshot_at;
        }
        if (old.ip_country && (target.ip_country_at === null || old.ip_country_at! >= target.ip_country_at)) {
          target.ip_country = old.ip_country;
          target.ip_country_at = old.ip_country_at;
        }
      }
      this.installs.delete(dupId);
      this.eventIds.clear();
      this.eventKeys.clear();
      const kept: ValidEvent[] = [];
      for (const ev of this.events) {
        const moved = ev.install_id === dupId ? { ...ev, install_id: targetId } : ev;
        const key = eventDedupeKey(moved);
        if (this.eventIds.has(moved.event_id) || this.eventKeys.has(key)) continue;
        this.eventIds.add(moved.event_id);
        this.eventKeys.add(key);
        kept.push(moved);
      }
      this.events = kept;
      installsMerged++;
    }
    for (const incoming of events) {
      const installId = canonical.get(incoming.install_id) ?? incoming.install_id;
      const e: ValidEvent = installId === incoming.install_id ? incoming : { ...incoming, install_id: installId };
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
        ip_country: null,
        ip_country_at: null,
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
      if (e.ip_country && (rec.ip_country_at === null || e.received_at >= rec.ip_country_at)) {
        rec.ip_country = e.ip_country;
        rec.ip_country_at = e.received_at;
      }
      this.installs.set(e.install_id, rec);
      const dedupeKey = eventDedupeKey(e);
      if (!this.eventIds.has(e.event_id) && !this.eventKeys.has(dedupeKey)) {
        this.eventIds.add(e.event_id);
        this.eventKeys.add(dedupeKey);
        this.events.push(e);
        accepted++;
      } else {
        duplicates++;
      }
    }
    return { accepted, duplicates, installs_merged: installsMerged };
  }

  async dedupeInstalls(): Promise<DedupeResult> {
    return { events_removed: 0, installs_merged: 0 };
  }

  async forgetInstall(installId: string): Promise<boolean> {
    const ids = new Set<string>([installId]);
    for (let pass = 0; pass < 10; pass++) {
      let added = false;
      for (const [alias, canonical] of this.aliases) {
        if (!ids.has(alias) && !ids.has(canonical)) continue;
        for (const id of [alias, canonical]) {
          if (!ids.has(id)) { ids.add(id); added = true; }
        }
      }
      if (!added) break;
    }
    let existed = false;
    for (const id of ids) existed = this.installs.delete(id) || existed;
    for (const [alias, canonical] of [...this.aliases]) {
      if (ids.has(alias) || ids.has(canonical)) this.aliases.delete(alias);
    }
    for (const key of [...this.rate.keys()]) {
      const bucket = key.slice(0, key.lastIndexOf("|"));
      if ([...ids].some((id) => bucket === `i:${id}` || bucket === `fb:${id}`)) {
        this.rate.delete(key);
      }
    }
    this.events = this.events.filter((e) => {
      if (ids.has(e.install_id)) {
        this.eventIds.delete(e.event_id);
        this.eventKeys.delete(eventDedupeKey(e));
      }
      return !ids.has(e.install_id);
    });
    const removedFeedbackIds = new Set(
      this.feedbackItems.filter((f) => ids.has(f.install_id)).map((f) => f.id),
    );
    this.feedbackItems = this.feedbackItems.filter((f) => !ids.has(f.install_id));
    this.replyItems = this.replyItems.filter(
      (r) => !ids.has(r.install_id) && !removedFeedbackIds.has(r.feedback_id),
    );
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

  async publicStats(now: number): Promise<PublicStats> {
    const since = now - 7 * DAY_S;
    let started = 0, completed = 0, seconds = 0, mb = 0;
    for (const e of this.events) {
      if (e.occurred_at < since) continue;
      if (e.type === "recording_started") started++;
      else if (e.type === "recording_completed") {
        completed++;
        seconds += e.recording_seconds ?? 0;
        mb += e.file_size_mb ?? 0;
      }
    }
    const active = [...this.installs.values()].filter((i) => i.last_seen_at >= since);
    const countries = new Set(
      active.map((i) => i.ip_country).filter((code): code is string => typeof code === "string" && code.length === 2),
    );
    return {
      generated_at: now,
      window_days: 7,
      recordings_started: started,
      recordings_completed: completed,
      average_recording_seconds: completed > 0 ? Math.round((seconds / completed) * 1000) / 1000 : null,
      data_recorded_mb: Math.round(mb * 1000) / 1000,
      active_installs: active.length,
      countries: countries.size,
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
      const detail = e.error_detail && e.error_detail !== "unclassified" ? e.error_detail : null;
      const key = `${kind}|${detail ?? ""}`;
      const row = groups.get(key) ?? { error_kind: kind, error_stage: stage, error_detail: detail, count: 0, last_seen_at: null };
      row.count++;
      row.last_seen_at = Math.max(row.last_seen_at ?? 0, e.occurred_at);
      groups.set(key, row);
    }
    return [...groups.values()].sort((a, b) => b.count - a.count).slice(0, limit);
  }

  async feed(limit: number): Promise<FeedRow[]> {
    const rows: FeedRow[] = [];
    let lastKey = "";
    for (let idx = this.events.length - 1; idx >= 0; idx--) {
      const e = this.events[idx]!;
      const detail = e.error_detail === "unclassified" ? null : e.error_detail;
      const row: FeedRow = {
        id: idx + 1,
        install_short: e.install_id.slice(0, 8),
        event_type: e.type,
        occurred_at: e.occurred_at,
        received_at: e.received_at,
        app_version: e.app_version,
        os: e.os,
        error_kind: e.error_kind,
        error_detail: detail,
        recording_seconds: e.recording_seconds,
        occurrences: 1,
      };
      const key = [row.install_short, row.event_type, row.error_kind, row.error_detail,
        row.recording_seconds, row.app_version].join("\x1f");
      const prev = rows[rows.length - 1];
      if (prev && key === lastKey && Math.abs(prev.occurred_at - row.occurred_at) <= 60) {
        prev.occurrences++;
        continue;
      }
      rows.push(row);
      lastKey = key;
      if (rows.length >= limit) break;
    }
    return rows;
  }

  async submitFeedback(feedback: ValidFeedback): Promise<void> {
    const install = this.installs.get(feedback.install_id);
    this.feedbackItems.push({
      id: this.feedbackItems.length + 1,
      install_id: feedback.install_id,
      install_short: feedback.install_id.slice(0, 8),
      category: feedback.category,
      message: feedback.message,
      app_version: install?.app_version ?? null,
      os: install?.os ?? null,
      created_at: feedback.created_at,
      reply_count: 0,
      last_reply_at: null,
    });
  }

  async feedback(limit: number): Promise<FeedbackItem[]> {
    const replies = new Map<number, { count: number; last: number }>();
    for (const reply of this.replyItems) {
      const row = replies.get(reply.feedback_id) ?? { count: 0, last: 0 };
      row.count++;
      row.last = Math.max(row.last, reply.created_at);
      replies.set(reply.feedback_id, row);
    }
    return [...this.feedbackItems]
      .sort((a, b) => b.created_at - a.created_at || b.id - a.id)
      .slice(0, limit)
      .map(({ install_id: _installId, ...item }) => {
        const row = replies.get(item.id);
        return { ...item, reply_count: row?.count ?? 0, last_reply_at: row?.last ?? null };
      });
  }

  async addFeedbackReply(feedbackId: number, message: string, now: number): Promise<ReplyItem | null> {
    const feedback = this.feedbackItems.find((f) => f.id === feedbackId);
    if (!feedback) return null;
    this.replySeq++;
    this.replyItems.push({
      id: this.replySeq,
      feedback_id: feedbackId,
      install_id: feedback.install_id,
      message,
      created_at: now,
    });
    return { id: this.replySeq, feedback_id: feedbackId, message, created_at: now };
  }

  async repliesForInstall(installId: string): Promise<ReplyItem[]> {
    return this.replyItems
      .filter((r) => r.install_id === installId)
      .sort((a, b) => b.created_at - a.created_at || b.id - a.id)
      .slice(0, MAX_REPLIES)
      .map(({ install_id: _installId, ...item }) => item);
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
        ip_country: i.ip_country,
        ip_country_at: i.ip_country_at,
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
      geography: (() => {
        const activeSince = now - 30 * DAY_S;
        const counts = new Map<string, { installs: number; active_30d: number }>();
        let unknown_installs = 0;
        for (const inst of installs) {
          const code = inst.ip_country ?? "";
          if (!ISO_COUNTRY_CODES.has(code)) {
            unknown_installs++;
            continue;
          }
          const row = counts.get(code) ?? { installs: 0, active_30d: 0 };
          row.installs++;
          if (inst.last_seen_at >= activeSince) row.active_30d++;
          counts.set(code, row);
        }
        return {
          countries: [...counts.entries()]
            .map(([country, row]) => ({ country, ...row }))
            .sort((a, b) => b.installs - a.installs || a.country.localeCompare(b.country)),
          unknown_installs,
        };
      })(),
    };
  }

  async health(now: number): Promise<HealthDiag> {
    const hourAgo = now - 3600;
    const lastHour = this.events.filter((e) => e.occurred_at >= hourAgo);
    const errors = lastHour.filter((e) => e.type === "app_error" || e.type === "recording_failed").length;
    const rate = lastHour.length ? errors / lastHour.length : null;
    const status: HealthDiag["status"] = lastHour.length === 0
      ? "idle"
      : (errors >= 5 && rate !== null && rate >= 0.2) ? "client_errors" : "healthy";
    const status_reason = status === "idle"
      ? "No events in the last hour"
      : status === "client_errors"
        ? `${Math.round((rate ?? 0) * 100)}% of ${lastHour.length} events were client errors in the last hour`
        : "Ingestion is receiving events without an elevated client error rate";
    const machineCounts = new Map<string, number>();
    for (const key of this.machineKeys.values()) machineCounts.set(key, (machineCounts.get(key) ?? 0) + 1);
    const duplicateInstalls = [...machineCounts.values()].reduce((sum, n) => sum + Math.max(0, n - 1), 0);
    return {
      generated_at: now,
      status,
      status_reason,
      events_total: this.events.length,
      events_last_hour: lastHour.length,
      errors_last_hour: errors,
      error_rate_last_hour: rate,
      installs_active_1h: [...this.installs.values()].filter((i) => i.last_seen_at >= hourAgo).length,
      duplicate_installs: duplicateInstalls,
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
    const repliesBefore = this.replyItems.length;
    this.replyItems = this.replyItems.filter((r) => r.created_at >= eventOlderThan);
    const repliesDeleted = repliesBefore - this.replyItems.length;
    const feedbackBefore = this.feedbackItems.length;
    this.feedbackItems = this.feedbackItems.filter((f) => f.created_at >= eventOlderThan);
    const remainingFeedbackIds = new Set(this.feedbackItems.map((f) => f.id));
    this.replyItems = this.replyItems.filter((r) => remainingFeedbackIds.has(r.feedback_id));
    return {
      eventsDeleted: before - this.events.length,
      rateDeleted,
      feedbackDeleted: feedbackBefore - this.feedbackItems.length,
      repliesDeleted,
    };
  }
}
