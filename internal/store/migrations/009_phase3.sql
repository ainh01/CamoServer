-- Runner Phase 3: accounts completed in the Roblox client on machines behind a
-- VPN. Its own schema: nothing in public references it and it references
-- nothing in public. Idempotent because tests share one database and apply
-- the migrations concurrently in their own public schemas.
CREATE SCHEMA IF NOT EXISTS phase3;

CREATE TABLE IF NOT EXISTS phase3.runners (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    os text NOT NULL DEFAULT '',
    connected boolean NOT NULL DEFAULT false,
    slot_limit integer NOT NULL DEFAULT 1 CHECK (slot_limit BETWEEN 1 AND 1000),
    active_slots integer NOT NULL DEFAULT 0 CHECK (active_slots >= 0),
    app_version text NOT NULL DEFAULT '',
    capabilities jsonb NOT NULL DEFAULT '[]',
    cpu_percent double precision NOT NULL DEFAULT 0,
    memory_percent double precision NOT NULL DEFAULT 0,
    last_seen_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS phase3.jobs (
    id uuid PRIMARY KEY,
    type text NOT NULL DEFAULT 'phase3' CHECK (type IN ('phase3')),
    state text NOT NULL DEFAULT 'queued'
        CHECK (state IN ('queued','assigned','running','succeeded','failed','canceled')),
    requested_runner_id uuid REFERENCES phase3.runners(id),
    runner_id uuid REFERENCES phase3.runners(id),
    roblox_account_id uuid,                     -- roblox_accounts.id when copied from the main app
    payload jsonb NOT NULL DEFAULT '{}',        -- username, password, cookie
    cookie_hash text NOT NULL,                 -- sha256 hex of the cookie the job was created with
    result jsonb,
    attempt_number integer NOT NULL DEFAULT 0 CHECK (attempt_number >= 0),
    max_attempts integer NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 100),
    active_attempt_id uuid,
    lease_expires_at timestamptz,
    cancel_requested boolean NOT NULL DEFAULT false,
    error_code text NOT NULL DEFAULT '',
    error_message text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz
);
-- One active job per cookie and per copied account. A finished job does not
-- block a later import of the same account.
CREATE UNIQUE INDEX IF NOT EXISTS phase3_jobs_cookie_idx ON phase3.jobs (cookie_hash) WHERE state IN ('queued','assigned','running');
CREATE UNIQUE INDEX IF NOT EXISTS phase3_jobs_account_idx ON phase3.jobs (roblox_account_id) WHERE roblox_account_id IS NOT NULL;
DROP INDEX IF EXISTS phase3.jobs_queue_idx;
CREATE INDEX IF NOT EXISTS phase3_jobs_queue_idx ON phase3.jobs (requested_runner_id, created_at, id) WHERE state = 'queued';
CREATE INDEX IF NOT EXISTS phase3_jobs_created_idx ON phase3.jobs (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS phase3_jobs_lease_idx ON phase3.jobs (lease_expires_at, created_at, id)
    WHERE state IN ('assigned','running') AND lease_expires_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS phase3.job_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id uuid NOT NULL REFERENCES phase3.jobs(id) ON DELETE CASCADE,
    attempt_id uuid NOT NULL,
    level text NOT NULL DEFAULT 'info',
    phase text NOT NULL DEFAULT '',
    message text NOT NULL,
    data jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS phase3_job_events_job_idx ON phase3.job_events(job_id, id);
