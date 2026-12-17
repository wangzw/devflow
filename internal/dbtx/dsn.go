package dbtx

import (
	"net/url"
	"path/filepath"
)

const dsnPragmas = "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"

// DSN returns the connection string for the speed db/sqlite module opening the
// writable SQLite database at path. Every connection enables foreign keys and
// WAL journaling, starts write transactions with an immediate write lock, and
// waits up to five seconds for a lock; a busy_timeout appended to the returned
// string overrides that limit. DSN panics if path is not absolute. The database
// file is created on open if it does not exist.
func DSN(path string) string {
	if !filepath.IsAbs(path) {
		panic("dbtx: DSN requires an absolute path: " + path)
	}
	return (&url.URL{Scheme: "file", Path: path}).String() + dsnPragmas
}
