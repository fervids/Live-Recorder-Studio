-- Logical dedupe and duplicate-installation merging.
--
-- event_id is a random client UUID, so retries or overlapping clients with a
-- fresh UUID can still insert the same logical event twice. dedupe_key is a
-- server-side hash of (install + event type + 5s bucket + payload identity);
-- the unique index stops those duplicates at the database level.
--
-- machine_key is a server-side hash of the collector-seen public IP plus the
-- hardware snapshot. When an install regenerates its local UUID (reinstall,
-- cleared app data, opt-out and back on), the new install_id is merged into
-- the existing installation for that machine instead of showing up twice.
ALTER TABLE events ADD COLUMN dedupe_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_events_dedupe_key
  ON events(dedupe_key) WHERE dedupe_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_events_install_dedupe ON events(install_id, dedupe_key);

ALTER TABLE installations ADD COLUMN machine_key TEXT;
CREATE INDEX IF NOT EXISTS idx_installations_machine_key
  ON installations(machine_key) WHERE machine_key IS NOT NULL;
