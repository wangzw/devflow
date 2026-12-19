CREATE TABLE agent_links (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id    INTEGER NOT NULL,
    item_id       INTEGER NOT NULL REFERENCES items (id),
    kind          TEXT NOT NULL,
    ref           TEXT NOT NULL,
    at            DATETIME NOT NULL,
    "by"          INTEGER NOT NULL,
    removed_at    DATETIME,
    removed_by    INTEGER,
    remove_reason TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_agent_links_item ON agent_links (item_id);
CREATE INDEX idx_agent_links_project ON agent_links (project_id);
CREATE INDEX idx_agent_links_active_ref ON agent_links (kind, ref) WHERE removed_at IS NULL;
