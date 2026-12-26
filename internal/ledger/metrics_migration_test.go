package ledger

import (
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func ledgerMigrationsThrough(t *testing.T, last string) core.Module {
	t.Helper()
	entries, err := fs.ReadDir(ledgerMigrations(), "sqlite")
	if err != nil {
		t.Fatalf("reading ledger migrations: %v", err)
	}
	files := fstest.MapFS{}
	included := false
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() > last {
			continue
		}
		body, readErr := fs.ReadFile(ledgerMigrations(), "sqlite/"+entry.Name())
		if readErr != nil {
			t.Fatalf("reading migration %s: %v", entry.Name(), readErr)
		}
		files["sqlite/"+entry.Name()] = &fstest.MapFile{Data: body}
		if entry.Name() == last {
			included = true
		}
	}
	if !included {
		t.Fatalf("migration %s not found", last)
	}
	return core.Module{
		Name:      ModuleName,
		Resources: []any{speeddb.Migrations{FS: files}},
	}
}

func metricsProjectAtIndexColumns(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var found []struct {
		Name  string `gorm:"column:name"`
		Table string `gorm:"column:tbl_name"`
	}
	if err := db.Raw(
		`SELECT name, tbl_name FROM sqlite_master WHERE type = 'index' AND name = ?`, "idx_metrics_project_at",
	).Scan(&found).Error; err != nil {
		t.Fatalf("reading metrics project-at index: %v", err)
	}
	if len(found) != 1 || found[0].Table != "metrics" {
		t.Fatalf("metrics project-at index rows = %+v, want one on metrics", found)
	}
	var columns []struct {
		Seqno int    `gorm:"column:seqno"`
		Name  string `gorm:"column:name"`
	}
	if err := db.Raw(`PRAGMA index_info("idx_metrics_project_at")`).Scan(&columns).Error; err != nil {
		t.Fatalf("reading metrics project-at index columns: %v", err)
	}
	out := make([]string, len(columns))
	for i, column := range columns {
		if column.Seqno != i {
			t.Fatalf("metrics project-at index column %d has seqno %d, want %d", i, column.Seqno, i)
		}
		out[i] = column.Name
	}
	return out
}

func metricsAppliedMigrations(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var applied []struct {
		File string `gorm:"column:file"`
	}
	if err := db.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&applied).Error; err != nil {
		t.Fatalf("reading applied migrations: %v", err)
	}
	out := make([]string, len(applied))
	for i, row := range applied {
		out[i] = row.File
	}
	return out
}

// TestMetricsProjectAtIndexMigration checks the 0006 migration on a fresh
// database and upgrading a 0005 database with existing metrics rows: the index
// exists with project_id then at, and the rows survive the upgrade.
func TestMetricsProjectAtIndexMigration(t *testing.T) {
	t.Parallel()
	wantMigrations := []string{
		"0001_create.sql", "0002_events_commit_at.sql", "0003_reported_content.sql",
		"0004_event_sizes.sql", "0005_waits.sql", "0006_metrics_project_at.sql", "0007_agent_links.sql",
		"0008_introduced_by.sql", "0009_origin_traces.sql", "0010_event_changes.sql", "0011_pending_session.sql",
		"0012_wait_host_load.sql",
	}
	wantColumns := []string{"project_id", "at"}

	t.Run("empty database", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		db, _ := openMigrationsAt(t, path, Module(Options{}))
		if got := metricsAppliedMigrations(t, db); !reflect.DeepEqual(got, wantMigrations) {
			t.Fatalf("applied migrations = %v, want %v", got, wantMigrations)
		}
		if got := metricsProjectAtIndexColumns(t, db); !reflect.DeepEqual(got, wantColumns) {
			t.Fatalf("idx_metrics_project_at columns = %v, want %v", got, wantColumns)
		}
	})

	t.Run("0005 database with metrics rows", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0005_waits.sql"))
		if got := metricsAppliedMigrations(t, old); !reflect.DeepEqual(got, wantMigrations[:5]) {
			t.Fatalf("pre-upgrade migrations = %v, want %v", got, wantMigrations[:5])
		}
		var before int64
		if err := old.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
			"idx_metrics_project_at").Scan(&before).Error; err != nil {
			t.Fatalf("checking pre-upgrade index: %v", err)
		}
		if before != 0 {
			t.Fatalf("idx_metrics_project_at rows before upgrade = %d, want 0", before)
		}

		at0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		at1 := at0.Add(time.Hour)
		wantRows := []metricRow{
			{ProjectID: 7, Name: "tokens", Value: 123.5, At: at0},
			{ProjectID: 8, Name: "started..submitted", Value: 42, At: at1},
		}
		for _, row := range wantRows {
			if err := old.Create(&row).Error; err != nil {
				t.Fatalf("seeding metric %+v: %v", row, err)
			}
		}
		closeOld()

		clk := testclock.New(at1)
		db, _ := openMigrationsAt(t, path, Module(Options{Clock: clk}))
		if got := metricsAppliedMigrations(t, db); !reflect.DeepEqual(got, wantMigrations) {
			t.Fatalf("upgraded migrations = %v, want %v", got, wantMigrations)
		}
		if got := metricsProjectAtIndexColumns(t, db); !reflect.DeepEqual(got, wantColumns) {
			t.Fatalf("idx_metrics_project_at columns = %v, want %v", got, wantColumns)
		}

		var gotRows []metricRow
		if err := db.Order("project_id ASC").Find(&gotRows).Error; err != nil {
			t.Fatalf("reading upgraded metrics: %v", err)
		}
		if len(gotRows) != len(wantRows) {
			t.Fatalf("upgraded metrics rows = %+v, want %d rows", gotRows, len(wantRows))
		}
		for i := range wantRows {
			if gotRows[i].ProjectID != wantRows[i].ProjectID || gotRows[i].ItemID != nil ||
				gotRows[i].EventID != nil || gotRows[i].Name != wantRows[i].Name ||
				gotRows[i].Value != wantRows[i].Value || !gotRows[i].At.Equal(wantRows[i].At) {
				t.Errorf("upgraded metric[%d] = %+v, want %+v", i, gotRows[i], wantRows[i])
			}
		}
	})
}
