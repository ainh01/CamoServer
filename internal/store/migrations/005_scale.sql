-- Keep the hot paths indexed as inventory and job history grow.
CREATE INDEX google_available_idx ON google_accounts (created_at, id)
    WHERE state = 'available' AND deleted_at IS NULL;
CREATE INDEX google_recent_idx ON google_accounts (created_at DESC, id DESC)
    WHERE deleted_at IS NULL;

CREATE INDEX roblox_persistent_idx ON roblox_accounts (created_at, id)
    WHERE state = 'persistent' AND deleted_at IS NULL;
CREATE INDEX roblox_recent_idx ON roblox_accounts (created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX roblox_username_idx ON roblox_accounts (lower(username))
    WHERE deleted_at IS NULL AND username IS NOT NULL;

CREATE INDEX proxies_recent_idx ON proxies (created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX proxies_key_idx ON proxies (scheme, host, port, COALESCE(username, ''))
    WHERE deleted_at IS NULL;

DROP INDEX IF EXISTS jobs_queue_idx;
CREATE INDEX jobs_queue_idx ON jobs (requested_runner_id, created_at, id)
    WHERE state = 'queued';
CREATE INDEX jobs_created_idx ON jobs (created_at DESC, id DESC);
CREATE INDEX jobs_active_google_idx ON jobs (google_account_id)
    WHERE state IN ('queued', 'assigned', 'running') AND google_account_id IS NOT NULL;
CREATE INDEX jobs_active_roblox_idx ON jobs (roblox_account_id, type)
    WHERE state IN ('queued', 'assigned', 'running') AND roblox_account_id IS NOT NULL;
CREATE INDEX jobs_lease_idx ON jobs (lease_expires_at, created_at, id)
    WHERE state IN ('assigned', 'running') AND lease_expires_at IS NOT NULL;

-- Runners are hidden from the Runners tab after Clear disconnected, but their
-- history stays intact. A reconnecting runner makes itself visible again.
ALTER TABLE runners ADD COLUMN hidden boolean NOT NULL DEFAULT false;

-- Proxy rotation now advances by last selected id, not by OFFSET over the
-- whole enabled set, so selection stays logarithmic with millions of proxies.
ALTER TABLE proxy_rotation_state DROP COLUMN cursor;
ALTER TABLE proxy_rotation_state ADD COLUMN last_id uuid;
