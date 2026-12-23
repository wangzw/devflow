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

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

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
		}
		if !slices.Equal(filesAfter, wantFiles) {
			t.Errorf("migration files = %v, want %v", filesAfter, wantFiles)
		}
		for _, table := range []string{"external_ci_attempts", "external_ci_tracked", "external_ci_carried"} {
			if !db.Migrator().HasTable(table) {
				t.Errorf("table %q was not created by the upgrade", table)
			}
			var count int
			if err := db.Raw("SELECT count(*) FROM " + table).Scan(&count).Error; err != nil {
				t.Fatalf("count rows in %s after upgrade: %v", table, err)
			}
			if count != 0 {
				t.Errorf("%s rows after upgrade = %d, want 0", table, count)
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
