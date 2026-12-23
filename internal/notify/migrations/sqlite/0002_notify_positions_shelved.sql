CREATE TABLE notify_positions_new (
    stream TEXT NOT NULL PRIMARY KEY CHECK (stream IN ('ledger', 'external', 'train')),
    seq INTEGER NOT NULL
);

INSERT INTO notify_positions_new (stream, seq)
SELECT stream, seq FROM notify_positions
WHERE stream IN ('ledger', 'external');

DROP TABLE notify_positions;

ALTER TABLE notify_positions_new RENAME TO notify_positions;

CREATE TABLE notify_shelved (
    stream TEXT NOT NULL CHECK (stream IN ('ledger', 'external', 'train')),
    seq INTEGER NOT NULL,
    project_id INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL,
    last_error TEXT NOT NULL,
    first_failed_at DATETIME NOT NULL,
    last_failed_at DATETIME NOT NULL,
    PRIMARY KEY (stream, seq)
);
