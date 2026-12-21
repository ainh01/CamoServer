ALTER TABLE browser_sessions DROP CONSTRAINT browser_sessions_google_account_id_key;

CREATE UNIQUE INDEX browser_sessions_google_active_unique
    ON browser_sessions (google_account_id)
    WHERE state IN ('preparing', 'ready');
