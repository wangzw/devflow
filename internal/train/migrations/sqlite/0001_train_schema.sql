CREATE TABLE train_targets (
    repo TEXT NOT NULL,
    target TEXT NOT NULL,
    target_head TEXT NOT NULL DEFAULT '',
    next_base TEXT NOT NULL DEFAULT '',
    last_landed_head TEXT NOT NULL DEFAULT '',
    last_cursor INTEGER NOT NULL DEFAULT 0,
    observed_at DATETIME,
    invalid_at DATETIME,
    broken_at DATETIME,
    broken_head TEXT NOT NULL DEFAULT '',
    broken_detail TEXT NOT NULL DEFAULT '',
    broken_last_passed TEXT NOT NULL DEFAULT '',
    fix_segment_id INTEGER,
    paused BOOLEAN NOT NULL DEFAULT 0,
    paused_since DATETIME,
    paused_reason TEXT NOT NULL DEFAULT '',
    updated DATETIME NOT NULL,
    cleaned_event_id INTEGER NOT NULL DEFAULT 0,
    CONSTRAINT train_targets_repo_target_key UNIQUE (repo, target)
);

CREATE TABLE train_segments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    target TEXT NOT NULL,
    branch TEXT NOT NULL,
    kind TEXT NOT NULL,
    base TEXT NOT NULL,
    head TEXT NOT NULL,
    tag TEXT NOT NULL DEFAULT '',
    requested_by TEXT NOT NULL,
    state TEXT NOT NULL,
    check_pr INTEGER,
    accepted_at DATETIME NOT NULL,
    ended DATETIME,
    why TEXT NOT NULL DEFAULT '',
    accepted_failure BOOLEAN NOT NULL DEFAULT 0,
    accept_reason TEXT NOT NULL DEFAULT '',
    failed_at DATETIME,
    diff_files TEXT NOT NULL DEFAULT '',
    check_wait_count INTEGER NOT NULL DEFAULT 0,
    check_wait_names TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX idx_train_segments_repo_branch_open
    ON train_segments (repo, branch) WHERE ended IS NULL;
CREATE INDEX idx_train_segments_target_state_id ON train_segments (repo, target, state, id);
CREATE INDEX idx_train_segments_ended ON train_segments (repo, ended);

CREATE TABLE train_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    segment_id INTEGER NOT NULL,
    github_run_id INTEGER NOT NULL,
    run_attempt INTEGER NOT NULL DEFAULT 1,
    url TEXT NOT NULL DEFAULT '',
    started DATETIME,
    ended DATETIME,
    verdict TEXT NOT NULL DEFAULT '',
    demand_json TEXT NOT NULL DEFAULT '',
    conclusion TEXT NOT NULL DEFAULT '',
    failed_jobs TEXT NOT NULL DEFAULT '',
    failed_tests TEXT NOT NULL DEFAULT '',
    CONSTRAINT train_runs_repo_github_run_id_run_attempt_key UNIQUE (repo, github_run_id, run_attempt),
    CONSTRAINT train_runs_segment_id_fkey FOREIGN KEY (segment_id)
        REFERENCES train_segments (id) ON DELETE CASCADE
);

CREATE INDEX idx_train_runs_repo_segment_id ON train_runs (repo, segment_id);
CREATE INDEX idx_train_runs_repo_started ON train_runs (repo, started);
CREATE INDEX idx_train_runs_repo_ended ON train_runs (repo, ended);

CREATE TABLE train_check_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    run_id INTEGER,
    segment_id INTEGER NOT NULL,
    check_run_id INTEGER NOT NULL,
    name TEXT NOT NULL,
    app_id INTEGER NOT NULL DEFAULT 0,
    conclusion TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT '',
    started DATETIME,
    completed DATETIME,
    CONSTRAINT train_check_runs_repo_check_run_id_key UNIQUE (repo, check_run_id),
    CONSTRAINT train_check_runs_run_id_check_run_id_key UNIQUE (run_id, check_run_id),
    CONSTRAINT train_check_runs_run_id_fkey FOREIGN KEY (run_id)
        REFERENCES train_runs (id) ON DELETE CASCADE,
    CONSTRAINT train_check_runs_segment_id_fkey FOREIGN KEY (segment_id)
        REFERENCES train_segments (id) ON DELETE CASCADE
);

CREATE INDEX idx_train_check_runs_repo_name_completed ON train_check_runs (repo, name, completed);
CREATE INDEX idx_train_check_runs_repo_segment_id ON train_check_runs (repo, segment_id);
CREATE INDEX idx_train_check_runs_repo_run_id ON train_check_runs (repo, run_id);

CREATE TABLE train_failures (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    segment_id INTEGER NOT NULL,
    run_id INTEGER,
    source TEXT NOT NULL,
    check_name TEXT NOT NULL,
    app_id INTEGER NOT NULL DEFAULT 0,
    context TEXT NOT NULL DEFAULT '',
    test TEXT NOT NULL DEFAULT '',
    job TEXT NOT NULL DEFAULT '',
    conclusion TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT '',
    log_url TEXT NOT NULL DEFAULT '',
    target_url TEXT NOT NULL DEFAULT '',
    evidence TEXT NOT NULL DEFAULT '',
    diff_files_json TEXT NOT NULL DEFAULT '',
    diff_file_count INTEGER NOT NULL DEFAULT 0,
    CONSTRAINT train_failures_segment_id_fkey FOREIGN KEY (segment_id)
        REFERENCES train_segments (id) ON DELETE CASCADE,
    CONSTRAINT train_failures_run_id_fkey FOREIGN KEY (run_id)
        REFERENCES train_runs (id) ON DELETE CASCADE
);

CREATE INDEX idx_train_failures_repo_run_id ON train_failures (repo, run_id);
CREATE INDEX idx_train_failures_repo_segment_id ON train_failures (repo, segment_id);

CREATE TABLE train_actions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    target TEXT NOT NULL,
    kind TEXT NOT NULL,
    intent TEXT NOT NULL,
    result TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    created DATETIME NOT NULL,
    finished DATETIME
);

CREATE INDEX idx_train_actions_repo_status_created ON train_actions (repo, status, created);

CREATE TABLE train_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo TEXT NOT NULL,
    target TEXT NOT NULL,
    at DATETIME NOT NULL,
    type TEXT NOT NULL,
    payload TEXT NOT NULL
);

CREATE INDEX idx_train_events_repo_target_id ON train_events (repo, target, id);
CREATE INDEX idx_train_events_repo_at ON train_events (repo, at);
