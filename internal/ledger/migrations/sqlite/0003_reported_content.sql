ALTER TABLE events ADD COLUMN reason TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN occurred_at DATETIME;

CREATE TABLE event_causes (
    event_id INTEGER NOT NULL REFERENCES events (id),
    position INTEGER NOT NULL,
    kind     TEXT NOT NULL,
    ref      INTEGER NOT NULL,
    UNIQUE (event_id, kind, ref)
);

CREATE TABLE corrections (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id  INTEGER NOT NULL,
    event_id    INTEGER REFERENCES events (id),
    decision_id INTEGER REFERENCES decisions (id),
    at          DATETIME NOT NULL,
    "by"        INTEGER,
    why         TEXT NOT NULL DEFAULT '',
    before      TEXT NOT NULL DEFAULT '{}',
    CHECK ((event_id IS NULL AND decision_id IS NOT NULL) OR (event_id IS NOT NULL AND decision_id IS NULL))
);

CREATE INDEX idx_corrections_project_at ON corrections (project_id, at);
CREATE INDEX idx_corrections_at ON corrections (at);
CREATE INDEX idx_corrections_event ON corrections (event_id);
CREATE INDEX idx_corrections_decision ON corrections (decision_id);

ALTER TABLE decisions ADD COLUMN source TEXT NOT NULL DEFAULT 'session';
