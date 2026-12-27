-- Privacy-safe feedback from desktop installs. Messages are redacted before
-- insertion; app_version and os are copied from the installation row by the
-- Worker so the client cannot supply metadata.
CREATE TABLE IF NOT EXISTS feedback (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    install_id TEXT NOT NULL,
    category TEXT NOT NULL,
    message TEXT NOT NULL,
    app_version TEXT,
    os TEXT,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_feedback_created ON feedback(created_at DESC);
