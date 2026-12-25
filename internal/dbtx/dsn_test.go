package dbtx_test

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
)

const poolConnections = 8

func openDB(t *testing.T, dsn string) (*gorm.DB, *sql.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Dialector(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	return db, sqlDB
}

func queryInt(t *testing.T, conn *sql.Conn, query string) int {
	t.Helper()
	var value int
	if err := conn.QueryRowContext(context.Background(), query).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

// TestDSNPragmasOnEveryConnection checks that every connection opened by the pool enables foreign keys, WAL and the five-second busy timeout.
func TestDSNPragmasOnEveryConnection(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pragmas.db")
	_, sqlDB := openDB(t, dbtx.DSN(path))
	sqlDB.SetMaxOpenConns(poolConnections)
	sqlDB.SetMaxIdleConns(0)

	ctx := context.Background()
	conns := make([]*sql.Conn, 0, poolConnections)
	for range poolConnections {
		conn, err := sqlDB.Conn(ctx)
		if err != nil {
			t.Fatalf("sql.DB.Conn: %v", err)
		}
		conns = append(conns, conn)
	}
	t.Cleanup(func() {
		for _, conn := range conns {
			if err := conn.Close(); err != nil {
				t.Errorf("close connection: %v", err)
			}
		}
	})

	for i, conn := range conns {
		if got := queryInt(t, conn, "PRAGMA foreign_keys"); got != 1 {
			t.Errorf("connection %d: foreign_keys = %d, want 1", i, got)
		}
		var journalMode string
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatalf("connection %d: query journal_mode: %v", i, err)
		}
		if journalMode != "wal" {
			t.Errorf("connection %d: journal_mode = %q, want %q", i, journalMode, "wal")
		}
		if got := queryInt(t, conn, "PRAGMA busy_timeout"); got != 5000 {
			t.Errorf("connection %d: busy_timeout = %d, want 5000", i, got)
		}
	}
}

// TestDSNShorthandParameters checks that the DSN carries only the four shorthand parameters and that a direct driver connection applies the three pragmas.
func TestDSNShorthandParameters(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "shorthand.db")
	dsn := dbtx.DSN(path)

	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", dsn, err)
	}
	const wantQuery = "_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=1&_timezone=UTC"
	if parsed.RawQuery != wantQuery {
		t.Errorf("DSN(%q) query = %q, want %q", path, parsed.RawQuery, wantQuery)
	}
	if strings.Contains(dsn, "_pragma=") {
		t.Errorf("DSN(%q) = %q, must not contain _pragma=", path, dsn)
	}

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	ctx := context.Background()
	var foreignKeys, busyTimeout int
	if err := sqlDB.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
	var journalMode string
	if err := sqlDB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want %q", journalMode, "wal")
	}
	if err := sqlDB.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", busyTimeout)
	}
}

// TestDSNWithBusyTimeoutParameters checks that DSN equals DSNWithBusyTimeout
// with five seconds and that DSNWithBusyTimeout writes the given milliseconds.
func TestDSNWithBusyTimeoutParameters(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "busy-timeout.db")
	if got, want := dbtx.DSN(path), dbtx.DSNWithBusyTimeout(path, 5*time.Second); got != want {
		t.Errorf("DSN(%q) = %q, want DSNWithBusyTimeout 5s %q", path, got, want)
	}

	dsn := dbtx.DSNWithBusyTimeout(path, 1500*time.Millisecond)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", dsn, err)
	}
	const wantQuery = "_busy_timeout=1500&_journal_mode=WAL&_foreign_keys=1&_timezone=UTC"
	if parsed.RawQuery != wantQuery {
		t.Errorf("DSNWithBusyTimeout(%q, 1.5s) query = %q, want %q", path, parsed.RawQuery, wantQuery)
	}
}

// TestDSNWithBusyTimeoutPanicsOnInvalidTimeout checks that DSNWithBusyTimeout
// rejects a timeout that is not a positive whole number of milliseconds.
func TestDSNWithBusyTimeoutPanicsOnInvalidTimeout(t *testing.T) {
	t.Parallel()
	for _, timeout := range []time.Duration{0, -time.Second, 1500 * time.Microsecond} {
		t.Run(timeout.String(), func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recovered := recover(); recovered == nil {
					t.Errorf("DSNWithBusyTimeout(%v) did not panic", timeout)
				}
			}()
			dbtx.DSNWithBusyTimeout("/devflow.db", timeout)
		})
	}
}

// TestDSNBusyTimeoutSettingTakesEffect checks that a busy_timeout set once in the DSN takes effect.
func TestDSNBusyTimeoutSettingTakesEffect(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "busy-timeout.db")
	dsn := dbtx.DSNWithBusyTimeout(path, 200*time.Millisecond)
	_, sqlDB := openDB(t, dsn)

	var timeout int
	if err := sqlDB.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		t.Fatalf("query busy_timeout: %v", err)
	}
	if timeout != 200 {
		t.Errorf("busy_timeout = %d, want 200", timeout)
	}
}

// TestDSNEnforcesForeignKeys checks that a write violating a foreign key fails and a valid write succeeds.
func TestDSNEnforcesForeignKeys(t *testing.T) {
	t.Parallel()
	db, _ := openDB(t, dbtx.DSN(filepath.Join(t.TempDir(), "foreign-keys.db")))

	for _, statement := range []string{
		"CREATE TABLE parent (id INTEGER PRIMARY KEY)",
		"CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES parent(id))",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	err := db.Exec("INSERT INTO child (id, parent_id) VALUES (?, ?)", 1, 42).Error
	if err == nil {
		t.Fatal("inserting a child with a missing parent succeeded, want a foreign key error")
	}
	if !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("insert error = %v, want a foreign key constraint failure", err)
	}

	if err := db.Exec("INSERT INTO parent (id) VALUES (?)", 42).Error; err != nil {
		t.Fatalf("insert parent: %v", err)
	}
	if err := db.Exec("INSERT INTO child (id, parent_id) VALUES (?, ?)", 1, 42).Error; err != nil {
		t.Fatalf("insert child with existing parent: %v", err)
	}
}

// TestDSNSpecialCharacterPath checks that the database file is created at the exact path even when it holds spaces, non-ASCII characters and URI-reserved characters.
func TestDSNSpecialCharacterPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	name := "dev flow café?a#b%41&c.db"
	path := filepath.Join(dir, name)
	dsn := dbtx.DSN(path)
	if !strings.Contains(dsn, "caf%C3%A9") {
		t.Errorf("DSN(%q) = %q, want percent-encoded UTF-8 path", path, dsn)
	}
	db, sqlDB := openDB(t, dsn)

	if err := db.Exec("CREATE TABLE notes (body TEXT NOT NULL)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := db.Exec("INSERT INTO notes (body) VALUES (?)", "hello").Error; err != nil {
		t.Fatalf("insert note: %v", err)
	}

	var body string
	if err := sqlDB.QueryRowContext(context.Background(), "SELECT body FROM notes").Scan(&body); err != nil {
		t.Fatalf("select note: %v", err)
	}
	if body != "hello" {
		t.Errorf("body = %q, want %q", body, "hello")
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		t.Errorf("stat %q: mode %v, size %d; want a non-empty regular file", path, info.Mode(), info.Size())
	}
}

// TestDSNStoresUTCTime checks the stored text format of UTC times, their round trip and that text order matches chronological order.
func TestDSNStoresUTCTime(t *testing.T) {
	t.Parallel()
	db, sqlDB := openDB(t, dbtx.DSN(filepath.Join(t.TempDir(), "utc-time.db")))

	if err := db.Exec("CREATE TABLE timed (id INTEGER PRIMARY KEY, at DATETIME NOT NULL)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}

	base := time.Date(2026, 1, 2, 3, 4, 5, 120_000_000, time.UTC)
	times := []time.Time{
		base.Add(2 * time.Hour),
		base.Add(-7 * time.Minute),
		base,
		base.Add(-100 * time.Millisecond),
		base.Add(380 * time.Millisecond),
	}
	for i, at := range times {
		if err := db.Exec("INSERT INTO timed (id, at) VALUES (?, ?)", i+1, at).Error; err != nil {
			t.Fatalf("insert time %v: %v", at, err)
		}
	}

	ctx := context.Background()
	var stored string
	if err := sqlDB.QueryRowContext(ctx, "SELECT CAST(at AS TEXT) FROM timed WHERE id = ?", 3).Scan(&stored); err != nil {
		t.Fatalf("select stored text: %v", err)
	}
	if want := "2026-01-02 03:04:05.12+00:00"; stored != want {
		t.Errorf("stored text = %q, want %q", stored, want)
	}

	var got time.Time
	if err := sqlDB.QueryRowContext(ctx, "SELECT at FROM timed WHERE id = ?", 3).Scan(&got); err != nil {
		t.Fatalf("select time: %v", err)
	}
	if !got.Equal(base) {
		t.Errorf("read time = %v, want %v", got, base)
	}
	if got.Location() != time.UTC {
		t.Errorf("read location = %v, want %v", got.Location(), time.UTC)
	}

	rows, err := sqlDB.QueryContext(ctx, "SELECT id FROM timed ORDER BY at")
	if err != nil {
		t.Fatalf("select ordered ids: %v", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close rows: %v", err)
		}
	}()
	var gotIDs []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		gotIDs = append(gotIDs, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ids: %v", err)
	}

	order := []int{1, 2, 3, 4, 5}
	sort.Slice(order, func(i, j int) bool {
		return times[order[i]-1].Before(times[order[j]-1])
	})
	for i := range order {
		if gotIDs[i] != order[i] {
			t.Fatalf("ordered ids = %v, want chronological order %v", gotIDs, order)
		}
	}
}

// TestDSNPanicsOnRelativePath checks that DSN rejects relative and empty paths.
func TestDSNPanicsOnRelativePath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"bare name", "devflow.db"},
		{"dot prefix", "./devflow.db"},
		{"parent prefix", "../devflow.db"},
		{"subdirectory", "data/devflow.db"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recovered := recover(); recovered == nil {
					t.Errorf("DSN(%q) did not panic", tc.path)
				}
			}()
			dbtx.DSN(tc.path)
		})
	}
}
