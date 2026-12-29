// Shared types for the telemetry Worker. Epoch seconds everywhere.

export interface Env {
  /** Cloudflare D1 binding (fallback when no Turso/libSQL URL is set). */
  DB?: D1Like;
  /** libSQL/Turso database URL. When set, it takes precedence over DB. */
  TURSO_DATABASE_URL?: string;
  /** Auth token for the libSQL/Turso database. */
  TURSO_AUTH_TOKEN?: string;
  ADMIN_TOKEN?: string;
  ADMIN_ORIGIN?: string;
  RATE_LIMIT_SALT?: string;
}

/** Minimal subset of the D1 API we use (keeps tests free of workers-types). */
export interface D1Like {
  prepare(sql: string): D1Prepared;
  batch(statements: D1Prepared[]): Promise<unknown[]>;
}

export interface D1Prepared {
  bind(...values: unknown[]): D1Prepared;
  all<T = Record<string, unknown>>(): Promise<{ results: T[] }>;
  first<T = Record<string, unknown>>(): Promise<T | null>;
  run(): Promise<unknown>;
}

export type EventType =
  | "app_started"
  | "app_shutdown"
  | "heartbeat"
  | "recording_started"
  | "recording_completed"
  | "recording_failed"
  | "app_error";

export interface ValidEvent {
  event_id: string;
  install_id: string;
  session_id: string | null;
  type: EventType;
  occurred_at: number;
  received_at: number;
  app_version: string | null;
  os: string | null;
  arch: string | null;
  duration_sec: number | null;
  recording_seconds: number | null;
  file_size_mb: number | null;
  automatic: number | null;
  concurrent_recordings: number | null;
  account_count: number | null;
  error_kind: string | null;
  error_stage: string | null;
  error_detail: string | null;
  cdn_index: number | null;
  cdn_count: number | null;
  username: string | null;
  snapshot: Record<string, number | string | string[]> | null;
  /** Server-derived ISO country code from the connecting request (never client-sent). */
  ip_country: string | null;
}

export interface CreatorRow {
  username: string;
  installs_tracking: number;
  recordings_completed: number;
}

export interface DistributionRow {
  value: string;
  installs: number;
  share: number;
}

export interface CountryGeoRow {
  country: string;
  installs: number;
  active_30d: number;
}

export interface CountryGeography {
  countries: CountryGeoRow[];
  unknown_installs: number;
}

export interface Insights {
  generated_at: number;
  fleet: { total: number; with_snapshot: number; coverage: number; latest_snapshot_at: number | null };
  /** Mean of each numeric snapshot field across installs reporting it. */
  averages: Record<string, number | null>;
  /** Install-count distributions of categorical snapshot fields. */
  distributions: Record<string, DistributionRow[]>;
  recordings: { failover_pct: number | null; cdn_index_avg: number | null };
  top_creators: CreatorRow[];
  /** Country distribution from installations, never raw IPs. */
  geography: CountryGeography;
}

export interface Overview {
  generated_at: number;
  installs: { total: number; active_24h: number; active_7d: number; active_30d: number; active_1h: number };
  events_24h: number;
  heartbeats_24h: number;
  sessions_24h: number;
  recordings_24h: { started: number; completed: number; failed: number; success_rate: number | null };
  recordings_7d: { started: number; completed: number; failed: number; seconds: number; avg_seconds: number | null; success_rate: number | null; total_mb: number };
  errors_24h: number;
  error_rate_24h: number | null;
  avg_session_seconds_7d: number | null;
}

export interface VersionRow {
  app_version: string;
  installs: number;
  share: number;
  last_seen_at: number | null;
}

export interface SeriesRow {
  bucket: number;
  total: number;
  active_installs: number;
  recordings_started: number;
  recordings_completed: number;
  recordings_failed: number;
  errors: number;
  heartbeats: number;
}

export interface ErrorGroupRow {
  error_kind: string;
  error_stage: string;
  error_detail: string | null;
  count: number;
  last_seen_at: number | null;
}

export interface FeedRow {
  id: number;
  install_short: string;
  event_type: string;
  occurred_at: number;
  received_at: number;
  app_version: string | null;
  os: string | null;
  error_kind: string | null;
  error_detail: string | null;
  recording_seconds: number | null;
  /** Number of identical events collapsed into this feed row. */
  occurrences: number;
}

export type FeedbackCategory = "bug" | "idea" | "question" | "other";

export interface FeedbackItem {
  id: number;
  install_short: string;
  category: FeedbackCategory;
  message: string;
  app_version: string | null;
  os: string | null;
  created_at: number;
  reply_count: number;
  last_reply_at: number | null;
}

/** Maintainer answer delivered to the install that submitted the feedback. */
export interface ReplyItem {
  id: number;
  feedback_id: number;
  message: string;
  created_at: number;
}

/** Maximum replies returned to one install by GET /api/telemetry/replies. */
export const MAX_REPLIES = 25;

/** Redacted feedback ready to store; version and os come from the install row. */
export interface ValidFeedback {
  install_id: string;
  category: FeedbackCategory;
  message: string;
  created_at: number;
}

export interface InstallationRow {
  install_id: string;
  install_short: string;
  first_seen_at: number;
  last_seen_at: number;
  last_heartbeat_at: number | null;
  app_version: string | null;
  os: string | null;
  arch: string | null;
  events: number;
  recordings_started: number;
  recordings_completed: number;
  recordings_failed: number;
  recording_seconds_total: number;
  errors: number;
  account_count_last: number | null;
  /** Server-derived ISO country code + timestamp (admin-only; erased on forget). */
  ip_country: string | null;
  ip_country_at: number | null;
  snapshot_at: number | null;
  /** Latest heartbeat snapshot (hardware, settings, aggregate counters). */
  snapshot: Record<string, number | string | string[]> | null;
}

export type HealthStatus = "healthy" | "idle" | "client_errors";

export interface HealthDiag {
  generated_at: number;
  status: HealthStatus;
  status_reason: string;
  events_total: number;
  events_last_hour: number;
  errors_last_hour: number;
  error_rate_last_hour: number | null;
  installs_active_1h: number;
  duplicate_installs: number;
  oldest_event_at: number | null;
  newest_event_at: number | null;
}

export interface PublicStats {
  generated_at: number;
  window_days: number;
  recordings_started: number;
  recordings_completed: number;
  average_recording_seconds: number | null;
  data_recorded_mb: number;
  active_installs: number;
  countries: number;
}

export interface IngestResult {
  accepted: number;
  duplicates: number;
  installs_merged: number;
}

export interface DedupeResult {
  events_removed: number;
  installs_merged: number;
}

export interface Store {
  ping(): Promise<boolean>;
  ingest(events: ValidEvent[]): Promise<IngestResult>;
  dedupeInstalls(): Promise<DedupeResult>;
  forgetInstall(installId: string): Promise<boolean>;
  rateHit(key: string, windowStart: number, amount: number): Promise<number>;
  overview(now: number): Promise<Overview>;
  publicStats(now: number): Promise<PublicStats>;
  versions(): Promise<VersionRow[]>;
  series(since: number, bucketSeconds: number): Promise<SeriesRow[]>;
  recordingStats(since: number): Promise<Overview["recordings_7d"]>;
  errorsGrouped(since: number, limit?: number): Promise<ErrorGroupRow[]>;
  feed(limit: number): Promise<FeedRow[]>;
  submitFeedback(feedback: ValidFeedback): Promise<void>;
  feedback(limit: number): Promise<FeedbackItem[]>;
  addFeedbackReply(feedbackId: number, message: string, now: number): Promise<ReplyItem | null>;
  repliesForInstall(installId: string): Promise<ReplyItem[]>;
  installations(limit: number, offset: number): Promise<{ rows: InstallationRow[]; total: number }>;
  insights(now: number): Promise<Insights>;
  health(now: number): Promise<HealthDiag>;
  prune(eventOlderThan: number, rateOlderThan: number): Promise<{
    eventsDeleted: number;
    rateDeleted: number;
    feedbackDeleted: number;
    repliesDeleted: number;
  }>;
}
