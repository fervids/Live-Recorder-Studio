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
    "username",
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

  it("normalises boolean automatic to 0/1", () => {
    const result = validateEvent(rawEvent({ automatic: true }), NOW, NOW);
    expect(result.ok).toBe(true);
    if (result.ok) expect(result.event.automatic).toBe(1);
  });
});
