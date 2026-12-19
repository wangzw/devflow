CREATE TABLE defect_origins (
    item_id INTEGER PRIMARY KEY NOT NULL REFERENCES items (id),
    unknown TEXT NOT NULL DEFAULT '',
    at      DATETIME NOT NULL,
    "by"    INTEGER
);

CREATE TABLE defect_origin_units (
    item_id        INTEGER NOT NULL REFERENCES items (id),
    origin_item_id INTEGER NOT NULL REFERENCES items (id),
    UNIQUE (item_id, origin_item_id)
);
