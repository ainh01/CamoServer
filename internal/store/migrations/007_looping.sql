ALTER TABLE google_accounts DROP CONSTRAINT google_accounts_state_check;

ALTER TABLE google_accounts ADD CONSTRAINT google_accounts_state_check CHECK (
    state IN ('available','reserved','phase1_ready','used','disabled','looping')
);

ALTER TABLE jobs DROP CONSTRAINT jobs_type_check;

ALTER TABLE jobs ADD CONSTRAINT jobs_type_check CHECK (type IN (
    'phase1',
    'phase2',
    'phase3_harvest',
    'phase2_phase3_harvest',
    'phase1_phase2_harvest',
    'phase1_phase2_phase3_harvest',
    'phase1_phase2'
));

CREATE TABLE loops (
    id uuid PRIMARY KEY,
    job_count integer NOT NULL CHECK (job_count BETWEEN 1 AND 100000),
    interval_minutes integer NOT NULL CHECK (interval_minutes BETWEEN 1 AND 10080),
    requested_runner_id uuid REFERENCES runners(id),
    next_run_at timestamptz NOT NULL,
    last_run_at timestamptz,
    stopped_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX loops_due_idx ON loops (next_run_at, id) WHERE stopped_at IS NULL;

CREATE TABLE loop_accounts (
    loop_id uuid NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
    google_account_id uuid NOT NULL UNIQUE REFERENCES google_accounts(id),
    PRIMARY KEY (loop_id, google_account_id)
);
CREATE INDEX loop_accounts_loop_idx ON loop_accounts (loop_id);
