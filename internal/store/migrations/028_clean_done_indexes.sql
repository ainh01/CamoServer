CREATE INDEX IF NOT EXISTS jobs_done_idx ON jobs (id)
    WHERE state IN ('succeeded', 'failed', 'canceled');
CREATE INDEX IF NOT EXISTS artifacts_job_idx ON artifacts (job_id);
