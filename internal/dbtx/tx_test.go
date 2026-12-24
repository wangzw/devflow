package dbtx_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	"gorm.io/gorm/logger"

	speeddb "github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"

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
			var body string
			if err := tx.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error; err != nil {
				return err
			}
			_ = tx.Exec("DELETE FROM notes").Error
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
	db, sqlDB := openDB(t, strings.Replace(dbtx.DSN(path), "_busy_timeout=5000", "_busy_timeout=200", 1))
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

// waitForPoolInUse waits until sqlDB has at least want connections in use,
// proving a waiting writer has checked out its connection.
func waitForPoolInUse(t *testing.T, sqlDB *sql.DB, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for sqlDB.Stats().InUse < want {
		if time.Now().After(deadline) {
			t.Fatalf("pool has %d connections in use, want at least %d", sqlDB.Stats().InUse, want)
		}
		runtime.Gosched()
	}
}

// TestWriteCancelsDuringLockWait checks that context cancellation or an earlier
// deadline ends a Write waiting for the SQLite write lock: fn never runs, the
// error matches the context error without the lock timeout detail, no
// transaction or connection is left behind, and a later Write succeeds.
func TestWriteCancelsDuringLockWait(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		ctx       func() (context.Context, context.CancelFunc)
		interrupt func(context.CancelFunc)
		want      error
	}{
		{
			name: "canceled",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithCancel(context.Background())
			},
			interrupt: func(cancel context.CancelFunc) { cancel() },
			want:      context.Canceled,
		},
		{
			name: "deadline",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), time.Second)
			},
			interrupt: func(context.CancelFunc) {},
			want:      context.DeadlineExceeded,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, sqlDB := openTxDB(t, "lock-"+tc.name+".db")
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
			var releaseOnce sync.Once
			release := func() {
				releaseOnce.Do(func() {
					_ = holderTx.Rollback()
					_ = holder.Close()
				})
			}
			t.Cleanup(release)

			ctx, cancel := tc.ctx()
			defer cancel()
			var called atomic.Bool
			started := time.Now()
			done := make(chan error, 1)
			go func() {
				done <- dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					called.Store(true)
					return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "blocked").Error
				})
			}()
			waitForPoolInUse(t, sqlDB, 2)
			if ctxErr := ctx.Err(); ctxErr != nil {
				t.Fatalf("context ended before the writer waited for the lock: %v", ctxErr)
			}
			tc.interrupt(cancel)
			err = <-done
			took := time.Since(started)

			if called.Load() {
				t.Error("fn ran although another connection held the write lock")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			appErr := requireInternalError(t, err)
			if strings.Contains(appErr.Detail, "write lock") || strings.Contains(appErr.Detail, "nothing changed") {
				t.Errorf("Detail = %q, want no write-lock timeout detail for a context-ended wait", appErr.Detail)
			}
			if took >= 2*time.Second {
				t.Errorf("lock wait took %v, want it bounded by the context rather than the default five seconds", took)
			}
			if got := sqlDB.Stats().InUse; got != 1 {
				t.Errorf("pool has %d connections in use, want only the lock holder", got)
			}
			if count := countRows(t, t.Context(), db, "notes"); count != 0 {
				t.Errorf("row count after ended wait = %d, want 0", count)
			}

			release()
			if err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
				return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 2, "after release").Error
			}); err != nil {
				t.Fatalf("Write after lock release: %v", err)
			}
			if count := countRows(t, t.Context(), db, "notes"); count != 1 {
				t.Errorf("row count after later write = %d, want 1", count)
			}
		})
	}
}

// TestWriteAcquiresLockAfterRelease checks that Write waits for the SQLite
// write lock and commits once the holder releases it.
func TestWriteAcquiresLockAfterRelease(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "lock-release.db")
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
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var acquired atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- dbtx.Write(ctx, db, func(tx *gorm.DB) error {
			acquired.Store(true)
			return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "released").Error
		})
	}()
	waitForPoolInUse(t, sqlDB, 2)
	if acquired.Load() {
		t.Fatal("fn ran while another connection still held the write lock")
	}
	if err := holderTx.Rollback(); err != nil {
		t.Fatalf("rollback holding transaction: %v", err)
	}
	if err := holder.Close(); err != nil {
		t.Fatalf("close holding connection: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !acquired.Load() {
		t.Error("fn did not run after the lock was released")
	}
	if count := countRows(t, t.Context(), db, "notes"); count != 1 {
		t.Errorf("row count = %d, want 1", count)
	}
}

// TestWriteKeepsBusyTimeout checks that a write transaction leaves the
// connection's default busy timeout unchanged.
func TestWriteKeepsBusyTimeout(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "busy-timeout.db")
	sqlDB.SetMaxOpenConns(1)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	if err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "one").Error
	}); err != nil {
		t.Fatalf("Write: %v", err)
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

// TestConnectorPoolOfInWriteAndReadTx checks that transaction connection pools implement gorm.GetDBConnector and expose the original pool through gorm.DB() and speeddb.PoolOf in Write and Read.
func TestConnectorPoolOfInWriteAndReadTx(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "connector-pool.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	outsidePool, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB outside transaction: %v", err)
	}
	if outsidePool != sqlDB {
		t.Errorf("db.DB outside transaction = %p, want %p", outsidePool, sqlDB)
	}
	if pool := speeddb.PoolOf(db); pool != sqlDB {
		t.Errorf("PoolOf outside transaction = %p, want %p", pool, sqlDB)
	}

	check := func(transaction string, tx *gorm.DB) {
		t.Helper()
		connPool := tx.Statement.ConnPool
		if _, ok := connPool.(*sql.Tx); ok {
			t.Errorf("%s transaction pool = %T, want a dbtx wrapper rather than *sql.Tx", transaction, connPool)
		}
		if _, ok := connPool.(*sql.DB); ok {
			t.Errorf("%s transaction pool = %T, want a dbtx wrapper rather than *sql.DB", transaction, connPool)
		}
		if _, ok := connPool.(gorm.GetDBConnector); !ok {
			t.Errorf("%s transaction pool %T does not implement gorm.GetDBConnector", transaction, connPool)
		}
		pool, err := tx.DB()
		if err != nil {
			t.Errorf("%s transaction %T tx.DB() error = %v (gorm.ErrInvalidDB=%v)", transaction, connPool, err, errors.Is(err, gorm.ErrInvalidDB))
		} else if pool != sqlDB {
			t.Errorf("%s transaction %T tx.DB() pool = %p, want %p", transaction, connPool, pool, sqlDB)
		}
		if got := speeddb.PoolOf(tx); got != sqlDB {
			t.Errorf("%s transaction %T PoolOf = %p, want %p", transaction, connPool, got, sqlDB)
		}
	}

	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		check("Write", tx)
		return tx.Exec("INSERT INTO notes (id, body) VALUES (?, ?)", 1, "inserted").Error
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	var body string
	if err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		check("Read", tx)
		return tx.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error
	}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if body != "inserted" {
		t.Errorf("Read body = %q, want %q", body, "inserted")
	}
}

// TestConnectorCoversReadPreReadAndPostStateWrappers checks that every Read pre-read, in-transaction and post-state wrapper identifies the original pool through gorm.DB() and speeddb.PoolOf.
func TestConnectorCoversReadPreReadAndPostStateWrappers(t *testing.T) {
	t.Parallel()
	db, sqlDB := openTxDB(t, "connector-wrappers.db")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	type observation struct {
		wrapperType string
		connector   bool
		db          *sql.DB
		dbErr       error
		pool        *sql.DB
	}
	var (
		mu       sync.Mutex
		observed []observation
	)
	const name = "dbtx-test-connector-pool"
	cb := db.Callback().Row()
	if err := cb.Before("gorm:row").Register(name, func(tx *gorm.DB) {
		connPool := tx.Statement.ConnPool
		_, connector := connPool.(gorm.GetDBConnector)
		pool, err := tx.DB()
		obs := observation{
			wrapperType: fmt.Sprintf("%T", connPool),
			connector:   connector,
			db:          pool,
			dbErr:       err,
			pool:        speeddb.PoolOf(tx),
		}
		mu.Lock()
		observed = append(observed, obs)
		mu.Unlock()
	}); err != nil {
		t.Fatalf("register row watcher: %v", err)
	}
	t.Cleanup(func() {
		if err := cb.Remove(name); err != nil {
			t.Errorf("remove row watcher: %v", err)
		}
	})
	take := func() []observation {
		mu.Lock()
		defer mu.Unlock()
		got := append([]observation(nil), observed...)
		observed = nil
		return got
	}

	if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		var value int
		return tx.Raw("SELECT 1").Scan(&value).Error
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	writeObs := take()

	if err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		var value int
		return tx.Raw("SELECT 1").Scan(&value).Error
	}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	readObs := take()

	if len(writeObs) < 1 {
		t.Errorf("Write observations = %d, want at least 1", len(writeObs))
	}
	if len(readObs) < 4 {
		t.Errorf("Read observations = %d, want at least 4", len(readObs))
	}
	countWrappers := func(observations []observation) map[string]int {
		counts := make(map[string]int)
		for _, obs := range observations {
			counts[obs.wrapperType]++
		}
		return counts
	}
	writeWrappers := countWrappers(writeObs)
	if writeWrappers["*dbtx.statementTxPool"] < 1 {
		t.Errorf("Write wrappers = %v, want at least 1 *dbtx.statementTxPool", writeWrappers)
	}
	readWrappers := countWrappers(readObs)
	for wrapper, want := range map[string]int{
		"*dbtx.statementPool":     1,
		"*dbtx.readSchemaTracker": 1,
		"*dbtx.statementTxPool":   2,
	} {
		if readWrappers[wrapper] < want {
			t.Errorf("Read wrappers = %v, %s count = %d, want at least %d", readWrappers, wrapper, readWrappers[wrapper], want)
		}
	}
	check := func(phase string, observations []observation) {
		t.Helper()
		for i, obs := range observations {
			if !obs.connector {
				t.Errorf("%s observation %d wrapper %s does not implement gorm.GetDBConnector", phase, i, obs.wrapperType)
			}
			if obs.dbErr != nil {
				t.Errorf("%s observation %d wrapper %s: tx.DB() error = %v (gorm.ErrInvalidDB=%v)", phase, i, obs.wrapperType, obs.dbErr, errors.Is(obs.dbErr, gorm.ErrInvalidDB))
			} else if obs.db != sqlDB {
				t.Errorf("%s observation %d wrapper %s: tx.DB() pool = %p, want %p", phase, i, obs.wrapperType, obs.db, sqlDB)
			}
			if obs.pool != sqlDB {
				t.Errorf("%s observation %d wrapper %s: PoolOf = %p, want %p", phase, i, obs.wrapperType, obs.pool, sqlDB)
			}
		}
	}
	check("Write", writeObs)
	check("Read", readObs)
}

// noConnectorPool is a gorm.ConnPool without gorm.GetDBConnector, so gorm.DB() cannot resolve its original pool.
type noConnectorPool struct{ err error }

func (p *noConnectorPool) PrepareContext(context.Context, string) (*sql.Stmt, error) {
	return nil, p.err
}

func (p *noConnectorPool) ExecContext(context.Context, string, ...interface{}) (sql.Result, error) {
	return nil, p.err
}

func (p *noConnectorPool) QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error) {
	return nil, p.err
}

func (p *noConnectorPool) QueryRowContext(context.Context, string, ...interface{}) *sql.Row {
	return nil
}

// noConnectorTx is a transaction connection without gorm.GetDBConnector.
type noConnectorTx struct {
	*noConnectorPool
	commits   int
	rollbacks int
}

func (tx *noConnectorTx) Commit() error {
	tx.commits++
	return nil
}

func (tx *noConnectorTx) Rollback() error {
	tx.rollbacks++
	return nil
}

// noConnectorBeginner is a gorm.ConnPoolBeginner that begins noConnectorTx transactions.
type noConnectorBeginner struct {
	*noConnectorPool
	tx *noConnectorTx
}

func (b *noConnectorBeginner) BeginTx(context.Context, *sql.TxOptions) (gorm.ConnPool, error) {
	return b.tx, nil
}

func openNoConnectorDB(t *testing.T, name string, pool gorm.ConnPool) *gorm.DB {
	t.Helper()
	dsn := dbtx.DSN(filepath.Join(t.TempDir(), name))
	db, err := gorm.Open(observedDialector{inner: sqlite.Dialector(dsn), pool: pool}, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	return db
}

// TestWritePoolFetchErrorReturnsInternal checks that Write wraps gorm.ErrInvalidDB as apperr.Internal, skips fn and rolls back the begun transaction when it cannot resolve the original pool.
func TestWritePoolFetchErrorReturnsInternal(t *testing.T) {
	t.Parallel()
	inner := &noConnectorPool{err: errors.New("unexpected statement")}
	tx := &noConnectorTx{noConnectorPool: inner}
	db := openNoConnectorDB(t, "write-pool-fetch-error.db", &noConnectorBeginner{noConnectorPool: inner, tx: tx})

	called := 0
	err := dbtx.Write(context.Background(), db, func(*gorm.DB) error {
		called++
		return nil
	})
	if called != 0 {
		t.Errorf("Write ran fn %d times, want 0", called)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("Write error = %v (%T), want *apperr.Error", err, err)
	}
	if appErr.Code != apperr.Internal {
		t.Errorf("Write error code = %q, want %q", appErr.Code, apperr.Internal)
	}
	if !errors.Is(err, gorm.ErrInvalidDB) {
		t.Errorf("Write error = %v, want gorm.ErrInvalidDB in cause chain", err)
	}
	if tx.rollbacks != 1 {
		t.Errorf("Write rollbacks = %d, want 1", tx.rollbacks)
	}
}

// TestReadPoolFetchErrorReturnsInternal checks that Read wraps gorm.ErrInvalidDB as apperr.Internal and skips fn when it cannot resolve the original pool.
func TestReadPoolFetchErrorReturnsInternal(t *testing.T) {
	t.Parallel()
	db := openNoConnectorDB(t, "read-pool-fetch-error.db", &noConnectorPool{err: errors.New("unexpected statement")})

	called := 0
	err := dbtx.Read(context.Background(), db, func(*gorm.DB) error {
		called++
		return nil
	})
	if called != 0 {
		t.Errorf("Read ran fn %d times, want 0", called)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("Read error = %v (%T), want *apperr.Error", err, err)
	}
	if appErr.Code != apperr.Internal {
		t.Errorf("Read error code = %q, want %q", appErr.Code, apperr.Internal)
	}
	if !errors.Is(err, gorm.ErrInvalidDB) {
		t.Errorf("Read error = %v, want gorm.ErrInvalidDB in cause chain", err)
	}
}
