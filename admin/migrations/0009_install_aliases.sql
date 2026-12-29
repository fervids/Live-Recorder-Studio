-- Remember install ids that were merged into a canonical installation.
-- Snapshot-less events from the same session arrive in later batches with the
-- original install_id; this alias keeps them attached to the canonical row
-- instead of creating a duplicate installation.
CREATE TABLE IF NOT EXISTS install_aliases (
    install_id TEXT PRIMARY KEY,
    canonical_install_id TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_install_aliases_canonical
  ON install_aliases(canonical_install_id);
