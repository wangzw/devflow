package host

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

var dbCheckObservedDriverSeq atomic.Int64

type dbCheckStatement struct {
	op        string
	query     string
	doneNil   bool
	ctxErr    error
	resultErr error
}

type dbCheckObserver struct {
	mu    sync.Mutex
	hook  func(query string) error
	calls []dbCheckStatement
}

func (o *dbCheckObserver) setHook(fn func(query string) error) {
	o.mu.Lock()
	o.hook = fn
	o.mu.Unlock()
}

func (o *dbCheckObserver) callHook(query string) error {
	o.mu.Lock()
	hook := o.hook
	o.mu.Unlock()
	if hook == nil {
		return nil
	}
	return hook(query)
}

func (o *dbCheckObserver) append(call dbCheckStatement) {
	o.mu.Lock()
	o.calls = append(o.calls, call)
	o.mu.Unlock()
}

func (o *dbCheckObserver) snapshot() []dbCheckStatement {
	o.mu.Lock()
	defer o.mu.Unlock()
	calls := make([]dbCheckStatement, len(o.calls))
	copy(calls, o.calls)
	return calls
}

type dbCheckObservedDriver struct {
	inner    driver.Driver
	observer *dbCheckObserver
}

func (d *dbCheckObservedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &dbCheckObservedConn{Conn: conn, observer: d.observer}, nil
}

type dbCheckObservedConn struct {
	driver.Conn
	observer *dbCheckObserver
}

func (c *dbCheckObservedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, opts)
	}
	return nil, fmt.Errorf("observed connection does not support transactions")
}

func (c *dbCheckObservedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Prepare(query)
}

func (c *dbCheckObservedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	hookErr := c.observer.callHook(query)
	call := dbCheckStatement{op: "exec", query: query, doneNil: ctx.Done() == nil, ctxErr: ctx.Err()}
	if hookErr != nil {
		call.resultErr = hookErr
		c.observer.append(call)
		return nil, hookErr
	}
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	call.resultErr = err
	c.observer.append(call)
	return result, err
}

func (c *dbCheckObservedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	hookErr := c.observer.callHook(query)
	call := dbCheckStatement{op: "query", query: query, doneNil: ctx.Done() == nil, ctxErr: ctx.Err()}
	if hookErr != nil {
		call.resultErr = hookErr
		c.observer.append(call)
		return nil, hookErr
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	call.resultErr = err
	c.observer.append(call)
	return rows, err
}

func openDBCheckObservedConn(t *testing.T, dsn string, observer *dbCheckObserver) *sql.Conn {
	t.Helper()
	base, err := sql.Open("sqlite", "")
	if err != nil {
		t.Fatalf("open registered sqlite driver: %v", err)
	}
	inner := base.Driver()
	if closeErr := base.Close(); closeErr != nil {
		t.Fatalf("close registered sqlite handle: %v", closeErr)
	}
	driverName := fmt.Sprintf("devflow-dbcheck-observed-%d", dbCheckObservedDriverSeq.Add(1))
	sql.Register(driverName, &dbCheckObservedDriver{inner: inner, observer: observer})
	pool, err := sql.Open(driverName, dsn)
	if err != nil {
		t.Fatalf("open observed driver: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := pool.Close(); closeErr != nil {
			t.Errorf("close observed pool: %v", closeErr)
		}
	})
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("get observed connection: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close observed connection: %v", closeErr)
		}
	})
	return conn
}

func dbCheckObservedCall(calls []dbCheckStatement, match string) (dbCheckStatement, bool) {
	for _, call := range calls {
		if strings.Contains(call.query, match) {
			return call, true
		}
	}
	return dbCheckStatement{}, false
}

// TestDBCheckCancelIntegrityCheckContinuesStatement checks that cancellation
// during the integrity check does not interrupt the statement and is reported
// as a cancellation error.
func TestDBCheckCancelIntegrityCheckContinuesStatement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 20)
	before := dbCheckTestRead(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observer := &dbCheckObserver{}
	var armed atomic.Bool
	armed.Store(true)
	observer.setHook(func(query string) error {
		if strings.Contains(query, "pragma_integrity_check") && armed.CompareAndSwap(true, false) {
			cancel()
		}
		return nil
	})
	conn := openDBCheckObservedConn(t, readOnlyDatabaseDSN(path), observer)

	err := checkIntegrity(ctx, conn, path)
	if err == nil {
		t.Fatalf("checkIntegrity succeeded after cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("checkIntegrity error = %v, want context.Canceled", err)
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("cancellation was reported as database corruption: %v", err)
	}
	call, ok := dbCheckObservedCall(observer.snapshot(), "pragma_integrity_check")
	if !ok {
		t.Fatalf("integrity check statement did not reach the driver")
	}
	if call.op != "exec" {
		t.Errorf("integrity check driver call op = %q, want exec", call.op)
	}
	if !call.doneNil || call.ctxErr != nil {
		t.Errorf("integrity check driver context Done() != nil or ended: doneNil=%v err=%v", call.doneNil, call.ctxErr)
	}
	if call.resultErr != nil {
		t.Errorf("integrity check statement stopped with error %v after cancellation, want it to finish", call.resultErr)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("database bytes changed during canceled integrity check")
	}
}

// TestDBCheckCancelMigrationsTableQuery checks that cancellation during the
// migration table query is reported rather than returning success when the
// table is missing.
func TestDBCheckCancelMigrationsTableQuery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	before := dbCheckTestRead(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observer := &dbCheckObserver{}
	var armed atomic.Bool
	armed.Store(true)
	observer.setHook(func(query string) error {
		if strings.Contains(query, "sqlite_master") && armed.CompareAndSwap(true, false) {
			cancel()
		}
		return nil
	})
	conn := openDBCheckObservedConn(t, readOnlyDatabaseDSN(path), observer)

	err := checkMigrations(ctx, conn, path, nil)
	if err == nil {
		t.Fatalf("checkMigrations succeeded after cancellation with no db_migrations table")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("checkMigrations error = %v, want context.Canceled", err)
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("cancellation was reported as database corruption: %v", err)
	}
	call, ok := dbCheckObservedCall(observer.snapshot(), "sqlite_master")
	if !ok {
		t.Fatalf("migration table query did not reach the driver")
	}
	if call.op != "query" {
		t.Errorf("migration table query driver call op = %q, want query", call.op)
	}
	if !call.doneNil || call.ctxErr != nil {
		t.Errorf("migration table query driver context Done() != nil or ended: doneNil=%v err=%v", call.doneNil, call.ctxErr)
	}
	if call.resultErr != nil {
		t.Errorf("migration table query stopped with error %v after cancellation, want it to finish", call.resultErr)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("database bytes changed during canceled migration table query")
	}
}

// TestDBCheckCancelMigrationsQueryError checks that migration query errors are
// reported as cancellation when the context ended.
func TestDBCheckCancelMigrationsQueryError(t *testing.T) {
	cases := []struct {
		name  string
		table bool
		match string
		known bool
	}{
		{"migration table query", false, "sqlite_master", false},
		{"migration records query", true, "SELECT module, file FROM db_migrations", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			known := []migrationID{{Module: "ledger", File: "0001_init.sql"}}
			if !tc.known {
				known = nil
			}
			dbCheckTestCreateDB(t, path, tc.table, known, 5)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injected := errors.New("injected migration query failure")
			observer := &dbCheckObserver{}
			var armed atomic.Bool
			armed.Store(true)
			observer.setHook(func(query string) error {
				if strings.Contains(query, tc.match) && armed.CompareAndSwap(true, false) {
					cancel()
					return injected
				}
				return nil
			})
			conn := openDBCheckObservedConn(t, readOnlyDatabaseDSN(path), observer)

			err := checkMigrations(ctx, conn, path, known)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("checkMigrations error = %v, want context.Canceled", err)
			}
			if errors.Is(err, injected) {
				t.Errorf("checkMigrations error = %v, want cancellation before the query failure", err)
			}
		})
	}
}

// TestDBCheckCancelMigrationsRecordsQuery checks that cancellation during the
// migration records query lets that statement finish and reports cancellation.
func TestDBCheckCancelMigrationsRecordsQuery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	known := []migrationID{{Module: "ledger", File: "0001_init.sql"}}
	dbCheckTestCreateDB(t, path, true, known, 5)
	before := dbCheckTestRead(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observer := &dbCheckObserver{}
	var armed atomic.Bool
	armed.Store(true)
	observer.setHook(func(query string) error {
		if strings.Contains(query, "SELECT module, file FROM db_migrations") && armed.CompareAndSwap(true, false) {
			cancel()
		}
		return nil
	})
	conn := openDBCheckObservedConn(t, readOnlyDatabaseDSN(path), observer)

	err := checkMigrations(ctx, conn, path, known)
	if err == nil {
		t.Fatalf("checkMigrations succeeded after cancellation during migration records query")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("checkMigrations error = %v, want context.Canceled", err)
	}
	call, ok := dbCheckObservedCall(observer.snapshot(), "SELECT module, file FROM db_migrations")
	if !ok {
		t.Fatalf("migration records query did not reach the driver")
	}
	if call.op != "query" {
		t.Errorf("migration records query driver call op = %q, want query", call.op)
	}
	if !call.doneNil || call.ctxErr != nil {
		t.Errorf("migration records query driver context Done() != nil or ended: doneNil=%v err=%v", call.doneNil, call.ctxErr)
	}
	if call.resultErr != nil {
		t.Errorf("migration records query stopped with error %v after cancellation, want it to finish", call.resultErr)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("database bytes changed during canceled migration records query")
	}
}
