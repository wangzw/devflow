package dbtx

import (
	"net/url"
	"path/filepath"
	"strconv"
	"time"
)

const (
	defaultBusyTimeout = 5 * time.Second
	dsnPragmas         = "&_journal_mode=WAL&_foreign_keys=1&_timezone=UTC"
)

// DSN returns the connection string for the speed db/sqlite module opening the
// writable SQLite database at path. Every connection enables foreign keys and
// WAL journaling, reads and writes times in UTC, starts write transactions with
// an immediate write lock, and waits up to five seconds for a lock. The
// returned string sets busy_timeout once; a connection needing another limit
// uses its own DSN rather than adding a second busy_timeout. DSN panics if path
// is not absolute. The database file is created on open if it does not exist.
func DSN(path string) string {
	return DSNWithBusyTimeout(path, defaultBusyTimeout)
}

// DSNWithBusyTimeout returns the connection string DSN returns for path, with
// a lock wait of timeout in place of five seconds. The wait is nominal: the
// driver's busy handler, busyHandler in modernc.org/sqlite, adds up its retry
// sleeps by attempt count rather than by the clock, so under load a connection
// waits longer than timeout before giving up. DSNWithBusyTimeout panics if
// path is not absolute or timeout is not a positive whole number of
// milliseconds.
func DSNWithBusyTimeout(path string, timeout time.Duration) string {
	if !filepath.IsAbs(path) {
		panic("dbtx: DSN requires an absolute path: " + path)
	}
	if timeout <= 0 || timeout%time.Millisecond != 0 {
		panic("dbtx: DSN requires a positive whole number of milliseconds: " + timeout.String())
	}
	return (&url.URL{Scheme: "file", Path: path}).String() +
		"?_busy_timeout=" + strconv.FormatInt(timeout.Milliseconds(), 10) + dsnPragmas
}
