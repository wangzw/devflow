CREATE TABLE items (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id           INTEGER NOT NULL,
    kind                 TEXT NOT NULL,
    parent               INTEGER REFERENCES items (id),
    title                TEXT NOT NULL,
    issue                INTEGER,
    branch               TEXT NOT NULL DEFAULT '',
    owner                INTEGER,
    assignee             INTEGER,
    ended_start_met      BOOLEAN,
    ended_board_met      BOOLEAN,
    ended_children_ended BOOLEAN
);

CREATE UNIQUE INDEX idx_items_project_issue ON items (project_id, issue) WHERE issue IS NOT NULL;
CREATE INDEX idx_items_project ON items (project_id);
CREATE INDEX idx_items_parent ON items (parent);
CREATE INDEX idx_items_owner ON items (owner);
CREATE INDEX idx_items_assignee ON items (assignee);

CREATE TABLE dependencies (
    item_id    INTEGER NOT NULL REFERENCES items (id),
    depends_on INTEGER NOT NULL REFERENCES items (id),
    until      TEXT NOT NULL,
    blocks     TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    UNIQUE (item_id, depends_on, until, blocks)
);

CREATE INDEX idx_dependencies_depends_on ON dependencies (depends_on);

CREATE TABLE events (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    item_id        INTEGER NOT NULL REFERENCES items (id),
    position       INTEGER NOT NULL,
    at             DATETIME NOT NULL,
    "by"           INTEGER,
    event          TEXT NOT NULL,
    "commit"       TEXT NOT NULL DEFAULT '',
    base           TEXT NOT NULL DEFAULT '',
    branch         TEXT NOT NULL DEFAULT '',
    assignee       INTEGER,
    note           TEXT NOT NULL DEFAULT '',
    backfilled     BOOLEAN NOT NULL DEFAULT 0,
    start_met      BOOLEAN,
    board_met      BOOLEAN,
    children_ended BOOLEAN,
    deleted_at     DATETIME,
    deleted_by     INTEGER,
    delete_reason  TEXT NOT NULL DEFAULT '',
    UNIQUE (item_id, position)
);

CREATE INDEX idx_events_event ON events (event);
CREATE INDEX idx_events_commit ON events ("commit");

CREATE TABLE decisions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id    INTEGER REFERENCES items (id),
    at         DATETIME NOT NULL,
    "by"       INTEGER,
    question   TEXT NOT NULL,
    options    TEXT NOT NULL DEFAULT '',
    choice     TEXT NOT NULL DEFAULT '',
    reason     TEXT NOT NULL DEFAULT '',
    undo       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_decisions_by ON decisions ("by", at);
CREATE INDEX idx_decisions_item ON decisions (item_id);

CREATE TABLE pending (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id     INTEGER NOT NULL,
    item_id        INTEGER REFERENCES items (id),
    kind           TEXT NOT NULL,
    question       TEXT NOT NULL,
    context        TEXT NOT NULL DEFAULT '',
    options        TEXT NOT NULL DEFAULT '',
    recommendation TEXT NOT NULL DEFAULT '',
    raised_at      DATETIME NOT NULL,
    raised_by      INTEGER,
    resolution     TEXT NOT NULL DEFAULT '',
    resolved_at    DATETIME,
    resolved_by    INTEGER
);

CREATE INDEX idx_pending_project_unresolved ON pending (project_id) WHERE resolved_at IS NULL;
CREATE INDEX idx_pending_item ON pending (item_id);

CREATE TABLE metrics (
    project_id INTEGER NOT NULL,
    item_id    INTEGER REFERENCES items (id),
    event_id   INTEGER REFERENCES events (id),
    name       TEXT NOT NULL,
    value      REAL NOT NULL,
    at         DATETIME NOT NULL
);

CREATE INDEX idx_metrics_project_name_at ON metrics (project_id, name, at);
CREATE INDEX idx_metrics_item ON metrics (item_id);
CREATE INDEX idx_metrics_event ON metrics (event_id);

CREATE TABLE segment_commits (
    event_id INTEGER NOT NULL REFERENCES events (id),
    "commit" TEXT NOT NULL,
    UNIQUE (event_id, "commit")
);

CREATE INDEX idx_segment_commits_commit ON segment_commits ("commit");

CREATE TABLE ledger_changes (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id    INTEGER REFERENCES items (id),
    kind       TEXT NOT NULL,
    ref        INTEGER,
    at         DATETIME NOT NULL,
    "by"       INTEGER,
    data       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_ledger_changes_item_kind ON ledger_changes (item_id, kind);
CREATE INDEX idx_ledger_changes_by ON ledger_changes ("by", at);

CREATE TABLE ledger_positions (
    name TEXT PRIMARY KEY,
    seq  INTEGER NOT NULL DEFAULT 0
);
