package dbtx_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

type fnError struct{ message string }

func (e *fnError) Error() string { return e.message }

type noteModel struct {
	ID   int64
	Body string
}

func (noteModel) TableName() string { return "notes" }

type settingModel struct {
	ID    int64
	Value string
}

func (settingModel) TableName() string { return "settings" }

type modelQueries struct {
	notes    []noteModel
	one      []noteModel
	first    noteModel
	table    []noteModel
	settings []settingModel
}

func runModelQueries(tx *gorm.DB) (modelQueries, error) {
	var got modelQueries
	if err := tx.Find(&got.notes).Error; err != nil {
		return got, err
	}
	if err := tx.Where("id = ?", 2).Limit(1).Find(&got.one).Error; err != nil {
		return got, err
	}
	if err := tx.First(&got.first, 2).Error; err != nil {
		return got, err
	}
	if err := tx.Table("notes").Find(&got.table).Error; err != nil {
		return got, err
	}
	if err := tx.Find(&got.settings).Error; err != nil {
		return got, err
	}
	sort.Slice(got.notes, func(i, j int) bool { return got.notes[i].ID < got.notes[j].ID })
	sort.Slice(got.table, func(i, j int) bool { return got.table[i].ID < got.table[j].ID })
	sort.Slice(got.settings, func(i, j int) bool { return got.settings[i].ID < got.settings[j].ID })
	return got, nil
}

func openTxDB(t *testing.T, name string) (*gorm.DB, *sql.DB) {
	t.Helper()
	return openDB(t, dbtx.DSN(filepath.Join(t.TempDir(), name)))
}

func mustExec(t *testing.T, db *gorm.DB, statement string, args ...any) {
	t.Helper()
	if err := db.Exec(statement, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}
}

func countRows(t *testing.T, ctx context.Context, db *gorm.DB, table string) int {
	t.Helper()
	var count int
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM " + table).Scan(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

func waitForRollback(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for sqlDB.Stats().InUse != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("pool still has %d connections in use after cancellation", sqlDB.Stats().InUse)
		}
		runtime.Gosched()
	}
}

type deadlineContext struct {
	done chan struct{}
	err  error
}

func newDeadlineContext() *deadlineContext {
	return &deadlineContext{done: make(chan struct{})}
}

func (*deadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *deadlineContext) Done() <-chan struct{} { return c.done }

func (c *deadlineContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (*deadlineContext) Value(any) any { return nil }

func (c *deadlineContext) expire() {
	c.err = context.DeadlineExceeded
	close(c.done)
}

func requireInternalError(t *testing.T, err error) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want an internal error")
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("error = %T %v, want *apperr.Error", err, err)
	}
	if appErr.Code != apperr.Internal {
		t.Fatalf("error code = %q, want %q", appErr.Code, apperr.Internal)
	}
	return appErr
}

// TestWriteCommitAndRollback checks that Write commits when fn returns nil and rolls back when fn returns an error unchanged.
func TestWriteCommitAndRollback(t *testing.T) {
	t.Parallel()
	db, _ := openTxDB(t, "commit-rollback.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "committed").Error
	}); err != nil {
		t.Fatalf("Write that commits: %v", err)
	}

	sentinel := error(&fnError{message: "fn failed"})
	err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		if err := tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 2, "rolled back").Error; err != nil {
			return err
		}
		return sentinel
	})
	if err != sentinel { //nolint:errorlint // Write must return the exact error object from fn.
		t.Fatalf("Write error = %v, want the error from fn unchanged", err)
	}

	if count := countRows(t, ctx, db, "notes"); count != 1 {
		t.Errorf("row count = %d, want 1", count)
	}
	var body string
	if err := db.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error; err != nil {
		t.Fatalf("select committed row: %v", err)
	}
	if body != "committed" {
		t.Errorf("body = %q, want %q", body, "committed")
	}
}

// TestFnErrorIsReturnedUnchanged checks that Write and Read return fn's error with the same identity, both for a plain error and for an *apperr.Error.
func TestFnErrorIsReturnedUnchanged(t *testing.T) {
	t.Parallel()
	db, _ := openTxDB(t, "fn-error.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	sentinel := error(&fnError{message: "plain failure"})
	coded := apperr.New(apperr.NotFound, "note missing")
	runners := []struct {
		name string
		call func(context.Context, *gorm.DB, func(*gorm.DB) error) error
	}{
		{"Write", dbtx.Write},
		{"Read", dbtx.Read},
	}
	for _, runner := range runners {
		t.Run(runner.name, func(t *testing.T) {
			if err := runner.call(ctx, db, func(*gorm.DB) error { return sentinel }); err != sentinel { //nolint:errorlint // Write and Read must return the exact plain error object from fn.
				t.Errorf("%s plain error = %T %v, want the sentinel unchanged", runner.name, err, err)
			}
			if err := runner.call(ctx, db, func(*gorm.DB) error { return coded }); err != error(coded) { //nolint:errorlint // Write and Read must return the exact *apperr.Error pointer from fn.
				t.Errorf("%s apperr error = %T %v, want the same *apperr.Error pointer", runner.name, err, err)
			}
		})
	}
}

// TestWritePanicRollsBackAndReleasesConnection checks that a panic in fn rolls back and leaves the connection usable.
func TestWritePanicRollsBackAndReleasesConnection(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "panic.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	recovered := func() (value any) {
		defer func() { value = recover() }()
		_ = dbtx.Write(ctx, db, func(tx *gorm.DB) error {
			if err := tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "panic").Error; err != nil {
				return err
			}
			panic("boom")
		})
		return nil
	}()
	if recovered != "boom" {
		t.Fatalf("recovered = %v, want %q", recovered, "boom")
	}

	if count := countRows(t, ctx, db, "notes"); count != 0 {
		t.Errorf("row count after panic = %d, want 0", count)
	}
	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 2, "after panic").Error
	}); err != nil {
		t.Fatalf("Write after panic: %v", err)
	}
	if count := countRows(t, ctx, db, "notes"); count != 1 {
		t.Errorf("row count after later write = %d, want 1", count)
	}
}

// TestReadPanicRollsBackAndReleasesConnection checks that a panic in fn rolls back the read transaction, releases the only pooled connection and leaves the data unchanged.
func TestReadPanicRollsBackAndReleasesConnection(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "read-panic.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO notes (id, body) VALUES (1, 'one')")
	mustExec(t, db, "INSERT INTO notes (id, body) VALUES (2, 'two')")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	recovered := func() (value any) {
		defer func() { value = recover() }()
		_ = dbtx.Read(ctx, db, func(tx *gorm.DB) error {
			if err := tx.Exec("DELETE FROM notes").Error; err != nil {
				return err
			}
			panic("read boom")
		})
		return nil
	}()
	if recovered != "read boom" {
		t.Fatalf("recovered = %v, want %q", recovered, "read boom")
	}

	if count := countRows(t, ctx, db, "notes"); count != 2 {
		t.Errorf("row count after panic = %d, want 2", count)
	}
	var body string
	if err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		return tx.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error
	}); err != nil {
		t.Fatalf("Read after panic: %v", err)
	}
	if body != "one" {
		t.Errorf("body after panic = %q, want %q", body, "one")
	}
	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 3, "three").Error
	}); err != nil {
		t.Fatalf("Write after panic: %v", err)
	}
	if count := countRows(t, ctx, db, "notes"); count != 3 {
		t.Errorf("row count after later write = %d, want 3", count)
	}
}

// TestWriteLockTimeoutReturnsInternal checks that a write lock wait expiring at the shortened busy timeout returns an internal error naming the timeout and leaves nothing behind.
func TestWriteLockTimeoutReturnsInternal(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lock-timeout.db")
	db, sqlDB := openDB(t, strings.Replace(dbtx.DSN(path), "busy_timeout(5000)", "busy_timeout(200)", 1))
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	holder, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatalf("sql.DB.Conn: %v", err)
	}
	holderTx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin holding transaction: %v", err)
	}
	t.Cleanup(func() {
		_ = holderTx.Rollback()
		_ = holder.Close()
	})

	called := false
	started := time.Now()
	err = dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		called = true
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "blocked").Error
	})
	took := time.Since(started)

	if called {
		t.Error("fn ran although another connection held the write lock")
	}
	appErr := requireInternalError(t, err)
	if appErr.Cause == nil {
		t.Error("lock timeout error has no Cause")
	}
	if !strings.Contains(appErr.Detail, "write lock") || !strings.Contains(appErr.Detail, "nothing changed") {
		t.Errorf("Detail = %q, want the write lock timeout and no changes", appErr.Detail)
	}
	if took >= 2*time.Second {
		t.Errorf("lock wait took %v, want the shortened busy_timeout rather than the default five seconds", took)
	}
}

// TestWriteWithLockWaitCancelsDuringLockWait checks that context cancellation
// ends a wait for the SQLite write lock and rolls back without running fn.
func TestWriteWithLockWaitCancelsDuringLockWait(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "bounded-cancel.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	holder, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("sql.DB.Conn: %v", err)
	}
	holderTx, err := holder.BeginTx(context.Background(), nil)
	if err != nil {
		_ = holder.Close()
		t.Fatalf("begin holding transaction: %v", err)
	}
	t.Cleanup(func() {
		_ = holderTx.Rollback()
		_ = holder.Close()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	called := false
	started := time.Now()
	err = dbtx.WriteWithLockWait(ctx, db, 0, func(tx *gorm.DB) error {
		called = true
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "blocked").Error
	})
	took := time.Since(started)
	if called {
		t.Fatal("fn ran although another connection held the write lock")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if took > 2*time.Second {
		t.Errorf("lock wait took %v after cancellation, want it bounded by the context", took)
	}
	if count := countRows(t, t.Context(), db, "notes"); count != 0 {
		t.Errorf("row count after canceled wait = %d, want 0", count)
	}
}

// TestWriteWithLockWaitExpiresAtWait checks that the explicit wait limit ends
// the lock wait with the internal write-lock timeout error.
func TestWriteWithLockWaitExpiresAtWait(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "bounded-expire.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	holder, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("sql.DB.Conn: %v", err)
	}
	holderTx, err := holder.BeginTx(context.Background(), nil)
	if err != nil {
		_ = holder.Close()
		t.Fatalf("begin holding transaction: %v", err)
	}
	t.Cleanup(func() {
		_ = holderTx.Rollback()
		_ = holder.Close()
	})
	called := false
	started := time.Now()
	err = dbtx.WriteWithLockWait(t.Context(), db, 150*time.Millisecond, func(tx *gorm.DB) error {
		called = true
		return nil
	})
	took := time.Since(started)
	if called {
		t.Fatal("fn ran although another connection held the write lock")
	}
	appErr := requireInternalError(t, err)
	if !strings.Contains(appErr.Detail, "write lock") || !strings.Contains(appErr.Detail, "nothing changed") {
		t.Errorf("Detail = %q, want the write lock timeout and no changes", appErr.Detail)
	}
	if took >= 2*time.Second {
		t.Errorf("lock wait took %v, want the shortened wait", took)
	}
}

// TestWriteWithLockWaitAcquiresAfterRelease checks that a bounded wait loops
// until the write lock is released and then commits normally.
func TestWriteWithLockWaitAcquiresAfterRelease(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "bounded-release.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	holder, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("sql.DB.Conn: %v", err)
	}
	holderTx, err := holder.BeginTx(context.Background(), nil)
	if err != nil {
		_ = holder.Close()
		t.Fatalf("begin holding transaction: %v", err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = holderTx.Rollback()
		_ = holder.Close()
	}()
	started := time.Now()
	err = dbtx.WriteWithLockWait(t.Context(), db, 0, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "released").Error
	})
	took := time.Since(started)
	if err != nil {
		t.Fatalf("WriteWithLockWait: %v", err)
	}
	if took < 50*time.Millisecond {
		t.Errorf("lock wait took %v, want it to wait for the holder", took)
	}
	if count := countRows(t, t.Context(), db, "notes"); count != 1 {
		t.Errorf("row count = %d, want 1", count)
	}
}

// TestWriteWithLockWaitRestoresBusyTimeout checks that the per-attempt busy
// timeout is restored on the connection after a bounded write transaction.
func TestWriteWithLockWaitRestoresBusyTimeout(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "bounded-restore.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	if err := dbtx.WriteWithLockWait(t.Context(), db, 0, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "one").Error
	}); err != nil {
		t.Fatalf("WriteWithLockWait: %v", err)
	}
	var timeout int
	if err := sqlDB.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		t.Fatalf("query busy_timeout: %v", err)
	}
	if timeout != 5000 {
		t.Errorf("busy_timeout after transaction = %d, want 5000", timeout)
	}
}

// TestWriteCommitFailureReturnsInternal checks that a commit refused by a deferred foreign key returns an internal error with a cause and leaves nothing behind.
func TestWriteCommitFailureReturnsInternal(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "deferred-fk.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE parent (id INTEGER PRIMARY KEY)")
	mustExec(t, db, "CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL, FOREIGN KEY (parent_id) REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO child (id, parent_id) VALUES (?, ?)", 1, 99).Error
	})
	appErr := requireInternalError(t, err)
	if appErr.Cause == nil || !strings.Contains(appErr.Cause.Error(), "FOREIGN KEY") {
		t.Fatalf("Cause = %v, want the deferred foreign key failure", appErr.Cause)
	}
	if count := countRows(t, ctx, db, "child"); count != 0 {
		t.Errorf("child row count after refused commit = %d, want 0", count)
	}

	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		if err := tx.Exec("INSERT INTO parent (id) VALUES (?)", 99).Error; err != nil {
			return err
		}
		return tx.Exec("INSERT INTO child (id, parent_id) VALUES (?, ?)", 1, 99).Error
	}); err != nil {
		t.Fatalf("Write after refused commit: %v", err)
	}
	if count := countRows(t, ctx, db, "child"); count != 1 {
		t.Errorf("child row count after later write = %d, want 1", count)
	}
}

// TestWriteContextEndBeforeCommitReturnsContextError checks that cancellation or an expired deadline after fn's last statement returns an internal error matching the context error and stores nothing.
func TestWriteContextEndBeforeCommitReturnsContextError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ctx  func() (context.Context, func())
		want error
	}{
		{
			name: "canceled",
			ctx: func() (context.Context, func()) {
				ctx, cancel := context.WithCancel(t.Context())
				return ctx, cancel
			},
			want: context.Canceled,
		},
		{
			name: "deadline",
			ctx: func() (context.Context, func()) {
				ctx := newDeadlineContext()
				return ctx, ctx.expire
			},
			want: context.DeadlineExceeded,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, sqlDB := openTxDB(t, "context-end-"+tc.name+".db")
			mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
			ctx, end := tc.ctx()
			err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "cancelled").Error; err != nil {
					return err
				}
				end()
				waitForRollback(t, sqlDB)
				return nil
			})
			requireInternalError(t, err)
			if !errors.Is(err, tc.want) {
				t.Errorf("Write error = %v, want it to match %v", err, tc.want)
			}
			if count := countRows(t, t.Context(), db, "notes"); count != 0 {
				t.Errorf("row count after context end = %d, want 0", count)
			}
		})
	}
}

// TestConcurrentWritesDoNotLoseUpdates checks that concurrent read-then-write transactions serialize and keep every increment.
func TestConcurrentWritesDoNotLoseUpdates(t *testing.T) {
	t.Parallel()
	const (
		goroutines = 4
		increments = 3
	)
	db, sqlDB := openTxDB(t, "concurrent.db")
	sqlDB.SetMaxOpenConns(goroutines)
	mustExec(t, db, "CREATE TABLE counter (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)")
	mustExec(t, db, "INSERT INTO counter (id, n) VALUES (1, 0)")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	start := make(chan struct{})
	errs := make(chan error, goroutines)
	var inFlight, maxInFlight atomic.Int32
	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range increments {
				err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					current := inFlight.Add(1)
					defer inFlight.Add(-1)
					for {
						previous := maxInFlight.Load()
						if current <= previous || maxInFlight.CompareAndSwap(previous, current) {
							break
						}
					}
					var n int
					if err := tx.Raw("SELECT n FROM counter WHERE id = 1").Scan(&n).Error; err != nil {
						return err
					}
					runtime.Gosched()
					return tx.Exec("UPDATE counter SET n = ? WHERE id = 1", n+1).Error
				})
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Write: %v", err)
	}

	var n int
	if err := db.WithContext(ctx).Raw("SELECT n FROM counter WHERE id = 1").Scan(&n).Error; err != nil {
		t.Fatalf("select counter: %v", err)
	}
	if want := goroutines * increments; n != want {
		t.Errorf("counter = %d, want %d", n, want)
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Errorf("max concurrent transaction bodies = %d, want 1", got)
	}
}

// TestReadModelQueriesMatchWrite checks that Find, Where with Limit, First and Table with Find work on two models inside Read and return the same rows as inside Write.
func TestReadModelQueriesMatchWrite(t *testing.T) {
	t.Parallel()
	db, _ := openTxDB(t, "model-queries.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO notes (id, body) VALUES (1, 'one'), (2, 'two')")
	mustExec(t, db, "CREATE TABLE settings (id INTEGER PRIMARY KEY, value TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO settings (id, value) VALUES (1, 'alpha'), (2, 'beta')")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var fromWrite, fromRead modelQueries
	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		var err error
		fromWrite, err = runModelQueries(tx)
		return err
	}); err != nil {
		t.Fatalf("Write model queries: %v", err)
	}
	if err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		var err error
		fromRead, err = runModelQueries(tx)
		return err
	}); err != nil {
		t.Fatalf("Read model queries: %v", err)
	}

	if !reflect.DeepEqual(fromRead, fromWrite) {
		t.Errorf("Read results = %+v, want the Write results %+v", fromRead, fromWrite)
	}
	if len(fromRead.notes) != 2 || len(fromRead.table) != 2 || len(fromRead.settings) != 2 {
		t.Fatalf("result sizes = notes %d, table %d, settings %d, want 2 each", len(fromRead.notes), len(fromRead.table), len(fromRead.settings))
	}
	if len(fromRead.one) != 1 || fromRead.one[0].ID != 2 || fromRead.one[0].Body != "two" {
		t.Errorf("Where Limit result = %+v, want note 2", fromRead.one)
	}
	if fromRead.first.ID != 2 || fromRead.first.Body != "two" {
		t.Errorf("First result = %+v, want note 2", fromRead.first)
	}
	if fromRead.settings[0].Value != "alpha" || fromRead.settings[1].Value != "beta" {
		t.Errorf("settings = %+v, want alpha then beta", fromRead.settings)
	}
}

// TestReadSnapshotStableWhileWriterCommits checks that a read transaction does not block another connection's write and keeps seeing its snapshot.
func TestReadSnapshotStableWhileWriterCommits(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "snapshot.db")
	sqlDB.SetMaxOpenConns(2)
	mustExec(t, db, "CREATE TABLE settings (id INTEGER PRIMARY KEY, value TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO settings (id, value) VALUES (1, 'before')")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	snapshotTaken := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		select {
		case <-snapshotTaken:
		case <-ctx.Done():
			return
		}
		writeDone <- dbtx.Write(ctx, db, func(tx *gorm.DB) error {
			return tx.Exec("UPDATE settings SET value = ? WHERE id = 1", "after").Error
		})
	}()

	var first, second string
	err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		if err := tx.Raw("SELECT value FROM settings WHERE id = 1").Scan(&first).Error; err != nil {
			return err
		}
		close(snapshotTaken)
		if err := <-writeDone; err != nil {
			return err
		}
		return tx.Raw("SELECT value FROM settings WHERE id = 1").Scan(&second).Error
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if first != "before" || second != "before" {
		t.Errorf("Read saw %q then %q, want %q both times", first, second, "before")
	}
	var after string
	if err := db.WithContext(ctx).Raw("SELECT value FROM settings WHERE id = 1").Scan(&after).Error; err != nil {
		t.Fatalf("select value after Read: %v", err)
	}
	if after != "after" {
		t.Errorf("value after Read = %q, want %q", after, "after")
	}
}

// TestReadSnapshotStartsAtFirstQuery checks that a write committed before fn's first query is visible to that query.
func TestReadSnapshotStartsAtFirstQuery(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "snapshot-start.db")
	sqlDB.SetMaxOpenConns(2)
	mustExec(t, db, "CREATE TABLE settings (id INTEGER PRIMARY KEY, value TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO settings (id, value) VALUES (1, 'before')")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var value string
	err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		if err := dbtx.Write(ctx, db, func(wtx *gorm.DB) error {
			return wtx.Exec("UPDATE settings SET value = ? WHERE id = 1", "after").Error
		}); err != nil {
			return err
		}
		return tx.Raw("SELECT value FROM settings WHERE id = 1").Scan(&value).Error
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if value != "after" {
		t.Errorf("first query saw %q, want %q; the snapshot must start at fn's first query", value, "after")
	}
}

// TestReadRejectsSchemaChanges checks that a read transaction rejects a schema change and rolls it back.
func TestReadRejectsSchemaChanges(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "read-schema.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		return tx.Exec("CREATE TABLE stray (id INTEGER PRIMARY KEY)").Error
	})
	requireInternalError(t, err)

	var count int
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'stray'").Scan(&count).Error; err != nil {
		t.Fatalf("select sqlite_master: %v", err)
	}
	if count != 0 {
		t.Errorf("stray table count = %d, want 0", count)
	}
}

// TestReadAllowsSchemaChangeByAnotherConnection checks that DDL committed on another connection before fn's first query does not fail Read.
func TestReadAllowsSchemaChangeByAnotherConnection(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "read-other-schema.db")
	sqlDB.SetMaxOpenConns(2)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var count int
	err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		if err := db.WithContext(ctx).Exec("CREATE TABLE other (id INTEGER PRIMARY KEY)").Error; err != nil {
			return err
		}
		return tx.Raw("SELECT count(*) FROM other").Scan(&count).Error
	})
	if err != nil {
		t.Fatalf("Read after schema change on another connection: %v", err)
	}
	if count != 0 {
		t.Errorf("other row count = %d, want 0", count)
	}
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'other'").Scan(&count).Error; err != nil {
		t.Fatalf("select sqlite_master: %v", err)
	}
	if count != 1 {
		t.Errorf("other table count = %d, want 1", count)
	}
}

// TestReadRejectsSchemaChangeAfterAnotherConnectionInserts checks that a schema change made by fn is rejected even when another connection committed a write after Read was entered and before fn's first query.
func TestReadRejectsSchemaChangeAfterAnotherConnectionInserts(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "read-other-insert-schema.db")
	sqlDB.SetMaxOpenConns(2)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		if err := db.WithContext(ctx).Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "other").Error; err != nil {
			return err
		}
		return tx.Exec("CREATE TABLE stray (id INTEGER PRIMARY KEY)").Error
	})
	requireInternalError(t, err)

	var count int
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'stray'").Scan(&count).Error; err != nil {
		t.Fatalf("select sqlite_master: %v", err)
	}
	if count != 0 {
		t.Errorf("stray table count = %d, want 0", count)
	}
}

// TestReadRejectsDataChanges checks that a read transaction rejects inserts, updates and deletes and rolls them back.
func TestReadRejectsDataChanges(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "read-write.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO notes (id, body) VALUES (1, 'original')")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	cases := []struct {
		name      string
		statement string
		args      []any
	}{
		{"insert", "INSERT INTO notes (id, body) VALUES (?, ?)", []any{2, "illegal"}},
		{"update", "UPDATE notes SET body = ? WHERE id = 1", []any{"changed"}},
		{"delete", "DELETE FROM notes WHERE id = 1", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
				return tx.Exec(tc.statement, tc.args...).Error
			})
			requireInternalError(t, err)
			if count := countRows(t, ctx, db, "notes"); count != 1 {
				t.Errorf("after rejected %s, row count = %d, want 1", tc.name, count)
			}
			var body string
			if err := db.WithContext(ctx).Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error; err != nil {
				t.Fatalf("select body: %v", err)
			}
			if body != "original" {
				t.Errorf("body after rejected %s = %q, want %q", tc.name, body, "original")
			}
			if err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
				return tx.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error
			}); err != nil {
				t.Fatalf("Read after rejected %s: %v", tc.name, err)
			}
			if body != "original" {
				t.Errorf("body seen by later Read after rejected %s = %q, want %q", tc.name, body, "original")
			}
		})
	}

	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 3, "written").Error
	}); err != nil {
		t.Fatalf("Write after rejected reads: %v", err)
	}
	if count := countRows(t, ctx, db, "notes"); count != 2 {
		t.Errorf("row count after later write = %d, want 2", count)
	}
}

// TestNestedTransactionReturnsInternal checks that Write and Read reject a handle that is already inside a transaction and do not run fn.
func TestNestedTransactionReturnsInternal(t *testing.T) {
	t.Parallel()
	db, _ := openTxDB(t, "nested.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	nestedCalls := 0
	check := func(name string, err error) {
		t.Helper()
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.Internal {
			t.Errorf("nested %s error = %v, want a *apperr.Error with code internal", name, err)
		}
	}
	err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		check("Write", dbtx.Write(ctx, tx, func(*gorm.DB) error {
			nestedCalls++
			return nil
		}))
		check("Read", dbtx.Read(ctx, tx, func(*gorm.DB) error {
			nestedCalls++
			return nil
		}))
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "outer").Error
	})
	if err != nil {
		t.Fatalf("outer Write: %v", err)
	}
	if err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		check("Write in Read", dbtx.Write(ctx, tx, func(*gorm.DB) error {
			nestedCalls++
			return nil
		}))
		check("Read in Read", dbtx.Read(ctx, tx, func(*gorm.DB) error {
			nestedCalls++
			return nil
		}))
		return nil
	}); err != nil {
		t.Fatalf("outer Read: %v", err)
	}
	if nestedCalls != 0 {
		t.Errorf("nested fn ran %d times, want 0", nestedCalls)
	}
	if count := countRows(t, ctx, db, "notes"); count != 1 {
		t.Errorf("row count = %d, want 1", count)
	}
}
