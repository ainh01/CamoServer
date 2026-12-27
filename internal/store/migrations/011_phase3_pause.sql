-- Queue-level pause for Runner Phase 3. When paused, connected runners still
-- receive runner.idle but no queued job is leased; in-flight attempts finish
-- normally so the operator can stop new work without killing current jobs.
CREATE TABLE IF NOT EXISTS phase3.queue_state (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    paused boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO phase3.queue_state(id, paused) VALUES (true, false)
ON CONFLICT (id) DO NOTHING;
