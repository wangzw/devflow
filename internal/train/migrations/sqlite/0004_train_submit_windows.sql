CREATE TABLE train_submit_windows (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    target TEXT NOT NULL,
    session_id INTEGER NOT NULL,
    tag TEXT NOT NULL DEFAULT '',
    requested_by TEXT NOT NULL,
    segments INTEGER NOT NULL CHECK (segments >= 1),
    submitted INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL CHECK (state IN ('waiting', 'held', 'ended')),
    end_reason TEXT CHECK (end_reason IN ('submitted', 'released', 'expired')),
    claimed_at DATETIME NOT NULL,
    granted_at DATETIME,
    expires_at DATETIME,
    ended_at DATETIME,
    segment_id INTEGER,
    CHECK (submitted >= 0 AND submitted <= segments),
    CHECK ((state = 'ended' AND end_reason IS NOT NULL AND ended_at IS NOT NULL) OR (state <> 'ended' AND end_reason IS NULL AND ended_at IS NULL)),
    CHECK (state <> 'held' OR (granted_at IS NOT NULL AND expires_at IS NOT NULL)),
    CHECK (state <> 'waiting' OR submitted = 0),
    CHECK ((segment_id IS NOT NULL) = (submitted > 0)),
    CHECK (end_reason IS NULL OR end_reason <> 'submitted' OR submitted = segments)
);

CREATE UNIQUE INDEX idx_train_submit_windows_held
    ON train_submit_windows (repo, target)
    WHERE state = 'held';

CREATE UNIQUE INDEX idx_train_submit_windows_open_session
    ON train_submit_windows (repo, target, session_id)
    WHERE state IN ('waiting', 'held');

CREATE INDEX idx_train_submit_windows_repo_target_state_claimed
    ON train_submit_windows (repo, target, state, claimed_at, id);

CREATE INDEX idx_train_submit_windows_repo_ended
    ON train_submit_windows (repo, ended_at);

ALTER TABLE train_events ADD COLUMN window_session_id INTEGER;
