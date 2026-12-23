package external

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func insertCIHistoryRows(t *testing.T, db *gorm.DB, id ProjectID, at time.Time) {
	t.Helper()
	stamp := timeText(at)
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO external_ci_attempts (project_id, "run", attempt, "commit", created_at) VALUES (?, 1, 1, 'c1', ?)`, []any{id, stamp}},
		{`INSERT INTO external_ci_tracked (project_id, "run", "commit", created_at) VALUES (?, 1, 'c1', ?)`, []any{id, stamp}},
		{`INSERT INTO external_ci_carried (project_id, "commit", created_at) VALUES (?, 'c1', ?)`, []any{id, stamp}},
	}
	for _, statement := range statements {
		if err := db.Exec(statement.query, statement.args...).Error; err != nil {
			t.Fatalf("insert CI history row with %q: %v", statement.query, err)
		}
	}
}

func countCIHistoryRows(t *testing.T, db *gorm.DB, id ProjectID) map[string]int {
	t.Helper()
	out := make(map[string]int, 3)
	for _, table := range []string{"external_ci_attempts", "external_ci_tracked", "external_ci_carried"} {
		var count int
		if err := db.Raw("SELECT count(*) FROM "+table+" WHERE project_id = ?", id).Scan(&count).Error; err != nil {
			t.Fatalf("count %s rows: %v", table, err)
		}
		out[table] = count
	}
	return out
}

func TestExternalCIWriteBaseline(t *testing.T) {
	t.Parallel()

	t.Run("creates github row", func(t *testing.T) {
		t.Parallel()

		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone")
		at := testSnapshotStart.Add(123 * time.Millisecond)
		if err := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
			return writeCIBaseline(tx, id, at)
		}); err != nil {
			t.Fatalf("writeCIBaseline: %v", err)
		}
		row, err := loadPositionRow(m.db, id, string(SourceGitHub))
		if err != nil {
			t.Fatalf("loadPositionRow: %v", err)
		}
		if !row.exists {
			t.Fatal("writeCIBaseline did not create the github position row")
		}
		keys, err := decodePositions(row.positions)
		if err != nil {
			t.Fatalf("decode positions: %v", err)
		}
		want := map[string]string{
			ciBaselineKey: timeText(at),
			ciSinceKey:    timeText(at.Add(-ciBaselineSpan)),
			ciRecheckKey:  ciRecheckPending,
		}
		if !reflect.DeepEqual(keys, want) {
			t.Errorf("positions = %v, want %v", keys, want)
		}
	})

	t.Run("preserves columns and keys", func(t *testing.T) {
		t.Parallel()

		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone")
		t1 := testSnapshotStart
		t2 := t1.Add(time.Hour)
		oldKeys, err := encodePositions(map[string]string{
			commentsSinceKey:    "comments-since",
			commentsBaselineKey: "comments-baseline",
			"issues.since":      "issues-since",
			"pulls.since":       "pulls-since",
			ciJudgedPositionKey: "42",
			ciWindowKey:         timeText(t1),
			ciBaselineKey:       timeText(t1),
			ciSinceKey:          timeText(t1.Add(-time.Hour)),
			ciRecheckKey:        "old",
		})
		if err != nil {
			t.Fatalf("encode old positions: %v", err)
		}
		if err = m.db.Exec(
			`INSERT INTO external_positions
				(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, string(SourceGitHub), timeText(t1), 2, timeText(t2), oldKeys, "tip",
			`{"commit":"c1"}`, timeText(t2),
		).Error; err != nil {
			t.Fatalf("insert github position: %v", err)
		}
		at := t2.Add(456 * time.Millisecond)
		if err = dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
			return writeCIBaseline(tx, id, at)
		}); err != nil {
			t.Fatalf("writeCIBaseline: %v", err)
		}
		row, err := loadPositionRow(m.db, id, string(SourceGitHub))
		if err != nil {
			t.Fatalf("loadPositionRow: %v", err)
		}
		if row.readAt != timeText(t1) || row.failures != 2 || row.firstFailureAt != timeText(t2) ||
			row.targetHead != "tip" || row.ciFailing != `{"commit":"c1"}` || row.ciFailingSince != timeText(t2) {
			t.Errorf("position columns changed: %+v", row)
		}
		keys, err := decodePositions(row.positions)
		if err != nil {
			t.Fatalf("decode positions: %v", err)
		}
		want := map[string]string{
			commentsSinceKey:    "comments-since",
			commentsBaselineKey: "comments-baseline",
			"issues.since":      "issues-since",
			"pulls.since":       "pulls-since",
			ciJudgedPositionKey: "42",
			ciBaselineKey:       timeText(at),
			ciSinceKey:          timeText(at.Add(-ciBaselineSpan)),
			ciRecheckKey:        ciRecheckPending,
		}
		if !reflect.DeepEqual(keys, want) {
			t.Errorf("positions = %v, want %v", keys, want)
		}
	})
}

type ciHistoryColumn struct {
	Name       string
	Type       string
	NotNull    int
	Default    string
	HasDefault bool
	PK         int
}

func readCIHistoryColumns(t *testing.T, db *gorm.DB, table string) []ciHistoryColumn {
	t.Helper()

	rows, err := db.Raw("PRAGMA table_info(" + table + ")").Rows()
	if err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var columns []ciHistoryColumn
	for rows.Next() {
		var (
			cid     int
			column  ciHistoryColumn
			def     sql.NullString
			notNull int
		)
		if err := rows.Scan(&cid, &column.Name, &column.Type, &notNull, &def, &column.PK); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		column.NotNull = notNull
		column.Default = def.String
		column.HasDefault = def.Valid
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read table_info(%s): %v", table, err)
	}
	return columns
}

type ciHistoryForeignKey struct {
	Table    string
	From     string
	To       string
	OnUpdate string
	OnDelete string
}

func readCIHistoryForeignKeys(t *testing.T, db *gorm.DB, table string) []ciHistoryForeignKey {
	t.Helper()

	rows, err := db.Raw(fmt.Sprintf(`PRAGMA foreign_key_list('%s')`, table)).Rows()
	if err != nil {
		t.Fatalf("foreign_key_list(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var keys []ciHistoryForeignKey
	for rows.Next() {
		var (
			id, seq          int
			tableName        string
			from, to         string
			onUpdate, delete string
			match            string
		)
		if err := rows.Scan(&id, &seq, &tableName, &from, &to, &onUpdate, &delete, &match); err != nil {
			t.Fatalf("scan foreign_key_list(%s): %v", table, err)
		}
		keys = append(keys, ciHistoryForeignKey{
			Table:    tableName,
			From:     from,
			To:       to,
			OnUpdate: onUpdate,
			OnDelete: delete,
		})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read foreign_key_list(%s): %v", table, err)
	}
	return keys
}

type ciHistoryIndex struct {
	Columns []string
	Unique  bool
}

func readCIHistoryIndexes(t *testing.T, db *gorm.DB, table string) map[string]ciHistoryIndex {
	t.Helper()

	rows, err := db.Raw(fmt.Sprintf(`PRAGMA index_list('%s')`, table)).Rows()
	if err != nil {
		t.Fatalf("index_list(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	type listedIndex struct {
		name   string
		unique bool
	}
	var listed []listedIndex
	for rows.Next() {
		var (
			seq     int
			name    string
			unique  int
			origin  string
			partial int
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			t.Fatalf("scan index_list(%s): %v", table, err)
		}
		listed = append(listed, listedIndex{name: name, unique: unique != 0})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read index_list(%s): %v", table, err)
	}
	indexes := make(map[string]ciHistoryIndex, len(listed))
	for _, index := range listed {
		func() {
			info, err := db.Raw(fmt.Sprintf(`PRAGMA index_info('%s')`, index.name)).Rows()
			if err != nil {
				t.Fatalf("index_info(%s): %v", index.name, err)
			}
			defer func() { _ = info.Close() }()
			var columns []string
			for info.Next() {
				var (
					seqno, cid int
					column     string
				)
				if err := info.Scan(&seqno, &cid, &column); err != nil {
					t.Fatalf("scan index_info(%s): %v", index.name, err)
				}
				columns = append(columns, column)
			}
			if err := info.Err(); err != nil {
				t.Fatalf("read index_info(%s): %v", index.name, err)
			}
			indexes[index.name] = ciHistoryIndex{Columns: columns, Unique: index.unique}
		}()
	}
	return indexes
}

func ciHistoryTableSQL(t *testing.T, db *gorm.DB, table string) string {
	t.Helper()

	var statement string
	if err := db.Raw(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
	).Scan(&statement).Error; err != nil {
		t.Fatalf("read sqlite_master for %s: %v", table, err)
	}
	if statement == "" {
		t.Fatalf("sqlite_master has no CREATE TABLE for %s", table)
	}
	return statement
}

func TestExternalCIHistoryMigrations(t *testing.T) {
	t.Parallel()

	t.Run("schema and indexes", func(t *testing.T) {
		t.Parallel()

		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})

		wantColumns := map[string][]ciHistoryColumn{
			"external_ci_attempts": {
				{Name: "project_id", Type: "INTEGER", NotNull: 1, PK: 1},
				{Name: "run", Type: "INTEGER", NotNull: 1, PK: 2},
				{Name: "attempt", Type: "INTEGER", NotNull: 1, PK: 3},
				{Name: "commit", Type: "TEXT", NotNull: 1},
				{Name: "created_at", Type: "TEXT", NotNull: 1},
				{Name: "started_at", Type: "TEXT"},
				{Name: "finished_at", Type: "TEXT"},
				{Name: "conclusion", Type: "TEXT", NotNull: 1, Default: "''", HasDefault: true},
				{Name: "failed_jobs", Type: "TEXT", NotNull: 1, Default: "'[]'", HasDefault: true},
				{Name: "url", Type: "TEXT", NotNull: 1, Default: "''", HasDefault: true},
			},
			"external_ci_tracked": {
				{Name: "project_id", Type: "INTEGER", NotNull: 1, PK: 1},
				{Name: "run", Type: "INTEGER", NotNull: 1, PK: 2},
				{Name: "commit", Type: "TEXT", NotNull: 1},
				{Name: "created_at", Type: "TEXT", NotNull: 1},
				{Name: "tracked_at", Type: "TEXT"},
				{Name: "last_read_at", Type: "TEXT"},
			},
			"external_ci_carried": {
				{Name: "project_id", Type: "INTEGER", NotNull: 1, PK: 1},
				{Name: "commit", Type: "TEXT", NotNull: 1, PK: 2},
				{Name: "created_at", Type: "TEXT", NotNull: 1},
				{Name: "announced", Type: "INTEGER", NotNull: 1, Default: "0", HasDefault: true},
				{Name: "listing", Type: "TEXT", NotNull: 1, Default: "''", HasDefault: true},
				{Name: "list_failed_at", Type: "TEXT"},
				{Name: "list_failures", Type: "INTEGER", NotNull: 1, Default: "0", HasDefault: true},
			},
		}
		wantPKs := map[string][]string{
			"external_ci_attempts": {"project_id", "run", "attempt"},
			"external_ci_tracked":  {"project_id", "run"},
			"external_ci_carried":  {"project_id", "commit"},
		}
		wantFKs := []ciHistoryForeignKey{{
			Table: "projects", From: "project_id", To: "id", OnUpdate: "NO ACTION", OnDelete: "CASCADE",
		}}
		wantIndexes := map[string]map[string]ciHistoryIndex{
			"external_ci_attempts": {
				"external_ci_attempts_commit":             {Columns: []string{"project_id", "commit", "run", "attempt"}},
				"sqlite_autoindex_external_ci_attempts_1": {Columns: []string{"project_id", "run", "attempt"}, Unique: true},
			},
			"external_ci_tracked": {
				"external_ci_tracked_read":               {Columns: []string{"project_id", "last_read_at", "run"}},
				"external_ci_tracked_created":            {Columns: []string{"project_id", "created_at", "run"}},
				"sqlite_autoindex_external_ci_tracked_1": {Columns: []string{"project_id", "run"}, Unique: true},
			},
			"external_ci_carried": {
				"external_ci_carried_listing":            {Columns: []string{"project_id", "listing", "list_failed_at", "created_at"}},
				"sqlite_autoindex_external_ci_carried_1": {Columns: []string{"project_id", "commit"}, Unique: true},
			},
		}

		for _, table := range []string{"external_ci_attempts", "external_ci_tracked", "external_ci_carried"} {
			if !m.db.Migrator().HasTable(table) {
				t.Fatalf("table %q was not created", table)
			}
			columns := readCIHistoryColumns(t, m.db, table)
			if !reflect.DeepEqual(columns, wantColumns[table]) {
				t.Errorf("%s columns = %+v, want %+v", table, columns, wantColumns[table])
			}
			if got := testTablePrimaryKey(t, m.db, table); !slices.Equal(got, wantPKs[table]) {
				t.Errorf("%s primary key = %v, want %v", table, got, wantPKs[table])
			}
			if got := readCIHistoryForeignKeys(t, m.db, table); !reflect.DeepEqual(got, wantFKs) {
				t.Errorf("%s foreign keys = %+v, want %+v", table, got, wantFKs)
			}
			if got := readCIHistoryIndexes(t, m.db, table); !reflect.DeepEqual(got, wantIndexes[table]) {
				t.Errorf("%s indexes = %+v, want %+v", table, got, wantIndexes[table])
			}
			for _, column := range columns {
				switch column.Name {
				case "processed_at", "applied", "checked_at":
					t.Errorf("%s has forbidden marker column %q", table, column.Name)
				}
			}
			var count int
			if err := m.db.Raw("SELECT count(*) FROM " + table).Scan(&count).Error; err != nil {
				t.Fatalf("count rows in %s: %v", table, err)
			}
			if count != 0 {
				t.Errorf("%s rows after migration = %d, want 0", table, count)
			}
		}
		trackedColumns := readCIHistoryColumns(t, m.db, "external_ci_tracked")
		if !slices.ContainsFunc(trackedColumns, func(c ciHistoryColumn) bool {
			return c.Name == "last_read_at" && c.Type == "TEXT" && c.NotNull == 0
		}) {
			t.Errorf("external_ci_tracked columns = %+v, want nullable TEXT last_read_at", trackedColumns)
		}

		attemptsSQL := ciHistoryTableSQL(t, m.db, "external_ci_attempts")
		for _, fragment := range []string{`"run"`, `"commit"`, "REFERENCES projects (id) ON DELETE CASCADE"} {
			if !strings.Contains(attemptsSQL, fragment) {
				t.Errorf("external_ci_attempts SQL lacks %q:\n%s", fragment, attemptsSQL)
			}
		}
		trackedSQL := ciHistoryTableSQL(t, m.db, "external_ci_tracked")
		for _, fragment := range []string{`"run"`, `"commit"`, "REFERENCES projects (id) ON DELETE CASCADE"} {
			if !strings.Contains(trackedSQL, fragment) {
				t.Errorf("external_ci_tracked SQL lacks %q:\n%s", fragment, trackedSQL)
			}
		}
		carriedSQL := ciHistoryTableSQL(t, m.db, "external_ci_carried")
		for _, fragment := range []string{
			`"commit"`,
			"REFERENCES projects (id) ON DELETE CASCADE",
			"CHECK (announced >= 0)",
			"CHECK (listing IN ('', 'done', 'truncated'))",
			"CHECK (list_failures >= 0)",
		} {
			if !strings.Contains(carriedSQL, fragment) {
				t.Errorf("external_ci_carried SQL lacks %q:\n%s", fragment, carriedSQL)
			}
		}
	})

	t.Run("constraints and cascade", func(t *testing.T) {
		t.Parallel()

		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone")
		other := addProject(t, m, Project{
			Name: "example/other", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone-other")

		exec := func(project ProjectID, query string, args ...any) error {
			t.Helper()
			if project != 0 {
				args = append([]any{project}, args...)
			}
			return m.db.Exec(query, args...).Error
		}
		if err := exec(id, `INSERT INTO external_ci_attempts (project_id, "run", attempt, "commit", created_at) VALUES (?, 1, 1, 'c1', ?)`,
			timeText(testSnapshotStart)); err != nil {
			t.Fatalf("insert attempt: %v", err)
		}
		var (
			conclusion, failedJobs, url string
			startedNull, finishedNull   int
		)
		if err := m.db.Raw(
			`SELECT conclusion, failed_jobs, url, started_at IS NULL, finished_at IS NULL FROM external_ci_attempts WHERE project_id = ?`,
			id,
		).Row().Scan(&conclusion, &failedJobs, &url, &startedNull, &finishedNull); err != nil {
			t.Fatalf("read attempt defaults: %v", err)
		}
		if conclusion != "" || failedJobs != "[]" || url != "" || startedNull != 1 || finishedNull != 1 {
			t.Errorf("attempt defaults = %q/%q/%q/%d/%d, want empty/[]/empty/1/1", conclusion, failedJobs, url, startedNull, finishedNull)
		}
		if err := exec(id, `INSERT INTO external_ci_attempts (project_id, "run", attempt, "commit", created_at) VALUES (?, 1, 1, 'c2', ?)`,
			timeText(testSnapshotStart)); err == nil {
			t.Error("inserting a duplicate (project_id, run, attempt) succeeded")
		}

		if err := exec(id, `INSERT INTO external_ci_tracked (project_id, "run", "commit", created_at) VALUES (?, 1, 'c1', ?)`,
			timeText(testSnapshotStart)); err != nil {
			t.Fatalf("insert tracked: %v", err)
		}
		var trackedNull int
		if err := m.db.Raw(
			`SELECT tracked_at IS NULL AND last_read_at IS NULL FROM external_ci_tracked WHERE project_id = ?`,
			id,
		).Row().Scan(&trackedNull); err != nil {
			t.Fatalf("read tracked defaults: %v", err)
		}
		if trackedNull != 1 {
			t.Error("tracked_at and last_read_at were not NULL by default")
		}
		if err := exec(id, `INSERT INTO external_ci_tracked (project_id, "run", "commit", created_at) VALUES (?, 1, 'c2', ?)`,
			timeText(testSnapshotStart)); err == nil {
			t.Error("inserting a duplicate (project_id, run) succeeded")
		}

		if err := exec(id, `INSERT INTO external_ci_carried (project_id, "commit", created_at) VALUES (?, 'c1', ?)`,
			timeText(testSnapshotStart)); err != nil {
			t.Fatalf("insert carried: %v", err)
		}
		var (
			announced, listFailures int
			listing                 string
			listFailedNull          int
		)
		if err := m.db.Raw(
			`SELECT announced, listing, list_failed_at IS NULL, list_failures FROM external_ci_carried WHERE project_id = ?`,
			id,
		).Row().Scan(&announced, &listing, &listFailedNull, &listFailures); err != nil {
			t.Fatalf("read carried defaults: %v", err)
		}
		if announced != 0 || listing != "" || listFailedNull != 1 || listFailures != 0 {
			t.Errorf("carried defaults = %d/%q/%d/%d, want 0/empty/1/0", announced, listing, listFailedNull, listFailures)
		}
		if err := exec(id, `INSERT INTO external_ci_carried (project_id, "commit", created_at) VALUES (?, 'c1', ?)`,
			timeText(testSnapshotStart)); err == nil {
			t.Error("inserting a duplicate (project_id, commit) succeeded")
		}
		for _, query := range []string{
			`UPDATE external_ci_carried SET announced = -1 WHERE project_id = ?`,
			`UPDATE external_ci_carried SET listing = 'pending' WHERE project_id = ?`,
			`UPDATE external_ci_carried SET list_failures = -1 WHERE project_id = ?`,
		} {
			if err := exec(id, query); err == nil {
				t.Errorf("constraint accepted invalid value: %s", query)
			}
		}
		for _, listingValue := range []string{"done", "truncated", ""} {
			if err := m.db.Exec(`UPDATE external_ci_carried SET listing = ? WHERE project_id = ?`, listingValue, id).Error; err != nil {
				t.Errorf("listing %q was rejected: %v", listingValue, err)
			}
		}

		if err := exec(other, `INSERT INTO external_ci_attempts (project_id, "run", attempt, "commit", created_at) VALUES (?, 1, 1, 'c1', ?)`,
			timeText(testSnapshotStart)); err != nil {
			t.Errorf("inserting the same attempt key for another project failed: %v", err)
		}
		if err := exec(other, `INSERT INTO external_ci_tracked (project_id, "run", "commit", created_at) VALUES (?, 1, 'c1', ?)`,
			timeText(testSnapshotStart)); err != nil {
			t.Errorf("inserting the same tracked key for another project failed: %v", err)
		}
		if err := exec(other, `INSERT INTO external_ci_carried (project_id, "commit", created_at) VALUES (?, 'c1', ?)`,
			timeText(testSnapshotStart)); err != nil {
			t.Errorf("inserting the same carried key for another project failed: %v", err)
		}
		for _, query := range []string{
			`INSERT INTO external_ci_attempts (project_id, "run", attempt, "commit", created_at) VALUES (9999, 1, 1, 'c9', '')`,
			`INSERT INTO external_ci_tracked (project_id, "run", "commit", created_at) VALUES (9999, 1, 'c9', '')`,
			`INSERT INTO external_ci_carried (project_id, "commit", created_at) VALUES (9999, 'c9', '')`,
		} {
			if err := m.db.Exec(query).Error; err == nil {
				t.Errorf("inserting a row for a missing project succeeded: %s", query)
			}
		}

		if err := m.db.Exec(`DELETE FROM projects WHERE id = ?`, id).Error; err != nil {
			t.Fatalf("delete project: %v", err)
		}
		for _, table := range []string{"external_ci_attempts", "external_ci_tracked", "external_ci_carried"} {
			var deletedCount, otherCount int
			if err := m.db.Raw("SELECT count(*) FROM "+table+" WHERE project_id = ?", id).Scan(&deletedCount).Error; err != nil {
				t.Fatalf("count deleted project rows in %s: %v", table, err)
			}
			if err := m.db.Raw("SELECT count(*) FROM "+table+" WHERE project_id = ?", other).Scan(&otherCount).Error; err != nil {
				t.Fatalf("count other project rows in %s: %v", table, err)
			}
			if deletedCount != 0 || otherCount != 1 {
				t.Errorf("%s rows after project delete = %d/%d, want 0/1", table, deletedCount, otherCount)
			}
		}
	})

	t.Run("upgrade", func(t *testing.T) {
		t.Parallel()

		files := fstest.MapFS{}
		for _, name := range []string{
			"0001_projects.sql",
			"0002_observation.sql",
			"0003_issue_metadata.sql",
			"0004_external_issue_comments.sql",
		} {
			body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/"+name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			files["sqlite/"+name] = &fstest.MapFile{Data: body}
		}
		oldModule := core.Module{
			Name:      ModuleName,
			Resources: []any{speeddb.Migrations{FS: files}},
		}
		dir := t.TempDir()
		first := &fixedTempDirTB{TB: t, dir: dir}
		t.Cleanup(first.runCleanups)
		firstDB := dbtest.Open(first, oldModule)
		if err := firstDB.Exec(
			`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
			42, "example/old", "main", "base", "/clone", timeText(testSnapshotStart),
		).Error; err != nil {
			t.Fatalf("insert old project: %v", err)
		}
		var projectID ProjectID
		if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 42).Scan(&projectID).Error; err != nil {
			t.Fatalf("read old project id: %v", err)
		}
		if err := firstDB.Exec(
			`INSERT INTO external_target_ci (project_id, "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at)
			 VALUES (?, 'old-ci', 2, 1, 77, ?, NULL, 'none', '[]', 'https://example.test/run/77', ?)`,
			projectID, timeText(testSnapshotStart), timeText(testSnapshotStart),
		).Error; err != nil {
			t.Fatalf("insert old target CI: %v", err)
		}
		oldTargetCIColumns := testTableColumns(t, firstDB, "external_target_ci")
		oldPositions := `{"comments.since":"2026-03-01T00:00:00Z","ci.baseline":"2026-02-04T00:00:00Z","ci.judged":"-"}`
		if err := firstDB.Exec(
			`INSERT INTO external_positions (project_id, source, positions) VALUES (?, ?, ?)`,
			projectID, string(SourceGitHub), oldPositions,
		).Error; err != nil {
			t.Fatalf("insert old position: %v", err)
		}
		if err := firstDB.Exec(
			`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
			 VALUES (?, 55, 7, ?, 3)`,
			projectID, timeText(testSnapshotStart),
		).Error; err != nil {
			t.Fatalf("insert old issue comment: %v", err)
		}
		first.runCleanups()

		second := &fixedTempDirTB{TB: t, dir: dir}
		t.Cleanup(second.runCleanups)
		db := dbtest.Open(second, Module(Options{Clock: testclock.New(testSnapshotStart)}))

		var filesAfter []string
		if err := db.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&filesAfter).Error; err != nil {
			t.Fatalf("read migration records: %v", err)
		}
		wantFiles := []string{
			"0001_projects.sql",
			"0002_observation.sql",
			"0003_issue_metadata.sql",
			"0004_external_issue_comments.sql",
			"0005_external_ci_history.sql",
			"0006_external_ci_upgrade_seed.sql",
		}
		if !slices.Equal(filesAfter, wantFiles) {
			t.Errorf("migration files = %v, want %v", filesAfter, wantFiles)
		}
		wantCounts := map[string]int{
			"external_ci_attempts": 0,
			"external_ci_tracked":  1,
			"external_ci_carried":  1,
		}
		for _, table := range []string{"external_ci_attempts", "external_ci_tracked", "external_ci_carried"} {
			if !db.Migrator().HasTable(table) {
				t.Errorf("table %q was not created by the upgrade", table)
			}
			var count int
			if err := db.Raw("SELECT count(*) FROM " + table).Scan(&count).Error; err != nil {
				t.Fatalf("count rows in %s after upgrade: %v", table, err)
			}
			if count != wantCounts[table] {
				t.Errorf("%s rows after upgrade = %d, want %d", table, count, wantCounts[table])
			}
		}
		if got := testTableColumns(t, db, "external_target_ci"); !slices.Equal(got, oldTargetCIColumns) {
			t.Errorf("external_target_ci columns changed from %v to %v", oldTargetCIColumns, got)
		}
		var (
			run, attempt, announced int64
			finishedNull            int
			result, failed, url     string
		)
		if err := db.Raw(
			`SELECT "run", attempt, announced, finished_at IS NULL, result, failed, url
			 FROM external_target_ci WHERE project_id = ? AND "commit" = 'old-ci'`, projectID,
		).Row().Scan(&run, &attempt, &announced, &finishedNull, &result, &failed, &url); err != nil {
			t.Fatalf("read old target CI after upgrade: %v", err)
		}
		if run != 77 || attempt != 2 || announced != 1 || finishedNull != 1 ||
			result != "none" || failed != "[]" || url != "https://example.test/run/77" {
			t.Errorf("old target CI = %d/%d/%d/%d/%q/%q/%q, want preserved values",
				run, attempt, announced, finishedNull, result, failed, url)
		}
		row, err := loadPositionRow(db, projectID, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load old position after upgrade: %v", err)
		}
		if row.positions != oldPositions {
			t.Errorf("positions after upgrade = %q, want %q", row.positions, oldPositions)
		}
		comments := readIssueCommentRows(t, db)
		wantComments := []issueCommentRow{{
			ProjectID: projectID, CommentID: 55, Issue: 7, CreatedAt: timeText(testSnapshotStart), Seq: 3,
		}}
		if !reflect.DeepEqual(comments, wantComments) {
			t.Errorf("issue comments after upgrade = %+v, want %+v", comments, wantComments)
		}
	})
}

type ciUpgradeTargetCIRow struct {
	ProjectID  ProjectID
	Commit     string
	Attempt    int
	Announced  int
	Run        int64
	StartedAt  sql.NullString
	FinishedAt sql.NullString
	Result     string
	Failed     string
	URL        string
	CreatedAt  sql.NullString
}

func readCIUpgradeTargetCIRows(t *testing.T, db *gorm.DB) []ciUpgradeTargetCIRow {
	t.Helper()

	rows, err := db.Raw(
		`SELECT project_id, "commit", attempt, announced, "run", started_at, finished_at,
		        result, failed, url, created_at
		 FROM external_target_ci ORDER BY project_id, "commit"`,
	).Rows()
	if err != nil {
		t.Fatalf("read external_target_ci: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ciUpgradeTargetCIRow
	for rows.Next() {
		var row ciUpgradeTargetCIRow
		if err := rows.Scan(
			&row.ProjectID, &row.Commit, &row.Attempt, &row.Announced, &row.Run,
			&row.StartedAt, &row.FinishedAt, &row.Result, &row.Failed, &row.URL, &row.CreatedAt,
		); err != nil {
			t.Fatalf("scan external_target_ci: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read external_target_ci rows: %v", err)
	}
	return out
}

type ciUpgradeCarriedRow struct {
	ProjectID    ProjectID
	Commit       string
	CreatedAt    string
	Announced    int
	Listing      string
	ListFailedAt sql.NullString
	ListFailures int
}

func readCIUpgradeCarriedRows(t *testing.T, db *gorm.DB) []ciUpgradeCarriedRow {
	t.Helper()

	rows, err := db.Raw(
		`SELECT project_id, "commit", created_at, announced, listing, list_failed_at, list_failures
		 FROM external_ci_carried ORDER BY project_id, "commit"`,
	).Rows()
	if err != nil {
		t.Fatalf("read external_ci_carried: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ciUpgradeCarriedRow
	for rows.Next() {
		var row ciUpgradeCarriedRow
		if err := rows.Scan(
			&row.ProjectID, &row.Commit, &row.CreatedAt, &row.Announced, &row.Listing,
			&row.ListFailedAt, &row.ListFailures,
		); err != nil {
			t.Fatalf("scan external_ci_carried: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read external_ci_carried rows: %v", err)
	}
	return out
}

type ciUpgradeTrackedRow struct {
	ProjectID  ProjectID
	Run        int64
	Commit     string
	CreatedAt  string
	TrackedAt  sql.NullString
	LastReadAt sql.NullString
}

func readCIUpgradeTrackedRows(t *testing.T, db *gorm.DB) []ciUpgradeTrackedRow {
	t.Helper()

	rows, err := db.Raw(
		`SELECT project_id, "run", "commit", created_at, tracked_at, last_read_at
		 FROM external_ci_tracked ORDER BY project_id, "run"`,
	).Rows()
	if err != nil {
		t.Fatalf("read external_ci_tracked: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ciUpgradeTrackedRow
	for rows.Next() {
		var row ciUpgradeTrackedRow
		if err := rows.Scan(
			&row.ProjectID, &row.Run, &row.Commit, &row.CreatedAt,
			&row.TrackedAt, &row.LastReadAt,
		); err != nil {
			t.Fatalf("scan external_ci_tracked: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read external_ci_tracked rows: %v", err)
	}
	return out
}

func TestExternalCIUpgradeSeed(t *testing.T) {
	t.Parallel()

	t.Run("seeds unfinished rounds", func(t *testing.T) {
		t.Parallel()

		files := fstest.MapFS{}
		for _, name := range []string{
			"0001_projects.sql",
			"0002_observation.sql",
			"0003_issue_metadata.sql",
			"0004_external_issue_comments.sql",
		} {
			body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/"+name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			files["sqlite/"+name] = &fstest.MapFile{Data: body}
		}
		oldModule := core.Module{
			Name:      ModuleName,
			Resources: []any{speeddb.Migrations{FS: files}},
		}
		dir := t.TempDir()
		first := &fixedTempDirTB{TB: t, dir: dir}
		t.Cleanup(first.runCleanups)
		firstDB := dbtest.Open(first, oldModule)
		exec := func(db *gorm.DB, query string, args ...any) {
			t.Helper()
			if err := db.Exec(query, args...).Error; err != nil {
				t.Fatalf("exec %q: %v", query, err)
			}
		}

		exec(firstDB, `INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
			42, "example/old", "main", "base", "/clone-old", timeText(testSnapshotStart))
		exec(firstDB, `INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
			43, "example/other", "main", "base", "/clone-other", timeText(testSnapshotStart))
		exec(firstDB, `INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
			44, "example/empty", "main", "base", "/clone-empty", timeText(testSnapshotStart))
		var projectA, projectB, projectC ProjectID
		for repoID, target := range map[int64]*ProjectID{42: &projectA, 43: &projectB, 44: &projectC} {
			if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, repoID).Scan(target).Error; err != nil {
				t.Fatalf("read project id for repo %d: %v", repoID, err)
			}
		}

		t1 := testSnapshotStart
		t2 := t1.Add(time.Hour)
		t3 := t2.Add(time.Hour)
		t4 := t3.Add(time.Hour)
		t5 := t4.Add(time.Hour)
		t6 := t5.Add(time.Hour)
		t7 := t6.Add(time.Hour)
		t8 := t7.Add(time.Hour)

		const targetCIInsert = `INSERT INTO external_target_ci
			(project_id, "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		exec(firstDB, targetCIInsert, projectA, "c-open", 1, 0, 101, timeText(t1), nil, "none", "[]", "https://example.test/run/101", timeText(t1))
		exec(firstDB, targetCIInsert, projectA, "c-empty-finish", 1, 2, 102, timeText(t2), "", "none", "[]", "https://example.test/run/102", timeText(t2))
		exec(firstDB, targetCIInsert, projectA, "c-finished", 1, 1, 103, timeText(t3), timeText(t4), "success", "[]", "https://example.test/run/103", timeText(t3))
		exec(firstDB, targetCIInsert, projectA, "c-no-created", 1, 1, 0, nil, nil, "none", "[]", "https://example.test/run/104", nil)
		exec(firstDB, targetCIInsert, projectA, "c-run-zero", 1, 3, 0, nil, nil, "none", "[]", "https://example.test/run/105", timeText(t5))
		exec(firstDB, targetCIInsert, projectB, "c-b-open", 1, 0, 201, timeText(t6), nil, "none", "[]", "https://example.test/run/201", timeText(t6))
		exec(firstDB, targetCIInsert, projectB, "c-b-finished", 1, 1, 202, timeText(t7), timeText(t8), "failure", `["test"]`, "https://example.test/run/202", timeText(t7))

		githubPositions := `{"comments.since":"2026-03-01T00:00:00Z","comments.baseline":"2026-02-01T00:00:00Z","ci.judged":"42","issues.since":"2026-02-02T00:00:00Z"}`
		otherPositions := `{"comments.since":"2026-03-02T00:00:00Z"}`
		exec(firstDB, `INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectA, string(SourceGitHub), timeText(t1), 2, timeText(t2), githubPositions, "tip-a",
			`{"commit":"c-open","attempt":1}`, timeText(t3))
		exec(firstDB, `INSERT INTO external_positions
			(project_id, source, positions) VALUES (?, ?, ?)`,
			projectB, string(SourceGitHub), otherPositions)
		exec(firstDB, `INSERT INTO external_target_commits (project_id, "commit", position, subject, author, seen_at)
			VALUES (?, 'c-open', 1, 'subject', 'author', ?)`, projectA, timeText(t1))
		exec(firstDB, `INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
			VALUES (?, 55, 7, ?, 3)`, projectA, timeText(t1))
		exec(firstDB, `INSERT INTO external_changes (project_id, kind, at, data)
			VALUES (?, 'issue-comment', ?, '{"issue":7,"comment_id":55}')`, projectA, timeText(t1))

		beforeTargetCI := readCIUpgradeTargetCIRows(t, firstDB)
		beforeGithub, err := loadPositionRow(firstDB, projectA, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load before github positions: %v", err)
		}
		beforeOther, err := loadPositionRow(firstDB, projectB, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load before other positions: %v", err)
		}
		beforeComments := readIssueCommentRows(t, firstDB)
		beforeChanges := readStoredChangeRows(t, firstDB)
		var beforePositionRows int
		if err = firstDB.Raw(`SELECT count(*) FROM external_positions`).Scan(&beforePositionRows).Error; err != nil {
			t.Fatalf("count before positions: %v", err)
		}
		first.runCleanups()

		second := &fixedTempDirTB{TB: t, dir: dir}
		t.Cleanup(second.runCleanups)
		db := dbtest.Open(second, Module(Options{Clock: testclock.New(testSnapshotStart)}))

		var filesAfter []string
		if err = db.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&filesAfter).Error; err != nil {
			t.Fatalf("read migration records: %v", err)
		}
		wantFiles := []string{
			"0001_projects.sql",
			"0002_observation.sql",
			"0003_issue_metadata.sql",
			"0004_external_issue_comments.sql",
			"0005_external_ci_history.sql",
			"0006_external_ci_upgrade_seed.sql",
		}
		if !slices.Equal(filesAfter, wantFiles) {
			t.Errorf("migration files = %v, want %v", filesAfter, wantFiles)
		}

		wantCarried := []ciUpgradeCarriedRow{
			{ProjectID: projectA, Commit: "c-empty-finish", CreatedAt: timeText(t2), Announced: 2, Listing: ""},
			{ProjectID: projectA, Commit: "c-no-created", CreatedAt: "", Announced: 1, Listing: ""},
			{ProjectID: projectA, Commit: "c-open", CreatedAt: timeText(t1), Announced: 0, Listing: ""},
			{ProjectID: projectA, Commit: "c-run-zero", CreatedAt: timeText(t5), Announced: 3, Listing: ""},
			{ProjectID: projectB, Commit: "c-b-open", CreatedAt: timeText(t6), Announced: 0, Listing: ""},
		}
		if got := readCIUpgradeCarriedRows(t, db); !reflect.DeepEqual(got, wantCarried) {
			t.Errorf("seeded carried rows = %+v, want %+v", got, wantCarried)
		}
		wantTracked := []ciUpgradeTrackedRow{
			{ProjectID: projectA, Run: 101, Commit: "c-open", CreatedAt: timeText(t1)},
			{ProjectID: projectA, Run: 102, Commit: "c-empty-finish", CreatedAt: timeText(t2)},
			{ProjectID: projectB, Run: 201, Commit: "c-b-open", CreatedAt: timeText(t6)},
		}
		if got := readCIUpgradeTrackedRows(t, db); !reflect.DeepEqual(got, wantTracked) {
			t.Errorf("seeded tracked rows = %+v, want %+v", got, wantTracked)
		}
		var attempts int
		if err = db.Raw(`SELECT count(*) FROM external_ci_attempts`).Scan(&attempts).Error; err != nil {
			t.Fatalf("count attempts: %v", err)
		}
		if attempts != 0 {
			t.Errorf("external_ci_attempts rows after upgrade = %d, want 0", attempts)
		}
		if got := readCIUpgradeTargetCIRows(t, db); !reflect.DeepEqual(got, beforeTargetCI) {
			t.Errorf("external_target_ci changed\nbefore: %+v\nafter:  %+v", beforeTargetCI, got)
		}

		afterGithub, err := loadPositionRow(db, projectA, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load after github positions: %v", err)
		}
		if !reflect.DeepEqual(afterGithub, beforeGithub) {
			t.Errorf("github position changed\nbefore: %+v\nafter:  %+v", beforeGithub, afterGithub)
		}
		afterKeys, err := decodePositions(afterGithub.positions)
		if err != nil {
			t.Fatalf("decode migrated github positions: %v", err)
		}
		beforeKeys, err := decodePositions(beforeGithub.positions)
		if err != nil {
			t.Fatalf("decode before github positions: %v", err)
		}
		if _, exists := afterKeys["ci.baseline"]; exists {
			t.Errorf("upgrade wrote ci.baseline into positions = %v", afterKeys)
		}
		if !reflect.DeepEqual(afterKeys, beforeKeys) ||
			afterKeys["ci.judged"] != "42" ||
			afterKeys["comments.since"] != "2026-03-01T00:00:00Z" ||
			afterKeys["comments.baseline"] != "2026-02-01T00:00:00Z" {
			t.Errorf("github keys after upgrade = %v, want %v", afterKeys, beforeKeys)
		}
		afterOther, err := loadPositionRow(db, projectB, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load after other positions: %v", err)
		}
		if !reflect.DeepEqual(afterOther, beforeOther) {
			t.Errorf("other position changed\nbefore: %+v\nafter:  %+v", beforeOther, afterOther)
		}
		otherKeys, err := decodePositions(afterOther.positions)
		if err != nil {
			t.Fatalf("decode other positions: %v", err)
		}
		if _, exists := otherKeys["ci.baseline"]; exists {
			t.Errorf("upgrade wrote ci.baseline for project without CI keys = %v", otherKeys)
		}
		if got := readIssueCommentRows(t, db); !reflect.DeepEqual(got, beforeComments) {
			t.Errorf("issue comments changed\nbefore: %+v\nafter:  %+v", beforeComments, got)
		}
		if got := readStoredChangeRows(t, db); !reflect.DeepEqual(got, beforeChanges) {
			t.Errorf("external_changes changed\nbefore: %+v\nafter:  %+v", beforeChanges, got)
		}
		var afterPositionRows int
		if err = db.Raw(`SELECT count(*) FROM external_positions`).Scan(&afterPositionRows).Error; err != nil {
			t.Fatalf("count after positions: %v", err)
		}
		if afterPositionRows != beforePositionRows {
			t.Errorf("external_positions rows = %d, want %d", afterPositionRows, beforePositionRows)
		}
		var row positionRow
		if row, err = loadPositionRow(db, projectC, string(SourceGitHub)); err != nil {
			t.Fatalf("load project C positions: %v", err)
		} else if row.exists {
			t.Error("upgrade created a position row for a project without one")
		}
		var subject string
		if err = db.Raw(`SELECT subject FROM external_target_commits WHERE project_id = ? AND "commit" = 'c-open'`, projectA).Scan(&subject).Error; err != nil {
			t.Fatalf("read target commit after upgrade: %v", err)
		}
		if subject != "subject" {
			t.Errorf("target commit subject = %q, want subject", subject)
		}

		body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/0006_external_ci_upgrade_seed.sql")
		if err != nil {
			t.Fatalf("read 0006 migration: %v", err)
		}
		if err = db.Exec(string(body)).Error; err != nil {
			t.Fatalf("re-apply 0006 migration SQL: %v", err)
		}
		if got := readCIUpgradeCarriedRows(t, db); !reflect.DeepEqual(got, wantCarried) {
			t.Errorf("carried rows after re-applying SQL = %+v, want %+v", got, wantCarried)
		}
		if got := readCIUpgradeTrackedRows(t, db); !reflect.DeepEqual(got, wantTracked) {
			t.Errorf("tracked rows after re-applying SQL = %+v, want %+v", got, wantTracked)
		}
	})

	t.Run("empty target CI table", func(t *testing.T) {
		t.Parallel()

		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		for _, table := range []string{"external_ci_carried", "external_ci_tracked", "external_ci_attempts"} {
			var count int
			if err := m.db.Raw("SELECT count(*) FROM " + table).Scan(&count).Error; err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			if count != 0 {
				t.Errorf("%s rows after migrating empty database = %d, want 0", table, count)
			}
		}
		body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/0006_external_ci_upgrade_seed.sql")
		if err != nil {
			t.Fatalf("read 0006 migration: %v", err)
		}
		if err = m.db.Exec(string(body)).Error; err != nil {
			t.Fatalf("re-apply 0006 migration SQL on empty database: %v", err)
		}
	})
}

type ciPositionSeed struct {
	targetHead     string
	ciFailing      string
	ciFailingSince string
}

func seedCIHistoryPosition(t *testing.T, db *gorm.DB, id ProjectID, keys map[string]string, seed ciPositionSeed) {
	t.Helper()
	encoded, err := encodePositions(keys)
	if err != nil {
		t.Fatalf("encode positions: %v", err)
	}
	if err := db.Exec(
		`INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
		 VALUES (?, ?, NULL, 0, NULL, ?, ?, ?, ?)`,
		id, string(SourceGitHub), encoded, seed.targetHead,
		nullableText(seed.ciFailing), nullableText(seed.ciFailingSince),
	).Error; err != nil {
		t.Fatalf("insert github position: %v", err)
	}
}

func ciSeedFailureState(t *testing.T) (string, string) {
	t.Helper()
	failedAt := ciAt(1)
	encoded, err := encodeCIFailure(&CIRound{
		Commit: "old", Attempt: 2, StartedAt: ciAt(0), FinishedAt: failedAt,
		Failed: []string{"unit"}, URL: "https://example.test/run/old",
	})
	if err != nil {
		t.Fatalf("encode CI failure: %v", err)
	}
	return encoded, timeText(failedAt)
}

func ciOtherPositionKeys() map[string]string {
	at := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	return map[string]string{
		commentsSinceKey:    timeText(at.Add(time.Hour)),
		commentsBaselineKey: timeText(at),
		"issues.since":      timeText(at.Add(2 * time.Hour)),
		ciJudgedPositionKey: ciNoJudgedRoundValue,
		ciRecheckKey:        "old-value",
	}
}

func mergeCIKeys(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func expectedResetCIKeys(initial map[string]string, at time.Time) map[string]string {
	out := make(map[string]string, len(initial)+3)
	for key, value := range initial {
		switch key {
		case ciWindowKey:
			continue
		case ciBaselineKey, ciSinceKey, ciRecheckKey:
			continue
		}
		out[key] = value
	}
	out[ciBaselineKey] = timeText(at)
	out[ciSinceKey] = timeText(at.Add(-ciBaselineSpan))
	out[ciRecheckKey] = ciRecheckPending
	return out
}

func loadCIHistoryRow(t *testing.T, db *gorm.DB, id ProjectID) (positionRow, map[string]string) {
	t.Helper()
	row, err := loadPositionRow(db, id, string(SourceGitHub))
	if err != nil {
		t.Fatalf("loadPositionRow: %v", err)
	}
	keys, err := decodePositions(row.positions)
	if err != nil {
		t.Fatalf("decode positions: %v", err)
	}
	return row, keys
}

func requireCIBaselineReset(t *testing.T, db *gorm.DB, id ProjectID, wantKeys map[string]string, wantBaseline time.Time, seed ciPositionSeed) {
	t.Helper()
	row, keys := loadCIHistoryRow(t, db, id)
	if !row.exists {
		t.Fatal("github position row does not exist")
	}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("positions = %v, want %v", keys, wantKeys)
	}
	if keys[ciBaselineKey] != timeText(wantBaseline) {
		t.Errorf("ci.baseline = %q, want %q", keys[ciBaselineKey], timeText(wantBaseline))
	}
	if keys[ciSinceKey] != timeText(wantBaseline.Add(-ciBaselineSpan)) {
		t.Errorf("ci.since = %q, want %q", keys[ciSinceKey], timeText(wantBaseline.Add(-ciBaselineSpan)))
	}
	if keys[ciRecheckKey] != ciRecheckPending {
		t.Errorf("ci.recheck = %q, want %q", keys[ciRecheckKey], ciRecheckPending)
	}
	if _, ok := keys[ciWindowKey]; ok {
		t.Errorf("ci.window was kept in positions = %v", keys)
	}
	if row.readAt != "" || row.failures != 0 || row.firstFailureAt != "" {
		t.Errorf("read state = %q/%d/%q, want empty/0/empty", row.readAt, row.failures, row.firstFailureAt)
	}
	if row.targetHead != seed.targetHead || row.ciFailing != seed.ciFailing || row.ciFailingSince != seed.ciFailingSince {
		t.Errorf("position columns = target_head %q ci_failing %q ci_failing_since %q, want %q %q %q",
			row.targetHead, row.ciFailing, row.ciFailingSince, seed.targetHead, seed.ciFailing, seed.ciFailingSince)
	}
}

func requireCIHistoryReset(t *testing.T, db *gorm.DB, id ProjectID, wantKeys map[string]string, wantBaseline time.Time, seed ciPositionSeed) {
	t.Helper()
	row, keys := loadCIHistoryRow(t, db, id)
	if !row.exists {
		t.Fatal("github position row does not exist")
	}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("positions = %v, want %v", keys, wantKeys)
	}
	if keys[ciBaselineKey] != timeText(wantBaseline) {
		t.Errorf("ci.baseline = %q, want %q", keys[ciBaselineKey], timeText(wantBaseline))
	}
	if keys[ciSinceKey] != timeText(wantBaseline.Add(-ciBaselineSpan)) {
		t.Errorf("ci.since = %q, want %q", keys[ciSinceKey], timeText(wantBaseline.Add(-ciBaselineSpan)))
	}
	if _, ok := keys[ciWindowKey]; ok {
		t.Errorf("ci.window was kept in positions = %v", keys)
	}
	if _, ok := keys[ciRecheckKey]; ok {
		t.Errorf("ci.recheck was kept in positions = %v", keys)
	}
	if row.readAt != "" || row.failures != 0 || row.firstFailureAt != "" {
		t.Errorf("read state = %q/%d/%q, want empty/0/empty", row.readAt, row.failures, row.firstFailureAt)
	}
	if row.targetHead != seed.targetHead || row.ciFailing != seed.ciFailing || row.ciFailingSince != seed.ciFailingSince {
		t.Errorf("position columns = target_head %q ci_failing %q ci_failing_since %q, want %q %q %q",
			row.targetHead, row.ciFailing, row.ciFailingSince, seed.targetHead, seed.ciFailing, seed.ciFailingSince)
	}
}

func ciHistoryWarnings(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if record["level"] == slog.LevelWarn.String() {
			out = append(out, record)
		}
	}
	return out
}

func requireCIWarningRecord(t *testing.T, warns []map[string]any, project, key string, wantErr bool) {
	t.Helper()
	if len(warns) != 1 {
		t.Fatalf("warnings = %d, want 1: %+v", len(warns), warns)
	}
	if warns[0]["project"] != project || warns[0]["key"] != key {
		t.Errorf("warning fields = project %v key %v, want %q %q", warns[0]["project"], warns[0]["key"], project, key)
	}
	errValue, hasErr := warns[0]["error"]
	if wantErr {
		if !hasErr || errValue == nil || errValue == "" {
			t.Errorf("warning error = %v, want parse error", errValue)
		}
	} else if hasErr && errValue != nil && errValue != "" {
		t.Errorf("warning error = %v, want nil", errValue)
	}
}

func requireSchedulerCIWarning(t *testing.T, logs *roundLogBuffer, project, key string, wantErr bool) {
	t.Helper()
	output := logs.String()
	if count := strings.Count(output, "level=WARN"); count != 1 {
		t.Fatalf("warnings = %d, want 1; log=%s", count, output)
	}
	if !strings.Contains(output, project) {
		t.Errorf("log lacks project %q: %s", project, output)
	}
	if !strings.Contains(output, key) {
		t.Errorf("log lacks key %q: %s", key, output)
	}
	if wantErr {
		if !strings.Contains(output, "error=") || strings.Contains(output, "error=<nil>") {
			t.Errorf("log lacks parse error: %s", output)
		}
	} else if strings.Contains(output, "error=") && !strings.Contains(output, "error=<nil>") {
		t.Errorf("log has unexpected error: %s", output)
	}
}

func runCIPartWithContext(t *testing.T, m *module, id ProjectID, ctx context.Context) error {
	t.Helper()
	p := ciPartOf(t, m)
	in, err := m.loadRound(ctx, id)
	if err != nil {
		return err
	}
	if err = m.gh.Authenticate(ctx); err != nil {
		return err
	}
	a, err := p.read(ctx, in)
	if err != nil {
		return err
	}
	if a == nil {
		return nil
	}
	return m.commitPart(ctx, id, a, nil)
}

func TestInspectCIBaseline(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	since := base.Add(-ciBaselineSpan)
	window := base.Add(time.Hour)
	cases := []struct {
		name       string
		positions  map[string]string
		wantState  ciBaselineState
		wantBase   time.Time
		wantSince  time.Time
		wantWindow time.Time
		hasWindow  bool
		problemKey string
		wantErr    bool
	}{
		{
			name:      "missing both",
			positions: map[string]string{},
			wantState: ciBaselineMissing,
		},
		{
			name:      "missing with residual window",
			positions: map[string]string{ciWindowKey: timeText(window)},
			wantState: ciBaselineMissing,
		},
		{
			name: "valid",
			positions: map[string]string{
				ciBaselineKey: timeText(base),
				ciSinceKey:    timeText(since),
			},
			wantState: ciBaselineValid,
			wantBase:  base,
			wantSince: since,
		},
		{
			name: "valid with window",
			positions: map[string]string{
				ciBaselineKey: timeText(base),
				ciSinceKey:    timeText(since),
				ciWindowKey:   timeText(window),
			},
			wantState:  ciBaselineValid,
			wantBase:   base,
			wantSince:  since,
			wantWindow: window,
			hasWindow:  true,
		},
		{
			name: "only baseline",
			positions: map[string]string{
				ciBaselineKey: timeText(base),
			},
			wantState:  ciBaselineBroken,
			problemKey: ciSinceKey,
		},
		{
			name: "only since",
			positions: map[string]string{
				ciSinceKey: timeText(since),
			},
			wantState:  ciBaselineBroken,
			problemKey: ciBaselineKey,
		},
		{
			name: "bad baseline",
			positions: map[string]string{
				ciBaselineKey: "not-a-time",
				ciSinceKey:    timeText(since),
				ciWindowKey:   timeText(window),
			},
			wantState:  ciBaselineBroken,
			problemKey: ciBaselineKey,
			wantErr:    true,
		},
		{
			name: "bad since",
			positions: map[string]string{
				ciBaselineKey: timeText(base),
				ciSinceKey:    "not-a-time",
				ciWindowKey:   timeText(window),
			},
			wantState:  ciBaselineBroken,
			problemKey: ciSinceKey,
			wantErr:    true,
		},
		{
			name: "bad window",
			positions: map[string]string{
				ciBaselineKey: timeText(base),
				ciSinceKey:    timeText(since),
				ciWindowKey:   "not-a-time",
			},
			wantState:  ciBaselineBroken,
			problemKey: ciWindowKey,
			wantErr:    true,
		},
		{
			name: "bad baseline before missing since",
			positions: map[string]string{
				ciBaselineKey: "not-a-time",
				ciWindowKey:   timeText(window),
			},
			wantState:  ciBaselineBroken,
			problemKey: ciBaselineKey,
			wantErr:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			info := inspectCIBaseline(positionSnapshot(tc.positions))
			if info.State != tc.wantState {
				t.Errorf("State = %v, want %v", info.State, tc.wantState)
			}
			if !info.Baseline.Equal(tc.wantBase) {
				t.Errorf("Baseline = %v, want %v", info.Baseline, tc.wantBase)
			}
			if !info.Since.Equal(tc.wantSince) {
				t.Errorf("Since = %v, want %v", info.Since, tc.wantSince)
			}
			if !info.Window.Equal(tc.wantWindow) {
				t.Errorf("Window = %v, want %v", info.Window, tc.wantWindow)
			}
			if info.HasWindow != tc.hasWindow {
				t.Errorf("HasWindow = %v, want %v", info.HasWindow, tc.hasWindow)
			}
			if info.ProblemKey != tc.problemKey {
				t.Errorf("ProblemKey = %q, want %q", info.ProblemKey, tc.problemKey)
			}
			if tc.wantErr && info.Err == nil {
				t.Error("Err = nil, want parse error")
			}
			if !tc.wantErr && info.Err != nil {
				t.Errorf("Err = %v, want nil", info.Err)
			}
		})
	}
}

func TestExternalCIStartupBaseline(t *testing.T) {
	t.Parallel()

	t.Run("creates missing baseline before observation", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(schedulerBase)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
		id := addProject(t, m, Project{
			Name: "example/missing", Target: "main", Baseline: "base", RegisteredAt: schedulerBase,
		}, "/clone/missing")
		if row, err := loadPositionRow(m.db, id, string(SourceGitHub)); err != nil {
			t.Fatalf("loadPositionRow before start: %v", err)
		} else if row.exists {
			t.Fatal("github position row exists before start")
		}

		type observedBaseline struct {
			row  positionRow
			keys map[string]string
			err  error
		}
		observed := make(chan observedBaseline, 1)
		rec := newSchedulerRecorder(clk)
		m.register(rec.part(SourceRemote, "remote", func(context.Context, roundInput) error {
			row, err := loadPositionRow(m.db, id, string(SourceGitHub))
			if err != nil {
				observed <- observedBaseline{err: err}
				return nil
			}
			keys, err := decodePositions(row.positions)
			observed <- observedBaseline{row: row, keys: keys, err: err}
			return nil
		}))
		var logs roundLogBuffer
		if err := m.startScheduler(t.Context(), schedulerRegistryWith(&logs)); err != nil {
			t.Fatalf("startScheduler: %v", err)
		}
		t.Cleanup(m.stopScheduler)
		events := waitSchedulerEvents(t, rec.events, 1)
		requireEventTimes(t, events, schedulerBase)
		select {
		case got := <-observed:
			if got.err != nil {
				t.Fatalf("decode github positions during observation: %v", got.err)
			}
			if !got.row.exists {
				t.Fatal("observation started before the baseline row existed")
			}
			want := map[string]string{
				ciBaselineKey: timeText(schedulerBase),
				ciSinceKey:    timeText(schedulerBase.Add(-ciBaselineSpan)),
				ciRecheckKey:  ciRecheckPending,
			}
			if !reflect.DeepEqual(got.keys, want) {
				t.Errorf("positions during observation = %v, want %v", got.keys, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for the first observation")
		}
		waitSchedulerIdle(t, m)
		if strings.Contains(logs.String(), "level=WARN") {
			t.Errorf("missing baseline logged a warning: %s", logs.String())
		}
		row, keys := loadCIHistoryRow(t, m.db, id)
		want := map[string]string{
			ciBaselineKey: timeText(schedulerBase),
			ciSinceKey:    timeText(schedulerBase.Add(-ciBaselineSpan)),
			ciRecheckKey:  ciRecheckPending,
		}
		if !row.exists || !reflect.DeepEqual(keys, want) {
			t.Errorf("stored positions = %v (exists %v), want %v", keys, row.exists, want)
		}
	})

	t.Run("residual window without baseline is reset silently", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(schedulerBase)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
		id := addProject(t, m, Project{
			Name: "example/window-only", Target: "main", Baseline: "base", RegisteredAt: schedulerBase,
		}, "/clone/window-only")
		failing, failingSince := ciSeedFailureState(t)
		seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
		initial := mergeCIKeys(ciOtherPositionKeys(), map[string]string{
			ciWindowKey: timeText(schedulerBase.Add(time.Hour)),
		})
		seedCIHistoryPosition(t, m.db, id, initial, seed)
		insertCIHistoryRows(t, m.db, id, schedulerBase.Add(-time.Hour))

		var logs roundLogBuffer
		if err := m.startScheduler(t.Context(), schedulerRegistryWith(&logs)); err != nil {
			t.Fatalf("startScheduler: %v", err)
		}
		t.Cleanup(m.stopScheduler)
		waitSchedulerIdle(t, m)
		if strings.Contains(logs.String(), "level=WARN") {
			t.Errorf("residual window logged a warning: %s", logs.String())
		}
		want := expectedResetCIKeys(initial, schedulerBase)
		requireCIBaselineReset(t, m.db, id, want, schedulerBase, seed)
		if got := countCIHistoryRows(t, m.db, id); got["external_ci_attempts"] != 1 ||
			got["external_ci_tracked"] != 1 || got["external_ci_carried"] != 1 {
			t.Errorf("history rows = %v, want 1 each", got)
		}
	})

	t.Run("keeps valid baselines and state", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(schedulerBase)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
		idA := addProject(t, m, Project{
			Name: "example/valid", Target: "main", Baseline: "base", RegisteredAt: schedulerBase,
		}, "/clone/valid")
		idB := addProject(t, m, Project{
			Name: "example/future", Target: "main", Baseline: "base", RegisteredAt: schedulerBase,
		}, "/clone/future")
		failing, failingSince := ciSeedFailureState(t)
		seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}

		baseA := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		keysA := map[string]string{
			commentsSinceKey:    timeText(baseA),
			ciJudgedPositionKey: "-",
			ciBaselineKey:       timeText(baseA),
			ciSinceKey:          timeText(baseA.Add(-ciBaselineSpan)),
			ciWindowKey:         timeText(baseA.Add(time.Hour)),
			ciRecheckKey:        "old-recheck",
		}
		keysB := map[string]string{
			ciJudgedPositionKey: "-",
			ciBaselineKey:       timeText(schedulerBase.Add(2 * time.Hour)),
			ciSinceKey:          timeText(schedulerBase.Add(time.Hour)),
			ciWindowKey:         timeText(schedulerBase.Add(3 * time.Hour)),
			ciRecheckKey:        ciRecheckPending,
		}
		seedCIHistoryPosition(t, m.db, idA, keysA, seed)
		seedCIHistoryPosition(t, m.db, idB, keysB, seed)
		insertCIHistoryRows(t, m.db, idA, baseA)
		insertCIHistoryRows(t, m.db, idB, baseA)

		before := dbtest.Dump(t, m.db)
		var logs roundLogBuffer
		if err := m.startScheduler(t.Context(), schedulerRegistryWith(&logs)); err != nil {
			t.Fatalf("startScheduler: %v", err)
		}
		t.Cleanup(m.stopScheduler)
		waitSchedulerIdle(t, m)
		if strings.Contains(logs.String(), "level=WARN") {
			t.Errorf("valid baselines logged a warning: %s", logs.String())
		}
		if after := dbtest.Dump(t, m.db); after != before {
			t.Errorf("valid baseline startup changed the database\nbefore:\n%s\nafter:\n%s", before, after)
		}
		for id, want := range map[ProjectID]map[string]string{idA: keysA, idB: keysB} {
			row, keys := loadCIHistoryRow(t, m.db, id)
			if !row.exists || !reflect.DeepEqual(keys, want) {
				t.Errorf("project %d positions = %v, want %v", id, keys, want)
			}
			if row.targetHead != seed.targetHead || row.ciFailing != seed.ciFailing || row.ciFailingSince != seed.ciFailingSince {
				t.Errorf("project %d state changed: %+v", id, row)
			}
			if got := countCIHistoryRows(t, m.db, id); got["external_ci_attempts"] != 1 ||
				got["external_ci_tracked"] != 1 || got["external_ci_carried"] != 1 {
				t.Errorf("project %d history rows = %v, want 1 each", id, got)
			}
		}
	})

	t.Run("valid future baseline is kept by read path", func(t *testing.T) {
		t.Parallel()

		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.clock.Advance(5 * time.Minute)
		failing, failingSince := ciSeedFailureState(t)
		seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
		now := h.clock.Now()
		keys := map[string]string{
			commentsSinceKey:    timeText(now.Add(-time.Hour)),
			ciJudgedPositionKey: ciNoJudgedRoundValue,
			ciBaselineKey:       timeText(now.Add(2 * time.Hour)),
			ciSinceKey:          timeText(now.Add(time.Hour)),
			ciWindowKey:         timeText(now.Add(3 * time.Hour)),
			ciRecheckKey:        ciRecheckPending,
		}
		seedCIHistoryPosition(t, h.m.db, h.id, keys, seed)
		insertCIHistoryRows(t, h.m.db, h.id, ciAt(-30))

		ctx, logs := registerCapturedContext()
		if err := runCIPartWithContext(t, h.m, h.id, ctx); err != nil {
			t.Fatalf("run CI part with valid future baseline: %v", err)
		}
		if warns := ciHistoryWarnings(t, logs.String()); len(warns) != 0 {
			t.Errorf("valid future baseline warnings = %+v, want none", warns)
		}
		wantKeys := mergeCIKeys(keys, nil)
		delete(wantKeys, ciRecheckKey)
		row, gotKeys := loadCIHistoryRow(t, h.m.db, h.id)
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Errorf("positions = %v, want %v", gotKeys, wantKeys)
		}
		if row.targetHead != seed.targetHead || row.ciFailing != seed.ciFailing || row.ciFailingSince != seed.ciFailingSince {
			t.Errorf("state changed: %+v", row)
		}
		if got := countCIHistoryRows(t, h.m.db, h.id); got["external_ci_attempts"] != 1 ||
			got["external_ci_tracked"] != 1 || got["external_ci_carried"] != 1 {
			t.Errorf("history rows = %v, want 1 each", got)
		}
	})

	t.Run("startup baseline write failure rolls back", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(schedulerBase)
		fault := dbtest.NewWriteFault()
		m := openModule(t, Options{Clock: clk, PollInterval: time.Minute}, snapshotFaultModule(fault))
		rec := newSchedulerRecorder(clk)
		m.register(rec.part(SourceRemote, "remote", nil))
		id := addProject(t, m, Project{
			Name: "example/fault", Target: "main", Baseline: "base", RegisteredAt: schedulerBase,
		}, "/clone/fault")

		fault.Arm(2)
		if err := m.startScheduler(t.Context(), schedulerTestRegistry()); err == nil {
			t.Fatal("startScheduler succeeded while baseline write was armed to fail")
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire on baseline write")
		}
		requireNoSchedulerEvent(t, rec.events)
		if state := m.currentSchedulerState(); state != schedulerIdle {
			t.Errorf("scheduler state after failed Start = %v, want idle", state)
		}
		if row, err := loadPositionRow(m.db, id, string(SourceGitHub)); err != nil {
			t.Fatalf("loadPositionRow after failed Start: %v", err)
		} else if row.exists {
			t.Error("failed Start left a github position row behind")
		}

		fault.Arm(0)
		if err := m.startScheduler(t.Context(), schedulerTestRegistry()); err != nil {
			t.Fatalf("second startScheduler: %v", err)
		}
		t.Cleanup(m.stopScheduler)
		waitSchedulerEvents(t, rec.events, 1)
		waitSchedulerIdle(t, m)
		row, keys := loadCIHistoryRow(t, m.db, id)
		want := map[string]string{
			ciBaselineKey: timeText(schedulerBase),
			ciSinceKey:    timeText(schedulerBase.Add(-ciBaselineSpan)),
			ciRecheckKey:  ciRecheckPending,
		}
		if !row.exists || !reflect.DeepEqual(keys, want) {
			t.Errorf("positions after retry = %v (exists %v), want %v", keys, row.exists, want)
		}
	})
}

func TestExternalCIInvalidBaselineReset(t *testing.T) {
	t.Parallel()

	valid := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	validSince := valid.Add(-ciBaselineSpan)
	validWindow := valid.Add(time.Hour)
	cases := []struct {
		name           string
		ciKeys         map[string]string
		wantProblemKey string
		wantErr        bool
	}{
		{
			name: "invalid baseline",
			ciKeys: map[string]string{
				ciBaselineKey: "not-a-time",
				ciSinceKey:    timeText(validSince),
				ciWindowKey:   timeText(validWindow),
			},
			wantProblemKey: ciBaselineKey,
			wantErr:        true,
		},
		{
			name: "invalid since",
			ciKeys: map[string]string{
				ciBaselineKey: timeText(valid),
				ciSinceKey:    "not-a-time",
				ciWindowKey:   timeText(validWindow),
			},
			wantProblemKey: ciSinceKey,
			wantErr:        true,
		},
		{
			name: "invalid window",
			ciKeys: map[string]string{
				ciBaselineKey: timeText(valid),
				ciSinceKey:    timeText(validSince),
				ciWindowKey:   "not-a-time",
			},
			wantProblemKey: ciWindowKey,
			wantErr:        true,
		},
		{
			name: "only baseline",
			ciKeys: map[string]string{
				ciBaselineKey: timeText(valid),
				ciWindowKey:   timeText(validWindow),
			},
			wantProblemKey: ciSinceKey,
		},
		{
			name: "only since",
			ciKeys: map[string]string{
				ciSinceKey: timeText(validSince),
			},
			wantProblemKey: ciBaselineKey,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/startup", func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(schedulerBase)
			m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
			project := "example/broken"
			id := addProject(t, m, Project{
				Name: project, Target: "main", Baseline: "base", RegisteredAt: schedulerBase,
			}, "/clone/broken")
			initial := mergeCIKeys(ciOtherPositionKeys(), tc.ciKeys)
			failing, failingSince := ciSeedFailureState(t)
			seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
			seedCIHistoryPosition(t, m.db, id, initial, seed)
			insertCIHistoryRows(t, m.db, id, schedulerBase.Add(-time.Hour))

			var logs roundLogBuffer
			if err := m.startScheduler(t.Context(), schedulerRegistryWith(&logs)); err != nil {
				t.Fatalf("startScheduler: %v", err)
			}
			t.Cleanup(m.stopScheduler)
			waitSchedulerIdle(t, m)

			requireSchedulerCIWarning(t, &logs, project, tc.wantProblemKey, tc.wantErr)
			wantKeys := expectedResetCIKeys(initial, schedulerBase)
			requireCIBaselineReset(t, m.db, id, wantKeys, schedulerBase, seed)
			if got := countCIHistoryRows(t, m.db, id); got["external_ci_attempts"] != 1 ||
				got["external_ci_tracked"] != 1 || got["external_ci_carried"] != 1 {
				t.Errorf("history rows = %v, want 1 each", got)
			}
		})

		t.Run(tc.name+"/read path", func(t *testing.T) {
			t.Parallel()

			h := newCIHarness(t)
			h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
			h.clock.Advance(7 * time.Minute)
			resetAt := h.clock.Now()
			initial := mergeCIKeys(ciOtherPositionKeys(), tc.ciKeys)
			failing, failingSince := ciSeedFailureState(t)
			seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
			seedCIHistoryPosition(t, h.m.db, h.id, initial, seed)
			insertCIHistoryRows(t, h.m.db, h.id, ciAt(-30))

			ctx, logs := registerCapturedContext()
			p := ciPartOf(t, h.m)
			in, err := h.m.loadRound(ctx, h.id)
			if err != nil {
				t.Fatalf("load round with broken baseline: %v", err)
			}
			if err = h.m.gh.Authenticate(ctx); err != nil {
				t.Fatalf("authenticate GitHub: %v", err)
			}
			a, err := p.read(ctx, in)
			if err != nil {
				t.Fatalf("read CI part with broken baseline: %v", err)
			}
			if a == nil {
				t.Fatal("read CI part with broken baseline returned no apply")
			}
			h.clock.Advance(time.Minute)
			if err := h.m.commitPart(ctx, h.id, a, nil); err != nil {
				t.Fatalf("commit CI part with broken baseline: %v", err)
			}
			requireCIWarningRecord(t, ciHistoryWarnings(t, logs.String()), h.project, tc.wantProblemKey, tc.wantErr)
			wantKeys := expectedResetCIKeys(initial, resetAt)
			delete(wantKeys, ciRecheckKey)
			requireCIHistoryReset(t, h.m.db, h.id, wantKeys, resetAt, seed)
			if _, keys := loadCIHistoryRow(t, h.m.db, h.id); keys[ciBaselineKey] != timeText(resetAt) {
				t.Errorf("ci.baseline = %q, want read-start time %q", keys[ciBaselineKey], timeText(resetAt))
			}
			if got := countCIHistoryRows(t, h.m.db, h.id); got["external_ci_attempts"] != 1 ||
				got["external_ci_tracked"] != 1 || got["external_ci_carried"] != 1 {
				t.Errorf("history rows = %v, want 1 each", got)
			}
			if changes := h.changes(); len(changes) != 0 {
				t.Errorf("changes after reset = %+v, want none", ciChangeKinds(changes))
			}

			h.clock.Advance(time.Minute)
			nextCtx, nextLogs := registerCapturedContext()
			if err := runCIPartWithContext(t, h.m, h.id, nextCtx); err != nil {
				t.Fatalf("second CI round with reset baseline: %v", err)
			}
			if warns := ciHistoryWarnings(t, nextLogs.String()); len(warns) != 0 {
				t.Errorf("second round warnings = %+v, want none", warns)
			}
			_, nextKeys := loadCIHistoryRow(t, h.m.db, h.id)
			secondRoundStart := resetAt.Add(2 * time.Minute)
			wantNextKeys := mergeCIKeys(wantKeys, map[string]string{
				ciSinceKey: timeText(secondRoundStart.Add(-ciPositionOverlap)),
			})
			if !reflect.DeepEqual(nextKeys, wantNextKeys) {
				t.Errorf("positions after second round = %v, want %v", nextKeys, wantNextKeys)
			}
		})
	}

	t.Run("missing baseline writes baseline and preserves columns", func(t *testing.T) {
		t.Parallel()

		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.clock.Advance(7 * time.Minute)
		resetAt := h.clock.Now()
		failing, failingSince := ciSeedFailureState(t)
		seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
		initial := mergeCIKeys(ciOtherPositionKeys(), map[string]string{
			ciWindowKey: timeText(h.clock.Now().Add(time.Hour)),
		})
		seedCIHistoryPosition(t, h.m.db, h.id, initial, seed)
		insertCIHistoryRows(t, h.m.db, h.id, ciAt(-30))

		ctx, logs := registerCapturedContext()
		if err := runCIPartWithContext(t, h.m, h.id, ctx); err != nil {
			t.Fatalf("run CI part with missing baseline: %v", err)
		}
		if warns := ciHistoryWarnings(t, logs.String()); len(warns) != 0 {
			t.Errorf("missing baseline warnings = %+v, want none", warns)
		}
		wantKeys := expectedResetCIKeys(initial, resetAt)
		delete(wantKeys, ciRecheckKey)
		requireCIHistoryReset(t, h.m.db, h.id, wantKeys, resetAt, seed)
		if changes := h.changes(); len(changes) != 0 {
			t.Errorf("changes = %+v, want none", ciChangeKinds(changes))
		}
	})

	t.Run("missing baseline writes baseline keys", func(t *testing.T) {
		t.Parallel()

		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		resetAt := h.clock.Now()
		ctx, logs := registerCapturedContext()
		if err := runCIPartWithContext(t, h.m, h.id, ctx); err != nil {
			t.Fatalf("run CI part with missing baseline: %v", err)
		}
		if warns := ciHistoryWarnings(t, logs.String()); len(warns) != 0 {
			t.Errorf("missing baseline warnings = %+v, want none", warns)
		}
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		wantKeys := map[string]string{
			ciBaselineKey:       timeText(resetAt),
			ciSinceKey:          timeText(resetAt.Add(-ciBaselineSpan)),
			ciJudgedPositionKey: ciNoJudgedRoundValue,
		}
		if !reflect.DeepEqual(keys, wantKeys) {
			t.Errorf("positions after missing baseline run = %v, want %v", keys, wantKeys)
		}
	})

	t.Run("missing baseline read failure writes no position row", func(t *testing.T) {
		t.Parallel()

		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		ctx, logs := registerCapturedContext()
		p := ciPartOf(t, h.m)
		in, err := h.m.loadRound(ctx, h.id)
		if err != nil {
			t.Fatalf("load round with missing baseline: %v", err)
		}
		if err = h.m.gh.Authenticate(ctx); err != nil {
			t.Fatalf("authenticate GitHub: %v", err)
		}
		a, err := p.read(ctx, in)
		if err != nil {
			t.Fatalf("read CI part with missing baseline: %v", err)
		}
		if a == nil {
			t.Fatal("read CI part with missing baseline returned no apply")
		}
		if row, err := loadPositionRow(h.m.db, h.id, string(SourceGitHub)); err != nil {
			t.Fatalf("loadPositionRow after read: %v", err)
		} else if row.exists {
			t.Errorf("legacy read created a github position row: %+v", row)
		}

		h.gh.Fail(fakegithub.Fault{Kind: "server-error"})
		failCtx, failLogs := registerCapturedContext()
		if err := runCIPartWithContext(t, h.m, h.id, failCtx); err == nil {
			t.Fatal("run CI part succeeded while GitHub read was failing")
		}
		if warns := ciHistoryWarnings(t, failLogs.String()); len(warns) != 0 {
			t.Errorf("missing baseline warnings = %+v, want none", warns)
		}
		if row, err := loadPositionRow(h.m.db, h.id, string(SourceGitHub)); err != nil {
			t.Fatalf("loadPositionRow after run: %v", err)
		} else if row.exists {
			t.Errorf("legacy path created a github position row: %+v", row)
		}
		if keys, err := readPositionKeys(h.m.db, h.id); err != nil {
			t.Fatalf("readPositionKeys: %v", err)
		} else if len(keys) != 0 {
			t.Errorf("positions after missing baseline run = %v, want none", keys)
		}
		if warns := ciHistoryWarnings(t, logs.String()); len(warns) != 0 {
			t.Errorf("missing baseline read warnings = %+v, want none", warns)
		}
	})

	t.Run("read failure keeps broken baseline and retries", func(t *testing.T) {
		t.Parallel()

		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.clock.Advance(7 * time.Minute)
		failing, failingSince := ciSeedFailureState(t)
		seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
		initial := mergeCIKeys(ciOtherPositionKeys(), map[string]string{
			ciBaselineKey: timeText(valid),
			ciSinceKey:    "not-a-time",
			ciWindowKey:   timeText(validWindow),
		})
		seedCIHistoryPosition(t, h.m.db, h.id, initial, seed)
		insertCIHistoryRows(t, h.m.db, h.id, ciAt(-30))
		before := dbtest.Dump(t, h.m.db)

		h.gh.Fail(fakegithub.Fault{Kind: "server-error"})
		ctx, logs := registerCapturedContext()
		if err := runCIPartWithContext(t, h.m, h.id, ctx); err == nil {
			t.Fatal("run CI part succeeded while GitHub read was failing")
		}
		if after := dbtest.Dump(t, h.m.db); after != before {
			t.Errorf("failed read changed the database\nbefore:\n%s\nafter:\n%s", before, after)
		}
		requireCIWarningRecord(t, ciHistoryWarnings(t, logs.String()), h.project, ciSinceKey, true)

		h.gh.Fail(fakegithub.Fault{})
		h.clock.Advance(time.Minute)
		resetAt := h.clock.Now()
		nextCtx, nextLogs := registerCapturedContext()
		if err := runCIPartWithContext(t, h.m, h.id, nextCtx); err != nil {
			t.Fatalf("CI round after read recovery: %v", err)
		}
		requireCIWarningRecord(t, ciHistoryWarnings(t, nextLogs.String()), h.project, ciSinceKey, true)
		wantKeys := expectedResetCIKeys(initial, resetAt)
		delete(wantKeys, ciRecheckKey)
		requireCIHistoryReset(t, h.m.db, h.id, wantKeys, resetAt, seed)
	})

	for _, tc := range []struct {
		name string
		arm  int
	}{
		{name: "baseline write fails", arm: 1},
		{name: "later CI write fails", arm: 2},
	} {
		t.Run(tc.name+"/write failure rolls back", func(t *testing.T) {
			t.Parallel()

			fault := dbtest.NewWriteFault()
			h := newCIHarness(t, snapshotFaultModule(fault))
			h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
			h.clock.Advance(7 * time.Minute)
			failing, failingSince := ciSeedFailureState(t)
			seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
			initial := mergeCIKeys(ciOtherPositionKeys(), map[string]string{
				ciBaselineKey: timeText(valid),
				ciSinceKey:    timeText(validSince),
				ciWindowKey:   "not-a-time",
			})
			seedCIHistoryPosition(t, h.m.db, h.id, initial, seed)
			insertCIHistoryRows(t, h.m.db, h.id, ciAt(-30))
			before := dbtest.Dump(t, h.m.db)

			ctx, logs := registerCapturedContext()
			fault.Arm(tc.arm)
			if err := runCIPartWithContext(t, h.m, h.id, ctx); err == nil {
				t.Fatal("run CI part succeeded while a write was armed to fail")
			}
			if !fault.Fired() {
				t.Fatal("write fault did not fire")
			}
			if after := dbtest.Dump(t, h.m.db); after != before {
				t.Errorf("failed write left partial state\nbefore:\n%s\nafter:\n%s", before, after)
			}
			requireCIWarningRecord(t, ciHistoryWarnings(t, logs.String()), h.project, ciWindowKey, true)

			fault.Arm(0)
			h.clock.Advance(time.Minute)
			resetAt := h.clock.Now()
			nextCtx, nextLogs := registerCapturedContext()
			if err := runCIPartWithContext(t, h.m, h.id, nextCtx); err != nil {
				t.Fatalf("CI round after write recovery: %v", err)
			}
			requireCIWarningRecord(t, ciHistoryWarnings(t, nextLogs.String()), h.project, ciWindowKey, true)
			wantKeys := expectedResetCIKeys(initial, resetAt)
			delete(wantKeys, ciRecheckKey)
			requireCIHistoryReset(t, h.m.db, h.id, wantKeys, resetAt, seed)
		})
	}
}

func ciCarriedAnnounced(t *testing.T, db *gorm.DB, id ProjectID) map[string]int {
	t.Helper()
	out := make(map[string]int)
	for _, row := range readCIUpgradeCarriedRows(t, db) {
		if row.ProjectID == id {
			out[row.Commit] = row.Announced
		}
	}
	return out
}

func ciTargetAnnounced(t *testing.T, m *module, id ProjectID) map[string]int {
	t.Helper()
	out := make(map[string]int)
	for _, round := range ciStoredRounds(t, m, id) {
		out[round.Commit] = round.Announced
	}
	return out
}

func TestExternalCICarriedAnnounced(t *testing.T) {
	t.Parallel()

	t.Run("appends once and records announced", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "c1", CreatedAt: ciAt(0), Announced: 0, Listing: ciCarriedListingDone,
		})
		h.advanceTo(ciAt(4))
		h.mustRun()
		want := []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
		}
		ciAssertChanges(t, h.m, want)
		if got := ciTargetAnnounced(t, h.m, h.id); got["c1"] != 1 {
			t.Errorf("target announced = %v, want c1=1", got)
		}
		if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
			t.Errorf("carried rows = %+v, want deleted after finish", got)
		}

		h.advanceTo(ciAt(5))
		h.mustRun()
		ciAssertChanges(t, h.m, want)
		if got := ciTargetAnnounced(t, h.m, h.id); got["c1"] != 1 {
			t.Errorf("target announced after second round = %v, want c1=1", got)
		}
	})

	t.Run("carried announced is authoritative and not lowered", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "c1", CreatedAt: ciAt(0), Announced: 2, Listing: ciCarriedListingDone,
		})
		h.advanceTo(ciAt(4))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		if got := ciTargetAnnounced(t, h.m, h.id); got["c1"] != 2 {
			t.Errorf("target announced = %v, want c1=2", got)
		}
	})

	t.Run("snapshot announced is kept above carried", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "c1", Attempt: 2, StartedAt: ciAt(1), FinishedAt: ciAt(2), URL: ciRunURL(h.project, 10)},
				CreatedAt: ciAt(0), Run: 10, Announced: 2, Result: "passed",
			}})
		})
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "c1", CreatedAt: ciAt(0), Announced: 0, Listing: ciCarriedListingDone,
		})
		h.advanceTo(ciAt(4))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		if got := ciTargetAnnounced(t, h.m, h.id); got["c1"] != 2 {
			t.Errorf("target announced = %v, want c1=2", got)
		}
		if rounds := ciStoredRounds(t, h.m, h.id); len(rounds) != 1 || rounds[0].Announced != 2 {
			t.Errorf("stored rounds = %+v, want announced 2", rounds)
		}
	})

	t.Run("carried announced gates next attempt", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 3, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "c1", Attempt: 2, StartedAt: ciAt(1), FinishedAt: ciAt(2), URL: ciRunURL(h.project, 10)},
				CreatedAt: ciAt(0), Run: 10, Announced: 2, Result: "passed",
			}})
		})
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "c1", CreatedAt: ciAt(0), Announced: 2, Listing: ciCarriedListingDone,
		})
		seedCIAttempts(t, h.m, h.id,
			ciAttemptRow{Run: 10, Attempt: 1, Commit: "c1", CreatedAt: ciAt(0), StartedAt: ciAt(1), FinishedAt: ciAt(2), Conclusion: "success", URL: ciRunURL(h.project, 10)},
			ciAttemptRow{Run: 10, Attempt: 2, Commit: "c1", CreatedAt: ciAt(0), StartedAt: ciAt(1), FinishedAt: ciAt(2), Conclusion: "success", URL: ciRunURL(h.project, 10)},
		)
		h.advanceTo(ciAt(4))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "c1", Attempt: 3, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
		})
		if got := ciTargetAnnounced(t, h.m, h.id); got["c1"] != 3 {
			t.Errorf("target announced = %v, want c1=3", got)
		}
	})

	t.Run("earliest backfill syncs announced", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(30, "CI", "main", "early", "completed", "success", 2, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 30)))
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "later", Attempt: 1, StartedAt: ciAt(11), FinishedAt: ciAt(12), URL: ciRunURL(h.project, 20)},
				CreatedAt: ciAt(10), Run: 20, Announced: 1, Result: "passed",
			}})
		})
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "early", CreatedAt: ciAt(0), Announced: 0, Listing: ciCarriedListingDone,
		})
		seedCIAttempts(t, h.m, h.id,
			ciAttemptRow{Run: 30, Attempt: 1, Commit: "early", CreatedAt: ciAt(0), StartedAt: ciAt(1), FinishedAt: ciAt(2), Conclusion: "success", URL: ciRunURL(h.project, 30)},
		)
		h.advanceTo(ciAt(4))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "early", Attempt: 2, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
		})
		got := ciTargetAnnounced(t, h.m, h.id)
		if got["early"] != 2 || got["later"] != 1 {
			t.Errorf("target announced = %v, want early=2 later=1", got)
		}
	})
}

func newCIHistoryHarness(t *testing.T, baseline, since time.Time) *ciHarness {
	t.Helper()
	h := newCIHarness(t)
	if err := h.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("authenticate fake GitHub: %v", err)
	}
	seedCIHistoryPosition(t, h.m.db, h.id, map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(since),
	}, ciPositionSeed{})
	return h
}

func ciHistoryBaselineTimes() (time.Time, time.Time) {
	baseline := ciAt(0)
	return baseline, baseline.Add(-ciBaselineSpan)
}

func ciHistoryRoundInput(t *testing.T, m *module, id ProjectID) roundInput {
	t.Helper()
	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	return in
}

func ciHistoryRead(t *testing.T, m *module, fn func(tx *gorm.DB) error) {
	t.Helper()
	if err := dbtx.Read(t.Context(), m.db, fn); err != nil {
		t.Fatalf("read CI history: %v", err)
	}
}

func seedCIAttempts(t *testing.T, m *module, id ProjectID, rows ...ciAttemptRow) {
	t.Helper()
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		for _, row := range rows {
			if err := w.SaveCIAttempt(row); err != nil {
				return err
			}
		}
		return nil
	})
}

func seedCITracked(t *testing.T, m *module, id ProjectID, rows ...ciTrackedRow) {
	t.Helper()
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		for _, row := range rows {
			if err := w.InsertCITracked(row); err != nil {
				return err
			}
		}
		return nil
	})
}

func seedCICarried(t *testing.T, m *module, id ProjectID, rows ...ciCarriedRow) {
	t.Helper()
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		for _, row := range rows {
			if err := w.tx.Exec(
				`INSERT INTO external_ci_carried
					(project_id, "commit", created_at, announced, listing, list_failed_at, list_failures)
				 VALUES (?, ?, ?, ?, ?, ?, ?)`,
				id, row.Commit, timeText(row.CreatedAt), row.Announced, row.Listing,
				nullableText(timeText(row.ListFailedAt)), row.ListFailures,
			).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func applyCIHistoryStep2(t *testing.T, m *module, id ProjectID, result ciStep2Result) {
	t.Helper()
	snapshotWrite(t, m, id, result.apply)
}

func applyCIHistoryStep3(t *testing.T, m *module, id ProjectID, result ciStep3Result) {
	t.Helper()
	snapshotWrite(t, m, id, result.apply)
}

func ciHistoryRequestDescriptions(h *ciHarness) []string {
	requests := h.gh.Requests()
	out := make([]string, 0, len(requests))
	for _, req := range requests {
		text := req.Path
		if req.Query != "" {
			text += "?" + req.Query
		}
		out = append(out, text)
	}
	return out
}

func ciHistoryHasRequest(requests []string, want string) bool {
	return slices.Contains(requests, want)
}

func ciHistoryHasPrefix(requests []string, prefix string) bool {
	for _, request := range requests {
		if strings.HasPrefix(request, prefix) {
			return true
		}
	}
	return false
}

func ciHistoryTrackedIDs(t *testing.T, m *module, id ProjectID) []int64 {
	t.Helper()
	var rows []ciTrackedRow
	ciHistoryRead(t, m, func(tx *gorm.DB) error {
		loaded, err := loadCITracked(tx, id)
		rows = loaded
		return err
	})
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.Run
	}
	return ids
}

func newCIHistoryClockBudget(start time.Time) (*ciFetchBudget, func(time.Duration)) {
	var mu sync.Mutex
	now := start
	readNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	return &ciFetchBudget{startedAt: start, now: readNow}, advance
}

func ciHistoryAttemptCount(t *testing.T, m *module, id ProjectID) int {
	t.Helper()
	var count int
	if err := m.db.Raw(`SELECT count(*) FROM external_ci_attempts WHERE project_id = ?`, id).Scan(&count).Error; err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	return count
}

func TestCIHistoryRerun(t *testing.T) {
	t.Parallel()

	t.Run("in progress rerun enters tracked", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		oldCreated := since.Add(-48 * time.Hour)
		h := newCIHistoryHarness(t, baseline, since)
		seedCIAttempts(t, h.m, h.id, ciAttemptRow{
			Run: 10, Attempt: 1, Commit: "c1", CreatedAt: oldCreated,
			StartedAt: oldCreated.Add(time.Minute), FinishedAt: oldCreated.Add(2 * time.Minute),
			Conclusion: "success", URL: ciRunURL(h.project, 10),
		})
		h.setRun(ciFakeRun(10, "test", "main", "c1", "in_progress", "", 2,
			oldCreated, ciAt(10), ciAt(20), ciRunURL(h.project, 10)))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		if len(result.Runs) != 1 || !result.Complete {
			t.Errorf("recent runs = %d complete %v, want 1 true", len(result.Runs), result.Complete)
		}
		if len(result.Attempts) != 0 {
			t.Errorf("attempts = %+v, want none", result.Attempts)
		}
		if len(result.Tracked) != 1 {
			t.Fatalf("tracked = %+v, want one row", result.Tracked)
		}
		tracked := result.Tracked[0]
		if tracked.Run != 10 || tracked.Commit != "c1" || !tracked.CreatedAt.Equal(oldCreated) ||
			!tracked.TrackedAt.Equal(h.clock.Now()) || !tracked.LastReadAt.IsZero() {
			t.Errorf("tracked row = %+v", tracked)
		}
		if budget.list != 1 || budget.attempt != 0 || budget.jobs != 0 {
			t.Errorf("budget counts = list %d attempt %d jobs %d, want 1 0 0", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if len(requests) != 1 || requests[0] != "/repos/example/app/actions/runs?branch=main&event=push&per_page=100" {
			t.Errorf("requests = %v", requests)
		}

		applyCIHistoryStep2(t, h.m, h.id, result)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			row, ok, err := loadCITrackedRun(tx, h.id, 10)
			if err != nil {
				return err
			}
			if !ok || row.Commit != "c1" || !row.LastReadAt.IsZero() {
				t.Errorf("stored tracked = %+v ok %v", row, ok)
			}
			maxAttempt, err := loadMaxCIAttempt(tx, h.id, 10)
			if err != nil {
				return err
			}
			if maxAttempt != 1 {
				t.Errorf("max attempt = %d, want 1", maxAttempt)
			}
			return nil
		})
	})

	t.Run("completed new attempts classify and read jobs only when needed", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		oldCreated := since.Add(-48 * time.Hour)
		h := newCIHistoryHarness(t, baseline, since)
		h.setRun(ciFakeRun(20, "test", "main", "c2", "completed", "failure", 2,
			oldCreated, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, 20),
			ciFakeJob("build", "completed", "failure", baseline.Add(2*time.Hour))))
		h.gh.SetRunAttempt(h.project, 20, 1,
			ciFakeRun(20, "old-workflow", "main", "c2", "completed", "failure", 1,
				oldCreated, oldCreated.Add(time.Minute), oldCreated.Add(2*time.Minute), ciRunURL(h.project, 20)),
			ciFakeJob("old", "completed", "failure", oldCreated.Add(2*time.Minute)))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		if len(result.Attempts) != 2 {
			t.Fatalf("attempts = %+v, want two", result.Attempts)
		}
		first, second := result.Attempts[0], result.Attempts[1]
		if first.Attempt.Attempt != 1 || first.Result || !slices.Equal(first.Attempt.FailedJobs, []string{"old-workflow"}) {
			t.Errorf("attempt 1 = %+v, want processed failure with fallback name", first)
		}
		if second.Attempt.Attempt != 2 || !second.Result || !slices.Equal(second.Attempt.FailedJobs, []string{"build"}) {
			t.Errorf("attempt 2 = %+v, want result failure with build job", second)
		}
		if budget.list != 1 || budget.attempt != 1 || budget.jobs != 1 {
			t.Errorf("budget counts = list %d attempt %d jobs %d, want 1 1 1", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if !ciHistoryHasRequest(requests, "/repos/example/app/actions/runs/20/attempts/1") {
			t.Errorf("requests = %v, want attempt 1 read", requests)
		}
		if !ciHistoryHasRequest(requests, "/repos/example/app/actions/runs/20/attempts/2/jobs?page=1&per_page=100") {
			t.Errorf("requests = %v, want attempt 2 jobs read", requests)
		}
		if ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/20/attempts/1/jobs") {
			t.Errorf("requests = %v, processed attempt 1 must not read jobs", requests)
		}

		applyCIHistoryStep2(t, h.m, h.id, result)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, err := loadCIAttemptsByRun(tx, h.id, 20)
			if err != nil {
				return err
			}
			if len(rows) != 2 {
				t.Fatalf("stored attempts = %+v, want two", rows)
			}
			if rows[0].Attempt != 1 || !rows[0].FinishedAt.Equal(oldCreated.Add(2*time.Minute)) ||
				!slices.Equal(rows[0].FailedJobs, []string{"old-workflow"}) {
				t.Errorf("stored attempt 1 = %+v", rows[0])
			}
			if rows[1].Attempt != 2 || rows[1].Conclusion != "failure" ||
				!rows[1].FinishedAt.Equal(baseline.Add(2*time.Hour)) ||
				!slices.Equal(rows[1].FailedJobs, []string{"build"}) {
				t.Errorf("stored attempt 2 = %+v", rows[1])
			}
			return nil
		})
	})

	t.Run("current attempt started before baseline skips intermediate attempts", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		oldCreated := since.Add(-48 * time.Hour)
		h := newCIHistoryHarness(t, baseline, since)
		h.setRun(ciFakeRun(30, "test", "main", "c3", "completed", "failure", 3,
			oldCreated, oldCreated.Add(time.Minute), baseline.Add(time.Hour), ciRunURL(h.project, 30),
			ciFakeJob("late", "completed", "failure", baseline.Add(time.Hour))))
		for _, attempt := range []int{1, 2} {
			h.gh.SetRunAttempt(h.project, 30, attempt,
				ciFakeRun(30, "test", "main", "c3", "completed", "success", attempt,
					oldCreated, oldCreated.Add(time.Minute), oldCreated.Add(2*time.Minute), ciRunURL(h.project, 30)))
		}

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		if len(result.Attempts) != 1 || result.Attempts[0].Attempt.Attempt != 3 || !result.Attempts[0].Result ||
			!slices.Equal(result.Attempts[0].Attempt.FailedJobs, []string{"late"}) {
			t.Fatalf("attempts = %+v, want only attempt 3 result", result.Attempts)
		}
		if budget.list != 1 || budget.attempt != 0 || budget.jobs != 1 {
			t.Errorf("budget counts = list %d attempt %d jobs %d, want 1 0 1", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/30/attempts/1") ||
			ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/30/attempts/2") {
			t.Errorf("requests = %v, must not read intermediate attempts", requests)
		}
		if !ciHistoryHasRequest(requests, "/repos/example/app/actions/runs/30/attempts/3/jobs?page=1&per_page=100") {
			t.Errorf("requests = %v, want current attempt jobs", requests)
		}

		applyCIHistoryStep2(t, h.m, h.id, result)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, err := loadCIAttemptsByRun(tx, h.id, 30)
			if err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].Attempt != 3 {
				t.Errorf("stored attempts = %+v, want only attempt 3", rows)
			}
			return nil
		})
	})

	t.Run("carried classification and unfinished skip", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		oldCreated := since.Add(-48 * time.Hour)
		h := newCIHistoryHarness(t, baseline, since)
		seedCICarried(t, h.m, h.id,
			ciCarriedRow{Commit: "cTrunc", CreatedAt: oldCreated, Listing: ciCarriedListingTruncated},
			ciCarriedRow{Commit: "cAnn", CreatedAt: oldCreated, Announced: 1, Listing: ciCarriedListingDone},
			ciCarriedRow{Commit: "cOpen", CreatedAt: oldCreated, Listing: ciCarriedListingOpen},
			ciCarriedRow{Commit: "cDonePending", CreatedAt: oldCreated, Listing: ciCarriedListingDone},
		)
		seedCITracked(t, h.m, h.id, ciTrackedRow{
			Run: 45, Commit: "cDonePending", CreatedAt: oldCreated,
		})

		h.setRun(ciFakeRun(40, "test", "main", "cTrunc", "completed", "failure", 1,
			oldCreated, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, 40),
			ciFakeJob("tjob", "completed", "failure", baseline.Add(2*time.Hour))))
		h.setRun(ciFakeRun(41, "test", "main", "cAnn", "completed", "failure", 2,
			oldCreated, oldCreated.Add(time.Minute), baseline.Add(-time.Hour), ciRunURL(h.project, 41),
			ciFakeJob("ann", "completed", "failure", baseline.Add(-time.Hour))))
		h.gh.SetRunAttempt(h.project, 41, 1,
			ciFakeRun(41, "old-ann", "main", "cAnn", "completed", "failure", 1,
				oldCreated, oldCreated.Add(time.Minute), oldCreated.Add(2*time.Minute), ciRunURL(h.project, 41)),
			ciFakeJob("old-ann", "completed", "failure", oldCreated.Add(2*time.Minute)))
		h.setRun(ciFakeRun(42, "test", "main", "cOpen", "completed", "success", 2,
			oldCreated, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, 42)))
		h.setRun(ciFakeRun(44, "test", "main", "cDonePending", "completed", "success", 1,
			oldCreated, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, 44)))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		got := make(map[string]ciAttemptOutcome, len(result.Attempts))
		for _, outcome := range result.Attempts {
			key := fmt.Sprintf("%d/%d", outcome.Attempt.Run, outcome.Attempt.Attempt)
			got[key] = outcome
		}
		if len(result.Attempts) != 3 {
			t.Fatalf("attempts = %+v, want three", result.Attempts)
		}
		if outcome, ok := got["40/1"]; !ok || outcome.Result || !slices.Equal(outcome.Attempt.FailedJobs, []string{"test"}) {
			t.Errorf("truncated carried attempt = %+v ok %v, want processed", outcome, ok)
		}
		if outcome, ok := got["41/1"]; !ok || outcome.Result || !slices.Equal(outcome.Attempt.FailedJobs, []string{"old-ann"}) {
			t.Errorf("announced carried attempt 1 = %+v ok %v, want processed", outcome, ok)
		}
		if outcome, ok := got["41/2"]; !ok || !outcome.Result || !slices.Equal(outcome.Attempt.FailedJobs, []string{"ann"}) {
			t.Errorf("announced carried attempt 2 = %+v ok %v, want result", outcome, ok)
		}
		if budget.list != 1 || budget.attempt != 1 || budget.jobs != 1 {
			t.Errorf("budget counts = list %d attempt %d jobs %d, want 1 1 1", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/40/attempts/1/jobs") ||
			ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/41/attempts/1/jobs") {
			t.Errorf("requests = %v, processed carried attempts must not read jobs", requests)
		}
		for _, run := range []string{"42", "44", "45"} {
			if ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/"+run) {
				t.Errorf("requests = %v, unfinished carried runs must be skipped", requests)
			}
		}

		applyCIHistoryStep2(t, h.m, h.id, result)
		ids := ciHistoryTrackedIDs(t, h.m, h.id)
		if !slices.Equal(ids, []int64{45}) {
			t.Errorf("tracked = %v, want only seeded run 45", ids)
		}
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 3 {
			t.Errorf("attempt count = %d, want 3", count)
		}
	})
}

func TestCIHistoryTracked(t *testing.T) {
	t.Parallel()

	t.Run("orders by last read and limits to ten excluding unfinished carried", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		t0, t1, t2 := baseline.Add(10*time.Minute), baseline.Add(20*time.Minute), baseline.Add(30*time.Minute)
		created := baseline.Add(-time.Hour)
		seedCICarried(t, h.m, h.id,
			ciCarriedRow{Commit: "cSkip", CreatedAt: created, Listing: ciCarriedListingOpen},
			ciCarriedRow{Commit: "cDone", CreatedAt: created, Listing: ciCarriedListingDone},
		)
		rows := []ciTrackedRow{
			{Run: 1, Commit: "c1", CreatedAt: created},
			{Run: 2, Commit: "c2", CreatedAt: created},
			{Run: 3, Commit: "c3", CreatedAt: created, LastReadAt: t1},
			{Run: 4, Commit: "c4", CreatedAt: created, LastReadAt: t1},
			{Run: 5, Commit: "c5", CreatedAt: created, LastReadAt: t0},
			{Run: 100, Commit: "cSkip", CreatedAt: created},
			{Run: 101, Commit: "cDone", CreatedAt: created},
		}
		for run := 6; run <= 12; run++ {
			rows = append(rows, ciTrackedRow{
				Run: int64(run), Commit: fmt.Sprintf("c%d", run), CreatedAt: created, LastReadAt: t2,
			})
		}
		seedCITracked(t, h.m, h.id, rows...)
		for run := int64(1); run <= 12; run++ {
			h.setRun(ciFakeRun(run, "test", "main", fmt.Sprintf("c%d", run), "completed", "success", 1,
				created, baseline.Add(-4*time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, run)))
		}
		for _, run := range []int64{100, 101} {
			h.setRun(ciFakeRun(run, "test", "main", "cSkip", "completed", "success", 1,
				created, baseline.Add(-4*time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, run)))
		}

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		wantOrder := []int64{1, 2, 5, 3, 4, 6, 7, 8, 9, 10}
		if !slices.Equal(result.Removed, wantOrder) {
			t.Errorf("removed = %v, want %v", result.Removed, wantOrder)
		}
		if len(result.Attempts) != len(wantOrder) {
			t.Errorf("attempts = %d, want %d", len(result.Attempts), len(wantOrder))
		}
		if budget.attempt != 10 || budget.jobs != 0 || budget.list != 0 {
			t.Errorf("budget counts = list %d attempt %d jobs %d, want 0 10 0", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if len(requests) != len(wantOrder) {
			t.Fatalf("requests = %v, want %d", requests, len(wantOrder))
		}
		for i, run := range wantOrder {
			want := fmt.Sprintf("/repos/example/app/actions/runs/%d", run)
			if requests[i] != want {
				t.Errorf("request %d = %q, want %q", i, requests[i], want)
			}
		}

		applyCIHistoryStep3(t, h.m, h.id, result)
		remaining := ciHistoryTrackedIDs(t, h.m, h.id)
		remainingSet := make(map[int64]struct{}, len(remaining))
		for _, id := range remaining {
			remainingSet[id] = struct{}{}
		}
		for _, want := range []int64{11, 12, 100, 101} {
			if _, ok := remainingSet[want]; !ok {
				t.Errorf("remaining tracked = %v, want run %d", remaining, want)
			}
		}
		if len(remaining) != 4 {
			t.Errorf("remaining tracked = %v, want 4 rows", remaining)
		}
	})

	t.Run("404 removes without attempts", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 50, Commit: "c50", CreatedAt: created})

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if !slices.Equal(result.Removed, []int64{50}) || len(result.Attempts) != 0 || len(result.LastRead) != 0 {
			t.Errorf("result = %+v, want only run 50 removed", result)
		}
		if budget.attempt != 1 || budget.jobs != 0 {
			t.Errorf("budget counts = attempt %d jobs %d, want 1 0", budget.attempt, budget.jobs)
		}
		applyCIHistoryStep3(t, h.m, h.id, result)
		if ids := ciHistoryTrackedIDs(t, h.m, h.id); len(ids) != 0 {
			t.Errorf("tracked after 404 = %v, want none", ids)
		}
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 0 {
			t.Errorf("attempts after 404 = %d, want 0", count)
		}
	})

	t.Run("in progress updates last read", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		trackedAt := baseline.Add(-30 * time.Minute)
		seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 60, Commit: "c60", CreatedAt: created, TrackedAt: trackedAt})
		h.setRun(ciFakeRun(60, "test", "main", "c60", "in_progress", "", 1,
			created, baseline.Add(-5*time.Minute), baseline.Add(-4*time.Minute), ciRunURL(h.project, 60)))
		h.clock.Advance(10 * time.Minute)
		now := h.clock.Now()

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = now
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if len(result.Removed) != 0 || len(result.Attempts) != 0 || len(result.LastRead) != 1 ||
			result.LastRead[0].Run != 60 || !result.LastRead[0].At.Equal(now) {
			t.Errorf("result = %+v", result)
		}
		applyCIHistoryStep3(t, h.m, h.id, result)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			row, ok, err := loadCITrackedRun(tx, h.id, 60)
			if err != nil {
				return err
			}
			if !ok || !row.LastReadAt.Equal(now) || !row.TrackedAt.Equal(trackedAt) {
				t.Errorf("tracked row = %+v ok %v", row, ok)
			}
			return nil
		})
	})

	t.Run("completed reads attempts after last written", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 70, Commit: "c70", CreatedAt: created})
		seedCIAttempts(t, h.m, h.id, ciAttemptRow{
			Run: 70, Attempt: 1, Commit: "c70", CreatedAt: created,
			StartedAt: created.Add(time.Minute), FinishedAt: baseline.Add(-30 * time.Minute),
			Conclusion: "success", URL: ciRunURL(h.project, 70),
		})
		h.setRun(ciFakeRun(70, "test", "main", "c70", "completed", "failure", 2,
			created, baseline.Add(time.Minute), baseline.Add(2*time.Minute), ciRunURL(h.project, 70),
			ciFakeJob("deploy", "completed", "failure", baseline.Add(2*time.Minute))))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if !slices.Equal(result.Removed, []int64{70}) || len(result.Attempts) != 1 {
			t.Fatalf("result = %+v, want one attempt and removed run 70", result)
		}
		outcome := result.Attempts[0]
		if outcome.Attempt.Attempt != 2 || !outcome.Result || outcome.Attempt.Conclusion != "failure" ||
			!outcome.Attempt.FinishedAt.Equal(baseline.Add(2*time.Minute)) ||
			!slices.Equal(outcome.Attempt.FailedJobs, []string{"deploy"}) {
			t.Errorf("outcome = %+v", outcome)
		}
		if budget.attempt != 1 || budget.jobs != 1 {
			t.Errorf("budget counts = attempt %d jobs %d, want 1 1", budget.attempt, budget.jobs)
		}
		applyCIHistoryStep3(t, h.m, h.id, result)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, err := loadCIAttemptsByRun(tx, h.id, 70)
			if err != nil {
				return err
			}
			if len(rows) != 2 || rows[1].Attempt != 2 || !slices.Equal(rows[1].FailedJobs, []string{"deploy"}) {
				t.Errorf("stored attempts = %+v", rows)
			}
			return nil
		})
	})

	t.Run("waiting approval completes then reprocesses failed completion", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 80, Commit: "c80", CreatedAt: created})
		doneAt := baseline.Add(15 * time.Second)
		h.setRun(ciFakeRun(80, "deploy-workflow", "main", "c80", "waiting", "", 1,
			created, baseline.Add(-time.Minute), baseline.Add(-time.Minute), ciRunURL(h.project, 80),
			ciFakeJob("deploy", "waiting", "", time.Time{}),
			ciFakeJob("test", "completed", "success", doneAt)))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3 first round: %v", err)
		}
		if len(result.Removed) != 0 || len(result.LastRead) != 1 || len(result.Attempts) != 1 {
			t.Fatalf("first result = %+v", result)
		}
		outcome := result.Attempts[0]
		if outcome.Attempt.Attempt != 1 || !outcome.Result || outcome.Attempt.Conclusion != "success" ||
			!outcome.Attempt.FinishedAt.Equal(doneAt) || len(outcome.Attempt.FailedJobs) != 0 {
			t.Errorf("waiting effective attempt = %+v", outcome)
		}
		if budget.attempt != 1 || budget.jobs != 1 {
			t.Errorf("first budget = attempt %d jobs %d, want 1 1", budget.attempt, budget.jobs)
		}
		applyCIHistoryStep3(t, h.m, h.id, result)

		h.clock.Advance(time.Minute)
		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		second, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3 second round: %v", err)
		}
		if len(second.Attempts) != 0 || len(second.Removed) != 0 || len(second.LastRead) != 1 {
			t.Errorf("second result = %+v, want no new attempt and last read update", second)
		}
		applyCIHistoryStep3(t, h.m, h.id, second)
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 1 {
			t.Errorf("attempt count = %d, want 1", count)
		}

		completedAt := baseline.Add(2 * time.Minute)
		h.setRun(ciFakeRun(80, "deploy-workflow", "main", "c80", "completed", "failure", 1,
			created, baseline.Add(-time.Minute), completedAt, ciRunURL(h.project, 80),
			ciFakeJob("deploy", "completed", "failure", completedAt),
			ciFakeJob("test", "completed", "success", doneAt)))
		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		third, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3 third round: %v", err)
		}
		if !slices.Equal(third.Removed, []int64{80}) || len(third.Attempts) != 1 {
			t.Fatalf("third result = %+v, want failed attempt reprocessed and run removed", third)
		}
		failed := third.Attempts[0]
		if !failed.Result || failed.Attempt.Conclusion != "failure" ||
			!failed.Attempt.FinishedAt.Equal(completedAt) ||
			!slices.Equal(failed.Attempt.FailedJobs, []string{"deploy"}) {
			t.Errorf("completed failure attempt = %+v", failed)
		}
		applyCIHistoryStep3(t, h.m, h.id, third)
		if ids := ciHistoryTrackedIDs(t, h.m, h.id); len(ids) != 0 {
			t.Errorf("tracked after completion = %v, want none", ids)
		}
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, err := loadCIAttemptsByRun(tx, h.id, 80)
			if err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].Conclusion != "failure" ||
				!rows[0].FinishedAt.Equal(completedAt) ||
				!slices.Equal(rows[0].FailedJobs, []string{"deploy"}) {
				t.Errorf("stored attempt = %+v", rows)
			}
			return nil
		})
	})

	t.Run("waiting without effective end keeps tracking", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id,
			ciTrackedRow{Run: 81, Commit: "c81", CreatedAt: created},
			ciTrackedRow{Run: 82, Commit: "c82", CreatedAt: created},
		)
		h.setRun(ciFakeRun(81, "test", "main", "c81", "waiting", "", 1,
			created, baseline.Add(-time.Minute), baseline.Add(-time.Minute), ciRunURL(h.project, 81),
			ciFakeJob("deploy", "waiting", "", time.Time{})))
		updated82 := baseline.Add(time.Minute)
		h.setRun(ciFakeRun(82, "test", "main", "c82", "waiting", "", 2,
			created, baseline.Add(-time.Minute), updated82, ciRunURL(h.project, 82),
			ciFakeJob("deploy", "waiting", "", time.Time{})))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if len(result.Removed) != 0 || len(result.LastRead) != 2 {
			t.Errorf("result = %+v, want both runs still tracked", result)
		}
		if len(result.Attempts) != 1 || result.Attempts[0].Attempt.Run != 82 ||
			result.Attempts[0].Attempt.Conclusion != "" ||
			!result.Attempts[0].Attempt.FinishedAt.Equal(updated82) || !result.Attempts[0].Result {
			t.Errorf("attempts = %+v, want inconclusive attempt 2 for run 82 only", result.Attempts)
		}
		applyCIHistoryStep3(t, h.m, h.id, result)
		if ids := ciHistoryTrackedIDs(t, h.m, h.id); len(ids) != 2 {
			t.Errorf("tracked = %v, want both runs", ids)
		}
	})

	t.Run("non 404 failure fails without writes", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id,
			ciTrackedRow{Run: 90, Commit: "c90", CreatedAt: created},
			ciTrackedRow{Run: 91, Commit: "c91", CreatedAt: created},
		)
		h.setRun(ciFakeRun(90, "test", "main", "c90", "completed", "success", 1,
			created, baseline.Add(-time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, 90)))
		h.setRun(ciFakeRun(91, "test", "main", "c91", "completed", "success", 1,
			created, baseline.Add(-time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, 91)))
		h.gh.Fail(fakegithub.Fault{
			Kind: "server-error", Path: "/repos/example/app/actions/runs/91", Times: 1,
		})

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err == nil {
			t.Fatal("step 3 error = nil, want failure")
		}
		ciRequireReadError(t, err)
		if len(result.Attempts) != 0 || len(result.LastRead) != 0 || len(result.Removed) != 0 {
			t.Errorf("result = %+v, want zero on failure", result)
		}
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, loadErr := loadCITracked(tx, h.id)
			if loadErr != nil {
				return loadErr
			}
			if len(rows) != 2 {
				t.Errorf("tracked = %+v, want both rows unchanged", rows)
			}
			return nil
		})
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 0 {
			t.Errorf("attempt count = %d, want 0", count)
		}
	})
}

func TestCIHistoryAttemptFetch(t *testing.T) {
	t.Parallel()

	t.Run("classification follows baseline and carried rules", func(t *testing.T) {
		t.Parallel()

		baseline := ciBaselineInfo{State: ciBaselineValid, Baseline: ciAt(10)}
		before, after := ciAt(5), ciAt(20)
		attempt := func(number int, finished time.Time) ciAttemptRow {
			return ciAttemptRow{Run: 1, Attempt: number, Commit: "c", FinishedAt: finished}
		}
		cases := []struct {
			name    string
			row     ciAttemptRow
			carried *ciCarriedRow
			want    bool
		}{
			{"normal before baseline", attempt(1, before), nil, false},
			{"normal at baseline", attempt(1, baseline.Baseline), nil, true},
			{"normal after baseline", attempt(1, after), nil, true},
			{"truncated before baseline", attempt(1, before), &ciCarriedRow{Listing: ciCarriedListingTruncated}, false},
			{"truncated after baseline", attempt(1, after), &ciCarriedRow{Listing: ciCarriedListingTruncated}, false},
			{"carried announced covers attempt", attempt(2, before), &ciCarriedRow{Listing: ciCarriedListingDone, Announced: 2}, false},
			{"carried announced below attempt", attempt(3, before), &ciCarriedRow{Listing: ciCarriedListingDone, Announced: 2}, true},
			{"carried after baseline", attempt(1, after), &ciCarriedRow{Listing: ciCarriedListingDone, Announced: 5}, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := ciAttemptIsResult(tc.row, baseline, tc.carried); got != tc.want {
					t.Errorf("ciAttemptIsResult = %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("history storage helpers and ordering", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCIAttempts(t, h.m, h.id, ciAttemptRow{
			Run: 7, Attempt: 1, Commit: "c1", CreatedAt: created,
			StartedAt: created.Add(time.Minute), FinishedAt: created.Add(2 * time.Minute),
			Conclusion: "failure", FailedJobs: []string{"a", "b"}, URL: "u1",
		})
		seedCIAttempts(t, h.m, h.id, ciAttemptRow{
			Run: 7, Attempt: 1, Commit: "c1", CreatedAt: created,
			StartedAt: created.Add(time.Minute), FinishedAt: created.Add(3 * time.Minute),
			Conclusion: "success", URL: "u2",
		})
		seedCIAttempts(t, h.m, h.id,
			ciAttemptRow{Run: 7, Attempt: 2, Commit: "c1", CreatedAt: created, FinishedAt: created.Add(4 * time.Minute), Conclusion: "success"},
			ciAttemptRow{Run: 8, Attempt: 1, Commit: "c1", CreatedAt: created, FinishedAt: created.Add(5 * time.Minute), Conclusion: "success"},
		)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			row, ok, err := loadCIAttempt(tx, h.id, 7, 1)
			if err != nil {
				return err
			}
			if !ok || row.Conclusion != "success" || !row.FinishedAt.Equal(created.Add(3*time.Minute)) ||
				len(row.FailedJobs) != 0 || row.URL != "u2" {
				t.Errorf("upserted attempt = %+v ok %v", row, ok)
			}
			rows, err := loadCIAttemptsByCommit(tx, h.id, "c1")
			if err != nil {
				return err
			}
			if len(rows) != 3 || rows[0].Attempt != 1 || rows[1].Attempt != 2 || rows[2].Run != 8 {
				t.Errorf("attempts by commit = %+v", rows)
			}
			maxAttempt, err := loadMaxCIAttempt(tx, h.id, 7)
			if err != nil {
				return err
			}
			if maxAttempt != 2 {
				t.Errorf("max attempt run 7 = %d, want 2", maxAttempt)
			}
			exists, err := ciAttemptExists(tx, h.id, 7, 1)
			if err != nil {
				return err
			}
			if !exists {
				t.Error("ciAttemptExists run 7 attempt 1 = false")
			}
			exists, err = ciAttemptExists(tx, h.id, 9, 1)
			if err != nil {
				return err
			}
			if exists {
				t.Error("ciAttemptExists unknown = true")
			}
			return nil
		})
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 3 {
			t.Errorf("attempt count = %d, want 3 unique rows", count)
		}

		t0, t1, t2 := baseline.Add(10*time.Minute), baseline.Add(20*time.Minute), baseline.Add(30*time.Minute)
		seedCITracked(t, h.m, h.id,
			ciTrackedRow{Run: 20, Commit: "c2", CreatedAt: baseline.Add(-time.Hour)},
			ciTrackedRow{Run: 10, Commit: "c2", CreatedAt: baseline.Add(-2 * time.Hour), TrackedAt: t1, LastReadAt: t2},
			ciTrackedRow{Run: 11, Commit: "c2", CreatedAt: baseline.Add(-2 * time.Hour), TrackedAt: t1, LastReadAt: t2},
			ciTrackedRow{Run: 12, Commit: "c2", CreatedAt: baseline.Add(-2 * time.Hour), TrackedAt: t1, LastReadAt: t1},
		)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, err := loadCITracked(tx, h.id)
			if err != nil {
				return err
			}
			got := make([]int64, len(rows))
			for i, row := range rows {
				got[i] = row.Run
			}
			if !slices.Equal(got, []int64{20, 12, 10, 11}) {
				t.Errorf("tracked order = %v, want [20 12 10 11]", got)
			}
			pending, err := loadCITrackedPendingByCommit(tx, h.id, "c2")
			if err != nil {
				return err
			}
			if len(pending) != 1 || pending[0].Run != 20 {
				t.Errorf("pending by commit = %+v, want run 20", pending)
			}
			row, ok, err := loadCITrackedRun(tx, h.id, 10)
			if err != nil {
				return err
			}
			if !ok || !row.CreatedAt.Equal(baseline.Add(-2*time.Hour)) || !row.TrackedAt.Equal(t1) || !row.LastReadAt.Equal(t2) {
				t.Errorf("tracked run 10 = %+v ok %v", row, ok)
			}
			return nil
		})
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			if err := w.UpdateCITracked(ciTrackedRow{
				Run: 10, Commit: "c2b", CreatedAt: t0, TrackedAt: t1, LastReadAt: t0,
			}); err != nil {
				return err
			}
			if err := w.SetCITrackedLastRead(20, t2); err != nil {
				return err
			}
			return w.DeleteCITracked(11)
		})
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			row, ok, err := loadCITrackedRun(tx, h.id, 10)
			if err != nil {
				return err
			}
			if !ok || row.Commit != "c2b" || !row.CreatedAt.Equal(t0) || !row.LastReadAt.Equal(t0) {
				t.Errorf("updated tracked run 10 = %+v ok %v", row, ok)
			}
			row, ok, err = loadCITrackedRun(tx, h.id, 20)
			if err != nil {
				return err
			}
			if !ok || !row.LastReadAt.Equal(t2) {
				t.Errorf("last read run 20 = %+v ok %v", row, ok)
			}
			if _, ok, err = loadCITrackedRun(tx, h.id, 11); err != nil || ok {
				t.Errorf("deleted run 11 present = %v err %v", ok, err)
			}
			return nil
		})

		seedCICarried(t, h.m, h.id,
			ciCarriedRow{Commit: "cA", CreatedAt: created.Add(-time.Hour), Announced: 1, Listing: ciCarriedListingOpen, ListFailedAt: t1, ListFailures: 2},
			ciCarriedRow{Commit: "cB", CreatedAt: created, Announced: 0, Listing: ciCarriedListingDone},
			ciCarriedRow{Commit: "cDonePending", CreatedAt: created, Listing: ciCarriedListingDone},
			ciCarriedRow{Commit: "cDoneRead", CreatedAt: created, Listing: ciCarriedListingDone},
			ciCarriedRow{Commit: "cTrunc", CreatedAt: created, Listing: ciCarriedListingTruncated},
		)
		seedCITracked(t, h.m, h.id,
			ciTrackedRow{Run: 30, Commit: "cDonePending", CreatedAt: created},
			ciTrackedRow{Run: 31, Commit: "cDoneRead", CreatedAt: created, LastReadAt: t1},
		)
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			rows, err := loadCICarriedRows(tx, h.id)
			if err != nil {
				return err
			}
			if len(rows) != 5 || rows[0].Commit != "cA" || rows[1].Commit != "cB" {
				t.Errorf("carried rows = %+v", rows)
			}
			row, ok, err := loadCICarriedByCommit(tx, h.id, "cA")
			if err != nil {
				return err
			}
			if !ok || row.Announced != 1 || row.Listing != ciCarriedListingOpen ||
				!row.ListFailedAt.Equal(t1) || row.ListFailures != 2 {
				t.Errorf("carried cA = %+v ok %v", row, ok)
			}
			unfinished, err := loadUnfinishedCICarriedCommits(tx, h.id)
			if err != nil {
				return err
			}
			want := map[string]struct{}{"cA": {}, "cDonePending": {}}
			if !reflect.DeepEqual(unfinished, want) {
				t.Errorf("unfinished carried = %v, want %v", unfinished, want)
			}
			return nil
		})
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.UpdateCICarried(ciCarriedRow{
				Commit: "cA", Announced: 3, Listing: ciCarriedListingDone, ListFailedAt: t2, ListFailures: 4,
			})
		})
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			row, ok, err := loadCICarriedByCommit(tx, h.id, "cA")
			if err != nil {
				return err
			}
			if !ok || row.Announced != 3 || row.Listing != ciCarriedListingDone ||
				!row.ListFailedAt.Equal(t2) || row.ListFailures != 4 ||
				!row.CreatedAt.Equal(created.Add(-time.Hour)) {
				t.Errorf("updated carried cA = %+v ok %v", row, ok)
			}
			return nil
		})
		for _, tc := range []struct {
			listing string
			pending int
			want    bool
		}{
			{ciCarriedListingOpen, 0, true},
			{ciCarriedListingDone, 0, false},
			{ciCarriedListingDone, 1, true},
			{ciCarriedListingTruncated, 1, false},
		} {
			if got := ciCarriedListingUnfinished(tc.listing, tc.pending); got != tc.want {
				t.Errorf("ciCarriedListingUnfinished(%q, %d) = %v, want %v", tc.listing, tc.pending, got, tc.want)
			}
		}
	})

	t.Run("attempt jobs paginate with page parameter", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		jobs := make([]fakegithub.Job, 0, 150)
		for i := range 150 {
			conclusion := "success"
			if i == 149 {
				conclusion = "failure"
			}
			jobs = append(jobs, ciFakeJob(fmt.Sprintf("job-%03d", i), "completed", conclusion, baseline.Add(time.Minute)))
		}
		h.setRun(ciFakeRun(100, "test", "main", "c100", "completed", "failure", 1,
			created, baseline.Add(-time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, 100), jobs...))
		budget := newCIFetchBudget(h.m)
		gotJobs, err := h.m.fetchCIAttemptJobs(t.Context(), Project{Name: h.project}, 100, 1, budget)
		if err != nil {
			t.Fatalf("fetch attempt jobs: %v", err)
		}
		if len(gotJobs) != 150 || gotJobs[0].Name != "job-000" || gotJobs[149].Name != "job-149" {
			t.Errorf("jobs = len %d first %q last %q", len(gotJobs), gotJobs[0].Name, gotJobs[len(gotJobs)-1].Name)
		}
		if budget.jobs != 2 {
			t.Errorf("job requests = %d, want 2", budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if len(requests) != 2 {
			t.Fatalf("requests = %v, want 2 pages", requests)
		}
		for i, req := range requests {
			if !strings.HasPrefix(req, "/repos/example/app/actions/runs/100/attempts/1/jobs?") {
				t.Errorf("request %d = %q, want attempt 1 jobs path", i, req)
			}
			if !strings.Contains(req, "per_page=100") || !strings.Contains(req, fmt.Sprintf("page=%d", i+1)) {
				t.Errorf("request %d = %q, want per_page=100 page=%d", i, req, i+1)
			}
			if strings.Contains(req, "filter=") {
				t.Errorf("request %d = %q, must not use filter=latest", i, req)
			}
		}
	})

	t.Run("attempt and job fetch errors propagate with no result", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		oldCreated := since.Add(-48 * time.Hour)

		t.Run("attempt error", func(t *testing.T) {
			t.Parallel()
			h := newCIHistoryHarness(t, baseline, since)
			h.setRun(ciFakeRun(200, "test", "main", "c200", "completed", "success", 2,
				oldCreated, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, 200)))
			h.gh.SetRunAttempt(h.project, 200, 1,
				ciFakeRun(200, "test", "main", "c200", "completed", "success", 1,
					oldCreated, oldCreated.Add(time.Minute), oldCreated.Add(2*time.Minute), ciRunURL(h.project, 200)))
			h.gh.Inject(fakegithub.Fault{
				Endpoint: "GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}",
				Status:   500,
			})
			in := ciHistoryRoundInput(t, h.m, h.id)
			in.startedAt = h.clock.Now()
			budget := newCIFetchBudget(h.m)
			result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
			if err == nil {
				t.Fatal("step 2 error = nil, want attempt fetch failure")
			}
			ciRequireReadError(t, err)
			if len(result.Runs) != 0 || len(result.Attempts) != 0 || len(result.Tracked) != 0 {
				t.Errorf("result = %+v, want zero on failure", result)
			}
			if budget.list != 1 || budget.attempt != 1 || budget.jobs != 0 {
				t.Errorf("budget = list %d attempt %d jobs %d, want 1 1 0", budget.list, budget.attempt, budget.jobs)
			}
			if count := ciHistoryAttemptCount(t, h.m, h.id); count != 0 {
				t.Errorf("attempt count = %d, want 0", count)
			}
		})

		t.Run("job error", func(t *testing.T) {
			t.Parallel()
			h := newCIHistoryHarness(t, baseline, since)
			h.setRun(ciFakeRun(201, "test", "main", "c201", "completed", "failure", 1,
				oldCreated, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, 201),
				ciFakeJob("build", "completed", "failure", baseline.Add(2*time.Hour))))
			h.gh.Inject(fakegithub.Fault{
				Endpoint: "GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs",
				Status:   500,
			})
			in := ciHistoryRoundInput(t, h.m, h.id)
			in.startedAt = h.clock.Now()
			budget := newCIFetchBudget(h.m)
			result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
			if err == nil {
				t.Fatal("step 2 error = nil, want job fetch failure")
			}
			ciRequireReadError(t, err)
			if len(result.Attempts) != 0 || len(result.Tracked) != 0 {
				t.Errorf("result = %+v, want zero on failure", result)
			}
			if budget.list != 1 || budget.attempt != 0 || budget.jobs != 1 {
				t.Errorf("budget = list %d attempt %d jobs %d, want 1 0 1", budget.list, budget.attempt, budget.jobs)
			}
			if count := ciHistoryAttemptCount(t, h.m, h.id); count != 0 {
				t.Errorf("attempt count = %d, want 0", count)
			}
		})
	})
}

func TestCIHistoryBudget(t *testing.T) {
	t.Parallel()

	t.Run("already timed out makes no requests", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 1, Commit: "c1", CreatedAt: created})
		h.setRun(ciFakeRun(1, "test", "main", "c1", "completed", "success", 1,
			created, baseline.Add(-time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, 1)))
		in := ciHistoryRoundInput(t, h.m, h.id)
		budget := newCIFetchBudget(h.m)
		budget.startedAt = budget.startedAt.Add(-61 * time.Second)
		step2, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		if !step2.SnapshotSkipped || len(step2.Runs) != 0 || len(step2.Attempts) != 0 || len(step2.Tracked) != 0 {
			t.Errorf("step 2 result = %+v, want empty skipped snapshot", step2)
		}
		step3, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if len(step3.Attempts) != 0 || len(step3.LastRead) != 0 || len(step3.Removed) != 0 {
			t.Errorf("step 3 result = %+v, want empty", step3)
		}
		if requests := h.gh.Requests(); len(requests) != 0 {
			t.Errorf("requests = %v, want none", ciHistoryRequestDescriptions(h))
		}
		if budget.list != 0 || budget.attempt != 0 || budget.jobs != 0 {
			t.Errorf("budget = list %d attempt %d jobs %d, want all zero", budget.list, budget.attempt, budget.jobs)
		}
		if ids := ciHistoryTrackedIDs(t, h.m, h.id); !slices.Equal(ids, []int64{1}) {
			t.Errorf("tracked = %v, want run 1 unchanged", ids)
		}
	})

	t.Run("step 3 finishes started run across 60 seconds", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		created := baseline.Add(-time.Hour)
		seedCITracked(t, h.m, h.id,
			ciTrackedRow{Run: 1, Commit: "c1", CreatedAt: created},
			ciTrackedRow{Run: 2, Commit: "c2", CreatedAt: created},
			ciTrackedRow{Run: 3, Commit: "c3", CreatedAt: created},
		)
		for run := int64(1); run <= 3; run++ {
			h.setRun(ciFakeRun(run, "test", "main", fmt.Sprintf("c%d", run), "completed", "failure", 1,
				created, baseline.Add(-time.Minute), baseline.Add(time.Minute), ciRunURL(h.project, run),
				ciFakeJob("build", "completed", "failure", baseline.Add(time.Minute))))
		}
		var once sync.Once
		budget, advance := newCIHistoryClockBudget(h.clock.Now())
		h.gh.KillAt("GET /repos/{owner}/{repo}/actions/runs/{run_id}", fakegithub.HookBefore, func() {
			once.Do(func() { advance(61 * time.Second) })
		})

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		result, err := h.m.fetchCIHistoryStep3(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if !budget.timedOut() {
			t.Fatalf("budget elapsed = %v, want timed out", budget.elapsed())
		}
		if !slices.Equal(result.Removed, []int64{1}) || len(result.Attempts) != 1 {
			t.Errorf("result = %+v, want only run 1 finished", result)
		}
		if result.Attempts[0].Attempt.Run != 1 || !result.Attempts[0].Result ||
			!slices.Equal(result.Attempts[0].Attempt.FailedJobs, []string{"build"}) {
			t.Errorf("attempts = %+v, want run 1 failed result", result.Attempts)
		}
		if budget.list != 0 || budget.attempt != 1 || budget.jobs != 1 {
			t.Errorf("budget = list %d attempt %d jobs %d, want 0 1 1", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if !ciHistoryHasRequest(requests, "/repos/example/app/actions/runs/1") ||
			!ciHistoryHasRequest(requests, "/repos/example/app/actions/runs/1/attempts/1/jobs?page=1&per_page=100") {
			t.Errorf("requests = %v, want run 1 single run and jobs", requests)
		}
		if ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/2") ||
			ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/3") {
			t.Errorf("requests = %v, must not start run 2 or 3 after timeout", requests)
		}
		applyCIHistoryStep3(t, h.m, h.id, result)
		if ids := ciHistoryTrackedIDs(t, h.m, h.id); len(ids) != 2 {
			t.Errorf("tracked = %v, want runs 2 and 3", ids)
		}
	})

	t.Run("step 2 stops starting further runs after 60 seconds", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		created := since.Add(-48 * time.Hour)
		h := newCIHistoryHarness(t, baseline, since)
		for run := int64(10); run <= 11; run++ {
			h.setRun(ciFakeRun(run, "test", "main", fmt.Sprintf("c%d", run), "completed", "failure", 2,
				created, baseline.Add(time.Hour), baseline.Add(2*time.Hour), ciRunURL(h.project, run),
				ciFakeJob("build", "completed", "failure", baseline.Add(2*time.Hour))))
			h.gh.SetRunAttempt(h.project, run, 1,
				ciFakeRun(run, "test", "main", fmt.Sprintf("c%d", run), "completed", "success", 1,
					created, created.Add(time.Minute), created.Add(2*time.Minute), ciRunURL(h.project, run)))
		}
		var once sync.Once
		budget, advance := newCIHistoryClockBudget(h.clock.Now())
		h.gh.KillAt("GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}", fakegithub.HookBefore, func() {
			once.Do(func() { advance(61 * time.Second) })
		})

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		result, err := h.m.fetchCIHistoryStep2(t.Context(), in, inspectCIBaseline(in.Positions), budget)
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		if !budget.timedOut() {
			t.Fatalf("budget elapsed = %v, want timed out", budget.elapsed())
		}
		if len(result.Attempts) != 2 {
			t.Fatalf("attempts = %+v, want only run 10 attempts", result.Attempts)
		}
		for _, outcome := range result.Attempts {
			if outcome.Attempt.Run != 10 {
				t.Errorf("attempt = %+v, want only run 10", outcome.Attempt)
			}
		}
		if budget.list != 1 || budget.attempt != 1 || budget.jobs != 1 {
			t.Errorf("budget = list %d attempt %d jobs %d, want 1 1 1", budget.list, budget.attempt, budget.jobs)
		}
		requests := ciHistoryRequestDescriptions(h)
		if ciHistoryHasPrefix(requests, "/repos/example/app/actions/runs/11") {
			t.Errorf("requests = %v, must not start run 11 after timeout", requests)
		}
		applyCIHistoryStep2(t, h.m, h.id, result)
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 2 {
			t.Errorf("attempt count = %d, want 2 for run 10", count)
		}
	})

	t.Run("CI budget starts at CI part entry", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := baseline.Add(-100 * time.Second)
		h := newCIHistoryHarness(t, baseline, since)
		created := since.Add(time.Second)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1,
			created, created.Add(time.Second), created.Add(2*time.Second), ciRunURL(h.project, 10)))
		delay := part{
			source: SourceGitHub,
			name:   "issues",
			read: func(context.Context, roundInput) (apply, error) {
				h.clock.Advance(61 * time.Second)
				return nil, nil
			},
		}
		in := ciHistoryRoundInput(t, h.m, h.id)
		result := h.m.runSourceRound(t.Context(), h.id, in, SourceGitHub,
			[]part{delay, ciPartOf(t, h.m)}, roundOptions{}, slog.Default())
		if result.err != nil || result.failed {
			t.Fatalf("source round = %+v, want success", result)
		}
		if h.clock.Now().Before(baseline.Add(61 * time.Second)) {
			t.Fatalf("clock = %v, want advanced past 60s before CI", h.clock.Now())
		}
		if attempts := ciFoldStoredAttempts(t, h.m, h.id, "c1"); len(attempts) != 1 {
			t.Errorf("attempts = %+v, want one read with a fresh CI budget", attempts)
		}
		requests := h.gh.Requests()
		if len(requests) == 0 {
			t.Error("CI part made no requests after the preceding part exceeded 60 seconds")
		}
		sawList := false
		for _, request := range requests {
			if request.Path == "/repos/example/app/actions/runs" {
				sawList = true
			}
		}
		if !sawList {
			t.Errorf("requests = %v, want CI run list", ciHistoryRequestDescriptions(h))
		}
		ciAssertChanges(t, h.m, nil)
	})

	t.Run("round input receives source started time", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(testSnapshotStart)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone")
		gotStarted := make(chan time.Time, 1)
		m.register(part{
			source: SourceRemote,
			name:   "capture",
			read: func(ctx context.Context, in roundInput) (apply, error) {
				gotStarted <- in.startedAt
				return nil, nil
			},
		})
		in := ciHistoryRoundInput(t, m, id)
		result := m.runSourceRound(t.Context(), id, in, SourceRemote, m.parts, roundOptions{}, slog.Default())
		if result.err != nil {
			t.Fatalf("runSourceRound: %v", result.err)
		}
		select {
		case started := <-gotStarted:
			if !started.Equal(clk.Now()) || started.IsZero() {
				t.Errorf("part startedAt = %v, want %v", started, clk.Now())
			}
		default:
			t.Fatal("part did not record startedAt")
		}
	})
}

func TestCIHistoryTrackedInsertIdempotent(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	first := ciTrackedRow{
		Run: 10, Commit: "c-first", CreatedAt: ciAt(1), TrackedAt: ciAt(2), LastReadAt: ciAt(3),
	}
	second := ciTrackedRow{
		Run: 10, Commit: "c-second", CreatedAt: ciAt(4), TrackedAt: ciAt(5), LastReadAt: ciAt(6),
	}
	snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
		if err := w.InsertCITracked(first); err != nil {
			return err
		}
		return w.InsertCITracked(second)
	})
	var rows []ciTrackedRow
	ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
		loaded, err := loadCITracked(tx, h.id)
		rows = loaded
		return err
	})
	if len(rows) != 1 {
		t.Fatalf("tracked rows = %+v, want one row", rows)
	}
	got := rows[0]
	if got.Run != first.Run || got.Commit != first.Commit || !got.CreatedAt.Equal(first.CreatedAt) ||
		!got.TrackedAt.Equal(first.TrackedAt) || !got.LastReadAt.Equal(first.LastReadAt) {
		t.Errorf("tracked row = %+v, want first insert preserved %+v", got, first)
	}
}
