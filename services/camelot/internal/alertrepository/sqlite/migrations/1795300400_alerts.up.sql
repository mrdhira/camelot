CREATE TABLE alerts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source TEXT NOT NULL,
    service TEXT NOT NULL DEFAULT '',
    severity TEXT NOT NULL,
    title TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    dedupe_key TEXT NOT NULL,
    count INTEGER NOT NULL DEFAULT 1 CHECK (count >= 1),
    first_seen TIMESTAMP NOT NULL,
    last_seen TIMESTAMP NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('open', 'acked', 'resolved', 'aged_out')),
    reported INTEGER NOT NULL DEFAULT 0 CHECK (reported IN (0, 1)),
    origin_id INTEGER UNIQUE,
    updated_at TIMESTAMP NOT NULL
);
-- One active row per dedupe key; closed rows keep their key as history.
CREATE UNIQUE INDEX alerts_active_dedupe ON alerts (dedupe_key) WHERE status IN ('open', 'acked');
CREATE INDEX alerts_status_last_seen ON alerts (status, last_seen);
CREATE INDEX alerts_dedupe ON alerts (dedupe_key);
