ALTER TABLE telemetry_events ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE telemetry_events ADD COLUMN workflow_run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE telemetry_events ADD COLUMN attributed TEXT NOT NULL DEFAULT '';
ALTER TABLE telemetry_events ADD COLUMN link_id INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_telemetry_events_agent_id ON telemetry_events (agent_id);
CREATE INDEX idx_telemetry_events_workflow_run_id ON telemetry_events (workflow_run_id);

CREATE TABLE telemetry_agents (
    run_id          INTEGER NOT NULL REFERENCES telemetry_runs (id),
    agent_id        TEXT NOT NULL,
    parent_agent_id TEXT NOT NULL DEFAULT '',
    workflow_run_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, agent_id)
);

CREATE TABLE telemetry_link_tokens (
    link_id    INTEGER NOT NULL,
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    "type"     TEXT NOT NULL,
    tokens     INTEGER NOT NULL DEFAULT 0,
    requests   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (link_id, session_id, day, "type")
);

CREATE TABLE telemetry_daily_split (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    attributed TEXT NOT NULL,
    "type"     TEXT NOT NULL,
    tokens     INTEGER NOT NULL DEFAULT 0,
    requests   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (session_id, day, attributed, "type")
);

ALTER TABLE telemetry_state ADD COLUMN cleaned_until DATETIME;
ALTER TABLE telemetry_state ADD COLUMN ledger_seq INTEGER;
