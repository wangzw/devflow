ALTER TABLE pending ADD COLUMN session_id INTEGER;

CREATE UNIQUE INDEX idx_pending_session_unresolved ON pending (session_id)
    WHERE session_id IS NOT NULL AND resolved_at IS NULL;
