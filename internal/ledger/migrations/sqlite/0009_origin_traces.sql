CREATE TABLE origin_traces (
    event_id  INTEGER PRIMARY KEY NOT NULL REFERENCES events (id),
    item_id   INTEGER NOT NULL REFERENCES items (id),
    state     TEXT NOT NULL,
    detail    TEXT NOT NULL DEFAULT '',
    traced_at DATETIME
);

CREATE TABLE origin_trace_fixes (
    event_id   INTEGER NOT NULL REFERENCES events (id),
    fix_commit TEXT NOT NULL,
    state      TEXT NOT NULL,
    detail     TEXT NOT NULL DEFAULT '',
    timeouts   INTEGER NOT NULL DEFAULT 0 CHECK (timeouts >= 0),
    traced_at  DATETIME,
    UNIQUE (event_id, fix_commit)
);

CREATE TABLE origin_trace_lines (
    event_id       INTEGER NOT NULL REFERENCES events (id),
    fix_commit     TEXT NOT NULL,
    "commit"       TEXT NOT NULL,
    origin_item_id INTEGER REFERENCES items (id),
    lines          INTEGER NOT NULL,
    UNIQUE (event_id, fix_commit, "commit")
);

CREATE INDEX idx_origin_traces_item ON origin_traces (item_id);
CREATE INDEX idx_origin_traces_pending ON origin_traces (state) WHERE state = 'pending';

INSERT INTO ledger_positions (name, seq)
SELECT 'origins-from', COALESCE(MAX(id), 0) FROM items;
