// Strict allowlist validation for telemetry payloads.
//
// The desktop client builds events field-by-field, and the server re-checks
// every field. Anything outside the allowlist — in particular usernames,
// URLs, filenames, cookies, room ids or free-text messages — is rejected.
// These lists must stay in sync with src/gui/webapp/telemetry.py.

import type { EventType, ValidEvent } from "./types";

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
  "conversion_failed",
  "live_detection_failed",
  "storage_failed",
  "blocked_or_challenge",
  "other",
]);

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
};

export const MAX_BATCH_EVENTS = 50;
export const MAX_BODY_BYTES = 64 * 1024;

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
  if (obj.type === "app_error" || obj.type === "recording_failed") {
    errorKind = errorKind ?? "other";
    errorStage = errorStage ?? (obj.type === "recording_failed" ? "recording" : "app");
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
    },
  };
}
