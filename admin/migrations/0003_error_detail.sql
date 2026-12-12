-- Per-error detail slug (exception class / HTTP, OS or curl error code /
-- fixed phrase code) alongside the coarse error_kind + error_stage, so the
-- Errors panel can say which error actually happened. Codes only — the
-- desktop client never sends raw message text (usernames/paths/URLs).
ALTER TABLE events ADD COLUMN error_detail TEXT;
CREATE INDEX IF NOT EXISTS idx_events_error_detail ON events(error_kind, error_detail, occurred_at);
