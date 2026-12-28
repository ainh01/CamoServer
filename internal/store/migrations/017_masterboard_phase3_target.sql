ALTER TABLE masterboard_settings ADD COLUMN IF NOT EXISTS phase3_target integer NOT NULL DEFAULT 100 CHECK (phase3_target >= 0);
