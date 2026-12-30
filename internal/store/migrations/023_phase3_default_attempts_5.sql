ALTER TABLE phase3.jobs ALTER COLUMN max_attempts SET DEFAULT 5;
UPDATE phase3.jobs SET max_attempts = 5 WHERE state IN ('queued', 'assigned', 'running') AND max_attempts IN (1, 3);
