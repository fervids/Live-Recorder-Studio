-- Purge raw IPs written by the old Worker during the rollout window,
-- backfill country timestamps written only to last_ip_at, then drop the
-- legacy columns. Apply AFTER 0010 and the new Worker are deployed.
UPDATE installations SET ip_country_at = last_ip_at
WHERE last_ip_at IS NOT NULL
  AND (ip_country_at IS NULL OR last_ip_at > ip_country_at);
UPDATE installations SET last_ip = NULL;
DROP INDEX IF EXISTS idx_installations_last_ip;
ALTER TABLE installations DROP COLUMN last_ip;
ALTER TABLE installations DROP COLUMN last_ip_at;
