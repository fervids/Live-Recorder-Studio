// Admin authentication.
//
// One operator secret (env.ADMIN_TOKEN, set with `wrangler secret put`).
// Login issues an HMAC-SHA256-signed, expiring cookie; scripts/tests may
// instead send `Authorization: Bearer <token>`. All comparisons are done on
// fixed-length SHA-256 digests with a constant-time byte loop — never with
// `===` on the secret and never by length-dependent early exits.

export const SESSION_COOKIE = "tlr_admin";
export const SESSION_TTL_S = 12 * 3600;
/** Required on cookie-authenticated mutations: blocks cross-site form posts. */
export const ADMIN_HEADER = "x-tlr-admin";

const encoder = new TextEncoder();

async function sha256Digest(data: Uint8Array): Promise<Uint8Array> {
  const buf = await crypto.subtle.digest("SHA-256", data as BufferSource);
  return new Uint8Array(buf);
}

/** Constant-time equality over equal-length digests. */
export function timingSafeEqualBytes(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= (a[i] ?? 0) ^ (b[i] ?? 0);
  return diff === 0;
}

export async function tokenMatches(candidate: string, secret: string): Promise<boolean> {
  if (!candidate || !secret) return false;
  const [a, b] = await Promise.all([
    sha256Digest(encoder.encode(candidate)),
    sha256Digest(encoder.encode(secret)),
  ]);
  return timingSafeEqualBytes(a, b);
}

function base64UrlEncode(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function base64UrlDecode(text: string): Uint8Array | null {
  try {
    const padded = text.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (text.length % 4)) % 4);
    const binary = atob(padded);
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
    return bytes;
  } catch {
    return null;
  }
}

async function hmacKey(secret: string): Promise<CryptoKey> {
  return crypto.subtle.importKey(
    "raw",
    encoder.encode(secret) as BufferSource,
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign", "verify"],
  );
}

export async function signSession(secret: string, nowS: number): Promise<string> {
  const payload = base64UrlEncode(encoder.encode(JSON.stringify({ exp: nowS + SESSION_TTL_S })));
  const key = await hmacKey(secret);
  const signature = new Uint8Array(
    await crypto.subtle.sign("HMAC", key, encoder.encode(payload) as BufferSource),
  );
  return `${payload}.${base64UrlEncode(signature)}`;
}

export async function verifySession(value: string | null | undefined, secret: string, nowS: number): Promise<boolean> {
  if (!value || !secret) return false;
  const dot = value.indexOf(".");
  if (dot <= 0) return false;
  const payload = value.slice(0, dot);
  const signature = base64UrlDecode(value.slice(dot + 1));
  if (!signature) return false;
  const key = await hmacKey(secret);
  let expected: Uint8Array;
  try {
    expected = new Uint8Array(
      await crypto.subtle.sign("HMAC", key, encoder.encode(payload) as BufferSource),
    );
  } catch {
    return false;
  }
  if (!timingSafeEqualBytes(signature, expected)) return false;
  const payloadBytes = base64UrlDecode(payload);
  if (!payloadBytes) return false;
  try {
    const parsed = JSON.parse(new TextDecoder().decode(payloadBytes)) as { exp?: unknown };
    return typeof parsed.exp === "number" && parsed.exp > nowS;
  } catch {
    return false;
  }
}

export function sessionCookieHeader(value: string): string {
  // SameSite=None + Secure: the dashboard (Pages) and this Worker (workers.dev)
  // are cross-site by default. Mutations additionally require ADMIN_HEADER.
  return `${SESSION_COOKIE}=${value}; HttpOnly; Secure; SameSite=None; Path=/; Max-Age=${SESSION_TTL_S}`;
}

export function clearCookieHeader(): string {
  return `${SESSION_COOKIE}=; HttpOnly; Secure; SameSite=None; Path=/; Max-Age=0`;
}

export function readCookie(request: Request, name: string): string | null {
  const header = request.headers.get("Cookie");
  if (!header) return null;
  for (const part of header.split(";")) {
    const [key, ...rest] = part.trim().split("=");
    if (key === name) return rest.join("=");
  }
  return null;
}

/** Authenticate via Bearer token or session cookie. Returns via which, or null. */
export async function authenticate(
  request: Request,
  secret: string | undefined,
  nowS: number,
): Promise<"bearer" | "cookie" | null> {
  if (!secret) return null;
  const authorization = request.headers.get("Authorization") ?? "";
  if (authorization.toLowerCase().startsWith("bearer ")) {
    const candidate = authorization.slice(7).trim();
    return (await tokenMatches(candidate, secret)) ? "bearer" : null;
  }
  const cookieValue = readCookie(request, SESSION_COOKIE);
  if (cookieValue && (await verifySession(cookieValue, secret, nowS))) return "cookie";
  return null;
}
