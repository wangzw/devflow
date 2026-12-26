package train

import (
	"context"
	"database/sql"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type migrationTestColumn struct {
	CID     int            `gorm:"column:cid"`
	Name    string         `gorm:"column:name"`
	Type    string         `gorm:"column:type"`
	NotNull int            `gorm:"column:notnull"`
	Default sql.NullString `gorm:"column:dflt_value"`
	PK      int            `gorm:"column:pk"`
}

type migrationTestIndex struct {
	Seq     int    `gorm:"column:seq"`
	Name    string `gorm:"column:name"`
	Unique  int    `gorm:"column:unique"`
	Origin  string `gorm:"column:origin"`
	Partial int    `gorm:"column:partial"`
}

type migrationTestForeignKey struct {
	Table    string `gorm:"column:table"`
	From     string `gorm:"column:from"`
	To       string `gorm:"column:to"`
	OnDelete string `gorm:"column:on_delete"`
}

func migrationTestColumns(t *testing.T, db *gorm.DB, table string) []migrationTestColumn {
	t.Helper()
	var columns []migrationTestColumn
	if err := db.Raw("PRAGMA table_info(" + table + ")").Scan(&columns).Error; err != nil {
		t.Fatalf("reading columns of %s: %v", table, err)
	}
	return columns
}

func migrationTestIndexes(t *testing.T, db *gorm.DB, table string) []migrationTestIndex {
	t.Helper()
	var indexes []migrationTestIndex
	if err := db.Raw("PRAGMA index_list(" + table + ")").Scan(&indexes).Error; err != nil {
		t.Fatalf("reading indexes of %s: %v", table, err)
	}
	return indexes
}

func migrationTestIndexColumns(t *testing.T, db *gorm.DB, index string) []string {
	t.Helper()
	var rows []struct {
		Name string `gorm:"column:name"`
	}
	if err := db.Raw("PRAGMA index_info(" + index + ")").Scan(&rows).Error; err != nil {
		t.Fatalf("reading columns of index %s: %v", index, err)
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

func migrationTestForeignKeys(t *testing.T, db *gorm.DB, table string) []migrationTestForeignKey {
	t.Helper()
	var keys []migrationTestForeignKey
	if err := db.Raw("PRAGMA foreign_key_list(" + table + ")").Scan(&keys).Error; err != nil {
		t.Fatalf("reading foreign keys of %s: %v", table, err)
	}
	return keys
}

func migrationTestHasIndex(t *testing.T, db *gorm.DB, table string, columns []string, unique, partial bool) bool {
	t.Helper()
	for _, index := range migrationTestIndexes(t, db, table) {
		if unique && index.Unique != 1 {
			continue
		}
		if !unique && index.Unique != 0 {
			continue
		}
		if partial && index.Partial != 1 {
			continue
		}
		if !partial && index.Partial != 0 {
			continue
		}
		if reflect.DeepEqual(migrationTestIndexColumns(t, db, index.Name), columns) {
			return true
		}
	}
	return false
}

func migrationTestColumnMap(t *testing.T, db *gorm.DB, table string) map[string]migrationTestColumn {
	t.Helper()
	out := make(map[string]migrationTestColumn)
	for _, column := range migrationTestColumns(t, db, table) {
		out[column.Name] = column
	}
	return out
}

// TestMigrationCreatesTrainSchema checks that the fresh migrations create every train table, column, constraint and index.
func TestMigrationCreatesTrainSchema(t *testing.T) {
	resource := trainMigrations()
	entries, err := fs.ReadDir(resource.FS, "sqlite")
	if err != nil {
		t.Fatalf("reading sqlite migrations: %v", err)
	}
	wantFiles := []string{"0001_train_schema.sql", "0002_train_events_notifications.sql", "0003_train_target_unavailable.sql", "0004_train_submit_windows.sql"}
	if got := migrationTestNames(entries); !reflect.DeepEqual(got, wantFiles) {
		t.Fatalf("sqlite migrations = %v, want %v", got, wantFiles)
	}
	for _, file := range wantFiles {
		if _, err := fs.Stat(resource.FS, "sqlite/"+file); err != nil {
			t.Fatalf("the migration set does not hold sqlite/%s: %v", file, err)
		}
	}

	db := newStoreTestDB(t)

	var tableRows []struct {
		Name string `gorm:"column:name"`
	}
	if err := db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name").
		Scan(&tableRows).Error; err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	var tables []string
	for _, row := range tableRows {
		tables = append(tables, row.Name)
	}
	wantTables := []string{
		"db_migrations",
		"train_actions",
		"train_check_runs",
		"train_events",
		"train_failures",
		"train_runs",
		"train_segments",
		"train_submit_windows",
		"train_target_unavailable",
		"train_targets",
	}
	if !reflect.DeepEqual(tables, wantTables) {
		t.Errorf("tables = %v, want %v", tables, wantTables)
	}
	var submitWindowRows int64
	if err := db.Raw("SELECT COUNT(*) FROM train_submit_windows").Scan(&submitWindowRows).Error; err != nil {
		t.Fatalf("counting train_submit_windows rows: %v", err)
	}
	if submitWindowRows != 0 {
		t.Errorf("train_submit_windows rows = %d, want 0 (migration seeds none)", submitWindowRows)
	}

	var records []struct {
		Module string `gorm:"column:module"`
		File   string `gorm:"column:file"`
	}
	if err := db.Raw("SELECT module, file FROM db_migrations ORDER BY module, file").Scan(&records).Error; err != nil {
		t.Errorf("reading applied migration records from speed's db_migrations table: %v", err)
	} else {
		wantRecords := []struct {
			Module string `gorm:"column:module"`
			File   string `gorm:"column:file"`
		}{
			{Module: trainMigrationModuleName, File: "0001_train_schema.sql"},
			{Module: trainMigrationModuleName, File: "0002_train_events_notifications.sql"},
			{Module: trainMigrationModuleName, File: "0003_train_target_unavailable.sql"},
			{Module: trainMigrationModuleName, File: "0004_train_submit_windows.sql"},
		}
		if !reflect.DeepEqual(records, wantRecords) {
			t.Errorf("applied migration records = %+v, want %+v", records, wantRecords)
		}
	}

	wantColumns := map[string][]string{
		"train_targets": {
			"repo", "target", "target_head", "next_base", "last_landed_head", "last_cursor",
			"cleaned_event_id", "observed_at", "invalid_at", "broken_at", "broken_head", "broken_detail",
			"broken_last_passed", "fix_segment_id", "paused", "paused_since", "paused_reason", "updated",
			"at_capacity",
		},
		"train_segments": {
			"id", "repo", "target", "branch", "kind", "base", "head", "tag", "requested_by",
			"state", "check_pr", "accepted_at", "ended", "why", "accepted_failure",
			"accept_reason", "failed_at", "diff_files", "check_wait_count", "check_wait_names",
			"session_id", "void_reason", "void_reason_detail", "voided_at",
		},
		"train_runs": {
			"id", "repo", "segment_id", "github_run_id", "run_attempt", "url", "started", "ended",
			"verdict", "demand_json", "conclusion", "failed_jobs", "failed_tests",
		},
		"train_check_runs": {
			"id", "repo", "run_id", "segment_id", "check_run_id", "name", "app_id", "conclusion", "state",
			"started", "completed",
		},
		"train_failures": {
			"id", "repo", "segment_id", "run_id", "source", "check_name", "app_id", "context",
			"test", "job", "conclusion", "state", "log_url", "target_url", "evidence",
			"diff_files_json", "diff_file_count",
		},
		"train_actions": {
			"id", "repo", "target", "kind", "intent", "result", "status", "created", "finished",
		},
		"train_events": {
			"id", "repo", "target", "at", "type", "payload",
			"segment_branch", "segment_head", "segment_session_id", "actor_session_id",
			"window_session_id",
		},
		"train_submit_windows": {
			"id", "repo", "target", "session_id", "tag", "requested_by", "segments",
			"submitted", "state", "end_reason", "claimed_at", "granted_at", "expires_at",
			"ended_at", "segment_id",
		},
		"train_target_unavailable": {
			"id", "repo", "target", "condition", "started_at", "ended_at",
		},
	}
	for table, want := range wantColumns {
		var got []string
		for _, column := range migrationTestColumns(t, db, table) {
			got = append(got, column.Name)
		}
		sort.Strings(got)
		wantSorted := append([]string(nil), want...)
		sort.Strings(wantSorted)
		if !reflect.DeepEqual(got, wantSorted) {
			t.Errorf("columns of %s = %v, want %v", table, got, wantSorted)
		}
	}

	for table := range wantColumns {
		repo, ok := migrationTestColumnMap(t, db, table)["repo"]
		if !ok {
			t.Errorf("%s has no repo column", table)
			continue
		}
		if !strings.EqualFold(repo.Type, "TEXT") || repo.NotNull != 1 {
			t.Errorf("%s.repo = %+v, want TEXT NOT NULL", table, repo)
		}
	}

	if column := migrationTestColumnMap(t, db, "train_failures")["run_id"]; column.NotNull != 0 {
		t.Errorf("train_failures.run_id is NOT NULL, want nullable for commit status failures")
	}
	if column := migrationTestColumnMap(t, db, "train_check_runs")["run_id"]; column.NotNull != 0 {
		t.Errorf("train_check_runs.run_id is NOT NULL, want nullable for non-Actions check runs")
	}
	if column := migrationTestColumnMap(t, db, "train_check_runs")["segment_id"]; column.NotNull == 0 {
		t.Errorf("train_check_runs.segment_id is nullable, want NOT NULL")
	}
	if column := migrationTestColumnMap(t, db, "train_runs")["segment_id"]; column.NotNull == 0 {
		t.Errorf("train_runs.segment_id is nullable, want NOT NULL")
	}
	if column := migrationTestColumnMap(t, db, "train_events")["id"]; column.PK != 1 {
		t.Errorf("train_events.id is not the primary key: %+v", column)
	}
	if column := migrationTestColumnMap(t, db, "train_segments")["id"]; column.PK != 1 {
		t.Errorf("train_segments.id is not the primary key: %+v", column)
	}
	if column := migrationTestColumnMap(t, db, "train_target_unavailable")["id"]; column.PK != 1 {
		t.Errorf("train_target_unavailable.id is not the primary key: %+v", column)
	}
	if column := migrationTestColumnMap(t, db, "train_target_unavailable")["condition"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "TEXT") {
		t.Errorf("train_target_unavailable.condition = %+v, want TEXT NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_target_unavailable")["started_at"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "DATETIME") {
		t.Errorf("train_target_unavailable.started_at = %+v, want DATETIME NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_target_unavailable")["ended_at"]; column.NotNull != 0 || !strings.EqualFold(column.Type, "DATETIME") {
		t.Errorf("train_target_unavailable.ended_at = %+v, want nullable DATETIME", column)
	}
	if column := migrationTestColumnMap(t, db, "train_targets")["last_cursor"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_targets.last_cursor default = %+v, want 0", column.Default)
	}
	if column := migrationTestColumnMap(t, db, "train_targets")["cleaned_event_id"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_targets.cleaned_event_id default = %+v, want 0", column.Default)
	}
	if column := migrationTestColumnMap(t, db, "train_segments")["check_wait_count"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_segments.check_wait_count default = %+v, want 0", column.Default)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["id"]; column.PK != 1 {
		t.Errorf("train_submit_windows.id is not the primary key: %+v", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["session_id"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "INTEGER") {
		t.Errorf("train_submit_windows.session_id = %+v, want INTEGER NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["requested_by"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "TEXT") {
		t.Errorf("train_submit_windows.requested_by = %+v, want TEXT NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["segments"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "INTEGER") {
		t.Errorf("train_submit_windows.segments = %+v, want INTEGER NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["state"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "TEXT") {
		t.Errorf("train_submit_windows.state = %+v, want TEXT NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["claimed_at"]; column.NotNull != 1 || !strings.EqualFold(column.Type, "DATETIME") {
		t.Errorf("train_submit_windows.claimed_at = %+v, want DATETIME NOT NULL", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["end_reason"]; column.NotNull != 0 || !strings.EqualFold(column.Type, "TEXT") {
		t.Errorf("train_submit_windows.end_reason = %+v, want nullable TEXT", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["ended_at"]; column.NotNull != 0 || !strings.EqualFold(column.Type, "DATETIME") {
		t.Errorf("train_submit_windows.ended_at = %+v, want nullable DATETIME", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["segment_id"]; column.NotNull != 0 || !strings.EqualFold(column.Type, "INTEGER") {
		t.Errorf("train_submit_windows.segment_id = %+v, want nullable INTEGER", column)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["tag"]; !column.Default.Valid || column.Default.String != "''" {
		t.Errorf("train_submit_windows.tag default = %+v, want ''", column.Default)
	}
	if column := migrationTestColumnMap(t, db, "train_submit_windows")["submitted"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_submit_windows.submitted default = %+v, want 0", column.Default)
	}

	addedColumns := []struct {
		table   string
		name    string
		typ     string
		notNull bool
		hasDef  bool
		def     string
	}{
		{"train_targets", "at_capacity", "BOOLEAN", true, true, "0"},
		{"train_segments", "session_id", "INTEGER", false, false, ""},
		{"train_segments", "void_reason", "TEXT", true, true, "''"},
		{"train_segments", "void_reason_detail", "TEXT", true, true, "''"},
		{"train_segments", "voided_at", "DATETIME", false, false, ""},
		{"train_events", "segment_branch", "TEXT", true, true, "''"},
		{"train_events", "segment_head", "TEXT", true, true, "''"},
		{"train_events", "segment_session_id", "INTEGER", false, false, ""},
		{"train_events", "actor_session_id", "INTEGER", false, false, ""},
		{"train_events", "window_session_id", "INTEGER", false, false, ""},
	}
	for _, want := range addedColumns {
		column, ok := migrationTestColumnMap(t, db, want.table)[want.name]
		if !ok {
			t.Errorf("%s has no %s column", want.table, want.name)
			continue
		}
		if !strings.EqualFold(column.Type, want.typ) {
			t.Errorf("%s.%s type = %q, want %s", want.table, want.name, column.Type, want.typ)
		}
		if (column.NotNull == 1) != want.notNull {
			t.Errorf("%s.%s notnull = %d, want notNull=%v", want.table, want.name, column.NotNull, want.notNull)
		}
		if want.hasDef {
			if !column.Default.Valid || column.Default.String != want.def {
				t.Errorf("%s.%s default = %+v, want %s", want.table, want.name, column.Default, want.def)
			}
		} else if column.Default.Valid {
			t.Errorf("%s.%s default = %+v, want no default", want.table, want.name, column.Default)
		}
	}

	indexChecks := []struct {
		table   string
		columns []string
		unique  bool
		partial bool
	}{
		{"train_targets", []string{"repo", "target"}, true, false},
		{"train_segments", []string{"repo", "branch"}, true, true},
		{"train_segments", []string{"repo", "target", "state", "id"}, false, false},
		{"train_segments", []string{"repo", "ended"}, false, false},
		{"train_runs", []string{"repo", "github_run_id", "run_attempt"}, true, false},
		{"train_runs", []string{"repo", "segment_id"}, false, false},
		{"train_runs", []string{"repo", "started"}, false, false},
		{"train_runs", []string{"repo", "ended"}, false, false},
		{"train_check_runs", []string{"repo", "check_run_id"}, true, false},
		{"train_check_runs", []string{"run_id", "check_run_id"}, true, false},
		{"train_check_runs", []string{"repo", "name", "completed"}, false, false},
		{"train_check_runs", []string{"repo", "segment_id"}, false, false},
		{"train_check_runs", []string{"repo", "run_id"}, false, false},
		{"train_failures", []string{"repo", "run_id"}, false, false},
		{"train_failures", []string{"repo", "segment_id"}, false, false},
		{"train_actions", []string{"repo", "status", "created"}, false, false},
		{"train_events", []string{"repo", "target", "id"}, false, false},
		{"train_events", []string{"repo", "at"}, false, false},
		{"train_submit_windows", []string{"repo", "target"}, true, true},
		{"train_submit_windows", []string{"repo", "target", "session_id"}, true, true},
		{"train_submit_windows", []string{"repo", "target", "state", "claimed_at", "id"}, false, false},
		{"train_submit_windows", []string{"repo", "ended_at"}, false, false},
		{"train_target_unavailable", []string{"repo", "target", "started_at", "id"}, false, false},
		{"train_target_unavailable", []string{"repo", "target", "condition"}, true, true},
	}
	for _, check := range indexChecks {
		if !migrationTestHasIndex(t, db, check.table, check.columns, check.unique, check.partial) {
			t.Errorf("%s has no index on %v (unique=%v partial=%v)", check.table, check.columns, check.unique, check.partial)
		}
	}

	var eventsSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'train_events'").
		Row().Scan(&eventsSQL); err != nil {
		t.Fatalf("reading train_events table SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(eventsSQL), "AUTOINCREMENT") {
		t.Errorf("train_events.id is not declared INTEGER PRIMARY KEY AUTOINCREMENT: %s", eventsSQL)
	}
	var partialSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_train_segments_repo_branch_open'").
		Row().Scan(&partialSQL); err != nil {
		t.Fatalf("reading partial unique index SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(partialSQL), "WHERE ENDED IS NULL") {
		t.Errorf("idx_train_segments_repo_branch_open does not filter ended IS NULL: %s", partialSQL)
	}
	var unavailableSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'train_target_unavailable'").
		Row().Scan(&unavailableSQL); err != nil {
		t.Fatalf("reading train_target_unavailable table SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(unavailableSQL), "AUTOINCREMENT") {
		t.Errorf("train_target_unavailable.id is not declared INTEGER PRIMARY KEY AUTOINCREMENT: %s", unavailableSQL)
	}
	if !strings.Contains(unavailableSQL, "CHECK (condition IN ('broken', 'paused', 'full'))") {
		t.Errorf("train_target_unavailable.condition lacks the allowed-value CHECK: %s", unavailableSQL)
	}
	var unavailableOpenSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_train_target_unavailable_open'").
		Row().Scan(&unavailableOpenSQL); err != nil {
		t.Fatalf("reading train_target_unavailable open index SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(unavailableOpenSQL), "WHERE ENDED_AT IS NULL") {
		t.Errorf("idx_train_target_unavailable_open does not filter ended_at IS NULL: %s", unavailableOpenSQL)
	}

	var submitWindowsSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'train_submit_windows'").
		Row().Scan(&submitWindowsSQL); err != nil {
		t.Fatalf("reading train_submit_windows table SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(submitWindowsSQL), "AUTOINCREMENT") {
		t.Errorf("train_submit_windows.id is not declared INTEGER PRIMARY KEY AUTOINCREMENT: %s", submitWindowsSQL)
	}
	for _, clause := range []string{
		"CHECK (segments >= 1)",
		"CHECK (state IN ('waiting', 'held', 'ended'))",
		"CHECK (end_reason IN ('submitted', 'released', 'expired'))",
		"CHECK (submitted >= 0 AND submitted <= segments)",
		"CHECK ((state = 'ended' AND end_reason IS NOT NULL AND ended_at IS NOT NULL) OR (state <> 'ended' AND end_reason IS NULL AND ended_at IS NULL))",
		"CHECK (state <> 'held' OR (granted_at IS NOT NULL AND expires_at IS NOT NULL))",
		"CHECK (state <> 'waiting' OR submitted = 0)",
		"CHECK ((segment_id IS NOT NULL) = (submitted > 0))",
		"CHECK (end_reason IS NULL OR end_reason <> 'submitted' OR submitted = segments)",
	} {
		if !strings.Contains(submitWindowsSQL, clause) {
			t.Errorf("train_submit_windows table SQL lacks %q: %s", clause, submitWindowsSQL)
		}
	}
	var submitWindowsHeldSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_train_submit_windows_held'").
		Row().Scan(&submitWindowsHeldSQL); err != nil {
		t.Fatalf("reading idx_train_submit_windows_held SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(submitWindowsHeldSQL), "WHERE STATE = 'HELD'") {
		t.Errorf("idx_train_submit_windows_held does not filter state = 'held': %s", submitWindowsHeldSQL)
	}
	var submitWindowsOpenSQL string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_train_submit_windows_open_session'").
		Row().Scan(&submitWindowsOpenSQL); err != nil {
		t.Fatalf("reading idx_train_submit_windows_open_session SQL: %v", err)
	}
	if !strings.Contains(strings.ToUpper(submitWindowsOpenSQL), "WHERE STATE IN ('WAITING', 'HELD')") {
		t.Errorf("idx_train_submit_windows_open_session does not filter state IN ('waiting', 'held'): %s", submitWindowsOpenSQL)
	}

	foreignKeys := []struct {
		table    string
		from     string
		toTable  string
		toColumn string
	}{
		{"train_runs", "segment_id", "train_segments", "id"},
		{"train_check_runs", "run_id", "train_runs", "id"},
		{"train_check_runs", "segment_id", "train_segments", "id"},
		{"train_failures", "segment_id", "train_segments", "id"},
		{"train_failures", "run_id", "train_runs", "id"},
	}
	for _, want := range foreignKeys {
		found := false
		for _, key := range migrationTestForeignKeys(t, db, want.table) {
			if key.From == want.from && key.Table == want.toTable && key.To == want.toColumn && strings.EqualFold(key.OnDelete, "CASCADE") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s.%s has no ON DELETE CASCADE foreign key to %s.%s", want.table, want.from, want.toTable, want.toColumn)
		}
	}
	for _, table := range []string{"train_targets", "train_segments", "train_actions", "train_events", "train_submit_windows", "train_target_unavailable"} {
		if keys := migrationTestForeignKeys(t, db, table); len(keys) != 0 {
			t.Errorf("%s declares foreign keys %v, want none", table, keys)
		}
	}
	var foreignKeysOn int
	if err := db.Raw("PRAGMA foreign_keys").Row().Scan(&foreignKeysOn); err != nil {
		t.Fatalf("reading foreign_keys pragma: %v", err)
	}
	if foreignKeysOn != 1 {
		t.Fatalf("foreign_keys = %d, want 1 for the migration test connection", foreignKeysOn)
	}
}

func migrationTestNames(entries []fs.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// openTrainMigrationsAt is the same-path reopen exception: dbtest.Open always creates a new
// t.TempDir(), while TestMigrationIdempotentRecorded must reopen one database file. It keeps a
// local registry bootstrap because no exported reopen API exists.
func openTrainMigrationsAt(t *testing.T, path string) (*gorm.DB, func()) {
	t.Helper()
	mod := trainMigrationsModule()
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

// TestMigrationIdempotentRecorded checks that rerunning migrations on the same database keeps data and does not reapply either migration.
func TestMigrationIdempotentRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, closeFirst := openTrainMigrationsAt(t, path)
	if err := db.Exec(`INSERT INTO train_targets (repo, target, updated, at_capacity) VALUES ('project:1', 'main', '2026-12-14T09:00:00Z', 1)`).Error; err != nil {
		t.Fatalf("inserting a target before the second migration run: %v", err)
	}
	closeFirst()

	db2, _ := openTrainMigrationsAt(t, path)
	for _, file := range []string{"0001_train_schema.sql", "0002_train_events_notifications.sql", "0003_train_target_unavailable.sql", "0004_train_submit_windows.sql"} {
		var records int64
		if err := db2.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
			trainMigrationModuleName, file).Scan(&records).Error; err != nil {
			t.Fatalf("counting migration records for %s after the second run: %v", file, err)
		}
		if records != 1 {
			t.Errorf("migration records for %s after the second run = %d, want 1", file, records)
		}
	}
	var targets int64
	if err := db2.Raw(`SELECT COUNT(*) FROM train_targets WHERE repo = 'project:1' AND target = 'main' AND at_capacity = 1`).Scan(&targets).Error; err != nil {
		t.Fatalf("counting targets after the second run: %v", err)
	}
	if targets != 1 {
		t.Errorf("targets after the second run = %d, want 1", targets)
	}
	var unavailable int64
	if err := db2.Raw(`SELECT COUNT(*) FROM train_target_unavailable`).Scan(&unavailable).Error; err != nil {
		t.Fatalf("counting target unavailable intervals after the second run: %v", err)
	}
	if unavailable != 0 {
		t.Errorf("target unavailable intervals after the second run = %d, want 0 (no seed rerun)", unavailable)
	}
}

// TestSchemaProjectScopeAndPartialUnique checks repo-scoped uniqueness and the partial open-branch unique index.
func TestSchemaProjectScopeAndPartialUnique(t *testing.T) {
	db := newStoreTestDB(t)
	updated := "2026-12-14T09:00:00Z"

	for _, stmt := range []string{
		`INSERT INTO train_targets (repo, target, updated) VALUES ('project:1', 'main', '` + updated + `')`,
		`INSERT INTO train_targets (repo, target, updated) VALUES ('project:2', 'main', '` + updated + `')`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("inserting distinct project target: %v", err)
		}
	}
	if err := db.Exec(`INSERT INTO train_targets (repo, target, updated) VALUES ('project:1', 'main', '` + updated + `')`).Error; err == nil {
		t.Fatal("duplicate (repo, target) target insert succeeded, want unique violation")
	}

	insertSegment := func(repo, branch string, ended any) (int64, error) {
		row := struct {
			ID int64
		}{}
		err := db.Raw(`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at, ended)
			VALUES (?, 'main', ?, 'segment', 'base', 'head', 'tester', 'queued', ?, ?) RETURNING id`,
			repo, branch, updated, ended).Scan(&row).Error
		return row.ID, err
	}
	seg1, err := insertSegment("project:1", "train/main/one", nil)
	if err != nil || seg1 == 0 {
		t.Fatalf("inserting open segment: id=%d err=%v", seg1, err)
	}
	if _, err = insertSegment("project:1", "train/main/one", nil); err == nil {
		t.Fatal("duplicate open (repo, branch) segment insert succeeded, want unique violation")
	}
	seg2, err := insertSegment("project:2", "train/main/one", nil)
	if err != nil || seg2 == 0 {
		t.Fatalf("inserting open segment in another project: id=%d err=%v", seg2, err)
	}
	if err = db.Exec(`UPDATE train_segments SET ended = ? WHERE id = ?`, updated, seg1).Error; err != nil {
		t.Fatalf("ending first segment: %v", err)
	}
	seg3, err := insertSegment("project:1", "train/main/one", nil)
	if err != nil || seg3 == 0 {
		t.Fatalf("inserting replacement open segment after ending prior one: id=%d err=%v", seg3, err)
	}
	if err = db.Exec(`UPDATE train_segments SET ended = ? WHERE id IN (?, ?, ?)`, updated, seg1, seg2, seg3).Error; err != nil {
		t.Fatalf("ending segments for ended-duplicate check: %v", err)
	}
	if _, err = insertSegment("project:1", "train/main/one", updated); err != nil {
		t.Fatalf("inserting ended duplicate segment: %v", err)
	}
	if _, err = insertSegment("project:1", "train/main/one", updated); err != nil {
		t.Fatalf("inserting second ended duplicate segment: %v", err)
	}

	insertRun := func(repo string, segmentID, githubRunID int64, attempt int) (int64, error) {
		row := struct {
			ID int64
		}{}
		execErr := db.Raw(`INSERT INTO train_runs (repo, segment_id, github_run_id, run_attempt)
			VALUES (?, ?, ?, ?) RETURNING id`, repo, segmentID, githubRunID, attempt).Scan(&row).Error
		return row.ID, execErr
	}
	run1, err := insertRun("project:1", seg1, 9001, 1)
	if err != nil || run1 == 0 {
		t.Fatalf("inserting run: id=%d err=%v", run1, err)
	}
	if _, err = insertRun("project:1", seg1, 9001, 1); err == nil {
		t.Fatal("duplicate (repo, github_run_id, run_attempt) run insert succeeded, want unique violation")
	}
	if _, err = insertRun("project:1", seg1, 9001, 2); err != nil {
		t.Fatalf("inserting second attempt of the same run: %v", err)
	}
	run2, err := insertRun("project:2", seg2, 9001, 1)
	if err != nil || run2 == 0 {
		t.Fatalf("inserting same GitHub run in another project: id=%d err=%v", run2, err)
	}

	insertCheckRun := func(repo string, runID any, segmentID, checkRunID int64) error {
		return db.Exec(`INSERT INTO train_check_runs (repo, run_id, segment_id, check_run_id, name)
			VALUES (?, ?, ?, ?, 'ci')`, repo, runID, segmentID, checkRunID).Error
	}
	if err := insertCheckRun("project:1", run1, seg1, 7001); err != nil {
		t.Fatalf("inserting check run: %v", err)
	}
	if err := insertCheckRun("project:1", nil, seg3, 7001); err == nil {
		t.Fatal("duplicate (repo, check_run_id) check run insert succeeded, want unique violation")
	}
	if err := insertCheckRun("project:2", nil, seg2, 7001); err != nil {
		t.Fatalf("inserting same check_run_id in another project: %v", err)
	}
}

// TestSchemaForeignKeyCascade checks foreign key validation and ON DELETE CASCADE for runs, check runs and failures.
func TestSchemaForeignKeyCascade(t *testing.T) {
	db := newStoreTestDB(t)
	updated := "2026-12-14T09:00:00Z"

	insertSegment := func(repo string) int64 {
		row := struct {
			ID int64
		}{}
		if err := db.Raw(`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at)
			VALUES (?, 'main', ?, 'segment', 'base', 'head', 'tester', 'queued', ?) RETURNING id`, repo, "train/main/"+repo, updated).Scan(&row).Error; err != nil {
			t.Fatalf("inserting segment: %v", err)
		}
		return row.ID
	}
	seg := insertSegment("project:1")
	seg2 := insertSegment("project:2")

	if err := db.Exec(`INSERT INTO train_runs (repo, segment_id, github_run_id) VALUES ('project:1', 999999, 1)`).Error; err == nil {
		t.Fatal("inserting run with missing segment succeeded, want foreign key failure")
	}
	if err := db.Exec(`INSERT INTO train_check_runs (repo, segment_id, check_run_id, name) VALUES ('project:1', 999999, 1, 'ci')`).Error; err == nil {
		t.Fatal("inserting check run with missing segment succeeded, want foreign key failure")
	}
	if err := db.Exec(`INSERT INTO train_check_runs (repo, run_id, segment_id, check_run_id, name) VALUES ('project:1', 999999, ?, 1, 'ci')`, seg).Error; err == nil {
		t.Fatal("inserting check run with missing run succeeded, want foreign key failure")
	}
	if err := db.Exec(`INSERT INTO train_failures (repo, segment_id, source, check_name) VALUES ('project:1', 999999, 'check', 'ci')`).Error; err == nil {
		t.Fatal("inserting failure with missing segment succeeded, want foreign key failure")
	}
	if err := db.Exec(`INSERT INTO train_failures (repo, segment_id, run_id, source, check_name) VALUES ('project:1', ?, 999999, 'check', 'ci')`, seg).Error; err == nil {
		t.Fatal("inserting failure with missing run succeeded, want foreign key failure")
	}

	run := struct {
		ID int64
	}{}
	if err := db.Raw(`INSERT INTO train_runs (repo, segment_id, github_run_id) VALUES ('project:1', ?, 8001) RETURNING id`, seg).Scan(&run).Error; err != nil {
		t.Fatalf("inserting run for cascade: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_check_runs (repo, run_id, segment_id, check_run_id, name) VALUES ('project:1', ?, ?, 7101, 'unit')`, run.ID, seg).Error; err != nil {
		t.Fatalf("inserting run check run: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_check_runs (repo, segment_id, check_run_id, name) VALUES ('project:1', ?, 7102, 'external')`, seg).Error; err != nil {
		t.Fatalf("inserting segment check run: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_failures (repo, segment_id, run_id, source, check_name) VALUES ('project:1', ?, ?, 'check', 'unit')`, seg, run.ID).Error; err != nil {
		t.Fatalf("inserting run failure: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_failures (repo, segment_id, source, check_name) VALUES ('project:1', ?, 'status', 'ci')`, seg).Error; err != nil {
		t.Fatalf("inserting segment failure: %v", err)
	}

	if err := db.Exec(`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at)
		VALUES ('project:2', 'main', 'train/main/keep', 'segment', 'base', 'head', 'tester', 'queued', ?)`, updated).Error; err != nil {
		t.Fatalf("inserting unrelated segment: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_check_runs (repo, segment_id, check_run_id, name) VALUES ('project:2', ?, 9999, 'keep')`, seg2).Error; err != nil {
		t.Fatalf("inserting unrelated check run: %v", err)
	}

	if err := db.Exec(`DELETE FROM train_segments WHERE id = ?`, seg).Error; err != nil {
		t.Fatalf("deleting segment for cascade: %v", err)
	}
	var runs, checkRuns, failures int64
	db.Raw(`SELECT COUNT(*) FROM train_runs WHERE segment_id = ?`, seg).Scan(&runs)
	db.Raw(`SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?`, seg).Scan(&checkRuns)
	db.Raw(`SELECT COUNT(*) FROM train_failures WHERE segment_id = ?`, seg).Scan(&failures)
	if runs != 0 || checkRuns != 0 || failures != 0 {
		t.Errorf("after deleting segment: runs=%d check_runs=%d failures=%d, want 0", runs, checkRuns, failures)
	}
	var unrelated int64
	db.Raw(`SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?`, seg2).Scan(&unrelated)
	if unrelated != 1 {
		t.Errorf("unrelated project check runs after segment delete = %d, want 1", unrelated)
	}

	runCascade := struct {
		ID int64
	}{}
	if err := db.Raw(`INSERT INTO train_runs (repo, segment_id, github_run_id) VALUES ('project:2', ?, 8002) RETURNING id`, seg2).Scan(&runCascade).Error; err != nil {
		t.Fatalf("inserting run for run cascade: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_check_runs (repo, run_id, segment_id, check_run_id, name) VALUES ('project:2', ?, ?, 7201, 'unit')`, runCascade.ID, seg2).Error; err != nil {
		t.Fatalf("inserting check run for run cascade: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_failures (repo, segment_id, run_id, source, check_name) VALUES ('project:2', ?, ?, 'check', 'unit')`, seg2, runCascade.ID).Error; err != nil {
		t.Fatalf("inserting failure for run cascade: %v", err)
	}
	if err := db.Exec(`DELETE FROM train_runs WHERE id = ?`, runCascade.ID).Error; err != nil {
		t.Fatalf("deleting run for cascade: %v", err)
	}
	var runCheckRuns, runFailures int64
	db.Raw(`SELECT COUNT(*) FROM train_check_runs WHERE run_id = ?`, runCascade.ID).Scan(&runCheckRuns)
	db.Raw(`SELECT COUNT(*) FROM train_failures WHERE run_id = ?`, runCascade.ID).Scan(&runFailures)
	if runCheckRuns != 0 || runFailures != 0 {
		t.Errorf("after deleting run: check_runs=%d failures=%d, want 0", runCheckRuns, runFailures)
	}
}

type migrationTestSegmentBackfill struct {
	ID               int64          `gorm:"column:id"`
	SessionID        sql.NullInt64  `gorm:"column:session_id"`
	VoidReason       string         `gorm:"column:void_reason"`
	VoidReasonDetail string         `gorm:"column:void_reason_detail"`
	VoidedAt         sql.NullString `gorm:"column:voided_at"`
}

type migrationTestEventColumns struct {
	ID               int64         `gorm:"column:id"`
	Repo             string        `gorm:"column:repo"`
	Type             string        `gorm:"column:type"`
	Payload          string        `gorm:"column:payload"`
	SegmentBranch    string        `gorm:"column:segment_branch"`
	SegmentHead      string        `gorm:"column:segment_head"`
	SegmentSessionID sql.NullInt64 `gorm:"column:segment_session_id"`
	ActorSessionID   sql.NullInt64 `gorm:"column:actor_session_id"`
	WindowSessionID  sql.NullInt64 `gorm:"column:window_session_id"`
}

// TestMigrationUpgradeBackfillFrom0001 checks that upgrading a 0001-only database adds the new columns with defaults, backfills void records and target capacity, and keeps old rows untouched.
func TestMigrationUpgradeBackfillFrom0001(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	schema, err := fs.ReadFile(trainMigrations().FS, "sqlite/0001_train_schema.sql")
	if err != nil {
		t.Fatalf("reading 0001_train_schema.sql: %v", err)
	}
	raw, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), slowStatementGormConfig())
	if err != nil {
		t.Fatalf("opening the 0001-only database: %v", err)
	}
	mustExec := func(statement string, args ...any) {
		t.Helper()
		if execErr := raw.Exec(statement, args...).Error; execErr != nil {
			t.Fatalf("seeding %q: %v", statement, execErr)
		}
	}
	mustExec(string(schema))
	mustExec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`)
	mustExec(`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
		trainMigrationModuleName, "0001_train_schema.sql", "2026-01-01T00:00:00Z")

	const seedAt = "2026-12-01T00:00:00Z"
	for _, seed := range []struct {
		repo         string
		target       string
		brokenDetail string
	}{
		{"project:1", "main", "legacy blocked detail"},
		{"project:1", "stable", ""},
		{"project:1", "release", ""},
		{"project:1", "empty", ""},
		{"project:2", "main", ""},
	} {
		mustExec(`INSERT INTO train_targets (repo, target, updated, broken_detail) VALUES (?, ?, ?, ?)`,
			seed.repo, seed.target, seedAt, seed.brokenDetail)
	}

	for _, seed := range []struct {
		id     int64
		repo   string
		target string
		branch string
		state  string
		ended  any
	}{
		{1, "project:1", "main", "train/main/one", "voided", "2026-12-01T01:00:00Z"},
		{2, "project:1", "main", "train/main/two", "voided", "2026-12-01T02:00:00Z"},
		{3, "project:1", "stable", "train/stable/three", "voided", "2026-12-01T03:00:00Z"},
		{4, "project:1", "stable", "train/stable/four", "landed", "2026-12-01T04:00:00Z"},
		{5, "project:1", "main", "train/main/five", "checking", nil},
		{6, "project:1", "release", "train/release/six", "voided", "2026-12-01T05:00:00Z"},
	} {
		mustExec(`INSERT INTO train_segments
			(id, repo, target, branch, kind, base, head, requested_by, state, accepted_at, ended)
			VALUES (?, ?, ?, ?, 'segment', 'base', 'head', 'tester', ?, ?, ?)`,
			seed.id, seed.repo, seed.target, seed.branch, seed.state, seedAt, seed.ended)
	}

	insertEvent := func(repo, target, eventType, payload string) int64 {
		t.Helper()
		var id int64
		if insertErr := raw.Raw(`INSERT INTO train_events (repo, target, at, type, payload)
			VALUES (?, ?, ?, ?, ?) RETURNING id`, repo, target, seedAt, eventType, payload).Scan(&id).Error; insertErr != nil {
			t.Fatalf("inserting %s event: %v", eventType, insertErr)
		}
		return id
	}
	insertEvent("project:1", "main", "segment_voided",
		`{"schema_version":1,"segment_id":1,"branch":"train/main/one","head":"head","reason":"cancelled","reason_detail":"stale detail"}`)
	insertEvent("project:1", "main", "segment_voided",
		`{"schema_version":1,"segment_id":1,"branch":"train/main/one","head":"head","reason":"superseded","reason_detail":"latest detail"}`)
	insertEvent("project:1", "main", "segment_passed",
		`{"schema_version":1,"segment_id":1,"reason":"not a void event"}`)
	const otherRepoPayload = `{"schema_version":1,"segment_id":1,"branch":"train/main/one","head":"head","reason":"other repo","reason_detail":"wrong detail"}`
	insertEvent("project:2", "main", "segment_voided", otherRepoPayload)
	cleanedID := insertEvent("project:1", "stable", "segment_voided",
		`{"schema_version":1,"segment_id":3,"reason":"cancelled","reason_detail":"cleaned detail"}`)
	mustExec(`DELETE FROM train_events WHERE id = ?`, cleanedID)
	insertEvent("project:1", "stable", "segment_voided",
		`{"schema_version":1,"segment_id":4,"reason":"ignored","reason_detail":"not voided"}`)
	insertEvent("project:1", "release", "segment_voided",
		`{"schema_version":1,"segment_id":6,"reason":"cancelled"}`)

	mustExec(`INSERT INTO train_actions (repo, target, kind, intent, result, status, created)
		VALUES (?, ?, 'land', '{}', ?, 'failed', ?)`,
		"project:1", "main", "legacy action result", seedAt)
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatalf("raw db handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("closing the 0001-only database: %v", err)
	}

	db, closeUpgraded := openTrainMigrationsAt(t, path)
	var totalRecords int64
	if err := db.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ?`, trainMigrationModuleName).Scan(&totalRecords).Error; err != nil {
		t.Fatalf("counting migration records after upgrade: %v", err)
	}
	if totalRecords != 4 {
		t.Errorf("migration records after upgrade = %d, want 4", totalRecords)
	}
	for _, file := range []string{"0001_train_schema.sql", "0002_train_events_notifications.sql", "0003_train_target_unavailable.sql", "0004_train_submit_windows.sql"} {
		var records int64
		if err := db.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
			trainMigrationModuleName, file).Scan(&records).Error; err != nil {
			t.Fatalf("counting %s records after upgrade: %v", file, err)
		}
		if records != 1 {
			t.Errorf("%s records after upgrade = %d, want 1", file, records)
		}
	}

	for _, want := range []struct {
		repo   string
		target string
		value  int64
	}{
		{"project:1", "main", 1},
		{"project:1", "stable", 0},
		{"project:1", "release", 0},
		{"project:1", "empty", 0},
		{"project:2", "main", 0},
	} {
		var got int64
		if err := db.Raw(`SELECT at_capacity FROM train_targets WHERE repo = ? AND target = ?`,
			want.repo, want.target).Scan(&got).Error; err != nil {
			t.Fatalf("reading at_capacity for %s/%s: %v", want.repo, want.target, err)
		}
		if got != want.value {
			t.Errorf("at_capacity for %s/%s = %d, want %d", want.repo, want.target, got, want.value)
		}
	}

	var unavailableCount int64
	if err := db.Raw(`SELECT COUNT(*) FROM train_target_unavailable WHERE repo = 'project:1' AND target = 'main'
		AND condition = 'full' AND ended_at IS NULL`).Scan(&unavailableCount).Error; err != nil {
		t.Fatalf("counting seeded target unavailable intervals after upgrade: %v", err)
	}
	if unavailableCount != 1 {
		t.Errorf("seeded target unavailable intervals after upgrade = %d, want 1", unavailableCount)
	}
	var totalUnavailable int64
	if err := db.Raw(`SELECT COUNT(*) FROM train_target_unavailable`).Scan(&totalUnavailable).Error; err != nil {
		t.Fatalf("counting all target unavailable intervals after upgrade: %v", err)
	}
	if totalUnavailable != 1 {
		t.Errorf("all target unavailable intervals after upgrade = %d, want 1", totalUnavailable)
	}

	var segments []migrationTestSegmentBackfill
	if err := db.Raw(`SELECT id, session_id, void_reason, void_reason_detail, CAST(voided_at AS TEXT) AS voided_at
		FROM train_segments WHERE id <= 6 ORDER BY id`).Scan(&segments).Error; err != nil {
		t.Fatalf("reading backfilled segments: %v", err)
	}
	if len(segments) != 6 {
		t.Fatalf("backfilled segments = %d, want 6", len(segments))
	}
	wantSegments := map[int64]struct {
		reason   string
		detail   string
		voidedAt sql.NullString
	}{
		1: {"superseded", "latest detail", sql.NullString{String: "2026-12-01T01:00:00Z", Valid: true}},
		2: {"", "", sql.NullString{String: "2026-12-01T02:00:00Z", Valid: true}},
		3: {"", "", sql.NullString{String: "2026-12-01T03:00:00Z", Valid: true}},
		4: {"", "", sql.NullString{}},
		5: {"", "", sql.NullString{}},
		6: {"cancelled", "", sql.NullString{String: "2026-12-01T05:00:00Z", Valid: true}},
	}
	for _, got := range segments {
		want, ok := wantSegments[got.ID]
		if !ok {
			t.Errorf("unexpected segment id %d", got.ID)
			continue
		}
		if got.SessionID.Valid {
			t.Errorf("segment %d session_id = %d, want NULL", got.ID, got.SessionID.Int64)
		}
		if got.VoidReason != want.reason || got.VoidReasonDetail != want.detail {
			t.Errorf("segment %d void reason/detail = %q/%q, want %q/%q",
				got.ID, got.VoidReason, got.VoidReasonDetail, want.reason, want.detail)
		}
		if got.VoidedAt != want.voidedAt {
			t.Errorf("segment %d voided_at = %+v, want %+v", got.ID, got.VoidedAt, want.voidedAt)
		}
	}

	var events []migrationTestEventColumns
	if err := db.Raw(`SELECT id, repo, type, payload, segment_branch, segment_head, segment_session_id, actor_session_id, window_session_id
		FROM train_events ORDER BY id`).Scan(&events).Error; err != nil {
		t.Fatalf("reading events after upgrade: %v", err)
	}
	if len(events) != 6 {
		t.Fatalf("events after upgrade = %d, want 6", len(events))
	}
	otherRepoFound := false
	for _, got := range events {
		if got.SegmentBranch != "" || got.SegmentHead != "" || got.SegmentSessionID.Valid || got.ActorSessionID.Valid || got.WindowSessionID.Valid {
			t.Errorf("old event %d internal columns = %q/%q/%v/%v/%v, want defaults",
				got.ID, got.SegmentBranch, got.SegmentHead, got.SegmentSessionID, got.ActorSessionID, got.WindowSessionID)
		}
		if got.Repo == "project:2" && got.Type == "segment_voided" {
			otherRepoFound = true
			if got.Payload != otherRepoPayload {
				t.Errorf("old event payload = %q, want unchanged %q", got.Payload, otherRepoPayload)
			}
		}
	}
	if !otherRepoFound {
		t.Error("the other-repo event is missing after upgrade")
	}

	var text string
	if err := db.Raw(`SELECT broken_detail FROM train_targets WHERE repo = 'project:1' AND target = 'main'`).Scan(&text).Error; err != nil {
		t.Fatalf("reading legacy blocked_detail: %v", err)
	}
	if text != "legacy blocked detail" {
		t.Errorf("legacy blocked_detail = %q, want unchanged", text)
	}
	if err := db.Raw(`SELECT result FROM train_actions WHERE repo = 'project:1' AND target = 'main'`).Scan(&text).Error; err != nil {
		t.Fatalf("reading legacy action: %v", err)
	}
	if text != "legacy action result" {
		t.Errorf("legacy action result = %q, want unchanged", text)
	}

	if err := db.Exec(`INSERT INTO train_targets (repo, target, updated) VALUES ('project:3', 'main', ?)`, seedAt).Error; err != nil {
		t.Fatalf("inserting a post-upgrade target: %v", err)
	}
	var newCapacity int64
	if err := db.Raw(`SELECT at_capacity FROM train_targets WHERE repo = 'project:3' AND target = 'main'`).Scan(&newCapacity).Error; err != nil {
		t.Fatalf("reading post-upgrade target default: %v", err)
	}
	if newCapacity != 0 {
		t.Errorf("post-upgrade target at_capacity = %d, want 0", newCapacity)
	}
	if err := db.Exec(`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at)
		VALUES ('project:3', 'main', 'train/main/new', 'segment', 'base', 'head', 'tester', 'checking', ?)`, seedAt).Error; err != nil {
		t.Fatalf("inserting a post-upgrade segment: %v", err)
	}
	var newSegment migrationTestSegmentBackfill
	if err := db.Raw(`SELECT session_id, void_reason, void_reason_detail, CAST(voided_at AS TEXT) AS voided_at
		FROM train_segments WHERE repo = 'project:3' ORDER BY id DESC LIMIT 1`).Scan(&newSegment).Error; err != nil {
		t.Fatalf("reading post-upgrade segment defaults: %v", err)
	}
	if newSegment.SessionID.Valid || newSegment.VoidReason != "" || newSegment.VoidReasonDetail != "" || newSegment.VoidedAt.Valid {
		t.Errorf("post-upgrade segment defaults = %+v, want NULL/empty/empty/NULL", newSegment)
	}
	if err := db.Exec(`INSERT INTO train_events (repo, target, at, type, payload)
		VALUES ('project:3', 'main', ?, 'target_paused', '{}')`, seedAt).Error; err != nil {
		t.Fatalf("inserting a post-upgrade event: %v", err)
	}
	var newEvent migrationTestEventColumns
	if err := db.Raw(`SELECT segment_branch, segment_head, segment_session_id, actor_session_id, window_session_id
		FROM train_events WHERE repo = 'project:3' ORDER BY id DESC LIMIT 1`).Scan(&newEvent).Error; err != nil {
		t.Fatalf("reading post-upgrade event defaults: %v", err)
	}
	if newEvent.SegmentBranch != "" || newEvent.SegmentHead != "" || newEvent.SegmentSessionID.Valid || newEvent.ActorSessionID.Valid || newEvent.WindowSessionID.Valid {
		t.Errorf("post-upgrade event defaults = %+v, want empty/empty/NULL/NULL/NULL", newEvent)
	}

	closeUpgraded()
	db2, _ := openTrainMigrationsAt(t, path)
	var rerunRecords int64
	if err := db2.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ?`, trainMigrationModuleName).Scan(&rerunRecords).Error; err != nil {
		t.Fatalf("counting migration records after rerun: %v", err)
	}
	if rerunRecords != 4 {
		t.Errorf("migration records after rerun = %d, want 4", rerunRecords)
	}
	var rerunSegment migrationTestSegmentBackfill
	if err := db2.Raw(`SELECT id, session_id, void_reason, void_reason_detail, CAST(voided_at AS TEXT) AS voided_at
		FROM train_segments WHERE id = 1`).Scan(&rerunSegment).Error; err != nil {
		t.Fatalf("reading backfilled segment after rerun: %v", err)
	}
	if rerunSegment.VoidReason != "superseded" || rerunSegment.VoidReasonDetail != "latest detail" {
		t.Errorf("rerun changed segment 1 void reason/detail = %q/%q", rerunSegment.VoidReason, rerunSegment.VoidReasonDetail)
	}
	var rerunCapacity int64
	if err := db2.Raw(`SELECT at_capacity FROM train_targets WHERE repo = 'project:1' AND target = 'main'`).Scan(&rerunCapacity).Error; err != nil {
		t.Fatalf("reading target capacity after rerun: %v", err)
	}
	if rerunCapacity != 1 {
		t.Errorf("target capacity after rerun = %d, want 1", rerunCapacity)
	}
	var rerunUnavailable int64
	if err := db2.Raw(`SELECT COUNT(*) FROM train_target_unavailable`).Scan(&rerunUnavailable).Error; err != nil {
		t.Fatalf("counting target unavailable intervals after rerun: %v", err)
	}
	if rerunUnavailable != 1 {
		t.Errorf("target unavailable intervals after rerun = %d, want 1", rerunUnavailable)
	}
}

// TestSchemaNewColumnsPersistThroughUpdates checks that the explicit update column sets persist the new notification columns.
func TestSchemaNewColumnsPersistThroughUpdates(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

	if err := st.createTarget(db, targetRow{Repo: "project:1", Target: "main", Updated: at, AtCapacity: true}); err != nil {
		t.Fatalf("creating target with at_capacity: %v", err)
	}
	target, ok, err := st.targetByKey(db, "project:1", "main")
	if err != nil || !ok {
		t.Fatalf("loading target: ok=%v err=%v", ok, err)
	}
	if !target.AtCapacity {
		t.Error("created target at_capacity = false, want true")
	}
	target.AtCapacity = false
	if updateErr := st.updateTarget(db, target); updateErr != nil {
		t.Fatalf("clearing target at_capacity: %v", updateErr)
	}
	if target, ok, err = st.targetByKey(db, "project:1", "main"); err != nil || !ok || target.AtCapacity {
		t.Errorf("target after clearing at_capacity = %+v (ok=%v err=%v), want false", target, ok, err)
	}
	target.AtCapacity = true
	if updateErr := st.updateTarget(db, target); updateErr != nil {
		t.Fatalf("setting target at_capacity: %v", updateErr)
	}
	if target, ok, err = st.targetByKey(db, "project:1", "main"); err != nil || !ok || !target.AtCapacity {
		t.Errorf("target after setting at_capacity = %+v (ok=%v err=%v), want true", target, ok, err)
	}

	segment := segmentRow{
		Repo: "project:1", Target: "main", Branch: "train/main/update", Kind: "segment",
		Base: "base", Head: "head", RequestedBy: "tester", State: "queued", AcceptedAt: at,
	}
	if insertErr := st.insertSegment(db, &segment); insertErr != nil {
		t.Fatalf("inserting segment: %v", insertErr)
	}
	sessionID := int64(42)
	voidedAt := at.Add(time.Hour)
	segment.SessionID = &sessionID
	segment.VoidReason = "cancelled"
	segment.VoidReasonDetail = "called by user"
	segment.VoidedAt = &voidedAt
	if updateErr := st.updateSegment(db, segment); updateErr != nil {
		t.Fatalf("updating segment notification columns: %v", updateErr)
	}
	loaded, ok, err := st.segmentByID(db, "project:1", segment.ID)
	if err != nil || !ok {
		t.Fatalf("loading updated segment: ok=%v err=%v", ok, err)
	}
	if loaded.SessionID == nil || *loaded.SessionID != sessionID ||
		loaded.VoidReason != "cancelled" || loaded.VoidReasonDetail != "called by user" ||
		loaded.VoidedAt == nil || !loaded.VoidedAt.Equal(voidedAt) {
		t.Errorf("updated segment columns = %+v session=%v voided_at=%v", loaded, loaded.SessionID, loaded.VoidedAt)
	}

	loaded.SessionID = nil
	loaded.VoidReason = ""
	loaded.VoidReasonDetail = ""
	loaded.VoidedAt = nil
	if clearErr := st.updateSegment(db, loaded); clearErr != nil {
		t.Fatalf("clearing segment notification columns: %v", clearErr)
	}
	cleared, ok, err := st.segmentByID(db, "project:1", segment.ID)
	if err != nil || !ok {
		t.Fatalf("loading cleared segment: ok=%v err=%v", ok, err)
	}
	if cleared.SessionID != nil || cleared.VoidReason != "" || cleared.VoidReasonDetail != "" || cleared.VoidedAt != nil {
		t.Errorf("cleared segment columns = %+v, want NULL/empty/empty/NULL", cleared)
	}
}

type migrationTestUnavailableRow struct {
	Repo      string     `gorm:"column:repo"`
	Target    string     `gorm:"column:target"`
	Condition string     `gorm:"column:condition"`
	StartedAt time.Time  `gorm:"column:started_at"`
	EndedAt   *time.Time `gorm:"column:ended_at"`
}

// TestMigrationTargetUnavailableConstraints checks the target unavailable table's
// condition check, partial open unique index, reopen behavior and lack of foreign keys.
func TestMigrationTargetUnavailableConstraints(t *testing.T) {
	db := newStoreTestDB(t)
	started := "2026-12-14T09:00:00Z"
	insert := func(repo, target, condition string, ended any) error {
		return db.Exec(`INSERT INTO train_target_unavailable (repo, target, condition, started_at, ended_at)
			VALUES (?, ?, ?, ?, ?)`, repo, target, condition, started, ended).Error
	}

	for _, condition := range []string{"broken", "paused", "full"} {
		if err := insert("project:1", "main", condition, nil); err != nil {
			t.Fatalf("inserting open %s interval: %v", condition, err)
		}
	}
	if err := insert("project:1", "main", "broken", nil); err == nil {
		t.Error("duplicate open (repo, target, condition) insert succeeded, want unique violation")
	}
	if err := insert("project:1", "main", "unknown", nil); err == nil {
		t.Error("insert with unknown condition succeeded, want CHECK violation")
	}
	if err := db.Exec(`UPDATE train_target_unavailable SET ended_at = ?
		WHERE repo = 'project:1' AND target = 'main' AND condition = 'broken'`, "2026-12-14T10:00:00Z").Error; err != nil {
		t.Fatalf("closing broken interval: %v", err)
	}
	if err := insert("project:1", "main", "broken", nil); err != nil {
		t.Fatalf("reopening broken interval after close: %v", err)
	}
	if err := insert("project:1", "release", "broken", nil); err != nil {
		t.Fatalf("inserting open interval for another target: %v", err)
	}
	if err := insert("project:2", "main", "broken", nil); err != nil {
		t.Fatalf("inserting open interval for another project: %v", err)
	}

	var open int64
	if err := db.Raw(`SELECT COUNT(*) FROM train_target_unavailable WHERE ended_at IS NULL`).Scan(&open).Error; err != nil {
		t.Fatalf("counting open intervals: %v", err)
	}
	if open != 5 {
		t.Errorf("open intervals = %d, want 5", open)
	}
}

// TestMigrationSubmitWindowConstraints checks the submit window table's
// check constraints, partial unique indexes and lack of foreign keys.
func TestMigrationSubmitWindowConstraints(t *testing.T) {
	db := newStoreTestDB(t)
	claimed := "2026-12-14T09:00:00Z"
	granted := "2026-12-14T09:00:00Z"
	expires := "2026-12-14T09:05:00Z"
	ended := "2026-12-14T09:01:00Z"

	insert := func(repo, target string, sessionID int64, segments, submitted int, state string, endReason, grantedAt, expiresAt, endedAt, segmentID any) error {
		return db.Exec(`INSERT INTO train_submit_windows
			(repo, target, session_id, tag, requested_by, segments, submitted, state, end_reason, claimed_at, granted_at, expires_at, ended_at, segment_id)
			VALUES (?, ?, ?, 'tag-1', 'tester', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repo, target, sessionID, segments, submitted, state, endReason, claimed, grantedAt, expiresAt, endedAt, segmentID).Error
	}
	held := func(repo, target string, sessionID int64) error {
		return insert(repo, target, sessionID, 2, 0, "held", nil, granted, expires, nil, nil)
	}
	waiting := func(repo, target string, sessionID int64) error {
		return insert(repo, target, sessionID, 2, 0, "waiting", nil, nil, nil, nil, nil)
	}

	if err := held("project:1", "main", 1); err != nil {
		t.Fatalf("inserting held window: %v", err)
	}
	if err := held("project:1", "main", 2); err == nil {
		t.Error("second held window for the same target succeeded, want unique violation")
	}
	if err := waiting("project:1", "main", 1); err == nil {
		t.Error("second open window for the same session and target succeeded, want unique violation")
	}
	if err := held("project:1", "release", 1); err != nil {
		t.Errorf("inserting held window for another target: %v", err)
	}
	if err := held("project:2", "main", 1); err != nil {
		t.Errorf("inserting held window for another project: %v", err)
	}
	if err := db.Exec(`UPDATE train_submit_windows SET state = 'ended', end_reason = 'released', ended_at = ?
		WHERE repo = 'project:1' AND target = 'main' AND session_id = 1`, ended).Error; err != nil {
		t.Fatalf("ending held window: %v", err)
	}
	if err := waiting("project:1", "main", 1); err != nil {
		t.Fatalf("inserting waiting window after ending prior window: %v", err)
	}
	if err := waiting("project:1", "main", 1); err == nil {
		t.Error("second waiting window for the same open session succeeded, want unique violation")
	}
	if err := held("project:1", "main", 2); err != nil {
		t.Fatalf("inserting held window after ending prior held window: %v", err)
	}

	invalid := []struct {
		name string
		run  func() error
	}{
		{"unknown state", func() error {
			return insert("project:1", "bad-state", 20, 1, 0, "open", nil, nil, nil, nil, nil)
		}},
		{"unknown end reason", func() error {
			return insert("project:1", "bad-reason", 21, 1, 0, "ended", "cancelled", nil, nil, ended, nil)
		}},
		{"zero segments", func() error {
			return insert("project:1", "zero-segments", 22, 0, 0, "waiting", nil, nil, nil, nil, nil)
		}},
		{"submitted greater than segments", func() error {
			return insert("project:1", "submitted-over", 23, 2, 3, "held", nil, granted, expires, nil, 1)
		}},
		{"ended without end reason", func() error {
			return insert("project:1", "ended-no-reason", 24, 1, 0, "ended", nil, nil, nil, ended, nil)
		}},
		{"ended without ended_at", func() error {
			return insert("project:1", "ended-no-time", 25, 1, 0, "ended", "released", nil, nil, nil, nil)
		}},
		{"held with end reason", func() error {
			return insert("project:1", "held-ended", 26, 1, 0, "held", "released", granted, expires, nil, nil)
		}},
		{"submitted end with fewer segments", func() error {
			return insert("project:1", "short-submitted-end", 27, 2, 1, "ended", "submitted", granted, expires, ended, 1)
		}},
		{"held without granted_at", func() error {
			return insert("project:1", "held-no-grant", 28, 1, 0, "held", nil, nil, expires, nil, nil)
		}},
		{"held without expires_at", func() error {
			return insert("project:1", "held-no-expiry", 29, 1, 0, "held", nil, granted, nil, nil, nil)
		}},
		{"waiting with submitted segments", func() error {
			return insert("project:1", "waiting-submitted", 30, 2, 1, "waiting", nil, nil, nil, nil, 1)
		}},
		{"segment id while unsubmitted", func() error {
			return insert("project:1", "segment-unsubmitted", 31, 2, 0, "held", nil, granted, expires, nil, 1)
		}},
		{"submitted without segment id", func() error {
			return insert("project:1", "submitted-no-segment", 32, 2, 1, "held", nil, granted, expires, nil, nil)
		}},
	}
	for _, tc := range invalid {
		if err := tc.run(); err == nil {
			t.Errorf("%s insert succeeded, want CHECK violation", tc.name)
		}
	}
	if err := insert("project:1", "completed", 33, 2, 2, "ended", "submitted", granted, expires, ended, 1); err != nil {
		t.Errorf("inserting valid submitted-ended window: %v", err)
	}
}

// TestMigrationUpgradeSeedTargetUnavailable upgrades a 0002 database and checks
// that 0003 seeds only currently active conditions for valid targets with the
// documented started_at fallback order and preserves existing data.
func TestMigrationUpgradeSeedTargetUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	readMigration := func(name string) string {
		t.Helper()
		data, err := fs.ReadFile(trainMigrations().FS, "sqlite/"+name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		return string(data)
	}
	raw, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), slowStatementGormConfig())
	if err != nil {
		t.Fatalf("opening the 0002 database: %v", err)
	}
	mustExec := func(statement string, args ...any) {
		t.Helper()
		if execErr := raw.Exec(statement, args...).Error; execErr != nil {
			t.Fatalf("seeding %q: %v", statement, execErr)
		}
	}
	mustExec(readMigration("0001_train_schema.sql"))
	mustExec(readMigration("0002_train_events_notifications.sql"))
	mustExec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`)
	for _, file := range []string{"0001_train_schema.sql", "0002_train_events_notifications.sql"} {
		mustExec(`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
			trainMigrationModuleName, file, "2026-01-01T00:00:00Z")
	}

	const seedAt = "2026-12-01T00:00:00Z"
	type targetSeed struct {
		repo        string
		target      string
		invalidAt   any
		brokenAt    any
		brokenHead  string
		paused      int
		pausedSince any
		atCapacity  int
	}
	targets := []targetSeed{
		{repo: "project:1", target: "main", brokenAt: "2026-12-01T01:00:00Z", brokenHead: "head-main"},
		{repo: "project:1", target: "stable", brokenAt: "2026-12-03T04:05:06Z", brokenHead: "head-stable"},
		{repo: "project:1", target: "release", brokenHead: "head-release"},
		{repo: "project:1", target: "paused-event", paused: 1, pausedSince: "2026-12-01T05:00:00Z"},
		{repo: "project:1", target: "paused-col", paused: 1, pausedSince: "2026-12-05T06:07:08Z"},
		{repo: "project:1", target: "paused-now", paused: 1},
		{repo: "project:1", target: "full", atCapacity: 1},
		{
			repo: "project:1", target: "all", brokenAt: "2026-12-06T07:08:09Z", brokenHead: "head-all",
			paused: 1, pausedSince: "2026-12-06T08:09:10Z", atCapacity: 1,
		},
		{
			repo: "project:1", target: "invalid", invalidAt: "2026-12-01T00:00:00Z",
			brokenAt: "2026-12-06T01:02:03Z", brokenHead: "head-invalid",
			paused: 1, pausedSince: "2026-12-06T04:05:06Z", atCapacity: 1,
		},
		{repo: "project:1", target: "idle"},
		{repo: "project:2", target: "main", paused: 1},
	}
	for _, target := range targets {
		mustExec(`INSERT INTO train_targets
			(repo, target, updated, invalid_at, broken_at, broken_head, paused, paused_since, at_capacity)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			target.repo, target.target, seedAt, target.invalidAt, target.brokenAt,
			target.brokenHead, target.paused, target.pausedSince, target.atCapacity)
	}

	insertEvent := func(repo, target, eventType, payload string) {
		t.Helper()
		mustExec(`INSERT INTO train_events (repo, target, at, type, payload) VALUES (?, ?, ?, ?, ?)`,
			repo, target, seedAt, eventType, payload)
	}
	// Latest opening event for project:1/main wins over an earlier opening event and broken_at.
	insertEvent("project:1", "main", "target_breakage_opened", `{"schema_version":1,"since":"2026-11-01T00:00:00Z"}`)
	insertEvent("project:1", "main", "target_breakage_opened", `{"schema_version":1,"since":"2026-12-02T03:04:05Z"}`)
	insertEvent("project:1", "main", "target_breakage_closed",
		`{"schema_version":1,"since":"2026-12-02T03:04:05Z","closed_at":"2026-12-03T00:00:00Z"}`)
	// A paused event for a target that is not paused must not leak into project:2/main.
	insertEvent("project:1", "main", "target_paused", `{"schema_version":1,"since":"2020-01-01T00:00:00Z"}`)
	// Latest opening event missing since falls back to broken_at.
	insertEvent("project:1", "stable", "target_breakage_opened", `{"schema_version":1}`)
	insertEvent("project:1", "paused-event", "target_paused", `{"schema_version":1,"since":"2026-11-05T00:00:00Z"}`)
	insertEvent("project:1", "paused-event", "target_paused", `{"schema_version":1,"since":"2026-12-04T05:06:07Z"}`)
	insertEvent("project:1", "paused-now", "target_paused", `{"schema_version":1}`)
	// Closed history for an inactive target and for an invalid target must not be backfilled.
	insertEvent("project:1", "idle", "target_breakage_opened", `{"schema_version":1,"since":"2026-11-01T00:00:00Z"}`)
	insertEvent("project:1", "idle", "target_breakage_closed",
		`{"schema_version":1,"since":"2026-11-01T00:00:00Z","closed_at":"2026-11-02T00:00:00Z"}`)
	insertEvent("project:1", "idle", "target_paused", `{"schema_version":1,"since":"2026-11-03T00:00:00Z"}`)
	insertEvent("project:1", "invalid", "target_breakage_opened", `{"schema_version":1,"since":"2026-11-04T00:00:00Z"}`)
	insertEvent("project:1", "invalid", "target_paused", `{"schema_version":1,"since":"2026-11-05T00:00:00Z"}`)

	var seededEvents int64
	if countErr := raw.Raw(`SELECT COUNT(*) FROM train_events`).Scan(&seededEvents).Error; countErr != nil {
		t.Fatalf("counting seeded events: %v", countErr)
	}
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatalf("raw database handle: %v", err)
	}
	if closeErr := sqlDB.Close(); closeErr != nil {
		t.Fatalf("closing the 0002 database: %v", closeErr)
	}

	before := time.Now().UTC().Truncate(time.Millisecond)
	db, closeUpgraded := openTrainMigrationsAt(t, path)
	after := time.Now().UTC().Add(time.Millisecond)

	var rows []migrationTestUnavailableRow
	if err := db.Raw(`SELECT repo, target, condition, started_at, ended_at
		FROM train_target_unavailable ORDER BY repo, target, condition`).Scan(&rows).Error; err != nil {
		t.Fatalf("reading upgraded target unavailable intervals: %v", err)
	}
	type intervalKey struct {
		repo      string
		target    string
		condition string
	}
	got := make(map[intervalKey]migrationTestUnavailableRow, len(rows))
	for _, row := range rows {
		key := intervalKey{row.Repo, row.Target, row.Condition}
		if _, duplicate := got[key]; duplicate {
			t.Errorf("duplicate interval row for %+v", key)
		}
		got[key] = row
		if row.EndedAt != nil {
			t.Errorf("upgraded interval %+v ended_at = %v, want NULL", key, row.EndedAt)
		}
	}

	exact := map[intervalKey]string{
		{"project:1", "main", "broken"}:         "2026-12-02T03:04:05Z",
		{"project:1", "stable", "broken"}:       "2026-12-03T04:05:06Z",
		{"project:1", "paused-event", "paused"}: "2026-12-04T05:06:07Z",
		{"project:1", "paused-col", "paused"}:   "2026-12-05T06:07:08Z",
		{"project:1", "all", "broken"}:          "2026-12-06T07:08:09Z",
		{"project:1", "all", "paused"}:          "2026-12-06T08:09:10Z",
	}
	nearMigration := []intervalKey{
		{"project:1", "release", "broken"},
		{"project:1", "paused-now", "paused"},
		{"project:1", "full", "full"},
		{"project:1", "all", "full"},
		{"project:2", "main", "paused"},
	}
	wantKeys := map[intervalKey]bool{}
	for key, want := range exact {
		wantKeys[key] = true
		row, ok := got[key]
		if !ok {
			t.Errorf("missing seeded interval %+v", key)
			continue
		}
		wantTime, err := time.Parse(time.RFC3339Nano, want)
		if err != nil {
			t.Fatalf("parsing expected time %q: %v", want, err)
		}
		if !row.StartedAt.Equal(wantTime) {
			t.Errorf("started_at for %+v = %v, want %v", key, row.StartedAt, wantTime)
		}
	}
	for _, key := range nearMigration {
		wantKeys[key] = true
		row, ok := got[key]
		if !ok {
			t.Errorf("missing seeded interval %+v", key)
			continue
		}
		if row.StartedAt.Before(before) || row.StartedAt.After(after) {
			t.Errorf("started_at for %+v = %v, want within migration window [%v, %v]",
				key, row.StartedAt, before, after)
		}
	}
	if len(rows) != len(wantKeys) {
		t.Errorf("seeded interval rows = %d (%+v), want %d", len(rows), rows, len(wantKeys))
	}
	for key := range got {
		if !wantKeys[key] {
			t.Errorf("unexpected seeded interval %+v", key)
		}
	}

	var totalRecords int64
	if err := db.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ?`, trainMigrationModuleName).Scan(&totalRecords).Error; err != nil {
		t.Fatalf("counting migration records after upgrade: %v", err)
	}
	if totalRecords != 4 {
		t.Errorf("migration records after upgrade = %d, want 4", totalRecords)
	}
	var eventsAfter int64
	if err := db.Raw(`SELECT COUNT(*) FROM train_events`).Scan(&eventsAfter).Error; err != nil {
		t.Fatalf("counting events after upgrade: %v", err)
	}
	if eventsAfter != seededEvents {
		t.Errorf("events after upgrade = %d, want %d preserved", eventsAfter, seededEvents)
	}
	var mainBrokenAt sql.NullString
	var mainBrokenHead string
	var mainPaused, mainAtCapacity int
	if err := db.Raw(`SELECT CAST(broken_at AS TEXT), broken_head, paused, at_capacity
		FROM train_targets WHERE repo = 'project:1' AND target = 'main'`).
		Row().Scan(&mainBrokenAt, &mainBrokenHead, &mainPaused, &mainAtCapacity); err != nil {
		t.Fatalf("reading main target state after upgrade: %v", err)
	}
	if !mainBrokenAt.Valid || mainBrokenHead != "head-main" || mainPaused != 0 || mainAtCapacity != 0 {
		t.Errorf("main target state after upgrade = broken_at %+v head %q paused %d capacity %d, want unchanged",
			mainBrokenAt, mainBrokenHead, mainPaused, mainAtCapacity)
	}

	closeUpgraded()
	db2, _ := openTrainMigrationsAt(t, path)
	var rerunRows int64
	if err := db2.Raw(`SELECT COUNT(*) FROM train_target_unavailable`).Scan(&rerunRows).Error; err != nil {
		t.Fatalf("counting intervals after rerun: %v", err)
	}
	if rerunRows != int64(len(wantKeys)) {
		t.Errorf("intervals after rerun = %d, want %d", rerunRows, len(wantKeys))
	}
	var rerunRecords int64
	if err := db2.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ?`, trainMigrationModuleName).Scan(&rerunRecords).Error; err != nil {
		t.Fatalf("counting migration records after rerun: %v", err)
	}
	if rerunRecords != 4 {
		t.Errorf("migration records after rerun = %d, want 4", rerunRecords)
	}
}

// slowStatementGormConfig returns a GORM config whose logger matches
// logger.Default except for the slow-statement threshold, which is
// dbtest.SlowStatementThreshold.
func slowStatementGormConfig() *gorm.Config {
	return &gorm.Config{Logger: logger.New(log.New(os.Stdout, "\r\n", log.LstdFlags), logger.Config{
		SlowThreshold:             dbtest.SlowStatementThreshold(),
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: false,
		Colorful:                  true,
	})}
}
