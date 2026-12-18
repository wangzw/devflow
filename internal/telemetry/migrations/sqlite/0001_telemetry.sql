CREATE TABLE telemetry_runs (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id        INTEGER NOT NULL,
    first_received_at DATETIME NOT NULL,
    last_received_at  DATETIME NOT NULL
);

CREATE INDEX idx_telemetry_runs_session_id ON telemetry_runs (session_id);
CREATE INDEX idx_telemetry_runs_last_received_at ON telemetry_runs (last_received_at);

CREATE TABLE telemetry_events (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id      INTEGER NOT NULL REFERENCES telemetry_runs (id),
    session_id  INTEGER NOT NULL,
    name        TEXT NOT NULL,
    sequence    INTEGER NOT NULL,
    at          DATETIME NOT NULL,
    received_at DATETIME NOT NULL,
    attrs       TEXT NOT NULL,
    UNIQUE (run_id, sequence)
);

CREATE INDEX idx_telemetry_events_at ON telemetry_events (at);
CREATE INDEX idx_telemetry_events_received_at ON telemetry_events (received_at);
CREATE INDEX idx_telemetry_events_session_at ON telemetry_events (session_id, at);

CREATE TABLE telemetry_points (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id     INTEGER NOT NULL REFERENCES telemetry_runs (id),
    session_id INTEGER NOT NULL,
    metric     TEXT NOT NULL,
    start_at   DATETIME NOT NULL,
    at         DATETIME NOT NULL,
    value      REAL NOT NULL,
    attrs      TEXT NOT NULL,
    attrs_hash TEXT NOT NULL,
    UNIQUE (run_id, metric, attrs_hash, start_at, at)
);

CREATE INDEX idx_telemetry_points_at ON telemetry_points (at);
CREATE INDEX idx_telemetry_points_session_at ON telemetry_points (session_id, at);

CREATE TABLE telemetry_daily (
    session_id               INTEGER NOT NULL,
    day                      TEXT NOT NULL,
    first_at                 DATETIME NOT NULL,
    last_at                  DATETIME NOT NULL,
    starts                   INTEGER NOT NULL DEFAULT 0,
    active_user_seconds      REAL NOT NULL DEFAULT 0,
    active_cli_seconds       REAL NOT NULL DEFAULT 0,
    api_requests             INTEGER NOT NULL DEFAULT 0,
    api_errors               INTEGER NOT NULL DEFAULT 0,
    api_refusals             INTEGER NOT NULL DEFAULT 0,
    api_retries_exhausted    INTEGER NOT NULL DEFAULT 0,
    tool_calls               INTEGER NOT NULL DEFAULT 0,
    tool_failures            INTEGER NOT NULL DEFAULT 0,
    permission_accepts       INTEGER NOT NULL DEFAULT 0,
    permission_rejects       INTEGER NOT NULL DEFAULT 0,
    lines_added              INTEGER NOT NULL DEFAULT 0,
    lines_removed            INTEGER NOT NULL DEFAULT 0,
    commits                  INTEGER NOT NULL DEFAULT 0,
    pull_requests            INTEGER NOT NULL DEFAULT 0,
    compactions              INTEGER NOT NULL DEFAULT 0,
    compaction_pre_tokens    INTEGER NOT NULL DEFAULT 0,
    compaction_post_tokens   INTEGER NOT NULL DEFAULT 0,
    subagents                INTEGER NOT NULL DEFAULT 0,
    subagent_duration_ms     REAL NOT NULL DEFAULT 0,
    prompts                  INTEGER NOT NULL DEFAULT 0,
    prompt_length            INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (session_id, day)
);

CREATE TABLE telemetry_daily_tokens (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    model      TEXT NOT NULL,
    "type"     TEXT NOT NULL,
    tokens     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (session_id, day, model, "type")
);

CREATE TABLE telemetry_daily_tools (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    tool_name  TEXT NOT NULL,
    calls      INTEGER NOT NULL DEFAULT 0,
    failures   INTEGER NOT NULL DEFAULT 0,
    duration_ms REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (session_id, day, tool_name)
);

CREATE TABLE telemetry_sessions (
    session_id       INTEGER PRIMARY KEY,
    last_received_at DATETIME NOT NULL
);

CREATE TABLE telemetry_drops (
    day     TEXT NOT NULL,
    reason  TEXT NOT NULL,
    records INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, reason)
);

CREATE TABLE telemetry_state (
    last_cleanup_at DATETIME NOT NULL,
    last_retention  INTEGER NOT NULL
);

CREATE UNIQUE INDEX idx_telemetry_state_single ON telemetry_state ((1));
