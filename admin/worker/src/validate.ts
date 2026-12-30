// Strict allowlist validation for telemetry payloads.
//
// The desktop client builds events field-by-field, and the server re-checks
// every field. Tracked creator handles are allowed. Anything outside the
// allowlist — in particular URLs, filenames, cookies, room ids or free-text
// messages — is rejected.
// These lists must stay in sync with internal/telemetry/telemetry.go.

import type { EventType, FeedbackCategory, ValidEvent, ValidFeedback } from "./types";

export const EVENT_TYPES: ReadonlySet<string> = new Set([
  "app_started",
  "app_shutdown",
  "heartbeat",
  "recording_started",
  "recording_completed",
  "recording_failed",
  "app_error",
]);

export const ERROR_KINDS: ReadonlySet<string> = new Set([
  "ffmpeg_missing",
  "network",
  "timeout",
  "disk_full",
  "stream_unavailable",
  "stream_stalled",
  "conversion_failed",
  "live_detection_failed",
  "storage_failed",
  "blocked_or_challenge",
  "rate_limited",
  "http_error",
  "file_in_use",
  "permission_denied",
  "cookie_failed",
  "invalid_response",
  "telegram_failed",
  "other",
]);

// Detail slugs are codes (exception class, HTTP/OS/curl error number, fixed
// phrase) — never message text. Same bound as the desktop client.
export const ERROR_DETAIL_RE = /^[a-z0-9_-]{1,48}$/;

export const ERROR_STAGES: ReadonlySet<string> = new Set([
  "startup",
  "recording",
  "conversion",
  "preview",
  "storage",
  "app",
]);

/** Every key a telemetry event may carry. Anything else rejects the event. */
export const ALLOWED_KEYS: ReadonlySet<string> = new Set([
  "event_id",
  "install_id",
  "session_id",
  "type",
  "ts",
  "app_version",
  "os",
  "arch",
  "duration_sec",
  "recording_seconds",
  "file_size_mb",
  "automatic",
  "concurrent_recordings",
  "account_count",
  "error_kind",
  "error_stage",
  "error_detail",
  "cdn_index",
  "cdn_count",
  "snapshot",
  "username",
]);

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const VERSION_RE = /^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/;
const TOKEN_RE = /^[a-z0-9_-]{1,32}$/;

const WEEK_S = 7 * 24 * 3600;
const NUMERIC_BOUNDS: Record<string, [number, number]> = {
  duration_sec: [0, WEEK_S],
  recording_seconds: [0, WEEK_S],
  file_size_mb: [0, 1024 * 1024],
  concurrent_recordings: [0, 64],
  account_count: [0, 100000],
  cdn_index: [0, 64],
  cdn_count: [0, 64],
};

// Heartbeat snapshot allowlist (mirrors telemetry.py SNAPSHOT_*).
export const SNAPSHOT_NUMERIC_BOUNDS: Record<string, [number, number]> = {
  poll_interval_sec: [0, 86400],
  max_concurrent_setting: [0, 64],
  check_concurrency_setting: [0, 64],
  grid_max_tiles_setting: [0, 64],
  retention_days_setting: [0, 36500],
  min_free_gb_setting: [0, 100000],
  auto_record_enabled: [0, 1],
  rate_saver_enabled: [0, 1],
  update_check_enabled: [0, 1],
  use_tikrec_enabled: [0, 1],
  ffmpeg_available: [0, 1],
  accounts_tracked: [0, 100000],
  accounts_live_now: [0, 100000],
  accounts_recording_now: [0, 100000],
  accounts_auto_record: [0, 100000],
  cookie_profile_count: [0, 10000],
  recordings_local_count: [0, 1000000],
  recordings_local_size_mb: [0, 104857600],
  output_free_gb: [0, 1048576],
  local_total_sessions: [0, 10000000],
  local_total_recording_seconds: [0, 1000000000],
  session_recordings_completed: [0, 1000000],
  session_recordings_failed: [0, 1000000],
  session_errors: [0, 1000000],
  checks_full_total: [0, 10000000],
  checks_skipped_total: [0, 10000000],
  rate_limit_hits_total: [0, 10000000],
  p95_latency_ms: [0, 3600000],
  cpu_logical_cores: [0, 1024],
  cpu_physical_cores: [0, 1024],
  ram_total_gb: [0, 1048576],
  ram_available_gb: [0, 1048576],
  ram_used_pct: [0, 100],
  gpu_count: [0, 16],
  gpu_vram_mb: [0, 1048576],
  output_total_gb: [0, 1048576],
  system_uptime_sec: [0, 1000000000],
  tz_offset_minutes: [-840, 840],
};
export const SNAPSHOT_ENUM_FIELDS = new Set([
  "encoder_setting",
  "preview_quality",
  "theme",
  "fingerprint_profile",
  "os_release",
  "python_version",
  "locale_primary",
]);
/** Short hardware model names (CPU/GPU). Mirrors telemetry.py exactly. */
export const SNAPSHOT_TEXT_FIELDS = new Set(["cpu_model", "gpu_model"]);
const SNAPSHOT_TOKEN_RE = /^[a-z0-9_-]{1,32}$/;
const SNAPSHOT_TEXT_RE = /^[A-Za-z0-9][A-Za-z0-9 ()+.,-]{0,63}$/;
const SNAPSHOT_OS_VERSION_RE = /^[0-9][0-9.]{0,19}$/;
const SNAPSHOT_VERSION_RE = /^[0-9][0-9.]{0,15}$/;
const SNAPSHOT_LOCALE_RE = /^[a-z]{2,3}$/;

export type SnapshotMap = Record<string, number | string | string[]>;

const USERNAME_RE = /^[A-Za-z0-9._-]{1,64}$/;

export function normalizeUsername(value: unknown): string | null {
  if (typeof value !== "string") return null;
  const name = value.trim().replace(/^@+/, "").toLowerCase();
  if (!name || !USERNAME_RE.test(name) || !name.replace(/[._-]/g, "")) return null;
  return name;
}

export function validateSnapshot(
  raw: unknown,
): { ok: true; snapshot: SnapshotMap | null } | { ok: false; error: string } {
  if (raw === undefined || raw === null) return { ok: true, snapshot: null };
  if (typeof raw !== "object" || Array.isArray(raw)) {
    return { ok: false, error: "snapshot must be an object" };
  }
  const obj = raw as Record<string, unknown>;
  const keys = Object.keys(obj);
  if (keys.length > 64) return { ok: false, error: "snapshot has too many fields" };
  const clean: SnapshotMap = {};
  for (const key of keys) {
    const value = obj[key];
    if (key === "tracked_usernames") {
      if (!Array.isArray(value) || value.length > 200) {
        return { ok: false, error: "snapshot.tracked_usernames must be an array of at most 200 handles" };
      }
      const names: string[] = [];
      for (const entry of value) {
        const name = normalizeUsername(entry);
        if (!name) return { ok: false, error: "snapshot.tracked_usernames contains an invalid handle" };
        if (!names.includes(name)) names.push(name);
      }
      if (names.length) clean[key] = names;
      continue;
    }
    const bounds = SNAPSHOT_NUMERIC_BOUNDS[key];
    if (bounds) {
      if (typeof value !== "number" || !Number.isFinite(value) || value < bounds[0] || value > bounds[1]) {
        return { ok: false, error: `snapshot.${key} out of range` };
      }
      clean[key] = value;
      continue;
    }
    if (SNAPSHOT_TEXT_FIELDS.has(key)) {
      if (typeof value !== "string") return { ok: false, error: `snapshot.${key} must be a string` };
      if (value !== value.trim() || !SNAPSHOT_TEXT_RE.test(value)) {
        return { ok: false, error: `snapshot.${key} is malformed` };
      }
      clean[key] = value;
      continue;
    }
    if (key === "os_version") {
      if (typeof value !== "string" || !SNAPSHOT_OS_VERSION_RE.test(value)) {
        return { ok: false, error: "snapshot.os_version is malformed" };
      }
      clean[key] = value;
      continue;
    }
    if (SNAPSHOT_ENUM_FIELDS.has(key)) {
      if (typeof value !== "string") return { ok: false, error: `snapshot.${key} must be a string` };
      const ok =
        key === "python_version"
          ? SNAPSHOT_VERSION_RE.test(value)
          : key === "locale_primary"
            ? SNAPSHOT_LOCALE_RE.test(value)
            : SNAPSHOT_TOKEN_RE.test(value);
      if (!ok) return { ok: false, error: `snapshot.${key} is malformed` };
      clean[key] = value;
      continue;
    }
    return { ok: false, error: `snapshot field not allowed: ${key}` };
  }
  return { ok: true, snapshot: Object.keys(clean).length ? clean : null };
}

export const MAX_BATCH_EVENTS = 50;
export const MAX_BODY_BYTES = 64 * 1024;

export const FEEDBACK_CATEGORIES: ReadonlySet<string> = new Set([
  "bug",
  "idea",
  "question",
  "other",
]);
export const MAX_FEEDBACK_MESSAGE_CHARS = 1000;
const FEEDBACK_ALLOWED_KEYS: ReadonlySet<string> = new Set([
  "install_id",
  "category",
  "message",
]);

// Feedback is free text, so strip control characters and redact anything that
// could identify a user or carry a credential before it reaches D1.
const FEEDBACK_CONTROL_RE = /[\u0000-\u001f\u007f-\u009f]/g;
const FEEDBACK_URL_RE = /https?:\/\/[^\s<>"']+/gi;
const FEEDBACK_EMAIL_RE = /[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/g;
const FEEDBACK_TOKEN_RE = /[A-Za-z0-9+/=_~-]{32,}/g;

export function redactFeedbackMessage(raw: string): string {
  return raw
    .replace(FEEDBACK_CONTROL_RE, "")
    .replace(FEEDBACK_URL_RE, "[redacted]")
    .replace(FEEDBACK_EMAIL_RE, "[redacted]")
    // Require a digit or base64 punctuation so long plain-letter runs in a
    // message are not mistaken for tokens.
    .replace(FEEDBACK_TOKEN_RE, (run) => (/[0-9+/=_~-]/.test(run) ? "[redacted]" : run))
    .trim();
}

export type FeedbackValidationResult =
  | { ok: true; feedback: ValidFeedback }
  | { ok: false; error: string };

/** Strict allowlist for POST /api/telemetry/feedback. */
export function validateFeedback(raw: unknown, nowS: number): FeedbackValidationResult {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    return { ok: false, error: "feedback must be an object" };
  }
  const obj = raw as Record<string, unknown>;
  for (const key of Object.keys(obj)) {
    if (!FEEDBACK_ALLOWED_KEYS.has(key)) return { ok: false, error: `field not allowed: ${key}` };
  }
  if (!isUuid(obj.install_id)) return { ok: false, error: "install_id must be a UUID" };
  if (typeof obj.category !== "string" || !FEEDBACK_CATEGORIES.has(obj.category)) {
    return { ok: false, error: "category is not a known feedback category" };
  }
  if (typeof obj.message !== "string") return { ok: false, error: "message must be a string" };
  const message = redactFeedbackMessage(obj.message);
  if (!message.length) return { ok: false, error: "message must not be empty" };
  if (message.length > MAX_FEEDBACK_MESSAGE_CHARS) {
    return { ok: false, error: `message must be at most ${MAX_FEEDBACK_MESSAGE_CHARS} chars` };
  }
  return {
    ok: true,
    feedback: {
      install_id: obj.install_id.toLowerCase(),
      category: obj.category as FeedbackCategory,
      message,
      created_at: nowS,
    },
  };
}

export type ReplyValidationResult =
  | { ok: true; message: string }
  | { ok: false; error: string };

const REPLY_ALLOWED_KEYS: ReadonlySet<string> = new Set(["message"]);

/**
 * Validate a maintainer reply. Admin-authored text may contain URLs, so only
 * control characters are stripped; no redaction is applied here.
 */
export function validateReplyBody(raw: unknown): ReplyValidationResult {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    return { ok: false, error: "reply must be an object" };
  }
  const obj = raw as Record<string, unknown>;
  for (const key of Object.keys(obj)) {
    if (!REPLY_ALLOWED_KEYS.has(key)) return { ok: false, error: `field not allowed: ${key}` };
  }
  if (typeof obj.message !== "string") return { ok: false, error: "message must be a string" };
  const message = obj.message.replace(FEEDBACK_CONTROL_RE, "").trim();
  if (!message.length) return { ok: false, error: "message must not be empty" };
  if (message.length > MAX_FEEDBACK_MESSAGE_CHARS) {
    return { ok: false, error: `message must be at most ${MAX_FEEDBACK_MESSAGE_CHARS} chars` };
  }
  return { ok: true, message };
}

export function isUuid(value: unknown): value is string {
  return typeof value === "string" && UUID_RE.test(value);
}

function optionalNumber(
  raw: Record<string, unknown>,
  key: string,
): { value: number | null; error?: string } {
  const value = raw[key];
  if (value === undefined || value === null) return { value: null };
  if (typeof value !== "number" || !Number.isFinite(value)) {
    return { value: null, error: `${key} must be a finite number` };
  }
  const [lo, hi] = NUMERIC_BOUNDS[key] ?? [0, 0];
  if (value < lo || value > hi) return { value: null, error: `${key} out of range` };
  return { value };
}

export type ValidationResult =
  | { ok: true; event: ValidEvent }
  | { ok: false; error: string };

/**
 * Validate one raw event object. `nowS` is server time in epoch seconds;
 * event timestamps may be up to 30 days old (offline queue) and 1 day in
 * the future (clock skew), never more.
 */
export function validateEvent(raw: unknown, nowS: number, receivedAtS: number): ValidationResult {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    return { ok: false, error: "event must be an object" };
  }
  const obj = raw as Record<string, unknown>;
  for (const key of Object.keys(obj)) {
    if (!ALLOWED_KEYS.has(key)) return { ok: false, error: `field not allowed: ${key}` };
  }
  if (!isUuid(obj.event_id)) return { ok: false, error: "event_id must be a UUID" };
  if (!isUuid(obj.install_id)) return { ok: false, error: "install_id must be a UUID" };
  if (obj.session_id !== undefined && obj.session_id !== null && !isUuid(obj.session_id)) {
    return { ok: false, error: "session_id must be a UUID" };
  }
  if (typeof obj.type !== "string" || !EVENT_TYPES.has(obj.type)) {
    return { ok: false, error: "type is not a known telemetry event" };
  }
  if (typeof obj.ts !== "string") return { ok: false, error: "ts must be an ISO timestamp" };
  const occurredMs = Date.parse(obj.ts);
  if (!Number.isFinite(occurredMs)) return { ok: false, error: "ts is not a valid timestamp" };
  const occurredAt = Math.floor(occurredMs / 1000);
  if (occurredAt < nowS - 30 * 86400 || occurredAt > nowS + 86400) {
    return { ok: false, error: "ts out of acceptable range" };
  }

  let appVersion: string | null = null;
  if (obj.app_version !== undefined && obj.app_version !== null) {
    if (typeof obj.app_version !== "string" || !VERSION_RE.test(obj.app_version)) {
      return { ok: false, error: "app_version is malformed" };
    }
    appVersion = obj.app_version;
  }
  for (const field of ["os", "arch"] as const) {
    const value = obj[field];
    if (value !== undefined && value !== null && (typeof value !== "string" || !TOKEN_RE.test(value))) {
      return { ok: false, error: `${field} is malformed` };
    }
  }

  let automatic: number | null = null;
  if (obj.automatic !== undefined && obj.automatic !== null) {
    if (obj.automatic === true) automatic = 1;
    else if (obj.automatic === false) automatic = 0;
    else if (obj.automatic === 0 || obj.automatic === 1) automatic = obj.automatic;
    else return { ok: false, error: "automatic must be 0 or 1" };
  }

  const numbers: Record<string, number | null> = {};
  for (const key of Object.keys(NUMERIC_BOUNDS)) {
    const result = optionalNumber(obj, key);
    if (result.error) return { ok: false, error: result.error };
    numbers[key] = result.value;
  }

  let errorKind: string | null = null;
  if (obj.error_kind !== undefined && obj.error_kind !== null) {
    if (typeof obj.error_kind !== "string" || !ERROR_KINDS.has(obj.error_kind)) {
      return { ok: false, error: "error_kind is not a known category" };
    }
    errorKind = obj.error_kind;
  }
  let errorStage: string | null = null;
  if (obj.error_stage !== undefined && obj.error_stage !== null) {
    if (typeof obj.error_stage !== "string" || !ERROR_STAGES.has(obj.error_stage)) {
      return { ok: false, error: "error_stage is not a known category" };
    }
    errorStage = obj.error_stage;
  }
  let errorDetail: string | null = null;
  if (obj.error_detail !== undefined && obj.error_detail !== null) {
    if (typeof obj.error_detail !== "string" || !ERROR_DETAIL_RE.test(obj.error_detail)) {
      return { ok: false, error: "error_detail is malformed" };
    }
    // "unclassified" is a placeholder, not a detail: normalizing it to null
    // keeps it from creating a second, identical-looking error group.
    if (obj.error_detail !== "unclassified") errorDetail = obj.error_detail;
  }
  if (obj.type === "app_error" || obj.type === "recording_failed") {
    errorKind = errorKind ?? "other";
    errorStage = errorStage ?? (obj.type === "recording_failed" ? "recording" : "app");
  }

  const snapshotResult = validateSnapshot(obj.snapshot);
  if (!snapshotResult.ok) return { ok: false, error: snapshotResult.error };

  let username: string | null = null;
  if (obj.username !== undefined && obj.username !== null) {
    username = normalizeUsername(obj.username);
    if (!username) return { ok: false, error: "username is malformed" };
  }

  return {
    ok: true,
    event: {
      event_id: (obj.event_id as string).toLowerCase(),
      install_id: (obj.install_id as string).toLowerCase(),
      session_id: typeof obj.session_id === "string" ? obj.session_id.toLowerCase() : null,
      type: obj.type as EventType,
      occurred_at: occurredAt,
      received_at: receivedAtS,
      app_version: appVersion,
      os: (obj.os as string) ?? null,
      arch: (obj.arch as string) ?? null,
      duration_sec: numbers.duration_sec ?? null,
      recording_seconds: numbers.recording_seconds ?? null,
      file_size_mb: numbers.file_size_mb ?? null,
      automatic,
      concurrent_recordings: numbers.concurrent_recordings ?? null,
      account_count: numbers.account_count ?? null,
      error_kind: errorKind,
      error_stage: errorStage,
      error_detail: errorDetail,
      cdn_index: numbers.cdn_index ?? null,
      cdn_count: numbers.cdn_count ?? null,
      username,
      snapshot: snapshotResult.snapshot,
      // Filled in by the request handler from the connection, never the body.
      ip_country: null,
    },
  };
}
