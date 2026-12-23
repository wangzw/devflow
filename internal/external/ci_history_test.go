package external

import (
	"database/sql"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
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
		if err := m.db.Exec(
			`INSERT INTO external_positions
				(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, string(SourceGitHub), timeText(t1), 2, timeText(t2), oldKeys, "tip",
			`{"commit":"c1"}`, timeText(t2),
		).Error; err != nil {
			t.Fatalf("insert github position: %v", err)
		}
		at := t2.Add(456 * time.Millisecond)
		if err := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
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
		info, err := db.Raw(fmt.Sprintf(`PRAGMA index_info('%s')`, index.name)).Rows()
		if err != nil {
			t.Fatalf("index_info(%s): %v", index.name, err)
		}
		var columns []string
		for info.Next() {
			var (
				seqno, cid int
				column     string
			)
			if err := info.Scan(&seqno, &cid, &column); err != nil {
				_ = info.Close()
				t.Fatalf("scan index_info(%s): %v", index.name, err)
			}
			columns = append(columns, column)
		}
		if err := info.Err(); err != nil {
			_ = info.Close()
			t.Fatalf("read index_info(%s): %v", index.name, err)
		}
		_ = info.Close()
		indexes[index.name] = ciHistoryIndex{Columns: columns, Unique: index.unique}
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
			if got := readCIHistoryColumns(t, m.db, table); !reflect.DeepEqual(got, wantColumns[table]) {
				t.Errorf("%s columns = %+v, want %+v", table, got, wantColumns[table])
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
			for _, column := range wantColumns[table] {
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
		if err := firstDB.Raw(`SELECT count(*) FROM external_positions`).Scan(&beforePositionRows).Error; err != nil {
			t.Fatalf("count before positions: %v", err)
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
		if err := db.Raw(`SELECT count(*) FROM external_ci_attempts`).Scan(&attempts).Error; err != nil {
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
		if err := db.Raw(`SELECT count(*) FROM external_positions`).Scan(&afterPositionRows).Error; err != nil {
			t.Fatalf("count after positions: %v", err)
		}
		if afterPositionRows != beforePositionRows {
			t.Errorf("external_positions rows = %d, want %d", afterPositionRows, beforePositionRows)
		}
		if row, err := loadPositionRow(db, projectC, string(SourceGitHub)); err != nil {
			t.Fatalf("load project C positions: %v", err)
		} else if row.exists {
			t.Error("upgrade created a position row for a project without one")
		}
		var subject string
		if err := db.Raw(`SELECT subject FROM external_target_commits WHERE project_id = ? AND "commit" = 'c-open'`, projectA).Scan(&subject).Error; err != nil {
			t.Fatalf("read target commit after upgrade: %v", err)
		}
		if subject != "subject" {
			t.Errorf("target commit subject = %q, want subject", subject)
		}

		body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/0006_external_ci_upgrade_seed.sql")
		if err != nil {
			t.Fatalf("read 0006 migration: %v", err)
		}
		if err := db.Exec(string(body)).Error; err != nil {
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
		if err := m.db.Exec(string(body)).Error; err != nil {
			t.Fatalf("re-apply 0006 migration SQL on empty database: %v", err)
		}
	})
}
