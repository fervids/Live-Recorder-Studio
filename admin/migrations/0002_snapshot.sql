-- Extended heartbeat snapshot + CDN failover counters.
-- snapshot_json holds only validated numeric/enum aggregate fields
-- (see worker/src/validate.ts SNAPSHOT_* allowlists). No free text,
-- no paths, no usernames: the desktop client filters client-side and
-- the Worker re-validates every key and value before storage.

ALTER TABLE events ADD COLUMN snapshot_json TEXT;
ALTER TABLE events ADD COLUMN cdn_index INTEGER;
ALTER TABLE events ADD COLUMN cdn_count INTEGER;
-- Tracked creator handle for recording events (public username only,
-- validated against USERNAME_RE server-side; lowercased).
ALTER TABLE events ADD COLUMN username TEXT;
CREATE INDEX idx_events_username ON events(username, occurred_at);

ALTER TABLE installations ADD COLUMN snapshot_json TEXT;
ALTER TABLE installations ADD COLUMN snapshot_at INTEGER;
