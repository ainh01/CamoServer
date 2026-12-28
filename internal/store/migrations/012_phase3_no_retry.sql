-- Phase 3 accounts are discarded on any captcha or unexpected screen.
-- A failed attempt is final: no automatic retry.
ALTER TABLE phase3.jobs ALTER COLUMN max_attempts SET DEFAULT 1;

UPDATE phase3.jobs
SET max_attempts = 1
WHERE state IN ('queued', 'assigned', 'running')
  AND max_attempts > 1;
