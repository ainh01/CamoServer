ALTER TABLE phase3.jobs ALTER COLUMN max_attempts SET DEFAULT 20;
UPDATE phase3.jobs SET max_attempts = 20 WHERE state IN ('queued', 'assigned', 'running') AND max_attempts = 5;
