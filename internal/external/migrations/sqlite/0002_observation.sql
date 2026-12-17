CREATE TABLE external_issues (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    number INTEGER NOT NULL,
    title TEXT NOT NULL,
    is_open INTEGER NOT NULL,
    state_labels TEXT NOT NULL,
    closed_at TEXT,
    reopened_at TEXT,
    PRIMARY KEY (project_id, number)
);

CREATE TABLE external_branches (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    remote INTEGER NOT NULL,
    clone TEXT NOT NULL,
    "commit" TEXT NOT NULL,
    changed_at TEXT,
    appeared_at TEXT,
    PRIMARY KEY (project_id, name, remote, clone)
);

CREATE TABLE external_worktrees (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    clone TEXT NOT NULL,
    path TEXT NOT NULL,
    branch TEXT NOT NULL,
    "commit" TEXT NOT NULL,
    appeared_at TEXT,
    PRIMARY KEY (project_id, clone, path)
);

CREATE TABLE external_pull_requests (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    number INTEGER NOT NULL,
    title TEXT NOT NULL,
    branch TEXT NOT NULL,
    "commit" TEXT NOT NULL,
    opened_at TEXT,
    appeared_at TEXT,
    PRIMARY KEY (project_id, number)
);

CREATE TABLE external_target_commits (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    "commit" TEXT NOT NULL,
    position INTEGER NOT NULL,
    subject TEXT NOT NULL,
    author TEXT NOT NULL,
    seen_at TEXT,
    PRIMARY KEY (project_id, "commit")
);

CREATE TABLE external_target_ci (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    "commit" TEXT NOT NULL,
    attempt INTEGER NOT NULL,
    announced INTEGER NOT NULL DEFAULT 0,
    "run" INTEGER NOT NULL DEFAULT 0,
    started_at TEXT,
    finished_at TEXT,
    result TEXT NOT NULL,
    failed TEXT NOT NULL,
    url TEXT NOT NULL,
    created_at TEXT,
    PRIMARY KEY (project_id, "commit")
);

CREATE INDEX external_target_ci_latest ON external_target_ci (project_id, created_at DESC, "run" DESC, "commit" DESC);

CREATE TABLE external_outages (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    source TEXT NOT NULL,
    detail TEXT NOT NULL,
    started_at TEXT NOT NULL,
    ended_at TEXT,
    PRIMARY KEY (project_id, source, started_at)
);

CREATE TABLE external_changes (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    at TEXT,
    data TEXT NOT NULL
);

CREATE TABLE external_positions (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    source TEXT NOT NULL,
    read_at TEXT,
    failures INTEGER NOT NULL DEFAULT 0,
    first_failure_at TEXT,
    positions TEXT NOT NULL DEFAULT '{}',
    target_head TEXT NOT NULL DEFAULT '',
    ci_failing TEXT,
    ci_failing_since TEXT,
    PRIMARY KEY (project_id, source)
);
