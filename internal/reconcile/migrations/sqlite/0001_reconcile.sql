CREATE TABLE anomalies (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    kind TEXT NOT NULL,
    "key" TEXT NOT NULL,
    item_id INTEGER,
    since DATETIME NOT NULL,
    "text" TEXT NOT NULL,
    tell TEXT NOT NULL,
    basis TEXT NOT NULL,
    raised_at DATETIME,
    notified_at DATETIME,
    dismissed_at DATETIME,
    dismissed_basis TEXT,
    cleared_at DATETIME
);

CREATE UNIQUE INDEX anomalies_live_key
    ON anomalies (project_id, kind, "key")
    WHERE cleared_at IS NULL;

CREATE INDEX anomalies_current_item
    ON anomalies (item_id)
    WHERE raised_at IS NOT NULL AND dismissed_at IS NULL AND cleared_at IS NULL;

CREATE INDEX anomalies_live_project
    ON anomalies (project_id)
    WHERE cleared_at IS NULL;

CREATE INDEX anomalies_dismissed_project
    ON anomalies (project_id)
    WHERE dismissed_at IS NOT NULL;

CREATE TABLE reconcile_gaps (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    "from" DATETIME NOT NULL,
    "to" DATETIME NOT NULL
);

CREATE TABLE reconcile_positions (
    name TEXT NOT NULL,
    project_id INTEGER NOT NULL,
    seq INTEGER NOT NULL DEFAULT 0,
    at DATETIME,
    PRIMARY KEY (name, project_id)
);
