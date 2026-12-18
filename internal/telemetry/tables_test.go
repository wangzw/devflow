package telemetry

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"
)

type pragmaColumn struct {
	Name string `gorm:"column:name"`
	Type string `gorm:"column:type"`
}

func tableColumns(t *testing.T, handle *gorm.DB, table string) map[string]string {
	t.Helper()
	var columns []pragmaColumn
	if err := handle.Raw("PRAGMA table_info(" + table + ")").Scan(&columns).Error; err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	out := make(map[string]string, len(columns))
	for _, column := range columns {
		out[column.Name] = column.Type
	}
	return out
}

func requireExecFail(t *testing.T, handle *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := handle.Exec(query, args...).Error; err == nil {
		t.Fatalf("statement succeeded, want constraint failure: %s", query)
	}
}

func insertRunRow(t *testing.T, handle *gorm.DB, sid int64, at time.Time) RunID {
	t.Helper()
	var id RunID
	if err := handle.Raw(
		`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
		sid, at.UTC(), at.UTC(),
	).Scan(&id).Error; err != nil {
		t.Fatalf("insert run: %v", err)
	}
	return id
}

func TestMigrationTablesAndConstraints(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)

	var tables []string
	if err := handle.Raw(
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'telemetry_%' ORDER BY name`,
	).Scan(&tables).Error; err != nil {
		t.Fatalf("list telemetry tables: %v", err)
	}
	wantTables := []string{
		"telemetry_daily",
		"telemetry_daily_tokens",
		"telemetry_daily_tools",
		"telemetry_drops",
		"telemetry_events",
		"telemetry_points",
		"telemetry_runs",
		"telemetry_sessions",
		"telemetry_state",
	}
	if !slices.Equal(tables, wantTables) {
		t.Fatalf("telemetry tables = %v, want %v", tables, wantTables)
	}

	wantColumns := map[string]map[string]string{
		"telemetry_runs": {
			"id":                "INTEGER",
			"session_id":        "INTEGER",
			"first_received_at": "DATETIME",
			"last_received_at":  "DATETIME",
		},
		"telemetry_events": {
			"id":          "INTEGER",
			"run_id":      "INTEGER",
			"session_id":  "INTEGER",
			"name":        "TEXT",
			"sequence":    "INTEGER",
			"at":          "DATETIME",
			"received_at": "DATETIME",
			"attrs":       "TEXT",
		},
		"telemetry_points": {
			"id":         "INTEGER",
			"run_id":     "INTEGER",
			"session_id": "INTEGER",
			"metric":     "TEXT",
			"start_at":   "DATETIME",
			"at":         "DATETIME",
			"value":      "REAL",
			"attrs":      "TEXT",
			"attrs_hash": "TEXT",
		},
		"telemetry_daily": {
			"session_id":             "INTEGER",
			"day":                    "TEXT",
			"first_at":               "DATETIME",
			"last_at":                "DATETIME",
			"starts":                 "INTEGER",
			"active_user_seconds":    "REAL",
			"active_cli_seconds":     "REAL",
			"api_requests":           "INTEGER",
			"api_errors":             "INTEGER",
			"api_refusals":           "INTEGER",
			"api_retries_exhausted":  "INTEGER",
			"tool_calls":             "INTEGER",
			"tool_failures":          "INTEGER",
			"permission_accepts":     "INTEGER",
			"permission_rejects":     "INTEGER",
			"lines_added":            "INTEGER",
			"lines_removed":          "INTEGER",
			"commits":                "INTEGER",
			"pull_requests":          "INTEGER",
			"compactions":            "INTEGER",
			"compaction_pre_tokens":  "INTEGER",
			"compaction_post_tokens": "INTEGER",
			"subagents":              "INTEGER",
			"subagent_duration_ms":   "REAL",
			"prompts":                "INTEGER",
			"prompt_length":          "INTEGER",
		},
		"telemetry_daily_tokens": {
			"session_id": "INTEGER",
			"day":        "TEXT",
			"model":      "TEXT",
			"type":       "TEXT",
			"tokens":     "INTEGER",
		},
		"telemetry_daily_tools": {
			"session_id":  "INTEGER",
			"day":         "TEXT",
			"tool_name":   "TEXT",
			"calls":       "INTEGER",
			"failures":    "INTEGER",
			"duration_ms": "REAL",
		},
		"telemetry_sessions": {
			"session_id":       "INTEGER",
			"last_received_at": "DATETIME",
		},
		"telemetry_drops": {
			"day":     "TEXT",
			"reason":  "TEXT",
			"records": "INTEGER",
		},
		"telemetry_state": {
			"last_cleanup_at": "DATETIME",
			"last_retention":  "INTEGER",
		},
	}
	for table, want := range wantColumns {
		if got := tableColumns(t, handle, table); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s columns = %v, want %v", table, got, want)
		}
	}

	var indexes []string
	if err := handle.Raw(
		`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name LIKE 'telemetry_%' AND name NOT LIKE 'sqlite_autoindex_%' ORDER BY name`,
	).Scan(&indexes).Error; err != nil {
		t.Fatalf("list telemetry indexes: %v", err)
	}
	wantIndexes := []string{
		"idx_telemetry_events_at",
		"idx_telemetry_events_received_at",
		"idx_telemetry_events_session_at",
		"idx_telemetry_points_at",
		"idx_telemetry_points_session_at",
		"idx_telemetry_runs_last_received_at",
		"idx_telemetry_runs_session_id",
		"idx_telemetry_state_single",
	}
	if !slices.Equal(indexes, wantIndexes) {
		t.Fatalf("telemetry indexes = %v, want %v", indexes, wantIndexes)
	}

	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	run1 := insertRunRow(t, handle, 1, now)
	run2 := insertRunRow(t, handle, 2, now)

	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(run1), 1, "user_prompt", 1, now, now, "{}",
	).Error; err != nil {
		t.Fatalf("insert event: %v", err)
	}
	requireExecFail(t, handle,
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(run1), 1, "user_prompt", 1, now.Add(time.Second), now, "{}",
	)
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(run2), 2, "user_prompt", 1, now, now, "{}",
	).Error; err != nil {
		t.Fatalf("insert event for second run: %v", err)
	}
	requireExecFail(t, handle,
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(run1)+1000, 1, "user_prompt", 2, now, now, "{}",
	)

	if err := handle.Exec(
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(run1), 1, "claude_code.commit.count", now, now.Add(time.Minute), 1, "{}", attrsHash("{}"),
	).Error; err != nil {
		t.Fatalf("insert point: %v", err)
	}
	requireExecFail(t, handle,
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(run1), 1, "claude_code.commit.count", now, now.Add(time.Minute), 9, "{}", attrsHash("{}"),
	)
	if err := handle.Exec(
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(run1), 1, "claude_code.commit.count", now, now.Add(time.Minute), 2, `{"x":1}`, attrsHash(`{"x":1}`),
	).Error; err != nil {
		t.Fatalf("insert point with different attrs: %v", err)
	}
	requireExecFail(t, handle,
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(run1)+1000, 1, "claude_code.commit.count", now, now.Add(time.Minute), 1, "{}", attrsHash("{}"),
	)

	dailyCols := `session_id, day, first_at, last_at`
	dailyVals := `?, ?, ?, ?`
	if err := handle.Exec(`INSERT INTO telemetry_daily (`+dailyCols+`) VALUES (`+dailyVals+`)`, 1, "2026-12-17", now, now).Error; err != nil {
		t.Fatalf("insert daily: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_daily (`+dailyCols+`) VALUES (`+dailyVals+`)`, 1, "2026-12-17", now, now)

	if err := handle.Exec(`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens) VALUES (?, ?, ?, ?, ?)`, 1, "2026-12-17", "m", "input", 10).Error; err != nil {
		t.Fatalf("insert daily tokens: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens) VALUES (?, ?, ?, ?, ?)`, 1, "2026-12-17", "m", "input", 20)

	if err := handle.Exec(`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms) VALUES (?, ?, ?, ?, ?, ?)`, 1, "2026-12-17", "Read", 1, 0, 10).Error; err != nil {
		t.Fatalf("insert daily tools: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms) VALUES (?, ?, ?, ?, ?, ?)`, 1, "2026-12-17", "Read", 2, 0, 20)

	if err := handle.Exec(`INSERT INTO telemetry_sessions (session_id, last_received_at) VALUES (?, ?)`, 1, now).Error; err != nil {
		t.Fatalf("insert session: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_sessions (session_id, last_received_at) VALUES (?, ?)`, 1, now.Add(time.Minute))

	if err := handle.Exec(`INSERT INTO telemetry_drops (day, reason, records) VALUES (?, ?, ?)`, "2026-12-17", "queue-full", 2).Error; err != nil {
		t.Fatalf("insert drop: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_drops (day, reason, records) VALUES (?, ?, ?)`, "2026-12-17", "queue-full", 1)

	if err := handle.Exec(`DELETE FROM telemetry_runs WHERE id = ?`, int64(run1)).Error; err == nil {
		t.Fatal("deleting a run with raw records succeeded")
	}

	if _, found, err := loadState(handle); err != nil || found {
		t.Fatalf("loadState on empty table = (found %v, err %v), want false, nil", found, err)
	}
	cleanupAt := now.Add(-time.Hour)
	if err := handle.Exec(`INSERT INTO telemetry_state (last_cleanup_at, last_retention) VALUES (?, ?)`, cleanupAt, 7776000).Error; err != nil {
		t.Fatalf("insert state: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_state (last_cleanup_at, last_retention) VALUES (?, ?)`, now, 1)
	state, found, err := loadState(handle)
	if err != nil || !found {
		t.Fatalf("loadState = (found %v, err %v), want true, nil", found, err)
	}
	if !state.LastCleanupAt.Equal(cleanupAt) || state.LastRetention != 7776000 {
		t.Fatalf("loadState = %+v, want %v and 7776000", state, cleanupAt)
	}
}
