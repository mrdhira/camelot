CREATE TABLE container_updates (
    container TEXT PRIMARY KEY,
    image TEXT NOT NULL DEFAULT '',
    running_version TEXT NOT NULL DEFAULT '',
    latest_version TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    compose_dir TEXT NOT NULL DEFAULT '',
    service_name TEXT NOT NULL DEFAULT '',
    applied_at TIMESTAMP
);
