package notify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/config"
	cfgjson "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type migrateMark struct {
	ProjectID int64 `gorm:"column:project_id"`
	Issue     int64 `gorm:"column:issue"`
	Seq       int64 `gorm:"column:seq"`
}

type commentedIssuesCall struct {
	through int64
	handle  *gorm.DB
}

type migrateExternal struct {
	external.Service

	mu    sync.Mutex
	refs  []external.IssueRef
	err   error
	calls []commentedIssuesCall
}

func (f *migrateExternal) CommentedIssues(tx *gorm.DB, through int64) ([]external.IssueRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, commentedIssuesCall{through: through, handle: tx})
	if f.err != nil {
		return nil, f.err
	}
	return append([]external.IssueRef(nil), f.refs...), nil
}

func (f *migrateExternal) callsSnapshot() []commentedIssuesCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]commentedIssuesCall(nil), f.calls...)
}

func (f *migrateExternal) setError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func readIssueMarks(t *testing.T, db *gorm.DB) []migrateMark {
	t.Helper()
	var rows []migrateMark
	if err := db.Raw("SELECT project_id, issue, seq FROM notify_issue_marks ORDER BY project_id, issue").Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_issue_marks: %v", err)
	}
	return rows
}

func setIssueMarkUpgradeSeq(t *testing.T, db *gorm.DB, seq int64) {
	t.Helper()
	if err := db.Exec("UPDATE notify_issue_marks SET seq = ? WHERE project_id = 0 AND issue = 0", seq).Error; err != nil {
		t.Fatalf("set issue mark upgrade seq: %v", err)
	}
}

func execSQL(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func TestNotifyMigrateBackfillsIssueMarksAndKeepsExisting(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	setIssueMarkUpgradeSeq(t, db, 100)
	execSQL(t, db, "INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 1, 41, 50)

	ext := &migrateExternal{refs: []external.IssueRef{
		{ProjectID: 1, Issue: 41},
		{ProjectID: 1, Issue: 42},
		{ProjectID: 2, Issue: 7},
	}}
	m := &module{db: db, external: ext, session: &fakeSession{}}

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	calls := ext.callsSnapshot()
	if len(calls) != 1 {
		t.Fatalf("CommentedIssues calls = %d, want 1", len(calls))
	}
	if calls[0].through != 100 {
		t.Errorf("CommentedIssues through = %d, want 100", calls[0].through)
	}
	if calls[0].handle == nil || calls[0].handle == db {
		t.Errorf("CommentedIssues handle = %p, want the migration transaction", calls[0].handle)
	}

	want := []migrateMark{
		{ProjectID: 1, Issue: 41, Seq: 50},
		{ProjectID: 1, Issue: 42, Seq: 100},
		{ProjectID: 2, Issue: 7, Seq: 100},
	}
	if got := readIssueMarks(t, db); !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks = %+v, want %+v", got, want)
	}

	if err := m.migrate(t.Context()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if got := len(ext.callsSnapshot()); got != 1 {
		t.Errorf("CommentedIssues calls after second Migrate = %d, want 1", got)
	}
	if got := readIssueMarks(t, db); !slices.Equal(got, want) {
		t.Errorf("notify_issue_marks after second Migrate = %+v, want %+v", got, want)
	}
}

func TestNotifyMigrateZeroSeqDeletesMarkerOnly(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 1, 41, 50)
	ext := &migrateExternal{}
	m := &module{db: db, external: ext}

	if err := m.migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	calls := ext.callsSnapshot()
	if len(calls) != 1 || calls[0].through != 0 {
		t.Fatalf("CommentedIssues calls = %+v, want one call with through 0", calls)
	}
	want := []migrateMark{{ProjectID: 1, Issue: 41, Seq: 50}}
	if got := readIssueMarks(t, db); !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks = %+v, want %+v", got, want)
	}
}

func TestNotifyMigrateNoMarkerIsNoOp(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0")
	ext := &migrateExternal{refs: []external.IssueRef{{ProjectID: 1, Issue: 41}}}
	m := &module{db: db, external: ext}
	before := dbtest.Dump(t, db)

	if err := m.migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if got := len(ext.callsSnapshot()); got != 0 {
		t.Errorf("CommentedIssues calls without marker = %d, want 0", got)
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed without marker\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestNotifyMigrateSQLOnlyKeepsMarkerThenBackfills(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0002_notify_positions_shelved.sql"))
	if err := old.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "external", 42).Error; err != nil {
		t.Fatalf("seed external position: %v", err)
	}
	createdAt := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	for _, number := range []int64{97, 100} {
		if err := old.Exec("INSERT INTO notifications (number, event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			number, "ledger", createdAt, "notice", "{}", createdAt).Error; err != nil {
			t.Fatalf("seed notification %d: %v", number, err)
		}
	}
	if err := old.Exec("DELETE FROM notifications WHERE number = ?", 100).Error; err != nil {
		t.Fatalf("delete notification 100: %v", err)
	}
	if err := old.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", 7, 97).Error; err != nil {
		t.Fatalf("seed recipient: %v", err)
	}
	closeOld()

	db, _ := openNotifyMigrationsAt(t, path, Module(Options{}))
	if got, want := appliedNotifyMigrations(t, db), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql"}; !slices.Equal(got, want) {
		t.Fatalf("applied notify migrations = %v, want %v", got, want)
	}
	if got, want := readIssueMarks(t, db), []migrateMark{{ProjectID: 0, Issue: 0, Seq: 42}}; !slices.Equal(got, want) {
		t.Fatalf("marker after SQL migrations = %+v, want %+v", got, want)
	}
	type notifyReadRow struct {
		SessionID int64      `gorm:"column:session_id"`
		Acked     int64      `gorm:"column:acked"`
		Offered   int64      `gorm:"column:offered"`
		QueriedAt *time.Time `gorm:"column:queried_at"`
	}
	readRows := func() []notifyReadRow {
		t.Helper()
		var rows []notifyReadRow
		if err := db.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id").Scan(&rows).Error; err != nil {
			t.Fatalf("read notify_reads: %v", err)
		}
		return rows
	}
	wantReads := []notifyReadRow{{SessionID: 0, Acked: 0, Offered: 100, QueriedAt: nil}}
	if got := readRows(); !slices.Equal(got, wantReads) {
		t.Fatalf("marker after SQL migrations = %+v, want %+v", got, wantReads)
	}
	var recipient struct {
		DeliveredAt *time.Time `gorm:"column:delivered_at"`
	}
	if err := db.Raw("SELECT delivered_at FROM notification_recipients WHERE session_id = ? AND number = ?", 7, 97).Scan(&recipient).Error; err != nil {
		t.Fatalf("read backfilled recipient: %v", err)
	}
	if recipient.DeliveredAt == nil || !recipient.DeliveredAt.Equal(createdAt) {
		t.Fatalf("recipient delivered_at after SQL migrations = %v, want %v", recipient.DeliveredAt, createdAt)
	}

	ext := &migrateExternal{refs: []external.IssueRef{{ProjectID: 1, Issue: 41}}}
	m := &module{db: db, external: ext}
	if err := m.migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	want := []migrateMark{{ProjectID: 1, Issue: 41, Seq: 42}}
	if got := readIssueMarks(t, db); !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks after Migrate = %+v, want %+v", got, want)
	}
	if got := readRows(); !slices.Equal(got, wantReads) {
		t.Fatalf("notify_reads marker after issue mark migration = %+v, want %+v", got, wantReads)
	}

	sess := &fakeSession{}
	sess.setSessions(
		session.Session{ID: 7, Name: "recipient"},
		session.Session{ID: 8, Name: "other"},
	)
	m.session = sess
	if err := m.migrateReads(t.Context()); err != nil {
		t.Fatalf("migrateNotifyReads: %v", err)
	}
	wantBackfilled := []notifyReadRow{
		{SessionID: 7, Acked: 0, Offered: 100, QueriedAt: nil},
		{SessionID: 8, Acked: 0, Offered: 100, QueriedAt: nil},
	}
	if got := readRows(); !slices.Equal(got, wantBackfilled) {
		t.Fatalf("notify_reads after read migration = %+v, want %+v", got, wantBackfilled)
	}
}

func TestNotifyMigrateRequiresIssueMarksTable(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	db, _ := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0002_notify_positions_shelved.sql"))
	ext := &migrateExternal{refs: []external.IssueRef{{ProjectID: 1, Issue: 41}}}
	m := &module{db: db, external: ext}

	err := m.migrate(t.Context())
	if err == nil {
		t.Fatal("Migrate without notify_issue_marks table returned nil error")
	}
	if !strings.Contains(err.Error(), "notify_issue_marks") {
		t.Errorf("Migrate error = %q, want mention of notify_issue_marks", err)
	}
	if got := len(ext.callsSnapshot()); got != 0 {
		t.Errorf("CommentedIssues calls without table = %d, want 0", got)
	}
}

func TestNotifyMigrateRollsBackEachWriteAndRetries(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-notify-migrate-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), faultModule)
	setIssueMarkUpgradeSeq(t, db, 100)
	execSQL(t, db, "INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 1, 41, 50)

	ext := &migrateExternal{refs: []external.IssueRef{
		{ProjectID: 1, Issue: 41},
		{ProjectID: 1, Issue: 42},
		{ProjectID: 2, Issue: 7},
	}}
	m := &module{db: db, external: ext}
	dbtest.FailEachWrite(t, db, fault, func() error {
		return m.migrate(t.Context())
	})

	want := []migrateMark{
		{ProjectID: 1, Issue: 41, Seq: 50},
		{ProjectID: 1, Issue: 42, Seq: 100},
		{ProjectID: 2, Issue: 7, Seq: 100},
	}
	if got := readIssueMarks(t, db); !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks after write failures = %+v, want %+v", got, want)
	}
}

func TestNotifyMigrateQueryErrorRollsBackThenRetries(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	setIssueMarkUpgradeSeq(t, db, 100)
	failure := errors.New("comment query failed")
	ext := &migrateExternal{err: failure, refs: []external.IssueRef{{ProjectID: 1, Issue: 41}}}
	m := &module{db: db, external: ext}
	before := dbtest.Dump(t, db)

	err := m.migrate(t.Context())
	if !errors.Is(err, failure) {
		t.Fatalf("Migrate error = %v, want %v", err, failure)
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed after query error\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if got, want := readIssueMarks(t, db), []migrateMark{{ProjectID: 0, Issue: 0, Seq: 100}}; !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks after query error = %+v, want %+v", got, want)
	}

	ext.setError(nil)
	if err := m.migrate(t.Context()); err != nil {
		t.Fatalf("Migrate retry: %v", err)
	}
	want := []migrateMark{{ProjectID: 1, Issue: 41, Seq: 100}}
	if got := readIssueMarks(t, db); !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks after retry = %+v, want %+v", got, want)
	}
}

func externalMigrationsThrough(t *testing.T, last string) core.Module {
	t.Helper()
	dir := filepath.Join("..", "external", "migrations", "sqlite")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading external migrations: %v", err)
	}
	files := fstest.MapFS{}
	included := false
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() > last {
			continue
		}
		body, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			t.Fatalf("reading external migration %s: %v", entry.Name(), readErr)
		}
		files["sqlite/"+entry.Name()] = &fstest.MapFile{Data: body}
		if entry.Name() == last {
			included = true
		}
	}
	if !included {
		t.Fatalf("external migration %s not found", last)
	}
	return core.Module{
		Name:      external.ModuleName,
		Resources: []any{db.Migrations{FS: files}},
	}
}

func TestNotifyMigrateRunsAfterExternalMigrationsInDrive(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	clk := testclock.New(at)
	path := filepath.Join(t.TempDir(), "state.db")

	oldExt, closeExt := openNotifyMigrationsAt(t, path, externalMigrationsThrough(t, "0003_issue_metadata.sql"))
	execSQL(t, oldExt, `INSERT INTO projects (id, repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		1, 101, "example/one", "main", "", "", at)
	execSQL(t, oldExt, `INSERT INTO projects (id, repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		2, 102, "example/two", "main", "", "", at)
	for _, row := range []struct {
		seq       int64
		projectID int64
		issue     int
		commentID int
	}{
		{seq: 5, projectID: 1, issue: 41, commentID: 1},
		{seq: 8, projectID: 1, issue: 42, commentID: 2},
		{seq: 10, projectID: 2, issue: 7, commentID: 3},
		{seq: 15, projectID: 1, issue: 43, commentID: 4},
	} {
		data := `{"comment_id":` + strconv.Itoa(row.commentID) + `,"issue":` + strconv.Itoa(row.issue) + `}`
		execSQL(t, oldExt, `INSERT INTO external_changes (seq, project_id, kind, at, data) VALUES (?, ?, ?, ?, ?)`,
			row.seq, row.projectID, "issue-comment", at.Format(time.RFC3339), data)
	}
	closeExt()

	oldNotify, closeNotify := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0002_notify_positions_shelved.sql"))
	execSQL(t, oldNotify, "INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "external", 10)
	closeNotify()

	dsn := dbtx.DSN(path)
	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(sqlite.Module())
	reg.Register(speedhttp.Module())
	reg.Register(changelogdb.Module())
	reg.Register(testDefaultsModule(t, dsn))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), &fakeSession{}))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	reg.Register(external.Module(external.Options{Clock: clk, PollInterval: time.Hour}))
	reg.Register(Module(Options{Clock: clk, Retention: time.Hour}))

	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg.Supply(reader, config.ModuleName)

	err = reg.Drive(t.Context(), core.Drive{
		Depth: core.StageMigrate,
		Participants: []string{
			sqlite.ModuleName, speedhttp.ModuleName, changelogdb.ModuleName, external.ModuleName, ModuleName,
			"test-session", "test-ledger",
		},
		Action: func(_ context.Context, r *core.Registry) error {
			database, resolveErr := core.Resolve[db.Database](r)
			if resolveErr != nil {
				return resolveErr
			}
			handle := database.DB()
			var comments int64
			if scanErr := handle.Raw("SELECT COUNT(*) FROM external_issue_comments").Scan(&comments).Error; scanErr != nil {
				return fmt.Errorf("count external_issue_comments: %w", scanErr)
			}
			if comments != 4 {
				t.Errorf("external_issue_comments rows = %d, want 4", comments)
			}
			want := []migrateMark{
				{ProjectID: 1, Issue: 41, Seq: 10},
				{ProjectID: 1, Issue: 42, Seq: 10},
				{ProjectID: 2, Issue: 7, Seq: 10},
			}
			if got := readIssueMarks(t, handle); !slices.Equal(got, want) {
				t.Errorf("notify_issue_marks after Drive = %+v, want %+v", got, want)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
}

func readTrainPosition(t *testing.T, db *gorm.DB) (int64, bool) {
	t.Helper()
	var rows []struct {
		Seq int64 `gorm:"column:seq"`
	}
	if err := db.Raw("SELECT seq FROM notify_positions WHERE stream = ?", streamTrain).Scan(&rows).Error; err != nil {
		t.Fatalf("read train position: %v", err)
	}
	if len(rows) == 0 {
		return 0, false
	}
	return rows[0].Seq, true
}

func countNotifications(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Raw("SELECT count(*) FROM notifications").Scan(&count).Error; err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	return count
}

type migrateReadRow struct {
	SessionID int64      `gorm:"column:session_id"`
	Acked     int64      `gorm:"column:acked"`
	Offered   int64      `gorm:"column:offered"`
	QueriedAt *time.Time `gorm:"column:queried_at"`
}

func readMigrateReadRows(t *testing.T, db *gorm.DB) []migrateReadRow {
	t.Helper()
	var rows []migrateReadRow
	if err := db.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id").Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	return rows
}

func requireMigrateReadRows(t *testing.T, db *gorm.DB, want []migrateReadRow, times map[int64]time.Time) {
	t.Helper()
	rows := readMigrateReadRows(t, db)
	if len(rows) != len(want) {
		t.Fatalf("notify_reads = %+v, want %+v", rows, want)
	}
	for i, expected := range want {
		row := rows[i]
		if row.SessionID != expected.SessionID || row.Acked != expected.Acked || row.Offered != expected.Offered {
			t.Errorf("notify_reads[%d] = %+v, want session %d acked %d offered %d",
				i, row, expected.SessionID, expected.Acked, expected.Offered)
		}
		wantAt, hasTime := times[expected.SessionID]
		if !hasTime {
			if row.QueriedAt != nil {
				t.Errorf("notify_reads[%d].queried_at = %v, want NULL", i, *row.QueriedAt)
			}
			continue
		}
		if row.QueriedAt == nil || !row.QueriedAt.Equal(wantAt) {
			t.Errorf("notify_reads[%d].queried_at = %v, want %v", i, row.QueriedAt, wantAt)
		}
	}
}

func TestNotifyMigrateReadsBackfillsAndMergesSessions(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "UPDATE notify_reads SET acked = 9, offered = 100 WHERE session_id = 0")
	queriedAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
		5, 40, 30, queriedAt)

	sess := &fakeSession{}
	sess.setSessions(
		session.Session{ID: 5, Name: "existing"},
		session.Session{ID: 8, Name: "missing"},
	)
	m := &module{db: db, session: sess}
	if err := m.migrateReads(t.Context()); err != nil {
		t.Fatalf("migrateReads: %v", err)
	}
	if got := sess.allCallCount(); got != 1 {
		t.Errorf("session.All calls = %d, want 1", got)
	}
	if handle := sess.lastAllHandle(); handle == nil || handle == db {
		t.Errorf("session.All handle = %p, want the migration write transaction", handle)
	}
	requireMigrateReadRows(t, db, []migrateReadRow{
		{SessionID: 5, Acked: 40, Offered: 100},
		{SessionID: 8, Acked: 0, Offered: 100},
	}, map[int64]time.Time{5: queriedAt})

	second := &fakeSession{}
	second.setSessions(
		session.Session{ID: 5, Name: "existing"},
		session.Session{ID: 8, Name: "missing"},
	)
	m.session = second
	before := dbtest.Dump(t, db)
	if err := m.migrateReads(t.Context()); err != nil {
		t.Fatalf("second migrateReads: %v", err)
	}
	if got := second.allCallCount(); got != 0 {
		t.Errorf("second session.All calls = %d, want 0", got)
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed on second migrateReads without marker\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestNotifyMigrateReadsKeepsHigherOffered(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "UPDATE notify_reads SET offered = 100 WHERE session_id = 0")
	queriedAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
		5, 20, 150, queriedAt)
	sess := &fakeSession{}
	sess.setSessions(session.Session{ID: 5, Name: "existing"})
	m := &module{db: db, session: sess}

	if err := m.migrateReads(t.Context()); err != nil {
		t.Fatalf("migrateReads: %v", err)
	}
	requireMigrateReadRows(t, db, []migrateReadRow{
		{SessionID: 5, Acked: 20, Offered: 150},
	}, map[int64]time.Time{5: queriedAt})
}

func TestNotifyMigrateReadsZeroMarkerCreatesRowsAndDeletesMarker(t *testing.T) {
	t.Parallel()
	t.Run("creates rows for sessions", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		sess := &fakeSession{}
		sess.setSessions(
			session.Session{ID: 5, Name: "one"},
			session.Session{ID: 8, Name: "two"},
		)
		m := &module{db: db, session: sess}

		if err := m.migrateReads(t.Context()); err != nil {
			t.Fatalf("migrateReads: %v", err)
		}
		if got := sess.allCallCount(); got != 1 {
			t.Errorf("session.All calls = %d, want 1", got)
		}
		requireMigrateReadRows(t, db, []migrateReadRow{
			{SessionID: 5, Acked: 0, Offered: 0},
			{SessionID: 8, Acked: 0, Offered: 0},
		}, nil)
		if got := readMigrateReadRows(t, db); len(got) != 2 {
			t.Errorf("notify_reads rows = %+v, want only session rows", got)
		}
	})

	t.Run("deletes marker without sessions", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		sess := &fakeSession{}
		m := &module{db: db, session: sess}

		if err := m.migrateReads(t.Context()); err != nil {
			t.Fatalf("migrateReads: %v", err)
		}
		if got := sess.allCallCount(); got != 1 {
			t.Errorf("session.All calls = %d, want 1", got)
		}
		if got := readMigrateReadRows(t, db); len(got) != 0 {
			t.Errorf("notify_reads rows = %+v, want none", got)
		}
	})
}

func TestNotifyMigrateReadsNoMarkerIsNoOp(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "DELETE FROM notify_reads WHERE session_id = 0")
	queriedAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
		5, 12, 34, queriedAt)
	sess := &fakeSession{}
	sess.setSessions(
		session.Session{ID: 5, Name: "one"},
		session.Session{ID: 8, Name: "two"},
	)
	m := &module{db: db, session: sess}
	before := dbtest.Dump(t, db)

	if err := m.migrateReads(t.Context()); err != nil {
		t.Fatalf("migrateReads: %v", err)
	}
	if got := sess.allCallCount(); got != 0 {
		t.Errorf("session.All calls without marker = %d, want 0", got)
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed without marker\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestNotifyMigrateReadsErrorsRollBackThenRetry(t *testing.T) {
	t.Parallel()
	queriedAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	wantRows := []migrateReadRow{
		{SessionID: 5, Acked: 40, Offered: 100},
		{SessionID: 8, Acked: 0, Offered: 100},
	}
	wantTimes := map[int64]time.Time{5: queriedAt}

	t.Run("session service unavailable", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		execSQL(t, db, "UPDATE notify_reads SET offered = 100 WHERE session_id = 0")
		execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
			5, 40, 30, queriedAt)
		m := &module{db: db}
		before := dbtest.Dump(t, db)

		err := m.migrateReads(t.Context())
		if err == nil || !strings.Contains(err.Error(), "session service is unavailable") {
			t.Fatalf("migrateReads error = %v, want unavailable session service", err)
		}
		if after := dbtest.Dump(t, db); after != before {
			t.Errorf("database changed without session service\nbefore:\n%s\nafter:\n%s", before, after)
		}

		sess := &fakeSession{}
		sess.setSessions(
			session.Session{ID: 5, Name: "existing"},
			session.Session{ID: 8, Name: "missing"},
		)
		m.session = sess
		if err := m.migrateReads(t.Context()); err != nil {
			t.Fatalf("migrateReads retry: %v", err)
		}
		requireMigrateReadRows(t, db, wantRows, wantTimes)
	})

	t.Run("session list error", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		execSQL(t, db, "UPDATE notify_reads SET offered = 100 WHERE session_id = 0")
		execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
			5, 40, 30, queriedAt)
		failure := errors.New("session list failed")
		sess := &fakeSession{}
		sess.setSessions(
			session.Session{ID: 5, Name: "existing"},
			session.Session{ID: 8, Name: "missing"},
		)
		sess.setAllErr(failure)
		m := &module{db: db, session: sess}
		before := dbtest.Dump(t, db)

		err := m.migrateReads(t.Context())
		if !errors.Is(err, failure) {
			t.Fatalf("migrateReads error = %v, want %v", err, failure)
		}
		if after := dbtest.Dump(t, db); after != before {
			t.Errorf("database changed after session list error\nbefore:\n%s\nafter:\n%s", before, after)
		}

		sess.setAllErr(nil)
		if err := m.migrateReads(t.Context()); err != nil {
			t.Fatalf("migrateReads retry: %v", err)
		}
		requireMigrateReadRows(t, db, wantRows, wantTimes)
	})

	t.Run("write errors roll back", func(t *testing.T) {
		t.Parallel()
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "test-notify-reads-migrate-fault",
			Resources: []any{fault.Plugin()},
		}
		db := dbtest.Open(t, Module(Options{}), faultModule)
		execSQL(t, db, "UPDATE notify_reads SET offered = 100 WHERE session_id = 0")
		execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
			5, 40, 30, queriedAt)
		sess := &fakeSession{}
		sess.setSessions(
			session.Session{ID: 5, Name: "existing"},
			session.Session{ID: 8, Name: "missing"},
		)
		m := &module{db: db, session: sess}

		dbtest.FailEachWrite(t, db, fault, func() error {
			return m.migrateReads(t.Context())
		})
		requireMigrateReadRows(t, db, wantRows, wantTimes)
	})

	t.Run("marker delete row count mismatch", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		execSQL(t, db, "UPDATE notify_reads SET offered = 100 WHERE session_id = 0")
		execSQL(t, db, "INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)",
			5, 40, 30, queriedAt)
		execSQL(t, db, `CREATE TRIGGER ignore_read_marker_delete BEFORE DELETE ON notify_reads
			WHEN OLD.session_id = 0 BEGIN SELECT RAISE(IGNORE); END`)
		sess := &fakeSession{}
		sess.setSessions(
			session.Session{ID: 5, Name: "existing"},
			session.Session{ID: 8, Name: "missing"},
		)
		m := &module{db: db, session: sess}
		before := dbtest.Dump(t, db)

		err := m.migrateReads(t.Context())
		if err == nil || !strings.Contains(err.Error(), "deleted 0 rows, want 1") {
			t.Fatalf("migrateReads error = %v, want deleted 0 rows", err)
		}
		if after := dbtest.Dump(t, db); after != before {
			t.Errorf("database changed after marker delete mismatch\nbefore:\n%s\nafter:\n%s", before, after)
		}

		execSQL(t, db, "DROP TRIGGER ignore_read_marker_delete")
		if err := m.migrateReads(t.Context()); err != nil {
			t.Fatalf("migrateReads retry: %v", err)
		}
		requireMigrateReadRows(t, db, wantRows, wantTimes)
	})
}

// TestModuleMigrateTrainWritesLatestPosition checks Migrate writes the latest train source bound when no train position exists.
func TestModuleMigrateTrainWritesLatestPosition(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	fm := &fakeTrainManager{}
	fm.setBounds(1, 12)
	ext := &migrateExternal{}
	m := &module{db: db, external: ext, session: &fakeSession{}, train: fm}

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if seq, ok := readTrainPosition(t, db); !ok || seq != 12 {
		t.Fatalf("train position = %d (present %v), want 12", seq, ok)
	}
	boundsCalls := fm.boundsSnapshot()
	if len(boundsCalls) != 1 {
		t.Fatalf("SourceBounds calls = %d, want 1", len(boundsCalls))
	}
	if boundsCalls[0] == nil || boundsCalls[0] == db {
		t.Errorf("SourceBounds handle = %p, want the migration transaction", boundsCalls[0])
	}
	if got := countNotifications(t, db); got != 0 {
		t.Errorf("notifications after Migrate = %d, want 0", got)
	}
	if queries := fm.eventsQueries(); len(queries) != 0 {
		t.Errorf("SourceEvents calls after Migrate = %d, want 0", len(queries))
	}
	if got := fm.subscribeCount(); got != 0 {
		t.Errorf("Subscribe calls after Migrate = %d, want 0", got)
	}
	if fm.startCount() != 0 || fm.stopCount() != 0 || fm.resolveCount() != 0 {
		t.Errorf("train manager lifecycle calls after Migrate = start %d stop %d resolve %d, want 0",
			fm.startCount(), fm.stopCount(), fm.resolveCount())
	}

	fm.setBounds(1, 20)
	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if seq, ok := readTrainPosition(t, db); !ok || seq != 12 {
		t.Errorf("train position after second Migrate = %d (present %v), want 12", seq, ok)
	}
	if got := len(fm.boundsSnapshot()); got != 1 {
		t.Errorf("SourceBounds calls after second Migrate = %d, want 1", got)
	}
}

// TestModuleMigrateTrainKeepsExistingPosition checks Migrate leaves an existing train position unchanged without reading bounds.
func TestModuleMigrateTrainKeepsExistingPosition(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0")
	execSQL(t, db, "INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", streamTrain, 4)
	fm := &fakeTrainManager{}
	fm.setBounds(1, 12)
	m := &module{db: db, external: &migrateExternal{}, session: &fakeSession{}, train: fm}

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if seq, ok := readTrainPosition(t, db); !ok || seq != 4 {
		t.Fatalf("train position = %d (present %v), want 4", seq, ok)
	}
	if got := len(fm.boundsSnapshot()); got != 0 {
		t.Errorf("SourceBounds calls with existing position = %d, want 0", got)
	}
}

// TestModuleMigrateTrainEmptyTableWritesZero checks Migrate writes zero train position when the train source has no events.
func TestModuleMigrateTrainEmptyTableWritesZero(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0")
	fm := &fakeTrainManager{}
	fm.setBounds(1, 0)
	m := &module{db: db, external: &migrateExternal{}, session: &fakeSession{}, train: fm}

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if seq, ok := readTrainPosition(t, db); !ok || seq != 0 {
		t.Fatalf("train position = %d (present %v), want 0 written", seq, ok)
	}
}

// TestModuleMigrateTrainDisabledSkips checks Migrate neither creates nor changes train positions while train is disabled.
func TestModuleMigrateTrainDisabledSkips(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0")
	execSQL(t, db, "DELETE FROM notify_reads WHERE session_id = 0")
	execSQL(t, db, "INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", streamLedger, 42)
	m := &module{db: db, external: &migrateExternal{}, session: &fakeSession{}}
	before := dbtest.Dump(t, db)

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, ok := readTrainPosition(t, db); ok {
		t.Fatal("train position row created while train is disabled")
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed while train is disabled\nbefore:\n%s\nafter:\n%s", before, after)
	}

	execSQL(t, db, "INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", streamTrain, 7)
	before = dbtest.Dump(t, db)
	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if seq, ok := readTrainPosition(t, db); !ok || seq != 7 {
		t.Fatalf("train position = %d (present %v), want existing 7 kept", seq, ok)
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed while train is disabled with existing row\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestModuleMigrateTrainBoundsErrorRollsBack checks a SourceBounds error leaves Migrate without a train position.
func TestModuleMigrateTrainBoundsErrorRollsBack(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	execSQL(t, db, "DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0")
	failure := errors.New("train bounds failed")
	fm := &fakeTrainManager{}
	fm.setBoundsErr(failure)
	m := &module{db: db, external: &migrateExternal{}, session: &fakeSession{}, train: fm}
	before := dbtest.Dump(t, db)

	err := Module(Options{}).Migrate(t.Context(), nil, m)
	if !errors.Is(err, failure) {
		t.Fatalf("Migrate error = %v, want %v", err, failure)
	}
	if _, ok := readTrainPosition(t, db); ok {
		t.Fatal("train position row written after SourceBounds error")
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed after SourceBounds error\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestModuleMigrateTrainWriteErrorRollsBack checks a failed train position write rolls back and retries on the next Migrate.
func TestModuleMigrateTrainWriteErrorRollsBack(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-notify-train-migrate-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), faultModule)
	execSQL(t, db, "DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0")
	fm := &fakeTrainManager{}
	fm.setBounds(1, 12)
	m := &module{db: db, external: &migrateExternal{}, session: &fakeSession{}, train: fm}
	before := dbtest.Dump(t, db)

	fault.Arm(1)
	err := Module(Options{}).Migrate(t.Context(), nil, m)
	fault.Arm(0)
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("Migrate error = %v, want %v", err, dbtest.ErrInjected)
	}
	if _, ok := readTrainPosition(t, db); ok {
		t.Fatal("train position row written after write failure")
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Errorf("database changed after write failure\nbefore:\n%s\nafter:\n%s", before, after)
	}

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate retry: %v", err)
	}
	if seq, ok := readTrainPosition(t, db); !ok || seq != 12 {
		t.Fatalf("train position after retry = %d (present %v), want 12", seq, ok)
	}
}
