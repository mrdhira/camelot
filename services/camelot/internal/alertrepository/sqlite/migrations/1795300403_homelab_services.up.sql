CREATE TABLE homelab_services (
    name TEXT PRIMARY KEY,
    url TEXT NOT NULL DEFAULT '',
    health TEXT NOT NULL DEFAULT '',
    checked_at TIMESTAMP
);
