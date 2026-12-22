package dbtx

import (
	"net/url"
	"path/filepath"
)

const dsnPragmas = "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_timezone=UTC"

// DSN returns the connection string for the speed db/sqlite module opening the
// writable SQLite database at path. Every connection enables foreign keys and
// WAL journaling, reads and writes times in UTC, starts write transactions with
// an immediate write lock, and waits up to five seconds for a lock. The
// returned string sets busy_timeout once; a connection needing another limit
// uses its own DSN rather than adding a second busy_timeout. DSN panics if path
// is not absolute. The database file is created on open if it does not exist.
func DSN(path string) string {
	if !filepath.IsAbs(path) {
		panic("dbtx: DSN requires an absolute path: " + path)
	}
	return (&url.URL{Scheme: "file", Path: path}).String() + dsnPragmas
}
