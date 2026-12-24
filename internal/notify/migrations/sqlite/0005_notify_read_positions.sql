ALTER TABLE notify_reads ADD COLUMN acked INTEGER NOT NULL DEFAULT 0;

ALTER TABLE notify_reads ADD COLUMN offered INTEGER NOT NULL DEFAULT 0;

INSERT INTO notify_reads (session_id, acked, offered, queried_at)
VALUES (
    0,
    0,
    COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'notifications'), 0),
    NULL
);

ALTER TABLE notification_recipients ADD COLUMN delivered_at DATETIME;

UPDATE notification_recipients
SET delivered_at = (
    SELECT notifications.created_at
    FROM notifications
    WHERE notifications.number = notification_recipients.number
)
WHERE delivered_at IS NULL;
