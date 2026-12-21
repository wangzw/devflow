CREATE INDEX idx_telemetry_events_name_id ON telemetry_events (name, id);
CREATE INDEX idx_telemetry_agents_agent_id ON telemetry_agents (agent_id);
CREATE INDEX idx_telemetry_agents_workflow_run_id ON telemetry_agents (workflow_run_id);
CREATE INDEX idx_telemetry_agents_run_parent ON telemetry_agents (run_id, parent_agent_id);
