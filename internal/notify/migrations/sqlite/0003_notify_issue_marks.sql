CREATE TABLE IF NOT EXISTS notify_issue_marks (
    project_id INTEGER NOT NULL,
    issue INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    PRIMARY KEY (project_id, issue)
);

INSERT OR IGNORE INTO notify_issue_marks (project_id, issue, seq)
SELECT 0, 0, COALESCE((SELECT seq FROM notify_positions WHERE stream = 'external'), 0);
