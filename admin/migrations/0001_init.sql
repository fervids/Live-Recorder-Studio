-- Live Recorder Studio telemetry (anonymous, allowlisted fields only).
-- Timestamps are epoch seconds. This schema stores NO usernames, URLs,
-- filenames, cookies, room ids, messages, or raw IP addresses.

CREATE TABLE IF NOT EXISTS installations (
    install_id TEXT PRIMARY KEY,
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    last_heartbeat_at INTEGER,
    last_session_id TEXT,
    app_version TEXT,
    os TEXT,
    arch TEXT,
    account_count_last INTEGER
);
CREATE INDEX IF NOT EXISTS idx_installations_last_seen ON installations(last_seen_at);
CREATE INDEX IF NOT EXISTS idx_installations_version ON installations(app_version);

CREATE TABLE IF NOT EXISTS events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id TEXT NOT NULL UNIQUE,
    install_id TEXT NOT NULL REFERENCES installations(install_id) ON DELETE CASCADE,
    event_type TEXT NOT NULL,
    occurred_at INTEGER NOT NULL,
    received_at INTEGER NOT NULL,
    app_version TEXT,
    os TEXT,
    arch TEXT,
    session_id TEXT,
    duration_sec REAL,
    recording_seconds REAL,
    file_size_mb REAL,
    automatic INTEGER,
    concurrent_recordings INTEGER,
    account_count INTEGER,
    error_kind TEXT,
    error_stage TEXT
);
CREATE INDEX IF NOT EXISTS idx_events_occurred ON events(occurred_at, event_type);
CREATE INDEX IF NOT EXISTS idx_events_install ON events(install_id, occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_type_time ON events(event_type, occurred_at);
CREATE INDEX IF NOT EXISTS idx_events_error ON events(error_kind, occurred_at);

-- Fixed-window counters. Keys are "i:<install uuid>" or
-- "ip:<sha256(ip + secret pepper)>" — never a raw IP address.
CREATE TABLE IF NOT EXISTS rate_limits (
    bucket_key TEXT NOT NULL,
    window_start INTEGER NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (bucket_key, window_start)
);
