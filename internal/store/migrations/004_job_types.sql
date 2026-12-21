ALTER TABLE jobs DROP CONSTRAINT jobs_type_check;

ALTER TABLE jobs ADD CONSTRAINT jobs_type_check CHECK (type IN (
    'phase1',
    'phase2',
    'phase3_harvest',
    'phase2_phase3_harvest',
    'phase1_phase2_harvest',
    'phase1_phase2_phase3_harvest'
));
