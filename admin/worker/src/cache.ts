// Short-lived, in-isolate response cache for authenticated admin GETs.
// Kept separate from app.ts to avoid circular imports.

export const ADMIN_CACHE_TTL_MS = 60_000;
const MAX_ENTRIES = 100;

interface CacheEntry {
  value: unknown;
  expiresAt: number;
}

export class AdminResponseCache {
  private readonly entries = new Map<string, CacheEntry>();

  get(key: string, nowMs: number = Date.now()): unknown | null {
    const entry = this.entries.get(key);
    if (!entry) return null;
    if (nowMs >= entry.expiresAt) {
      this.entries.delete(key);
      return null;
    }
    return entry.value;
  }

  set(key: string, value: unknown, nowMs: number = Date.now()): void {
    this.entries.delete(key);
    this.entries.set(key, { value, expiresAt: nowMs + ADMIN_CACHE_TTL_MS });
    while (this.entries.size > MAX_ENTRIES) {
      const oldest = this.entries.keys().next().value;
      if (oldest === undefined) break;
      this.entries.delete(oldest);
    }
  }

  clear(): void {
    this.entries.clear();
  }
}
