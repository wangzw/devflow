CREATE TABLE event_changes (
    event_id      INTEGER PRIMARY KEY REFERENCES events (id) ON DELETE CASCADE,
    state         TEXT NOT NULL,
    base          TEXT NOT NULL DEFAULT '',
    tip           TEXT NOT NULL DEFAULT '',
    version       INTEGER NOT NULL DEFAULT 0,
    rules         TEXT NOT NULL DEFAULT '',
    object_format TEXT NOT NULL DEFAULT '',
    digest        TEXT NOT NULL DEFAULT '',
    files         INTEGER NOT NULL DEFAULT 0,
    updated_at    TEXT NOT NULL
);

CREATE INDEX idx_event_changes_state ON event_changes (state, updated_at);
