package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const telemetryMigrationsModuleName = "test-telemetry-migrations"

func telemetryMigrationsModule(files map[string]string) core.Module {
	fsys := make(fstest.MapFS, len(files))
	for name, body := range files {
		fsys["sqlite/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return core.Module{
		Name:      telemetryMigrationsModuleName,
		Resources: []any{speeddb.Migrations{FS: fsys}},
	}
}

func telemetryMigrationsThrough(t *testing.T, last string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	for name, body := range loadMigrationFiles(t) {
		if name <= last {
			out[name] = body
		}
	}
	if _, ok := out[last]; !ok {
		t.Fatalf("migration %s not found", last)
	}
	return out
}

func openTelemetryMigrationsAt(t *testing.T, path string, files map[string]string) (*gorm.DB, func()) {
	t.Helper()
	mod := telemetryMigrationsModule(files)
	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	reg.Register(mod)
	declarations := []core.Declaration{{Name: mod.Name, AllResources: true}}
	reg.Supply(dbtest.ConfigReader(t, dbtx.DSN(path)), config.ModuleName)

	opened := make(chan *gorm.DB, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(t.Context(), core.Drive{
			Depth:         core.StageMigrate,
			Participants:  []string{sqlite.ModuleName},
			DeclaringOnly: declarations,
			Action: func(_ context.Context, r *core.Registry) error {
				database, err := core.Resolve[speeddb.Database](r)
				if err != nil {
					return err
				}
				opened <- database.DB()
				<-release
				return nil
			},
		})
	}()

	select {
	case handle := <-opened:
		var once sync.Once
		closePool := func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("%v", err)
				}
			})
		}
		t.Cleanup(closePool)
		return handle, closePool
	case err := <-finished:
		t.Fatalf("%v", err)
		return nil, nil
	}
}

type pragmaColumn struct {
	CID        int            `gorm:"column:cid"`
	Name       string         `gorm:"column:name"`
	Type       string         `gorm:"column:type"`
	NotNull    int            `gorm:"column:notnull"`
	Default    sql.NullString `gorm:"column:dflt_value"`
	PrimaryKey int            `gorm:"column:pk"`
}

func tableColumns(t *testing.T, handle *gorm.DB, table string) []pragmaColumn {
	t.Helper()
	var columns []pragmaColumn
	if err := handle.Raw("PRAGMA table_info(" + table + ")").Scan(&columns).Error; err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	return columns
}

func tableIndexColumns(t *testing.T, handle *gorm.DB, index string) []string {
	t.Helper()
	var rows []struct {
		Seqno int    `gorm:"column:seqno"`
		Name  string `gorm:"column:name"`
	}
	if err := handle.Raw(`PRAGMA index_info("` + index + `")`).Scan(&rows).Error; err != nil {
		t.Fatalf("PRAGMA index_info(%s): %v", index, err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		if row.Seqno != i {
			t.Fatalf("index %s column %d has seqno %d, want %d", index, i, row.Seqno, i)
		}
		out[i] = row.Name
	}
	return out
}

func tableForeignKeys(t *testing.T, handle *gorm.DB, table string) map[string]string {
	t.Helper()
	var rows []struct {
		Table string `gorm:"column:table"`
		From  string `gorm:"column:from"`
		To    string `gorm:"column:to"`
	}
	if err := handle.Raw("PRAGMA foreign_key_list(" + table + ")").Scan(&rows).Error; err != nil {
		t.Fatalf("PRAGMA foreign_key_list(%s): %v", table, err)
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.From] = row.Table + "." + row.To
	}
	return out
}

type columnConstraint struct {
	Name       string
	NotNull    bool
	Default    string
	PrimaryKey int
}

func checkColumnConstraints(t *testing.T, handle *gorm.DB, table string, want []columnConstraint) {
	t.Helper()
	columns := make(map[string]pragmaColumn)
	for _, column := range tableColumns(t, handle, table) {
		columns[column.Name] = column
	}
	for _, spec := range want {
		column, ok := columns[spec.Name]
		if !ok {
			t.Errorf("%s has no column %s", table, spec.Name)
			continue
		}
		if (column.NotNull == 1) != spec.NotNull {
			t.Errorf("%s.%s NOT NULL flag = %d, want notNull %v", table, spec.Name, column.NotNull, spec.NotNull)
		}
		wantDefault := sql.NullString{String: spec.Default, Valid: spec.Default != ""}
		if column.Default != wantDefault {
			t.Errorf("%s.%s default = %+v, want %+v", table, spec.Name, column.Default, wantDefault)
		}
		if column.PrimaryKey != spec.PrimaryKey {
			t.Errorf("%s.%s primary key position = %d, want %d", table, spec.Name, column.PrimaryKey, spec.PrimaryKey)
		}
	}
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

// TestMigrationTablesAndConstraints checks the telemetry tables, columns, constraints, indexes and defaults.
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
		"telemetry_agents",
		"telemetry_daily",
		"telemetry_daily_split",
		"telemetry_daily_tokens",
		"telemetry_daily_tools",
		"telemetry_drops",
		"telemetry_events",
		"telemetry_link_tokens",
		"telemetry_minutes",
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
			"id":              "INTEGER",
			"run_id":          "INTEGER",
			"session_id":      "INTEGER",
			"name":            "TEXT",
			"sequence":        "INTEGER",
			"at":              "DATETIME",
			"received_at":     "DATETIME",
			"attrs":           "TEXT",
			"agent_id":        "TEXT",
			"workflow_run_id": "TEXT",
			"attributed":      "TEXT",
			"link_id":         "INTEGER",
		},
		"telemetry_agents": {
			"run_id":          "INTEGER",
			"agent_id":        "TEXT",
			"parent_agent_id": "TEXT",
			"workflow_run_id": "TEXT",
		},
		"telemetry_link_tokens": {
			"link_id":    "INTEGER",
			"session_id": "INTEGER",
			"day":        "TEXT",
			"type":       "TEXT",
			"tokens":     "INTEGER",
			"requests":   "INTEGER",
		},
		"telemetry_daily_split": {
			"session_id": "INTEGER",
			"day":        "TEXT",
			"attributed": "TEXT",
			"type":       "TEXT",
			"tokens":     "INTEGER",
			"requests":   "INTEGER",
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
		"telemetry_minutes": {
			"session_id":            "INTEGER",
			"minute":                "INTEGER",
			"records":               "INTEGER",
			"requests":              "INTEGER",
			"errors":                "INTEGER",
			"tool_calls":            "INTEGER",
			"tool_failures":         "INTEGER",
			"compactions":           "INTEGER",
			"subagents":             "INTEGER",
			"input_tokens":          "INTEGER",
			"output_tokens":         "INTEGER",
			"cache_read_tokens":     "INTEGER",
			"cache_creation_tokens": "INTEGER",
			"active_seconds":        "REAL",
		},
		"telemetry_drops": {
			"day":     "TEXT",
			"reason":  "TEXT",
			"records": "INTEGER",
		},
		"telemetry_state": {
			"last_cleanup_at": "DATETIME",
			"last_retention":  "INTEGER",
			"cleaned_until":   "DATETIME",
			"ledger_seq":      "INTEGER",
		},
	}
	for table, want := range wantColumns {
		got := make(map[string]string, len(want))
		for _, column := range tableColumns(t, handle, table) {
			got[column.Name] = column.Type
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s columns = %v, want %v", table, got, want)
		}
	}

	wantOrder := map[string][]string{
		"telemetry_events": {
			"id", "run_id", "session_id", "name", "sequence", "at", "received_at", "attrs",
			"agent_id", "workflow_run_id", "attributed", "link_id",
		},
		"telemetry_agents": {
			"run_id", "agent_id", "parent_agent_id", "workflow_run_id",
		},
		"telemetry_link_tokens": {
			"link_id", "session_id", "day", "type", "tokens", "requests",
		},
		"telemetry_daily_split": {
			"session_id", "day", "attributed", "type", "tokens", "requests",
		},
		"telemetry_state": {
			"last_cleanup_at", "last_retention", "cleaned_until", "ledger_seq",
		},
		"telemetry_minutes": {
			"session_id", "minute", "records", "requests", "errors", "tool_calls", "tool_failures",
			"compactions", "subagents", "input_tokens", "output_tokens", "cache_read_tokens",
			"cache_creation_tokens", "active_seconds",
		},
	}
	for table, want := range wantOrder {
		got := make([]string, 0, len(want))
		for _, column := range tableColumns(t, handle, table) {
			got = append(got, column.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s column order = %v, want %v", table, got, want)
		}
	}

	checkColumnConstraints(t, handle, "telemetry_events", []columnConstraint{
		{Name: "agent_id", NotNull: true, Default: "''"},
		{Name: "workflow_run_id", NotNull: true, Default: "''"},
		{Name: "attributed", NotNull: true, Default: "''"},
		{Name: "link_id", NotNull: true, Default: "0"},
	})
	checkColumnConstraints(t, handle, "telemetry_agents", []columnConstraint{
		{Name: "run_id", NotNull: true, PrimaryKey: 1},
		{Name: "agent_id", NotNull: true, PrimaryKey: 2},
		{Name: "parent_agent_id", NotNull: true, Default: "''"},
		{Name: "workflow_run_id", NotNull: true, Default: "''"},
	})
	checkColumnConstraints(t, handle, "telemetry_link_tokens", []columnConstraint{
		{Name: "link_id", NotNull: true, PrimaryKey: 1},
		{Name: "session_id", NotNull: true, PrimaryKey: 2},
		{Name: "day", NotNull: true, PrimaryKey: 3},
		{Name: "type", NotNull: true, PrimaryKey: 4},
		{Name: "tokens", NotNull: true, Default: "0"},
		{Name: "requests", NotNull: true, Default: "0"},
	})
	checkColumnConstraints(t, handle, "telemetry_daily_split", []columnConstraint{
		{Name: "session_id", NotNull: true, PrimaryKey: 1},
		{Name: "day", NotNull: true, PrimaryKey: 2},
		{Name: "attributed", NotNull: true, PrimaryKey: 3},
		{Name: "type", NotNull: true, PrimaryKey: 4},
		{Name: "tokens", NotNull: true, Default: "0"},
		{Name: "requests", NotNull: true, Default: "0"},
	})
	checkColumnConstraints(t, handle, "telemetry_state", []columnConstraint{
		{Name: "last_cleanup_at", NotNull: true},
		{Name: "last_retention", NotNull: true},
		{Name: "cleaned_until"},
		{Name: "ledger_seq"},
	})
	checkColumnConstraints(t, handle, "telemetry_minutes", []columnConstraint{
		{Name: "session_id", NotNull: true, PrimaryKey: 1},
		{Name: "minute", NotNull: true, PrimaryKey: 2},
		{Name: "records", NotNull: true, Default: "0"},
		{Name: "requests", NotNull: true, Default: "0"},
		{Name: "errors", NotNull: true, Default: "0"},
		{Name: "tool_calls", NotNull: true, Default: "0"},
		{Name: "tool_failures", NotNull: true, Default: "0"},
		{Name: "compactions", NotNull: true, Default: "0"},
		{Name: "subagents", NotNull: true, Default: "0"},
		{Name: "input_tokens", NotNull: true, Default: "0"},
		{Name: "output_tokens", NotNull: true, Default: "0"},
		{Name: "cache_read_tokens", NotNull: true, Default: "0"},
		{Name: "cache_creation_tokens", NotNull: true, Default: "0"},
		{Name: "active_seconds", NotNull: true, Default: "0"},
	})

	wantForeignKeys := map[string]map[string]string{
		"telemetry_events":      {"run_id": "telemetry_runs.id"},
		"telemetry_points":      {"run_id": "telemetry_runs.id"},
		"telemetry_agents":      {"run_id": "telemetry_runs.id"},
		"telemetry_link_tokens": {},
		"telemetry_daily_split": {},
		"telemetry_state":       {},
		"telemetry_minutes":     {},
	}
	for table, want := range wantForeignKeys {
		if got := tableForeignKeys(t, handle, table); !reflect.DeepEqual(got, want) {
			t.Errorf("%s foreign keys = %v, want %v", table, got, want)
		}
	}

	var indexes []string
	if err := handle.Raw(
		`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name LIKE 'telemetry_%' AND name NOT LIKE 'sqlite_autoindex_%' ORDER BY name`,
	).Scan(&indexes).Error; err != nil {
		t.Fatalf("list telemetry indexes: %v", err)
	}
	wantIndexes := []string{
		"idx_telemetry_agents_agent_id",
		"idx_telemetry_agents_run_parent",
		"idx_telemetry_agents_workflow_run_id",
		"idx_telemetry_events_agent_id",
		"idx_telemetry_events_at",
		"idx_telemetry_events_name_agent_id_id",
		"idx_telemetry_events_name_attributed_link_id_id",
		"idx_telemetry_events_name_id",
		"idx_telemetry_events_name_workflow_run_id_id",
		"idx_telemetry_events_received_at",
		"idx_telemetry_events_run_agent_name_id",
		"idx_telemetry_events_session_at",
		"idx_telemetry_events_workflow_run_id",
		"idx_telemetry_minutes_minute",
		"idx_telemetry_points_at",
		"idx_telemetry_points_session_at",
		"idx_telemetry_runs_last_received_at",
		"idx_telemetry_runs_session_id",
		"idx_telemetry_state_single",
	}
	if !slices.Equal(indexes, wantIndexes) {
		t.Fatalf("telemetry indexes = %v, want %v", indexes, wantIndexes)
	}
	for index, want := range map[string][]string{
		"idx_telemetry_minutes_minute":                    {"minute"},
		"idx_telemetry_agents_agent_id":                   {"agent_id"},
		"idx_telemetry_agents_run_parent":                 {"run_id", "parent_agent_id"},
		"idx_telemetry_agents_workflow_run_id":            {"workflow_run_id"},
		"idx_telemetry_events_agent_id":                   {"agent_id"},
		"idx_telemetry_events_name_agent_id_id":           {"name", "agent_id", "id"},
		"idx_telemetry_events_name_attributed_link_id_id": {"name", "attributed", "link_id", "id"},
		"idx_telemetry_events_name_id":                    {"name", "id"},
		"idx_telemetry_events_name_workflow_run_id_id":    {"name", "workflow_run_id", "id"},
		"idx_telemetry_events_run_agent_name_id":          {"run_id", "agent_id", "name", "id"},
		"idx_telemetry_events_workflow_run_id":            {"workflow_run_id"},
	} {
		if got := tableIndexColumns(t, handle, index); !slices.Equal(got, want) {
			t.Errorf("index %s columns = %v, want %v", index, got, want)
		}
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
	var eventDefaults struct {
		AgentID       string `gorm:"column:agent_id"`
		WorkflowRunID string `gorm:"column:workflow_run_id"`
		Attributed    string `gorm:"column:attributed"`
		LinkID        int64  `gorm:"column:link_id"`
	}
	if err := handle.Raw(
		`SELECT agent_id, workflow_run_id, attributed, link_id FROM telemetry_events WHERE run_id = ? AND sequence = ?`,
		int64(run1), 1,
	).Scan(&eventDefaults).Error; err != nil {
		t.Fatalf("read event defaults: %v", err)
	}
	if eventDefaults.AgentID != "" || eventDefaults.WorkflowRunID != "" || eventDefaults.Attributed != "" || eventDefaults.LinkID != 0 {
		t.Errorf("event new column defaults = %+v, want empty strings and zero link ID", eventDefaults)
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
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(run2), 2, "api_request", 2, now, now, "{}", "a1", "wf_1", "link", 7,
	).Error; err != nil {
		t.Fatalf("insert attributed event: %v", err)
	}
	var storedEvent struct {
		AgentID       string `gorm:"column:agent_id"`
		WorkflowRunID string `gorm:"column:workflow_run_id"`
		Attributed    string `gorm:"column:attributed"`
		LinkID        int64  `gorm:"column:link_id"`
	}
	if err := handle.Raw(
		`SELECT agent_id, workflow_run_id, attributed, link_id FROM telemetry_events WHERE run_id = ? AND sequence = ?`,
		int64(run2), 2,
	).Scan(&storedEvent).Error; err != nil {
		t.Fatalf("read attributed event: %v", err)
	}
	if storedEvent.AgentID != "a1" || storedEvent.WorkflowRunID != "wf_1" ||
		storedEvent.Attributed != "link" || storedEvent.LinkID != 7 {
		t.Errorf("stored event new columns = %+v", storedEvent)
	}
	requireExecFail(t, handle,
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(run1)+1000, 1, "user_prompt", 2, now, now, "{}",
	)

	if err := handle.Exec(`INSERT INTO telemetry_agents (run_id, agent_id) VALUES (?, ?)`, int64(run1), "a1").Error; err != nil {
		t.Fatalf("insert agent: %v", err)
	}
	var agentDefaults struct {
		ParentAgentID string `gorm:"column:parent_agent_id"`
		WorkflowRunID string `gorm:"column:workflow_run_id"`
	}
	if err := handle.Raw(
		`SELECT parent_agent_id, workflow_run_id FROM telemetry_agents WHERE run_id = ? AND agent_id = ?`,
		int64(run1), "a1",
	).Scan(&agentDefaults).Error; err != nil {
		t.Fatalf("read agent defaults: %v", err)
	}
	if agentDefaults.ParentAgentID != "" || agentDefaults.WorkflowRunID != "" {
		t.Errorf("agent defaults = %+v, want empty parent and workflow", agentDefaults)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_agents (run_id, agent_id) VALUES (?, ?)`, int64(run1), "a1")
	if err := handle.Exec(`INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id) VALUES (?, ?, ?, ?)`, int64(run1), "a2", "a1", "wf_1").Error; err != nil {
		t.Fatalf("insert agent with refs: %v", err)
	}
	if err := handle.Exec(`INSERT INTO telemetry_agents (run_id, agent_id) VALUES (?, ?)`, int64(run2), "a1").Error; err != nil {
		t.Fatalf("insert same agent in another run: %v", err)
	}
	requireExecFail(t, handle, `INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id) VALUES (?, ?, ?, ?)`, int64(run1), "a2", "", "")

	run3 := insertRunRow(t, handle, 3, now)
	if err := handle.Exec(`INSERT INTO telemetry_agents (run_id, agent_id) VALUES (?, ?)`, int64(run3), "a1").Error; err != nil {
		t.Fatalf("insert agent for isolated run: %v", err)
	}
	requireExecFail(t, handle, `DELETE FROM telemetry_runs WHERE id = ?`, int64(run3))
	if err := handle.Exec(`DELETE FROM telemetry_agents WHERE run_id = ?`, int64(run3)).Error; err != nil {
		t.Fatalf("delete agent rows: %v", err)
	}
	if err := handle.Exec(`DELETE FROM telemetry_runs WHERE id = ?`, int64(run3)).Error; err != nil {
		t.Fatalf("delete run after agent rows: %v", err)
	}

	linkTokenInsert := `INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`
	if err := handle.Exec(linkTokenInsert, 7, 1, "2026-12-17", "input", 10, 2).Error; err != nil {
		t.Fatalf("insert link token: %v", err)
	}
	requireExecFail(t, handle, linkTokenInsert, 7, 1, "2026-12-17", "input", 20, 3)
	for _, row := range [][6]any{
		{8, 1, "2026-12-17", "input", 1, 1},
		{7, 2, "2026-12-17", "input", 1, 1},
		{7, 1, "2026-12-18", "input", 1, 1},
		{7, 1, "2026-12-17", "output", 1, 1},
	} {
		if err := handle.Exec(linkTokenInsert, row[0], row[1], row[2], row[3], row[4], row[5]).Error; err != nil {
			t.Fatalf("insert link token variation %v: %v", row, err)
		}
	}

	dailySplitInsert := `INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`
	if err := handle.Exec(dailySplitInsert, 1, "2026-12-17", "overhead", "input", 10, 2).Error; err != nil {
		t.Fatalf("insert daily split: %v", err)
	}
	requireExecFail(t, handle, dailySplitInsert, 1, "2026-12-17", "overhead", "input", 20, 3)
	for _, row := range [][6]any{
		{2, "2026-12-17", "overhead", "input", 1, 1},
		{1, "2026-12-18", "overhead", "input", 1, 1},
		{1, "2026-12-17", "link", "input", 1, 1},
		{1, "2026-12-17", "overhead", "output", 1, 1},
	} {
		if err := handle.Exec(dailySplitInsert, row[0], row[1], row[2], row[3], row[4], row[5]).Error; err != nil {
			t.Fatalf("insert daily split variation %v: %v", row, err)
		}
	}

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

	minuteInsert := `INSERT INTO telemetry_minutes (session_id, minute, records) VALUES (?, ?, ?)`
	nowMinute := now.Unix() / 60
	if err := handle.Exec(minuteInsert, 1, nowMinute, 1).Error; err != nil {
		t.Fatalf("insert minute: %v", err)
	}
	requireExecFail(t, handle, minuteInsert, 1, nowMinute, 2)
	for _, row := range [][3]any{{2, nowMinute, 1}, {1, nowMinute + 1, 1}} {
		if err := handle.Exec(minuteInsert, row[0], row[1], row[2]).Error; err != nil {
			t.Fatalf("insert minute variation %v: %v", row, err)
		}
	}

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
	if state.CleanedUntil != nil || state.LedgerSeq != nil {
		t.Errorf("loadState new columns = (%v, %v), want nil, nil", state.CleanedUntil, state.LedgerSeq)
	}
	cleanedUntil := now.Add(-30 * time.Minute)
	if err = handle.Exec(
		`UPDATE telemetry_state SET cleaned_until = ?, ledger_seq = ?`, cleanedUntil, 55,
	).Error; err != nil {
		t.Fatalf("update state new columns: %v", err)
	}
	state, found, err = loadState(handle)
	if err != nil || !found {
		t.Fatalf("loadState after update = (found %v, err %v), want true, nil", found, err)
	}
	if state.CleanedUntil == nil || !state.CleanedUntil.Equal(cleanedUntil) || state.LedgerSeq == nil || *state.LedgerSeq != 55 {
		t.Errorf("loadState new columns = (%v, %v), want %v and 55", state.CleanedUntil, state.LedgerSeq, cleanedUntil)
	}
}

// TestTablesRowRoundTrip checks the table row structs read and write the new tables and columns.
func TestTablesRowRoundTrip(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	run := insertRunRow(t, handle, 11, now)

	event := eventRow{
		RunID: run, SessionID: 11, Name: "api_request", Sequence: 1, At: now, ReceivedAt: now,
		Attrs: `{"input_tokens":10}`, AgentID: "a1", WorkflowRunID: "wf_1", Attributed: "link", LinkID: 7,
	}
	if err := handle.Create(&event).Error; err != nil {
		t.Fatalf("create event row: %v", err)
	}
	if event.ID == 0 {
		t.Fatal("created event row has no ID")
	}
	var gotEvent eventRow
	if err := handle.Where("id = ?", event.ID).Take(&gotEvent).Error; err != nil {
		t.Fatalf("read event row: %v", err)
	}
	if gotEvent.RunID != run || gotEvent.SessionID != 11 || gotEvent.Name != "api_request" ||
		gotEvent.Sequence != 1 || !gotEvent.At.Equal(now) || gotEvent.AgentID != "a1" ||
		gotEvent.WorkflowRunID != "wf_1" || gotEvent.Attributed != "link" || gotEvent.LinkID != 7 {
		t.Errorf("event row = %+v, want attributed api_request", gotEvent)
	}

	agent := agentRow{RunID: run, AgentID: "a1", ParentAgentID: "a0", WorkflowRunID: "wf_1"}
	if err := handle.Create(&agent).Error; err != nil {
		t.Fatalf("create agent row: %v", err)
	}
	var gotAgent agentRow
	if err := handle.Where("run_id = ? AND agent_id = ?", run, "a1").Take(&gotAgent).Error; err != nil {
		t.Fatalf("read agent row: %v", err)
	}
	if gotAgent != agent {
		t.Errorf("agent row = %+v, want %+v", gotAgent, agent)
	}

	linkToken := linkTokenRow{LinkID: 7, SessionID: 11, Day: "2026-12-18", Type: "input", Tokens: 120, Requests: 2}
	if err := handle.Create(&linkToken).Error; err != nil {
		t.Fatalf("create link token row: %v", err)
	}
	var gotLinkToken linkTokenRow
	if err := handle.Where("link_id = ? AND session_id = ? AND day = ? AND \"type\" = ?", 7, 11, "2026-12-18", "input").Take(&gotLinkToken).Error; err != nil {
		t.Fatalf("read link token row: %v", err)
	}
	if gotLinkToken != linkToken {
		t.Errorf("link token row = %+v, want %+v", gotLinkToken, linkToken)
	}

	dailySplit := dailySplitRow{SessionID: 11, Day: "2026-12-18", Attributed: "link", Type: "input", Tokens: 120, Requests: 2}
	if err := handle.Create(&dailySplit).Error; err != nil {
		t.Fatalf("create daily split row: %v", err)
	}
	var gotDailySplit dailySplitRow
	if err := handle.Where("session_id = ? AND day = ? AND attributed = ? AND \"type\" = ?", 11, "2026-12-18", "link", "input").Take(&gotDailySplit).Error; err != nil {
		t.Fatalf("read daily split row: %v", err)
	}
	if gotDailySplit != dailySplit {
		t.Errorf("daily split row = %+v, want %+v", gotDailySplit, dailySplit)
	}

	cleanedUntil := now.Add(-time.Hour)
	ledgerSeq := int64(42)
	state := stateRow{LastCleanupAt: now, LastRetention: 3600, CleanedUntil: &cleanedUntil, LedgerSeq: &ledgerSeq}
	if err := handle.Create(&state).Error; err != nil {
		t.Fatalf("create state row: %v", err)
	}
	loaded, found, err := loadState(handle)
	if err != nil || !found {
		t.Fatalf("loadState = (found %v, err %v), want true, nil", found, err)
	}
	if !loaded.LastCleanupAt.Equal(now) || loaded.LastRetention != 3600 ||
		loaded.CleanedUntil == nil || !loaded.CleanedUntil.Equal(cleanedUntil) ||
		loaded.LedgerSeq == nil || *loaded.LedgerSeq != 42 {
		t.Errorf("state row = %+v, want cleanup %v, retention 3600, cleaned %v, seq 42", loaded, now, cleanedUntil)
	}
	if err = handle.Exec(`UPDATE telemetry_state SET cleaned_until = NULL, ledger_seq = NULL`).Error; err != nil {
		t.Fatalf("clear state new columns: %v", err)
	}
	loaded, found, err = loadState(handle)
	if err != nil || !found {
		t.Fatalf("loadState after clear = (found %v, err %v), want true, nil", found, err)
	}
	if loaded.CleanedUntil != nil || loaded.LedgerSeq != nil {
		t.Errorf("cleared state new columns = (%v, %v), want nil, nil", loaded.CleanedUntil, loaded.LedgerSeq)
	}
}

// TestMigrationUpgradeFrom0001 checks upgrading a 0001 database keeps existing rows and applies later migrations.
func TestMigrationUpgradeFrom0001(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0001_telemetry.sql"))

	at := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	cleanupAt := at.Add(-time.Hour)
	var runID int64
	if err := old.Raw(
		`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
		41, at, at,
	).Scan(&runID).Error; err != nil {
		t.Fatalf("seed run: %v", err)
	}
	oldAttrs := `{"agent_id":"a_old","cache_creation_tokens":4,"cache_read_tokens":3,"input_tokens":10,"output_tokens":2,"parent_agent_id":"a_parent","workflow.run_id":"wf_old"}`
	if err := old.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		runID, 41, "api_request", 5, at, at, oldAttrs,
	).Error; err != nil {
		t.Fatalf("seed event: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		runID, 41, "claude_code.commit.count", at, at.Add(time.Minute), 2, "{}", attrsHash("{}"),
	).Error; err != nil {
		t.Fatalf("seed point: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO telemetry_daily (session_id, day, first_at, last_at, api_requests, commits) VALUES (?, ?, ?, ?, ?, ?)`,
		41, "2026-12-01", at, at, 3, 1,
	).Error; err != nil {
		t.Fatalf("seed daily: %v", err)
	}
	if err := old.Exec(`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens) VALUES (?, ?, ?, ?, ?)`, 41, "2026-12-01", "m", "input", 100).Error; err != nil {
		t.Fatalf("seed daily tokens: %v", err)
	}
	if err := old.Exec(`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms) VALUES (?, ?, ?, ?, ?, ?)`, 41, "2026-12-01", "Bash", 2, 1, 12.5).Error; err != nil {
		t.Fatalf("seed daily tools: %v", err)
	}
	if err := old.Exec(`INSERT INTO telemetry_sessions (session_id, last_received_at) VALUES (?, ?)`, 41, at).Error; err != nil {
		t.Fatalf("seed session: %v", err)
	}
	if err := old.Exec(`INSERT INTO telemetry_drops (day, reason, records) VALUES (?, ?, ?)`, "2026-12-01", "unregistered", 4).Error; err != nil {
		t.Fatalf("seed drop: %v", err)
	}
	if err := old.Exec(`INSERT INTO telemetry_state (last_cleanup_at, last_retention) VALUES (?, ?)`, cleanupAt, 7776000).Error; err != nil {
		t.Fatalf("seed state: %v", err)
	}
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))

	var applied []string
	if err := handle.Raw(
		`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, telemetryMigrationsModuleName,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql", "0004_backfill_tool_failures.sql", "0005_recompute_numeric_summaries.sql", "0006_recompute_affected_indexes.sql", "0007_normalize_request_counts.sql", "0008_replay_minutes.sql"}
	if !slices.Equal(applied, wantApplied) {
		t.Fatalf("applied migrations = %v, want %v", applied, wantApplied)
	}

	events := readEvents(t, handle)
	if len(events) != 1 || events[0].RunID != RunID(runID) || events[0].SessionID != 41 ||
		events[0].Name != "api_request" || events[0].Sequence != 5 || !events[0].At.Equal(at) ||
		events[0].Attrs != oldAttrs || events[0].AgentID != "" ||
		events[0].WorkflowRunID != "" || events[0].Attributed != "" || events[0].LinkID != 0 {
		t.Errorf("upgraded events = %+v, want preserved api_request with default attribution columns", events)
	}
	if agents := readAgentRows(t, handle); len(agents) != 0 {
		t.Errorf("upgraded telemetry_agents = %+v, want none", agents)
	}
	requireLinkTokenRows(t, handle, nil)
	requireDailySplitRows(t, handle, nil)
	var eventNew struct {
		AgentID       string `gorm:"column:agent_id"`
		WorkflowRunID string `gorm:"column:workflow_run_id"`
		Attributed    string `gorm:"column:attributed"`
		LinkID        int64  `gorm:"column:link_id"`
	}
	if err := handle.Raw(`SELECT agent_id, workflow_run_id, attributed, link_id FROM telemetry_events`).Scan(&eventNew).Error; err != nil {
		t.Fatalf("read upgraded event new columns: %v", err)
	}
	if eventNew.AgentID != "" || eventNew.WorkflowRunID != "" || eventNew.Attributed != "" || eventNew.LinkID != 0 {
		t.Errorf("upgraded event new columns = %+v, want defaults", eventNew)
	}

	points := readPoints(t, handle)
	if len(points) != 1 || points[0].RunID != RunID(runID) || points[0].SessionID != 41 ||
		points[0].Metric != "claude_code.commit.count" || !points[0].At.Equal(at.Add(time.Minute)) ||
		points[0].Value != 2 || points[0].Attrs != "{}" || points[0].AttrsHash != attrsHash("{}") {
		t.Errorf("upgraded points = %+v, want preserved commit point", points)
	}

	daily := readDaily(t, handle)
	if len(daily) != 1 || daily[0].SessionID != 41 || daily[0].Day != "2026-12-01" ||
		daily[0].APIRequests != 3 || daily[0].Commits != 1 || !daily[0].FirstAt.Equal(at) || !daily[0].LastAt.Equal(at) {
		t.Errorf("upgraded daily = %+v, want preserved daily summary", daily)
	}
	tokens := readTokens(t, handle)
	if len(tokens) != 1 || tokens[0].SessionID != 41 || tokens[0].Day != "2026-12-01" ||
		tokens[0].Model != "m" || tokens[0].Type != "input" || tokens[0].Tokens != 100 {
		t.Errorf("upgraded daily tokens = %+v, want preserved token row", tokens)
	}
	tools := readTools(t, handle)
	if len(tools) != 1 || tools[0].SessionID != 41 || tools[0].Day != "2026-12-01" ||
		tools[0].ToolName != "Bash" || tools[0].Calls != 2 || tools[0].Failures != 1 || tools[0].DurationMS != 12.5 {
		t.Errorf("upgraded daily tools = %+v, want preserved tool row", tools)
	}

	var sessions []telemetrySessionRow
	if err := handle.Table("telemetry_sessions").Find(&sessions).Error; err != nil {
		t.Fatalf("read upgraded sessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].SessionID != 41 || !sessions[0].LastReceivedAt.Equal(at) {
		t.Errorf("upgraded sessions = %+v, want preserved session", sessions)
	}
	var drops []dropRow
	if err := handle.Table("telemetry_drops").Find(&drops).Error; err != nil {
		t.Fatalf("read upgraded drops: %v", err)
	}
	if len(drops) != 1 || drops[0].Day != "2026-12-01" || drops[0].Reason != "unregistered" || drops[0].Records != 4 {
		t.Errorf("upgraded drops = %+v, want preserved drop row", drops)
	}

	state, found, err := loadState(handle)
	if err != nil || !found {
		t.Fatalf("upgraded loadState = (found %v, err %v), want true, nil", found, err)
	}
	if !state.LastCleanupAt.Equal(cleanupAt) || state.LastRetention != 7776000 {
		t.Errorf("upgraded state = %+v, want cleanup at %v and retention 7776000", state, cleanupAt)
	}
	if state.CleanedUntil != nil || state.LedgerSeq != nil {
		t.Errorf("upgraded state new columns = (%v, %v), want nil, nil", state.CleanedUntil, state.LedgerSeq)
	}

	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		runID, 41, "user_prompt", 6, at, at, "{}",
	).Error; err != nil {
		t.Fatalf("insert event after upgrade: %v", err)
	}
	var insertedNew struct {
		AgentID       string `gorm:"column:agent_id"`
		WorkflowRunID string `gorm:"column:workflow_run_id"`
		Attributed    string `gorm:"column:attributed"`
		LinkID        int64  `gorm:"column:link_id"`
	}
	if err := handle.Raw(
		`SELECT agent_id, workflow_run_id, attributed, link_id FROM telemetry_events WHERE sequence = ?`, 6,
	).Scan(&insertedNew).Error; err != nil {
		t.Fatalf("read post-upgrade event: %v", err)
	}
	if insertedNew.AgentID != "" || insertedNew.WorkflowRunID != "" || insertedNew.Attributed != "" || insertedNew.LinkID != 0 {
		t.Errorf("post-upgrade event defaults = %+v, want defaults", insertedNew)
	}
}

// TestMigrationUpgradeFrom0002 checks upgrading an attribution schema keeps rows and adds the recompute indexes.
func TestMigrationUpgradeFrom0002(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0002_agent_attribution.sql"))

	at := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	var runID int64
	if err := old.Raw(
		`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
		42, at, at,
	).Scan(&runID).Error; err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		runID, 42, "api_request", 1, at, at, `{"input_tokens":10}`, "a_old", "wf_old", "link", 7,
	).Error; err != nil {
		t.Fatalf("seed event: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id) VALUES (?, ?, ?, ?)`,
		runID, "a_child", "a_old", "wf_old",
	).Error; err != nil {
		t.Fatalf("seed agent: %v", err)
	}
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))

	var applied []string
	if err := handle.Raw(
		`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, telemetryMigrationsModuleName,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql", "0004_backfill_tool_failures.sql", "0005_recompute_numeric_summaries.sql", "0006_recompute_affected_indexes.sql", "0007_normalize_request_counts.sql", "0008_replay_minutes.sql"}
	if !slices.Equal(applied, wantApplied) {
		t.Fatalf("applied migrations = %v, want %v", applied, wantApplied)
	}
	for index, want := range map[string][]string{
		"idx_telemetry_agents_agent_id":        {"agent_id"},
		"idx_telemetry_agents_run_parent":      {"run_id", "parent_agent_id"},
		"idx_telemetry_agents_workflow_run_id": {"workflow_run_id"},
		"idx_telemetry_events_name_id":         {"name", "id"},
	} {
		if got := tableIndexColumns(t, handle, index); !slices.Equal(got, want) {
			t.Errorf("index %s columns = %v, want %v", index, got, want)
		}
	}

	events := readEvents(t, handle)
	if len(events) != 1 || events[0].RunID != RunID(runID) || events[0].AgentID != "a_old" ||
		events[0].WorkflowRunID != "wf_old" || events[0].Attributed != "link" || events[0].LinkID != 7 {
		t.Errorf("upgraded events = %+v, want preserved attributed api_request", events)
	}
	agents := readAgentRows(t, handle)
	if len(agents) != 1 || agents[0].RunID != RunID(runID) || agents[0].AgentID != "a_child" ||
		agents[0].ParentAgentID != "a_old" || agents[0].WorkflowRunID != "wf_old" {
		t.Errorf("upgraded telemetry_agents = %+v, want preserved agent", agents)
	}
}

type backfillDayKey struct {
	SessionID int64
	Day       string
}

type backfillToolKey struct {
	SessionID int64
	Day       string
	ToolName  string
}

func seedBackfillRun(t *testing.T, handle *gorm.DB, sid int64, at time.Time) int64 {
	t.Helper()
	var runID int64
	if err := handle.Raw(
		`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
		sid, normalizeTime(at), normalizeTime(at),
	).Scan(&runID).Error; err != nil {
		t.Fatalf("seed backfill run: %v", err)
	}
	return runID
}

func seedBackfillEvent(t *testing.T, handle *gorm.DB, runID, sid, seq int64, name string, at time.Time, attrs string) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		runID, sid, name, seq, normalizeTime(at), normalizeTime(at), attrs,
	).Error; err != nil {
		t.Fatalf("seed backfill event %s seq %d: %v", name, seq, err)
	}
}

func seedBackfillToolEvent(t *testing.T, handle *gorm.DB, runID, sid, seq int64, at time.Time, attrs string) {
	t.Helper()
	seedBackfillEvent(t, handle, runID, sid, seq, "tool_result", at, attrs)
}

func seedBackfillDaily(t *testing.T, handle *gorm.DB, sid int64, day string, firstAt, lastAt time.Time, calls, failures int64) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_daily (session_id, day, first_at, last_at, tool_calls, tool_failures) VALUES (?, ?, ?, ?, ?, ?)`,
		sid, day, normalizeTime(firstAt), normalizeTime(lastAt), calls, failures,
	).Error; err != nil {
		t.Fatalf("seed backfill daily %d/%s: %v", sid, day, err)
	}
}

func seedBackfillTool(t *testing.T, handle *gorm.DB, sid int64, day, toolName string, calls, failures int64) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures) VALUES (?, ?, ?, ?, ?)`,
		sid, day, toolName, calls, failures,
	).Error; err != nil {
		t.Fatalf("seed backfill tool %d/%s/%s: %v", sid, day, toolName, err)
	}
}

func backfillFailureMaps(t testing.TB, handle *gorm.DB) (map[backfillDayKey][2]int64, map[backfillToolKey][2]int64) {
	t.Helper()
	daily := make(map[backfillDayKey][2]int64)
	for _, row := range readDaily(t, handle) {
		daily[backfillDayKey{SessionID: int64(row.SessionID), Day: row.Day}] = [2]int64{row.ToolCalls, row.ToolFailures}
	}
	tools := make(map[backfillToolKey][2]int64)
	for _, row := range readTools(t, handle) {
		tools[backfillToolKey{SessionID: int64(row.SessionID), Day: row.Day, ToolName: row.ToolName}] = [2]int64{row.Calls, row.Failures}
	}
	return daily, tools
}

func assertBackfillRows(t testing.TB, handle *gorm.DB, wantDaily map[backfillDayKey][2]int64, wantTools map[backfillToolKey][2]int64) {
	t.Helper()
	gotDaily, gotTools := backfillFailureMaps(t, handle)
	if !reflect.DeepEqual(gotDaily, wantDaily) {
		t.Errorf("daily calls/failures = %v, want %v", gotDaily, wantDaily)
	}
	if !reflect.DeepEqual(gotTools, wantTools) {
		t.Errorf("tool calls/failures = %v, want %v", gotTools, wantTools)
	}
}

// TestMigrationUpgradeFrom0003BackfillsToolFailures checks upgrading a 0003
// database recomputes failures from retained raw tool_result events for days
// whose mapped calls match both daily and per-tool totals, while preserving
// overlapping, missing-raw, partially-cleaned and mismatched rows. Days whose
// per-tool totals match while the daily total differs, and days with a raw tool
// absent from the stored tool rows, are preserved without triggering the other
// mismatch guards.
func TestMigrationUpgradeFrom0003BackfillsToolFailures(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0003_recompute_indexes.sql"))

	// Session 1: day labels predate an ingest-time timezone change; only the
	// daily intervals map the raw events to the stored days. Existing failure
	// counts are wrong and must be replaced, not incremented.
	run1 := seedBackfillRun(t, old, 1, time.Date(2026, 12, 21, 11, 55, 0, 0, time.UTC))
	day1Start := time.Date(2026, 12, 21, 11, 55, 0, 0, time.UTC)
	seedBackfillDaily(t, old, 1, "2026-12-01", day1Start, day1Start.Add(10*time.Minute), 10, 99)
	seedBackfillTool(t, old, 1, "2026-12-01", "Read", 7, 7)
	seedBackfillTool(t, old, 1, "2026-12-01", "Bash", 2, 5)
	seedBackfillTool(t, old, 1, "2026-12-01", "", 1, 3)
	day1Events := []struct {
		at    time.Time
		attrs string
	}{
		{day1Start, `{"tool_name":"Read","success":"false"}`},
		{day1Start.Add(1 * time.Minute), `{"tool_name":"Read","success":"true"}`},
		{day1Start.Add(2 * time.Minute), `{"tool_name":"Read","success":false}`},
		{day1Start.Add(3 * time.Minute), `{"tool_name":"Read","success":"TRUE"}`},
		{day1Start.Add(4 * time.Minute), `{"tool_name":"Read","success":" false "}`},
		{day1Start.Add(5 * time.Minute), `{"tool_name":"Read","success":0}`},
		{day1Start.Add(6 * time.Minute), `{"tool_name":"Read"}`},
		{day1Start.Add(7 * time.Minute), `{"tool_name":"Bash","success":"yes"}`},
		{day1Start.Add(8 * time.Minute), `{"tool_name":"Bash","success":"false"}`},
		{day1Start.Add(10 * time.Minute), `{"success":"false"}`},
	}
	for i, ev := range day1Events {
		seedBackfillToolEvent(t, old, run1, 1, int64(i+1), ev.at, ev.attrs)
	}
	day2Start := day1Start.Add(15 * time.Minute)
	seedBackfillDaily(t, old, 1, "2026-12-02", day2Start, day2Start.Add(10*time.Minute), 2, 3)
	seedBackfillTool(t, old, 1, "2026-12-02", "Read", 2, 2)
	seedBackfillToolEvent(t, old, run1, 1, 11, day2Start, `{"tool_name":"Read","success":"false"}`)
	seedBackfillToolEvent(t, old, run1, 1, 12, day2Start.Add(10*time.Minute), `{"tool_name":"Read","success":true}`)

	// Session 2: overlapping daily intervals skip the whole session even though
	// each raw event lies in only one interval.
	run2 := seedBackfillRun(t, old, 2, time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC))
	seedBackfillDaily(t, old, 2, "2026-12-01", time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC), 1, 7)
	seedBackfillDaily(t, old, 2, "2026-12-02", time.Date(2026, 12, 20, 10, 20, 0, 0, time.UTC), time.Date(2026, 12, 20, 10, 40, 0, 0, time.UTC), 1, 8)
	seedBackfillTool(t, old, 2, "2026-12-01", "Read", 1, 5)
	seedBackfillTool(t, old, 2, "2026-12-02", "Read", 1, 6)
	seedBackfillToolEvent(t, old, run2, 2, 1, time.Date(2026, 12, 20, 10, 5, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)
	seedBackfillToolEvent(t, old, run2, 2, 2, time.Date(2026, 12, 20, 10, 35, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)

	// Session 3: one day has no raw events and the other has only part of its
	// raw events; both keep their stored counts.
	run3 := seedBackfillRun(t, old, 3, time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC))
	seedBackfillDaily(t, old, 3, "2026-12-01", time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 10, 10, 0, 0, time.UTC), 2, 4)
	seedBackfillDaily(t, old, 3, "2026-12-02", time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 11, 10, 0, 0, time.UTC), 2, 5)
	seedBackfillTool(t, old, 3, "2026-12-01", "Read", 2, 3)
	seedBackfillTool(t, old, 3, "2026-12-02", "Read", 2, 4)
	seedBackfillToolEvent(t, old, run3, 3, 1, time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)

	// Session 4: daily total matches raw calls, but per-tool calls mismatch
	// (missing calls and an extra tool row); both days keep their stored counts.
	run4 := seedBackfillRun(t, old, 4, time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC))
	seedBackfillDaily(t, old, 4, "2026-12-01", time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 14, 10, 0, 0, time.UTC), 2, 6)
	seedBackfillTool(t, old, 4, "2026-12-01", "Read", 2, 4)
	seedBackfillTool(t, old, 4, "2026-12-01", "Bash", 1, 2)
	seedBackfillToolEvent(t, old, run4, 4, 1, time.Date(2026, 12, 20, 14, 1, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)
	seedBackfillToolEvent(t, old, run4, 4, 2, time.Date(2026, 12, 20, 14, 2, 0, 0, time.UTC), `{"tool_name":"Bash","success":"false"}`)
	seedBackfillDaily(t, old, 4, "2026-12-02", time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 15, 10, 0, 0, time.UTC), 1, 9)
	seedBackfillTool(t, old, 4, "2026-12-02", "Read", 1, 1)
	seedBackfillTool(t, old, 4, "2026-12-02", "Bash", 1, 2)
	seedBackfillToolEvent(t, old, run4, 4, 3, time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)

	// Session 5: per-tool calls match raw events exactly, but the daily
	// tool_calls differs, so the day keeps its stored counts.
	run5 := seedBackfillRun(t, old, 5, time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC))
	seedBackfillDaily(t, old, 5, "2026-12-01", time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 16, 10, 0, 0, time.UTC), 3, 5)
	seedBackfillTool(t, old, 5, "2026-12-01", "Read", 2, 4)
	seedBackfillToolEvent(t, old, run5, 5, 1, time.Date(2026, 12, 20, 16, 1, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)
	seedBackfillToolEvent(t, old, run5, 5, 2, time.Date(2026, 12, 20, 16, 2, 0, 0, time.UTC), `{"tool_name":"Read","success":true}`)

	// Session 6: the daily total matches raw calls and every stored tool row
	// matches raw, but a raw tool (Bash) has no stored tool row, so the day
	// keeps its stored counts.
	run6 := seedBackfillRun(t, old, 6, time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC))
	seedBackfillDaily(t, old, 6, "2026-12-01", time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 17, 10, 0, 0, time.UTC), 3, 7)
	seedBackfillTool(t, old, 6, "2026-12-01", "Read", 2, 6)
	seedBackfillToolEvent(t, old, run6, 6, 1, time.Date(2026, 12, 20, 17, 1, 0, 0, time.UTC), `{"tool_name":"Read","success":"false"}`)
	seedBackfillToolEvent(t, old, run6, 6, 2, time.Date(2026, 12, 20, 17, 2, 0, 0, time.UTC), `{"tool_name":"Read","success":true}`)
	seedBackfillToolEvent(t, old, run6, 6, 3, time.Date(2026, 12, 20, 17, 3, 0, 0, time.UTC), `{"tool_name":"Bash","success":true}`)
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))
	var applied []string
	if err := handle.Raw(
		`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, telemetryMigrationsModuleName,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql", "0004_backfill_tool_failures.sql", "0005_recompute_numeric_summaries.sql", "0006_recompute_affected_indexes.sql", "0007_normalize_request_counts.sql", "0008_replay_minutes.sql"}
	if !slices.Equal(applied, wantApplied) {
		t.Fatalf("applied migrations = %v, want %v", applied, wantApplied)
	}

	wantDaily := map[backfillDayKey][2]int64{
		{SessionID: 1, Day: "2026-12-01"}: {10, 4},
		{SessionID: 1, Day: "2026-12-02"}: {2, 1},
		{SessionID: 2, Day: "2026-12-01"}: {1, 7},
		{SessionID: 2, Day: "2026-12-02"}: {1, 8},
		{SessionID: 3, Day: "2026-12-01"}: {2, 4},
		{SessionID: 3, Day: "2026-12-02"}: {2, 5},
		{SessionID: 4, Day: "2026-12-01"}: {2, 6},
		{SessionID: 4, Day: "2026-12-02"}: {1, 9},
		{SessionID: 5, Day: "2026-12-01"}: {3, 5},
		{SessionID: 6, Day: "2026-12-01"}: {3, 7},
	}
	wantTools := map[backfillToolKey][2]int64{
		{SessionID: 1, Day: "2026-12-01", ToolName: "Bash"}: {2, 1},
		{SessionID: 1, Day: "2026-12-01", ToolName: "Read"}: {7, 2},
		{SessionID: 1, Day: "2026-12-01", ToolName: ""}:     {1, 1},
		{SessionID: 1, Day: "2026-12-02", ToolName: "Read"}: {2, 1},
		{SessionID: 2, Day: "2026-12-01", ToolName: "Read"}: {1, 5},
		{SessionID: 2, Day: "2026-12-02", ToolName: "Read"}: {1, 6},
		{SessionID: 3, Day: "2026-12-01", ToolName: "Read"}: {2, 3},
		{SessionID: 3, Day: "2026-12-02", ToolName: "Read"}: {2, 4},
		{SessionID: 4, Day: "2026-12-01", ToolName: "Bash"}: {1, 2},
		{SessionID: 4, Day: "2026-12-01", ToolName: "Read"}: {2, 4},
		{SessionID: 4, Day: "2026-12-02", ToolName: "Bash"}: {1, 2},
		{SessionID: 4, Day: "2026-12-02", ToolName: "Read"}: {1, 1},
		{SessionID: 5, Day: "2026-12-01", ToolName: "Read"}: {2, 4},
		{SessionID: 6, Day: "2026-12-01", ToolName: "Read"}: {2, 6},
	}
	assertBackfillRows(t, handle, wantDaily, wantTools)

	if err := handle.Exec(loadMigrationFiles(t)["0004_backfill_tool_failures.sql"]).Error; err != nil {
		t.Fatalf("rerun backfill migration: %v", err)
	}
	assertBackfillRows(t, handle, wantDaily, wantTools)
}

// TestToolFailureBackfillMigrationBoundaries checks inclusive interval
// boundaries, events outside intervals, non-tool_result events, malformed JSON,
// non-string tool names and missing-success values, and verifies temporary
// tables do not remain.
func TestToolFailureBackfillMigrationBoundaries(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	run1 := seedBackfillRun(t, handle, 1, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC))
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	seedBackfillDaily(t, handle, 1, "2026-12-01", start, start.Add(2*time.Second), 2, 7)
	seedBackfillTool(t, handle, 1, "2026-12-01", "Read", 2, 7)
	seedBackfillToolEvent(t, handle, run1, 1, 1, start, `{"tool_name":"Read","success":"false"}`)
	seedBackfillEvent(t, handle, run1, 1, 2, "user_prompt", start.Add(time.Second), "{}")
	seedBackfillToolEvent(t, handle, run1, 1, 3, start.Add(2*time.Second), `{"tool_name":"Read","success":false}`)

	seedBackfillDaily(t, handle, 1, "2026-12-02", start.Add(1*time.Hour), start.Add(1*time.Hour+10*time.Minute), 1, 5)
	seedBackfillTool(t, handle, 1, "2026-12-02", "Read", 1, 4)
	seedBackfillToolEvent(t, handle, run1, 1, 4, start.Add(1*time.Hour+10*time.Minute+time.Second), `{"tool_name":"Read","success":"false"}`)

	seedBackfillDaily(t, handle, 1, "2026-12-03", start.Add(2*time.Hour), start.Add(2*time.Hour+10*time.Minute), 1, 9)
	seedBackfillTool(t, handle, 1, "2026-12-03", "", 1, 9)
	seedBackfillToolEvent(t, handle, run1, 1, 5, start.Add(2*time.Hour+5*time.Minute), "not-json")

	seedBackfillDaily(t, handle, 1, "2026-12-04", start.Add(3*time.Hour), start.Add(3*time.Hour+10*time.Minute), 1, 8)
	seedBackfillTool(t, handle, 1, "2026-12-04", "", 1, 8)
	seedBackfillToolEvent(t, handle, run1, 1, 6, start.Add(3*time.Hour+5*time.Minute), `{"tool_name":123,"success":"false"}`)

	run2 := seedBackfillRun(t, handle, 2, time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC))
	seedBackfillDaily(t, handle, 2, "2026-12-01", time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 14, 10, 0, 0, time.UTC), 1, 6)
	seedBackfillTool(t, handle, 2, "2026-12-01", "Read", 1, 6)
	seedBackfillToolEvent(t, handle, run2, 2, 1, time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC), `{"tool_name":"Read"}`)
	seedBackfillDaily(t, handle, 2, "2026-12-02", time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 15, 10, 0, 0, time.UTC), 0, 4)

	if err := handle.Exec(loadMigrationFiles(t)["0004_backfill_tool_failures.sql"]).Error; err != nil {
		t.Fatalf("run backfill migration: %v", err)
	}
	var tempTables int64
	if err := handle.Raw(
		`SELECT COUNT(*) FROM sqlite_temp_master WHERE type = 'table' AND name LIKE '_telemetry_tool_result_backfill%'`,
	).Scan(&tempTables).Error; err != nil {
		t.Fatalf("count temporary tables: %v", err)
	}
	if tempTables != 0 {
		t.Errorf("temporary backfill tables = %d, want 0", tempTables)
	}

	wantDaily := map[backfillDayKey][2]int64{
		{SessionID: 1, Day: "2026-12-01"}: {2, 2},
		{SessionID: 1, Day: "2026-12-02"}: {1, 5},
		{SessionID: 1, Day: "2026-12-03"}: {1, 0},
		{SessionID: 1, Day: "2026-12-04"}: {1, 1},
		{SessionID: 2, Day: "2026-12-01"}: {1, 0},
		{SessionID: 2, Day: "2026-12-02"}: {0, 4},
	}
	wantTools := map[backfillToolKey][2]int64{
		{SessionID: 1, Day: "2026-12-01", ToolName: "Read"}: {2, 2},
		{SessionID: 1, Day: "2026-12-02", ToolName: "Read"}: {1, 4},
		{SessionID: 1, Day: "2026-12-03", ToolName: ""}:     {1, 0},
		{SessionID: 1, Day: "2026-12-04", ToolName: ""}:     {1, 1},
		{SessionID: 2, Day: "2026-12-01", ToolName: "Read"}: {1, 0},
	}
	assertBackfillRows(t, handle, wantDaily, wantTools)
}

type numericSummaryValue struct {
	PromptLength         int64
	CompactionPreTokens  int64
	CompactionPostTokens int64
	SubagentDurationMS   float64
}

type numericToolValue struct {
	Calls      int64
	DurationMS float64
}

type numericDailySeed struct {
	SessionID          int64
	Day                string
	FirstAt            time.Time
	LastAt             time.Time
	Prompts            int64
	PromptLength       int64
	Compactions        int64
	CompactionPre      int64
	CompactionPost     int64
	Subagents          int64
	SubagentDurationMS float64
	ToolCalls          int64
}

func seedNumericDaily(t *testing.T, handle *gorm.DB, seed numericDailySeed) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_daily (
			session_id, day, first_at, last_at, prompts, prompt_length, compactions,
			compaction_pre_tokens, compaction_post_tokens, subagents, subagent_duration_ms,
			tool_calls, tool_failures
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		seed.SessionID, seed.Day, normalizeTime(seed.FirstAt), normalizeTime(seed.LastAt),
		seed.Prompts, seed.PromptLength, seed.Compactions, seed.CompactionPre, seed.CompactionPost,
		seed.Subagents, seed.SubagentDurationMS, seed.ToolCalls,
	).Error; err != nil {
		t.Fatalf("seed numeric daily %d/%s: %v", seed.SessionID, seed.Day, err)
	}
}

func seedNumericTool(t *testing.T, handle *gorm.DB, sid int64, day, toolName string, calls int64, durationMS float64) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms)
		 VALUES (?, ?, ?, ?, 0, ?)`,
		sid, day, toolName, calls, durationMS,
	).Error; err != nil {
		t.Fatalf("seed numeric tool %d/%s/%s: %v", sid, day, toolName, err)
	}
}

func numericSummaryMaps(t testing.TB, handle *gorm.DB) (map[backfillDayKey]numericSummaryValue, map[backfillToolKey]numericToolValue) {
	t.Helper()
	var dailyRows []struct {
		SessionID            int64   `gorm:"column:session_id"`
		Day                  string  `gorm:"column:day"`
		PromptLength         int64   `gorm:"column:prompt_length"`
		CompactionPreTokens  int64   `gorm:"column:compaction_pre_tokens"`
		CompactionPostTokens int64   `gorm:"column:compaction_post_tokens"`
		SubagentDurationMS   float64 `gorm:"column:subagent_duration_ms"`
	}
	if err := handle.Raw(
		`SELECT session_id, day, prompt_length, compaction_pre_tokens,
			compaction_post_tokens, subagent_duration_ms
		 FROM telemetry_daily ORDER BY session_id, day`,
	).Scan(&dailyRows).Error; err != nil {
		t.Fatalf("read numeric daily summaries: %v", err)
	}
	daily := make(map[backfillDayKey]numericSummaryValue, len(dailyRows))
	for _, row := range dailyRows {
		daily[backfillDayKey{SessionID: row.SessionID, Day: row.Day}] = numericSummaryValue{
			PromptLength:         row.PromptLength,
			CompactionPreTokens:  row.CompactionPreTokens,
			CompactionPostTokens: row.CompactionPostTokens,
			SubagentDurationMS:   row.SubagentDurationMS,
		}
	}
	var toolRows []struct {
		SessionID  int64   `gorm:"column:session_id"`
		Day        string  `gorm:"column:day"`
		ToolName   string  `gorm:"column:tool_name"`
		Calls      int64   `gorm:"column:calls"`
		DurationMS float64 `gorm:"column:duration_ms"`
	}
	if err := handle.Raw(
		`SELECT session_id, day, tool_name, calls, duration_ms
		 FROM telemetry_daily_tools ORDER BY session_id, day, tool_name`,
	).Scan(&toolRows).Error; err != nil {
		t.Fatalf("read numeric tool summaries: %v", err)
	}
	tools := make(map[backfillToolKey]numericToolValue, len(toolRows))
	for _, row := range toolRows {
		tools[backfillToolKey{SessionID: row.SessionID, Day: row.Day, ToolName: row.ToolName}] = numericToolValue{
			Calls:      row.Calls,
			DurationMS: row.DurationMS,
		}
	}
	return daily, tools
}

func assertNumericSummaries(t testing.TB, handle *gorm.DB, wantDaily map[backfillDayKey]numericSummaryValue, wantTools map[backfillToolKey]numericToolValue) {
	t.Helper()
	gotDaily, gotTools := numericSummaryMaps(t, handle)
	if !reflect.DeepEqual(gotDaily, wantDaily) {
		t.Errorf("numeric daily summaries = %v, want %v", gotDaily, wantDaily)
	}
	if !reflect.DeepEqual(gotTools, wantTools) {
		t.Errorf("numeric tool summaries = %v, want %v", gotTools, wantTools)
	}
}

type rawEventSnapshot struct {
	ID         int64  `gorm:"column:id"`
	RunID      int64  `gorm:"column:run_id"`
	SessionID  int64  `gorm:"column:session_id"`
	Name       string `gorm:"column:name"`
	Sequence   int64  `gorm:"column:sequence"`
	At         string `gorm:"column:at"`
	ReceivedAt string `gorm:"column:received_at"`
	Attrs      string `gorm:"column:attrs"`
}

func rawEventsSnapshot(t testing.TB, handle *gorm.DB) []rawEventSnapshot {
	t.Helper()
	rows := make([]rawEventSnapshot, 0)
	if err := handle.Raw(
		`SELECT id, run_id, session_id, name, sequence,
			CAST(at AS TEXT) AS at, CAST(received_at AS TEXT) AS received_at, attrs
		 FROM telemetry_events ORDER BY id`,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("snapshot raw events: %v", err)
	}
	return rows
}

type numericDailyNonTargetRow struct {
	SessionID           int64   `gorm:"column:session_id"`
	Day                 string  `gorm:"column:day"`
	FirstAt             string  `gorm:"column:first_at"`
	LastAt              string  `gorm:"column:last_at"`
	Starts              int64   `gorm:"column:starts"`
	ActiveUserSeconds   float64 `gorm:"column:active_user_seconds"`
	ActiveCLISeconds    float64 `gorm:"column:active_cli_seconds"`
	APIRequests         int64   `gorm:"column:api_requests"`
	APIErrors           int64   `gorm:"column:api_errors"`
	APIRefusals         int64   `gorm:"column:api_refusals"`
	APIRetriesExhausted int64   `gorm:"column:api_retries_exhausted"`
	ToolCalls           int64   `gorm:"column:tool_calls"`
	ToolFailures        int64   `gorm:"column:tool_failures"`
	PermissionAccepts   int64   `gorm:"column:permission_accepts"`
	PermissionRejects   int64   `gorm:"column:permission_rejects"`
	LinesAdded          int64   `gorm:"column:lines_added"`
	LinesRemoved        int64   `gorm:"column:lines_removed"`
	Commits             int64   `gorm:"column:commits"`
	PullRequests        int64   `gorm:"column:pull_requests"`
	Compactions         int64   `gorm:"column:compactions"`
	Subagents           int64   `gorm:"column:subagents"`
	Prompts             int64   `gorm:"column:prompts"`
}

type numericToolNonTargetRow struct {
	SessionID int64  `gorm:"column:session_id"`
	Day       string `gorm:"column:day"`
	ToolName  string `gorm:"column:tool_name"`
	Calls     int64  `gorm:"column:calls"`
	Failures  int64  `gorm:"column:failures"`
}

type numericMigrationSnapshots struct {
	Daily       []numericDailyNonTargetRow
	Tools       []numericToolNonTargetRow
	LinkTokens  []linkTokenRow
	DailySplit  []dailySplitRow
	DailyTokens []dailyTokenRow
}

func snapshotNumericMigration(t testing.TB, handle *gorm.DB) numericMigrationSnapshots {
	t.Helper()
	var out numericMigrationSnapshots
	if err := handle.Raw(
		`SELECT session_id, day, CAST(first_at AS TEXT) AS first_at, CAST(last_at AS TEXT) AS last_at,
			starts, active_user_seconds, active_cli_seconds, api_requests, api_errors, api_refusals,
			api_retries_exhausted, tool_calls, tool_failures, permission_accepts, permission_rejects,
			lines_added, lines_removed, commits, pull_requests, compactions, subagents, prompts
		 FROM telemetry_daily ORDER BY session_id, day`,
	).Scan(&out.Daily).Error; err != nil {
		t.Fatalf("snapshot numeric daily non-target columns: %v", err)
	}
	if err := handle.Raw(
		`SELECT session_id, day, tool_name, calls, failures
		 FROM telemetry_daily_tools ORDER BY session_id, day, tool_name`,
	).Scan(&out.Tools).Error; err != nil {
		t.Fatalf("snapshot numeric tool non-target columns: %v", err)
	}
	out.LinkTokens = sortedLinkTokenRows(readLinkTokenRows(t, handle))
	out.DailySplit = sortedDailySplitRows(readDailySplitRows(t, handle))
	out.DailyTokens = readTokens(t, handle)
	return out
}

func assertNumericMigrationSnapshots(t testing.TB, handle *gorm.DB, want numericMigrationSnapshots) {
	t.Helper()
	got := snapshotNumericMigration(t, handle)
	if !reflect.DeepEqual(got.Daily, want.Daily) {
		t.Errorf("daily non-target columns changed:\n got %+v\nwant %+v", got.Daily, want.Daily)
	}
	if !reflect.DeepEqual(got.Tools, want.Tools) {
		t.Errorf("tool non-target columns changed:\n got %+v\nwant %+v", got.Tools, want.Tools)
	}
	if !reflect.DeepEqual(got.LinkTokens, want.LinkTokens) {
		t.Errorf("link token rows changed:\n got %+v\nwant %+v", got.LinkTokens, want.LinkTokens)
	}
	if !reflect.DeepEqual(got.DailySplit, want.DailySplit) {
		t.Errorf("daily split rows changed:\n got %+v\nwant %+v", got.DailySplit, want.DailySplit)
	}
	if !reflect.DeepEqual(got.DailyTokens, want.DailyTokens) {
		t.Errorf("daily token rows changed:\n got %+v\nwant %+v", got.DailyTokens, want.DailyTokens)
	}
}

func seedRawEventWithTimeText(t *testing.T, handle *gorm.DB, runID, sid, seq int64, name, atText, attrs string) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		runID, sid, name, seq, atText, atText, attrs,
	).Error; err != nil {
		t.Fatalf("seed raw event with time text %s: %v", atText, err)
	}
}

// TestMigrationUpgradeFrom0004RecomputesNumericSummaries checks upgrading a
// 0004 database recomputes only the guarded core numeric summaries from
// retained raw events, maps days by inclusive daily intervals, rounds integer
// attributes half away from zero, preserves skipped or mismatched rows and
// leaves raw events untouched.
func TestMigrationUpgradeFrom0004RecomputesNumericSummaries(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0004_backfill_tool_failures.sql"))

	// Session 1: eligible day whose label predates an ingest-time timezone
	// change. Stored summaries are wrong and must be replaced, not incremented.
	base1 := time.Date(2026, 12, 21, 11, 55, 0, 0, time.UTC)
	run1 := seedBackfillRun(t, old, 1, base1)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 1, Day: "2026-12-01", FirstAt: base1, LastAt: base1.Add(10 * time.Minute),
		Prompts: 14, PromptLength: 999, Compactions: 4, CompactionPre: 777, CompactionPost: 888,
		Subagents: 3, SubagentDurationMS: 999.5, ToolCalls: 6,
	})
	seedNumericTool(t, old, 1, "2026-12-01", "Read", 3, 999)
	seedNumericTool(t, old, 1, "2026-12-01", "Bash", 2, 999)
	seedNumericTool(t, old, 1, "2026-12-01", "", 1, 999)
	session1Events := []struct {
		name  string
		at    time.Time
		attrs string
	}{
		{"user_prompt", base1, `{"prompt_length":"123"}`},
		{"user_prompt", base1.Add(1 * time.Minute), `{"prompt_length":100}`},
		{"user_prompt", base1.Add(2 * time.Minute), `{"prompt_length":"12.5"}`},
		{"user_prompt", base1.Add(3 * time.Minute), `{"prompt_length":"-12.5"}`},
		{"user_prompt", base1.Add(4 * time.Minute), `{"prompt_length":"1.25e2"}`},
		{"user_prompt", base1.Add(5 * time.Minute), `{"prompt_length":"0"}`},
		{"user_prompt", base1.Add(6 * time.Minute), `{}`},
		{"user_prompt", base1.Add(6*time.Minute + 30*time.Second), `{"prompt_length":"abc"}`},
		{"user_prompt", base1.Add(7 * time.Minute), `{"prompt_length":""}`},
		{"user_prompt", base1.Add(7*time.Minute + 30*time.Second), `{"prompt_length":true}`},
		{"user_prompt", base1.Add(8 * time.Minute), `{"prompt_length":"NaN"}`},
		{"user_prompt", base1.Add(8*time.Minute + 30*time.Second), `{"prompt_length":"Infinity"}`},
		{"user_prompt", base1.Add(9 * time.Minute), `{"prompt_length":" 123 "}`},
		{"user_prompt", base1.Add(10 * time.Minute), `{"prompt_length":"1e400"}`},
		{"user_prompt", base1.Add(-1 * time.Second), `{"prompt_length":10000}`},
		{"user_prompt", base1.Add(10*time.Minute + time.Second), `{"prompt_length":10000}`},
		{"compaction", base1.Add(2 * time.Minute), `{"pre_tokens":"1000","post_tokens":"200"}`},
		{"compaction", base1.Add(5 * time.Minute), `{"pre_tokens":300,"post_tokens":"50"}`},
		{"compaction", base1.Add(7 * time.Minute), `{"pre_tokens":"12.5","post_tokens":"-12.5"}`},
		{"compaction", base1.Add(9*time.Minute + 30*time.Second), `{"pre_tokens":true,"post_tokens":"NaN"}`},
		{"subagent_completed", base1.Add(3 * time.Minute), `{"duration_ms":"5000.5"}`},
		{"subagent_completed", base1.Add(6 * time.Minute), `{"duration_ms":100}`},
		{"subagent_completed", base1.Add(8 * time.Minute), `{"duration_ms":"Infinity"}`},
		{"tool_result", base1.Add(1 * time.Minute), `{"tool_name":"Read","duration_ms":"12.5","success":true}`},
		{"tool_result", base1.Add(2 * time.Minute), `{"tool_name":"Read","duration_ms":7.5,"success":true}`},
		{"tool_result", base1.Add(3 * time.Minute), `{"tool_name":"Read","duration_ms":"abc","success":true}`},
		{"tool_result", base1.Add(4 * time.Minute), `{"tool_name":"Bash","duration_ms":"123","success":true}`},
		{"tool_result", base1.Add(5 * time.Minute), `{"tool_name":"Bash","duration_ms":"0.5","success":true}`},
		{"tool_result", base1.Add(6 * time.Minute), `{"duration_ms":"5","success":true}`},
	}
	for i, ev := range session1Events {
		seedBackfillEvent(t, old, run1, 1, int64(i+1), ev.name, ev.at, ev.attrs)
	}
	seedBackfillEvent(t, old, run1, 1, int64(len(session1Events)+1), "api_request", base1.Add(9*time.Minute),
		`{"model":"sentinel","input_tokens":11,"output_tokens":22,"cache_read_tokens":33,"cache_creation_tokens":44}`)

	// Session 2: overlapping intervals skip the whole session.
	base2 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	run2 := seedBackfillRun(t, old, 2, base2)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 2, Day: "2026-12-01", FirstAt: base2, LastAt: base2.Add(30 * time.Minute),
		Prompts: 1, PromptLength: 111, Compactions: 1, CompactionPre: 111, CompactionPost: 111,
		Subagents: 1, SubagentDurationMS: 111.5, ToolCalls: 1,
	})
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 2, Day: "2026-12-02", FirstAt: base2.Add(20 * time.Minute), LastAt: base2.Add(40 * time.Minute),
		Prompts: 1, PromptLength: 222, Compactions: 1, CompactionPre: 222, CompactionPost: 222,
		Subagents: 1, SubagentDurationMS: 222.5, ToolCalls: 1,
	})
	seedNumericTool(t, old, 2, "2026-12-01", "Read", 1, 111.1)
	seedNumericTool(t, old, 2, "2026-12-02", "Read", 1, 222.2)
	session2Events := []struct {
		at     time.Time
		events []struct {
			name  string
			attrs string
		}
	}{
		{base2.Add(5 * time.Minute), []struct {
			name  string
			attrs string
		}{
			{"user_prompt", `{"prompt_length":"10"}`},
			{"compaction", `{"pre_tokens":"10","post_tokens":"10"}`},
			{"subagent_completed", `{"duration_ms":"10"}`},
			{"tool_result", `{"tool_name":"Read","duration_ms":"10"}`},
		}},
		{base2.Add(35 * time.Minute), []struct {
			name  string
			attrs string
		}{
			{"user_prompt", `{"prompt_length":"20"}`},
			{"compaction", `{"pre_tokens":"20","post_tokens":"20"}`},
			{"subagent_completed", `{"duration_ms":"20"}`},
			{"tool_result", `{"tool_name":"Read","duration_ms":"20"}`},
		}},
	}
	seq := int64(0)
	for _, group := range session2Events {
		for _, ev := range group.events {
			seq++
			seedBackfillEvent(t, old, run2, 2, seq, ev.name, group.at, ev.attrs)
		}
	}

	// Session 3: prompt count mismatch preserves prompt_length while matching
	// compaction and subagent summaries are still recomputed.
	base3 := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	run3 := seedBackfillRun(t, old, 3, base3)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 3, Day: "2026-12-01", FirstAt: base3, LastAt: base3.Add(10 * time.Minute),
		Prompts: 5, PromptLength: 111, Compactions: 1, CompactionPre: 222, CompactionPost: 333,
		Subagents: 1, SubagentDurationMS: 444.5,
	})
	seedBackfillEvent(t, old, run3, 3, 1, "user_prompt", base3.Add(time.Minute), `{"prompt_length":"10"}`)
	seedBackfillEvent(t, old, run3, 3, 2, "user_prompt", base3.Add(2*time.Minute), `{"prompt_length":"20"}`)
	seedBackfillEvent(t, old, run3, 3, 3, "compaction", base3.Add(3*time.Minute), `{"pre_tokens":"100","post_tokens":"200"}`)
	seedBackfillEvent(t, old, run3, 3, 4, "subagent_completed", base3.Add(4*time.Minute), `{"duration_ms":"300.5"}`)

	// Session 4: compaction count mismatch preserves both compaction token
	// columns while prompt and subagent summaries are recomputed.
	base4 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	run4 := seedBackfillRun(t, old, 4, base4)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 4, Day: "2026-12-01", FirstAt: base4, LastAt: base4.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 111, Compactions: 2, CompactionPre: 222, CompactionPost: 333,
		Subagents: 1, SubagentDurationMS: 444.5,
	})
	seedBackfillEvent(t, old, run4, 4, 1, "user_prompt", base4.Add(time.Minute), `{"prompt_length":"77"}`)
	seedBackfillEvent(t, old, run4, 4, 2, "compaction", base4.Add(2*time.Minute), `{"pre_tokens":"1000","post_tokens":"500"}`)
	seedBackfillEvent(t, old, run4, 4, 3, "subagent_completed", base4.Add(3*time.Minute), `{"duration_ms":"50"}`)

	// Session 5: subagent count mismatch preserves subagent_duration_ms while
	// prompt and compaction summaries are recomputed.
	base5 := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	run5 := seedBackfillRun(t, old, 5, base5)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 5, Day: "2026-12-01", FirstAt: base5, LastAt: base5.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 111, Compactions: 1, CompactionPre: 222, CompactionPost: 333,
		Subagents: 2, SubagentDurationMS: 444.5,
	})
	seedBackfillEvent(t, old, run5, 5, 1, "user_prompt", base5.Add(time.Minute), `{"prompt_length":"55"}`)
	seedBackfillEvent(t, old, run5, 5, 2, "compaction", base5.Add(2*time.Minute), `{"pre_tokens":"10","post_tokens":"20"}`)
	seedBackfillEvent(t, old, run5, 5, 3, "subagent_completed", base5.Add(3*time.Minute), `{"duration_ms":"60"}`)

	// Session 6: tool guards reject a per-tool mismatch, a daily mismatch, a
	// stored nonzero tool row absent from raw events, and a raw tool group
	// absent from stored rows. Each day keeps all stored tool durations.
	base6 := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	run6 := seedBackfillRun(t, old, 6, base6)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-01", FirstAt: base6, LastAt: base6.Add(10 * time.Minute), ToolCalls: 2,
	})
	seedNumericTool(t, old, 6, "2026-12-01", "Read", 2, 111.1)
	seedBackfillEvent(t, old, run6, 6, 1, "tool_result", base6.Add(time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 2, "tool_result", base6.Add(2*time.Minute), `{"tool_name":"Bash","duration_ms":"20"}`)

	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-02", FirstAt: base6.Add(20 * time.Minute), LastAt: base6.Add(30 * time.Minute), ToolCalls: 3,
	})
	seedNumericTool(t, old, 6, "2026-12-02", "Read", 2, 222.2)
	seedBackfillEvent(t, old, run6, 6, 3, "tool_result", base6.Add(21*time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 4, "tool_result", base6.Add(22*time.Minute), `{"tool_name":"Read","duration_ms":"20"}`)

	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-03", FirstAt: base6.Add(40 * time.Minute), LastAt: base6.Add(50 * time.Minute), ToolCalls: 2,
	})
	seedNumericTool(t, old, 6, "2026-12-03", "Read", 2, 333.3)
	seedNumericTool(t, old, 6, "2026-12-03", "Bash", 1, 333.3)
	seedBackfillEvent(t, old, run6, 6, 5, "tool_result", base6.Add(41*time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 6, "tool_result", base6.Add(42*time.Minute), `{"tool_name":"Read","duration_ms":"20"}`)

	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-04", FirstAt: base6.Add(60 * time.Minute), LastAt: base6.Add(70 * time.Minute), ToolCalls: 3,
	})
	seedNumericTool(t, old, 6, "2026-12-04", "Read", 2, 444.4)
	seedBackfillEvent(t, old, run6, 6, 7, "tool_result", base6.Add(61*time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 8, "tool_result", base6.Add(62*time.Minute), `{"tool_name":"Read","duration_ms":"20"}`)
	seedBackfillEvent(t, old, run6, 6, 9, "tool_result", base6.Add(63*time.Minute), `{"tool_name":"Bash","duration_ms":"30"}`)

	// Day 5: tool names and daily totals match; only per-tool counts differ,
	// so both count guards reject the day and keep every stored duration.
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-05", FirstAt: base6.Add(80 * time.Minute), LastAt: base6.Add(90 * time.Minute), ToolCalls: 3,
	})
	seedNumericTool(t, old, 6, "2026-12-05", "Read", 1, 555.5)
	seedNumericTool(t, old, 6, "2026-12-05", "Bash", 2, 666.6)
	seedBackfillEvent(t, old, run6, 6, 10, "tool_result", base6.Add(81*time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 11, "tool_result", base6.Add(82*time.Minute), `{"tool_name":"Read","duration_ms":"20"}`)
	seedBackfillEvent(t, old, run6, 6, 12, "tool_result", base6.Add(83*time.Minute), `{"tool_name":"Bash","duration_ms":"30"}`)

	// Day 6: tool names and daily totals match, but a stored zero-call row for
	// a raw tool violates only the raw-to-stored call-count guard while the
	// stored-to-raw guard ignores zero-call rows. All durations stay unchanged.
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-06", FirstAt: base6.Add(100 * time.Minute), LastAt: base6.Add(110 * time.Minute), ToolCalls: 3,
	})
	seedNumericTool(t, old, 6, "2026-12-06", "Read", 2, 777.7)
	seedNumericTool(t, old, 6, "2026-12-06", "Bash", 0, 888.8)
	seedBackfillEvent(t, old, run6, 6, 13, "tool_result", base6.Add(101*time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 14, "tool_result", base6.Add(102*time.Minute), `{"tool_name":"Read","duration_ms":"20"}`)
	seedBackfillEvent(t, old, run6, 6, 15, "tool_result", base6.Add(103*time.Minute), `{"tool_name":"Bash","duration_ms":"30"}`)

	// Day 7: daily and raw per-tool totals match, and a stored zero-call Bash
	// row has no raw events. Only the stored-to-raw guard ignores zero-call
	// rows, so the matching Read duration is recomputed while Bash keeps its
	// stored duration.
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 6, Day: "2026-12-07", FirstAt: base6.Add(120 * time.Minute), LastAt: base6.Add(130 * time.Minute), ToolCalls: 2,
	})
	seedNumericTool(t, old, 6, "2026-12-07", "Read", 2, 1111.1)
	seedNumericTool(t, old, 6, "2026-12-07", "Bash", 0, 2222.2)
	seedBackfillEvent(t, old, run6, 6, 16, "tool_result", base6.Add(121*time.Minute), `{"tool_name":"Read","duration_ms":"10"}`)
	seedBackfillEvent(t, old, run6, 6, 17, "tool_result", base6.Add(122*time.Minute), `{"tool_name":"Read","duration_ms":"20"}`)

	// Session 7: missing raw events and partially deleted raw events keep the
	// stored summaries because counts no longer match.
	base7 := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
	run7 := seedBackfillRun(t, old, 7, base7)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 7, Day: "2026-12-01", FirstAt: base7, LastAt: base7.Add(10 * time.Minute),
		Prompts: 2, PromptLength: 111, Compactions: 1, CompactionPre: 222, CompactionPost: 333,
		Subagents: 1, SubagentDurationMS: 444.5, ToolCalls: 2,
	})
	seedNumericTool(t, old, 7, "2026-12-01", "Read", 2, 555.5)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 7, Day: "2026-12-02", FirstAt: base7.Add(20 * time.Minute), LastAt: base7.Add(30 * time.Minute),
		Prompts: 3, PromptLength: 666, Compactions: 2, CompactionPre: 777, CompactionPost: 888,
		Subagents: 2, SubagentDurationMS: 999.5, ToolCalls: 2,
	})
	seedNumericTool(t, old, 7, "2026-12-02", "Read", 2, 123.4)
	seedBackfillEvent(t, old, run7, 7, 1, "user_prompt", base7.Add(21*time.Minute), `{"prompt_length":"10"}`)
	seedBackfillEvent(t, old, run7, 7, 2, "user_prompt", base7.Add(22*time.Minute), `{"prompt_length":"20"}`)
	seedBackfillEvent(t, old, run7, 7, 3, "compaction", base7.Add(23*time.Minute), `{"pre_tokens":"10","post_tokens":"20"}`)
	seedBackfillEvent(t, old, run7, 7, 4, "subagent_completed", base7.Add(24*time.Minute), `{"duration_ms":"30"}`)
	seedBackfillEvent(t, old, run7, 7, 5, "tool_result", base7.Add(25*time.Minute), `{"tool_name":"Read","duration_ms":"40"}`)

	// Session 8: a malformed daily interval timestamp skips the session.
	base8 := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	run8 := seedBackfillRun(t, old, 8, base8)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 8, Day: "2026-12-01", FirstAt: base8, LastAt: base8.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 123,
	})
	if err := old.Exec(`UPDATE telemetry_daily SET first_at = 'not-a-time' WHERE session_id = 8 AND day = '2026-12-01'`).Error; err != nil {
		t.Fatalf("corrupt daily timestamp: %v", err)
	}
	seedBackfillEvent(t, old, run8, 8, 1, "user_prompt", base8.Add(time.Minute), `{"prompt_length":"456"}`)

	// Session 9: a malformed raw event timestamp skips the session even when a
	// valid raw event would otherwise pass the count guard.
	base9 := time.Date(2026, 12, 22, 19, 30, 0, 0, time.UTC)
	run9 := seedBackfillRun(t, old, 9, base9)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 9, Day: "2026-12-01", FirstAt: base9, LastAt: base9.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 789,
	})
	seedBackfillEvent(t, old, run9, 9, 1, "user_prompt", base9.Add(time.Minute), `{"prompt_length":"10"}`)
	seedRawEventWithTimeText(t, old, run9, 9, 2, "user_prompt", "bad-time", `{"prompt_length":"20"}`)

	// Session 10: touching intervals are ambiguous, so the session is skipped.
	base10 := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
	run10 := seedBackfillRun(t, old, 10, base10)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 10, Day: "2026-12-01", FirstAt: base10, LastAt: base10.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 111,
	})
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 10, Day: "2026-12-02", FirstAt: base10.Add(10 * time.Minute), LastAt: base10.Add(20 * time.Minute),
		Prompts: 1, PromptLength: 222,
	})
	seedBackfillEvent(t, old, run10, 10, 1, "user_prompt", base10.Add(5*time.Minute), `{"prompt_length":"10"}`)
	seedBackfillEvent(t, old, run10, 10, 2, "user_prompt", base10.Add(15*time.Minute), `{"prompt_length":"20"}`)

	// Session 11: an already correct row with exactly representable values
	// stays unchanged.
	base11 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	run11 := seedBackfillRun(t, old, 11, base11)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 11, Day: "2026-12-01", FirstAt: base11, LastAt: base11.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 42, Compactions: 1, CompactionPre: 10, CompactionPost: 20,
		Subagents: 1, SubagentDurationMS: 7.5, ToolCalls: 1,
	})
	seedNumericTool(t, old, 11, "2026-12-01", "Read", 1, 3.5)
	seedBackfillEvent(t, old, run11, 11, 1, "user_prompt", base11.Add(time.Minute), `{"prompt_length":42}`)
	seedBackfillEvent(t, old, run11, 11, 2, "compaction", base11.Add(2*time.Minute), `{"pre_tokens":10,"post_tokens":20}`)
	seedBackfillEvent(t, old, run11, 11, 3, "subagent_completed", base11.Add(3*time.Minute), `{"duration_ms":7.5}`)
	seedBackfillEvent(t, old, run11, 11, 4, "tool_result", base11.Add(4*time.Minute), `{"tool_name":"Read","duration_ms":3.5}`)

	// Session 12: a malformed last_at skips the whole session. The valid
	// second day has a matching raw event that would update it without the
	// invalid-interval guard, so removing the last_at clause changes the day.
	base12 := time.Date(2026, 12, 22, 21, 30, 0, 0, time.UTC)
	run12 := seedBackfillRun(t, old, 12, base12)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 12, Day: "2026-12-01", FirstAt: base12, LastAt: base12.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 4321,
	})
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 12, Day: "2026-12-02", FirstAt: base12.Add(20 * time.Minute), LastAt: base12.Add(30 * time.Minute),
		Prompts: 1, PromptLength: 5678,
	})
	if err := old.Exec(`UPDATE telemetry_daily SET last_at = 'not-a-time' WHERE session_id = 12 AND day = '2026-12-01'`).Error; err != nil {
		t.Fatalf("corrupt daily last_at timestamp: %v", err)
	}
	seedBackfillEvent(t, old, run12, 12, 1, "user_prompt", base12.Add(5*time.Minute), `{"prompt_length":"88"}`)
	seedBackfillEvent(t, old, run12, 12, 2, "user_prompt", base12.Add(25*time.Minute), `{"prompt_length":"99"}`)

	// Session 13: first_at after last_at skips the whole session. Its valid
	// second day would be recomputed if the inverted-interval clause were
	// removed, while the inverted row itself cannot map raw events.
	base13 := time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC)
	run13 := seedBackfillRun(t, old, 13, base13)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 13, Day: "2026-12-01", FirstAt: base13.Add(20 * time.Minute), LastAt: base13.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 1111,
	})
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 13, Day: "2026-12-02", FirstAt: base13.Add(30 * time.Minute), LastAt: base13.Add(40 * time.Minute),
		Prompts: 1, PromptLength: 2222,
	})
	seedBackfillEvent(t, old, run13, 13, 1, "user_prompt", base13.Add(35*time.Minute), `{"prompt_length":"55"}`)

	// Session 14: a malformed first_at skips the whole session. The valid second
	// day has a matching raw event that would update it without the first_at
	// invalid-interval guard, so removing that clause changes the day.
	base14 := time.Date(2026, 12, 22, 23, 0, 0, 0, time.UTC)
	run14 := seedBackfillRun(t, old, 14, base14)
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 14, Day: "2026-12-01", FirstAt: base14, LastAt: base14.Add(10 * time.Minute),
		Prompts: 1, PromptLength: 1111,
	})
	seedNumericDaily(t, old, numericDailySeed{
		SessionID: 14, Day: "2026-12-02", FirstAt: base14.Add(20 * time.Minute), LastAt: base14.Add(30 * time.Minute),
		Prompts: 1, PromptLength: 2222,
	})
	if err := old.Exec(`UPDATE telemetry_daily SET first_at = 'not-a-time' WHERE session_id = 14 AND day = '2026-12-01'`).Error; err != nil {
		t.Fatalf("corrupt daily first_at timestamp: %v", err)
	}
	seedBackfillEvent(t, old, run14, 14, 1, "user_prompt", base14.Add(25*time.Minute), `{"prompt_length":"77"}`)

	// Token rows use sentinel values different from raw recomputation and must
	// survive both the upgrade and a rerun of the numeric migration unchanged.
	if err := old.Exec(
		`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?), (?, ?, ?, ?, ?, ?)`,
		501, 1, "2026-12-01", "input", 777, 9,
		502, 1, "2026-12-01", "output", 888, 0,
	).Error; err != nil {
		t.Fatalf("seed link token sentinels: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?), (?, ?, ?, ?, ?, ?)`,
		1, "2026-12-01", link, "input", 777, 9,
		1, "2026-12-01", overhead, "cache_read", 999, 0,
	).Error; err != nil {
		t.Fatalf("seed daily split sentinels: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens) VALUES (?, ?, ?, ?, ?), (?, ?, ?, ?, ?)`,
		1, "2026-12-01", "sentinel-model", "input", 555,
		1, "2026-12-01", "sentinel-model", "output", 666,
	).Error; err != nil {
		t.Fatalf("seed daily token sentinels: %v", err)
	}
	if err := old.Exec(
		`UPDATE telemetry_daily SET
			starts = session_id * 10 + 1,
			active_user_seconds = session_id * 1.25,
			active_cli_seconds = session_id * 2.5,
			api_requests = session_id * 3 + 1,
			api_errors = session_id * 3 + 2,
			api_refusals = session_id * 3 + 3,
			api_retries_exhausted = session_id * 3 + 4,
			tool_failures = session_id * 5 + 1,
			permission_accepts = session_id * 6 + 1,
			permission_rejects = session_id * 6 + 2,
			lines_added = session_id * 7 + 1,
			lines_removed = session_id * 7 + 2,
			commits = session_id * 8 + 1,
			pull_requests = session_id * 9 + 1`,
	).Error; err != nil {
		t.Fatalf("seed daily non-target sentinels: %v", err)
	}
	if err := old.Exec(`UPDATE telemetry_daily_tools SET failures = calls + 7`).Error; err != nil {
		t.Fatalf("seed tool failure sentinels: %v", err)
	}

	beforeRaw := rawEventsSnapshot(t, old)
	beforeSnapshots := snapshotNumericMigration(t, old)
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))
	var applied []string
	if err := handle.Raw(
		`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, telemetryMigrationsModuleName,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql", "0004_backfill_tool_failures.sql", "0005_recompute_numeric_summaries.sql", "0006_recompute_affected_indexes.sql", "0007_normalize_request_counts.sql", "0008_replay_minutes.sql"}
	if !slices.Equal(applied, wantApplied) {
		t.Fatalf("applied migrations = %v, want %v", applied, wantApplied)
	}

	wantDaily := map[backfillDayKey]numericSummaryValue{
		{SessionID: 1, Day: "2026-12-01"}:  {PromptLength: 348, CompactionPreTokens: 1313, CompactionPostTokens: 237, SubagentDurationMS: 5100.5},
		{SessionID: 2, Day: "2026-12-01"}:  {PromptLength: 111, CompactionPreTokens: 111, CompactionPostTokens: 111, SubagentDurationMS: 111.5},
		{SessionID: 2, Day: "2026-12-02"}:  {PromptLength: 222, CompactionPreTokens: 222, CompactionPostTokens: 222, SubagentDurationMS: 222.5},
		{SessionID: 3, Day: "2026-12-01"}:  {PromptLength: 111, CompactionPreTokens: 100, CompactionPostTokens: 200, SubagentDurationMS: 300.5},
		{SessionID: 4, Day: "2026-12-01"}:  {PromptLength: 77, CompactionPreTokens: 222, CompactionPostTokens: 333, SubagentDurationMS: 50},
		{SessionID: 5, Day: "2026-12-01"}:  {PromptLength: 55, CompactionPreTokens: 10, CompactionPostTokens: 20, SubagentDurationMS: 444.5},
		{SessionID: 6, Day: "2026-12-01"}:  {},
		{SessionID: 6, Day: "2026-12-02"}:  {},
		{SessionID: 6, Day: "2026-12-03"}:  {},
		{SessionID: 6, Day: "2026-12-04"}:  {},
		{SessionID: 6, Day: "2026-12-05"}:  {},
		{SessionID: 6, Day: "2026-12-06"}:  {},
		{SessionID: 6, Day: "2026-12-07"}:  {},
		{SessionID: 7, Day: "2026-12-01"}:  {PromptLength: 111, CompactionPreTokens: 222, CompactionPostTokens: 333, SubagentDurationMS: 444.5},
		{SessionID: 7, Day: "2026-12-02"}:  {PromptLength: 666, CompactionPreTokens: 777, CompactionPostTokens: 888, SubagentDurationMS: 999.5},
		{SessionID: 8, Day: "2026-12-01"}:  {PromptLength: 123},
		{SessionID: 9, Day: "2026-12-01"}:  {PromptLength: 789},
		{SessionID: 10, Day: "2026-12-01"}: {PromptLength: 111},
		{SessionID: 10, Day: "2026-12-02"}: {PromptLength: 222},
		{SessionID: 11, Day: "2026-12-01"}: {PromptLength: 42, CompactionPreTokens: 10, CompactionPostTokens: 20, SubagentDurationMS: 7.5},
		{SessionID: 12, Day: "2026-12-01"}: {PromptLength: 4321},
		{SessionID: 12, Day: "2026-12-02"}: {PromptLength: 5678},
		{SessionID: 13, Day: "2026-12-01"}: {PromptLength: 1111},
		{SessionID: 13, Day: "2026-12-02"}: {PromptLength: 2222},
		{SessionID: 14, Day: "2026-12-01"}: {PromptLength: 1111},
		{SessionID: 14, Day: "2026-12-02"}: {PromptLength: 2222},
	}
	wantTools := map[backfillToolKey]numericToolValue{
		{SessionID: 1, Day: "2026-12-01", ToolName: "Read"}:  {Calls: 3, DurationMS: 20},
		{SessionID: 1, Day: "2026-12-01", ToolName: "Bash"}:  {Calls: 2, DurationMS: 123.5},
		{SessionID: 1, Day: "2026-12-01", ToolName: ""}:      {Calls: 1, DurationMS: 5},
		{SessionID: 2, Day: "2026-12-01", ToolName: "Read"}:  {Calls: 1, DurationMS: 111.1},
		{SessionID: 2, Day: "2026-12-02", ToolName: "Read"}:  {Calls: 1, DurationMS: 222.2},
		{SessionID: 6, Day: "2026-12-01", ToolName: "Read"}:  {Calls: 2, DurationMS: 111.1},
		{SessionID: 6, Day: "2026-12-02", ToolName: "Read"}:  {Calls: 2, DurationMS: 222.2},
		{SessionID: 6, Day: "2026-12-03", ToolName: "Read"}:  {Calls: 2, DurationMS: 333.3},
		{SessionID: 6, Day: "2026-12-03", ToolName: "Bash"}:  {Calls: 1, DurationMS: 333.3},
		{SessionID: 6, Day: "2026-12-04", ToolName: "Read"}:  {Calls: 2, DurationMS: 444.4},
		{SessionID: 6, Day: "2026-12-05", ToolName: "Read"}:  {Calls: 1, DurationMS: 555.5},
		{SessionID: 6, Day: "2026-12-05", ToolName: "Bash"}:  {Calls: 2, DurationMS: 666.6},
		{SessionID: 6, Day: "2026-12-06", ToolName: "Read"}:  {Calls: 2, DurationMS: 777.7},
		{SessionID: 6, Day: "2026-12-06", ToolName: "Bash"}:  {Calls: 0, DurationMS: 888.8},
		{SessionID: 6, Day: "2026-12-07", ToolName: "Read"}:  {Calls: 2, DurationMS: 30},
		{SessionID: 6, Day: "2026-12-07", ToolName: "Bash"}:  {Calls: 0, DurationMS: 2222.2},
		{SessionID: 7, Day: "2026-12-01", ToolName: "Read"}:  {Calls: 2, DurationMS: 555.5},
		{SessionID: 7, Day: "2026-12-02", ToolName: "Read"}:  {Calls: 2, DurationMS: 123.4},
		{SessionID: 11, Day: "2026-12-01", ToolName: "Read"}: {Calls: 1, DurationMS: 3.5},
	}
	assertNumericSummaries(t, handle, wantDaily, wantTools)
	assertNumericMigrationSnapshots(t, handle, beforeSnapshots)

	afterRaw := rawEventsSnapshot(t, handle)
	if !reflect.DeepEqual(afterRaw, beforeRaw) {
		t.Errorf("raw events changed during migration:\n got %+v\nwant %+v", afterRaw, beforeRaw)
	}

	if err := handle.Exec(loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]).Error; err != nil {
		t.Fatalf("rerun numeric summary migration: %v", err)
	}
	assertNumericSummaries(t, handle, wantDaily, wantTools)
	assertNumericMigrationSnapshots(t, handle, beforeSnapshots)
}

// TestNumericSummaryBackfillMigrationBoundaries checks inclusive interval
// boundaries, per-attribute half-away rounding, accepted and rejected numeric
// string forms, malformed and complex JSON values, non-text tool names, and
// temporary table cleanup.
func TestNumericSummaryBackfillMigrationBoundaries(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	run1 := seedBackfillRun(t, handle, 1, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC))
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	seedNumericDaily(t, handle, numericDailySeed{
		SessionID: 1, Day: "2026-12-01", FirstAt: start, LastAt: start.Add(2 * time.Second),
		Prompts: 4, PromptLength: 0, Compactions: 2, CompactionPre: 0, CompactionPost: 0,
		Subagents: 2, SubagentDurationMS: 0, ToolCalls: 3,
	})
	seedNumericTool(t, handle, 1, "2026-12-01", "Read", 2, 0)
	seedNumericTool(t, handle, 1, "2026-12-01", "", 1, 0)
	seedBackfillEvent(t, handle, run1, 1, 1, "user_prompt", start, `{"prompt_length":"+.5"}`)
	seedBackfillEvent(t, handle, run1, 1, 2, "user_prompt", start.Add(time.Second), `{"prompt_length":".5"}`)
	seedBackfillEvent(t, handle, run1, 1, 3, "user_prompt", start.Add(2*time.Second), `{"prompt_length":"1.e2"}`)
	seedBackfillEvent(t, handle, run1, 1, 4, "user_prompt", start.Add(time.Second), "not-json")
	seedBackfillEvent(t, handle, run1, 1, 5, "user_prompt", start.Add(3*time.Second), `{"prompt_length":9999}`)
	seedBackfillEvent(t, handle, run1, 1, 6, "compaction", start.Add(time.Second), `{"pre_tokens":"-2.5","post_tokens":"+2.5"}`)
	seedBackfillEvent(t, handle, run1, 1, 7, "compaction", start.Add(2*time.Second), `{"pre_tokens":"01","post_tokens":"1.25e2"}`)
	seedBackfillEvent(t, handle, run1, 1, 8, "subagent_completed", start, `{"duration_ms":"-12.5"}`)
	seedBackfillEvent(t, handle, run1, 1, 9, "subagent_completed", start.Add(2*time.Second), `{"duration_ms":"1.e2"}`)
	seedBackfillEvent(t, handle, run1, 1, 10, "tool_result", start, `{"tool_name":"Read","duration_ms":"0.5"}`)
	seedBackfillEvent(t, handle, run1, 1, 11, "tool_result", start.Add(time.Second), `{"tool_name":"Read","duration_ms":".5"}`)
	seedBackfillEvent(t, handle, run1, 1, 12, "tool_result", start.Add(2*time.Second), `{"tool_name":123,"duration_ms":"1e2"}`)

	// Session 2: invalid, boolean, empty, array, object, non-finite and
	// overlong decimal values are treated as absent and contribute zero.
	run2 := seedBackfillRun(t, handle, 2, time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC))
	start2 := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	seedNumericDaily(t, handle, numericDailySeed{
		SessionID: 2, Day: "2026-12-01", FirstAt: start2, LastAt: start2.Add(20 * time.Minute),
		Prompts: 8, PromptLength: 999, Compactions: 3, CompactionPre: 999, CompactionPost: 999,
		Subagents: 4, SubagentDurationMS: 999, ToolCalls: 3,
	})
	seedNumericTool(t, handle, 2, "2026-12-01", "Read", 3, 999)
	session2Events := []struct {
		name  string
		attrs string
	}{
		{"user_prompt", `{"prompt_length":true}`},
		{"user_prompt", `{"prompt_length":{}}`},
		{"user_prompt", `{"prompt_length":[]}`},
		{"user_prompt", `{"prompt_length":null}`},
		{"user_prompt", `{"prompt_length":"12abc"}`},
		{"user_prompt", `{"prompt_length":" 123 "}`},
		{"compaction", `{"pre_tokens":"NaN","post_tokens":"Infinity"}`},
		{"compaction", `{"pre_tokens":"-Inf","post_tokens":"1e400"}`},
		{"compaction", `{}`},
		{"subagent_completed", `{"duration_ms":true}`},
		{"subagent_completed", `{"duration_ms":"-Inf"}`},
		{"subagent_completed", `{"duration_ms":"1e400"}`},
		{"tool_result", `{"tool_name":"Read","duration_ms":false}`},
		{"tool_result", `{"tool_name":"Read","duration_ms":"Infinity"}`},
		{"user_prompt", `{"prompt_length":"1.0000000000000000000"}`},
		{"user_prompt", `{"prompt_length":"0.49999999999999997225"}`},
		{"subagent_completed", `{"duration_ms":"0.49999999999999997225"}`},
		{"tool_result", `{"tool_name":"Read","duration_ms":"0.49999999999999997225"}`},
	}
	for i, ev := range session2Events {
		seedBackfillEvent(t, handle, run2, 2, int64(i+1), ev.name, start2.Add(time.Duration(i+1)*time.Minute), ev.attrs)
	}

	// Session 3: signed positive and negative exponents are observably
	// accepted, rejected underscore forms contribute zero, half-boundary
	// rounding matches math.Round with the positive and negative boundaries in
	// separate columns so they cannot cancel, and strings at the
	// 19-significant-digit limit are accepted while longer strings are absent.
	// Hex strings are rejected by the validated CTE (checked directly in
	// TestNumericSummaryBackfillSQLValidation) even though SQLite CAST also
	// maps them to zero in these summed columns.
	run3 := seedBackfillRun(t, handle, 3, time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
	start3 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	seedNumericDaily(t, handle, numericDailySeed{
		SessionID: 3, Day: "2026-12-01", FirstAt: start3, LastAt: start3.Add(80 * time.Second),
		Prompts: 9, PromptLength: 999, Compactions: 2, CompactionPre: 999, CompactionPost: 999,
	})
	session3Events := []struct {
		name  string
		attrs string
	}{
		{"user_prompt", `{"prompt_length":"1e+2"}`},
		{"user_prompt", `{"prompt_length":"5e-1"}`},
		{"user_prompt", `{"prompt_length":"0.49999999999999994"}`},
		{"user_prompt", `{"prompt_length":"1.4999999999999998"}`},
		{"user_prompt", `{"prompt_length":"4_0"}`},
		{"user_prompt", `{"prompt_length":"0x1p4"}`},
		{"user_prompt", `{"prompt_length":"1e1_0"}`},
		{"user_prompt", `{"prompt_length":"0.4999999999999999723"}`},
		{"user_prompt", `{"prompt_length":"0.49999999999999997225"}`},
		{"compaction", `{"pre_tokens":"1e+2","post_tokens":"-5e-1"}`},
		{"compaction", `{"pre_tokens":"-0.49999999999999994","post_tokens":"0x1.8p1"}`},
	}
	for i, ev := range session3Events {
		seedBackfillEvent(t, handle, run3, 3, int64(i+1), ev.name, start3.Add(time.Duration(i)*time.Second), ev.attrs)
	}

	// Session 4: out-of-int64 values contribute zero, valid int64 endpoints
	// are kept, and integer sums whose event-order, positive-total or
	// negative-total accumulation overflows int64 keep their stored values
	// instead of overflowing SQLite.
	run4 := seedBackfillRun(t, handle, 4, time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC))
	start4 := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	seedNumericDaily(t, handle, numericDailySeed{
		SessionID: 4, Day: "2026-12-01", FirstAt: start4, LastAt: start4.Add(80 * time.Second),
		Prompts: 5, PromptLength: 999, Compactions: 2, CompactionPre: 999, CompactionPost: -999,
	})
	session4Events := []struct {
		name  string
		attrs string
	}{
		{"user_prompt", `{"prompt_length":"1e19"}`},
		{"user_prompt", `{"prompt_length":9223372036854775807}`},
		{"user_prompt", `{"prompt_length":"-1e19"}`},
		{"user_prompt", `{"prompt_length":"9223372036854774784"}`},
		{"user_prompt", `{"prompt_length":"-9223372036854775808"}`},
		{"compaction", `{"pre_tokens":"9223372036854774784","post_tokens":"-9223372036854775808"}`},
		{"compaction", `{"pre_tokens":"9223372036854774784","post_tokens":"-9223372036854775808"}`},
	}
	for i, ev := range session4Events {
		seedBackfillEvent(t, handle, run4, 4, int64(i+1), ev.name, start4.Add(time.Duration(i)*time.Second), ev.attrs)
	}

	// Session 5: SQLite SUM for floating durations uses compensated summation,
	// giving 0.6 for 0.1, 0.2, 0.3 instead of Go's sequential 0.6000000000000001.
	run5 := seedBackfillRun(t, handle, 5, time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC))
	start5 := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	seedNumericDaily(t, handle, numericDailySeed{
		SessionID: 5, Day: "2026-12-01", FirstAt: start5, LastAt: start5.Add(5 * time.Second),
		Subagents: 3, SubagentDurationMS: 999, ToolCalls: 3,
	})
	seedNumericTool(t, handle, 5, "2026-12-01", "Read", 3, 999)
	for i, value := range []string{"0.1", "0.2", "0.3"} {
		at := start5.Add(time.Duration(i) * time.Second)
		seedBackfillEvent(t, handle, run5, 5, int64(i+1), "subagent_completed", at, `{"duration_ms":"`+value+`"}`)
		seedBackfillEvent(t, handle, run5, 5, int64(i+4), "tool_result", at, `{"tool_name":"Read","duration_ms":"`+value+`"}`)
	}

	if err := handle.Exec(loadMigrationFiles(t)["0004_backfill_tool_failures.sql"]).Error; err != nil {
		t.Fatalf("run tool failure backfill migration: %v", err)
	}
	if err := handle.Exec(loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]).Error; err != nil {
		t.Fatalf("run numeric summary migration: %v", err)
	}
	var tempTables int64
	if err := handle.Raw(
		`SELECT COUNT(*) FROM sqlite_temp_master WHERE type = 'table' AND name LIKE '_telemetry_numeric%'`,
	).Scan(&tempTables).Error; err != nil {
		t.Fatalf("count temporary tables: %v", err)
	}
	if tempTables != 0 {
		t.Errorf("temporary numeric backfill tables = %d, want 0", tempTables)
	}

	wantDaily := map[backfillDayKey]numericSummaryValue{
		{SessionID: 1, Day: "2026-12-01"}: {PromptLength: 102, CompactionPreTokens: -2, CompactionPostTokens: 128, SubagentDurationMS: 87.5},
		{SessionID: 2, Day: "2026-12-01"}: {},
		{SessionID: 3, Day: "2026-12-01"}: {PromptLength: 103, CompactionPreTokens: 100, CompactionPostTokens: -1},
		{SessionID: 4, Day: "2026-12-01"}: {PromptLength: -1024, CompactionPreTokens: 999, CompactionPostTokens: -999},
		{SessionID: 5, Day: "2026-12-01"}: {SubagentDurationMS: 0.6},
	}
	wantTools := map[backfillToolKey]numericToolValue{
		{SessionID: 1, Day: "2026-12-01", ToolName: "Read"}: {Calls: 2, DurationMS: 1},
		{SessionID: 1, Day: "2026-12-01", ToolName: ""}:     {Calls: 1, DurationMS: 100},
		{SessionID: 2, Day: "2026-12-01", ToolName: "Read"}: {Calls: 3, DurationMS: 0},
		{SessionID: 5, Day: "2026-12-01", ToolName: "Read"}: {Calls: 3, DurationMS: 0.6},
	}
	assertNumericSummaries(t, handle, wantDaily, wantTools)
}

// TestNumericStringPrecisionParity checks decimal strings at and beyond the
// 19-significant-digit limit and canonical JSON numbers produced by Go
// encoding produce the same values through Go parsing and the 0005 migration
// for integer prompts, floating subagent durations and floating tool
// durations. It also records that an overlong JSON number literal is not
// rejected by SQLite JSON parsing and yields SQLite's rounded value instead of
// Go's.
func TestNumericStringPrecisionParity(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	start := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		text      string
		wantFloat float64
		wantInt   int64
		wantOK    bool
	}{
		{name: "19 significant digits", text: "0.4999999999999999723", wantFloat: 0.5, wantInt: 1, wantOK: true},
		{name: "20 significant digits half boundary", text: "0.49999999999999997225", wantFloat: 0, wantInt: 0, wantOK: false},
		{name: "20 significant digits trailing zero", text: "1.0000000000000000000", wantFloat: 0, wantInt: 0, wantOK: false},
	}
	for i, tc := range cases {
		sid := int64(i + 1)
		runID := seedBackfillRun(t, handle, sid, start)
		seedNumericDaily(t, handle, numericDailySeed{
			SessionID: sid, Day: "2026-12-01", FirstAt: start, LastAt: start.Add(time.Minute),
			Prompts: 1, PromptLength: 999, Subagents: 1, SubagentDurationMS: 999, ToolCalls: 1,
		})
		seedNumericTool(t, handle, sid, "2026-12-01", "Read", 1, 999)
		seedBackfillEvent(t, handle, runID, sid, 1, "user_prompt", start.Add(10*time.Second), `{"prompt_length":"`+tc.text+`"}`)
		seedBackfillEvent(t, handle, runID, sid, 2, "subagent_completed", start.Add(20*time.Second), `{"duration_ms":"`+tc.text+`"}`)
		seedBackfillEvent(t, handle, runID, sid, 3, "tool_result", start.Add(30*time.Second), `{"tool_name":"Read","duration_ms":"`+tc.text+`"}`)
	}

	jsonFloat := func(value float64) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal JSON float %v: %v", value, err)
		}
		return string(data)
	}
	jsonCases := []struct {
		name         string
		literal      string
		wantGoFloat  float64
		wantGoInt    int64
		wantSQLFloat float64
		wantSQLInt   int64
	}{
		{name: "canonical Go JSON below half", literal: jsonFloat(0.49999999999999994), wantGoFloat: 0.49999999999999994, wantGoInt: 0, wantSQLFloat: 0.49999999999999994, wantSQLInt: 0},
		{name: "canonical Go JSON half", literal: jsonFloat(0.5), wantGoFloat: 0.5, wantGoInt: 1, wantSQLFloat: 0.5, wantSQLInt: 1},
		// SQLite json_extract parses this overlong literal as the double below
		// 0.5, while Go decodes it as 0.5, so the migration stores 0 for the
		// integer summary and the lower double for durations.
		{name: "overlong JSON literal parsed by SQLite", literal: "0.49999999999999997225", wantGoFloat: 0.5, wantGoInt: 1, wantSQLFloat: math.Nextafter(0.5, 0), wantSQLInt: 0},
	}
	for i, tc := range jsonCases {
		sid := int64(len(cases) + i + 1)
		runID := seedBackfillRun(t, handle, sid, start)
		seedNumericDaily(t, handle, numericDailySeed{
			SessionID: sid, Day: "2026-12-01", FirstAt: start, LastAt: start.Add(time.Minute),
			Prompts: 1, PromptLength: 999, Subagents: 1, SubagentDurationMS: 999, ToolCalls: 1,
		})
		seedNumericTool(t, handle, sid, "2026-12-01", "Read", 1, 999)
		seedBackfillEvent(t, handle, runID, sid, 1, "user_prompt", start.Add(10*time.Second), `{"prompt_length":`+tc.literal+`}`)
		seedBackfillEvent(t, handle, runID, sid, 2, "subagent_completed", start.Add(20*time.Second), `{"duration_ms":`+tc.literal+`}`)
		seedBackfillEvent(t, handle, runID, sid, 3, "tool_result", start.Add(30*time.Second), `{"tool_name":"Read","duration_ms":`+tc.literal+`}`)
	}

	if err := handle.Exec(loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]).Error; err != nil {
		t.Fatalf("run numeric summary migration: %v", err)
	}
	daily, tools := numericSummaryMaps(t, handle)
	for i, tc := range cases {
		sid := int64(i + 1)
		attrs := map[string]any{"value": tc.text}
		gotFloat, gotOK := attrFloatValue(attrs, "value")
		if gotFloat != tc.wantFloat || gotOK != tc.wantOK || attrInt(attrs, "value") != tc.wantInt {
			t.Errorf("%s Go parsing = (float %v, ok %v, int %d), want (%v, %v, %d)",
				tc.name, gotFloat, gotOK, attrInt(attrs, "value"), tc.wantFloat, tc.wantOK, tc.wantInt)
		}
		dk := backfillDayKey{SessionID: sid, Day: "2026-12-01"}
		if got := daily[dk]; got.PromptLength != tc.wantInt || got.SubagentDurationMS != tc.wantFloat {
			t.Errorf("%s SQL daily = %+v, want prompt %d and subagent duration %v", tc.name, got, tc.wantInt, tc.wantFloat)
		}
		tk := backfillToolKey{SessionID: sid, Day: "2026-12-01", ToolName: "Read"}
		if got := tools[tk]; got.DurationMS != tc.wantFloat {
			t.Errorf("%s SQL tool = %+v, want duration %v", tc.name, got, tc.wantFloat)
		}
	}
	for i, tc := range jsonCases {
		sid := int64(len(cases) + i + 1)
		attrs, err := decodeAttrs(`{"value":` + tc.literal + `}`)
		if err != nil {
			t.Fatalf("%s decode attrs: %v", tc.name, err)
		}
		gotFloat, gotOK := attrFloatValue(attrs, "value")
		if gotFloat != tc.wantGoFloat || !gotOK || attrInt(attrs, "value") != tc.wantGoInt {
			t.Errorf("%s Go parsing = (float %v, ok %v, int %d), want (%v, true, %d)",
				tc.name, gotFloat, gotOK, attrInt(attrs, "value"), tc.wantGoFloat, tc.wantGoInt)
		}
		dk := backfillDayKey{SessionID: sid, Day: "2026-12-01"}
		if got := daily[dk]; got.PromptLength != tc.wantSQLInt || got.SubagentDurationMS != tc.wantSQLFloat {
			t.Errorf("%s SQL daily = %+v, want prompt %d and subagent duration %v", tc.name, got, tc.wantSQLInt, tc.wantSQLFloat)
		}
		tk := backfillToolKey{SessionID: sid, Day: "2026-12-01", ToolName: "Read"}
		if got := tools[tk]; got.DurationMS != tc.wantSQLFloat {
			t.Errorf("%s SQL tool = %+v, want duration %v", tc.name, got, tc.wantSQLFloat)
		}
	}
}

// TestNumericSummaryBackfillSkipsCrossBatchSaturatedIntegerSums reproduces a
// cross-batch cancellation: Go accumulates and saturates each StoreBatch delta
// before adding it to the stored row, so the second batch's +2000 and -2000
// cancel to a zero delta and the stored row stays at the first batch's value,
// while the raw events in event_id order would saturate when adding +2000 and
// then subtract 2000. The 0005 migration must detect intermediate saturation
// and keep the stored prompt_length and compaction pre_tokens unchanged.
func TestNumericSummaryBackfillSkipsCrossBatchSaturatedIntegerSums(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	at := func(sequence int) time.Time {
		return base.Add(time.Duration(sequence) * time.Minute)
	}
	event := func(sequence int64, name string, attrs map[string]AttributeValue) BatchEvent {
		return makeBatchEvent(t, "key-1", 1, at(int(sequence)).Add(time.Second), name, sequence, at(int(sequence)), attrs)
	}
	const maxRepresentable = "9223372036854774784"
	first := mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
		event(1, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue(maxRepresentable)}),
		event(2, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue(maxRepresentable), "post_tokens": StringValue("0"),
		}),
	}}, nil)
	mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
		event(3, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("2000")}),
		event(4, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("-2000")}),
		event(5, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue("2000"), "post_tokens": StringValue("0"),
		}),
		event(6, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue("-2000"), "post_tokens": StringValue("0"),
		}),
	}}, first.NewRuns)

	before := readDaily(t, handle)
	if len(before) != 1 || before[0].PromptLength != 9223372036854774784 ||
		before[0].CompactionPreTokens != 9223372036854774784 {
		t.Fatalf("stored daily before migration = %+v, want prompt_length and pre_tokens 9223372036854774784", before)
	}
	if err := handle.Exec(loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]).Error; err != nil {
		t.Fatalf("run numeric summary migration: %v", err)
	}
	after := readDaily(t, handle)
	if len(after) != 1 || !sameDaily(after[0], before[0]) {
		t.Fatalf("daily after migration = %+v, want unchanged %+v", after, before)
	}
}

// TestNumericSummaryBackfillSkipsReverseCrossBatchSaturatedIntegerSums
// reproduces reverse cross-batch saturation in both directions: session 1
// stores MinInt64 and then adds batch 2's +9223372036854774784 followed by
// +2000, which saturates the batch delta to MaxInt64 and gives -1; session 2
// stores 9223372036854774784 and then adds batch 2's -9223372036854774784
// followed by -2000, which saturates the batch delta to MinInt64 and gives
// -1024. Raw events in event_id order instead stay within int64 (976 and -2000
// respectively), so event-order recomputation would rewrite both correct rows.
// The 0005 migration must detect that positive or negative values alone can
// overflow int64 and keep the stored prompt_length, compaction pre_tokens and
// compaction post_tokens unchanged.
func TestNumericSummaryBackfillSkipsReverseCrossBatchSaturatedIntegerSums(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	at := func(sequence int) time.Time {
		return base.Add(time.Duration(sequence) * time.Minute)
	}
	event := func(key string, sid session.SessionID, sequence int64, name string, attrs map[string]AttributeValue) BatchEvent {
		return makeBatchEvent(t, key, sid, at(int(sequence)).Add(time.Second), name, sequence, at(int(sequence)), attrs)
	}
	const (
		minInt64         = "-9223372036854775808"
		maxRepresentable = "9223372036854774784"
	)
	first := mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
		event("key-1", 1, 1, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue(minInt64)}),
		event("key-1", 1, 2, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue(minInt64), "post_tokens": StringValue(minInt64),
		}),
	}}, nil)
	mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
		event("key-1", 1, 3, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue(maxRepresentable)}),
		event("key-1", 1, 4, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("2000")}),
		event("key-1", 1, 5, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue(maxRepresentable), "post_tokens": StringValue(maxRepresentable),
		}),
		event("key-1", 1, 6, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue("2000"), "post_tokens": StringValue("2000"),
		}),
	}}, first.NewRuns)

	second := mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
		event("key-2", 2, 1, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue(maxRepresentable)}),
		event("key-2", 2, 2, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue(maxRepresentable), "post_tokens": StringValue(maxRepresentable),
		}),
	}}, nil)
	mustStoreBatch(t, handle, Batch{Events: []BatchEvent{
		event("key-2", 2, 3, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("-9223372036854774784")}),
		event("key-2", 2, 4, "user_prompt", map[string]AttributeValue{"prompt_length": StringValue("-2000")}),
		event("key-2", 2, 5, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue("-9223372036854774784"), "post_tokens": StringValue("-9223372036854774784"),
		}),
		event("key-2", 2, 6, "compaction", map[string]AttributeValue{
			"pre_tokens": StringValue("-2000"), "post_tokens": StringValue("-2000"),
		}),
	}}, second.NewRuns)

	before := readDaily(t, handle)
	if len(before) != 2 ||
		before[0].SessionID != 1 || before[0].Prompts != 3 || before[0].Compactions != 3 ||
		before[0].PromptLength != -1 || before[0].CompactionPreTokens != -1 ||
		before[0].CompactionPostTokens != -1 ||
		before[1].SessionID != 2 || before[1].Prompts != 3 || before[1].Compactions != 3 ||
		before[1].PromptLength != -1024 || before[1].CompactionPreTokens != -1024 ||
		before[1].CompactionPostTokens != -1024 {
		t.Fatalf("stored daily before migration = %+v, want session 1 -1 and session 2 -1024 for prompt_length, pre_tokens and post_tokens", before)
	}
	if err := handle.Exec(loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]).Error; err != nil {
		t.Fatalf("run numeric summary migration: %v", err)
	}
	after := readDaily(t, handle)
	if len(after) != 2 || !sameDaily(after[0], before[0]) || !sameDaily(after[1], before[1]) {
		t.Fatalf("daily after migration = %+v, want unchanged %+v", after, before)
	}
}

// TestNumericSummaryBackfillSQLValidation directly inspects the parsed rows of
// the migration's validated CTE. SQLite CAST maps hex strings to zero, so
// summed summaries cannot distinguish their rejection from valid zero values;
// withholding the final cleanup drop of _telemetry_numeric_parsed lets the
// test assertion observe that rejected hex and underscore strings stay NULL.
func TestNumericSummaryBackfillSQLValidation(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	start := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	runID := seedBackfillRun(t, handle, 1, start)
	seedNumericDaily(t, handle, numericDailySeed{
		SessionID: 1, Day: "2026-12-01", FirstAt: start, LastAt: start.Add(time.Minute),
		Prompts: 6, Compactions: 2,
	})
	events := []struct {
		name  string
		attrs string
	}{
		{"user_prompt", `{"prompt_length":"0x1p4"}`},
		{"user_prompt", `{"prompt_length":"0x1.8p1"}`},
		{"user_prompt", `{"prompt_length":"0x10"}`},
		{"user_prompt", `{"prompt_length":"4_0"}`},
		{"user_prompt", `{"prompt_length":"1e1_0"}`},
		{"user_prompt", `{"prompt_length":"1.5"}`},
		{"compaction", `{"pre_tokens":"0x1.8p1","post_tokens":"2"}`},
		{"compaction", `{"pre_tokens":"3","post_tokens":"4"}`},
	}
	for i, ev := range events {
		seedBackfillEvent(t, handle, runID, 1, int64(i+1), ev.name, start.Add(time.Duration(i)*time.Second), ev.attrs)
	}

	migrationSQL := loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]
	const cleanupDrop = "DROP TABLE IF EXISTS temp._telemetry_numeric_parsed;\n"
	idx := strings.LastIndex(migrationSQL, cleanupDrop)
	if idx < 0 {
		t.Fatal("numeric summary migration cleanup drop for _telemetry_numeric_parsed not found")
	}
	migrationSQL = migrationSQL[:idx] + migrationSQL[idx+len(cleanupDrop):]

	type parsedKey struct {
		eventID int64
		attr    string
	}
	type parsedValue struct {
		value    sql.NullFloat64
		intValue sql.NullFloat64
	}
	parsed := make(map[parsedKey]parsedValue)
	err := handle.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(migrationSQL).Error; err != nil {
			return err
		}
		rows, err := tx.Raw(
			`SELECT event_id, attr, value, int_value FROM temp._telemetry_numeric_parsed ORDER BY event_id, attr`,
		).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var eventID int64
			var attr string
			var value, intValue sql.NullFloat64
			if err := rows.Scan(&eventID, &attr, &value, &intValue); err != nil {
				return err
			}
			parsed[parsedKey{eventID: eventID, attr: attr}] = parsedValue{value: value, intValue: intValue}
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("run numeric summary migration with parsed table retained: %v", err)
	}

	requireNull := func(eventID int64, attr string) {
		t.Helper()
		got, ok := parsed[parsedKey{eventID: eventID, attr: attr}]
		if !ok {
			t.Errorf("parsed row event %d %s missing", eventID, attr)
			return
		}
		if got.value.Valid || got.intValue.Valid {
			t.Errorf("parsed row event %d %s = (%+v, %+v), want NULL for rejected string", eventID, attr, got.value, got.intValue)
		}
	}
	requireValue := func(eventID int64, attr string, want float64) {
		t.Helper()
		got, ok := parsed[parsedKey{eventID: eventID, attr: attr}]
		if !ok {
			t.Errorf("parsed row event %d %s missing", eventID, attr)
			return
		}
		if !got.value.Valid || got.value.Float64 != want || !got.intValue.Valid || got.intValue.Float64 != math.Round(want) {
			t.Errorf("parsed row event %d %s = (%+v, %+v), want (%v, %v)", eventID, attr, got.value, got.intValue, want, math.Round(want))
		}
	}
	requireNull(1, "prompt_length")
	requireNull(2, "prompt_length")
	requireNull(3, "prompt_length")
	requireNull(4, "prompt_length")
	requireNull(5, "prompt_length")
	requireValue(6, "prompt_length", 1.5)
	requireNull(7, "pre_tokens")
	requireValue(7, "post_tokens", 2)
	requireValue(8, "pre_tokens", 3)
	requireValue(8, "post_tokens", 4)
}

// TestNumericSummaryBackfillMigrationEmptyDatabase checks running the numeric
// summary migration on an empty database succeeds without touching rows.
func TestNumericSummaryBackfillMigrationEmptyDatabase(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	if err := handle.Exec(loadMigrationFiles(t)["0005_recompute_numeric_summaries.sql"]).Error; err != nil {
		t.Fatalf("run numeric summary migration on empty database: %v", err)
	}
	for _, table := range []string{
		"telemetry_runs",
		"telemetry_events",
		"telemetry_points",
		"telemetry_daily",
		"telemetry_daily_tokens",
		"telemetry_daily_tools",
		"telemetry_link_tokens",
		"telemetry_daily_split",
		"telemetry_sessions",
		"telemetry_drops",
	} {
		if count := rowCount(t, handle, table); count != 0 {
			t.Errorf("empty database %s rows = %d, want 0", table, count)
		}
	}
}

// TestMigrationUpgradeFrom0004StringRequestTokensStayNonNegative checks that
// legacy link/split rows with zero tokens for string-token requests stay
// non-negative when attribution is recomputed after the numeric summary
// upgrade, because token tables are not rebuilt and requestTokens ignores
// string token attributes on both initial writes and recomputation.
func TestMigrationUpgradeFrom0004StringRequestTokensStayNonNegative(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0004_backfill_tool_failures.sql"))

	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	day := localDay(at)
	runID := seedBackfillRun(t, old, 1, at)
	if err := old.Exec(
		`INSERT INTO telemetry_daily (session_id, day, first_at, last_at, api_requests) VALUES (?, ?, ?, ?, ?)`,
		1, day, normalizeTime(at), normalizeTime(at), 2,
	).Error; err != nil {
		t.Fatalf("seed daily request summary: %v", err)
	}
	attrs := `{"agent_id":"a1","model":"m","input_tokens":"100","output_tokens":"20","cache_read_tokens":"30","cache_creation_tokens":"40"}`
	for _, event := range []struct {
		sequence   int64
		attributed string
		linkID     int64
	}{
		{sequence: 1, attributed: link, linkID: 7},
		{sequence: 2, attributed: unattributed, linkID: 0},
	} {
		if err := old.Exec(
			`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, attributed, link_id)
			 VALUES (?, ?, 'api_request', ?, ?, ?, ?, 'a1', ?, ?)`,
			runID, 1, event.sequence, normalizeTime(at), normalizeTime(at), attrs, event.attributed, event.linkID,
		).Error; err != nil {
			t.Fatalf("seed legacy api_request %d: %v", event.sequence, err)
		}
	}
	for _, tokenType := range []string{"input", "output", "cache_read", "cache_creation"} {
		if err := old.Exec(
			`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, 0, 1)`,
			7, 1, day, tokenType,
		).Error; err != nil {
			t.Fatalf("seed legacy link token %s: %v", tokenType, err)
		}
		if err := old.Exec(
			`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, 0, 1), (?, ?, ?, ?, 0, 1)`,
			1, day, link, tokenType,
			1, day, unattributed, tokenType,
		).Error; err != nil {
			t.Fatalf("seed legacy daily split %s: %v", tokenType, err)
		}
	}
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, 1, Tokens{}))
	requireDailySplitRows(t, handle, append(
		dailySplitRowsFor(1, day, link, 1, Tokens{}),
		dailySplitRowsFor(1, day, unattributed, 1, Tokens{})...,
	))

	env := newWriterEnvWithDB(t, at.Add(time.Hour), DefaultRetention, handle, true)
	env.ledger.setChanges([]ledger.Change{
		unlinkedChange(1, 7, ledger.LinkAgent, "a1"),
		linkedChange(2, 8, ledger.LinkAgent, "a1"),
		unlinkedChange(3, 8, ledger.LinkAgent, "a1"),
		linkedChange(4, 9, ledger.LinkAgent, "a1"),
	})
	env.start()

	assertNoNegative := func(step string) {
		t.Helper()
		var linkRequests int64
		for _, row := range readLinkTokenRows(t, handle) {
			if row.Tokens < 0 || row.Requests < 0 {
				t.Fatalf("%s: negative link token row %+v", step, row)
			}
			linkRequests += row.Requests
		}
		var splitRequests int64
		for _, row := range readDailySplitRows(t, handle) {
			if row.Tokens < 0 || row.Requests < 0 {
				t.Fatalf("%s: negative daily split row %+v", step, row)
			}
			splitRequests += row.Requests
		}
		var apiRequests int64
		if err := handle.Raw(
			`SELECT api_requests FROM telemetry_daily WHERE session_id = ? AND day = ?`, 1, day,
		).Scan(&apiRequests).Error; err != nil {
			t.Fatalf("%s: read daily api_requests: %v", step, err)
		}
		if splitRequests != apiRequests || splitRequests != 2 {
			t.Fatalf("%s: split request total = %d, want daily api_requests %d and 2", step, splitRequests, apiRequests)
		}
		if linkRequests != 0 && linkRequests != apiRequests {
			t.Fatalf("%s: link request total = %d, want 0 or daily api_requests %d", step, linkRequests, apiRequests)
		}
	}

	env.waitForTimer(batchGap)
	assertNoNegative("after unlink")
	requireLedgerSeq(t, handle, 1)
	requireLinkTokenRows(t, handle, nil)
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, unattributed, 2, Tokens{}))

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	assertNoNegative("after link")
	requireLedgerSeq(t, handle, 2)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(8, 1, day, 2, Tokens{}))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 2, Tokens{}))

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	assertNoNegative("after second unlink")
	requireLedgerSeq(t, handle, 3)
	requireLinkTokenRows(t, handle, nil)
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, unattributed, 2, Tokens{}))

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	assertNoNegative("after relink")
	requireLedgerSeq(t, handle, 4)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(9, 1, day, 2, Tokens{}))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, 2, Tokens{}))
	env.stop()
}

// TestMigrationUpgradeFrom0005AddsRecomputeAffectedIndexes checks the affected-request indexes are added when upgrading the previous schema version without changing stored events.
func TestMigrationUpgradeFrom0005AddsRecomputeAffectedIndexes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0005_recompute_numeric_summaries.sql"))
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	runID := seedBackfillRun(t, old, 1, at)
	if err := old.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id)
		 VALUES (?, 1, 'api_request', 1, ?, ?, '{"input_tokens":10}', 'a1', 'wf1', 'link', 7)`,
		runID, normalizeTime(at), normalizeTime(at),
	).Error; err != nil {
		t.Fatalf("seed attributed event: %v", err)
	}
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))
	var applied []string
	if err := handle.Raw(
		`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, telemetryMigrationsModuleName,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql", "0004_backfill_tool_failures.sql", "0005_recompute_numeric_summaries.sql", "0006_recompute_affected_indexes.sql", "0007_normalize_request_counts.sql", "0008_replay_minutes.sql"}
	if !slices.Equal(applied, wantApplied) {
		t.Fatalf("applied migrations = %v, want %v", applied, wantApplied)
	}
	for index, want := range map[string][]string{
		"idx_telemetry_events_name_agent_id_id":           {"name", "agent_id", "id"},
		"idx_telemetry_events_name_workflow_run_id_id":    {"name", "workflow_run_id", "id"},
		"idx_telemetry_events_run_agent_name_id":          {"run_id", "agent_id", "name", "id"},
		"idx_telemetry_events_name_attributed_link_id_id": {"name", "attributed", "link_id", "id"},
	} {
		if got := tableIndexColumns(t, handle, index); !slices.Equal(got, want) {
			t.Errorf("index %s columns = %v, want %v", index, got, want)
		}
	}

	events := readEvents(t, handle)
	if len(events) != 1 || events[0].AgentID != "a1" || events[0].WorkflowRunID != "wf1" ||
		events[0].Attributed != link || events[0].LinkID != 7 {
		t.Errorf("upgraded events = %+v, want preserved attributed api_request", events)
	}
}

// TestMigrationUpgradeFrom0006NormalizesRequestCounts checks upgrading a 0006
// database moves each group's request count to its input token row, zeroes
// other types, inserts a zero-token input row when a group with positive
// requests has none, deletes zero-token zero-request rows and keeps token
// counts unchanged. Rerunning the migration leaves rows unchanged and drops
// its temporary tables.
func TestMigrationUpgradeFrom0006NormalizesRequestCounts(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0006_recompute_affected_indexes.sql"))

	day := "2026-12-26"
	linkTokenInsert := `INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`
	for _, row := range []struct {
		linkID    int64
		tokenType string
		tokens    int64
		requests  int64
	}{
		// All four types present with the same request count and nonzero tokens.
		{10, tokenTypeInput, 10, 4},
		{10, tokenTypeOutput, 5, 4},
		{10, tokenTypeCacheRead, 3, 4},
		{10, tokenTypeCacheCreation, 2, 4},
		// All four types present with the same request count and zero-token
		// non-input types left behind by the old row deletion rule.
		{11, tokenTypeInput, 10, 4},
		{11, tokenTypeOutput, 0, 4},
		{11, tokenTypeCacheRead, 0, 4},
		{11, tokenTypeCacheCreation, 0, 4},
		// Only an output row with a positive request count.
		{12, tokenTypeOutput, 7, 3},
		// Only a cache_read row with zero requests.
		{13, tokenTypeCacheRead, 5, 0},
		// Four zero-token rows carrying a positive request count.
		{14, tokenTypeInput, 0, 2},
		{14, tokenTypeOutput, 0, 2},
		{14, tokenTypeCacheRead, 0, 2},
		{14, tokenTypeCacheCreation, 0, 2},
		// Dirty group whose rows disagree; the maximum wins.
		{15, tokenTypeInput, 1, 2},
		{15, tokenTypeOutput, 2, 5},
		{15, tokenTypeCacheRead, 3, 1},
		{15, tokenTypeCacheCreation, 4, 3},
		// All-zero rows are deleted.
		{16, tokenTypeInput, 0, 0},
		{16, tokenTypeOutput, 0, 0},
		// Input-only row with zero requests keeps its nonzero tokens.
		{17, tokenTypeInput, 8, 0},
	} {
		if err := old.Exec(linkTokenInsert, row.linkID, 1, day, row.tokenType, row.tokens, row.requests).Error; err != nil {
			t.Fatalf("seed link token %d/%s: %v", row.linkID, row.tokenType, err)
		}
	}

	dailySplitInsert := `INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`
	for _, row := range []struct {
		sid        int64
		attributed string
		tokenType  string
		tokens     int64
		requests   int64
	}{
		{1, link, tokenTypeInput, 10, 4},
		{1, link, tokenTypeOutput, 5, 4},
		{1, link, tokenTypeCacheRead, 3, 4},
		{1, link, tokenTypeCacheCreation, 2, 4},
		{1, overhead, tokenTypeInput, 10, 4},
		{1, overhead, tokenTypeOutput, 0, 4},
		{1, overhead, tokenTypeCacheRead, 0, 4},
		{1, overhead, tokenTypeCacheCreation, 0, 4},
		{2, unattributed, tokenTypeOutput, 7, 3},
		{3, unattributed, tokenTypeCacheRead, 5, 0},
		{4, unattributed, tokenTypeInput, 0, 2},
		{4, unattributed, tokenTypeOutput, 0, 2},
		{4, unattributed, tokenTypeCacheRead, 0, 2},
		{4, unattributed, tokenTypeCacheCreation, 0, 2},
		{5, link, tokenTypeInput, 1, 2},
		{5, link, tokenTypeOutput, 2, 5},
		{5, link, tokenTypeCacheRead, 3, 1},
		{5, link, tokenTypeCacheCreation, 4, 3},
		{6, overhead, tokenTypeInput, 0, 0},
		{6, overhead, tokenTypeOutput, 0, 0},
		{7, overhead, tokenTypeInput, 8, 0},
	} {
		if err := old.Exec(dailySplitInsert, row.sid, day, row.attributed, row.tokenType, row.tokens, row.requests).Error; err != nil {
			t.Fatalf("seed daily split %d/%s/%s: %v", row.sid, row.attributed, row.tokenType, err)
		}
	}
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))
	var applied []string
	if err := handle.Raw(
		`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, telemetryMigrationsModuleName,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql", "0004_backfill_tool_failures.sql", "0005_recompute_numeric_summaries.sql", "0006_recompute_affected_indexes.sql", "0007_normalize_request_counts.sql", "0008_replay_minutes.sql"}
	if !slices.Equal(applied, wantApplied) {
		t.Fatalf("applied migrations = %v, want %v", applied, wantApplied)
	}
	var migrationCount int64
	if err := handle.Raw(
		`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
		telemetryMigrationsModuleName, "0007_normalize_request_counts.sql",
	).Scan(&migrationCount).Error; err != nil {
		t.Fatalf("count 0007 migration records: %v", err)
	}
	if migrationCount != 1 {
		t.Fatalf("0007 migration records = %d, want 1", migrationCount)
	}

	wantLinkTokens := append(
		linkTokenRowsFor(10, 1, day, 4, Tokens{Input: 10, Output: 5, CacheRead: 3, CacheCreation: 2}),
		linkTokenRowsFor(11, 1, day, 4, Tokens{Input: 10})...,
	)
	wantLinkTokens = append(wantLinkTokens, linkTokenRowsFor(12, 1, day, 3, Tokens{Output: 7})...)
	wantLinkTokens = append(wantLinkTokens, linkTokenRowsFor(13, 1, day, 0, Tokens{CacheRead: 5})...)
	wantLinkTokens = append(wantLinkTokens, linkTokenRowsFor(14, 1, day, 2, Tokens{})...)
	wantLinkTokens = append(wantLinkTokens, linkTokenRowsFor(15, 1, day, 5, Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4})...)
	wantLinkTokens = append(wantLinkTokens, linkTokenRowsFor(17, 1, day, 0, Tokens{Input: 8})...)
	requireLinkTokenRows(t, handle, wantLinkTokens)

	wantDailySplit := append(
		dailySplitRowsFor(1, day, link, 4, Tokens{Input: 10, Output: 5, CacheRead: 3, CacheCreation: 2}),
		dailySplitRowsFor(1, day, overhead, 4, Tokens{Input: 10})...,
	)
	wantDailySplit = append(wantDailySplit, dailySplitRowsFor(2, day, unattributed, 3, Tokens{Output: 7})...)
	wantDailySplit = append(wantDailySplit, dailySplitRowsFor(3, day, unattributed, 0, Tokens{CacheRead: 5})...)
	wantDailySplit = append(wantDailySplit, dailySplitRowsFor(4, day, unattributed, 2, Tokens{})...)
	wantDailySplit = append(wantDailySplit, dailySplitRowsFor(5, day, link, 5, Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4})...)
	wantDailySplit = append(wantDailySplit, dailySplitRowsFor(7, day, overhead, 0, Tokens{Input: 8})...)
	requireDailySplitRows(t, handle, wantDailySplit)

	if err := handle.Exec(loadMigrationFiles(t)["0007_normalize_request_counts.sql"]).Error; err != nil {
		t.Fatalf("rerun request count migration: %v", err)
	}
	requireLinkTokenRows(t, handle, wantLinkTokens)
	requireDailySplitRows(t, handle, wantDailySplit)
	var tempTables int64
	if err := handle.Raw(
		`SELECT COUNT(*) FROM sqlite_temp_master WHERE type = 'table' AND name LIKE '_telemetry_%'`,
	).Scan(&tempTables).Error; err != nil {
		t.Fatalf("count temporary tables: %v", err)
	}
	if tempTables != 0 {
		t.Errorf("temporary request count tables = %d, want 0", tempTables)
	}
}

// replayMinutesFromRaw computes the expected telemetry_minutes rows from the
// raw events and points in handle with the per-record replay accounting:
// requestTokens and attrSuccess on decoded attributes, attributes that do not
// decode counting only as records and by name, and token sums saturating at the
// int64 limits.
func replayMinutesFromRaw(t *testing.T, handle *gorm.DB) []minuteRow {
	t.Helper()
	type key struct {
		sid    session.SessionID
		minute int64
	}
	rows := make(map[key]*minuteRow)
	rowAt := func(sid session.SessionID, at time.Time) *minuteRow {
		k := key{sid: sid, minute: at.Unix() / 60}
		row, ok := rows[k]
		if !ok {
			row = &minuteRow{SessionID: sid, Minute: k.minute}
			rows[k] = row
		}
		row.Records++
		return row
	}
	for _, event := range readEvents(t, handle) {
		row := rowAt(event.SessionID, event.At)
		attrs, err := decodeAttrs(event.Attrs)
		if err != nil {
			attrs = nil
		}
		switch event.Name {
		case "api_request":
			row.Requests++
			tokens := requestTokens(attrs)
			row.InputTokens = addInt64Saturating(row.InputTokens, tokens.Input)
			row.OutputTokens = addInt64Saturating(row.OutputTokens, tokens.Output)
			row.CacheReadTokens = addInt64Saturating(row.CacheReadTokens, tokens.CacheRead)
			row.CacheCreationTokens = addInt64Saturating(row.CacheCreationTokens, tokens.CacheCreation)
		case "api_error":
			row.Errors++
		case "tool_result":
			row.ToolCalls++
			if success, ok := attrSuccess(attrs, "success"); ok && !success {
				row.ToolFailures++
			}
		case "compaction":
			row.Compactions++
		case "subagent_completed":
			row.Subagents++
		}
	}
	for _, point := range readPoints(t, handle) {
		row := rowAt(point.SessionID, point.At)
		if point.Metric == "claude_code.active_time.total" {
			row.ActiveSeconds += point.Value
		}
	}
	out := make([]minuteRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	sortMinuteRows(out)
	return out
}

// TestMigrationUpgradeFrom0007BackfillsReplayMinutes checks upgrading a 0007
// database fills telemetry_minutes from the retained raw events and points with
// the per-record replay accounting, including JSON-number-only and rounded
// tokens, out-of-range tokens, saturated sums, success parsing and attributes
// that are not JSON objects, and that rebuilding again leaves the rows unchanged.
func TestMigrationUpgradeFrom0007BackfillsReplayMinutes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openTelemetryMigrationsAt(t, path, telemetryMigrationsThrough(t, "0007_normalize_request_counts.sql"))

	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	minute := base.Unix() / 60
	at := func(d time.Duration) time.Time { return base.Add(d) }
	run1 := seedBackfillRun(t, old, 1, base)
	run2 := seedBackfillRun(t, old, 2, base)
	events := []struct {
		run, sid int64
		name     string
		at       time.Time
		attrs    string
	}{
		{run1, 1, "api_request", at(0), `{"input_tokens":10,"output_tokens":2.5,"cache_read_tokens":"7","cache_creation_tokens":1e19}`},
		{run1, 1, "api_request", at(10 * time.Second), `{"input_tokens":-2.5,"output_tokens":0.49999999999999994,"cache_read_tokens":9223372036854775807,"cache_creation_tokens":9007199254740993}`},
		{run1, 1, "api_request", at(20 * time.Second), `{"input_tokens":1.5,"output_tokens":-1e19,"cache_read_tokens":true,"cache_creation_tokens":null}`},
		{run1, 1, "api_error", at(21 * time.Second), `{"status_code":"500"}`},
		{run1, 1, "tool_result", at(22 * time.Second), `{"tool_name":"Bash","success":false}`},
		{run1, 1, "tool_result", at(23 * time.Second), `{"tool_name":"Bash","success":"false"}`},
		{run1, 1, "tool_result", at(24 * time.Second), `{"tool_name":"Bash","success":0}`},
		{run1, 1, "tool_result", at(25 * time.Second), `{"tool_name":"Bash","success":"False"}`},
		{run1, 1, "tool_result", at(26 * time.Second), `{"tool_name":"Read"}`},
		{run1, 1, "compaction", at(27 * time.Second), `{"trigger":"auto"}`},
		{run1, 1, "subagent_completed", at(28 * time.Second), `{"duration_ms":5}`},
		{run1, 1, "user_prompt", at(29 * time.Second), `{"prompt_length":3}`},
		{run1, 1, "tool_decision", at(30 * time.Second), `{"decision":"accept"}`},
		{run1, 1, "api_request", at(31 * time.Second), `{"input_tokens":`},
		{run1, 1, "tool_result", at(32 * time.Second), `["success",false]`},
		{run1, 1, "api_request", at(time.Minute - time.Millisecond), `{"input_tokens":4}`},
		{run1, 1, "api_request", at(time.Minute), `{"input_tokens":5,"output_tokens":6,"cache_read_tokens":7,"cache_creation_tokens":8}`},
		{run1, 1, "api_request", at(3 * time.Minute), `{"input_tokens":9223372036854774784,"output_tokens":-9223372036854775808}`},
		{run1, 1, "api_request", at(3*time.Minute + time.Second), `{"input_tokens":9223372036854774784,"output_tokens":-9223372036854775808}`},
		{run2, 2, "api_request", at(30 * time.Second), `{"input_tokens":100,"output_tokens":1,"cache_read_tokens":2,"cache_creation_tokens":3}`},
		{run2, 2, "tool_result", at(31 * time.Second), `{"tool_name":"Bash","success":false}`},
	}
	for i, event := range events {
		seedBackfillEvent(t, old, event.run, event.sid, int64(i+1), event.name, event.at, event.attrs)
	}
	points := []struct {
		run, sid int64
		metric   string
		at       time.Time
		value    float64
		attrs    string
	}{
		{run1, 1, "claude_code.active_time.total", at(5 * time.Second), 1.25, `{"type":"user"}`},
		{run1, 1, "claude_code.active_time.total", at(50 * time.Second), 2.5, `{"type":"cli"}`},
		{run1, 1, "claude_code.token.usage", at(55 * time.Second), 100, `{"model":"m","type":"input"}`},
		{run1, 1, "claude_code.commit.count", at(5 * time.Minute), 1, `{}`},
		{run2, 2, "claude_code.active_time.total", at(time.Minute + 30*time.Second), 0.1, `{"type":"user"}`},
		{run2, 2, "claude_code.active_time.total", at(time.Minute + 31*time.Second), 0.2, `{"type":"user"}`},
	}
	for i, point := range points {
		if err := old.Exec(
			`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			point.run, point.sid, point.metric, normalizeTime(base), normalizeTime(point.at), point.value, point.attrs,
			attrsHash(fmt.Sprintf("%s-%d", point.attrs, i)),
		).Error; err != nil {
			t.Fatalf("seed point %d: %v", i, err)
		}
	}
	closeOld()

	handle, _ := openTelemetryMigrationsAt(t, path, loadMigrationFiles(t))
	var migrationCount int64
	if err := handle.Raw(
		`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
		telemetryMigrationsModuleName, "0008_replay_minutes.sql",
	).Scan(&migrationCount).Error; err != nil {
		t.Fatalf("count 0008 migration records: %v", err)
	}
	if migrationCount != 1 {
		t.Fatalf("0008 migration records = %d, want 1", migrationCount)
	}

	want := []minuteRow{
		{
			SessionID: 1, Minute: minute, Records: 19, Requests: 5, Errors: 1, ToolCalls: 6, ToolFailures: 2,
			Compactions: 1, Subagents: 1, InputTokens: 13, OutputTokens: 3, CacheCreationTokens: 9007199254740992,
			ActiveSeconds: 3.75,
		},
		{SessionID: 1, Minute: minute + 1, Records: 1, Requests: 1, InputTokens: 5, OutputTokens: 6, CacheReadTokens: 7, CacheCreationTokens: 8},
		{SessionID: 1, Minute: minute + 3, Records: 2, Requests: 2, InputTokens: math.MaxInt64, OutputTokens: math.MinInt64},
		{SessionID: 1, Minute: minute + 5, Records: 1},
		{SessionID: 2, Minute: minute, Records: 2, Requests: 1, ToolCalls: 1, ToolFailures: 1, InputTokens: 100, OutputTokens: 1, CacheReadTokens: 2, CacheCreationTokens: 3},
		{SessionID: 2, Minute: minute + 1, Records: 2, ActiveSeconds: 0.3},
	}
	requireMinuteRows(t, "per-record reference", replayMinutesFromRaw(t, handle), want)
	requireMinuteRows(t, "upgraded", readMinutes(t, handle), want)

	if err := dbtx.Write(context.Background(), handle, RebuildReplayMinutes); err != nil {
		t.Fatalf("RebuildReplayMinutes: %v", err)
	}
	requireMinuteRows(t, "rebuilt", readMinutes(t, handle), want)
}
