ALTER TABLE phase3.runners DROP CONSTRAINT IF EXISTS runners_slot_limit_check;
ALTER TABLE phase3.runners ADD CONSTRAINT runners_slot_limit_check CHECK (slot_limit BETWEEN 0 AND 10);
UPDATE phase3.runners SET slot_limit = 2 WHERE slot_limit < 1 OR slot_limit > 10;
