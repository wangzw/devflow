package dbtx_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"

	"github.com/wangzw/devflow/internal/dbtx"
)

var observedDriverSeq atomic.Int64

type observedStatement struct {
	op         string
	query      string
	ctxDoneNil bool
	ctxErr     error
	resultErr  error
}

type statementObserver struct {
	mu       sync.Mutex
	calls    []observedStatement
	rowClose chan string
}

func (o *statementObserver) reset() {
	o.mu.Lock()
	o.calls = nil
	o.mu.Unlock()
	for {
		select {
		case <-o.rowClose:
		default:
			return
		}
	}
}

func (o *statementObserver) notifyRowClose(query string) {
	if o == nil || o.rowClose == nil {
		return
	}
	select {
	case o.rowClose <- query:
	default:
	}
}

func waitForRowClose(t *testing.T, observer *statementObserver, query string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case closed := <-observer.rowClose:
			if strings.Contains(closed, query) {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for driver rows of %q to close", query)
		}
	}
}

func (o *statementObserver) append(call observedStatement) {
	o.mu.Lock()
	o.calls = append(o.calls, call)
	o.mu.Unlock()
}

func (o *statementObserver) snapshot() []observedStatement {
	o.mu.Lock()
	defer o.mu.Unlock()
	calls := make([]observedStatement, len(o.calls))
	copy(calls, o.calls)
	return calls
}

func observeStatement(op, query string, ctx context.Context) observedStatement {
	call := observedStatement{
		op:         op,
		query:      query,
		ctxDoneNil: ctx == nil || ctx.Done() == nil,
	}
	if ctx != nil {
		call.ctxErr = ctx.Err()
	}
	return call
}

type observedDriver struct {
	inner    driver.Driver
	observer *statementObserver
}

func (d *observedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &observedConn{Conn: conn, observer: d.observer}, nil
}

type observedConn struct {
	driver.Conn
	observer *statementObserver
}

func (c *observedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, opts)
	}
	return nil, fmt.Errorf("observed connection does not support transactions")
}

func (c *observedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	preparer, ok := c.Conn.(driver.ConnPrepareContext)
	var (
		stmt driver.Stmt
		err  error
	)
	if ok {
		stmt, err = preparer.PrepareContext(ctx, query)
	} else {
		stmt, err = c.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &observedStmt{Stmt: stmt, observer: c.observer, query: query}, nil
}

func (c *observedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	call := observeStatement("exec", query, ctx)
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	call.resultErr = err
	c.observer.append(call)
	return result, err
}

func (c *observedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	call := observeStatement("query", query, ctx)
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	call.resultErr = err
	c.observer.append(call)
	if err != nil {
		return rows, err
	}
	return &observedRows{Rows: rows, observer: c.observer, query: query}, nil
}

type observedStmt struct {
	driver.Stmt
	observer *statementObserver
	query    string
}

func (s *observedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	call := observeStatement("stmt-exec", s.query, ctx)
	result, err := s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
	call.resultErr = err
	s.observer.append(call)
	return result, err
}

func (s *observedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	call := observeStatement("stmt-query", s.query, ctx)
	rows, err := s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
	call.resultErr = err
	s.observer.append(call)
	if err != nil {
		return rows, err
	}
	return &observedRows{Rows: rows, observer: s.observer, query: s.query}, nil
}

type observedRows struct {
	driver.Rows
	observer  *statementObserver
	query     string
	closeOnce sync.Once
}

func (r *observedRows) Close() error {
	err := r.Rows.Close()
	r.closeOnce.Do(func() { r.observer.notifyRowClose(r.query) })
	return err
}

type observedDialector struct {
	inner gorm.Dialector
	pool  gorm.ConnPool
}

func (d observedDialector) Name() string { return d.inner.Name() }

func (d observedDialector) Initialize(db *gorm.DB) error {
	if err := d.inner.Initialize(db); err != nil {
		return err
	}
	if opened, err := db.DB(); err == nil && opened != nil {
		_ = opened.Close()
	}
	db.ConnPool = d.pool
	return nil
}

func (d observedDialector) Migrator(db *gorm.DB) gorm.Migrator { return d.inner.Migrator(db) }

func (d observedDialector) DataTypeOf(field *schema.Field) string {
	return d.inner.DataTypeOf(field)
}

func (d observedDialector) DefaultValueOf(field *schema.Field) clause.Expression {
	return d.inner.DefaultValueOf(field)
}

func (d observedDialector) BindVarTo(writer clause.Writer, stmt *gorm.Statement, v interface{}) {
	d.inner.BindVarTo(writer, stmt, v)
}

func (d observedDialector) QuoteTo(writer clause.Writer, str string) { d.inner.QuoteTo(writer, str) }

func (d observedDialector) Explain(sql string, vars ...interface{}) string {
	return d.inner.Explain(sql, vars...)
}

func openObservedDB(t *testing.T, name string, observer *statementObserver) (*gorm.DB, *sql.DB) {
	t.Helper()
	base, err := sql.Open("sqlite", "")
	if err != nil {
		t.Fatalf("open registered sqlite driver: %v", err)
	}
	inner := base.Driver()
	if closeErr := base.Close(); closeErr != nil {
		t.Fatalf("close registered sqlite handle: %v", closeErr)
	}
	driverName := fmt.Sprintf("dbtx-observed-%d", observedDriverSeq.Add(1))
	sql.Register(driverName, &observedDriver{inner: inner, observer: observer})
	dsn := dbtx.DSN(filepath.Join(t.TempDir(), name)) + "&_txlock=immediate"
	pool, err := sql.Open(driverName, dsn)
	if err != nil {
		t.Fatalf("open observed driver: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := pool.Close(); closeErr != nil {
			t.Errorf("close observed pool: %v", closeErr)
		}
	})
	dialector := observedDialector{inner: sqlite.Dialector(dsn), pool: pool}
	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open observed database: %v", err)
	}
	return db, pool
}
