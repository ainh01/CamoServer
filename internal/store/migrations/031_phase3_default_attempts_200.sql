ALTER TABLE phase3.jobs DROP CONSTRAINT IF EXISTS jobs_max_attempts_check;
ALTER TABLE phase3.jobs ADD CONSTRAINT jobs_max_attempts_check CHECK (max_attempts BETWEEN 1 AND 200);
ALTER TABLE phase3.jobs ALTER COLUMN max_attempts SET DEFAULT 200;
UPDATE phase3.jobs SET max_attempts = 200 WHERE state IN ('queued', 'assigned', 'running') AND max_attempts = 50;
