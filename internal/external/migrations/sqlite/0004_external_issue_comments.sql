CREATE TABLE IF NOT EXISTS external_issue_comments (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    comment_id INTEGER NOT NULL,
    issue INTEGER NOT NULL,
    created_at TEXT,
    seq INTEGER NOT NULL,
    PRIMARY KEY (project_id, comment_id)
);

CREATE INDEX IF NOT EXISTS external_issue_comments_issue ON external_issue_comments (project_id, issue, seq);
CREATE INDEX IF NOT EXISTS external_issue_comments_seq ON external_issue_comments (seq);

WITH parsed AS (
    SELECT
        c.project_id AS project_id,
        c.at AS created_at,
        c.seq AS seq,
        CASE WHEN json_valid(c.data) THEN json_type(c.data, '$.comment_id') END AS comment_type,
        CASE WHEN json_valid(c.data) THEN json_type(c.data, '$.issue') END AS issue_type,
        CASE WHEN json_valid(c.data) THEN json_extract(c.data, '$.comment_id') END AS comment_id,
        CASE WHEN json_valid(c.data) THEN json_extract(c.data, '$.issue') END AS issue
    FROM external_changes AS c
    WHERE c.kind = 'issue-comment'
)
INSERT OR IGNORE INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
SELECT
    project_id,
    CAST(comment_id AS INTEGER),
    CAST(issue AS INTEGER),
    created_at,
    seq
FROM parsed
WHERE comment_type = 'integer' AND issue_type = 'integer'
ORDER BY seq ASC;

UPDATE external_positions
SET positions = json_remove(positions, '$."comments.processed"')
WHERE CASE
    WHEN json_valid(positions) THEN
        CASE
            WHEN json_type(positions) = 'object' THEN json_type(positions, '$."comments.processed"') IS NOT NULL
            ELSE 0
        END
    ELSE 0
END;
