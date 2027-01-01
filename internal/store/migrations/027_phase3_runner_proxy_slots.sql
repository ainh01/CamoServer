CREATE TABLE IF NOT EXISTS phase3.runner_proxy_slots (
    slot smallint PRIMARY KEY CHECK (slot BETWEEN 1 AND 5),
    saved_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO phase3.runner_proxy_slots(slot)
VALUES (1), (2), (3), (4), (5)
ON CONFLICT (slot) DO NOTHING;

CREATE TABLE IF NOT EXISTS phase3.runner_proxy_slot_runners (
    slot smallint NOT NULL REFERENCES phase3.runner_proxy_slots(slot) ON DELETE CASCADE,
    runner_id uuid NOT NULL,
    runner_name text NOT NULL DEFAULT '',
    PRIMARY KEY (slot, runner_id)
);

CREATE TABLE IF NOT EXISTS phase3.runner_proxy_slot_proxies (
    slot smallint NOT NULL,
    runner_id uuid NOT NULL,
    line_no integer NOT NULL CHECK (line_no > 0),
    proxy text NOT NULL,
    PRIMARY KEY (slot, runner_id, line_no),
    FOREIGN KEY (slot, runner_id) REFERENCES phase3.runner_proxy_slot_runners(slot, runner_id) ON DELETE CASCADE
);
