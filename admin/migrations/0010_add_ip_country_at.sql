-- Add the country timestamp while keeping the legacy raw-IP columns so the
-- old Worker keeps serving during rollout. Apply this BEFORE deploying the
-- new Worker; then apply 0011 to purge/drop the legacy columns.
ALTER TABLE installations ADD COLUMN ip_country_at INTEGER;
UPDATE installations SET ip_country_at = last_ip_at
WHERE ip_country_at IS NULL AND last_ip_at IS NOT NULL;
