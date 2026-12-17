CREATE TABLE event_sizes (
    event_id          INTEGER PRIMARY KEY REFERENCES events (id),
    state             TEXT NOT NULL,
    base              TEXT NOT NULL DEFAULT '',
    base_derived      BOOLEAN,
    commits           INTEGER,
    code_files        INTEGER,
    code_added        INTEGER,
    code_deleted      INTEGER,
    test_files        INTEGER,
    test_added        INTEGER,
    test_deleted      INTEGER,
    docs_files        INTEGER,
    docs_added        INTEGER,
    docs_deleted      INTEGER,
    generated_files   INTEGER,
    generated_added   INTEGER,
    generated_deleted INTEGER,
    rules             INTEGER,
    foreign_item      INTEGER REFERENCES items (id)
);

CREATE INDEX idx_event_sizes_state ON event_sizes (state);
