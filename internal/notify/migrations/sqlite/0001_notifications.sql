CREATE TABLE notifications (
    number INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL DEFAULT 0,
    item_id INTEGER NOT NULL DEFAULT 0,
    event TEXT NOT NULL,
    at DATETIME NOT NULL,
    text TEXT NOT NULL,
    data TEXT NOT NULL,
    created_at DATETIME NOT NULL
);

CREATE TABLE notification_recipients (
    session_id INTEGER NOT NULL,
    number INTEGER NOT NULL,
    PRIMARY KEY (session_id, number),
    FOREIGN KEY (number) REFERENCES notifications (number) ON DELETE CASCADE
);

CREATE INDEX idx_notification_recipients_number ON notification_recipients (number);

CREATE TABLE notify_positions (
    stream TEXT NOT NULL PRIMARY KEY CHECK (stream IN ('ledger', 'external')),
    seq INTEGER NOT NULL
);
