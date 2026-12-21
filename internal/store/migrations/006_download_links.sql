-- Download links are editable application data, not embedded in the UI.
CREATE TABLE download_links (
    slot text PRIMARY KEY CHECK (slot IN ('runner', 'bypass')),
    download_url text NOT NULL,
    docs_url text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO download_links (slot, download_url, docs_url) VALUES
    ('runner', 'https://gofile.io/d/44IXD8VD', 'https://vtask.fun/bRkhfy'),
    ('bypass', 'https://gofile.io/d/VHpGm3ng', 'https://vtask.fun/HZcE03');
