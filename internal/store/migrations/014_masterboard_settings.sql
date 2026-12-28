CREATE TABLE IF NOT EXISTS masterboard_settings (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    auto_buy_below integer NOT NULL DEFAULT 0 CHECK (auto_buy_below >= 0),
    auto_reg_below integer NOT NULL DEFAULT 0 CHECK (auto_reg_below >= 0),
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO masterboard_settings (id) VALUES (true) ON CONFLICT (id) DO NOTHING;
