-- Rows copied by an earlier server were left in consistent inventory. Turn
-- succeeded copies into harvested accounts and archive the rest so they can
-- never be copied or run a second time.
UPDATE roblox_accounts r
SET username = NULLIF(j.payload->>'username',''),
    password = NULLIF(j.payload->>'password',''),
    cookie = j.payload->>'cookie',
    state = 'harvested',
    harvest_text = (j.payload->>'username')||':'||(j.payload->>'password')||':'||(j.payload->>'cookie'),
    deleted_at = NULL,
    updated_at = now()
FROM phase3.jobs j
WHERE j.roblox_account_id = r.id
  AND j.state = 'succeeded'
  AND r.state = 'persistent'
  AND r.deleted_at IS NULL
  AND COALESCE(j.payload->>'username','') <> ''
  AND COALESCE(j.payload->>'password','') <> ''
  AND COALESCE(j.payload->>'cookie','') <> '';

UPDATE roblox_accounts r
SET deleted_at = now(), updated_at = now()
WHERE r.state = 'persistent'
  AND r.deleted_at IS NULL
  AND EXISTS (SELECT 1 FROM phase3.jobs j WHERE j.roblox_account_id = r.id);
