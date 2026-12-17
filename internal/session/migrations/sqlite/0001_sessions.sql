CREATE TABLE sessions (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    name          TEXT NOT NULL UNIQUE,
    key           TEXT NOT NULL UNIQUE,
    project_id    INTEGER,
    directory     TEXT,
    registered_at DATETIME NOT NULL
);

CREATE TABLE displaced_keys (
    key        TEXT PRIMARY KEY,
    session_id INTEGER NOT NULL REFERENCES sessions (id),
    at         DATETIME NOT NULL
);
