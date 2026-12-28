-- Covering indexes for the dashboard's time-range aggregates.
--
-- idx_events_occurred(occurred_at, event_type) forces a table lookup for every
-- event in a time window. These indexes carry the aggregate payloads so the
-- dashboard's range scans stay index-only on Turso (which meters rows read).
CREATE INDEX IF NOT EXISTS idx_events_series
  ON events(occurred_at, event_type, install_id, recording_seconds, file_size_mb);
CREATE INDEX IF NOT EXISTS idx_events_error_group
  ON events(occurred_at, event_type, error_kind, error_stage, error_detail);
