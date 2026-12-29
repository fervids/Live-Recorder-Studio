// Response shapes from the telemetry Worker (admin/worker/src/types.ts).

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

export interface RecordingStats {
  started: number;
  completed: number;
  failed: number;
  seconds: number;
  avg_seconds: number | null;
  success_rate: number | null;
  total_mb: number;
}

export interface ErrorGroup {
  error_kind: string;
  error_stage: string;
  error_detail: string | null;
  count: number;
  last_seen_at: number | null;
}

export interface FeedItem {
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
  occurrences: number;
}

export interface InstallationSnapshot {
  [key: string]: number | string | string[] | undefined;
}

export interface Installation {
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
  /** Server-derived ISO country code + timestamp (admin-only). */
  ip_country: string | null;
  ip_country_at: number | null;
  snapshot_at: number | null;
  /** Latest heartbeat snapshot: hardware, settings, aggregate counters. */
  snapshot: InstallationSnapshot | null;
}

export interface FeedbackItem {
  id: number;
  install_short: string;
  category: "bug" | "idea" | "question" | "other";
  message: string;
  app_version: string | null;
  os: string | null;
  created_at: number;
  reply_count: number;
  last_reply_at: number | null;
}

export interface ReplyItem {
  id: number;
  feedback_id: number;
  message: string;
  created_at: number;
}

export interface HealthDiag {
  generated_at: number;
  status: "healthy" | "idle" | "client_errors";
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

export interface DistributionRow {
  value: string;
  installs: number;
  share: number;
}

export interface CreatorRow {
  username: string;
  installs_tracking: number;
  recordings_completed: number;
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
  averages: Record<string, number | null>;
  distributions: Record<string, DistributionRow[]>;
  recordings: { failover_pct: number | null; cdn_index_avg: number | null };
  top_creators: CreatorRow[];
  geography: CountryGeography;
}

export type RangeName = "24h" | "7d" | "30d";
