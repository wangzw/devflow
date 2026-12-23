CREATE TABLE external_ci_attempts (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    "run" INTEGER NOT NULL,
    attempt INTEGER NOT NULL,
    "commit" TEXT NOT NULL,
    created_at TEXT NOT NULL,
    started_at TEXT,
    finished_at TEXT,
    conclusion TEXT NOT NULL DEFAULT '',
    failed_jobs TEXT NOT NULL DEFAULT '[]',
    url TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, "run", attempt)
);
CREATE INDEX external_ci_attempts_commit ON external_ci_attempts (project_id, "commit", "run", attempt);

CREATE TABLE external_ci_tracked (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    "run" INTEGER NOT NULL,
    "commit" TEXT NOT NULL,
    created_at TEXT NOT NULL,
    tracked_at TEXT,
    last_read_at TEXT,
    PRIMARY KEY (project_id, "run")
);
CREATE INDEX external_ci_tracked_read ON external_ci_tracked (project_id, last_read_at, "run");
CREATE INDEX external_ci_tracked_created ON external_ci_tracked (project_id, created_at, "run");

CREATE TABLE external_ci_carried (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    "commit" TEXT NOT NULL,
    created_at TEXT NOT NULL,
    announced INTEGER NOT NULL DEFAULT 0 CHECK (announced >= 0),
    listing TEXT NOT NULL DEFAULT '' CHECK (listing IN ('', 'done', 'truncated')),
    list_failed_at TEXT,
    list_failures INTEGER NOT NULL DEFAULT 0 CHECK (list_failures >= 0),
    PRIMARY KEY (project_id, "commit")
);
CREATE INDEX external_ci_carried_listing ON external_ci_carried (project_id, listing, list_failed_at, created_at);
