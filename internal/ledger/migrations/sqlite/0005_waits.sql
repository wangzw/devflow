CREATE TABLE waits (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id        INTEGER NOT NULL,
    item_id           INTEGER REFERENCES items (id),
    kind              TEXT NOT NULL,
    waited_session_id INTEGER,
    waited_item_id    INTEGER REFERENCES items (id),
    reason            TEXT NOT NULL DEFAULT '',
    started_at        DATETIME NOT NULL,
    started_by        INTEGER NOT NULL,
    start_occurred_at DATETIME,
    ended_at          DATETIME,
    ended_by          INTEGER,
    ended_how         TEXT,
    end_occurred_at   DATETIME
);

CREATE INDEX idx_waits_project ON waits (project_id);
CREATE INDEX idx_waits_item ON waits (item_id);
CREATE INDEX idx_waits_waited_item ON waits (waited_item_id);
CREATE INDEX idx_waits_started_by_at ON waits (started_by, started_at);
CREATE INDEX idx_waits_ended_by_at ON waits (ended_by, ended_at);
CREATE INDEX idx_waits_open ON waits (started_by, project_id, kind, item_id, waited_session_id, waited_item_id) WHERE ended_at IS NULL;
