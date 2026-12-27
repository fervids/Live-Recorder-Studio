// Server-side dedupe fingerprints. All inputs are values the collector
// already derives from the request or stores on the installation row, so
// these hashes add no new personal data.

import type { ValidEvent } from "./types";

/** Deterministic 64-bit FNV-1a hex digest. */
export function fingerprint(parts: unknown[]): string {
  const text = parts.map((p) => (p == null ? "" : String(p))).join("\x1f");
  let h = 0xcbf29ce484222325n;
  const prime = 0x100000001b3n;
  for (let i = 0; i < text.length; i++) {
    h ^= BigInt(text.charCodeAt(i));
    h = (h * prime) & 0xffffffffffffffffn;
  }
  return h.toString(16).padStart(16, "0");
}

/** Events within the same 5-second bucket with identical payloads are one event. */
export const DEDUPE_BUCKET_S = 5;

export function eventDedupeKey(e: ValidEvent): string {
  return fingerprint([
    e.install_id,
    e.type,
    Math.floor(e.occurred_at / DEDUPE_BUCKET_S),
    e.error_kind,
    e.error_stage,
    e.error_detail === "unclassified" ? "" : e.error_detail,
    e.username,
    e.recording_seconds == null ? "" : Math.round(e.recording_seconds),
    e.file_size_mb == null ? "" : Math.round(e.file_size_mb * 10),
    e.automatic,
  ]);
}

/** Requires the same public IP and a specific hardware/OS fingerprint. */
export function machineKey(
  ip: string | null,
  snapshot: Record<string, number | string | string[]> | null,
): string | null {
  if (!ip || !snapshot) return null;
  const cpu = snapshot.cpu_model;
  const gpu = snapshot.gpu_model;
  const ram = snapshot.ram_total_gb;
  const osVersion = snapshot.os_version;
  if (typeof cpu !== "string" || typeof gpu !== "string" ||
      typeof ram !== "number" || typeof osVersion !== "string") {
    return null;
  }
  return fingerprint([
    "machine-v1",
    ip,
    cpu,
    gpu,
    Math.round(ram * 10),
    osVersion,
    snapshot.locale_primary ?? "",
  ]);
}

export function machineKeyFromRow(
  ip: unknown,
  snapshotJson: unknown,
): string | null {
  let snapshot: Record<string, number | string | string[]> | null = null;
  if (typeof snapshotJson === "string" && snapshotJson) {
    try {
      const parsed: unknown = JSON.parse(snapshotJson);
      if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
        snapshot = parsed as Record<string, number | string | string[]>;
      }
    } catch {
      return null;
    }
  }
  return machineKey(typeof ip === "string" ? ip : null, snapshot);
}
