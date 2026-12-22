package dbtx

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	lockTimeoutDetail = "Timed out waiting for the database write lock; nothing changed"
	nestedDetail      = "Cannot start a transaction inside a transaction"
)

var (
	errReadChangedData   = errors.New("read transaction changed data")
	errReadChangedSchema = errors.New("read transaction changed schema")
)

// Write runs fn in a write transaction on the pool handle db and commits it
// when fn returns nil. The transaction starts with SQLite's immediate write
// lock, so a read followed by a write cannot interleave with another writer.
//
// When fn returns an error the transaction rolls back and that error is
// returned unchanged, except that when ctx has ended and the error's chain
// matches sql.ErrTxDone or the closed-rows error cancellation causes
// ("sql: Rows are closed"), Write returns ctx.Err() instead. Other errors are
// returned unchanged even when ctx has ended. A panic in fn rolls the
// transaction back and continues the panic. Failures to begin or commit return
// an apperr.Internal error with
// the underlying cause; a lock wait that expires reports that the write lock
// timed out and nothing changed. Passing a handle already inside a transaction
// returns apperr.Internal without creating a savepoint; use the tx that was
// passed in instead.
//
// BeginTx runs BEGIN under ctx, so a BEGIN IMMEDIATE write-lock wait ends when
// ctx ends and Write returns an internal error wrapping the context error. A
// nil ctx is treated as context.Background().
func Write(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if inTransaction(db) {
		return apperr.New(apperr.Internal, "%s", nestedDetail)
	}
	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		return transactionError(tx.Error)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	base, ok := tx.Statement.ConnPool.(txConn)
	if !ok {
		return apperr.New(apperr.Internal, "the write transaction connection does not support transaction operations")
	}
	tx.Statement.ConnPool = newStatementTxPool(base, ctx, true)
	if err := fn(tx); err != nil {
		return normalizeCancellation(ctx, err)
	}
	if err := tx.Commit().Error; err != nil {
		// A context that ended after fn may have rolled the transaction back first.
		if ctxErr := ctx.Err(); ctxErr != nil && (errors.Is(err, sql.ErrTxDone) || errors.Is(err, ctxErr)) {
			return apperr.Wrap(apperr.Internal, ctxErr, "")
		}
		return transactionError(err)
	}
	committed = true
	return nil
}

const lockWaitSlice = 20 * time.Millisecond

// WriteWithLockWait runs fn in a write transaction like Write, but bounds
// waiting for SQLite's write lock to wait and to ctx ending. A wait <= 0 uses
// the connection's configured busy timeout. A lock wait that expires reports
// the internal write-lock error; one interrupted by ctx reports apperr.Internal
// wrapping the context error. An error from fn is returned as Write returns
// it, including the cancellation normalization when ctx has ended.
func WriteWithLockWait(ctx context.Context, db *gorm.DB, wait time.Duration, fn func(tx *gorm.DB) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if inTransaction(db) {
		return apperr.New(apperr.Internal, "%s", nestedDetail)
	}
	if err := ctx.Err(); err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	sqlDB, err := db.DB()
	if err != nil || sqlDB == nil {
		return Write(ctx, db, fn)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	defer func() { _ = conn.Close() }()

	var original int
	if queryErr := conn.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&original); queryErr != nil {
		return apperr.Wrap(apperr.Internal, queryErr, "")
	}
	restoreBusy := func() {
		if _, execErr := conn.ExecContext(context.Background(), "PRAGMA busy_timeout = "+strconv.Itoa(original)); execErr != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}
	total := time.Duration(original) * time.Millisecond
	if wait > 0 {
		total = wait
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < total {
			total = remaining
		}
	}
	deadline := time.Now().Add(total)

	// Short busy-timeout slices make the lock wait observe ctx without
	// interrupting a running statement.
	var tx *sql.Tx
	var lastBusy error
	for attempt := 0; ; attempt++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			restoreBusy()
			return apperr.Wrap(apperr.Internal, ctxErr, "")
		}
		if attempt > 0 && total > 0 && time.Until(deadline) <= 0 {
			restoreBusy()
			return transactionError(lastBusy)
		}
		ms := int64(0)
		if total > 0 {
			slice := time.Until(deadline)
			if slice > lockWaitSlice {
				slice = lockWaitSlice
			}
			ms = slice.Milliseconds()
			if ms < 1 {
				ms = 1
			}
		}
		if _, pragmaErr := conn.ExecContext(context.Background(), "PRAGMA busy_timeout = "+strconv.FormatInt(ms, 10)); pragmaErr != nil {
			restoreBusy()
			return apperr.Wrap(apperr.Internal, pragmaErr, "")
		}
		tx, err = conn.BeginTx(ctx, nil)
		if err == nil {
			break
		}
		if !isBusy(err) {
			restoreBusy()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return apperr.Wrap(apperr.Internal, ctxErr, "")
			}
			return transactionError(err)
		}
		lastBusy = err
		if ctxErr := ctx.Err(); ctxErr != nil {
			restoreBusy()
			return apperr.Wrap(apperr.Internal, ctxErr, "")
		}
		if total <= 0 {
			restoreBusy()
			return transactionError(lastBusy)
		}
	}

	committed := false
	restored := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
		if !restored {
			restoreBusy()
		}
	}()
	if _, pragmaErr := tx.ExecContext(context.Background(), "PRAGMA busy_timeout = "+strconv.Itoa(original)); pragmaErr != nil {
		_ = tx.Rollback()
		restoreBusy()
		return apperr.Wrap(apperr.Internal, pragmaErr, "")
	}
	restored = true
	base, ok := any(tx).(txConn)
	if !ok {
		return apperr.New(apperr.Internal, "the write transaction connection does not support transaction operations")
	}
	txDB := db.Session(&gorm.Session{NewDB: true, Context: ctx})
	txDB.Statement.ConnPool = newStatementTxPool(base, ctx, true)
	if fnErr := fn(txDB); fnErr != nil {
		return normalizeCancellation(ctx, fnErr)
	}
	if commitErr := tx.Commit(); commitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && (errors.Is(commitErr, sql.ErrTxDone) || errors.Is(commitErr, ctxErr)) {
			return apperr.Wrap(apperr.Internal, ctxErr, "")
		}
		return transactionError(commitErr)
	}
	committed = true
	return nil
}

// Read runs fn in a read-only transaction on the pool handle db, whose snapshot
// starts at fn's first query. It always rolls the transaction back.
//
// A write or schema change made through tx is rolled back and reported as
// apperr.Internal with its cause. An error from fn is returned unchanged after
// rolling back, except that when ctx has ended and the error's chain matches
// sql.ErrTxDone or the closed-rows error cancellation causes
// ("sql: Rows are closed"), Read returns ctx.Err() instead; other errors are
// returned unchanged even when ctx has ended. A panic in fn rolls back and
// continues the panic. Failures to
// obtain a connection, to begin or to read the transaction's state return
// apperr.Internal with the underlying cause. Passing a handle already inside a
// transaction returns apperr.Internal without creating a savepoint; use the tx
// that was passed in instead. A nil ctx is treated as context.Background().
func Read(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if inTransaction(db) {
		return apperr.New(apperr.Internal, "%s", nestedDetail)
	}
	entered := false
	err := db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		entered = true
		return runRead(conn, ctx, fn)
	})
	if err == nil || entered {
		return err
	}
	return apperr.Wrap(apperr.Internal, err, "")
}

func runRead(conn *gorm.DB, ctx context.Context, fn func(tx *gorm.DB) error) error {
	// The handle from db.Connection reuses one Statement, and a query after
	// BEGIN would start the transaction's snapshot.
	beforeChanges, err := readChanges(withStatementPool(conn, ctx))
	if err != nil {
		return apperr.Wrap(apperr.Internal, normalizeCancellation(ctx, err), "")
	}
	tx := conn.Begin(&sql.TxOptions{ReadOnly: true})
	if tx.Error != nil {
		return apperr.Wrap(apperr.Internal, normalizeCancellation(ctx, tx.Error), "")
	}
	defer tx.Rollback()
	base, ok := tx.Statement.ConnPool.(txConn)
	if !ok {
		return apperr.New(apperr.Internal, "the read-only transaction connection does not support transaction operations")
	}
	pool := newStatementTxPool(base, ctx, false)
	tracker := &readSchemaTracker{conn: pool, ctx: tx.Statement.Context}
	tx.Statement.ConnPool = tracker
	defer func() { tx.Statement.ConnPool = base }()
	if fnErr := fn(tx); fnErr != nil {
		return normalizeCancellation(ctx, fnErr)
	}
	tx.Statement.ConnPool = pool
	after, err := readState(tx)
	if err != nil {
		return apperr.Wrap(apperr.Internal, normalizeCancellation(ctx, err), "")
	}
	return chooseReadOutcome(beforeChanges, after, tracker)
}

func withStatementPool(db *gorm.DB, ctx context.Context) *gorm.DB {
	if ctx == nil {
		ctx = context.Background()
	}
	// GORM clones Statement only when Session has a non-nil context.
	session := db.Session(&gorm.Session{NewDB: true, Context: ctx})
	session.Statement.ConnPool = &statementPool{inner: session.Statement.ConnPool, ctx: ctx}
	return session
}

// statementPool runs SQLite statements with a context whose Done is nil, so
// modernc.org/sqlite does not interrupt a running statement when the caller's
// context ends. Cancellation is checked before each statement instead.
type statementPool struct {
	inner gorm.ConnPool
	ctx   context.Context
}

func (p *statementPool) checkContext(ctx context.Context) error {
	if p.ctx != nil {
		if err := p.ctx.Err(); err != nil {
			return err
		}
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func statementContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(ctx)
}

func (p *statementPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if err := p.checkContext(ctx); err != nil {
		return nil, err
	}
	return p.inner.PrepareContext(statementContext(ctx), query)
}

func (p *statementPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.checkContext(ctx); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(statementContext(ctx), query, args...)
}

func (p *statementPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.checkContext(ctx); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(statementContext(ctx), query, args...)
}

func (p *statementPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.checkContext(ctx); err != nil {
		return queryRowError(err)
	}
	return p.inner.QueryRowContext(statementContext(ctx), query, args...)
}

type statementTxPool struct {
	*statementPool
	committer gorm.TxCommitter
	write     bool
}

func newStatementTxPool(inner txConn, ctx context.Context, write bool) *statementTxPool {
	return &statementTxPool{
		statementPool: &statementPool{inner: inner, ctx: ctx},
		committer:     inner,
		write:         write,
	}
}

func (p *statementTxPool) Commit() error   { return p.committer.Commit() }
func (p *statementTxPool) Rollback() error { return p.committer.Rollback() }

// IsWriteTransaction reports whether the pool wraps a Write transaction's
// connection. Read's post-state queries share this pool type but report false.
func (p *statementTxPool) IsWriteTransaction() bool { return p.write }

// txConn is the connection pool interface of a transaction handle; the tracker
// must keep TxCommitter so the handle is still recognized as a transaction.
type txConn interface {
	gorm.ConnPool
	gorm.TxCommitter
}

// readSchemaTracker records the schema version from inside the transaction just
// before fn's first query starts the snapshot. Comparing the version after fn
// against this snapshot starting point attributes a schema change to fn even
// when another connection committed between the pre-read and the snapshot.
type readSchemaTracker struct {
	conn   txConn
	ctx    context.Context
	marked bool
	schema int64
	err    error
}

func (t *readSchemaTracker) mark() {
	if t.marked {
		return
	}
	t.marked = true
	if err := t.conn.QueryRowContext(t.ctx, "PRAGMA schema_version").Scan(&t.schema); err != nil {
		t.err = normalizeCancellation(t.ctx, err)
	}
}

func (t *readSchemaTracker) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	t.mark()
	return t.conn.PrepareContext(ctx, query)
}

func (t *readSchemaTracker) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	t.mark()
	return t.conn.ExecContext(ctx, query, args...)
}

func (t *readSchemaTracker) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	t.mark()
	return t.conn.QueryContext(ctx, query, args...)
}

func (t *readSchemaTracker) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	t.mark()
	return t.conn.QueryRowContext(ctx, query, args...)
}

func (t *readSchemaTracker) Commit() error { return t.conn.Commit() }

func (t *readSchemaTracker) Rollback() error { return t.conn.Rollback() }

func chooseReadOutcome(beforeChanges int64, after readStateValues, tracker *readSchemaTracker) error {
	if tracker.err != nil {
		return apperr.Wrap(apperr.Internal, tracker.err, "")
	}
	if tracker.marked && after.schema != tracker.schema {
		return apperr.Wrap(apperr.Internal, errReadChangedSchema, "schema was changed inside a read-only transaction; rolled back and nothing changed")
	}
	if after.changes != beforeChanges {
		return apperr.Wrap(apperr.Internal, errReadChangedData, "data was changed inside a read-only transaction; rolled back and nothing changed")
	}
	return nil
}

type readStateValues struct {
	changes int64
	schema  int64
}

func readChanges(db *gorm.DB) (int64, error) {
	var changes int64
	if err := db.Raw("SELECT total_changes()").Scan(&changes).Error; err != nil {
		return 0, err
	}
	return changes, nil
}

func readState(db *gorm.DB) (readStateValues, error) {
	changes, err := readChanges(db)
	if err != nil {
		return readStateValues{}, err
	}
	var schema int64
	if err := db.Raw("PRAGMA schema_version").Scan(&schema).Error; err != nil {
		return readStateValues{}, err
	}
	return readStateValues{changes: changes, schema: schema}, nil
}

func inTransaction(db *gorm.DB) bool {
	if db == nil || db.Statement == nil || db.Statement.ConnPool == nil {
		return false
	}
	_, ok := db.Statement.ConnPool.(gorm.TxCommitter)
	return ok
}

func transactionError(err error) error {
	if isBusy(err) {
		return apperr.Wrap(apperr.Internal, err, "%s", lockTimeoutDetail)
	}
	return apperr.Wrap(apperr.Internal, err, "")
}

// normalizeCancellation reports ctx.Err() when cancellation closed active rows
// or ended the transaction; database/sql does not export the closed-rows error.
func normalizeCancellation(ctx context.Context, err error) error {
	if err == nil || ctx == nil {
		return err
	}
	ctxErr := ctx.Err()
	if ctxErr == nil {
		return err
	}
	if errors.Is(err, sql.ErrTxDone) || strings.Contains(err.Error(), "sql: Rows are closed") {
		return ctxErr
	}
	return err
}

func isBusy(err error) bool {
	if err == nil {
		return false
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		primary := coded.Code() & 0xff
		if primary == 5 || primary == 6 { // SQLITE_BUSY, SQLITE_LOCKED
			return true
		}
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

type failingConnector struct{ err error }

func (c failingConnector) Connect(context.Context) (driver.Conn, error) { return nil, c.err }
func (c failingConnector) Driver() driver.Driver                        { return failingDriver(c) }

type failingDriver struct{ err error }

func (d failingDriver) Open(string) (driver.Conn, error) { return nil, d.err }

// queryRowError returns a Row whose Scan reports err without calling the wrapped connection.
func queryRowError(err error) *sql.Row {
	db := sql.OpenDB(failingConnector{err: err})
	row := db.QueryRowContext(context.Background(), "")
	_ = db.Close()
	return row
}
