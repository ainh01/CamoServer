ALTER TABLE phase3.runners ADD COLUMN IF NOT EXISTS state text NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'maintenance'));
