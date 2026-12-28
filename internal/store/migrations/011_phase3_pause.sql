CREATE TABLE IF NOT EXISTS phase3.queue_state (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    paused boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO phase3.queue_state(id, paused) VALUES (true, true)
ON CONFLICT (id) DO NOTHING;
