package external

import (
	"errors"
	"fmt"
	"io/fs"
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

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var testSnapshotStart = time.Date(2026, 3, 4, 5, 6, 7, 123456789, time.UTC)

func snapshotWrite(t testing.TB, m *module, id ProjectID, fn func(*snapshotWriter) error) {
	t.Helper()
	if err := m.commitPart(t.Context(), id, fn, nil); err != nil {
		t.Fatalf("snapshot write: %v", err)
	}
}

func snapshotFaultModule(fault *dbtest.WriteFault) core.Module {
	return core.Module{
		Name:      "test-snapshot-write-fault",
		Resources: []any{fault.Plugin()},
	}
}

func assertSnapshotNoWrite(t *testing.T, fault *dbtest.WriteFault, name string, fn func() error) {
	t.Helper()
	fault.Arm(1)
	err := fn()
	fired := fault.Fired()
	fault.Arm(0)
	if fired {
		t.Errorf("%s: a write statement ran (error: %v)", name, err)
		return
	}
	if err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

func assertSnapshotOneWrite(t *testing.T, fault *dbtest.WriteFault, name string, fn func() error) {
	t.Helper()
	fault.Arm(1)
	err := fn()
	fired := fault.Fired()
	fault.Arm(0)
	if !fired || !errors.Is(err, dbtest.ErrInjected) {
		t.Errorf("%s: first write did not fire (fired=%v, error=%v)", name, fired, err)
		return
	}
	fault.Arm(2)
	err = fn()
	fired = fault.Fired()
	fault.Arm(0)
	if fired {
		t.Errorf("%s: more than one write statement ran (error: %v)", name, err)
		return
	}
	if err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

var snapshotTables = []string{
	"external_issues",
	"external_branches",
	"external_worktrees",
	"external_pull_requests",
	"external_target_commits",
	"external_target_ci",
	"external_issue_comments",
	"external_ci_attempts",
	"external_ci_tracked",
	"external_ci_carried",
	"external_outages",
	"external_changes",
	"external_positions",
}

// TestSnapshotMigrations checks that the migration creates all thirteen tables
// with their foreign keys, per-project uniqueness and non-reused change sequence.
func TestSnapshotMigrations(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	for _, table := range snapshotTables {
		if !m.db.Migrator().HasTable(table) {
			t.Errorf("table %q was not created", table)
		}
	}
	id := addProject(t, m, Project{
		Name:         "example/app",
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: testSnapshotStart,
	}, "/clone")

	if err := m.db.Exec(
		`INSERT INTO external_issues (project_id, number, title, is_open, state_labels)
		 VALUES (?, ?, ?, 1, '[]')`, ProjectID(9999), 1, "orphan",
	).Error; err == nil {
		t.Error("inserting a child row for a missing project succeeded")
	}
	if err := m.db.Exec(
		`INSERT INTO external_issues (project_id, number, title, is_open, state_labels)
		 VALUES (?, ?, ?, 1, '[]')`, id, 1, "first",
	).Error; err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	if err := m.db.Exec(
		`INSERT INTO external_issues (project_id, number, title, is_open, state_labels)
		 VALUES (?, ?, ?, 1, '[]')`, id, 1, "duplicate",
	).Error; err == nil {
		t.Error("inserting a duplicate issue number for the same project succeeded")
	}
	if err := m.db.Exec(
		`INSERT INTO external_positions (project_id, source) VALUES (?, ?)`, id, string(SourceGitHub),
	).Error; err != nil {
		t.Fatalf("insert position: %v", err)
	}
	if err := m.db.Exec(
		`INSERT INTO external_positions (project_id, source) VALUES (?, ?)`, id, string(SourceGitHub),
	).Error; err == nil {
		t.Error("inserting a duplicate project and source position succeeded")
	}

	if err := m.db.Exec(
		`INSERT INTO external_changes (project_id, kind, at, data) VALUES (?, 'target-moved', ?, '{}')`,
		id, timeText(testSnapshotStart),
	).Error; err != nil {
		t.Fatalf("insert first change: %v", err)
	}
	var first int64
	if err := m.db.Raw(`SELECT seq FROM external_changes`).Scan(&first).Error; err != nil {
		t.Fatalf("read first seq: %v", err)
	}
	if err := m.db.Exec(`DELETE FROM external_changes`).Error; err != nil {
		t.Fatalf("delete changes: %v", err)
	}
	if err := m.db.Exec(
		`INSERT INTO external_changes (project_id, kind, at, data) VALUES (?, 'target-moved', ?, '{}')`,
		id, timeText(testSnapshotStart),
	).Error; err != nil {
		t.Fatalf("insert second change: %v", err)
	}
	var second int64
	if err := m.db.Raw(`SELECT seq FROM external_changes`).Scan(&second).Error; err != nil {
		t.Fatalf("read second seq: %v", err)
	}
	if second <= first {
		t.Errorf("change sequence after deletion = %d, want greater than %d", second, first)
	}
}

type fixedTempDirTB struct {
	testing.TB
	dir      string
	mu       sync.Mutex
	cleanups []func()
}

func (b *fixedTempDirTB) TempDir() string {
	return b.dir
}

func (b *fixedTempDirTB) Cleanup(fn func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleanups = append(b.cleanups, fn)
}

func (b *fixedTempDirTB) runCleanups() {
	b.mu.Lock()
	cleanups := b.cleanups
	b.cleanups = nil
	b.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

// TestSnapshotMigrationUpgrade checks that upgrading a database created with
// only the registration migration keeps its rows and creates the new tables.
func TestSnapshotMigrationUpgrade(t *testing.T) {
	t.Parallel()

	body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/0001_projects.sql")
	if err != nil {
		t.Fatalf("read 0001 migration: %v", err)
	}
	oldModule := core.Module{
		Name: ModuleName,
		Resources: []any{speeddb.Migrations{FS: fstest.MapFS{
			"sqlite/0001_projects.sql": &fstest.MapFile{Data: body},
		}}},
	}
	dir := t.TempDir()
	first := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(first.runCleanups)
	firstDB := dbtest.Open(first, oldModule)
	if err := firstDB.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		42, "example/old", "main", "base", "/clone", testSnapshotStart,
	).Error; err != nil {
		t.Fatalf("insert old project: %v", err)
	}
	first.runCleanups()

	second := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(second.runCleanups)
	db := dbtest.Open(second, Module(Options{}))
	var name, target string
	if err := db.Raw(`SELECT name, target FROM projects WHERE repo_id = ?`, 42).Row().Scan(&name, &target); err != nil {
		t.Fatalf("read upgraded project: %v", err)
	}
	if name != "example/old" || target != "main" {
		t.Errorf("upgraded project = %q/%q, want example/old/main", name, target)
	}
	var files []string
	if err := db.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&files).Error; err != nil {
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
	if !slices.Equal(files, wantFiles) {
		t.Errorf("migration files = %v, want %v", files, wantFiles)
	}
	for _, table := range snapshotTables {
		if !db.Migrator().HasTable(table) {
			t.Errorf("table %q was not created by the upgrade", table)
		}
	}
	if err := db.Exec(
		`INSERT INTO external_changes (project_id, kind, at, data)
		 VALUES ((SELECT id FROM projects WHERE repo_id = ?), 'target-moved', ?, '{}')`,
		42, timeText(testSnapshotStart),
	).Error; err != nil {
		t.Errorf("write into an upgraded table: %v", err)
	}
}

func tableIndexColumns(t *testing.T, db *gorm.DB, table string) map[string][]string {
	t.Helper()

	rows, err := db.Raw(fmt.Sprintf(`PRAGMA index_list('%s')`, table)).Rows()
	if err != nil {
		t.Fatalf("index_list(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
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
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read index_list(%s): %v", table, err)
	}

	indexes := make(map[string][]string, len(names))
	for _, name := range names {
		indexes[name] = func() []string {
			info, err := db.Raw(fmt.Sprintf(`PRAGMA index_info('%s')`, name)).Rows()
			if err != nil {
				t.Fatalf("index_info(%s): %v", name, err)
			}
			defer func() { _ = info.Close() }()
			var columns []string
			for info.Next() {
				var (
					seqno  int
					cid    int
					column string
				)
				if err := info.Scan(&seqno, &cid, &column); err != nil {
					t.Fatalf("scan index_info(%s): %v", name, err)
				}
				columns = append(columns, column)
			}
			if err := info.Err(); err != nil {
				t.Fatalf("read index_info(%s): %v", name, err)
			}
			return columns
		}()
	}
	return indexes
}

func assertExternalIssueCommentsForeignKey(t *testing.T, db *gorm.DB) {
	t.Helper()

	rows, err := db.Raw(`PRAGMA foreign_key_list('external_issue_comments')`).Rows()
	if err != nil {
		t.Fatalf("foreign_key_list(external_issue_comments): %v", err)
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var (
			id       int
			seq      int
			table    string
			from     string
			to       string
			onUpdate string
			onDelete string
			match    string
		)
		if err := rows.Scan(&id, &seq, &table, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			t.Fatalf("scan foreign_key_list: %v", err)
		}
		if table == "projects" && from == "project_id" && to == "id" && strings.EqualFold(onDelete, "CASCADE") {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read foreign_key_list: %v", err)
	}
	if !found {
		t.Error("external_issue_comments has no project_id foreign key to projects (id) ON DELETE CASCADE")
	}
}

type issueCommentRow struct {
	ProjectID ProjectID
	CommentID int64
	Issue     int64
	CreatedAt string
	Seq       int64
}

func readIssueCommentRows(t *testing.T, db *gorm.DB) []issueCommentRow {
	t.Helper()

	rows, err := db.Raw(
		`SELECT project_id, comment_id, issue, COALESCE(created_at, ''), seq
		 FROM external_issue_comments ORDER BY project_id, comment_id`,
	).Rows()
	if err != nil {
		t.Fatalf("read external_issue_comments: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []issueCommentRow
	for rows.Next() {
		var row issueCommentRow
		if err := rows.Scan(&row.ProjectID, &row.CommentID, &row.Issue, &row.CreatedAt, &row.Seq); err != nil {
			t.Fatalf("scan external_issue_comments: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read external_issue_comments rows: %v", err)
	}
	return out
}

type storedChangeRow struct {
	Seq       int64
	ProjectID ProjectID
	Kind      string
	At        string
	Data      string
}

func readStoredChangeRows(t *testing.T, db *gorm.DB) []storedChangeRow {
	t.Helper()

	rows, err := db.Raw(
		`SELECT seq, project_id, kind, COALESCE(at, ''), data FROM external_changes ORDER BY seq`,
	).Rows()
	if err != nil {
		t.Fatalf("read external_changes: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []storedChangeRow
	for rows.Next() {
		var row storedChangeRow
		if err := rows.Scan(&row.Seq, &row.ProjectID, &row.Kind, &row.At, &row.Data); err != nil {
			t.Fatalf("scan external_changes: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read external_changes rows: %v", err)
	}
	return out
}

// TestExternalIssueCommentsMigration checks the external_issue_comments table,
// its constraints and cascade, the backfill and position key cleanup on
// upgrade, migration idempotency and skipping recorded migrations.
func TestExternalIssueCommentsMigration(t *testing.T) {
	t.Parallel()

	t.Run("schema and constraints", func(t *testing.T) {
		t.Parallel()

		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		wantColumns := []string{"project_id", "comment_id", "issue", "created_at", "seq"}
		if got := testTableColumns(t, m.db, "external_issue_comments"); !slices.Equal(got, wantColumns) {
			t.Errorf("external_issue_comments columns = %v, want %v", got, wantColumns)
		}
		wantPK := []string{"project_id", "comment_id"}
		if got := testTablePrimaryKey(t, m.db, "external_issue_comments"); !slices.Equal(got, wantPK) {
			t.Errorf("external_issue_comments primary key = %v, want %v", got, wantPK)
		}
		assertExternalIssueCommentsForeignKey(t, m.db)

		indexes := tableIndexColumns(t, m.db, "external_issue_comments")
		foundIssueIndex := false
		for _, columns := range indexes {
			if slices.Equal(columns, []string{"project_id", "issue", "seq"}) {
				foundIssueIndex = true
				break
			}
		}
		if !foundIssueIndex {
			t.Errorf("external_issue_comments indexes = %v, want (project_id, issue, seq)", indexes)
		}

		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone")
		other := addProject(t, m, Project{
			Name: "example/other", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone-other")
		insert := func(project ProjectID, commentID, issue int64, seq int64) error {
			return m.db.Exec(
				`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
				 VALUES (?, ?, ?, ?, ?)`,
				project, commentID, issue, timeText(testSnapshotStart), seq,
			).Error
		}
		if err := insert(id, 100, 7, 1); err != nil {
			t.Fatalf("insert comment: %v", err)
		}
		if err := insert(id, 100, 8, 2); err == nil {
			t.Error("inserting a duplicate (project_id, comment_id) succeeded")
		}
		if err := insert(other, 100, 3, 3); err != nil {
			t.Errorf("inserting the same comment_id in another project failed: %v", err)
		}
		if err := insert(ProjectID(9999), 101, 7, 4); err == nil {
			t.Error("inserting a comment for a missing project succeeded")
		}

		if err := m.db.Exec(`DELETE FROM projects WHERE id = ?`, id).Error; err != nil {
			t.Fatalf("delete project: %v", err)
		}
		var deletedCount, otherCount int
		if err := m.db.Raw(`SELECT count(*) FROM external_issue_comments WHERE project_id = ?`, id).Scan(&deletedCount).Error; err != nil {
			t.Fatalf("count deleted project comments: %v", err)
		}
		if err := m.db.Raw(`SELECT count(*) FROM external_issue_comments WHERE project_id = ?`, other).Scan(&otherCount).Error; err != nil {
			t.Fatalf("count other project comments: %v", err)
		}
		if deletedCount != 0 || otherCount != 1 {
			t.Errorf("comments after project delete = %d/%d, want 0/1", deletedCount, otherCount)
		}
	})

	t.Run("upgrade", func(t *testing.T) {
		t.Parallel()

		files := fstest.MapFS{}
		for _, name := range []string{"0001_projects.sql", "0002_observation.sql", "0003_issue_metadata.sql"} {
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
		var projectA, projectB ProjectID
		if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 42).Scan(&projectA).Error; err != nil {
			t.Fatalf("read project A id: %v", err)
		}
		if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 43).Scan(&projectB).Error; err != nil {
			t.Fatalf("read project B id: %v", err)
		}

		exec(firstDB, `INSERT INTO external_issues (project_id, number, title, is_open, state_labels) VALUES (?, 7, 'old issue', 1, '[]')`, projectA)
		exec(firstDB, `INSERT INTO external_target_commits (project_id, "commit", position, subject, author, seen_at) VALUES (?, 'c1', 1, 'subject', 'author', ?)`, projectA, timeText(testSnapshotStart))
		exec(firstDB, `INSERT INTO external_target_ci (project_id, "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at)
			VALUES (?, 'c1', 1, 0, 10, ?, NULL, 'none', '[]', 'https://example.test/run/10', ?)`,
			projectA, timeText(testSnapshotStart), timeText(testSnapshotStart))

		githubPositions := `{"comments.since":"2026-03-01T00:00:00Z","comments.processed":"{\"101\":\"2026-03-01T00:00:00Z\"}","issues.since":"2026-02-01T00:00:00Z","pulls.since":"2026-02-02T00:00:00Z","ci.since":"2026-02-03T00:00:00Z","ci.baseline":"2026-02-04T00:00:00Z","ci.window":"2026-02-05T00:00:00Z","ci.recheck":"pending","ci.judged":"-"}`
		remotePositions := `{"remote.since":"r","comments.since":"2026-01-01T00:00:00Z"}`
		clonePositions := `{"comments.processed":"{}","clone.since":"l"}`
		exec(firstDB, `INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectA, string(SourceGitHub), timeText(testSnapshotStart), 2, timeText(testSnapshotStart.Add(time.Hour)),
			githubPositions, "tip-a", `{"commit":"c1"}`, timeText(testSnapshotStart.Add(time.Hour)))
		exec(firstDB, `INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			VALUES (?, ?, ?, 0, NULL, ?, '', NULL, NULL)`,
			projectA, string(SourceRemote), timeText(testSnapshotStart), remotePositions)
		exec(firstDB, `INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			VALUES (?, ?, NULL, 0, NULL, ?, '', NULL, NULL)`,
			projectA, string(SourceClone), clonePositions)
		exec(firstDB, `INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
			VALUES (?, ?, NULL, 0, NULL, ?, '', NULL, NULL)`,
			projectB, string(SourceGitHub), "not json")

		t1 := testSnapshotStart
		t2 := t1.Add(time.Hour)
		t3 := t2.Add(time.Hour)
		t4 := t3.Add(time.Hour)
		t5 := t4.Add(time.Hour)
		t6 := t5.Add(time.Hour)
		t7 := t6.Add(time.Hour)
		t8 := t7.Add(time.Hour)
		t9 := t8.Add(time.Hour)
		t10 := t9.Add(time.Hour)
		t11 := t10.Add(time.Hour)
		insertChange := func(seq int64, project ProjectID, kind string, at time.Time, data string) {
			exec(firstDB, `INSERT INTO external_changes (seq, project_id, kind, at, data) VALUES (?, ?, ?, ?, ?)`,
				seq, project, kind, timeText(at), data)
		}
		const (
			comment101Original = `{"issue":7,"comment_id":101,"author":"u","body":"original","url":"https://github.com/example/old/issues/7#issuecomment-101"}`
			comment101Edited   = `{"issue":7,"comment_id":101,"author":"u","body":"edited","url":"https://github.com/example/old/issues/7#issuecomment-101"}`
			comment102         = `{"issue":8,"comment_id":102,"author":"u","body":"two","url":"https://github.com/example/old/issues/8#issuecomment-102"}`
			commentB           = `{"issue":3,"comment_id":101,"author":"u","body":"other","url":"https://github.com/example/other/issues/3#issuecomment-101"}`
			comment105         = `{"issue":10,"comment_id":105,"author":"u","body":"five","url":"https://github.com/example/old/issues/10#issuecomment-105"}`
		)
		insertChange(100, projectA, ChangeIssueComment, t2, comment101Edited)
		insertChange(90, projectA, ChangeIssueComment, t1, comment101Original)
		insertChange(91, projectA, ChangeIssueComment, t3, comment102)
		insertChange(92, projectA, ChangeIssueComment, t4, "{invalid")
		insertChange(93, projectA, ChangeIssueComment, t5, `{"issue":9}`)
		insertChange(94, projectA, ChangeIssueComment, t6, `{"comment_id":103}`)
		insertChange(95, projectA, ChangeIssueComment, t7, `{"issue":9,"comment_id":null}`)
		insertChange(96, projectA, ChangeIssueComment, t8, `{"issue":9,"comment_id":"104"}`)
		insertChange(97, projectA, ChangeTargetMoved, t9, `{"issue":1,"comment_id":999}`)
		insertChange(98, projectB, ChangeIssueComment, t10, commentB)
		insertChange(99, projectA, ChangeIssueComment, t11, comment105)

		beforeChanges := readStoredChangeRows(t, firstDB)
		beforeGithub, err := loadPositionRow(firstDB, projectA, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load before github positions: %v", err)
		}
		beforeRemote, err := loadPositionRow(firstDB, projectA, string(SourceRemote))
		if err != nil {
			t.Fatalf("load before remote positions: %v", err)
		}
		beforeClone, err := loadPositionRow(firstDB, projectA, string(SourceClone))
		if err != nil {
			t.Fatalf("load before clone positions: %v", err)
		}
		beforeBad, err := loadPositionRow(firstDB, projectB, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load before bad positions: %v", err)
		}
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

		wantComments := []issueCommentRow{
			{ProjectID: projectA, CommentID: 101, Issue: 7, CreatedAt: timeText(t1), Seq: 90},
			{ProjectID: projectA, CommentID: 102, Issue: 8, CreatedAt: timeText(t3), Seq: 91},
			{ProjectID: projectA, CommentID: 105, Issue: 10, CreatedAt: timeText(t11), Seq: 99},
			{ProjectID: projectB, CommentID: 101, Issue: 3, CreatedAt: timeText(t10), Seq: 98},
		}
		if got := readIssueCommentRows(t, db); !reflect.DeepEqual(got, wantComments) {
			t.Errorf("backfilled comments = %+v, want %+v", got, wantComments)
		}

		afterGithub, err := loadPositionRow(db, projectA, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load after github positions: %v", err)
		}
		if afterGithub.readAt != beforeGithub.readAt || afterGithub.failures != beforeGithub.failures ||
			afterGithub.firstFailureAt != beforeGithub.firstFailureAt || afterGithub.targetHead != beforeGithub.targetHead ||
			afterGithub.ciFailing != beforeGithub.ciFailing || afterGithub.ciFailingSince != beforeGithub.ciFailingSince {
			t.Errorf("github position columns changed\nbefore: %+v\nafter:  %+v", beforeGithub, afterGithub)
		}
		githubKeys, err := decodePositions(afterGithub.positions)
		if err != nil {
			t.Fatalf("decode migrated github positions: %v", err)
		}
		wantGithubKeys := map[string]string{
			"comments.since": "2026-03-01T00:00:00Z",
			"issues.since":   "2026-02-01T00:00:00Z",
			"pulls.since":    "2026-02-02T00:00:00Z",
			"ci.since":       "2026-02-03T00:00:00Z",
			"ci.baseline":    "2026-02-04T00:00:00Z",
			"ci.window":      "2026-02-05T00:00:00Z",
			"ci.recheck":     "pending",
			"ci.judged":      "-",
		}
		if !reflect.DeepEqual(githubKeys, wantGithubKeys) {
			t.Errorf("github positions after upgrade = %v, want %v", githubKeys, wantGithubKeys)
		}

		afterRemote, err := loadPositionRow(db, projectA, string(SourceRemote))
		if err != nil {
			t.Fatalf("load after remote positions: %v", err)
		}
		if afterRemote.positions != beforeRemote.positions {
			t.Errorf("remote positions changed from %q to %q", beforeRemote.positions, afterRemote.positions)
		}

		afterClone, err := loadPositionRow(db, projectA, string(SourceClone))
		if err != nil {
			t.Fatalf("load after clone positions: %v", err)
		}
		if afterClone.positions == beforeClone.positions || afterClone.positions == "" {
			t.Errorf("clone positions were not cleaned: %q", afterClone.positions)
		}
		cloneKeys, err := decodePositions(afterClone.positions)
		if err != nil {
			t.Fatalf("decode migrated clone positions: %v", err)
		}
		if want := map[string]string{"clone.since": "l"}; !reflect.DeepEqual(cloneKeys, want) {
			t.Errorf("clone positions after upgrade = %v, want %v", cloneKeys, want)
		}

		afterBad, err := loadPositionRow(db, projectB, string(SourceGitHub))
		if err != nil {
			t.Fatalf("load after bad positions: %v", err)
		}
		if afterBad.positions != beforeBad.positions || afterBad.positions != "not json" {
			t.Errorf("invalid positions changed from %q to %q", beforeBad.positions, afterBad.positions)
		}

		var afterPositionRows int
		if err = db.Raw(`SELECT count(*) FROM external_positions`).Scan(&afterPositionRows).Error; err != nil {
			t.Fatalf("count after positions: %v", err)
		}
		if afterPositionRows != beforePositionRows {
			t.Errorf("external_positions rows = %d, want %d", afterPositionRows, beforePositionRows)
		}

		if got := readStoredChangeRows(t, db); !reflect.DeepEqual(got, beforeChanges) {
			t.Errorf("external_changes changed\nbefore: %+v\nafter:  %+v", beforeChanges, got)
		}
		var (
			title, issueType string
			createdIsNull    int
		)
		if err = db.Raw(
			`SELECT title, type, created_at IS NULL FROM external_issues WHERE project_id = ? AND number = 7`, projectA,
		).Row().Scan(&title, &issueType, &createdIsNull); err != nil {
			t.Fatalf("read upgraded issue: %v", err)
		}
		if title != "old issue" || issueType != "" || createdIsNull != 1 {
			t.Errorf("upgraded issue = %q/%q/%d, want old issue/empty/NULL", title, issueType, createdIsNull)
		}
		var subject string
		if err = db.Raw(
			`SELECT subject FROM external_target_commits WHERE project_id = ? AND "commit" = 'c1'`, projectA,
		).Row().Scan(&subject); err != nil {
			t.Fatalf("read upgraded target commit: %v", err)
		}
		if subject != "subject" {
			t.Errorf("target commit subject = %q, want subject", subject)
		}
		var (
			run, announced int64
			finishedIsNull int
		)
		if err = db.Raw(
			`SELECT "run", announced, finished_at IS NULL FROM external_target_ci WHERE project_id = ? AND "commit" = 'c1'`, projectA,
		).Row().Scan(&run, &announced, &finishedIsNull); err != nil {
			t.Fatalf("read upgraded target CI: %v", err)
		}
		if run != 10 || announced != 0 || finishedIsNull != 1 {
			t.Errorf("target CI = run %d announced %d finished null %d, want 10/0/1", run, announced, finishedIsNull)
		}

		body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/0004_external_issue_comments.sql")
		if err != nil {
			t.Fatalf("read 0004 migration: %v", err)
		}
		if err := db.Exec(string(body)).Error; err != nil {
			t.Fatalf("re-apply 0004 migration SQL: %v", err)
		}
		if got := readIssueCommentRows(t, db); !reflect.DeepEqual(got, wantComments) {
			t.Errorf("comments after re-applying SQL = %+v, want %+v", got, wantComments)
		}
		if got := readStoredChangeRows(t, db); !reflect.DeepEqual(got, beforeChanges) {
			t.Errorf("external_changes changed after re-applying SQL")
		}

		if err := db.Exec(
			`DELETE FROM external_issue_comments WHERE project_id = ? AND comment_id = ?`, projectA, 102,
		).Error; err != nil {
			t.Fatalf("delete migrated comment: %v", err)
		}
		second.runCleanups()

		third := &fixedTempDirTB{TB: t, dir: dir}
		t.Cleanup(third.runCleanups)
		db3 := dbtest.Open(third, Module(Options{Clock: testclock.New(testSnapshotStart)}))
		var filesThird []string
		if err := db3.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&filesThird).Error; err != nil {
			t.Fatalf("read migration records on third open: %v", err)
		}
		if !slices.Equal(filesThird, wantFiles) {
			t.Errorf("migration files on third open = %v, want %v", filesThird, wantFiles)
		}
		var recorded0004 int
		if err := db3.Raw(
			`SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?`,
			ModuleName, "0004_external_issue_comments.sql",
		).Scan(&recorded0004).Error; err != nil {
			t.Fatalf("count 0004 migration record: %v", err)
		}
		if recorded0004 != 1 {
			t.Errorf("0004 migration records = %d, want 1", recorded0004)
		}
		wantAfterDelete := []issueCommentRow{wantComments[0], wantComments[2], wantComments[3]}
		if got := readIssueCommentRows(t, db3); !reflect.DeepEqual(got, wantAfterDelete) {
			t.Errorf("comments after third open = %+v, want %+v", got, wantAfterDelete)
		}
	})
}

// TestSnapshotMigrationCommentHistoryUpgrade checks that upgrading an old
// database backfills a notified comment, removes comments.processed and reuses
// the backfilled row: editing the old comment emits nothing, IssueComments
// counts it, and a target branch change keeps the comment table and keys.
func TestSnapshotMigrationCommentHistoryUpgrade(t *testing.T) {
	t.Parallel()

	oldStart := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	oldCommentAt := oldStart.Add(time.Minute)
	oldSince := oldCommentAt
	startupAt := oldStart.Add(time.Hour)
	const (
		repoID     = 77
		project    = "example/old"
		oldIssue   = 7
		oldComment = 1
	)

	files := fstest.MapFS{}
	for _, name := range []string{"0001_projects.sql", "0002_observation.sql", "0003_issue_metadata.sql"} {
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
		repoID, project, "main", "base", "/clone-old", timeText(oldStart))
	var id ProjectID
	if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, repoID).Scan(&id).Error; err != nil {
		t.Fatalf("read project id: %v", err)
	}
	positions, err := encodePositions(map[string]string{
		commentsSinceKey:     oldSince.Format(time.RFC3339),
		"comments.processed": fmt.Sprintf(`{"%d":"%s"}`, oldComment, oldCommentAt.Format(time.RFC3339)),
	})
	if err != nil {
		t.Fatalf("encode old positions: %v", err)
	}
	exec(firstDB, `INSERT INTO external_positions (project_id, source, positions) VALUES (?, ?, ?)`,
		id, string(SourceGitHub), positions)
	commentData := fmt.Sprintf(
		`{"issue":%d,"comment_id":%d,"author":"commenter","body":"old comment","url":"https://github.com/%s/issues/%d#issuecomment-%d"}`,
		oldIssue, oldComment, project, oldIssue, oldComment,
	)
	exec(firstDB, `INSERT INTO external_changes (seq, project_id, kind, at, data) VALUES (?, ?, ?, ?, ?)`,
		1, id, ChangeIssueComment, timeText(oldCommentAt), commentData)
	first.runCleanups()

	clk := testclock.New(oldCommentAt)
	server := fakegithub.New(t, clk.Now)
	server.SetRepo(project, fakegithub.Repo{})
	server.SetIssue(project, fakegithub.Issue{Number: oldIssue, Title: "old issue", CreatedAt: oldStart, UpdatedAt: oldStart})
	server.AddComment(project, oldIssue, "old comment")
	clk.Reset(startupAt)
	opts := Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL(), GH: testdataGH(t)}
	second := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(second.runCleanups)
	db := dbtest.Open(second, Module(opts))
	m := newModule(opts, db)
	m.registerComments()
	p := commentPart(t, m)

	wantRows := []issueCommentRow{
		{ProjectID: id, CommentID: oldComment, Issue: oldIssue, CreatedAt: timeText(oldCommentAt), Seq: 1},
	}
	keys, err := readPositionKeys(db, id)
	if err != nil {
		t.Fatalf("readPositionKeys after migration: %v", err)
	}
	if got := keys[commentsSinceKey]; got != oldSince.Format(time.RFC3339) {
		t.Errorf("comments.since after migration = %q, want %q", got, oldSince.Format(time.RFC3339))
	}
	if got, ok := keys["comments.processed"]; ok {
		t.Errorf("comments.processed after migration = %q, want removed", got)
	}
	if got, ok := keys[commentsBaselineKey]; ok {
		t.Errorf("comments.baseline after migration = %q, want absent", got)
	}
	if got, ok := keys[commentsCursorKey]; ok {
		t.Errorf("comments.cursor after migration = %q, want absent", got)
	}
	if got := readIssueCommentRows(t, db); !reflect.DeepEqual(got, wantRows) {
		t.Fatalf("backfilled comments = %+v, want %+v", got, wantRows)
	}

	if err = runPart(t, m, id, p); err != nil {
		t.Fatalf("run comments part after upgrade: %v", err)
	}
	reqs := server.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests after first upgrade round = %d, want 1", len(reqs))
	}
	if got := requestQuery(t, reqs[0]).Get("since"); got != oldSince.Format(time.RFC3339) {
		t.Errorf("first upgrade request since = %q, want %q", got, oldSince.Format(time.RFC3339))
	}
	keys, err = readPositionKeys(db, id)
	if err != nil {
		t.Fatalf("readPositionKeys after first upgrade round: %v", err)
	}
	if got, want := keys[commentsBaselineKey], oldSince.Format(time.RFC3339); got != want {
		t.Errorf("comments.baseline after first upgrade round = %q, want %q", got, want)
	}
	if got, want := keys[commentsSinceKey], startupAt.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("comments.since after first upgrade round = %q, want %q", got, want)
	}
	if got, ok := keys["comments.processed"]; ok {
		t.Errorf("comments.processed after first upgrade round = %q, want removed", got)
	}
	count, err := m.IssueComments(db, id, oldIssue, 0, 10, nil)
	if err != nil {
		t.Fatalf("IssueComments after upgrade: %v", err)
	}
	if count.Count != 1 || !count.Latest.Equal(oldCommentAt) {
		t.Errorf("IssueComments after upgrade = %+v, want count 1 latest %v", count, oldCommentAt)
	}
	if changes := readChanges(t, m, 0, 100); len(changes) != 1 {
		t.Fatalf("changes after upgrade = %d, want original 1", len(changes))
	}

	clk.Advance(time.Minute)
	editAt := clk.Now()
	server.EditComment(project, oldIssue, 1, "old comment edited")
	if err = runPart(t, m, id, p); err != nil {
		t.Fatalf("run comments part after editing old comment: %v", err)
	}
	reqs = server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests after editing old comment = %d, want 2", len(reqs))
	}
	if got := requestQuery(t, reqs[1]).Get("since"); got != startupAt.Add(-commentOverlap).Format(time.RFC3339) {
		t.Errorf("edit round since = %q, want saved position", got)
	}
	if changes := readChanges(t, m, 0, 100); len(changes) != 1 {
		t.Errorf("changes after editing old comment = %d, want original 1", len(changes))
	}
	if got := readIssueCommentRows(t, db); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("comments after editing old comment = %+v, want %+v", got, wantRows)
	}
	keys, err = readPositionKeys(db, id)
	if err != nil {
		t.Fatalf("readPositionKeys after editing old comment: %v", err)
	}
	if got, want := keys[commentsSinceKey], editAt.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("comments.since after editing old comment = %q, want %q", got, want)
	}
	if got, want := keys[commentsBaselineKey], oldSince.Format(time.RFC3339); got != want {
		t.Errorf("comments.baseline after editing old comment = %q, want %q", got, want)
	}
	count, err = m.IssueComments(db, id, oldIssue, 0, 10, nil)
	if err != nil {
		t.Fatalf("IssueComments after editing old comment: %v", err)
	}
	if count.Count != 1 || !count.Latest.Equal(oldCommentAt) {
		t.Errorf("IssueComments after editing old comment = %+v, want count 1 latest %v", count, oldCommentAt)
	}

	if _, err = m.saveRegistration(t.Context(), registerJob{
		repoID: repoID, fullName: project, defaultBranch: "main",
		target: "release", tip: "release-tip", clone: "/clone-old", now: clk.Now(),
	}); err != nil {
		t.Fatalf("saveRegistration target change: %v", err)
	}
	if got := readIssueCommentRows(t, db); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("comments after target change = %+v, want %+v", got, wantRows)
	}
	count, err = m.IssueComments(db, id, oldIssue, 0, 10, nil)
	if err != nil {
		t.Fatalf("IssueComments after target change: %v", err)
	}
	if count.Count != 1 || !count.Latest.Equal(oldCommentAt) {
		t.Errorf("IssueComments after target change = %+v, want count 1 latest %v", count, oldCommentAt)
	}
	keys, err = readPositionKeys(db, id)
	if err != nil {
		t.Fatalf("readPositionKeys after target change: %v", err)
	}
	if got, want := keys[commentsSinceKey], editAt.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("comments.since after target change = %q, want %q", got, want)
	}
	if got, want := keys[commentsBaselineKey], oldSince.Format(time.RFC3339); got != want {
		t.Errorf("comments.baseline after target change = %q, want %q", got, want)
	}
	if got, ok := keys["comments.processed"]; ok {
		t.Errorf("comments.processed after target change = %q, want removed", got)
	}
}

// TestExternalIssueCommentsMigrationClearTarget checks that clearing the target
// branch keeps external_issue_comments and comment position keys while
// clearing target commits, CI snapshots and ci.* keys.
func TestExternalIssueCommentsMigrationClearTarget(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base0", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	round := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Result:    "failed",
	}
	if err := m.db.Exec(
		`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
		 VALUES (?, 500, 7, ?, 42)`,
		id, timeText(t1),
	).Error; err != nil {
		t.Fatalf("insert comment row: %v", err)
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		if err := w.PutTarget("tip", "base1", []TargetCommit{
			{Commit: "c1", Subject: "subject", Author: "author", SeenAt: t1},
		}); err != nil {
			return err
		}
		if err := w.PutCIRounds([]ciRound{round}); err != nil {
			return err
		}
		if err := w.SetCIFailing(&round.CIRound, t2); err != nil {
			return err
		}
		positions := map[string]string{
			"comments.since":    "2026-03-01T00:00:00Z",
			"comments.baseline": "2026-03-02T00:00:00Z",
			"issues.since":      "i",
			"ci.since":          "c",
			"ci.baseline":       "b",
			"ci.window":         "w",
			"ci.recheck":        "pending",
			"ci.judged":         "-",
		}
		for key, value := range positions {
			if err := w.SetPosition(key, value); err != nil {
				return err
			}
		}
		return nil
	})

	if err := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
		return m.clearTarget(tx, id)
	}); err != nil {
		t.Fatalf("clearTarget: %v", err)
	}

	wantComments := []issueCommentRow{{ProjectID: id, CommentID: 500, Issue: 7, CreatedAt: timeText(t1), Seq: 42}}
	if got := readIssueCommentRows(t, m.db); !reflect.DeepEqual(got, wantComments) {
		t.Errorf("comments after clearTarget = %+v, want %+v", got, wantComments)
	}
	positions, err := readPositionKeys(m.db, id)
	if err != nil {
		t.Fatalf("readPositionKeys: %v", err)
	}
	for key, value := range map[string]string{
		"comments.since":    "2026-03-01T00:00:00Z",
		"comments.baseline": "2026-03-02T00:00:00Z",
		"issues.since":      "i",
	} {
		if positions[key] != value {
			t.Errorf("position %s = %q after clearTarget, want %q", key, positions[key], value)
		}
	}
	for key := range positions {
		if strings.HasPrefix(key, "ci.") {
			t.Errorf("position %s = %q after clearTarget, want removed", key, positions[key])
		}
	}
	commits, err := m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits: %v", err)
	}
	if commits == nil || len(commits) != 0 {
		t.Errorf("TargetCommits after clearTarget = %#v, want empty", commits)
	}
	head, err := m.targetHead(m.db, id)
	if err != nil || head != "" {
		t.Errorf("targetHead after clearTarget = %q, %v; want empty", head, err)
	}
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if facts.TargetHead != "" || facts.CI != nil || facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("target facts after clearTarget = %+v", facts)
	}
	var rounds []ciRound
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var readErr error
		rounds, readErr = w.CIRounds()
		return readErr
	})
	if rounds == nil || len(rounds) != 0 {
		t.Errorf("CIRounds after clearTarget = %#v, want empty", rounds)
	}
}

// TestSnapshotIssues checks issue round trips, deletion, UTC storage and large batches.
func TestSnapshotIssues(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name:         "example/app",
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: testSnapshotStart,
	}, "/clone")

	closedZone := time.FixedZone("plus3", 3*60*60)
	closedInput := time.Date(2026, 3, 5, 7, 8, 9, 0, closedZone)
	reopened := time.Date(2026, 3, 6, 7, 8, 9, 0, time.UTC)
	issues := []Issue{
		{Number: 10, Title: "first", Open: true, StateLabels: []string{"bug", "p1"}},
		{Number: 2, Title: "second", Open: false, StateLabels: []string{}, ClosedAt: closedInput, ReopenedAt: reopened},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues(issues) })

	var got []Issue
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Issues()
		return err
	})
	want := []Issue{
		{Number: 2, Title: "second", Open: false, StateLabels: []string{}, ClosedAt: closedInput.UTC(), ReopenedAt: reopened.UTC()},
		{Number: 10, Title: "first", Open: true, StateLabels: []string{"bug", "p1"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Issues = %+v, want %+v", got, want)
	}
	if got[0].ClosedAt.Location() != time.UTC || got[0].ReopenedAt.Location() != time.UTC {
		t.Errorf("issue times locations = %v/%v, want UTC", got[0].ClosedAt.Location(), got[0].ReopenedAt.Location())
	}

	var labelType, labelText, closedType, closedText string
	if err := m.db.Raw(
		`SELECT typeof(state_labels), state_labels, typeof(closed_at), closed_at
		 FROM external_issues WHERE project_id = ? AND number = ?`, id, 2,
	).Row().Scan(&labelType, &labelText, &closedType, &closedText); err != nil {
		t.Fatalf("read raw issue: %v", err)
	}
	if labelType != "text" || labelText != "[]" || closedType != "text" || !strings.HasSuffix(closedText, "Z") {
		t.Errorf("raw issue storage = %s %q / %s %q", labelType, labelText, closedType, closedText)
	}

	issues[0].Title = "updated"
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues([]Issue{issues[0]}) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.DeleteIssues([]int{2, 99}) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Issues()
		return err
	})
	want = []Issue{{Number: 10, Title: "updated", Open: true, StateLabels: []string{"bug", "p1"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("after delete Issues = %+v, want %+v", got, want)
	}

	emptyID := addProject(t, m, Project{
		Name:         "example/empty",
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: testSnapshotStart,
	}, "/other")
	emptyFacts, err := m.Facts(m.db, emptyID)
	if err != nil {
		t.Fatalf("Facts(empty): %v", err)
	}
	if emptyFacts.Issues == nil || len(emptyFacts.Issues) != 0 {
		t.Errorf("empty Issues = %#v, want non-nil empty slice", emptyFacts.Issues)
	}

	const count = 5000
	many := make([]Issue, 0, count)
	for i := 1; i <= count; i++ {
		many = append(many, Issue{Number: i, Title: fmt.Sprintf("issue-%d", i), Open: i%2 == 0})
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues(many) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Issues()
		return err
	})
	if len(got) != count || got[0].Number != 1 || got[len(got)-1].Number != count {
		t.Fatalf("large Issues = %d rows, first %d, last %d", len(got), got[0].Number, got[len(got)-1].Number)
	}
	if got[len(got)-1].Title != fmt.Sprintf("issue-%d", count) {
		t.Errorf("last issue title = %q", got[len(got)-1].Title)
	}
}

// TestSnapshotBranches checks branch place round trips, ordering and replacement.
func TestSnapshotBranches(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/a")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)
	t4 := t3.Add(time.Hour)
	t5 := t4.Add(time.Hour)

	branches := []Branch{
		{Name: "zeta", AppearedAt: t4, Places: []Place{{Clone: "/b", Commit: "z1", ChangedAt: t5}}},
		{Name: "alpha", AppearedAt: t2, Places: []Place{
			{Clone: "/a", Commit: "a2", ChangedAt: t3},
			{Remote: true, Commit: "a1", ChangedAt: t1},
		}},
		{Name: "empty", Places: []Place{{Clone: "/c", Commit: "c1"}}},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutBranches(branches) })

	var got []Branch
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Branches()
		return err
	})
	want := []Branch{
		{Name: "alpha", AppearedAt: t2, Places: []Place{
			{Remote: true, Commit: "a1", ChangedAt: t1},
			{Clone: "/a", Commit: "a2", ChangedAt: t3},
		}},
		{Name: "empty", Places: []Place{{Clone: "/c", Commit: "c1"}}},
		{Name: "zeta", AppearedAt: t4, Places: []Place{{Clone: "/b", Commit: "z1", ChangedAt: t5}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Branches = %+v, want %+v", got, want)
	}

	replacement := []Branch{
		{Name: "alpha", AppearedAt: t3, Places: []Place{{Remote: true, Commit: "a9", ChangedAt: t4}}},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutBranches(replacement) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Branches()
		return err
	})
	want = []Branch{
		{Name: "alpha", AppearedAt: t3, Places: []Place{{Remote: true, Commit: "a9", ChangedAt: t4}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("replaced Branches = %+v, want %+v", got, want)
	}

	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutBranches(nil) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Branches()
		return err
	})
	if got == nil || !reflect.DeepEqual(got, []Branch{}) {
		t.Errorf("empty Branches = %#v, want non-nil empty slice", got)
	}
}

// TestSnapshotWorktrees checks worktree round trips, ordering and replacement.
func TestSnapshotWorktrees(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)
	worktrees := []Worktree{
		{Path: "/clone/z", Clone: "/clone", Branch: "zeta", Commit: "z1", AppearedAt: t2},
		{Path: "/clone/a", Clone: "/clone", Branch: "", Commit: "a1"},
		{Path: "/other/wt", Clone: "/other", Branch: "main", Commit: "o1", AppearedAt: t1},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutWorktrees(worktrees) })

	var got []Worktree
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Worktrees()
		return err
	})
	want := []Worktree{
		{Path: "/clone/a", Clone: "/clone", Commit: "a1"},
		{Path: "/clone/z", Clone: "/clone", Branch: "zeta", Commit: "z1", AppearedAt: t2},
		{Path: "/other/wt", Clone: "/other", Branch: "main", Commit: "o1", AppearedAt: t1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Worktrees = %+v, want %+v", got, want)
	}

	replacement := []Worktree{
		{Path: "/clone/a", Clone: "/clone", Branch: "main", Commit: "a2", AppearedAt: t3},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutWorktrees(replacement) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Worktrees()
		return err
	})
	if !reflect.DeepEqual(got, replacement) {
		t.Errorf("replaced Worktrees = %+v, want %+v", got, replacement)
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutWorktrees(nil) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Worktrees()
		return err
	})
	if got == nil || !reflect.DeepEqual(got, []Worktree{}) {
		t.Errorf("empty Worktrees = %#v, want non-nil empty slice", got)
	}
}

// TestSnapshotPullRequests checks pull request round trips, ordering and replacement.
func TestSnapshotPullRequests(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	pulls := []PullRequest{
		{Number: 7, Title: "seven", Branch: "other:feature", Commit: "c7", OpenedAt: t1, AppearedAt: t2},
		{Number: 3, Title: "three", Branch: "fix", Commit: "c3"},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutPullRequests(pulls) })

	var got []PullRequest
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.PullRequests()
		return err
	})
	want := []PullRequest{
		{Number: 3, Title: "three", Branch: "fix", Commit: "c3"},
		{Number: 7, Title: "seven", Branch: "other:feature", Commit: "c7", OpenedAt: t1, AppearedAt: t2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PullRequests = %+v, want %+v", got, want)
	}

	replacement := []PullRequest{
		{Number: 7, Title: "seven-updated", Branch: "other:branch", Commit: "c8", OpenedAt: t2, AppearedAt: t1},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutPullRequests(replacement) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.PullRequests()
		return err
	})
	if !reflect.DeepEqual(got, replacement) {
		t.Errorf("replaced PullRequests = %+v, want %+v", got, replacement)
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutPullRequests(nil) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.PullRequests()
		return err
	})
	if got == nil || !reflect.DeepEqual(got, []PullRequest{}) {
		t.Errorf("empty PullRequests = %#v, want non-nil empty slice", got)
	}
}

// TestSnapshotTarget checks target head, baseline and ordered commit round trips.
func TestSnapshotTarget(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base0", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)

	readTarget := func(w *snapshotWriter) (target, head, baseline string) {
		var err error
		target, head, baseline, err = w.Target()
		if err != nil {
			t.Fatalf("Target(): %v", err)
		}
		return target, head, baseline
	}
	var target, head, baseline string
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		target, head, baseline = readTarget(w)
		return nil
	})
	if target != "main" || head != "" || baseline != "base0" {
		t.Errorf("initial Target = %q/%q/%q, want main/empty/base0", target, head, baseline)
	}
	if got, err := m.targetHead(m.db, id); err != nil || got != "" {
		t.Errorf("initial targetHead = %q, %v; want empty, nil", got, err)
	}

	commits := []TargetCommit{
		{Commit: "bb", Subject: "second", Author: "B", SeenAt: t2},
		{Commit: "aa", Subject: "first", Author: "A"},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutTarget("tip1", "base0", commits) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		target, head, baseline = readTarget(w)
		return nil
	})
	if target != "main" || head != "tip1" || baseline != "base0" {
		t.Errorf("Target after PutTarget = %q/%q/%q", target, head, baseline)
	}
	if got, err := m.targetHead(m.db, id); err != nil || got != "tip1" {
		t.Errorf("targetHead = %q, %v; want tip1", got, err)
	}

	var got []TargetCommit
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.TargetCommits()
		return err
	})
	if !reflect.DeepEqual(got, commits) {
		t.Errorf("writer TargetCommits = %+v, want %+v", got, commits)
	}
	got, err := m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits(): %v", err)
	}
	if !reflect.DeepEqual(got, commits) {
		t.Errorf("TargetCommits = %+v, want %+v", got, commits)
	}
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if facts.TargetHead != "tip1" {
		t.Errorf("Facts.TargetHead = %q, want tip1", facts.TargetHead)
	}

	next := []TargetCommit{
		{Commit: "cc", Subject: "third", Author: "C", SeenAt: t1},
		{Commit: "bb", Subject: "second", Author: "B", SeenAt: t2},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutTarget("tip2", "base1", next) })
	got, err = m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits after update: %v", err)
	}
	if !reflect.DeepEqual(got, next) {
		t.Errorf("TargetCommits after update = %+v, want %+v", got, next)
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		_, head, baseline = readTarget(w)
		return nil
	})
	if head != "tip2" || baseline != "base1" {
		t.Errorf("Target after update = head %q baseline %q", head, baseline)
	}

	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutTarget("", "base1", nil) })
	got, err = m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits after clear: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("TargetCommits after clear = %#v, want non-nil empty slice", got)
	}
	if gotHead, err := m.targetHead(m.db, id); err != nil || gotHead != "" {
		t.Errorf("targetHead after clear = %q, %v; want empty", gotHead, err)
	}
}

// TestSnapshotCIRounds checks per-commit CI round round trips, ordering and updates.
func TestSnapshotCIRounds(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)
	t4 := t3.Add(time.Hour)

	round1 := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test", "lint"}, URL: "https://example.test/1",
		},
		CreatedAt: t3,
		Result:    "failed",
	}
	round2 := ciRound{
		CIRound: CIRound{
			Commit: "c2", Attempt: 2, StartedAt: t2, Failed: []string{}, URL: "https://example.test/2",
		},
		CreatedAt: t1,
	}
	round3 := ciRound{
		CIRound:   CIRound{Commit: "c3", Attempt: 1, Failed: nil},
		CreatedAt: t2,
		Result:    "none",
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.PutCIRounds([]ciRound{round1, round2, round3})
	})

	var got []ciRound
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.CIRounds()
		return err
	})
	if len(got) != 3 || got[0].Commit != "c2" || got[1].Commit != "c3" || got[2].Commit != "c1" {
		t.Fatalf("CIRounds order = %+v", got)
	}
	if !got[0].FinishedAt.IsZero() || got[0].Failed == nil || len(got[0].Failed) != 0 {
		t.Errorf("round c2 = %+v", got[0])
	}
	if got[1].Failed != nil || !got[1].StartedAt.IsZero() || got[1].Result != "none" {
		t.Errorf("round c3 = %+v", got[1])
	}
	if !reflect.DeepEqual(got[2], round1) {
		t.Errorf("round c1 = %+v, want %+v", got[2], round1)
	}

	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if facts.CI == nil || !reflect.DeepEqual(*facts.CI, round1.CIRound) {
		t.Errorf("Facts.CI = %+v, want %+v", facts.CI, round1.CIRound)
	}

	updated := ciRound{
		CIRound: CIRound{
			Commit: "c2", Attempt: 3, StartedAt: t3, FinishedAt: t4,
			Failed: []string{}, URL: "https://example.test/2",
		},
		CreatedAt: t4,
		Run:       7,
		Result:    "passed",
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutCIRounds([]ciRound{updated}) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var readErr error
		got, readErr = w.CIRounds()
		return readErr
	})
	if len(got) != 3 || got[2].Commit != "c2" || got[2].Attempt != 3 || got[2].Run != 7 || got[2].Result != "passed" ||
		!got[2].FinishedAt.Equal(t4) {
		t.Errorf("CIRounds after update = %+v", got)
	}

	emptyID := addProject(t, m, Project{
		Name: "example/empty", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/other")
	emptyFacts, err := m.Facts(m.db, emptyID)
	if err != nil {
		t.Fatalf("Facts(empty): %v", err)
	}
	if emptyFacts.CI != nil {
		t.Errorf("empty CI = %+v, want nil", emptyFacts.CI)
	}
	var emptyRounds []ciRound
	snapshotWrite(t, m, emptyID, func(w *snapshotWriter) error {
		var err error
		emptyRounds, err = w.CIRounds()
		return err
	})
	if emptyRounds == nil || len(emptyRounds) != 0 {
		t.Errorf("empty CIRounds = %#v, want non-nil empty slice", emptyRounds)
	}
	if err := m.commitPart(t.Context(), emptyID, func(w *snapshotWriter) error {
		return w.PutCIRounds(nil)
	}, nil); err != nil {
		t.Errorf("PutCIRounds(nil) = %v", err)
	}
}

// TestSnapshotFactsLatestCI checks that Facts.CI is the newest CI round as
// CIRounds orders it, including equal creation times by run and empty creation
// times, and that the latest query uses the project and created_at index.
func TestSnapshotFactsLatestCI(t *testing.T) {
	t.Parallel()

	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	newCIProject := func(t *testing.T) (*module, ProjectID) {
		t.Helper()
		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: t1,
		}, "/clone")
		return m, id
	}
	round := func(commit string, createdAt time.Time, run int64, result string) ciRound {
		return ciRound{
			CIRound: CIRound{
				Commit: commit, Attempt: 1, StartedAt: t1, FinishedAt: t2,
				Failed: []string{"test"}, URL: "https://example.test/" + commit,
			},
			CreatedAt: createdAt,
			Run:       run,
			Result:    result,
		}
	}

	cases := []struct {
		name   string
		rounds []ciRound
		want   string
	}{
		{
			name: "same second commits descending run",
			rounds: []ciRound{
				round("ffff", t1, 1, "passed"),
				round("aaaa", t1, 2, "failed"),
			},
			want: "aaaa",
		},
		{
			name: "same second commits ascending run",
			rounds: []ciRound{
				round("aaaa", t1, 1, "failed"),
				round("ffff", t1, 2, "passed"),
			},
			want: "ffff",
		},
		{
			name: "same second reversed insertion",
			rounds: []ciRound{
				round("aaaa", t1, 2, "failed"),
				round("ffff", t1, 1, "passed"),
			},
			want: "aaaa",
		},
		{
			name: "same second reversed run and insertion",
			rounds: []ciRound{
				round("ffff", t1, 2, "passed"),
				round("aaaa", t1, 1, "failed"),
			},
			want: "ffff",
		},
		{
			name: "empty creation times order by run",
			rounds: []ciRound{
				round("zero-a", time.Time{}, 1, "passed"),
				round("zero-b", time.Time{}, 2, "failed"),
			},
			want: "zero-b",
		},
		{
			name: "nonempty creation time beats empty",
			rounds: []ciRound{
				round("empty", time.Time{}, 9, "failed"),
				round("timed", t2, 1, "passed"),
			},
			want: "timed",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, id := newCIProject(t)
			snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutCIRounds(tc.rounds) })
			var got []ciRound
			snapshotWrite(t, m, id, func(w *snapshotWriter) error {
				var err error
				got, err = w.CIRounds()
				return err
			})
			if len(got) != len(tc.rounds) {
				t.Fatalf("CIRounds = %+v, want %d rounds", got, len(tc.rounds))
			}
			last := got[len(got)-1]
			facts, err := m.Facts(m.db, id)
			if err != nil {
				t.Fatalf("Facts: %v", err)
			}
			if facts.CI == nil || !reflect.DeepEqual(*facts.CI, last.CIRound) {
				t.Errorf("Facts.CI = %+v, want last CIRounds %+v", facts.CI, last.CIRound)
			}
			if last.Commit != tc.want {
				t.Errorf("last CIRounds commit = %q, want %q (rounds %+v)", last.Commit, tc.want, got)
			}
		})
	}

	t.Run("latest query uses index", func(t *testing.T) {
		t.Parallel()
		m, id := newCIProject(t)
		snapshotWrite(t, m, id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{round("c1", t1, 1, "passed")})
		})
		var indexList []struct {
			Name string `gorm:"column:name"`
		}
		if err := m.db.Raw(`PRAGMA index_list('external_target_ci')`).Scan(&indexList).Error; err != nil {
			t.Fatalf("index_list: %v", err)
		}
		indexes := make([]string, 0, len(indexList))
		for _, index := range indexList {
			indexes = append(indexes, index.Name)
		}
		var indexName string
		for _, name := range indexes {
			var info []struct {
				Name string `gorm:"column:name"`
			}
			if infoErr := m.db.Raw(fmt.Sprintf(`PRAGMA index_info(%q)`, name)).Scan(&info).Error; infoErr != nil {
				t.Fatalf("index_info(%s): %v", name, infoErr)
			}
			columns := make([]string, 0, len(info))
			for _, column := range info {
				columns = append(columns, column.Name)
			}
			if len(columns) >= 2 && columns[0] == "project_id" && columns[1] == "created_at" {
				indexName = name
				break
			}
		}
		if indexName == "" {
			t.Fatalf("no external_target_ci index starts with (project_id, created_at); indexes = %v", indexes)
		}
		var planRows []struct {
			Detail string `gorm:"column:detail"`
		}
		if err := m.db.Raw(
			`EXPLAIN QUERY PLAN
			 SELECT "commit" FROM external_target_ci WHERE project_id = ?
			 ORDER BY created_at DESC, "run" DESC, "commit" DESC LIMIT 1`,
			id,
		).Scan(&planRows).Error; err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
		}
		plan := make([]string, 0, len(planRows))
		for _, row := range planRows {
			plan = append(plan, row.Detail)
		}
		planText := strings.Join(plan, "\n")
		if !strings.Contains(planText, indexName) {
			t.Errorf("query plan does not use index %s:\n%s", indexName, planText)
		}
	})
}

// TestSnapshotCIFailing checks that the recorded failing round is a copy that
// survives later changes to the target CI row and can be cleared.
func TestSnapshotCIFailing(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	original := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Result:    "failed",
	}
	since := t2

	var failure *CIRound
	var gotSince time.Time
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		failure, gotSince, err = w.CIFailing()
		return err
	})
	if failure != nil || !gotSince.IsZero() {
		t.Errorf("initial CIFailing = %+v, %v; want nil and zero", failure, gotSince)
	}

	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutCIRounds([]ciRound{original}) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.SetCIFailing(&original.CIRound, since)
	})
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		failure, gotSince, err = w.CIFailing()
		return err
	})
	if failure == nil || !reflect.DeepEqual(*failure, original.CIRound) || !gotSince.Equal(since) {
		t.Fatalf("CIFailing = %+v, %v; want %+v, %v", failure, gotSince, original.CIRound, since)
	}

	rerun := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 2, StartedAt: t1, FinishedAt: t2,
			Failed: []string{}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Result:    "passed",
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutCIRounds([]ciRound{rerun}) })
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if facts.CIFailure == nil || !reflect.DeepEqual(*facts.CIFailure, original.CIRound) {
		t.Errorf("Facts.CIFailure = %+v, want original copy %+v", facts.CIFailure, original.CIRound)
	}
	if !facts.CIFailingSince.Equal(since) {
		t.Errorf("Facts.CIFailingSince = %v, want %v", facts.CIFailingSince, since)
	}

	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.SetCIFailing(nil, time.Time{})
	})
	facts, err = m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts after clear: %v", err)
	}
	if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("cleared failure = %+v, %v; want nil and zero", facts.CIFailure, facts.CIFailingSince)
	}
}

// TestSnapshotDeleteClones checks that session clones and their branches and
// worktrees are removed while user-registered clones stay.
func TestSnapshotDeleteClones(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)}, snapshotFaultModule(fault))
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/user/clone")
	if err := m.AddClone(m.db, id, "/session/a"); err != nil {
		t.Fatalf("AddClone /session/a: %v", err)
	}
	if err := m.AddClone(m.db, id, "/session/b"); err != nil {
		t.Fatalf("AddClone /session/b: %v", err)
	}
	if err := m.db.Exec(
		`UPDATE clones SET registered_by_user = 1 WHERE project_id = ? AND path = ?`, id, "/session/b",
	).Error; err != nil {
		t.Fatalf("mark /session/b user clone: %v", err)
	}
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		if err := w.PutBranches([]Branch{
			{Name: "feature", AppearedAt: t1, Places: []Place{
				{Clone: "/session/a", Commit: "a", ChangedAt: t2},
				{Remote: true, Commit: "r", ChangedAt: t2},
				{Clone: "/user/clone", Commit: "u", ChangedAt: t2},
				{Clone: "/session/b", Commit: "b", ChangedAt: t2},
			}},
			{Name: "only-a", AppearedAt: t1, Places: []Place{{Clone: "/session/a", Commit: "x", ChangedAt: t2}}},
		}); err != nil {
			return err
		}
		return w.PutWorktrees([]Worktree{
			{Path: "/session/a/wt", Clone: "/session/a", Branch: "feature", Commit: "a", AppearedAt: t1},
			{Path: "/user/clone/wt", Clone: "/user/clone", Branch: "main", Commit: "u", AppearedAt: t1},
			{Path: "/session/b/wt", Clone: "/session/b", Branch: "feature", Commit: "b", AppearedAt: t1},
		})
	})
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.DeleteClones([]string{"/session/a", "/session/b", "/user/clone", "/missing"})
	})

	var registered string
	var clones []cloneRow
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		registered, clones, err = m.clonesOf(w.tx, id)
		return err
	})
	if registered != "/user/clone" {
		t.Errorf("registered clone = %q, want /user/clone", registered)
	}
	wantClones := []cloneRow{{Path: "/session/b", ByUser: true}, {Path: "/user/clone", ByUser: true}}
	if !reflect.DeepEqual(clones, wantClones) {
		t.Errorf("clones = %+v, want %+v", clones, wantClones)
	}

	var branches []Branch
	var worktrees []Worktree
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		branches, err = w.Branches()
		if err != nil {
			return err
		}
		worktrees, err = w.Worktrees()
		return err
	})
	if len(branches) != 1 || branches[0].Name != "feature" || len(branches[0].Places) != 3 {
		t.Fatalf("branches after DeleteClones = %+v", branches)
	}
	var placeClones []string
	for _, place := range branches[0].Places {
		key := place.Clone
		if place.Remote {
			key = "remote"
		}
		placeClones = append(placeClones, key)
	}
	slices.Sort(placeClones)
	if !slices.Equal(placeClones, []string{"/session/b", "/user/clone", "remote"}) {
		t.Errorf("remaining places = %v", placeClones)
	}
	if len(worktrees) != 2 || worktrees[0].Path != "/session/b/wt" || worktrees[1].Path != "/user/clone/wt" {
		t.Errorf("worktrees after DeleteClones = %+v", worktrees)
	}

	assertSnapshotNoWrite(t, fault, "DeleteClones user clones", func() error {
		return m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
			return w.DeleteClones([]string{"/session/b", "/user/clone", "/session/a"})
		}, nil)
	})
}

// TestSnapshotPositions checks position keys per source, deletion and row uniqueness.
func TestSnapshotPositions(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	values := map[string]string{
		"issues.since":     "2026-03-04T05:06:07Z",
		"issues.processed": "[1,2]",
		"comments.since":   "c",
		"pulls.since":      "p",
		"ci.last":          "c1",
		"remote.since":     "r",
		"clone.last-clone": "/clone",
		"clone.worktrees":  "[]",
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		for _, key := range keys {
			if err := w.SetPosition(key, values[key]); err != nil {
				return err
			}
		}
		return nil
	})

	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	for key, want := range values {
		if got := in.Positions.Get(key); got != want {
			t.Errorf("position %s = %q, want %q", key, got, want)
		}
	}
	if got := in.Positions.Get("issues.missing"); got != "" {
		t.Errorf("missing position = %q, want empty", got)
	}

	for _, source := range []Source{SourceGitHub, SourceRemote, SourceClone} {
		var count int
		if countErr := m.db.Raw(
			`SELECT count(*) FROM external_positions WHERE project_id = ? AND source = ?`, id, string(source),
		).Scan(&count).Error; countErr != nil {
			t.Fatalf("count %s rows: %v", source, countErr)
		}
		if count != 1 {
			t.Errorf("%s position rows = %d, want 1", source, count)
		}
	}

	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.SetPosition("issues.since", "")
	})
	in, err = m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound after delete: %v", err)
	}
	if got := in.Positions.Get("issues.since"); got != "" {
		t.Errorf("deleted position = %q, want empty", got)
	}
	if got := in.Positions.Get("issues.processed"); got != "[1,2]" {
		t.Errorf("kept position = %q, want [1,2]", got)
	}

	err = m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		return w.SetPosition("unknown.key", "x")
	}, nil)
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.InvalidArgument {
		t.Errorf("SetPosition unknown key error = %v, want invalid-argument", err)
	}
}

// TestSnapshotFactsReadAtAndUnknown checks the facts snapshot, ReadAt contents
// and unknown-project errors.
func TestSnapshotFactsReadAtAndUnknown(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if facts.Issues == nil || facts.Branches == nil || facts.Worktrees == nil || facts.PullRequests == nil ||
		len(facts.Issues) != 0 || len(facts.Branches) != 0 || len(facts.Worktrees) != 0 || len(facts.PullRequests) != 0 {
		t.Errorf("empty facts slices = %+v", facts)
	}
	if facts.TargetHead != "" || facts.CI != nil || facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("empty facts fields = %+v", facts)
	}
	if facts.ReadAt == nil || len(facts.ReadAt) != 0 {
		t.Errorf("empty ReadAt = %#v, want non-nil empty map", facts.ReadAt)
	}

	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.SetPosition("remote.cursor", "r")
	})
	for _, item := range []struct {
		source Source
		at     time.Time
	}{
		{SourceGitHub, t1},
		{SourceClone, t2},
	} {
		if execErr := m.db.Exec(
			`INSERT INTO external_positions (project_id, source, read_at) VALUES (?, ?, ?)
			 ON CONFLICT (project_id, source) DO UPDATE SET read_at = excluded.read_at`,
			id, string(item.source), timeText(item.at),
		).Error; execErr != nil {
			t.Fatalf("set read_at %s: %v", item.source, execErr)
		}
	}
	facts, err = m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts with ReadAt: %v", err)
	}
	if len(facts.ReadAt) != 2 {
		t.Fatalf("ReadAt = %v, want github and clone", facts.ReadAt)
	}
	for _, source := range []Source{SourceGitHub, SourceClone} {
		got, ok := facts.ReadAt[source]
		if !ok || got.Location() != time.UTC {
			t.Errorf("ReadAt[%s] = %v (ok=%v), want UTC time", source, got, ok)
		}
	}
	if _, ok := facts.ReadAt[SourceRemote]; ok {
		t.Errorf("ReadAt includes remote without a successful read")
	}
	if !facts.ReadAt[SourceGitHub].Equal(t1) || !facts.ReadAt[SourceClone].Equal(t2) {
		t.Errorf("ReadAt = %v, want github %v clone %v", facts.ReadAt, t1, t2)
	}

	const missing = ProjectID(9999)
	if _, checkErr := m.Facts(m.db, missing); !isCode(checkErr, apperr.UnknownProject) {
		t.Errorf("Facts missing error = %v, want unknown-project", checkErr)
	}
	if _, checkErr := m.TargetCommits(m.db, missing); !isCode(checkErr, apperr.UnknownProject) {
		t.Errorf("TargetCommits missing error = %v, want unknown-project", checkErr)
	}
	if _, checkErr := m.targetHead(m.db, missing); !isCode(checkErr, apperr.UnknownProject) {
		t.Errorf("targetHead missing error = %v, want unknown-project", checkErr)
	}
	err = dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
		return m.clearTarget(tx, missing)
	})
	if !isCode(err, apperr.UnknownProject) {
		t.Errorf("clearTarget missing error = %v, want unknown-project", err)
	}
}

func isCode(err error, code apperr.Code) bool {
	got, ok := apperr.CodeOf(err)
	return ok && got == code
}

// TestSnapshotFactsIsolation checks that a read transaction's Facts is
// unaffected by a concurrent write committed after its snapshot starts.
func TestSnapshotFactsIsolation(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		return w.PutIssues([]Issue{{Number: 1, Title: "before", Open: true}})
	})

	started := make(chan struct{})
	writeDone := make(chan error, 1)
	readErr := make(chan error, 1)
	var first, second Facts
	go func() {
		readErr <- dbtx.Read(t.Context(), m.db, func(tx *gorm.DB) error {
			var err error
			first, err = m.Facts(tx, id)
			if err != nil {
				return err
			}
			close(started)
			if waitErr := <-writeDone; waitErr != nil {
				return waitErr
			}
			second, err = m.Facts(tx, id)
			return err
		})
	}()
	<-started
	writeDone <- m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		return w.PutIssues([]Issue{{Number: 1, Title: "after", Open: true}})
	}, nil)
	if err := <-readErr; err != nil {
		t.Fatalf("read transaction: %v", err)
	}
	if len(first.Issues) != 1 || first.Issues[0].Title != "before" {
		t.Fatalf("first Facts = %+v, want title before", first.Issues)
	}
	if len(second.Issues) != 1 || second.Issues[0].Title != "before" {
		t.Errorf("second Facts in same transaction = %+v, want title before", second.Issues)
	}
	after, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts after write: %v", err)
	}
	if len(after.Issues) != 1 || after.Issues[0].Title != "after" {
		t.Errorf("Facts after commit = %+v, want title after", after.Issues)
	}
}

// TestSnapshotCrossProjectIsolation checks that reads, writes, replacements,
// deletes, position updates and target clearing for one project leave another
// project's facts, target commits, CI rounds, positions and clones unchanged.
func TestSnapshotCrossProjectIsolation(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	a := addProject(t, m, Project{
		Name: "example/a", Target: "main", Baseline: "base", RegisteredAt: t1,
	}, "/a-user")
	b := addProject(t, m, Project{
		Name: "example/b", Target: "main", Baseline: "base", RegisteredAt: t1,
	}, "/b-user")
	const sharedSession = "/shared/session"
	for _, id := range []ProjectID{b, a} {
		if err := m.AddClone(m.db, id, sharedSession); err != nil {
			t.Fatalf("AddClone(%d): %v", id, err)
		}
	}
	extraWorktrees := map[ProjectID][]Worktree{
		a: {{Path: "/a-only/wt", Clone: "/a-only", Branch: "only-a", Commit: "ca", AppearedAt: t1}},
		b: {{Path: "/b-only/wt", Clone: "/b-only", Branch: "only-b", Commit: "cb", AppearedAt: t1}},
	}
	extraPositions := map[ProjectID]map[string]string{
		a: {"clone.a-only": "a"},
		b: {"clone.b-only": "b"},
	}

	round := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Run:       1,
		Result:    "failed",
	}
	seed := func(id ProjectID, baseline string) {
		snapshotWrite(t, m, id, func(w *snapshotWriter) error {
			if err := w.PutIssues([]Issue{
				{Number: 1, Title: "first", Open: true, StateLabels: []string{"bug"}},
				{Number: 2, Title: "second", Open: false, ClosedAt: t2, ReopenedAt: t1},
			}); err != nil {
				return err
			}
			if err := w.PutBranches([]Branch{
				{Name: "feature", AppearedAt: t1, Places: []Place{
					{Remote: true, Commit: "c1", ChangedAt: t1},
					{Clone: sharedSession, Commit: "c2", ChangedAt: t2},
				}},
			}); err != nil {
				return err
			}
			worktrees := []Worktree{
				{Path: sharedSession + "/wt", Clone: sharedSession, Branch: "feature", Commit: "c2", AppearedAt: t2},
			}
			worktrees = append(worktrees, extraWorktrees[id]...)
			if err := w.PutWorktrees(worktrees); err != nil {
				return err
			}
			if err := w.PutPullRequests([]PullRequest{
				{Number: 5, Title: "pr", Branch: "feature", Commit: "c2", OpenedAt: t1, AppearedAt: t2},
			}); err != nil {
				return err
			}
			if err := w.PutTarget("tip", baseline, []TargetCommit{
				{Commit: "c1", Subject: "first", Author: "A", SeenAt: t1},
				{Commit: "c2", Subject: "second", Author: "B", SeenAt: t2},
			}); err != nil {
				return err
			}
			if err := w.PutCIRounds([]ciRound{round}); err != nil {
				return err
			}
			if err := w.SetCIFailing(&round.CIRound, t2); err != nil {
				return err
			}
			for key, value := range map[string]string{
				"issues.since": "i1",
				"remote.since": "r1",
				"clone.since":  "l1",
				"ci.last":      "c1",
			} {
				if err := w.SetPosition(key, value); err != nil {
					return err
				}
			}
			for key, value := range extraPositions[id] {
				if err := w.SetPosition(key, value); err != nil {
					return err
				}
			}
			return nil
		})
		insertCIHistoryRows(t, m.db, id, t1)
	}
	seed(a, "base")
	seed(b, "base-b")

	for _, tc := range []struct {
		id         ProjectID
		own        string
		foreign    string
		ownKey     string
		ownValue   string
		foreignKey string
	}{
		{a, "/a-only/wt", "/b-only/wt", "clone.a-only", "a", "clone.b-only"},
		{b, "/b-only/wt", "/a-only/wt", "clone.b-only", "b", "clone.a-only"},
	} {
		var worktrees []Worktree
		snapshotWrite(t, m, tc.id, func(w *snapshotWriter) error {
			var readErr error
			worktrees, readErr = w.Worktrees()
			return readErr
		})
		paths := make(map[string]bool, len(worktrees))
		for _, worktree := range worktrees {
			paths[worktree.Path] = true
		}
		if !paths[tc.own] || paths[tc.foreign] {
			t.Errorf("project %d worktrees = %+v, want %s without %s", tc.id, worktrees, tc.own, tc.foreign)
		}
		positions, err := readPositionKeys(m.db, tc.id)
		if err != nil {
			t.Fatalf("readPositionKeys(%d): %v", tc.id, err)
		}
		if positions[tc.ownKey] != tc.ownValue {
			t.Errorf("project %d position %s = %q, want %q", tc.id, tc.ownKey, positions[tc.ownKey], tc.ownValue)
		}
		if _, ok := positions[tc.foreignKey]; ok {
			t.Errorf("project %d read foreign position %s", tc.id, tc.foreignKey)
		}
	}

	beforeFacts, err := m.Facts(m.db, b)
	if err != nil {
		t.Fatalf("Facts(b): %v", err)
	}
	beforeCommits, err := m.TargetCommits(m.db, b)
	if err != nil {
		t.Fatalf("TargetCommits(b): %v", err)
	}
	var beforeRounds []ciRound
	snapshotWrite(t, m, b, func(w *snapshotWriter) error {
		var roundsErr error
		beforeRounds, roundsErr = w.CIRounds()
		return roundsErr
	})
	beforePositions, err := readPositionKeys(m.db, b)
	if err != nil {
		t.Fatalf("readPositionKeys(b): %v", err)
	}
	beforeProject, err := m.Get(m.db, b)
	if err != nil {
		t.Fatalf("Get(b): %v", err)
	}
	beforeRegistered, beforeClones, err := m.clonesOf(m.db, b)
	if err != nil {
		t.Fatalf("clonesOf(b): %v", err)
	}
	beforeHistoryB := countCIHistoryRows(t, m.db, b)

	updatedRound := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 2, StartedAt: t2, FinishedAt: t1,
			Failed: []string{"lint"}, URL: "https://example.test/updated",
		},
		CreatedAt: t2,
		Run:       2,
		Result:    "passed",
	}
	snapshotWrite(t, m, a, func(w *snapshotWriter) error {
		if putErr := w.PutIssues([]Issue{{Number: 1, Title: "first-updated", Open: false, ClosedAt: t1, ReopenedAt: t2}}); putErr != nil {
			return putErr
		}
		if putErr := w.PutBranches([]Branch{
			{Name: "feature", AppearedAt: t2, Places: []Place{
				{Remote: true, Commit: "c9", ChangedAt: t2},
				{Clone: sharedSession, Commit: "c8", ChangedAt: t1},
			}},
		}); putErr != nil {
			return putErr
		}
		if putErr := w.PutWorktrees([]Worktree{
			{Path: sharedSession + "/wt", Clone: sharedSession, Branch: "updated", Commit: "c9", AppearedAt: t1},
		}); putErr != nil {
			return putErr
		}
		if putErr := w.PutPullRequests([]PullRequest{
			{Number: 5, Title: "pr-updated", Branch: "updated", Commit: "c9", OpenedAt: t2, AppearedAt: t1},
		}); putErr != nil {
			return putErr
		}
		if putErr := w.PutTarget("tip-updated", "base-updated", []TargetCommit{
			{Commit: "c1", Subject: "first-updated", Author: "A2", SeenAt: t2},
			{Commit: "c2", Subject: "second-updated", Author: "B2", SeenAt: t1},
		}); putErr != nil {
			return putErr
		}
		if putErr := w.PutCIRounds([]ciRound{updatedRound}); putErr != nil {
			return putErr
		}
		if putErr := w.SetCIFailing(&updatedRound.CIRound, t1); putErr != nil {
			return putErr
		}
		return w.SetPosition("issues.since", "i2")
	})
	snapshotWrite(t, m, a, func(w *snapshotWriter) error {
		if putErr := w.PutIssues(nil); putErr != nil {
			return putErr
		}
		if putErr := w.PutBranches(nil); putErr != nil {
			return putErr
		}
		if putErr := w.PutWorktrees(nil); putErr != nil {
			return putErr
		}
		if putErr := w.PutPullRequests(nil); putErr != nil {
			return putErr
		}
		if putErr := w.PutTarget("", "base", nil); putErr != nil {
			return putErr
		}
		return w.PutCIRounds(nil)
	})
	snapshotWrite(t, m, a, func(w *snapshotWriter) error { return w.DeleteIssues([]int{1, 2}) })
	snapshotWrite(t, m, a, func(w *snapshotWriter) error {
		if putErr := w.PutBranches([]Branch{
			{Name: "feature", AppearedAt: t1, Places: []Place{{Clone: sharedSession, Commit: "c2", ChangedAt: t2}}},
		}); putErr != nil {
			return putErr
		}
		return w.PutWorktrees([]Worktree{
			{Path: sharedSession + "/wt", Clone: sharedSession, Branch: "feature", Commit: "c2", AppearedAt: t2},
		})
	})
	snapshotWrite(t, m, a, func(w *snapshotWriter) error { return w.DeleteClones([]string{sharedSession}) })
	otherFailure := &CIRound{
		Commit: "c9", Attempt: 2, StartedAt: t1, FinishedAt: t2,
		Failed: []string{"lint"}, URL: "https://example.test/9",
	}
	snapshotWrite(t, m, a, func(w *snapshotWriter) error {
		if putErr := w.SetCIFailing(otherFailure, t2.Add(time.Minute)); putErr != nil {
			return putErr
		}
		return w.SetPosition("issues.since", "changed")
	})
	snapshotWrite(t, m, a, func(w *snapshotWriter) error {
		return w.PutTarget("tip-clear", "base", []TargetCommit{
			{Commit: "c-clear", Subject: "clear target", Author: "A", SeenAt: t1},
		})
	})
	if writeErr := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
		return m.clearTarget(tx, a)
	}); writeErr != nil {
		t.Fatalf("clearTarget(a): %v", writeErr)
	}
	if got := countCIHistoryRows(t, m.db, a); got["external_ci_attempts"] != 0 ||
		got["external_ci_tracked"] != 0 || got["external_ci_carried"] != 0 {
		t.Errorf("CI history rows for a after clearTarget = %v, want all zero", got)
	}
	afterHistoryB := countCIHistoryRows(t, m.db, b)
	if !reflect.DeepEqual(afterHistoryB, beforeHistoryB) || afterHistoryB["external_ci_attempts"] != 1 ||
		afterHistoryB["external_ci_tracked"] != 1 || afterHistoryB["external_ci_carried"] != 1 {
		t.Errorf("CI history rows for b after clearTarget(a) = %v, want %v", afterHistoryB, beforeHistoryB)
	}

	afterFacts, err := m.Facts(m.db, b)
	if err != nil {
		t.Fatalf("Facts(b) after writes: %v", err)
	}
	if !reflect.DeepEqual(afterFacts, beforeFacts) {
		t.Errorf("facts(b) changed\nbefore: %+v\nafter:  %+v", beforeFacts, afterFacts)
	}
	afterCommits, err := m.TargetCommits(m.db, b)
	if err != nil {
		t.Fatalf("TargetCommits(b) after writes: %v", err)
	}
	if !reflect.DeepEqual(afterCommits, beforeCommits) {
		t.Errorf("TargetCommits(b) changed\nbefore: %+v\nafter:  %+v", beforeCommits, afterCommits)
	}
	var afterRounds []ciRound
	snapshotWrite(t, m, b, func(w *snapshotWriter) error {
		var roundsErr error
		afterRounds, roundsErr = w.CIRounds()
		return roundsErr
	})
	if !reflect.DeepEqual(afterRounds, beforeRounds) {
		t.Errorf("CIRounds(b) changed\nbefore: %+v\nafter:  %+v", beforeRounds, afterRounds)
	}
	afterPositions, err := readPositionKeys(m.db, b)
	if err != nil {
		t.Fatalf("readPositionKeys(b) after writes: %v", err)
	}
	if !reflect.DeepEqual(afterPositions, beforePositions) {
		t.Errorf("positions(b) changed\nbefore: %+v\nafter:  %+v", beforePositions, afterPositions)
	}
	afterProject, err := m.Get(m.db, b)
	if err != nil {
		t.Fatalf("Get(b) after writes: %v", err)
	}
	if !reflect.DeepEqual(afterProject, beforeProject) {
		t.Errorf("project(b) changed\nbefore: %+v\nafter:  %+v", beforeProject, afterProject)
	}
	afterRegistered, afterClones, err := m.clonesOf(m.db, b)
	if err != nil {
		t.Fatalf("clonesOf(b) after writes: %v", err)
	}
	if afterRegistered != beforeRegistered || !reflect.DeepEqual(afterClones, beforeClones) {
		t.Errorf("clones(b) changed: %q %+v -> %q %+v", beforeRegistered, beforeClones, afterRegistered, afterClones)
	}
}

// TestSnapshotRegisterTargetClearsTarget checks that saveRegistration clears
// target snapshots only when the target branch changes and keeps every other
// snapshot and position for same, empty and renamed registrations.
func TestSnapshotRegisterTargetClearsTarget(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base-main", RegisteredAt: t1,
	}, "/clone")
	var repoID int64
	if err := m.db.Raw(`SELECT repo_id FROM projects WHERE id = ?`, id).Scan(&repoID).Error; err != nil {
		t.Fatalf("read repo_id: %v", err)
	}
	const clone = "/clone"

	round := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Run:       1,
		Result:    "failed",
	}
	round2 := ciRound{
		CIRound: CIRound{
			Commit: "c3", Attempt: 2, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"lint"}, URL: "https://example.test/3",
		},
		CreatedAt: t2,
		Run:       3,
		Result:    "failed",
	}
	seedOther := func() {
		snapshotWrite(t, m, id, func(w *snapshotWriter) error {
			if err := w.PutIssues([]Issue{{Number: 1, Title: "issue", Open: true, StateLabels: []string{"bug"}}}); err != nil {
				return err
			}
			if err := w.PutBranches([]Branch{
				{Name: "main", AppearedAt: t1, Places: []Place{{Remote: true, Commit: "c1", ChangedAt: t1}}},
			}); err != nil {
				return err
			}
			if err := w.PutWorktrees([]Worktree{
				{Path: "/clone/wt", Clone: clone, Branch: "main", Commit: "c1", AppearedAt: t1},
			}); err != nil {
				return err
			}
			if err := w.PutPullRequests([]PullRequest{
				{Number: 2, Title: "pr", Branch: "feature", Commit: "c2", OpenedAt: t1, AppearedAt: t1},
			}); err != nil {
				return err
			}
			for key, value := range map[string]string{
				"issues.since":      "i",
				"comments.since":    "c",
				"comments.baseline": "cb",
				"pulls.since":       "p",
				"remote.since":      "r",
				"clone.since":       "l",
			} {
				if err := w.SetPosition(key, value); err != nil {
					return err
				}
			}
			return nil
		})
	}
	seedTarget := func(head, baseline string, next ciRound, ciLast, ciProcessed string) {
		snapshotWrite(t, m, id, func(w *snapshotWriter) error {
			if err := w.PutTarget(head, baseline, []TargetCommit{
				{Commit: next.Commit, Subject: "commit " + next.Commit, Author: "A", SeenAt: t1},
			}); err != nil {
				return err
			}
			if err := w.PutCIRounds([]ciRound{next}); err != nil {
				return err
			}
			if err := w.SetCIFailing(&next.CIRound, t2); err != nil {
				return err
			}
			if err := w.SetPosition("ci.last", ciLast); err != nil {
				return err
			}
			if err := w.SetPosition("ci.processed", ciProcessed); err != nil {
				return err
			}
			for key, value := range map[string]string{
				ciJudgedPositionKey: "-",
				ciBaselineKey:       timeText(t1),
				ciSinceKey:          timeText(t1.Add(-time.Hour)),
				ciWindowKey:         timeText(t2),
				ciRecheckKey:        "old",
			} {
				if err := w.SetPosition(key, value); err != nil {
					return err
				}
			}
			return nil
		})
		insertCIHistoryRows(t, m.db, id, t1)
		if err := m.db.Exec(
			`UPDATE external_positions SET read_at = ?, failures = 2, first_failure_at = ? WHERE project_id = ? AND source = ?`,
			timeText(t1), timeText(t2), id, string(SourceGitHub),
		).Error; err != nil {
			t.Fatalf("seed read state: %v", err)
		}
	}
	seedOther()
	seedTarget("tip-main", "base-main", round, "c1", "p1")
	if err := m.db.Exec(
		`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
		 VALUES (?, 501, 7, ?, 9)`, id, timeText(t1),
	).Error; err != nil {
		t.Fatalf("insert external_issue_comments: %v", err)
	}
	wantComments := []issueCommentRow{{ProjectID: id, CommentID: 501, Issue: 7, CreatedAt: timeText(t1), Seq: 9}}

	beforeOther, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts before target change: %v", err)
	}
	t3 := t2.Add(time.Hour)
	job := func(name, target, tip string, now time.Time) registerJob {
		return registerJob{
			repoID: repoID, fullName: name, defaultBranch: "main",
			target: target, tip: tip, clone: clone, now: now,
		}
	}
	changed, err := m.saveRegistration(t.Context(), job("example/app", "release", "release-tip", t3))
	if err != nil {
		t.Fatalf("saveRegistration target change: %v", err)
	}
	if changed.Target != "release" || changed.Baseline != "release-tip" {
		t.Errorf("changed project = %+v, want release and release-tip", changed)
	}
	if got := countCIHistoryRows(t, m.db, id); got["external_ci_attempts"] != 0 || got["external_ci_tracked"] != 0 || got["external_ci_carried"] != 0 {
		t.Errorf("CI history rows after target change = %v, want all zero", got)
	}
	if got := readIssueCommentRows(t, m.db); !reflect.DeepEqual(got, wantComments) {
		t.Errorf("external_issue_comments after target change = %+v, want %+v", got, wantComments)
	}
	changedRow, err := loadPositionRow(m.db, id, string(SourceGitHub))
	if err != nil {
		t.Fatalf("load github position after target change: %v", err)
	}
	if changedRow.readAt != timeText(t1) || changedRow.failures != 2 || changedRow.firstFailureAt != timeText(t2) {
		t.Errorf("read state after target change = read_at %q failures %d first %q", changedRow.readAt, changedRow.failures, changedRow.firstFailureAt)
	}
	afterChange, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts after target change: %v", err)
	}
	if afterChange.TargetHead != "" || afterChange.CI != nil || afterChange.CIFailure != nil || !afterChange.CIFailingSince.IsZero() {
		t.Errorf("target facts after change = %+v", afterChange)
	}
	if !reflect.DeepEqual(afterChange.Issues, beforeOther.Issues) ||
		!reflect.DeepEqual(afterChange.Branches, beforeOther.Branches) ||
		!reflect.DeepEqual(afterChange.Worktrees, beforeOther.Worktrees) ||
		!reflect.DeepEqual(afterChange.PullRequests, beforeOther.PullRequests) {
		t.Errorf("non-target snapshots changed\nbefore: %+v\nafter:  %+v", beforeOther, afterChange)
	}
	commits, err := m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits after change: %v", err)
	}
	if commits == nil || len(commits) != 0 {
		t.Errorf("TargetCommits after change = %#v, want empty", commits)
	}
	positions, err := readPositionKeys(m.db, id)
	if err != nil {
		t.Fatalf("readPositionKeys after change: %v", err)
	}
	for _, key := range []string{"issues.since", "comments.since", "comments.baseline", "pulls.since", "remote.since", "clone.since"} {
		if positions[key] == "" {
			t.Errorf("position %s was cleared by target change", key)
		}
	}
	for _, key := range []string{"ci.last", "ci.processed", ciJudgedPositionKey, ciWindowKey} {
		if _, ok := positions[key]; ok {
			t.Errorf("position %s was kept by target change", key)
		}
	}
	if positions[ciBaselineKey] != timeText(t3) {
		t.Errorf("ci.baseline after target change = %q, want %q", positions[ciBaselineKey], timeText(t3))
	}
	if positions[ciSinceKey] != timeText(t3.Add(-ciBaselineSpan)) {
		t.Errorf("ci.since after target change = %q, want %q", positions[ciSinceKey], timeText(t3.Add(-ciBaselineSpan)))
	}
	if positions[ciRecheckKey] != ciRecheckPending {
		t.Errorf("ci.recheck after target change = %q, want %q", positions[ciRecheckKey], ciRecheckPending)
	}

	seedTarget("tip-release", "release-tip", round2, "c3", "p3")
	beforeRepeatFacts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts before repeat registrations: %v", err)
	}
	beforeRepeatCommits, err := m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits before repeat registrations: %v", err)
	}
	beforeRepeatPositions, err := readPositionKeys(m.db, id)
	if err != nil {
		t.Fatalf("readPositionKeys before repeat registrations: %v", err)
	}
	beforeRepeatCounts := countCIHistoryRows(t, m.db, id)
	for i, tc := range []struct {
		label    string
		fullName string
		target   string
		wantName string
	}{
		{"same target", "example/app", "release", "example/app"},
		{"empty target", "example/app", "", "example/app"},
		{"renamed", "example/renamed", "", "example/renamed"},
	} {
		now := t3.Add(time.Duration(i+1) * time.Hour)
		got, registerErr := m.saveRegistration(t.Context(), job(tc.fullName, tc.target, "ignored-tip", now))
		if registerErr != nil {
			t.Fatalf("%s registration: %v", tc.label, registerErr)
		}
		if got.Name != tc.wantName || got.Target != "release" || got.Baseline != "release-tip" {
			t.Errorf("%s project = %+v, want name %q target release baseline release-tip", tc.label, got, tc.wantName)
		}
		facts, factsErr := m.Facts(m.db, id)
		if factsErr != nil {
			t.Fatalf("%s Facts: %v", tc.label, factsErr)
		}
		if !reflect.DeepEqual(facts, beforeRepeatFacts) {
			t.Errorf("%s changed facts\nbefore: %+v\nafter:  %+v", tc.label, beforeRepeatFacts, facts)
		}
		gotCommits, commitsErr := m.TargetCommits(m.db, id)
		if commitsErr != nil {
			t.Fatalf("%s TargetCommits: %v", tc.label, commitsErr)
		}
		if !reflect.DeepEqual(gotCommits, beforeRepeatCommits) {
			t.Errorf("%s changed target commits\nbefore: %+v\nafter:  %+v", tc.label, beforeRepeatCommits, gotCommits)
		}
		gotPositions, posErr := readPositionKeys(m.db, id)
		if posErr != nil {
			t.Fatalf("%s readPositionKeys: %v", tc.label, posErr)
		}
		if !reflect.DeepEqual(gotPositions, beforeRepeatPositions) {
			t.Errorf("%s changed positions\nbefore: %+v\nafter:  %+v", tc.label, beforeRepeatPositions, gotPositions)
		}
		if gotCounts := countCIHistoryRows(t, m.db, id); !reflect.DeepEqual(gotCounts, beforeRepeatCounts) {
			t.Errorf("%s changed CI history rows: got %v, want %v", tc.label, gotCounts, beforeRepeatCounts)
		}
	}
}

// TestSnapshotClearTarget checks that changing the target branch clears only
// target commits, tip, CI snapshots and ci.* position keys.
func TestSnapshotClearTarget(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)}, snapshotFaultModule(fault))
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base0", RegisteredAt: testSnapshotStart,
	}, "/clone")
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	round := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Result:    "failed",
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		if err := w.PutIssues([]Issue{{Number: 1, Title: "issue", Open: true, StateLabels: []string{"bug"}}}); err != nil {
			return err
		}
		if err := w.PutBranches([]Branch{
			{Name: "main", AppearedAt: t1, Places: []Place{{Remote: true, Commit: "c1", ChangedAt: t1}}},
		}); err != nil {
			return err
		}
		if err := w.PutWorktrees([]Worktree{
			{Path: "/clone/wt", Clone: "/clone", Branch: "main", Commit: "c1", AppearedAt: t1},
		}); err != nil {
			return err
		}
		if err := w.PutPullRequests([]PullRequest{
			{Number: 2, Title: "pr", Branch: "feature", Commit: "c2", OpenedAt: t1, AppearedAt: t1},
		}); err != nil {
			return err
		}
		if err := w.PutTarget("tip", "base1", []TargetCommit{{Commit: "c1", Subject: "s", Author: "a", SeenAt: t1}}); err != nil {
			return err
		}
		if err := w.PutCIRounds([]ciRound{round}); err != nil {
			return err
		}
		if err := w.SetCIFailing(&round.CIRound, t2); err != nil {
			return err
		}
		for key, value := range map[string]string{
			"issues.since":      "i",
			"comments.since":    "c",
			"comments.baseline": "cb",
			"pulls.since":       "p",
			"ci.last":           "c1",
			"ci.processed":      "x",
			ciJudgedPositionKey: "-",
			ciBaselineKey:       timeText(t1),
			ciSinceKey:          timeText(t1.Add(-time.Hour)),
			ciWindowKey:         timeText(t2),
			ciRecheckKey:        ciRecheckPending,
			"remote.since":      "r",
			"clone.since":       "l",
		} {
			if err := w.SetPosition(key, value); err != nil {
				return err
			}
		}
		return nil
	})
	insertCIHistoryRows(t, m.db, id, t1)
	if err := m.db.Exec(
		`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
		 VALUES (?, 502, 7, ?, 11)`, id, timeText(t1),
	).Error; err != nil {
		t.Fatalf("insert external_issue_comments: %v", err)
	}
	if err := m.db.Exec(
		`UPDATE external_positions SET read_at = ?, failures = 2, first_failure_at = ? WHERE project_id = ? AND source = ?`,
		timeText(t1), timeText(t2), id, string(SourceGitHub),
	).Error; err != nil {
		t.Fatalf("seed read state: %v", err)
	}

	err := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
		return m.clearTarget(tx, id)
	})
	if err != nil {
		t.Fatalf("clearTarget: %v", err)
	}
	if got := countCIHistoryRows(t, m.db, id); got["external_ci_attempts"] != 0 || got["external_ci_tracked"] != 0 || got["external_ci_carried"] != 0 {
		t.Errorf("CI history rows after clear = %v, want all zero", got)
	}
	wantComments := []issueCommentRow{{ProjectID: id, CommentID: 502, Issue: 7, CreatedAt: timeText(t1), Seq: 11}}
	if got := readIssueCommentRows(t, m.db); !reflect.DeepEqual(got, wantComments) {
		t.Errorf("external_issue_comments after clear = %+v, want %+v", got, wantComments)
	}

	commits, err := m.TargetCommits(m.db, id)
	if err != nil {
		t.Fatalf("TargetCommits: %v", err)
	}
	if commits == nil || len(commits) != 0 {
		t.Errorf("TargetCommits after clear = %#v, want empty", commits)
	}
	head, err := m.targetHead(m.db, id)
	if err != nil || head != "" {
		t.Errorf("targetHead after clear = %q, %v; want empty", head, err)
	}
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if facts.TargetHead != "" || facts.CI != nil || facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("target facts after clear = head %q CI %+v failure %+v since %v",
			facts.TargetHead, facts.CI, facts.CIFailure, facts.CIFailingSince)
	}
	if len(facts.Issues) != 1 || len(facts.Branches) != 1 || len(facts.Worktrees) != 1 || len(facts.PullRequests) != 1 {
		t.Errorf("other snapshots changed after clearTarget: %+v", facts)
	}
	if got, ok := facts.ReadAt[SourceGitHub]; !ok || !got.Equal(t1) {
		t.Errorf("ReadAt after clear = %v, want github %v", facts.ReadAt, t1)
	}
	var target, clearHead, baseline string
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var targetErr error
		target, clearHead, baseline, targetErr = w.Target()
		return targetErr
	})
	if target != "main" || clearHead != "" || baseline != "base1" {
		t.Errorf("Target after clear = %q/%q/%q, want main/empty/base1", target, clearHead, baseline)
	}
	var rounds []ciRound
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var roundsErr error
		rounds, roundsErr = w.CIRounds()
		return roundsErr
	})
	if rounds == nil || len(rounds) != 0 {
		t.Errorf("CIRounds after clear = %#v, want empty", rounds)
	}
	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound after clear: %v", err)
	}
	for _, key := range []string{"issues.since", "comments.since", "comments.baseline", "pulls.since", "remote.since", "clone.since"} {
		if got := in.Positions.Get(key); got == "" {
			t.Errorf("position %s was cleared", key)
		}
	}
	for _, key := range []string{
		"ci.last", "ci.processed", ciJudgedPositionKey, ciBaselineKey, ciSinceKey, ciWindowKey, ciRecheckKey,
	} {
		if got := in.Positions.Get(key); got != "" {
			t.Errorf("position %s = %q after clear, want empty", key, got)
		}
	}
	row, err := loadPositionRow(m.db, id, string(SourceGitHub))
	if err != nil {
		t.Fatalf("read github position: %v", err)
	}
	if row.readAt != timeText(t1) || row.failures != 2 || row.firstFailureAt != timeText(t2) {
		t.Errorf("read state after clear = read_at %q failures %d first %q", row.readAt, row.failures, row.firstFailureAt)
	}

	assertSnapshotNoWrite(t, fault, "second clearTarget", func() error {
		return dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
			return m.clearTarget(tx, id)
		})
	})
}

// TestSnapshotNoWriteOnRepeat checks that repeating every write with the same
// contents executes no write statement.
func TestSnapshotNoWriteOnRepeat(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)}, snapshotFaultModule(fault))
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/user/clone")
	if err := m.AddClone(m.db, id, "/session/a"); err != nil {
		t.Fatalf("AddClone: %v", err)
	}
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	issues := []Issue{{Number: 1, Title: "issue", Open: true, StateLabels: []string{"bug"}, ClosedAt: t2, ReopenedAt: t1}}
	branches := []Branch{{Name: "main", AppearedAt: t1, Places: []Place{
		{Remote: true, Commit: "r1", ChangedAt: t1},
		{Clone: "/user/clone", Commit: "l1", ChangedAt: t2},
	}}}
	worktrees := []Worktree{
		{Path: "/user/clone/wt", Clone: "/user/clone", Branch: "main", Commit: "l1", AppearedAt: t1},
	}
	pulls := []PullRequest{{Number: 4, Title: "pr", Branch: "feature", Commit: "p1", OpenedAt: t1, AppearedAt: t2}}
	commits := []TargetCommit{
		{Commit: "c2", Subject: "second", Author: "B", SeenAt: t2},
		{Commit: "c1", Subject: "first", Author: "A", SeenAt: t1},
	}
	round := ciRound{
		CIRound: CIRound{
			Commit: "c2", Attempt: 1, StartedAt: t1, FinishedAt: t2,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: t1,
		Result:    "failed",
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		if err := w.PutIssues(issues); err != nil {
			return err
		}
		if err := w.PutBranches(branches); err != nil {
			return err
		}
		if err := w.PutWorktrees(worktrees); err != nil {
			return err
		}
		if err := w.PutPullRequests(pulls); err != nil {
			return err
		}
		if err := w.PutTarget("tip", "base", commits); err != nil {
			return err
		}
		if err := w.PutCIRounds([]ciRound{round}); err != nil {
			return err
		}
		if err := w.SetCIFailing(&round.CIRound, t2); err != nil {
			return err
		}
		if err := w.SetPosition("issues.since", "i"); err != nil {
			return err
		}
		return w.SetPosition("ci.last", "c2")
	})

	cases := []struct {
		name string
		fn   func(*snapshotWriter) error
	}{
		{"PutIssues", func(w *snapshotWriter) error { return w.PutIssues(issues) }},
		{"DeleteIssues absent", func(w *snapshotWriter) error { return w.DeleteIssues([]int{999}) }},
		{"PutBranches", func(w *snapshotWriter) error { return w.PutBranches(branches) }},
		{"PutWorktrees", func(w *snapshotWriter) error { return w.PutWorktrees(worktrees) }},
		{"PutPullRequests", func(w *snapshotWriter) error { return w.PutPullRequests(pulls) }},
		{"PutTarget", func(w *snapshotWriter) error { return w.PutTarget("tip", "base", commits) }},
		{"PutCIRounds", func(w *snapshotWriter) error { return w.PutCIRounds([]ciRound{round}) }},
		{"SetCIFailing", func(w *snapshotWriter) error { return w.SetCIFailing(&round.CIRound, t2) }},
		{"SetPosition same", func(w *snapshotWriter) error { return w.SetPosition("issues.since", "i") }},
		{"SetPosition absent delete", func(w *snapshotWriter) error { return w.SetPosition("issues.missing", "") }},
		{"DeleteClones", func(w *snapshotWriter) error {
			return w.DeleteClones([]string{"/user/clone", "/missing"})
		}},
	}
	for _, tc := range cases {
		tc := tc
		assertSnapshotNoWrite(t, fault, tc.name, func() error {
			return m.commitPart(t.Context(), id, tc.fn, nil)
		})
	}
}

// TestSnapshotWritesOnlyChangedRows checks that changing one field of one row
// among at least three rows executes exactly one write statement.
func TestSnapshotWritesOnlyChangedRows(t *testing.T) {
	t.Parallel()

	newProject := func(t *testing.T) (*module, ProjectID, *dbtest.WriteFault) {
		t.Helper()
		fault := dbtest.NewWriteFault()
		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)}, snapshotFaultModule(fault))
		id := addProject(t, m, Project{
			Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/user/clone")
		return m, id, fault
	}
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)

	t.Run("PutBranches", func(t *testing.T) {
		m, id, fault := newProject(t)
		branches := []Branch{
			{Name: "alpha", AppearedAt: t1, Places: []Place{{Remote: true, Commit: "a1", ChangedAt: t1}}},
			{Name: "beta", AppearedAt: t1, Places: []Place{{Clone: "/user/clone", Commit: "b1", ChangedAt: t1}}},
			{Name: "gamma", AppearedAt: t1, Places: []Place{{Clone: "/other/clone", Commit: "g1", ChangedAt: t1}}},
		}
		snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutBranches(branches) })
		changed := []Branch{
			branches[0],
			{Name: "beta", AppearedAt: t1, Places: []Place{{Clone: "/user/clone", Commit: "b2", ChangedAt: t2}}},
			branches[2],
		}
		assertSnapshotOneWrite(t, fault, "PutBranches", func() error {
			return m.commitPart(t.Context(), id, func(w *snapshotWriter) error { return w.PutBranches(changed) }, nil)
		})
	})

	t.Run("PutWorktrees", func(t *testing.T) {
		m, id, fault := newProject(t)
		worktrees := []Worktree{
			{Path: "/user/clone/a", Clone: "/user/clone", Branch: "alpha", Commit: "a1", AppearedAt: t1},
			{Path: "/user/clone/b", Clone: "/user/clone", Branch: "beta", Commit: "b1", AppearedAt: t1},
			{Path: "/user/clone/c", Clone: "/user/clone", Branch: "gamma", Commit: "g1", AppearedAt: t1},
		}
		snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutWorktrees(worktrees) })
		changed := []Worktree{
			worktrees[0],
			{Path: "/user/clone/b", Clone: "/user/clone", Branch: "beta", Commit: "b2", AppearedAt: t2},
			worktrees[2],
		}
		assertSnapshotOneWrite(t, fault, "PutWorktrees", func() error {
			return m.commitPart(t.Context(), id, func(w *snapshotWriter) error { return w.PutWorktrees(changed) }, nil)
		})
	})

	t.Run("PutPullRequests", func(t *testing.T) {
		m, id, fault := newProject(t)
		pulls := []PullRequest{
			{Number: 1, Title: "one", Branch: "b1", Commit: "c1", OpenedAt: t1, AppearedAt: t1},
			{Number: 2, Title: "two", Branch: "b2", Commit: "c2", OpenedAt: t1, AppearedAt: t1},
			{Number: 3, Title: "three", Branch: "b3", Commit: "c3", OpenedAt: t1, AppearedAt: t1},
		}
		snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutPullRequests(pulls) })
		changed := []PullRequest{
			pulls[0],
			{Number: 2, Title: "two-updated", Branch: "b2", Commit: "c2", OpenedAt: t1, AppearedAt: t1},
			pulls[2],
		}
		assertSnapshotOneWrite(t, fault, "PutPullRequests", func() error {
			return m.commitPart(t.Context(), id, func(w *snapshotWriter) error { return w.PutPullRequests(changed) }, nil)
		})
	})

	t.Run("PutTarget", func(t *testing.T) {
		m, id, fault := newProject(t)
		commits := []TargetCommit{
			{Commit: "c1", Subject: "first", Author: "A", SeenAt: t1},
			{Commit: "c2", Subject: "second", Author: "B", SeenAt: t2},
			{Commit: "c3", Subject: "third", Author: "C", SeenAt: t3},
		}
		snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutTarget("tip", "base", commits) })
		changed := []TargetCommit{
			commits[0],
			{Commit: "c2", Subject: "second", Author: "B2", SeenAt: t2},
			commits[2],
		}
		assertSnapshotOneWrite(t, fault, "PutTarget", func() error {
			return m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
				return w.PutTarget("tip", "base", changed)
			}, nil)
		})
	})
}

// TestSnapshotCIHistoryRows checks the CI history writer helpers: attempts,
// tracked rows with nullable times, carried row updates and deletion, and
// cross-project isolation.
func TestSnapshotCIHistoryRows(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	t1 := testSnapshotStart
	t2 := t1.Add(time.Hour)
	a := addProject(t, m, Project{Name: "example/a", Target: "main", Baseline: "base", RegisteredAt: t1}, "/clone-a")
	b := addProject(t, m, Project{Name: "example/b", Target: "main", Baseline: "base", RegisteredAt: t1}, "/clone-b")

	seed := func(id ProjectID, label string) {
		snapshotWrite(t, m, id, func(w *snapshotWriter) error {
			if err := w.SaveCIAttempt(ciAttemptRow{
				Run: 10, Attempt: 2, Commit: label, CreatedAt: t1, StartedAt: t1,
				FinishedAt: t2, Conclusion: "failure", FailedJobs: []string{"unit"},
				URL: "https://example.test/" + label,
			}); err != nil {
				return err
			}
			if err := w.InsertCITracked(ciTrackedRow{
				Run: 10, Commit: label, CreatedAt: t1, TrackedAt: t1, LastReadAt: t2,
			}); err != nil {
				return err
			}
			if err := w.InsertCITracked(ciTrackedRow{
				Run: 11, Commit: label, CreatedAt: t1,
			}); err != nil {
				return err
			}
			if err := w.tx.Exec(
				`INSERT INTO external_ci_carried
					(project_id, "commit", created_at, announced, listing, list_failed_at, list_failures)
				 VALUES (?, ?, ?, 0, '', NULL, 0)`,
				id, label, timeText(t1),
			).Error; err != nil {
				return err
			}
			return w.UpdateCICarried(ciCarriedRow{
				Commit: label, CreatedAt: t1, Announced: 2, Listing: ciCarriedListingDone,
				ListFailedAt: t1, ListFailures: 1,
			})
		})
	}
	seed(a, "c-a")
	seed(b, "c-b")

	verify := func(id ProjectID, label string) {
		t.Helper()
		var (
			attempts []ciAttemptRow
			tracked  []ciTrackedRow
			carried  ciCarriedRow
			exists   bool
		)
		ciHistoryRead(t, m, func(tx *gorm.DB) error {
			var err error
			if attempts, err = loadCIAttemptsByCommit(tx, id, label); err != nil {
				return err
			}
			if tracked, err = loadCITracked(tx, id); err != nil {
				return err
			}
			carried, exists, err = loadCICarriedByCommit(tx, id, label)
			return err
		})
		if len(attempts) != 1 || attempts[0].Run != 10 || attempts[0].Attempt != 2 ||
			!slices.Equal(attempts[0].FailedJobs, []string{"unit"}) ||
			!attempts[0].FinishedAt.Equal(t2) {
			t.Errorf("attempts for %s = %+v", label, attempts)
		}
		if len(tracked) != 2 || tracked[0].Run != 11 || !tracked[0].LastReadAt.IsZero() ||
			tracked[1].Run != 10 || !tracked[1].LastReadAt.Equal(t2) ||
			!tracked[1].TrackedAt.Equal(t1) {
			t.Errorf("tracked rows for %s = %+v", label, tracked)
		}
		if !exists || carried.Commit != label || carried.Announced != 2 ||
			carried.Listing != ciCarriedListingDone || !carried.ListFailedAt.Equal(t1) ||
			carried.ListFailures != 1 {
			t.Errorf("carried row for %s = %+v exists %v", label, carried, exists)
		}
	}
	verify(a, "c-a")
	verify(b, "c-b")

	// Update one project's tracked row and delete only its carried row.
	snapshotWrite(t, m, a, func(w *snapshotWriter) error {
		if err := w.SetCITrackedLastRead(11, t2); err != nil {
			return err
		}
		return w.DeleteCICarried("c-a")
	})
	ciHistoryRead(t, m, func(tx *gorm.DB) error {
		if _, exists, err := loadCICarriedByCommit(tx, a, "c-a"); err != nil || exists {
			t.Errorf("carried c-a after delete: exists %v err %v", exists, err)
		}
		if _, exists, err := loadCICarriedByCommit(tx, b, "c-b"); err != nil || !exists {
			t.Errorf("carried c-b after other project delete: exists %v err %v", exists, err)
		}
		row, found, err := loadCITrackedRun(tx, a, 11)
		if err != nil || !found || !row.LastReadAt.Equal(t2) {
			t.Errorf("updated tracked run 11 = %+v found %v err %v", row, found, err)
		}
		other, found, err := loadCITrackedRun(tx, b, 11)
		if err != nil || !found || !other.LastReadAt.IsZero() {
			t.Errorf("other project tracked run 11 = %+v found %v err %v", other, found, err)
		}
		return nil
	})
}
