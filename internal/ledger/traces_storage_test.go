package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type traceColumnInfo struct {
	Name    string `gorm:"column:name"`
	NotNull int    `gorm:"column:notnull"`
	PK      int    `gorm:"column:pk"`
}

func traceTableColumns(t *testing.T, db *gorm.DB, table string) []traceColumnInfo {
	t.Helper()
	var columns []traceColumnInfo
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA table_info("` + table + `")`).Scan(&columns).Error
	}); err != nil {
		t.Fatalf("reading columns of %s: %v", table, err)
	}
	return columns
}

func traceForeignKeys(t *testing.T, db *gorm.DB, table string) map[string]string {
	t.Helper()
	var keys []struct {
		Table string `gorm:"column:table"`
		From  string `gorm:"column:from"`
		To    string `gorm:"column:to"`
	}
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA foreign_key_list("` + table + `")`).Scan(&keys).Error
	}); err != nil {
		t.Fatalf("reading foreign keys of %s: %v", table, err)
	}
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		out[key.From] = key.Table + "." + key.To
	}
	return out
}

func traceIndexColumns(t *testing.T, db *gorm.DB, index string) []string {
	t.Helper()
	var columns []struct {
		Seqno int    `gorm:"column:seqno"`
		Name  string `gorm:"column:name"`
	}
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA index_info("` + index + `")`).Scan(&columns).Error
	}); err != nil {
		t.Fatalf("reading index %s columns: %v", index, err)
	}
	out := make([]string, len(columns))
	for i, column := range columns {
		if column.Seqno != i {
			t.Fatalf("index %s column %d has seqno %d, want %d", index, i, column.Seqno, i)
		}
		out[i] = column.Name
	}
	return out
}

func traceTestExec(t *testing.T, db *gorm.DB, query string, args ...any) error {
	t.Helper()
	return dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Exec(query, args...).Error
	})
}

func traceTestItem(t *testing.T, f *fixture, project external.ProjectID, kind Kind, issue int) ItemID {
	t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: fmt.Sprintf("trace %s %d", kind, issue)}
	if kind == KindUnit && issue != 0 {
		value := issue
		row.Issue = &value
	}
	return queryAddItem(t, f, row)
}

func traceTestEvent(t *testing.T, f *fixture, e newEvent) EventID {
	t.Helper()
	return f.event(t, "", e)
}

func traceTestTraceRow(t *testing.T, f *fixture, event EventID, item ItemID, state, detail string, tracedAt *time.Time) {
	t.Helper()
	row := originTraceRow{EventID: event, ItemID: item, State: state, Detail: detail, TracedAt: tracedAt}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating origin trace row: %v", err)
	}
}

func traceTestFixRow(t *testing.T, f *fixture, event EventID, commit, state, detail string, timeouts int, tracedAt *time.Time) {
	t.Helper()
	row := originTraceFixRow{
		EventID: event, FixCommit: commit, State: state, Detail: detail,
		Timeouts: timeouts, TracedAt: tracedAt,
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating origin trace fix row: %v", err)
	}
}

func traceTestLineRow(t *testing.T, f *fixture, event EventID, fix, commit string, origin *ItemID, lines int) {
	t.Helper()
	row := originTraceLineRow{EventID: event, FixCommit: fix, Commit: commit, OriginItemID: origin, Lines: lines}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating origin trace line row: %v", err)
	}
}

func traceTestRows(t *testing.T, db *gorm.DB, table string, event EventID) int64 {
	t.Helper()
	var count int64
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Table(table).Where("event_id = ?", event).Count(&count).Error
	}); err != nil {
		t.Fatalf("counting %s for event %d: %v", table, event, err)
	}
	return count
}

// TestTraceTablesBuiltWithConstraints checks the 0009 tables, columns,
// uniqueness, foreign keys, defaults and indexes.
func TestTraceTablesBuiltWithConstraints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	if got := (originTraceRow{}).TableName(); got != "origin_traces" {
		t.Fatalf("originTraceRow table name = %q, want origin_traces", got)
	}
	if got := (originTraceFixRow{}).TableName(); got != "origin_trace_fixes" {
		t.Fatalf("originTraceFixRow table name = %q, want origin_trace_fixes", got)
	}
	if got := (originTraceLineRow{}).TableName(); got != "origin_trace_lines" {
		t.Fatalf("originTraceLineRow table name = %q, want origin_trace_lines", got)
	}

	wantColumns := map[string][]traceColumnInfo{
		"origin_traces": {
			{Name: "event_id", NotNull: 1, PK: 1},
			{Name: "item_id", NotNull: 1},
			{Name: "state", NotNull: 1},
			{Name: "detail", NotNull: 1},
			{Name: "traced_at"},
		},
		"origin_trace_fixes": {
			{Name: "event_id", NotNull: 1},
			{Name: "fix_commit", NotNull: 1},
			{Name: "state", NotNull: 1},
			{Name: "detail", NotNull: 1},
			{Name: "timeouts", NotNull: 1},
			{Name: "traced_at"},
		},
		"origin_trace_lines": {
			{Name: "event_id", NotNull: 1},
			{Name: "fix_commit", NotNull: 1},
			{Name: "commit", NotNull: 1},
			{Name: "origin_item_id"},
			{Name: "lines", NotNull: 1},
		},
	}
	for table, want := range wantColumns {
		got := traceTableColumns(t, f.db, table)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("columns of %s = %+v, want %+v", table, got, want)
		}
	}

	wantForeignKeys := map[string]map[string]string{
		"origin_traces":      {"event_id": "events.id", "item_id": "items.id"},
		"origin_trace_fixes": {"event_id": "events.id"},
		"origin_trace_lines": {"event_id": "events.id", "origin_item_id": "items.id"},
	}
	for table, want := range wantForeignKeys {
		if got := traceForeignKeys(t, f.db, table); !reflect.DeepEqual(got, want) {
			t.Errorf("foreign keys of %s = %v, want %v", table, got, want)
		}
	}

	var indexSQL string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`, "idx_origin_traces_pending").
			Scan(&indexSQL).Error
	}); err != nil {
		t.Fatalf("reading partial index definition: %v", err)
	}
	if !strings.Contains(indexSQL, "WHERE state = 'pending'") {
		t.Errorf("idx_origin_traces_pending definition = %q, want partial predicate on pending", indexSQL)
	}
	if got := traceIndexColumns(t, f.db, "idx_origin_traces_item"); !reflect.DeepEqual(got, []string{"item_id"}) {
		t.Errorf("idx_origin_traces_item columns = %v, want [item_id]", got)
	}
	if got := traceIndexColumns(t, f.db, "idx_origin_traces_pending"); !reflect.DeepEqual(got, []string{"state"}) {
		t.Errorf("idx_origin_traces_pending columns = %v, want [state]", got)
	}
	for query, wantIndex := range map[string]string{
		"SELECT event_id FROM origin_traces WHERE item_id = 101":     "idx_origin_traces_item",
		"SELECT event_id FROM origin_traces WHERE state = 'pending'": "idx_origin_traces_pending",
	} {
		var plans []struct {
			Detail string `gorm:"column:detail"`
		}
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Raw("EXPLAIN QUERY PLAN " + query).Scan(&plans).Error
		}); err != nil {
			t.Fatalf("explaining %q: %v", query, err)
		}
		indexed := false
		var details []string
		for _, plan := range plans {
			details = append(details, plan.Detail)
			if strings.Contains(plan.Detail, wantIndex) {
				indexed = true
			}
		}
		if !indexed {
			t.Errorf("plan for %q = %v, want index %s", query, details, wantIndex)
		}
	}

	project := f.external.addProject("example/app")
	item := traceTestItem(t, f, project, KindUnit, 10)
	other := traceTestItem(t, f, project, KindUnit, 11)
	event := traceTestEvent(t, f, newEvent{Item: item, Event: EventCreated})
	otherEvent := traceTestEvent(t, f, newEvent{Item: item, Event: EventReplanned, Note: "other"})
	at := f.clock.Now()

	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_traces (event_id, item_id, state, detail, traced_at) VALUES (?, ?, 'pending', '', ?)`,
		event, item, at); err != nil {
		t.Fatalf("inserting origin trace: %v", err)
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_traces (event_id, item_id, state, detail) VALUES (?, ?, 'ready', '')`,
		event, item); err == nil {
		t.Fatal("inserting a duplicate origin trace event succeeded")
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_traces (event_id, item_id, state, detail) VALUES (999999, ?, 'pending', '')`,
		item); !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Errorf("origin trace with missing event error = %v, want foreign key violation", err)
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_traces (event_id, item_id, state, detail) VALUES (?, 999999, 'pending', '')`,
		otherEvent); !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Errorf("origin trace with missing item error = %v, want foreign key violation", err)
	}

	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_fixes (event_id, fix_commit, state) VALUES (?, 'fix-1', 'untried')`, event); err != nil {
		t.Fatalf("inserting origin trace fix: %v", err)
	}
	var fix originTraceFixRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ? AND fix_commit = ?", event, "fix-1").First(&fix).Error
	}); err != nil {
		t.Fatalf("reading origin trace fix: %v", err)
	}
	if fix.Detail != "" || fix.Timeouts != 0 || fix.TracedAt != nil {
		t.Errorf("default origin trace fix = %+v, want empty detail, zero timeouts and nil traced_at", fix)
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_fixes (event_id, fix_commit, state) VALUES (?, 'fix-1', 'ready')`, event); err == nil {
		t.Fatal("inserting a duplicate (event_id, fix_commit) fix succeeded")
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_fixes (event_id, fix_commit, state, timeouts) VALUES (?, 'fix-negative', 'pending', -1)`, event); err == nil {
		t.Fatal("inserting a negative timeout count succeeded")
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_fixes (event_id, fix_commit, state) VALUES (999999, 'fix-1', 'untried')`); !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Errorf("fix with missing event error = %v, want foreign key violation", err)
	}

	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_lines (event_id, fix_commit, "commit", origin_item_id, lines) VALUES (?, 'fix-1', 'write-1', ?, 3)`,
		event, other); err != nil {
		t.Fatalf("inserting origin trace line: %v", err)
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_lines (event_id, fix_commit, "commit", origin_item_id, lines) VALUES (?, 'fix-1', 'write-2', NULL, 2)`,
		event); err != nil {
		t.Fatalf("inserting origin trace line without origin item: %v", err)
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_lines (event_id, fix_commit, "commit", lines) VALUES (?, 'fix-1', 'write-1', 1)`, event); err == nil {
		t.Fatal("inserting a duplicate (event_id, fix_commit, commit) line succeeded")
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_lines (event_id, fix_commit, "commit", lines) VALUES (999999, 'fix-1', 'write-3', 1)`); !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Errorf("line with missing event error = %v, want foreign key violation", err)
	}
	if err := traceTestExec(t, f.db,
		`INSERT INTO origin_trace_lines (event_id, fix_commit, "commit", origin_item_id, lines) VALUES (?, 'fix-1', 'write-3', 999999, 1)`,
		event); !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Errorf("line with missing origin item error = %v, want foreign key violation", err)
	}
}

// TestTraceMigrationOriginsFrom checks new installs and 0008 upgrades create
// the trace tables and record origins-from once.
func TestTraceMigrationOriginsFrom(t *testing.T) {
	t.Parallel()

	t.Run("fresh database", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		var originsFrom ItemID
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var readErr error
			originsFrom, readErr = f.svc.OriginsFrom(tx)
			return readErr
		})
		if err != nil {
			t.Fatalf("OriginsFrom on fresh database: %v", err)
		}
		if originsFrom != 0 {
			t.Fatalf("OriginsFrom on fresh database = %d, want 0", originsFrom)
		}
		var positions []positionRow
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Where("name = ?", originsFromPosition).Find(&positions).Error
		}); err != nil {
			t.Fatalf("reading origins-from position row: %v", err)
		}
		if len(positions) != 1 || positions[0].Seq != 0 {
			t.Fatalf("origins-from position rows = %+v, want one row with seq 0", positions)
		}
	})

	t.Run("upgrade from 0008", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0008_introduced_by.sql"))
		var before int64
		if err := dbtx.Read(t.Context(), old, func(tx *gorm.DB) error {
			return tx.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('origin_traces', 'origin_trace_fixes', 'origin_trace_lines')`).Scan(&before).Error
		}); err != nil {
			t.Fatalf("checking pre-upgrade trace tables: %v", err)
		}
		if before != 0 {
			t.Fatalf("trace tables before upgrade = %d, want 0", before)
		}
		at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		if err := old.Exec(`INSERT INTO items (id, project_id, kind, title, branch, issue) VALUES (3, 7, 'unit', 'three', '', 12)`).Error; err != nil {
			t.Fatalf("seeding item 3: %v", err)
		}
		if err := old.Exec(`INSERT INTO items (id, project_id, kind, title, branch) VALUES (9, 7, 'unit', 'nine', 'feature/old')`).Error; err != nil {
			t.Fatalf("seeding item 9: %v", err)
		}
		if err := old.Exec(`INSERT INTO events (id, item_id, position, at, event) VALUES (4, 9, 1, ?, 'created')`, at).Error; err != nil {
			t.Fatalf("seeding event 4: %v", err)
		}
		closeOld()

		clk := testclock.New(at)
		db, closeDB := openMigrationsAt(t, path, Module(Options{Clock: clk}))
		wantMigrations := []string{
			"0001_create.sql", "0002_events_commit_at.sql", "0003_reported_content.sql",
			"0004_event_sizes.sql", "0005_waits.sql", "0006_metrics_project_at.sql",
			"0007_agent_links.sql", "0008_introduced_by.sql", "0009_origin_traces.sql",
			"0010_event_changes.sql", "0011_pending_session.sql", "0012_wait_host_load.sql",
		}
		if got := metricsAppliedMigrations(t, db); !reflect.DeepEqual(got, wantMigrations) {
			t.Fatalf("upgraded migrations = %v, want %v", got, wantMigrations)
		}
		var itemCount, eventCount int64
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			if err := tx.Table("items").Count(&itemCount).Error; err != nil {
				return err
			}
			return tx.Table("events").Count(&eventCount).Error
		}); err != nil {
			t.Fatalf("reading upgraded items and events: %v", err)
		}
		if itemCount != 2 || eventCount != 1 {
			t.Fatalf("upgraded rows = %d items, %d events, want 2 and 1", itemCount, eventCount)
		}
		upgradedSvc := newService(db, nil, nil, clk)
		var originsFrom ItemID
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			var err error
			originsFrom, err = upgradedSvc.OriginsFrom(tx)
			return err
		}); err != nil {
			t.Fatalf("OriginsFrom after upgrade: %v", err)
		}
		if originsFrom != 9 {
			t.Fatalf("OriginsFrom after upgrade = %d, want 9", originsFrom)
		}
		for _, table := range []string{"origin_traces", "origin_trace_fixes", "origin_trace_lines"} {
			var count int64
			if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
				return tx.Table(table).Count(&count).Error
			}); err != nil {
				t.Fatalf("counting upgraded %s: %v", table, err)
			}
			if count != 0 {
				t.Errorf("upgraded %s rows = %d, want 0", table, count)
			}
		}

		if err := db.Exec(`INSERT INTO items (id, project_id, kind, title, branch) VALUES (12, 7, 'unit', 'twelve', '')`).Error; err != nil {
			t.Fatalf("seeding item after upgrade: %v", err)
		}
		closeDB()
		db2, _ := openMigrationsAt(t, path, Module(Options{Clock: clk}))
		ext := newFakeExternal(t, db2)
		sessions := newFakeSessions(ext)

		startModule := func(label string) (*service, func()) {
			t.Helper()
			m := Module(Options{Clock: clk})
			reg := core.New()
			supply(t, reg, "test-db", (*speeddb.Database)(nil), testDatabase{handle: db2})
			supply(t, reg, "test-router", (*speedhttp.Router)(nil), newCapturingRouter(apiEndpoint))
			supply(t, reg, "test-external", (*external.Service)(nil), ext)
			supply(t, reg, "test-session", (*session.Service)(nil), sessions)
			instance, err := m.New(t.Context(), reg)
			if err != nil {
				t.Fatalf("%s module New: %v", label, err)
			}
			svc, ok := instance.(*service)
			if !ok || svc == nil {
				t.Fatalf("%s module New returned %T, want *service", label, instance)
			}
			if err := m.Init(t.Context(), reg, instance); err != nil {
				t.Fatalf("%s module Init: %v", label, err)
			}
			if err := m.Start(t.Context(), reg, instance); err != nil {
				t.Fatalf("%s module Start: %v", label, err)
			}
			traceWaitFor(t, label+" module idle", svc.Idle)
			return svc, func() {
				if err := m.Stop(t.Context(), reg, instance); err != nil {
					t.Errorf("%s module Stop: %v", label, err)
				}
			}
		}
		readOriginsFrom := func(svc *service) ItemID {
			t.Helper()
			var got ItemID
			if err := dbtx.Read(t.Context(), db2, func(tx *gorm.DB) error {
				var err error
				got, err = svc.OriginsFrom(tx)
				return err
			}); err != nil {
				t.Fatalf("OriginsFrom after module start: %v", err)
			}
			return got
		}

		svc, stop := startModule("first")
		if got := readOriginsFrom(svc); got != 9 {
			stop()
			t.Fatalf("OriginsFrom after first module start = %d, want 9", got)
		}
		if err := db2.Exec(`INSERT INTO items (id, project_id, kind, title, branch) VALUES (15, 7, 'unit', 'fifteen', '')`).Error; err != nil {
			stop()
			t.Fatalf("seeding item after module start: %v", err)
		}
		stop()

		restarted, stopRestarted := startModule("restarted")
		if got := readOriginsFrom(restarted); got != 9 {
			stopRestarted()
			t.Fatalf("OriginsFrom after restart = %d, want 9", got)
		}
		stopRestarted()
	})

	t.Run("empty 0008 upgrade", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		_, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0008_introduced_by.sql"))
		closeOld()
		clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
		db, _ := openMigrationsAt(t, path, Module(Options{Clock: clk}))
		svc := newService(db, nil, nil, clk)
		var originsFrom ItemID
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			var err error
			originsFrom, err = svc.OriginsFrom(tx)
			return err
		}); err != nil {
			t.Fatalf("OriginsFrom on empty upgrade: %v", err)
		}
		if originsFrom != 0 {
			t.Fatalf("OriginsFrom on empty upgrade = %d, want 0", originsFrom)
		}
	})
}

// TestOriginsFromReadsStoredPosition checks missing positions read as zero and
// query failures return an error.
func TestOriginsFromReadsStoredPosition(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := traceTestExec(t, f.db, `UPDATE ledger_positions SET seq = ? WHERE name = ?`, 17, originsFromPosition); err != nil {
		t.Fatalf("updating origins-from position: %v", err)
	}
	var got ItemID
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = f.svc.OriginsFrom(tx)
		return err
	}); err != nil {
		t.Fatalf("OriginsFrom stored position: %v", err)
	}
	if got != 17 {
		t.Fatalf("OriginsFrom stored position = %d, want 17", got)
	}
	if err := traceTestExec(t, f.db, `DELETE FROM ledger_positions WHERE name = ?`, originsFromPosition); err != nil {
		t.Fatalf("deleting origins-from position: %v", err)
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = f.svc.OriginsFrom(tx)
		return err
	}); err != nil {
		t.Fatalf("OriginsFrom missing position: %v", err)
	}
	if got != 0 {
		t.Fatalf("OriginsFrom missing position = %d, want 0", got)
	}
	if err := traceTestExec(t, f.db, `DROP TABLE ledger_positions`); err != nil {
		t.Fatalf("dropping ledger_positions: %v", err)
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = f.svc.OriginsFrom(tx)
		return err
	}); err == nil {
		t.Fatal("OriginsFrom after dropping ledger_positions returned no error")
	}
	if got != 0 {
		t.Fatalf("OriginsFrom after query failure = %d, want 0", got)
	}
}

// TestTracesReadOrderCurrentAndLines checks Traces ordering, Current,
// Lines filtering, Fixes ordering and time conversion.
func TestTracesReadOrderCurrentAndLines(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	itemA := traceTestItem(t, f, project, KindUnit, 21)
	itemB := traceTestItem(t, f, project, KindUnit, 22)
	itemC := traceTestItem(t, f, project, KindUnit, 23)

	traceTestEvent(t, f, newEvent{Item: itemA, Event: EventCreated})
	land1 := traceTestEvent(t, f, newEvent{Item: itemA, Event: EventLanded, Commit: "c1"})
	land2 := traceTestEvent(t, f, newEvent{Item: itemA, Event: EventLanded, Commit: "c2"})
	backfill := traceTestEvent(t, f, newEvent{Item: itemA, Event: EventLanded, Commit: "back", Before: land1})
	traceTestEvent(t, f, newEvent{Item: itemC, Event: EventCreated})
	landC := traceTestEvent(t, f, newEvent{Item: itemC, Event: EventLanded, Commit: "c3"})

	var positions []struct {
		ID       EventID `gorm:"column:id"`
		Position int     `gorm:"column:position"`
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT id, position FROM events WHERE item_id = ? ORDER BY position ASC`, itemA).Scan(&positions).Error
	}); err != nil {
		t.Fatalf("reading item event positions: %v", err)
	}
	if len(positions) != 4 || positions[1].ID != backfill || positions[2].ID != land1 || positions[3].ID != land2 {
		t.Fatalf("item event positions = %+v, want backfill, land1, land2 in positions 2-4", positions)
	}

	loc := time.FixedZone("UTC+8", 8*60*60)
	tReady := time.Date(2026, 2, 3, 12, 5, 6, 0, loc)
	tFixReady := time.Date(2026, 2, 3, 11, 5, 6, 0, loc)
	tFixUnavailable := time.Date(2026, 2, 3, 10, 5, 6, 0, loc)
	tAttempt := time.Date(2026, 2, 3, 9, 5, 6, 0, loc)
	tUnavailable := time.Date(2026, 2, 3, 8, 5, 6, 0, loc)

	traceTestTraceRow(t, f, backfill, itemA, TraceReady, "", &tReady)
	traceTestFixRow(t, f, backfill, "zzz", TraceUnavailable, "merge commit", 2, &tFixUnavailable)
	traceTestFixRow(t, f, backfill, "aaa", TraceReady, "", 0, &tFixReady)
	traceTestLineRow(t, f, backfill, "aaa", "unmatched", nil, 4)
	traceTestLineRow(t, f, backfill, "aaa", "same-self", &itemA, 5)
	traceTestLineRow(t, f, backfill, "aaa", "other-unit", &itemB, 2)

	traceTestTraceRow(t, f, land1, itemA, TracePending, "clone unreadable", &tAttempt)
	traceTestFixRow(t, f, land1, "u1", TraceFixUntried, "", 0, nil)
	traceTestFixRow(t, f, land1, "p1", TracePending, "clone unreadable", 1, &tAttempt)
	traceTestLineRow(t, f, land1, "p1", "pending-other", &itemB, 7)

	traceTestTraceRow(t, f, land2, itemA, TraceUnavailable, "timed out 3 times", &tUnavailable)
	traceTestFixRow(t, f, land2, "f2", TraceUnavailable, "timed out 3 times", 3, &tUnavailable)
	traceTestLineRow(t, f, land2, "f2", "unavailable-other", &itemB, 6)

	traceTestTraceRow(t, f, landC, itemC, TracePending, traceDetailFixUnknown, nil)

	var got map[ItemID][]OriginTrace
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = f.svc.Traces(tx, []ItemID{itemA, itemC, itemB, itemA, 999})
		return err
	}); err != nil {
		t.Fatalf("Traces: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Traces returned %d items, want 2: %+v", len(got), got)
	}
	if _, ok := got[itemB]; ok {
		t.Errorf("Traces included item %d with no trace", itemB)
	}
	if _, ok := got[999]; ok {
		t.Errorf("Traces included missing item 999")
	}
	tracesA := got[itemA]
	if len(tracesA) != 3 {
		t.Fatalf("Traces for item A = %d, want 3", len(tracesA))
	}
	if tracesA[0].Event != backfill || tracesA[1].Event != land1 || tracesA[2].Event != land2 {
		t.Fatalf("Traces item A events = %v, want backfill, land1, land2", []EventID{tracesA[0].Event, tracesA[1].Event, tracesA[2].Event})
	}
	if tracesA[0].Current || tracesA[1].Current || !tracesA[2].Current {
		t.Errorf("Traces item A Current = [%v %v %v], want [false false true]", tracesA[0].Current, tracesA[1].Current, tracesA[2].Current)
	}
	ready := tracesA[0]
	if ready.Event != backfill || ready.Item != itemA || ready.State != TraceReady || ready.Detail != "" {
		t.Errorf("ready trace = %+v, want ready backfill for item A", ready)
	}
	if !ready.TracedAt.Equal(tReady) || ready.TracedAt.Location() != time.UTC {
		t.Errorf("ready TracedAt = %v, want %v in UTC", ready.TracedAt, tReady.UTC())
	}
	wantFixes := []TraceFix{
		{Commit: "aaa", State: TraceReady, Detail: "", TracedAt: tFixReady.UTC()},
		{Commit: "zzz", State: TraceUnavailable, Detail: "merge commit", TracedAt: tFixUnavailable.UTC()},
	}
	if !reflect.DeepEqual(ready.Fixes, wantFixes) {
		t.Errorf("ready Fixes = %+v, want %+v", ready.Fixes, wantFixes)
	}
	wantLines := []TraceLine{
		{Fix: "aaa", Commit: "other-unit", Unit: itemB, Lines: 2},
		{Fix: "aaa", Commit: "unmatched", Unit: 0, Lines: 4},
	}
	if !reflect.DeepEqual(ready.Lines, wantLines) {
		t.Errorf("ready Lines = %+v, want %+v (self row excluded, unmatched kept)", ready.Lines, wantLines)
	}

	pending := tracesA[1]
	if pending.State != TracePending || pending.Detail != "clone unreadable" || !pending.TracedAt.Equal(tAttempt) {
		t.Errorf("pending trace = %+v, want pending with attempt time", pending)
	}
	if pending.TracedAt.Location() != time.UTC {
		t.Errorf("pending TracedAt location = %v, want UTC", pending.TracedAt.Location())
	}
	if pending.Lines == nil || len(pending.Lines) != 0 {
		t.Errorf("pending Lines = %#v, want non-nil empty slice", pending.Lines)
	}
	if len(pending.Fixes) != 2 || pending.Fixes[0].Commit != "p1" || pending.Fixes[1].Commit != "u1" {
		t.Errorf("pending Fixes = %+v, want p1 then u1", pending.Fixes)
	}
	if pending.Fixes[1].TracedAt != (time.Time{}) || pending.Fixes[1].Detail != "" {
		t.Errorf("untried fix = %+v, want zero time and empty detail", pending.Fixes[1])
	}

	unavailable := tracesA[2]
	if unavailable.State != TraceUnavailable || unavailable.Detail != "timed out 3 times" {
		t.Errorf("unavailable trace = %+v, want timed out 3 times", unavailable)
	}
	if unavailable.Lines == nil || len(unavailable.Lines) != 0 {
		t.Errorf("unavailable Lines = %#v, want non-nil empty slice", unavailable.Lines)
	}

	tracesC := got[itemC]
	if len(tracesC) != 1 || !tracesC[0].Current || tracesC[0].State != TracePending || tracesC[0].Detail != traceDetailFixUnknown {
		t.Errorf("Traces item C = %+v, want one current pending trace without fixes", tracesC)
	}
	if tracesC[0].Fixes == nil || len(tracesC[0].Fixes) != 0 || tracesC[0].Lines == nil || len(tracesC[0].Lines) != 0 {
		t.Errorf("Traces item C slices = %#v / %#v, want non-nil empty", tracesC[0].Fixes, tracesC[0].Lines)
	}

	var empty map[ItemID][]OriginTrace
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		empty, err = f.svc.Traces(tx, nil)
		return err
	}); err != nil {
		t.Fatalf("Traces(nil): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("Traces(nil) = %#v, want non-nil empty map", empty)
	}
}

// TestTraceReadIgnoresOriginsFrom checks Traces returns stored traces even when
// origins-from is at or beyond the traced item.
func TestTraceReadIgnoresOriginsFrom(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := traceTestItem(t, f, project, KindUnit, 31)
	traceTestEvent(t, f, newEvent{Item: item, Event: EventCreated})
	landed := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "c1"})
	at := f.clock.Now()
	traceTestTraceRow(t, f, landed, item, TraceReady, "", &at)
	traceTestFixRow(t, f, landed, "c1", TraceReady, "", 0, &at)

	readTraces := func() []OriginTrace {
		t.Helper()
		var got map[ItemID][]OriginTrace
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var err error
			got, err = f.svc.Traces(tx, []ItemID{item})
			return err
		}); err != nil {
			t.Fatalf("Traces: %v", err)
		}
		return got[item]
	}
	for _, position := range []ItemID{item, item + 100} {
		if err := traceTestExec(t, f.db, `UPDATE ledger_positions SET seq = ? WHERE name = ?`, int64(position), originsFromPosition); err != nil {
			t.Fatalf("setting origins-from to %d: %v", position, err)
		}
		var originsFrom ItemID
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var err error
			originsFrom, err = f.svc.OriginsFrom(tx)
			return err
		}); err != nil {
			t.Fatalf("OriginsFrom at %d: %v", position, err)
		}
		if originsFrom != position {
			t.Fatalf("OriginsFrom = %d, want %d", originsFrom, position)
		}
		traces := readTraces()
		if len(traces) != 1 || traces[0].Event != landed || traces[0].State != "ready" {
			t.Fatalf("Traces with origins-from %d = %+v, want stored ready trace for event %d", position, traces, landed)
		}
	}
}

// TestTracesSoftDeleteLaterLanding checks Traces hides a soft-deleted later
// landing and makes the earlier landing current.
func TestTracesSoftDeleteLaterLanding(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := traceTestItem(t, f, project, KindUnit, 61)
	traceTestEvent(t, f, newEvent{Item: item, Event: EventCreated})
	first := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "first"})
	second := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "second"})
	at := f.clock.Now()
	traceTestTraceRow(t, f, first, item, TracePending, traceDetailNotTraced, nil)
	traceTestFixRow(t, f, first, "fix-first", TraceFixUntried, "", 0, nil)
	traceTestTraceRow(t, f, second, item, TraceReady, "", &at)
	traceTestFixRow(t, f, second, "fix-second", TraceReady, "", 0, &at)

	readTraces := func() []OriginTrace {
		t.Helper()
		var out map[ItemID][]OriginTrace
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var err error
			out, err = f.svc.Traces(tx, []ItemID{item})
			return err
		}); err != nil {
			t.Fatalf("Traces: %v", err)
		}
		return out[item]
	}

	before := readTraces()
	if len(before) != 2 || before[0].Event != first || before[0].Current ||
		before[1].Event != second || !before[1].Current {
		t.Fatalf("traces before soft delete = %+v, want first not current and second current", before)
	}
	if err := traceTestExec(t, f.db, `UPDATE events SET deleted_at = ? WHERE id = ?`, at.Add(time.Minute), second); err != nil {
		t.Fatalf("soft-deleting later landing: %v", err)
	}
	if got := traceTestRows(t, f.db, "origin_traces", second); got != 1 {
		t.Fatalf("origin_traces rows for soft-deleted event %d = %d, want 1", second, got)
	}
	after := readTraces()
	if len(after) != 1 || after[0].Event != first || !after[0].Current {
		t.Fatalf("traces after soft delete = %+v, want only current landing %d", after, first)
	}
	if after[0].State != TracePending || after[0].Detail != traceDetailNotTraced || len(after[0].Fixes) != 1 ||
		after[0].Fixes[0].Commit != "fix-first" || after[0].Fixes[0].State != TraceFixUntried {
		t.Errorf("earlier trace after soft delete = %+v, want unchanged pending trace", after[0])
	}
}

// TestTracesFixTableQueryFailure checks a failure after traces load leaves no
// partial result.
func TestTracesFixTableQueryFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := traceTestItem(t, f, project, KindUnit, 31)
	traceTestEvent(t, f, newEvent{Item: item, Event: EventCreated})
	landed := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "c1"})
	traceTestTraceRow(t, f, landed, item, TracePending, traceDetailNotTraced, nil)
	if err := traceTestExec(t, f.db, `DROP TABLE origin_trace_fixes`); err != nil {
		t.Fatalf("dropping origin_trace_fixes: %v", err)
	}
	var got map[ItemID][]OriginTrace
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var readErr error
		got, readErr = f.svc.Traces(tx, []ItemID{item})
		return readErr
	})
	if err == nil {
		t.Fatal("Traces after dropping origin_trace_fixes returned no error")
	}
	if got != nil {
		t.Errorf("Traces after query failure = %+v, want nil", got)
	}
}

// TestTraceEligible checks eligibility by kind, issue and OriginsFrom.
func TestTraceEligible(t *testing.T) {
	t.Parallel()
	issue := 5
	zero := 0
	cases := []struct {
		name        string
		item        itemRow
		originsFrom ItemID
		want        bool
	}{
		{name: "unit after origins-from", item: itemRow{ID: 10, Kind: KindUnit, Issue: &issue}, originsFrom: 9, want: true},
		{name: "unit equal origins-from", item: itemRow{ID: 9, Kind: KindUnit, Issue: &issue}, originsFrom: 9, want: false},
		{name: "unit before origins-from", item: itemRow{ID: 8, Kind: KindUnit, Issue: &issue}, originsFrom: 9, want: false},
		{name: "unit without issue", item: itemRow{ID: 10, Kind: KindUnit}, originsFrom: 0, want: false},
		{name: "unit with zero issue", item: itemRow{ID: 10, Kind: KindUnit, Issue: &zero}, originsFrom: 0, want: false},
		{name: "task with issue", item: itemRow{ID: 10, Kind: KindTask, Issue: &issue}, originsFrom: 0, want: false},
		{name: "work item with issue", item: itemRow{ID: 10, Kind: KindWorkItem, Issue: &issue}, originsFrom: 0, want: false},
	}
	for _, tc := range cases {
		if got := traceEligible(tc.item, tc.originsFrom); got != tc.want {
			t.Errorf("%s: traceEligible = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestTraceLoadSegmentCommits checks segment commits load deterministically.
func TestTraceLoadSegmentCommits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := traceTestItem(t, f, project, KindUnit, 40)
	event := traceTestEvent(t, f, newEvent{Item: item, Event: EventBoarded, Commit: "tip", Base: "base"})
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		for _, commit := range []string{"bbb", "aaa"} {
			if err := tx.Create(&segmentCommitRow{EventID: event, Commit: commit}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding segment commits: %v", err)
	}
	var got []string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = loadSegmentCommits(tx, event)
		return err
	}); err != nil {
		t.Fatalf("loadSegmentCommits: %v", err)
	}
	if !reflect.DeepEqual(got, []string{"aaa", "bbb"}) {
		t.Fatalf("loadSegmentCommits = %v, want [aaa bbb]", got)
	}
	other := traceTestEvent(t, f, newEvent{Item: item, Event: EventReplanned, Note: "none"})
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = loadSegmentCommits(tx, other)
		return err
	}); err != nil {
		t.Fatalf("loadSegmentCommits without commits: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("loadSegmentCommits without commits = %#v, want non-nil empty slice", got)
	}
}

// TestInsertOriginTraceAndAddFixes checks trace creation and fix backfilling
// for both commit states and their idempotent boundaries.
func TestInsertOriginTraceAndAddFixes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := traceTestItem(t, f, project, KindUnit, 41)
	traceTestEvent(t, f, newEvent{Item: item, Event: EventCreated})
	noFixesEvent := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "l1"})
	withFixesEvent := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "l2"})
	existingFixesEvent := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "l3"})
	terminalEvent := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "l4"})
	missingEvent := traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "l5"})

	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := insertOriginTrace(tx, noFixesEvent, item, nil); err != nil {
			return err
		}
		if err := insertOriginTrace(tx, withFixesEvent, item, []string{"bbb", "aaa", "aaa", ""}); err != nil {
			return err
		}
		if err := insertOriginTrace(tx, existingFixesEvent, item, []string{"x1"}); err != nil {
			return err
		}
		row := originTraceRow{EventID: terminalEvent, ItemID: item, State: TraceReady}
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("seeding insertOriginTrace cases: %v", err)
	}

	readTrace := func(event EventID) originTraceRow {
		t.Helper()
		var rows []originTraceRow
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Where("event_id = ?", event).Find(&rows).Error
		}); err != nil {
			t.Fatalf("reading trace for event %d: %v", event, err)
		}
		if len(rows) != 1 {
			t.Fatalf("trace rows for event %d = %d, want 1", event, len(rows))
		}
		return rows[0]
	}
	readFixes := func(event EventID) []originTraceFixRow {
		t.Helper()
		var rows []originTraceFixRow
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Where("event_id = ?", event).Order("fix_commit ASC").Find(&rows).Error
		}); err != nil {
			t.Fatalf("reading fixes for event %d: %v", event, err)
		}
		return rows
	}

	noFixes := readTrace(noFixesEvent)
	if noFixes.State != "pending" || noFixes.Detail != "fix commits not known yet" || noFixes.TracedAt != nil {
		t.Errorf("trace without commits = %+v, want pending with fix commits not known yet", noFixes)
	}
	if fixes := readFixes(noFixesEvent); len(fixes) != 0 {
		t.Errorf("fixes without commits = %+v, want none", fixes)
	}
	withFixes := readTrace(withFixesEvent)
	if withFixes.State != "pending" || withFixes.Detail != "not traced yet" || withFixes.TracedAt != nil {
		t.Errorf("trace with commits = %+v, want pending with not traced yet", withFixes)
	}
	fixes := readFixes(withFixesEvent)
	if len(fixes) != 2 || fixes[0].FixCommit != "aaa" || fixes[1].FixCommit != "bbb" {
		t.Fatalf("fixes with commits = %+v, want sorted aaa, bbb", fixes)
	}
	for _, fix := range fixes {
		if fix.State != "untried" || fix.Detail != "" || fix.Timeouts != 0 || fix.TracedAt != nil {
			t.Errorf("initial fix = %+v, want untried with empty details", fix)
		}
	}

	var added bool
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		added, err = addOriginTraceFixes(tx, noFixesEvent, []string{"c2", "c1", "c1"})
		return err
	}); err != nil {
		t.Fatalf("addOriginTraceFixes: %v", err)
	}
	if !added {
		t.Fatal("addOriginTraceFixes returned false, want true")
	}
	afterAdd := readTrace(noFixesEvent)
	if afterAdd.State != "pending" || afterAdd.Detail != "not traced yet" || afterAdd.TracedAt != nil {
		t.Errorf("trace after adding fixes = %+v, want pending with not traced yet", afterAdd)
	}
	addedFixes := readFixes(noFixesEvent)
	if len(addedFixes) != 2 || addedFixes[0].FixCommit != "c1" || addedFixes[1].FixCommit != "c2" {
		t.Fatalf("fixes after adding = %+v, want c1, c2", addedFixes)
	}

	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		added, err := addOriginTraceFixes(tx, noFixesEvent, []string{"c3"})
		if err != nil {
			return err
		}
		if added {
			t.Error("addOriginTraceFixes on a trace with fixes returned true")
		}
		added, err = addOriginTraceFixes(tx, noFixesEvent, nil)
		if err != nil {
			return err
		}
		if added {
			t.Error("addOriginTraceFixes with no commits returned true")
		}
		added, err = addOriginTraceFixes(tx, existingFixesEvent, []string{"x2"})
		if err != nil {
			return err
		}
		if added {
			t.Error("addOriginTraceFixes on an existing-fix trace returned true")
		}
		added, err = addOriginTraceFixes(tx, terminalEvent, []string{"x2"})
		if err != nil {
			return err
		}
		if added {
			t.Error("addOriginTraceFixes on a ready trace returned true")
		}
		added, err = addOriginTraceFixes(tx, missingEvent, []string{"x2"})
		if err != nil {
			return err
		}
		if added {
			t.Error("addOriginTraceFixes on a missing trace returned true")
		}
		return nil
	}); err != nil {
		t.Fatalf("addOriginTraceFixes boundary cases: %v", err)
	}
	if fixes := readFixes(existingFixesEvent); len(fixes) != 1 || fixes[0].FixCommit != "x1" {
		t.Errorf("existing fixes changed = %+v, want only x1", fixes)
	}
	if fixes := readFixes(terminalEvent); len(fixes) != 0 {
		t.Errorf("terminal trace fixes = %+v, want none", fixes)
	}
	if got := readTrace(terminalEvent); got.State != TraceReady || got.Detail != "" {
		t.Errorf("terminal trace changed = %+v, want ready", got)
	}
}

// TestDeleteAndRebuildOriginTrace checks deletion cleans all three tables and
// rebuild honours eligibility.
func TestDeleteAndRebuildOriginTrace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	eligible := traceTestItem(t, f, project, KindUnit, 51)
	task := traceTestItem(t, f, project, KindTask, 0)
	noIssue := traceTestItem(t, f, project, KindUnit, 0)
	oldUnit := traceTestItem(t, f, project, KindUnit, 52)
	events := map[string]EventID{}
	for name, item := range map[string]ItemID{"eligible": eligible, "task": task, "noIssue": noIssue, "old": oldUnit} {
		traceTestEvent(t, f, newEvent{Item: item, Event: EventCreated})
		events[name] = traceTestEvent(t, f, newEvent{Item: item, Event: EventLanded, Commit: "land-" + name})
	}

	seedAll := func(event EventID, item ItemID) {
		t.Helper()
		if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			trace := originTraceRow{EventID: event, ItemID: item, State: TraceReady}
			if err := tx.Create(&trace).Error; err != nil {
				return err
			}
			fix := originTraceFixRow{EventID: event, FixCommit: "old-fix", State: TraceReady}
			if err := tx.Create(&fix).Error; err != nil {
				return err
			}
			line := originTraceLineRow{EventID: event, FixCommit: "old-fix", Commit: "old-write", Lines: 2}
			return tx.Create(&line).Error
		}); err != nil {
			t.Fatalf("seeding trace rows for event %d: %v", event, err)
		}
	}
	deleteEvent := events["eligible"]
	keepEvent := events["task"]
	seedAll(deleteEvent, eligible)
	seedAll(keepEvent, task)

	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return deleteOriginTrace(tx, deleteEvent)
	}); err != nil {
		t.Fatalf("deleteOriginTrace: %v", err)
	}
	for _, table := range []string{"origin_traces", "origin_trace_fixes", "origin_trace_lines"} {
		if got := traceTestRows(t, f.db, table, deleteEvent); got != 0 {
			t.Errorf("%s rows after delete = %d, want 0", table, got)
		}
		if got := traceTestRows(t, f.db, table, keepEvent); got != 1 {
			t.Errorf("%s rows for other event after delete = %d, want 1", table, got)
		}
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return deleteOriginTrace(tx, deleteEvent)
	}); err != nil {
		t.Fatalf("repeated deleteOriginTrace: %v", err)
	}

	issue := 52
	eligibleRow := itemRow{ID: eligible, Kind: KindUnit, Issue: &issue}
	rebuildEvent := seedAllRebuildEvent(t, f, eligible, "rebuild")
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return rebuildOriginTrace(tx, eligibleRow, rebuildEvent, 0, []string{"b", "a", "a"})
	}); err != nil {
		t.Fatalf("rebuildOriginTrace eligible: %v", err)
	}
	assertTrace := func(event EventID, state, detail string, commits []string) {
		t.Helper()
		var traces []originTraceRow
		var fixes []originTraceFixRow
		var lines []originTraceLineRow
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			if err := tx.Where("event_id = ?", event).Find(&traces).Error; err != nil {
				return err
			}
			if err := tx.Where("event_id = ?", event).Order("fix_commit ASC").Find(&fixes).Error; err != nil {
				return err
			}
			return tx.Where("event_id = ?", event).Find(&lines).Error
		}); err != nil {
			t.Fatalf("reading rebuilt trace for event %d: %v", event, err)
		}
		if len(traces) != 1 || traces[0].State != state || traces[0].Detail != detail || traces[0].TracedAt != nil {
			t.Errorf("rebuilt trace rows for event %d = %+v, want one %s with detail %q", event, traces, state, detail)
		}
		if len(fixes) != len(commits) {
			t.Fatalf("rebuilt fix count for event %d = %d, want %d", event, len(fixes), len(commits))
		}
		for i, fix := range fixes {
			if fix.State != TraceFixUntried || fix.Detail != "" || fix.Timeouts != 0 || fix.TracedAt != nil {
				t.Errorf("rebuilt fix %d for event %d = %+v, want untried", i, event, fix)
			}
			if fix.FixCommit != commits[i] {
				t.Errorf("rebuilt fix %d for event %d = %q, want %q", i, event, fix.FixCommit, commits[i])
			}
		}
		if len(lines) != 0 {
			t.Errorf("rebuilt lines for event %d = %+v, want none", event, lines)
		}
	}
	assertTrace(rebuildEvent, TracePending, traceDetailNotTraced, []string{"a", "b"})

	emptyRebuildEvent := seedAllRebuildEvent(t, f, eligible, "empty-rebuild")
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return rebuildOriginTrace(tx, eligibleRow, emptyRebuildEvent, 0, nil)
	}); err != nil {
		t.Fatalf("rebuildOriginTrace without commits: %v", err)
	}
	assertTrace(emptyRebuildEvent, TracePending, traceDetailFixUnknown, nil)

	ineligible := []struct {
		name string
		item itemRow
		orig ItemID
	}{
		{name: "task", item: itemRow{ID: task, Kind: KindTask, Issue: &issue}, orig: 0},
		{name: "no issue", item: itemRow{ID: noIssue, Kind: KindUnit}, orig: 0},
		{name: "before origins-from", item: itemRow{ID: oldUnit, Kind: KindUnit, Issue: &issue}, orig: oldUnit},
	}
	for _, tc := range ineligible {
		t.Run(tc.name, func(t *testing.T) {
			event := seedAllRebuildEvent(t, f, tc.item.ID, "existing-"+tc.name)
			seedAll(event, tc.item.ID)
			if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
				return rebuildOriginTrace(tx, tc.item, event, tc.orig, []string{"new"})
			}); err != nil {
				t.Fatalf("rebuildOriginTrace ineligible %s: %v", tc.name, err)
			}
			for _, table := range []string{"origin_traces", "origin_trace_fixes", "origin_trace_lines"} {
				if got := traceTestRows(t, f.db, table, event); got != 0 {
					t.Errorf("%s rows after ineligible rebuild %s = %d, want 0", table, tc.name, got)
				}
			}
		})
	}
}

func seedAllRebuildEvent(t *testing.T, f *fixture, item ItemID, label string) EventID {
	t.Helper()
	return traceTestEvent(t, f, newEvent{Item: item, Event: EventReplanned, Note: label})
}
