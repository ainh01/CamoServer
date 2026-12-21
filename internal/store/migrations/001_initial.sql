CREATE TABLE runners (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    os text NOT NULL DEFAULT '',
    connected boolean NOT NULL DEFAULT false,
    capabilities text[] NOT NULL DEFAULT '{}',
    slot_limit integer NOT NULL DEFAULT 1 CHECK (slot_limit BETWEEN 1 AND 1000),
    active_slots integer NOT NULL DEFAULT 0 CHECK (active_slots >= 0),
    app_version text NOT NULL DEFAULT '',
    cpu_percent double precision NOT NULL DEFAULT 0,
    memory_percent double precision NOT NULL DEFAULT 0,
    last_seen_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE proxies (
    id uuid PRIMARY KEY,
    scheme text NOT NULL CHECK (scheme IN ('http', 'socks5')),
    host text NOT NULL,
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    username text,
    password text,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz
);
CREATE INDEX proxies_rotation_idx ON proxies (id) INCLUDE (scheme, host, port, username, password) WHERE enabled AND deleted_at IS NULL;

CREATE TABLE google_accounts (
    id uuid PRIMARY KEY,
    email text NOT NULL,
    normalized_email text GENERATED ALWAYS AS (lower(email)) STORED,
    password text NOT NULL,
    login_url text NOT NULL,
    state text NOT NULL DEFAULT 'available' CHECK (state IN ('available','reserved','phase1_ready','used','disabled')),
    assigned_runner_id uuid REFERENCES runners(id),
    current_session_id uuid,
    failure_reason text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    UNIQUE (normalized_email)
);

CREATE TABLE browser_sessions (
    id uuid PRIMARY KEY,
    runner_id uuid NOT NULL REFERENCES runners(id),
    google_account_id uuid NOT NULL UNIQUE REFERENCES google_accounts(id),
    proxy_id uuid NOT NULL REFERENCES proxies(id),
    workspace_ref text NOT NULL DEFAULT '',
    state text NOT NULL DEFAULT 'preparing' CHECK (state IN ('preparing','ready','closed','failed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE google_accounts ADD CONSTRAINT google_session_fk FOREIGN KEY (current_session_id) REFERENCES browser_sessions(id);

CREATE TABLE jobs (
    id uuid PRIMARY KEY,
    type text NOT NULL CHECK (type IN ('phase1','phase2','phase3_harvest','phase2_phase3_harvest')),
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','assigned','running','succeeded','failed','canceled')),
    requested_runner_id uuid REFERENCES runners(id),
    runner_id uuid REFERENCES runners(id),
    google_account_id uuid REFERENCES google_accounts(id),
    roblox_account_id uuid,
    session_id uuid REFERENCES browser_sessions(id),
    proxy_id uuid REFERENCES proxies(id),
    payload jsonb NOT NULL DEFAULT '{}',
    result jsonb,
    attempt_number integer NOT NULL DEFAULT 0,
    active_attempt_id uuid,
    lease_expires_at timestamptz,
    cancel_requested boolean NOT NULL DEFAULT false,
    error_code text NOT NULL DEFAULT '',
    error_message text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz
);
CREATE INDEX jobs_queue_idx ON jobs (created_at, id) WHERE state = 'queued';

CREATE TABLE roblox_accounts (
    id uuid PRIMARY KEY,
    username text,
    cookie text NOT NULL,
    state text NOT NULL CHECK (state IN ('persistent','harvested')),
    google_account_id uuid REFERENCES google_accounts(id),
    phase2_job_id uuid UNIQUE REFERENCES jobs(id),
    phase3_job_id uuid REFERENCES jobs(id),
    harvest_text text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz
);
ALTER TABLE jobs ADD CONSTRAINT jobs_roblox_fk FOREIGN KEY (roblox_account_id) REFERENCES roblox_accounts(id);
CREATE UNIQUE INDEX roblox_phase3_unique ON roblox_accounts (phase3_job_id) WHERE phase3_job_id IS NOT NULL;

CREATE TABLE job_attempts (
    id uuid PRIMARY KEY,
    job_id uuid NOT NULL REFERENCES jobs(id),
    runner_id uuid NOT NULL REFERENCES runners(id),
    number integer NOT NULL,
    state text NOT NULL CHECK (state IN ('assigned','running','succeeded','failed','canceled','expired')),
    lease_expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    UNIQUE (job_id, number)
);

CREATE TABLE job_events (
    id bigserial PRIMARY KEY,
    job_id uuid NOT NULL REFERENCES jobs(id),
    attempt_id uuid NOT NULL REFERENCES job_attempts(id),
    level text NOT NULL DEFAULT 'info',
    phase text NOT NULL DEFAULT '',
    message text NOT NULL,
    data jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX job_events_job_idx ON job_events(job_id, id);
CREATE UNIQUE INDEX roblox_google_unique ON roblox_accounts(google_account_id) WHERE google_account_id IS NOT NULL;

CREATE TABLE proxy_rotation_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    cursor bigint NOT NULL DEFAULT 0
);
INSERT INTO proxy_rotation_state (singleton) VALUES (true);

CREATE TABLE artifacts (
    id uuid PRIMARY KEY,
    job_id uuid NOT NULL REFERENCES jobs(id),
    name text NOT NULL,
    path text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
