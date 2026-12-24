// Package dbtx holds the SQLite connection parameters and transaction helpers shared by the modules.
//
// Write and Read pass the caller context to the transaction, so cancellation
// takes effect when the transaction begins (including a write lock wait) and
// when a row scan or the transaction ends: the transaction rolls back, the
// cancellation error is returned directly or wrapped in an *apperr.Error with
// code internal so callers match it with errors.Is, and no transaction is left
// behind. Speed runs BEGIN under the caller's context and rolls back a BEGIN
// that took effect before reporting the context error; when that cleanup
// fails, speed marks the connection invalid so database/sql discards it.
// COMMIT and ROLLBACK still run on a background context because driver.Tx
// takes no context. When the caller context has ended and an error from fn
// wraps sql.ErrTxDone or the closed-rows error cancellation causes
// ("sql: Rows are closed"), Write and Read return ctx.Err() instead. Other
// errors from fn are returned unchanged even when the context has ended.
// Read transactions run with SQLite's query_only enforcement: a write or
// schema change made through the transaction is refused with SQLITE_READONLY
// and reported as an internal error with that SQLite error as its cause.
// The connection-pool wrappers installed by Write and Read implement
// gorm.GetDBConnector and return the original *sql.DB, so gorm.DB() and
// speeddb.PoolOf identify the pool inside transactions and in Read's pre-read
// and post-state queries.
// SQLite statements run with a context whose Done is nil, so cancellation
// takes effect at statement boundaries: a statement started after cancellation
// does not run, and a running statement is not interrupted. A running statement
// finishes on its own; it waits at most the connection's busy timeout for a
// lock, but that timeout does not bound CPU work.
//
// Exceptions: Write and Read treat a nil context as context.Background();
// Write begins its transaction with BEGIN IMMEDIATE under the caller's
// context, so a context ending during the lock wait ends the wait and returns
// an internal error wrapping the context error, while a wait that reaches the
// busy timeout reports the internal write-lock error.
//
// speed's migration statements (db/migrate.go), startup connection ping
// (db/open.go) and /ready ping (ops/handlers.go) pass a cancellable context
// directly to modernc.org/sqlite, outside these statement rules; the driver
// interrupts the running statement when that context ends.
package dbtx
