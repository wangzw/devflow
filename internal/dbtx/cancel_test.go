package dbtx_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gosqlite "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

var cancelFunctionSeq atomic.Int64

func registerSideEffectFunction(t *testing.T, counter *atomic.Int64) string {
	t.Helper()
	name := fmt.Sprintf("devflow_cancel_side_effect_%d", cancelFunctionSeq.Add(1))
	if err := gosqlite.RegisterScalarFunction(name, 0, func(*gosqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		counter.Add(1)
		return int64(1), nil
	}); err != nil {
		t.Fatalf("register side effect function: %v", err)
	}
	return name
}

// TestCancellationDoesNotInterruptSQLiteStatement checks that caller
// cancellation does not interrupt a SQLite statement already running: the
// statement runs to completion with a non-cancellable driver context, the
// transaction rolls back, and the boundary reports the context error.
func TestCancellationDoesNotInterruptSQLiteStatement(t *testing.T) {
	cases := []struct {
		name  string
		write bool
		query bool
	}{
		{"write-exec", true, false},
		{"write-query", true, true},
		{"read-exec", false, false},
		{"read-query", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := cancelFunctionSeq.Add(1)
			startName := fmt.Sprintf("devflow_cancel_start_%d", id)
			endName := fmt.Sprintf("devflow_cancel_end_%d", id)

			var (
				cancel   context.CancelFunc
				endCalls atomic.Int64
			)
			if err := gosqlite.RegisterScalarFunction(startName, 0, func(*gosqlite.FunctionContext, []driver.Value) (driver.Value, error) {
				cancel()
				return "start", nil
			}); err != nil {
				t.Fatalf("register start function: %v", err)
			}
			if err := gosqlite.RegisterScalarFunction(endName, 0, func(*gosqlite.FunctionContext, []driver.Value) (driver.Value, error) {
				endCalls.Add(1)
				return "end", nil
			}); err != nil {
				t.Fatalf("register end function: %v", err)
			}

			observer := &statementObserver{}
			db, _ := openObservedDB(t, tc.name+".db", observer)
			mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
			query := "SELECT " + startName + "(); "
			if tc.write {
				query += "INSERT INTO notes (id, body) VALUES (1, 'changed'); "
			}
			query += "SELECT " + endName + "(); SELECT 1"

			ctx, cancelFunc := context.WithCancel(context.Background())
			defer cancelFunc()
			cancel = cancelFunc
			observer.reset()

			var err error
			if tc.write {
				err = dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					if tc.query {
						var value int
						return tx.Raw(query).Scan(&value).Error
					}
					return tx.Exec(query).Error
				})
			} else {
				err = dbtx.Read(ctx, db, func(tx *gorm.DB) error {
					if tc.query {
						var value int
						return tx.Raw(query).Scan(&value).Error
					}
					return tx.Exec(query).Error
				})
			}

			calls := observer.snapshot()
			sawStatement := false
			for _, call := range calls {
				if !call.ctxDoneNil {
					t.Errorf("driver received a cancellable context for %s %q: Done() != nil, Err() = %v", call.op, call.query, call.ctxErr)
				}
				if call.ctxErr != nil {
					t.Errorf("driver context already ended for %s %q: %v", call.op, call.query, call.ctxErr)
				}
				if strings.Contains(call.query, startName) {
					sawStatement = true
					if call.resultErr != nil {
						t.Errorf("running statement stopped with error %v after cancellation, want it to finish", call.resultErr)
					}
				}
			}
			if !sawStatement {
				t.Errorf("observed driver did not receive the running statement")
			}
			if got := endCalls.Load(); got != 1 {
				t.Errorf("statements after cancellation ran %d times, want 1; the running statement was interrupted", got)
			}
			if tc.query {
				// database/sql may close the Rows with the context error while
				// the scan is pending; the error still reports the cancellation.
				if err == nil || (!errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), context.Canceled.Error())) {
					t.Errorf("error = %v, want a context cancellation error", err)
				}
			} else {
				requireInternalError(t, err)
				if !errors.Is(err, context.Canceled) {
					t.Errorf("error = %v, want it to match context.Canceled", err)
				}
			}
			if tc.write {
				if count := countRows(t, t.Context(), db, "notes"); count != 0 {
					t.Errorf("row count after canceled write transaction = %d, want 0", count)
				}
			}
		})
	}
}

// TestReadDoesNotAcquireConnectionWithCanceledContext checks that Read still
// honors the caller context while acquiring a pooled connection.
func TestReadDoesNotAcquireConnectionWithCanceledContext(t *testing.T) {
	db, _ := openTxDB(t, "canceled-connection.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := dbtx.Read(ctx, db, func(*gorm.DB) error {
		t.Error("fn ran after the caller context was canceled")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Read with canceled context error = %v, want context.Canceled", err)
	}
}

// TestStatementAfterCancellationReturnsContextError checks that a statement
// started after the caller context is canceled does not run its side effect and
// returns the boundary error unchanged.
func TestStatementAfterCancellationReturnsContextError(t *testing.T) {
	for _, name := range []string{"Write", "Read"} {
		t.Run(name, func(t *testing.T) {
			var sideEffects atomic.Int64
			sideEffect := registerSideEffectFunction(t, &sideEffects)
			db, _ := openTxDB(t, "after-cancel-"+name+".db")
			mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			run := dbtx.Write
			if name == "Read" {
				run = dbtx.Read
			}
			var statementErr error
			err := run(ctx, db, func(tx *gorm.DB) error {
				cancel()
				var value int
				statementErr = tx.Raw("SELECT " + sideEffect + "()").Scan(&value).Error
				return statementErr
			})
			if got := sideEffects.Load(); got != 0 {
				t.Errorf("statement after cancellation ran its side effect %d times, want 0", got)
			}
			if statementErr == nil || !errors.Is(statementErr, context.Canceled) {
				t.Errorf("statement after cancellation error = %v, want context.Canceled", statementErr)
			}
			requireUnchangedError(t, err, statementErr)
		})
	}
}

// TestQueryRowAfterCancellationDoesNotCallInner checks that QueryRowContext
// fails at the statement boundary without calling the wrapped driver.
func TestQueryRowAfterCancellationDoesNotCallInner(t *testing.T) {
	for _, name := range []string{"Write", "Read"} {
		t.Run(name, func(t *testing.T) {
			var sideEffects atomic.Int64
			sideEffect := registerSideEffectFunction(t, &sideEffects)
			observer := &statementObserver{}
			db, _ := openObservedDB(t, "row-after-cancel-"+name+".db", observer)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			observer.reset()

			run := dbtx.Write
			if name == "Read" {
				run = dbtx.Read
			}
			var scanErr error
			err := run(ctx, db, func(tx *gorm.DB) error {
				cancel()
				var value int
				scanErr = tx.Raw("SELECT " + sideEffect + "()").Row().Scan(&value)
				return scanErr
			})
			if got := sideEffects.Load(); got != 0 {
				t.Errorf("QueryRow after cancellation ran its side effect %d times, want 0", got)
			}
			if scanErr == nil || !errors.Is(scanErr, context.Canceled) {
				t.Errorf("QueryRow Scan error = %v, want context.Canceled", scanErr)
			}
			requireUnchangedError(t, err, scanErr)
			for _, call := range observer.snapshot() {
				if strings.Contains(call.query, sideEffect) {
					t.Errorf("QueryRow after cancellation called the driver: %s %q", call.op, call.query)
				}
			}
		})
	}
}

// TestQueryRowRunsStatement checks that QueryRow still executes normally when
// the statement boundary allows it.
func TestQueryRowRunsStatement(t *testing.T) {
	for _, name := range []string{"Write", "Read"} {
		t.Run(name, func(t *testing.T) {
			db, _ := openTxDB(t, "row-success-"+name+".db")
			run := dbtx.Write
			if name == "Read" {
				run = dbtx.Read
			}
			err := run(context.Background(), db, func(tx *gorm.DB) error {
				var value int
				if err := tx.Raw("SELECT 1").Row().Scan(&value); err != nil {
					return err
				}
				if value != 1 {
					t.Errorf("QueryRow value = %d, want 1", value)
				}
				return nil
			})
			if err != nil {
				t.Errorf("%s QueryRow error = %v", name, err)
			}
		})
	}
}

// TestNilContextTreatedAsBackground checks that Write and Read accept a nil
// context without panicking and leave the handle usable for later transactions.
func TestNilContextTreatedAsBackground(t *testing.T) {
	db, _ := openTxDB(t, "nil-context.db")
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	var nilCtx context.Context
	if err := dbtx.Write(nilCtx, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO notes (id, body) VALUES (1, 'changed')").Error
	}); err != nil {
		t.Fatalf("Write(nil): %v", err)
	}
	if err := dbtx.Read(nilCtx, db, func(tx *gorm.DB) error {
		var body string
		if err := tx.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error; err != nil {
			return err
		}
		if body != "changed" {
			t.Errorf("body = %q, want changed", body)
		}
		return nil
	}); err != nil {
		t.Fatalf("Read(nil): %v", err)
	}
	if err := dbtx.Read(nilCtx, db, func(tx *gorm.DB) error {
		var count int
		return tx.Raw("SELECT count(*) FROM notes").Scan(&count).Error
	}); err != nil {
		t.Fatalf("second Read(nil): %v", err)
	}
	if err := dbtx.Write(nilCtx, db, func(tx *gorm.DB) error {
		return tx.Exec("UPDATE notes SET body = 'updated' WHERE id = 1").Error
	}); err != nil {
		t.Fatalf("second Write(nil): %v", err)
	}
	if count := countRows(t, context.Background(), db, "notes"); count != 1 {
		t.Errorf("row count = %d, want 1", count)
	}
}

func requireUnchangedError(t *testing.T, got, want error) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("run returned %v, want nil fn error", got)
		}
		return
	}
	if got == nil || !errors.Is(got, want) {
		t.Errorf("run returned %v, want fn error %v", got, want)
		return
	}
	if errors.Unwrap(want) == nil && errors.Unwrap(got) != nil {
		t.Errorf("run returned wrapped error %v, want fn error %v unchanged", got, want)
	}
	if got.Error() != want.Error() {
		t.Errorf("run returned error text %q, want %q", got.Error(), want.Error())
	}
}

type transactionEntry struct {
	name  string
	write bool
	call  func(context.Context, *gorm.DB, func(*gorm.DB) error) error
}

func transactionEntries() []transactionEntry {
	return []transactionEntry{
		{"Write", true, dbtx.Write},
		{"WriteWithLockWait", true, func(ctx context.Context, db *gorm.DB, fn func(*gorm.DB) error) error {
			return dbtx.WriteWithLockWait(ctx, db, time.Second, fn)
		}},
		{"Read", false, dbtx.Read},
	}
}

func openCancelDB(t *testing.T, name string) (*gorm.DB, *statementObserver) {
	t.Helper()
	observer := &statementObserver{rowClose: make(chan string, 64)}
	db, _ := openObservedDB(t, name+".db", observer)
	mustExec(t, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)")
	mustExec(t, db, "INSERT INTO notes (id, body) VALUES (1, 'kept')")
	observer.reset()
	return db, observer
}

// TestCancellationDuringRowScanReturnsContextError checks that cancellation
// after Rows.Next closes the driver rows and makes Rows.Scan return the
// database/sql closed-rows error, which the transaction boundary reports as the
// context error without committing the transaction.
func TestCancellationDuringRowScanReturnsContextError(t *testing.T) {
	const query = "SELECT id, body FROM notes ORDER BY id"
	for _, entry := range transactionEntries() {
		t.Run(entry.name, func(t *testing.T) {
			db, observer := openCancelDB(t, "row-scan-"+entry.name)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var scanErr error
			err := entry.call(ctx, db, func(tx *gorm.DB) error {
				if entry.write {
					if insertErr := tx.Exec("INSERT INTO notes (id, body) VALUES (2, 'uncommitted')").Error; insertErr != nil {
						return insertErr
					}
				}
				rows, queryErr := tx.Raw(query).Rows()
				if queryErr != nil {
					return queryErr
				}
				defer func() { _ = rows.Close() }()
				var (
					id   int64
					body string
				)
				if !rows.Next() {
					return fmt.Errorf("first Next returned false: %w", rows.Err())
				}
				cancel()
				waitForRowClose(t, observer, query)
				scanErr = rows.Scan(&id, &body)
				return fmt.Errorf("ledger: loading events: %w", scanErr)
			})
			if scanErr == nil || !strings.Contains(scanErr.Error(), "sql: Rows are closed") {
				t.Fatalf("Scan after cancellation = %v, want sql: Rows are closed", scanErr)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want it to match context.Canceled", err)
			}
			if strings.Contains(err.Error(), "Rows are closed") {
				t.Errorf("error text = %q, must not mention closed rows", err.Error())
			}
			if count := countRows(t, context.Background(), db, "notes"); count != 1 {
				t.Errorf("row count after canceled transaction = %d, want 1", count)
			}
		})
	}
}

// TestCancellationErrorOnlyNormalizesSQLArtifacts checks that only
// cancellation-caused closed-rows and finished-transaction errors become the
// context error while other fn errors and live-context errors stay unchanged.
func TestCancellationErrorOnlyNormalizesSQLArtifacts(t *testing.T) {
	const query = "SELECT id, body FROM notes ORDER BY id"
	for _, entry := range transactionEntries() {
		t.Run(entry.name, func(t *testing.T) {
			t.Run("closed rows with live context", func(t *testing.T) {
				db, _ := openCancelDB(t, "live-closed-rows-"+entry.name)
				var (
					scanErr  error
					returned error
				)
				err := entry.call(context.Background(), db, func(tx *gorm.DB) error {
					rows, queryErr := tx.Raw(query).Rows()
					if queryErr != nil {
						return queryErr
					}
					defer func() { _ = rows.Close() }()
					var (
						id   int64
						body string
					)
					if !rows.Next() {
						return fmt.Errorf("first Next returned false: %w", rows.Err())
					}
					if closeErr := rows.Close(); closeErr != nil {
						return closeErr
					}
					scanErr = rows.Scan(&id, &body)
					returned = fmt.Errorf("ledger: loading events: %w", scanErr)
					return returned
				})
				if scanErr == nil || !strings.Contains(scanErr.Error(), "sql: Rows are closed") {
					t.Fatalf("Scan after explicit Close = %v, want sql: Rows are closed", scanErr)
				}
				if errors.Is(err, context.Canceled) {
					t.Errorf("error = %v, must not match context.Canceled with a live context", err)
				}
				if err != returned { //nolint:errorlint // the error from fn must be returned unchanged.
					t.Errorf("error = %T %v, want the error from fn unchanged", err, err)
				}
			})

			t.Run("other errors with canceled context", func(t *testing.T) {
				db, _ := openCancelDB(t, "canceled-other-"+entry.name)
				sentinel := error(&fnError{message: "plain failure"})

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if err := entry.call(ctx, db, func(*gorm.DB) error {
					cancel()
					return sentinel
				}); err != sentinel { //nolint:errorlint // the plain error must be returned unchanged.
					t.Errorf("plain error = %T %v, want the sentinel unchanged", err, err)
				}

				ctx, cancel = context.WithCancel(context.Background())
				defer cancel()
				wrapped := fmt.Errorf("ledger: saving: %w", sentinel)
				err := entry.call(ctx, db, func(*gorm.DB) error {
					cancel()
					return wrapped
				})
				if errors.Is(err, context.Canceled) {
					t.Errorf("wrapped plain error = %v, must not match context.Canceled", err)
				}
				if err == nil || err.Error() != wrapped.Error() || !errors.Is(err, sentinel) {
					t.Errorf("wrapped plain error = %T %v, want %v unchanged", err, err, wrapped)
				}

				ctx, cancel = context.WithCancel(context.Background())
				defer cancel()
				var scanErr error
				err = entry.call(ctx, db, func(tx *gorm.DB) error {
					var number int
					scanErr = tx.Raw("SELECT 'not a number'").Row().Scan(&number)
					cancel()
					return scanErr
				})
				if scanErr == nil || errors.Is(scanErr, context.Canceled) {
					t.Fatalf("scan error = %v, want a real scan error", scanErr)
				}
				if errors.Is(err, context.Canceled) {
					t.Errorf("scan error = %v, must not match context.Canceled", err)
				}
				if err == nil || err.Error() != scanErr.Error() {
					t.Errorf("scan error = %T %v, want %v unchanged", err, err, scanErr)
				}
			})

			t.Run("wrapped ErrTxDone with canceled context", func(t *testing.T) {
				db, _ := openCancelDB(t, "canceled-tx-done-"+entry.name)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				doneErr := fmt.Errorf("commit: %w", sql.ErrTxDone)
				err := entry.call(ctx, db, func(*gorm.DB) error {
					cancel()
					return doneErr
				})
				if !errors.Is(err, context.Canceled) {
					t.Errorf("error = %v, want it to match context.Canceled", err)
				}
				if errors.Is(err, sql.ErrTxDone) || strings.Contains(err.Error(), "transaction has already") {
					t.Errorf("error = %v, want sql.ErrTxDone normalized away", err)
				}
			})

			t.Run("deadline exceeded with wrapped closed rows", func(t *testing.T) {
				db, _ := openCancelDB(t, "deadline-"+entry.name)
				ctx := newDeadlineContext()
				err := entry.call(ctx, db, func(*gorm.DB) error {
					ctx.expire()
					return fmt.Errorf("ledger: loading events: %w", errors.New("sql: Rows are closed"))
				})
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error = %v, want it to match context.DeadlineExceeded", err)
				}
				if errors.Is(err, context.Canceled) {
					t.Errorf("error = %v, must not match context.Canceled", err)
				}
			})
		})
	}
}

// TestTransactionMarker checks that IsWriteTransaction is true only for Write
// transactions, not for Read's post-state queries.
func TestTransactionMarker(t *testing.T) {
	type writeTransaction interface {
		IsWriteTransaction() bool
	}
	for _, tc := range []struct {
		name  string
		write bool
	}{
		{"Write", true},
		{"Read", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := openTxDB(t, "marker-"+tc.name+".db")
			var (
				mu    sync.Mutex
				marks []bool
			)
			const name = "dbtx-test-transaction-marker"
			cb := db.Callback().Row()
			if err := cb.Before("gorm:row").Register(name, func(tx *gorm.DB) {
				if marker, ok := tx.Statement.ConnPool.(writeTransaction); ok {
					mu.Lock()
					marks = append(marks, marker.IsWriteTransaction())
					mu.Unlock()
				}
			}); err != nil {
				t.Fatalf("register row watcher: %v", err)
			}
			t.Cleanup(func() {
				if err := cb.Remove(name); err != nil {
					t.Errorf("remove row watcher: %v", err)
				}
			})

			run := dbtx.Write
			if !tc.write {
				run = dbtx.Read
			}
			if err := run(context.Background(), db, func(tx *gorm.DB) error {
				var value int
				return tx.Raw("SELECT 1").Scan(&value).Error
			}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			mu.Lock()
			got := append([]bool(nil), marks...)
			mu.Unlock()
			if len(got) == 0 {
				t.Fatalf("no marked query observed for %s", tc.name)
			}
			for _, mark := range got {
				if mark != tc.write {
					t.Errorf("IsWriteTransaction() = %v, want %v", mark, tc.write)
				}
			}
		})
	}
}
