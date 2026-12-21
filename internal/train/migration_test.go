package train

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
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

// TestMigrationCreatesTrainSchema checks that the single fresh migration creates every train table, column, constraint and index.
func TestMigrationCreatesTrainSchema(t *testing.T) {
	resource := trainMigrations()
	entries, err := fs.ReadDir(resource.FS, "sqlite")
	if err != nil {
		t.Fatalf("reading sqlite migrations: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "0001_train_schema.sql" {
		t.Fatalf("sqlite migrations = %v, want only 0001_train_schema.sql", migrationTestNames(entries))
	}
	if _, err := fs.Stat(resource.FS, "sqlite/0001_train_schema.sql"); err != nil {
		t.Fatalf("the migration set does not hold sqlite/0001_train_schema.sql: %v", err)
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
		"train_targets",
	}
	if !reflect.DeepEqual(tables, wantTables) {
		t.Errorf("tables = %v, want %v", tables, wantTables)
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
		},
		"train_segments": {
			"id", "repo", "target", "branch", "kind", "base", "head", "tag", "requested_by",
			"state", "check_pr", "accepted_at", "ended", "why", "accepted_failure",
			"accept_reason", "failed_at", "diff_files", "check_wait_count", "check_wait_names",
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
	if column := migrationTestColumnMap(t, db, "train_targets")["last_cursor"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_targets.last_cursor default = %+v, want 0", column.Default)
	}
	if column := migrationTestColumnMap(t, db, "train_targets")["cleaned_event_id"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_targets.cleaned_event_id default = %+v, want 0", column.Default)
	}
	if column := migrationTestColumnMap(t, db, "train_segments")["check_wait_count"]; !column.Default.Valid || column.Default.String != "0" {
		t.Errorf("train_segments.check_wait_count default = %+v, want 0", column.Default)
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
	for _, table := range []string{"train_targets", "train_segments", "train_actions", "train_events"} {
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

// trainFixedDSN supplies an explicit SQLite path to the local registry used by openTrainMigrationsAt.
type trainFixedDSN struct {
	dsn string
}

func (r trainFixedDSN) Decode(path string, into any) error {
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
	reg.Supply(trainFixedDSN{dsn: dbtx.DSN(path)}, config.ModuleName)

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

// TestMigrationIdempotentRecorded checks that rerunning migrations on the same database keeps data and does not reapply the migration.
func TestMigrationIdempotentRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, closeFirst := openTrainMigrationsAt(t, path)
	if err := db.Exec(`INSERT INTO train_targets (repo, target, updated) VALUES ('project:1', 'main', '2026-12-14T09:00:00Z')`).Error; err != nil {
		t.Fatalf("inserting a target before the second migration run: %v", err)
	}
	closeFirst()

	db2, _ := openTrainMigrationsAt(t, path)
	var records int64
	if err := db2.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
		trainMigrationModuleName, "0001_train_schema.sql").Scan(&records).Error; err != nil {
		t.Fatalf("counting migration records after the second run: %v", err)
	}
	if records != 1 {
		t.Errorf("migration records after the second run = %d, want 1", records)
	}
	var targets int64
	if err := db2.Raw(`SELECT COUNT(*) FROM train_targets WHERE repo = 'project:1' AND target = 'main'`).Scan(&targets).Error; err != nil {
		t.Fatalf("counting targets after the second run: %v", err)
	}
	if targets != 1 {
		t.Errorf("targets after the second run = %d, want 1", targets)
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
