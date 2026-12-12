import { describe, expect, it } from "vitest";
import { authenticate, signSession, timingSafeEqualBytes, tokenMatches, verifySession } from "../src/auth";

const SECRET = "correct horse battery staple test secret";
const NOW = 1_800_000_000;

describe("auth", () => {
  it("matches only the exact token", async () => {
    expect(await tokenMatches(SECRET, SECRET)).toBe(true);
    expect(await tokenMatches("wrong", SECRET)).toBe(false);
    expect(await tokenMatches(SECRET + "x", SECRET)).toBe(false);
    expect(await tokenMatches("", SECRET)).toBe(false);
  });

  it("timing-safe compare rejects different lengths and bytes", () => {
    expect(timingSafeEqualBytes(new Uint8Array([1, 2]), new Uint8Array([1, 2]))).toBe(true);
    expect(timingSafeEqualBytes(new Uint8Array([1, 2]), new Uint8Array([1, 3]))).toBe(false);
    expect(timingSafeEqualBytes(new Uint8Array([1, 2]), new Uint8Array([1]))).toBe(false);
  });

  it("signs sessions that verify until expiry, then fail", async () => {
    const value = await signSession(SECRET, NOW);
    expect(await verifySession(value, SECRET, NOW + 60)).toBe(true);
    expect(await verifySession(value, SECRET, NOW + 13 * 3600)).toBe(false);
    expect(await verifySession(value, "other secret", NOW)).toBe(false);
  });

  it("rejects tampered session payloads", async () => {
    const value = await signSession(SECRET, NOW);
    const [payload, signature] = value.split(".");
    expect(await verifySession(`${payload}x.${signature}`, SECRET, NOW)).toBe(false);
    expect(await verifySession(`${payload}.${signature}x`, SECRET, NOW)).toBe(false);
    expect(await verifySession("garbage", SECRET, NOW)).toBe(false);
    expect(await verifySession(null, SECRET, NOW)).toBe(false);
  });

  it("authenticates Bearer tokens and session cookies", async () => {
    const bearer = new Request("https://api.example.test/api/admin/me", {
      headers: { Authorization: `Bearer ${SECRET}` },
    });
    expect(await authenticate(bearer, SECRET, NOW)).toBe("bearer");

    const session = await signSession(SECRET, NOW);
    const cookieReq = new Request("https://api.example.test/api/admin/me", {
      headers: { Cookie: `tlr_admin=${session}` },
    });
    expect(await authenticate(cookieReq, SECRET, NOW)).toBe("cookie");

    const anon = new Request("https://api.example.test/api/admin/me");
    expect(await authenticate(anon, SECRET, NOW)).toBeNull();
    expect(await authenticate(bearer, undefined, NOW)).toBeNull();
  });
});
