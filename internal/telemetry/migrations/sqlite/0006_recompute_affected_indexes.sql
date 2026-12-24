CREATE INDEX idx_telemetry_events_name_agent_id_id ON telemetry_events (name, agent_id, id);
CREATE INDEX idx_telemetry_events_name_workflow_run_id_id ON telemetry_events (name, workflow_run_id, id);
CREATE INDEX idx_telemetry_events_run_agent_name_id ON telemetry_events (run_id, agent_id, name, id);
CREATE INDEX idx_telemetry_events_name_attributed_link_id_id ON telemetry_events (name, attributed, link_id, id);
