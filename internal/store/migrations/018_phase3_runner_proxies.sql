CREATE TABLE IF NOT EXISTS phase3.runner_proxies (
    runner_id uuid NOT NULL REFERENCES phase3.runners(id) ON DELETE CASCADE,
    line_no integer NOT NULL,
    proxy text NOT NULL,
    PRIMARY KEY (runner_id, line_no)
);

ALTER TABLE phase3.runners ADD COLUMN IF NOT EXISTS proxy_cursor integer NOT NULL DEFAULT 0;

INSERT INTO phase3.runner_proxies(runner_id, line_no, proxy)
SELECT id, 1, btrim(proxy)
FROM phase3.runners
WHERE btrim(proxy) <> ''
ON CONFLICT (runner_id, line_no) DO NOTHING;
