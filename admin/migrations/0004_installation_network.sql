-- Last-seen public IP + country per installation, for the admin-only
-- Installations view. Populated server-side from the connecting request
-- (CF-Connecting-IP / CF-IPCountry), never from the request body, and
-- validated by worker/src/ratelimit.ts normalizeClientIp before storage.
-- Lives only on the installations row: erased with the row by
-- POST /api/telemetry/forget. Events and rate-limit rows still never
-- store a raw address (rate limiting keeps a salted SHA-256 hash).
ALTER TABLE installations ADD COLUMN last_ip TEXT;
ALTER TABLE installations ADD COLUMN ip_country TEXT;
ALTER TABLE installations ADD COLUMN last_ip_at INTEGER;
CREATE INDEX IF NOT EXISTS idx_installations_last_ip ON installations(last_ip);
