package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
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
)

const telemetryMigrationsModuleName = "test-telemetry-migrations"

type telemetryFixedDSN struct {
	dsn string
}

func (r telemetryFixedDSN) Decode(path string, into any) error {
	if path != sqlite.ConfigNamespace {
		return fmt.Errorf("fixed DSN: configuration path %q is not the SQLite database configuration", path)
	}
	value := reflect.ValueOf(into)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("fixed DSN: configuration target for %q is not a non-nil pointer", path)
	}
	field := value.Elem().FieldByName("DSN")
	if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.String {
		return fmt.Errorf("fixed DSN: configuration target for %q has no settable DSN field", path)
	}
	field.SetString(r.dsn)
	return nil
}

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
	reg.Supply(telemetryFixedDSN{dsn: dbtx.DSN(path)}, config.ModuleName)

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

	wantForeignKeys := map[string]map[string]string{
		"telemetry_events":      {"run_id": "telemetry_runs.id"},
		"telemetry_points":      {"run_id": "telemetry_runs.id"},
		"telemetry_agents":      {"run_id": "telemetry_runs.id"},
		"telemetry_link_tokens": {},
		"telemetry_daily_split": {},
		"telemetry_state":       {},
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
		"idx_telemetry_events_name_id",
		"idx_telemetry_events_received_at",
		"idx_telemetry_events_session_at",
		"idx_telemetry_events_workflow_run_id",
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
		"idx_telemetry_agents_agent_id":        {"agent_id"},
		"idx_telemetry_agents_run_parent":      {"run_id", "parent_agent_id"},
		"idx_telemetry_agents_workflow_run_id": {"workflow_run_id"},
		"idx_telemetry_events_agent_id":        {"agent_id"},
		"idx_telemetry_events_name_id":         {"name", "id"},
		"idx_telemetry_events_workflow_run_id": {"workflow_run_id"},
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
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql"}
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
	wantApplied := []string{"0001_telemetry.sql", "0002_agent_attribution.sql", "0003_recompute_indexes.sql"}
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
