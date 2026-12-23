ALTER TABLE train_segments ADD COLUMN session_id INTEGER;
ALTER TABLE train_segments ADD COLUMN void_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE train_segments ADD COLUMN void_reason_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE train_segments ADD COLUMN voided_at DATETIME;

ALTER TABLE train_targets ADD COLUMN at_capacity BOOLEAN NOT NULL DEFAULT 0;

ALTER TABLE train_events ADD COLUMN segment_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE train_events ADD COLUMN segment_head TEXT NOT NULL DEFAULT '';
ALTER TABLE train_events ADD COLUMN segment_session_id INTEGER;
ALTER TABLE train_events ADD COLUMN actor_session_id INTEGER;

UPDATE train_segments
SET voided_at = ended
WHERE state = 'voided';

UPDATE train_segments
SET void_reason = COALESCE((
        SELECT json_extract(e.payload, '$.reason')
        FROM train_events AS e
        WHERE e.repo = train_segments.repo
          AND e.type = 'segment_voided'
          AND json_extract(e.payload, '$.segment_id') = train_segments.id
        ORDER BY e.id DESC
        LIMIT 1
    ), ''),
    void_reason_detail = COALESCE((
        SELECT json_extract(e.payload, '$.reason_detail')
        FROM train_events AS e
        WHERE e.repo = train_segments.repo
          AND e.type = 'segment_voided'
          AND json_extract(e.payload, '$.segment_id') = train_segments.id
        ORDER BY e.id DESC
        LIMIT 1
    ), '')
WHERE state = 'voided';

UPDATE train_targets
SET at_capacity = CASE
        WHEN EXISTS (
            SELECT 1
            FROM train_segments AS s
            WHERE s.repo = train_targets.repo
              AND s.target = train_targets.target
              AND s.ended IS NULL
        ) THEN 1
        ELSE 0
    END;
