UPDATE phase3.runners SET slot_limit = 1 WHERE slot_limit < 1;
ALTER TABLE phase3.runners DROP CONSTRAINT IF EXISTS runners_slot_limit_check;
ALTER TABLE phase3.runners ADD CONSTRAINT runners_slot_limit_check CHECK (slot_limit BETWEEN 1 AND 10);

ALTER TABLE phase3.runners
    ADD COLUMN IF NOT EXISTS config_revision BIGINT NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS phase3.runner_config_operations (
    id uuid PRIMARY KEY,
    runner_id uuid NOT NULL REFERENCES phase3.runners(id) ON DELETE CASCADE,
    base_revision BIGINT NOT NULL,
    origin TEXT NOT NULL CHECK (origin IN ('board', 'admin')),
    config JSONB NOT NULL,
    proxy_sha256 TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'confirmed', 'failed')),
    error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS phase3_runner_config_operations_pending_idx
    ON phase3.runner_config_operations(runner_id)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS phase3_runner_config_operations_runner_idx
    ON phase3.runner_config_operations(runner_id, created_at DESC, id DESC);
