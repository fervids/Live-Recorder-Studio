import { describe, expect, it } from "vitest";
import { validateEvent } from "../src/validate";

const NOW = 1_800_000_000;
const iso = (epoch: number) => new Date(epoch * 1000).toISOString();

function rawEvent(overrides: Record<string, unknown> = {}) {
  return {
    event_id: "11111111-1111-4111-8111-111111111111",
    install_id: "22222222-2222-4222-8222-222222222222",
    session_id: "33333333-3333-4333-8333-333333333333",
    type: "recording_completed",
    ts: iso(NOW - 60),
    app_version: "7.8.1",
    os: "windows",
    arch: "x86_64",
    duration_sec: 61.5,
    recording_seconds: 61.5,
    file_size_mb: 12.25,
    automatic: 1,
    account_count: 4,
    ...overrides,
  };
}

describe("validateEvent", () => {
  it("accepts a well-formed desktop event", () => {
    const result = validateEvent(rawEvent(), NOW, NOW);
    expect(result.ok).toBe(true);
    if (result.ok) {
      expect(result.event.occurred_at).toBe(NOW - 60);
      expect(result.event.received_at).toBe(NOW);
      expect(result.event.automatic).toBe(1);
    }
  });

  it.each([
    "url",
    "stream_url",
    "filename",
    "file_path",
    "cookie",
    "sessionid",
    "room_id",
    "message",
    "password",
    "notes",
  ])("rejects events carrying forbidden field %s", (field) => {
    const result = validateEvent(rawEvent({ [field]: "alice" }), NOW, NOW);
    expect(result.ok).toBe(false);
  });

  it("rejects bad uuids, unknown types and malformed versions", () => {
    expect(validateEvent(rawEvent({ install_id: "not-a-uuid" }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ type: "user_viewed_creator" }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ app_version: "../etc" }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ os: "Windows NT (spoofed)" }), NOW, NOW).ok).toBe(false);
  });

  it("rejects out-of-range timestamps and numeric fields", () => {
    expect(validateEvent(rawEvent({ ts: iso(NOW - 31 * 86400) }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ ts: iso(NOW + 2 * 86400) }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ duration_sec: -1 }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ duration_sec: "sixty" }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ account_count: 10_000_000 }), NOW, NOW).ok).toBe(false);
  });

  it("defaults error kind/stage for error events", () => {
    const result = validateEvent(rawEvent({ type: "recording_failed" }), NOW, NOW);
    expect(result.ok).toBe(true);
    if (result.ok) {
      expect(result.event.error_kind).toBe("other");
      expect(result.event.error_stage).toBe("recording");
    }
    const bad = validateEvent(
      rawEvent({ type: "app_error", error_kind: "alice's password was reset" }),
      NOW,
      NOW,
    );
    expect(bad.ok).toBe(false);
  });

  it("accepts finer error kinds and detail codes, rejects raw message text as detail", () => {
    const detailed = validateEvent(
      rawEvent({ type: "recording_failed", error_kind: "file_in_use", error_stage: "recording", error_detail: "winerror_32" }),
      NOW,
      NOW,
    );
    expect(detailed.ok).toBe(true);
    if (detailed.ok) {
      expect(detailed.event.error_kind).toBe("file_in_use");
      expect(detailed.event.error_detail).toBe("winerror_32");
    }
    for (const detail of ["http_403", "curl_28", "exit_1", "stream_ended_no_data", "permission_error"]) {
      const ok = validateEvent(rawEvent({ type: "app_error", error_kind: "other", error_detail: detail }), NOW, NOW);
      expect(ok.ok).toBe(true);
    }
    // Anything that looks like a copied message fragment is rejected whole.
    for (const detail of ["403 for @alice in C:\\Users\\alice\\file.mp4", "WinError 32", "a".repeat(49), ""]) {
      const bad = validateEvent(rawEvent({ type: "app_error", error_kind: "other", error_detail: detail }), NOW, NOW);
      expect(bad.ok).toBe(false);
    }
    for (const kind of ["stream_stalled", "rate_limited", "http_error", "file_in_use", "permission_denied", "cookie_failed", "invalid_response", "telegram_failed"]) {
      const ok = validateEvent(rawEvent({ type: "app_error", error_kind: kind }), NOW, NOW);
      expect(ok.ok).toBe(true);
    }
  });

  it("accepts and normalises creator usernames", () => {
    const result = validateEvent(rawEvent({ username: "@Alice_1" }), NOW, NOW);
    expect(result.ok).toBe(true);
    if (result.ok) expect(result.event.username).toBe("alice_1");
    expect(validateEvent(rawEvent({ username: "bad name!" }), NOW, NOW).ok).toBe(false);
    expect(validateEvent(rawEvent({ username: "https://tiktok.com/@alice" }), NOW, NOW).ok).toBe(false);
  });

  it("validates heartbeat snapshots including tracked usernames", () => {
    const good = validateEvent(
      rawEvent({
        type: "heartbeat",
        snapshot: {
          poll_interval_sec: 90,
          encoder_setting: "auto",
          tracked_usernames: ["Alice", "bob_1", "alice"],
          cookie_profile_count: 1,
        },
      }),
      NOW,
      NOW,
    );
    expect(good.ok).toBe(true);
    if (good.ok) {
      expect(good.event.snapshot?.tracked_usernames).toEqual(["alice", "bob_1"]);
      expect(good.event.snapshot?.poll_interval_sec).toBe(90);
    }
    const badHandle = validateEvent(
      rawEvent({ type: "heartbeat", snapshot: { tracked_usernames: ["bad name!"] } }),
      NOW,
      NOW,
    );
    expect(badHandle.ok).toBe(false);
    const badKey = validateEvent(
      rawEvent({ type: "heartbeat", snapshot: { webhook_url: "https://discord.example/x" } }),
      NOW,
      NOW,
    );
    expect(badKey.ok).toBe(false);
    const badNumber = validateEvent(
      rawEvent({ type: "heartbeat", snapshot: { poll_interval_sec: -5 } }),
      NOW,
      NOW,
    );
    expect(badNumber.ok).toBe(false);
  });

  it("accepts hardware snapshot fields, rejects malformed hardware text and out-of-range values", () => {
    const good = validateEvent(
      rawEvent({
        type: "heartbeat",
        snapshot: {
          cpu_model: "Intel Core i7-12700K",
          gpu_model: "NVIDIA GeForce RTX 4070",
          cpu_logical_cores: 16,
          cpu_physical_cores: 8,
          ram_total_gb: 32,
          ram_available_gb: 12.5,
          ram_used_pct: 61,
          gpu_count: 1,
          gpu_vram_mb: 12288,
          output_total_gb: 512,
          os_version: "10.0.22631",
          system_uptime_sec: 86400,
          tz_offset_minutes: -300,
        },
      }),
      NOW,
      NOW,
    );
    expect(good.ok).toBe(true);
    if (good.ok) {
      expect(good.event.snapshot?.cpu_model).toBe("Intel Core i7-12700K");
      expect(good.event.snapshot?.gpu_model).toBe("NVIDIA GeForce RTX 4070");
      expect(good.event.snapshot?.ram_total_gb).toBe(32);
      expect(good.event.snapshot?.tz_offset_minutes).toBe(-300);
    }
    // Path/identity-shaped model strings and oversized values are rejected
    // whole (the event is dropped, never partially stored).
    for (const snapshot of [
      { cpu_model: "C:\\Users\\alice\\cpu" },
      { gpu_model: "https://example.test/@alice" },
      { cpu_model: "x".repeat(65) },
      { cpu_model: " leading-space" },
      { os_version: "10.0.x-beta?" },
      { ram_total_gb: -1 },
      { ram_used_pct: 101 },
      { cpu_logical_cores: 100000 },
      { tz_offset_minutes: 5000 },
      { hostname: "alice-pc" },
    ]) {
      const bad = validateEvent(rawEvent({ type: "heartbeat", snapshot }), NOW, NOW);
      expect(bad.ok).toBe(false);
    }
  });

  it("normalises boolean automatic to 0/1", () => {
    const result = validateEvent(rawEvent({ automatic: true }), NOW, NOW);
    expect(result.ok).toBe(true);
    if (result.ok) expect(result.event.automatic).toBe(1);
  });
});
