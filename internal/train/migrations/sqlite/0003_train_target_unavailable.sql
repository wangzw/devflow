CREATE TABLE train_target_unavailable (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    target TEXT NOT NULL,
    condition TEXT NOT NULL CHECK (condition IN ('broken', 'paused', 'full')),
    started_at DATETIME NOT NULL,
    ended_at DATETIME
);

CREATE INDEX idx_train_target_unavailable_repo_target_started
    ON train_target_unavailable (repo, target, started_at, id);

CREATE UNIQUE INDEX idx_train_target_unavailable_open
    ON train_target_unavailable (repo, target, condition)
    WHERE ended_at IS NULL;

INSERT INTO train_target_unavailable (repo, target, condition, started_at)
SELECT
    t.repo,
    t.target,
    'broken',
    COALESCE(
        (
            SELECT NULLIF(strftime('%Y-%m-%dT%H:%M:%fZ', CASE
                    WHEN json_valid(e.payload) THEN json_extract(e.payload, '$.since')
                END), '')
            FROM train_events AS e
            WHERE e.repo = t.repo
              AND e.target = t.target
              AND e.type = 'target_breakage_opened'
            ORDER BY e.id DESC
            LIMIT 1
        ),
        CASE WHEN t.broken_at IS NOT NULL
            THEN strftime('%Y-%m-%dT%H:%M:%fZ', t.broken_at) END,
        strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    )
FROM train_targets AS t
WHERE t.invalid_at IS NULL
  AND (t.broken_at IS NOT NULL OR t.broken_head <> '')
  AND NOT EXISTS (
      SELECT 1
      FROM train_target_unavailable AS u
      WHERE u.repo = t.repo
        AND u.target = t.target
        AND u.condition = 'broken'
        AND u.ended_at IS NULL
  );

INSERT INTO train_target_unavailable (repo, target, condition, started_at)
SELECT
    t.repo,
    t.target,
    'paused',
    COALESCE(
        (
            SELECT NULLIF(strftime('%Y-%m-%dT%H:%M:%fZ', CASE
                    WHEN json_valid(e.payload) THEN json_extract(e.payload, '$.since')
                END), '')
            FROM train_events AS e
            WHERE e.repo = t.repo
              AND e.target = t.target
              AND e.type = 'target_paused'
            ORDER BY e.id DESC
            LIMIT 1
        ),
        CASE WHEN t.paused_since IS NOT NULL
            THEN strftime('%Y-%m-%dT%H:%M:%fZ', t.paused_since) END,
        strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    )
FROM train_targets AS t
WHERE t.invalid_at IS NULL
  AND t.paused = 1
  AND NOT EXISTS (
      SELECT 1
      FROM train_target_unavailable AS u
      WHERE u.repo = t.repo
        AND u.target = t.target
        AND u.condition = 'paused'
        AND u.ended_at IS NULL
  );

INSERT INTO train_target_unavailable (repo, target, condition, started_at)
SELECT
    t.repo,
    t.target,
    'full',
    strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
FROM train_targets AS t
WHERE t.invalid_at IS NULL
  AND t.at_capacity = 1
  AND NOT EXISTS (
      SELECT 1
      FROM train_target_unavailable AS u
      WHERE u.repo = t.repo
        AND u.target = t.target
        AND u.condition = 'full'
        AND u.ended_at IS NULL
  );
