UPDATE jobs j
SET error_message = r.name || ' ' || btrim(j.error_message)
FROM runners r
WHERE j.runner_id = r.id
  AND j.error_message <> ''
  AND (j.error_message ILIKE '%captcha detected at signup%' OR j.error_message ILIKE '%proxy ip dirty%')
  AND left(btrim(j.error_message), length(r.name) + 1) <> r.name || ' '
  AND left(btrim(j.error_message), length(r.name) + 1) <> r.name || ':';

UPDATE phase3.jobs j
SET error_message = r.name || ' ' || btrim(j.error_message)
FROM phase3.runners r
WHERE j.runner_id = r.id
  AND j.error_message <> ''
  AND (j.error_message ILIKE '%captcha detected at signup%' OR j.error_message ILIKE '%proxy ip dirty%')
  AND left(btrim(j.error_message), length(r.name) + 1) <> r.name || ' '
  AND left(btrim(j.error_message), length(r.name) + 1) <> r.name || ':';

UPDATE job_events e
SET message = r.name || ' ' || btrim(e.message)
FROM jobs j
JOIN runners r ON r.id = j.runner_id
WHERE e.job_id = j.id
  AND e.message <> ''
  AND (e.message ILIKE '%captcha detected at signup%' OR e.message ILIKE '%proxy ip dirty%')
  AND left(btrim(e.message), length(r.name) + 1) <> r.name || ' '
  AND left(btrim(e.message), length(r.name) + 1) <> r.name || ':';

UPDATE phase3.job_events e
SET message = r.name || ' ' || btrim(e.message)
FROM phase3.jobs j
JOIN phase3.runners r ON r.id = j.runner_id
WHERE e.job_id = j.id
  AND e.message <> ''
  AND (e.message ILIKE '%captcha detected at signup%' OR e.message ILIKE '%proxy ip dirty%')
  AND left(btrim(e.message), length(r.name) + 1) <> r.name || ' '
  AND left(btrim(e.message), length(r.name) + 1) <> r.name || ':';
