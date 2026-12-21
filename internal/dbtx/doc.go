// Package dbtx holds the SQLite connection parameters and transaction helpers shared by the modules.
//
// Write and Read pass the caller context to the transaction, so cancellation
// makes database/sql roll the transaction back. The cancellation error may be
// returned directly or wrapped in an *apperr.Error with code internal, so
// callers match it with errors.Is. When the caller context has ended and an
// error from fn wraps sql.ErrTxDone or the closed-rows error cancellation
// causes ("sql: Rows are closed"), Write, WriteWithLockWait and Read return
// ctx.Err() instead. Other errors from fn are returned unchanged even when the
// context has ended. SQLite statements run with a context whose
// Done is nil, so cancellation takes effect at statement boundaries: a
// statement started after cancellation does not run, and a running statement
// is not interrupted. A running statement finishes on its own; it waits at most
// the connection's busy timeout for a lock, but that timeout does not bound CPU
// work.
//
// Exceptions: Write and Read treat a nil context as context.Background();
// Write begins its transaction with BEGIN IMMEDIATE, whose
// lock wait does not observe cancellation, so a wait that times out reports the
// internal write-lock error even when the context has ended.
//
// WriteWithLockWait runs the same write transaction as Write but waits for the
// SQLite write lock in short busy-timeout slices, so cancellation ends the wait
// within one slice and a configured wait limit bounds it. It restores the
// connection's busy timeout before returning. A caller context ending during
// that wait reports apperr.Internal wrapping the context error.
//
// speed's migration statements (db/migrate.go), startup connection ping
// (db/open.go) and /ready ping (ops/handlers.go) still pass a cancellable
// context directly to the SQLite driver. Those paths are outside these
// statement rules. They are tracked under the closed speed issue #96; the
// upstream fix is glebarez/go-sqlite PR #191, not yet merged. This repository
// files no separate issue and upgrades the dependency once upstream releases
// the fix.
package dbtx
