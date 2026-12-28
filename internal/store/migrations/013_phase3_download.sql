ALTER TABLE phase3.jobs ADD COLUMN IF NOT EXISTS downloaded_at timestamptz;
CREATE INDEX IF NOT EXISTS phase3_jobs_download_idx ON phase3.jobs (created_at, id) WHERE state = 'succeeded' AND downloaded_at IS NULL;
