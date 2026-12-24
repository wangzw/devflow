package host

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	gosqlite "modernc.org/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestDBCheckHealthyClosedDatabase checks that a cleanly closed database passes the check and keeps its bytes.
func TestDBCheckHealthyClosedDatabase(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, true, []migrationID{{Module: "ledger", File: "0001_init.sql"}}, 20)
	before := dbCheckTestRead(t, path)
	known := []migrationID{
		{Module: "ledger", File: "0001_init.sql"},
		{Module: "notify", File: "0001_notices.sql"},
	}
	if err := checkDatabase(context.Background(), path, known); err != nil {
		t.Fatalf("checkDatabase: %v", err)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("database file bytes changed after check")
	}
	if wal, exists := dbCheckTestReadIfExists(t, path+"-wal"); exists && len(wal) != 0 {
		t.Errorf("WAL is not empty after check: %d bytes", len(wal))
	}
}

// TestDBCheckHealthyCrashWAL checks that a database copied with its uncheckpointed WAL and without the shared-memory file passes, keeps both files' bytes, and still exposes the WAL contents.
func TestDBCheckHealthyCrashWAL(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "state.db")
	handle, pool := dbCheckTestOpenUncheckpointed(t, src)
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("create notes table: %v", err)
	}
	dbCheckTestInsertRecords(t, handle, []migrationID{{Module: "ledger", File: "0001_init.sql"}})
	for i := range 10 {
		if err := handle.Exec("INSERT INTO notes (body) VALUES (?)", fmt.Sprintf("wal note %d", i)).Error; err != nil {
			t.Fatalf("insert notes: %v", err)
		}
	}
	if info, err := os.Stat(src + "-wal"); err != nil {
		t.Fatalf("source database left no WAL: %v", err)
	} else if info.Size() == 0 {
		t.Fatalf("source database WAL is empty")
	}

	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, pool)

	dbBefore := dbCheckTestRead(t, dst)
	walBefore := dbCheckTestRead(t, dst+"-wal")
	if err := checkDatabase(context.Background(), dst, []migrationID{{Module: "ledger", File: "0001_init.sql"}}); err != nil {
		t.Fatalf("checkDatabase: %v", err)
	}
	if after := dbCheckTestRead(t, dst); !bytes.Equal(dbBefore, after) {
		t.Errorf("crash WAL case: database file bytes changed after check")
	}
	if after := dbCheckTestRead(t, dst+"-wal"); !bytes.Equal(walBefore, after) {
		t.Errorf("crash WAL case: WAL bytes changed after check")
	}

	readHandle, readPool := dbCheckTestOpenDSN(t, readOnlyDatabaseDSN(dst))
	defer dbCheckTestClose(t, readPool)
	var body string
	if err := readHandle.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error; err != nil {
		t.Fatalf("read content from WAL: %v", err)
	}
	if body != "wal note 0" {
		t.Errorf("WAL content = %q, want %q", body, "wal note 0")
	}
}

// TestDBCheckNewDatabase checks that a missing or empty database file passes without being created or written.
func TestDBCheckNewDatabase(t *testing.T) {
	t.Parallel()

	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stat after checking missing database = %v, want still missing", err)
		}
	})

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("create empty database file: %v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase: %v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("empty database file received %d bytes", len(got))
		}
	})

	t.Run("empty with empty WAL", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("create empty database file: %v", err)
		}
		if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
			t.Fatalf("create empty WAL file: %v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase: %v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("empty database file received %d bytes", len(got))
		}
		if got := dbCheckTestRead(t, path+"-wal"); len(got) != 0 {
			t.Errorf("empty WAL received %d bytes", len(got))
		}
	})

	t.Run("empty with non-empty journal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("create empty database file: %v", err)
		}
		journal := bytes.Repeat([]byte("j"), 512)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatalf("create rollback journal: %v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase failed with a rollback journal beside an empty database: %v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("empty database file received %d bytes", len(got))
		}
		if got := dbCheckTestRead(t, path+"-journal"); !bytes.Equal(journal, got) {
			t.Errorf("rollback journal bytes changed after check")
		}
	})

	t.Run("empty with empty WAL and non-empty journal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("create empty database file: %v", err)
		}
		if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
			t.Fatalf("create empty WAL file: %v", err)
		}
		journal := bytes.Repeat([]byte("j"), 512)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatalf("create rollback journal: %v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase failed with a rollback journal beside an empty database and WAL: %v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("empty database file received %d bytes", len(got))
		}
		if got := dbCheckTestRead(t, path+"-wal"); len(got) != 0 {
			t.Errorf("empty WAL received %d bytes", len(got))
		}
		if got := dbCheckTestRead(t, path+"-journal"); !bytes.Equal(journal, got) {
			t.Errorf("rollback journal bytes changed after check")
		}
	})

	t.Run("non-empty beside non-empty journal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		dbCheckTestCreateDB(t, path, false, nil, 5)
		dbBefore := dbCheckTestRead(t, path)
		journal := bytes.Repeat([]byte("j"), 512)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatalf("create rollback journal: %v", err)
		}
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("checkDatabase succeeded with a rollback journal beside a non-empty database")
		}
		var corrupt *corruptError
		if errors.As(err, &corrupt) {
			t.Fatalf("rollback journal was reported as corruption: %v", err)
		}
		for _, want := range []string{path, path + "-journal", "interrupted", "Move"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err.Error(), want)
			}
		}
		if after := dbCheckTestRead(t, path); !bytes.Equal(dbBefore, after) {
			t.Errorf("database file bytes changed after check")
		}
		if after := dbCheckTestRead(t, path+"-journal"); !bytes.Equal(journal, after) {
			t.Errorf("rollback journal bytes changed after check")
		}
	})

	t.Run("one byte", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, []byte{'x'}, 0o600); err != nil {
			t.Fatalf("create one-byte database file: %v", err)
		}
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("one-byte database file was treated as a new database")
		}
		var corrupt *corruptError
		if !errors.As(err, &corrupt) {
			t.Fatalf("one-byte database file returned %T: %v, want corruptError", err, err)
		}
		if after := dbCheckTestRead(t, path); !bytes.Equal([]byte{'x'}, after) {
			t.Errorf("one-byte database file was changed")
		}
	})

	t.Run("empty beside non-empty WAL", func(t *testing.T) {
		t.Parallel()
		path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
			if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
				t.Fatalf("create notes table: %v", err)
			}
			if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
				t.Fatalf("insert notes: %v", err)
			}
		})
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("truncate database file to 0 bytes: %v", err)
		}
		walBefore := dbCheckTestRead(t, path+"-wal")
		if len(walBefore) == 0 {
			t.Fatalf("WAL is empty; cannot test a non-empty WAL")
		}
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("checkDatabase succeeded with a non-empty WAL beside a 0-byte database")
		}
		var corrupt *corruptError
		if !errors.As(err, &corrupt) {
			t.Fatalf("0-byte database with non-empty WAL returned %T: %v, want corruptError", err, err)
		}
		if corrupt.Path != path {
			t.Errorf("corruptError.Path = %q, want %q", corrupt.Path, path)
		}
		if after := dbCheckTestRead(t, path); len(after) != 0 {
			t.Errorf("database file received %d bytes", len(after))
		}
		if after := dbCheckTestRead(t, path+"-wal"); !bytes.Equal(walBefore, after) {
			t.Errorf("WAL bytes changed after check")
		}
	})
}

// TestDBCheckCorruptHeader checks that a database whose header is replaced with text is reported as corrupt and left unchanged.
func TestDBCheckCorruptHeader(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	data := dbCheckTestRead(t, path)
	text := bytes.Repeat([]byte("not sqlite "), len(data)/len("not sqlite ")+1)
	copy(data, text)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("overwrite database file header: %v", err)
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("checkDatabase succeeded after overwriting the file header")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("overwriting the file header returned %T: %v, want corruptError", err, err)
	}
	if corrupt.Path != path {
		t.Errorf("corruptError.Path = %q, want %q", corrupt.Path, path)
	}
	if corrupt.Reason == "" {
		t.Errorf("corruptError.Reason is empty")
	}
	for _, want := range []string{path, corrupt.Reason, "not changed", "state.db", "state.db-wal", "state.db-shm", "empty ledger"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(data, after) {
		t.Errorf("corrupt database file was changed")
	}
	if wal, exists := dbCheckTestReadIfExists(t, path+"-wal"); exists && len(wal) != 0 {
		t.Errorf("extra WAL is not empty after check: %d bytes", len(wal))
	}
}

// TestDBCheckTruncatedFile checks that a truncated multi-page database is reported as corrupt and left unchanged.
func TestDBCheckTruncatedFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateLargeDB(t, path, 120)
	data := dbCheckTestRead(t, path)
	if len(data) <= 2*4096 {
		t.Fatalf("database is only %d bytes, too small to truncate into multi-page corruption", len(data))
	}
	truncated := data[:len(data)/2]
	if err := os.WriteFile(path, truncated, 0o600); err != nil {
		t.Fatalf("truncate database: %v", err)
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("checkDatabase succeeded after truncation")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("truncated file returned %T: %v, want corruptError", err, err)
	}
	lower := strings.ToLower(corrupt.Reason)
	if strings.Contains(lower, "not a database") {
		t.Errorf("truncated database was reported as not a database: %q", corrupt.Reason)
	}
	if !strings.Contains(lower, "malformed") && !strings.Contains(corrupt.Reason, "11") {
		t.Errorf("truncated database reason %q does not show error code 11", corrupt.Reason)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(truncated, after) {
		t.Errorf("truncated database file was changed")
	}
}

// TestDBCheckCorruptMiddlePage checks that overwriting a middle page is reported as corrupt with the first integrity-check reason and leaves the file unchanged.
func TestDBCheckCorruptMiddlePage(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateLargeDB(t, path, 200)
	data := dbCheckTestRead(t, path)
	if len(data) <= 3*4096 {
		t.Fatalf("database is only %d bytes, no middle page to overwrite", len(data))
	}
	page := make([]byte, 4096)
	for i := range page {
		page[i] = byte(i*7 + 3)
	}
	copy(data[2*4096:], page)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("overwrite middle page: %v", err)
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("checkDatabase succeeded after overwriting the middle page")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("overwriting the middle page returned %T: %v, want corruptError", err, err)
	}
	if corrupt.Reason == "" || corrupt.Reason == "ok" {
		t.Errorf("corruptError.Reason = %q, want the first integrity check reason", corrupt.Reason)
	}
	if strings.Contains(strings.ToLower(corrupt.Reason), "not a database") {
		t.Errorf("overwriting the middle page was reported as not a database: %q", corrupt.Reason)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(data, after) {
		t.Errorf("corrupt database file was changed")
	}
}

// TestDBCheckCorruptWithWALBytesUnchanged checks that a corrupted database with a WAL present is reported as corrupt and that both files keep their exact bytes.
func TestDBCheckCorruptWithWALBytesUnchanged(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "state.db")
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(src))
	if err := handle.Exec("CREATE TABLE small (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("create small table: %v", err)
	}
	if err := handle.Exec("CREATE TABLE big (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("create big table: %v", err)
	}
	if err := handle.Exec("INSERT INTO small (body) VALUES (?)", "small old").Error; err != nil {
		t.Fatalf("insert into small: %v", err)
	}
	for range 40 {
		if err := handle.Exec("INSERT INTO big (body) VALUES (?)", strings.Repeat("z", 1000)).Error; err != nil {
			t.Fatalf("insert into big: %v", err)
		}
	}
	dbCheckTestClose(t, pool)

	writer, writePool := dbCheckTestOpenUncheckpointed(t, src)
	if err := writer.Exec("INSERT INTO small (body) VALUES (?)", "small new").Error; err != nil {
		t.Fatalf("writing small produced WAL: %v", err)
	}
	if info, err := os.Stat(src + "-wal"); err != nil {
		t.Fatalf("source database left no WAL: %v", err)
	} else if info.Size() == 0 {
		t.Fatalf("source database WAL is empty")
	}

	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, writePool)

	data := dbCheckTestRead(t, dst)
	if len(data) <= 3*4096 {
		t.Fatalf("database is only %d bytes, no middle page to overwrite", len(data))
	}
	page := make([]byte, 4096)
	for i := range page {
		page[i] = byte(i*13 + 1)
	}
	copy(data[2*4096:], page)
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("overwrite middle page of database with WAL: %v", err)
	}
	dbBefore := dbCheckTestRead(t, dst)
	walBefore := dbCheckTestRead(t, dst+"-wal")

	err := checkDatabase(context.Background(), dst, nil)
	if err == nil {
		t.Fatalf("check succeeded on corrupt database with WAL")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("corrupt database with WAL returned %T: %v, want corruptError", err, err)
	}
	if after := dbCheckTestRead(t, dst); !bytes.Equal(dbBefore, after) {
		t.Errorf("corrupt database file bytes changed after check")
	}
	if after := dbCheckTestRead(t, dst+"-wal"); !bytes.Equal(walBefore, after) {
		t.Errorf("corrupt database WAL bytes changed after check")
	}
}

// TestDBCheckMovedDatabaseStaleWAL checks that a remaining WAL without its database lets the check pass as a new database and does not affect the new database created afterwards.
func TestDBCheckMovedDatabaseStaleWAL(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "state.db")
	handle, pool := dbCheckTestOpenUncheckpointed(t, src)
	if err := handle.Exec("CREATE TABLE oldtable (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("create oldtable: %v", err)
	}
	if err := handle.Exec("INSERT INTO oldtable (body) VALUES (?)", "old data").Error; err != nil {
		t.Fatalf("insert into oldtable: %v", err)
	}
	if info, err := os.Stat(src + "-wal"); err != nil {
		t.Fatalf("source database left no WAL: %v", err)
	} else if info.Size() == 0 {
		t.Fatalf("source database WAL is empty")
	}

	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, pool)

	if err := checkDatabase(context.Background(), dst, nil); err != nil {
		t.Fatalf("checkDatabase failed when only WAL remained after moving database: %v", err)
	}

	newHandle, newPool := dbCheckTestOpenDSN(t, dbtx.DSN(dst))
	defer dbCheckTestClose(t, newPool)
	var tables []string
	if err := newHandle.Raw("SELECT name FROM sqlite_master WHERE type = 'table'").Scan(&tables).Error; err != nil {
		t.Fatalf("query tables of new database: %v", err)
	}
	if len(tables) != 0 {
		t.Errorf("new database has tables %v; old WAL was used", tables)
	}
	if err := newHandle.Exec("CREATE TABLE newtable (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("create table in new database: %v", err)
	}
	if err := newHandle.Exec("INSERT INTO newtable (body) VALUES (?)", "new data").Error; err != nil {
		t.Fatalf("insert into new database: %v", err)
	}
	var body string
	if err := newHandle.Raw("SELECT body FROM newtable LIMIT 1").Scan(&body).Error; err != nil {
		t.Fatalf("read new database: %v", err)
	}
	if body != "new data" {
		t.Errorf("content read from new database = %q, want %q", body, "new data")
	}
}

// TestDBCheckSpecialPath checks that a database path with spaces, non-ASCII characters and a question mark is handled and named correctly.
func TestDBCheckSpecialPath(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "data café dir ?")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create special path directory: %v", err)
	}
	path := filepath.Join(dir, "state café ledger ?.db")
	dbCheckTestCreateDB(t, path, true, []migrationID{{Module: "ledger", File: "0001_init.sql"}}, 5)
	if err := checkDatabase(context.Background(), path, []migrationID{{Module: "ledger", File: "0001_init.sql"}}); err != nil {
		t.Fatalf("special path checkDatabase: %v", err)
	}

	data := dbCheckTestRead(t, path)
	copy(data, bytes.Repeat([]byte("not sqlite "), len(data)/len("not sqlite ")+1))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("overwrite file header of special path database: %v", err)
	}
	err := checkDatabase(context.Background(), path, nil)
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("special path corrupt database returned %T: %v, want corruptError", err, err)
	}
	if corrupt.Path != path {
		t.Errorf("corruptError.Path = %q, want %q", corrupt.Path, path)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not contain full path %q", err.Error(), path)
	}
}

// TestDBCheckMigrationRecords checks that the migration record comparison passes when known catches up and lists every unknown record otherwise.
func TestDBCheckMigrationRecords(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		withTable   bool
		records     []migrationID
		known       []migrationID
		wantUnknown []migrationID
	}{
		{
			name:      "no table",
			withTable: false,
			known:     []migrationID{{Module: "ledger", File: "0001_init.sql"}},
		},
		{
			name:      "no records",
			withTable: true,
			known:     []migrationID{{Module: "ledger", File: "0001_init.sql"}},
		},
		{
			name:      "same records",
			withTable: true,
			records:   []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			known:     []migrationID{{Module: "ledger", File: "0001_init.sql"}},
		},
		{
			name:      "new migrations",
			withTable: true,
			records:   []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			known: []migrationID{
				{Module: "ledger", File: "0001_init.sql"},
				{Module: "ledger", File: "0002_more.sql"},
			},
		},
		{
			name:        "extra file",
			withTable:   true,
			records:     []migrationID{{Module: "ledger", File: "0001_init.sql"}, {Module: "ledger", File: "0009_extra.sql"}},
			known:       []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			wantUnknown: []migrationID{{Module: "ledger", File: "0009_extra.sql"}},
		},
		{
			name:        "extra module",
			withTable:   true,
			records:     []migrationID{{Module: "ledger", File: "0001_init.sql"}, {Module: "notify", File: "0001_notices.sql"}},
			known:       []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			wantUnknown: []migrationID{{Module: "notify", File: "0001_notices.sql"}},
		},
		{
			name:      "extra file and module",
			withTable: true,
			records: []migrationID{
				{Module: "ledger", File: "0001_init.sql"},
				{Module: "ledger", File: "0002_more.sql"},
				{Module: "notify", File: "0001_notices.sql"},
			},
			known: []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			wantUnknown: []migrationID{
				{Module: "ledger", File: "0002_more.sql"},
				{Module: "notify", File: "0001_notices.sql"},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "state.db")
			dbCheckTestCreateDB(t, path, c.withTable, c.records, 3)
			before := dbCheckTestRead(t, path)

			err := checkDatabase(context.Background(), path, c.known)
			if len(c.wantUnknown) == 0 {
				if err != nil {
					t.Fatalf("checkDatabase: %v", err)
				}
			} else {
				if err == nil {
					t.Fatalf("checkDatabase succeeded, want unknownMigrationError")
				}
				var unknown *unknownMigrationError
				if !errors.As(err, &unknown) {
					t.Fatalf("checkDatabase returned %T: %v, want unknownMigrationError", err, err)
				}
				if unknown.Path != path {
					t.Errorf("unknownMigrationError.Path = %q, want %q", unknown.Path, path)
				}
				if !reflect.DeepEqual(unknown.Unknown, c.wantUnknown) {
					t.Errorf("Unknown = %+v, want %+v", unknown.Unknown, c.wantUnknown)
				}
				for _, id := range c.wantUnknown {
					for _, want := range []string{id.Module, id.File} {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("error %q does not contain %q", err.Error(), want)
						}
					}
				}
				for _, want := range []string{"not changed", "newer version"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err.Error(), want)
					}
				}
			}
			if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
				t.Errorf("database file bytes changed after check")
			}
		})
	}
}

// TestDBCheckDeclaredMigrations checks that declared migrations are collected from each module's sqlite subdirectory and that invalid entries are refused.
func TestDBCheckDeclaredMigrations(t *testing.T) {
	t.Parallel()

	modules := []core.Module{
		{
			Name: "ledger",
			Resources: []any{
				"not a migration resource",
				db.Migrations{FS: fstest.MapFS{
					"sqlite/0002_more.sql":   &fstest.MapFile{Data: []byte("SELECT 2;")},
					"sqlite/0001_init.sql":   &fstest.MapFile{Data: []byte("SELECT 1;")},
					"postgres/0001_init.sql": &fstest.MapFile{Data: []byte("SELECT 9;")},
				}},
			},
		},
		{
			Name: "notify",
			Resources: []any{
				db.Migrations{FS: fstest.MapFS{
					"sqlite/0001_notices.sql": &fstest.MapFile{Data: []byte("SELECT 3;")},
				}},
			},
		},
		{
			Name: "external",
			Resources: []any{
				db.Migrations{FS: fstest.MapFS{
					"postgres/0001_only.sql": &fstest.MapFile{Data: []byte("SELECT 4;")},
				}},
			},
		},
		{Name: "nil fs", Resources: []any{db.Migrations{}}},
		{Name: "session"},
	}
	got, err := declaredMigrations(modules)
	if err != nil {
		t.Fatalf("declaredMigrations: %v", err)
	}
	want := []migrationID{
		{Module: "ledger", File: "0001_init.sql"},
		{Module: "ledger", File: "0002_more.sql"},
		{Module: "notify", File: "0001_notices.sql"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("declaredMigrations = %+v, want %+v", got, want)
	}

	t.Run("invalid entry", func(t *testing.T) {
		t.Parallel()
		_, err := declaredMigrations([]core.Module{{
			Name: "bad",
			Resources: []any{db.Migrations{FS: fstest.MapFS{
				"sqlite/README.txt": &fstest.MapFile{Data: []byte("not a migration")},
			}}},
		}})
		if err == nil {
			t.Fatalf("declaredMigrations accepted a non-.sql file")
		}
	})
}

// TestDBCheckDeclaredMigrationsIncludesChangelogDB checks that changelog.db's
// sqlite migration is collected from DefaultModules as a known migration and
// that an unknown future changelog.db migration is still refused.
func TestDBCheckDeclaredMigrationsIncludesChangelogDB(t *testing.T) {
	t.Parallel()

	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	known, err := declaredMigrations(DefaultModules(Config{}, clk))
	if err != nil {
		t.Fatalf("declaredMigrations: %v", err)
	}
	changelogMigration := migrationID{Module: changelogdb.ModuleName, File: "0001_changelog.sql"}
	if !slices.Contains(known, changelogMigration) {
		t.Errorf("declared migrations = %+v, want %+v", known, changelogMigration)
	}

	sharedPath := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, sharedPath, true, []migrationID{changelogMigration}, 3)
	if err := checkDatabase(context.Background(), sharedPath, known); err != nil {
		t.Fatalf("checkDatabase with recorded changelog.db migration: %v", err)
	}

	futurePath := filepath.Join(t.TempDir(), "state.db")
	future := migrationID{Module: changelogdb.ModuleName, File: "0002_future.sql"}
	dbCheckTestCreateDB(t, futurePath, true, []migrationID{future}, 3)
	err = checkDatabase(context.Background(), futurePath, known)
	if err == nil {
		t.Fatal("checkDatabase accepted an unknown future changelog.db migration")
	}
	var unknown *unknownMigrationError
	if !errors.As(err, &unknown) {
		t.Fatalf("checkDatabase returned %T: %v, want unknownMigrationError", err, err)
	}
	if unknown.Path != futurePath {
		t.Errorf("unknownMigrationError.Path = %q, want %q", unknown.Path, futurePath)
	}
	if !reflect.DeepEqual(unknown.Unknown, []migrationID{future}) {
		t.Errorf("Unknown = %+v, want %+v", unknown.Unknown, []migrationID{future})
	}
	for _, want := range []string{future.Module, future.File} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
}

// TestDBCheckConfirmCorruption checks the orders used to confirm damage: it only reports corruption after both files read in full and the repeated check reports damage again.
func TestDBCheckConfirmCorruption(t *testing.T) {
	t.Parallel()

	const path = "/tmp/state.db"
	readFailure := errors.New("input/output error")
	cases := []struct {
		name        string
		checkErrs   []error
		readErr     error
		wantErr     error
		wantCorrupt bool
		wantReason  string
		wantChecks  int
		wantReads   int
	}{
		{
			name:       "damaged and unreadable",
			checkErrs:  []error{&corruptError{Path: path, Reason: "first damage"}},
			readErr:    readFailure,
			wantErr:    readFailure,
			wantChecks: 1,
			wantReads:  1,
		},
		{
			name:       "damaged, readable, second passes",
			checkErrs:  []error{&corruptError{Path: path, Reason: "first damage"}, nil},
			wantChecks: 2,
			wantReads:  2,
		},
		{
			name:        "damaged twice",
			checkErrs:   []error{&corruptError{Path: path, Reason: "first damage"}, &corruptError{Path: path, Reason: "second damage"}},
			wantCorrupt: true,
			wantReason:  "second damage",
			wantChecks:  2,
			wantReads:   2,
		},
		{
			name:       "passes at first",
			checkErrs:  []error{nil},
			wantChecks: 1,
			wantReads:  0,
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			checks := 0
			var readPaths []string
			check := func(context.Context) error {
				err := c.checkErrs[checks]
				checks++
				return err
			}
			read := func(_ context.Context, filePath string) error {
				readPaths = append(readPaths, filePath)
				if c.readErr != nil {
					return fmt.Errorf("read database file %s: %w", filePath, c.readErr)
				}
				return nil
			}
			err := confirmCorruption(context.Background(), path, check, read)
			if checks != c.wantChecks {
				t.Errorf("check count = %d, want %d", checks, c.wantChecks)
			}
			var wantPaths []string
			if c.wantReads > 0 {
				wantPaths = []string{path, path + "-wal"}[:c.wantReads]
			}
			if !reflect.DeepEqual(readPaths, wantPaths) {
				t.Errorf("ordinary read paths = %q, want %q", readPaths, wantPaths)
			}
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("confirmCorruption = %v, want it to contain %v", err, c.wantErr)
				}
				var corrupt *corruptError
				if errors.As(err, &corrupt) {
					t.Fatalf("read failure was reported as corruption: %v", err)
				}
				if !strings.Contains(err.Error(), path) {
					t.Errorf("error %q does not name path %q", err, path)
				}
				return
			}
			if c.wantCorrupt {
				var corrupt *corruptError
				if !errors.As(err, &corrupt) {
					t.Fatalf("confirmCorruption returned %T: %v, want corruptError", err, err)
				}
				if corrupt.Path != path || corrupt.Reason != c.wantReason {
					t.Errorf("corruptError = %+v, want path %q, reason %q", corrupt, path, c.wantReason)
				}
				return
			}
			if err != nil {
				t.Fatalf("confirmCorruption: %v", err)
			}
		})
	}
}

// TestDBCheckHotJournalNotCorrupt checks that a rollback journal left by an interrupted first start returns an ordinary error with the journal path and recovery steps without touching the files.
func TestDBCheckHotJournalNotCorrupt(t *testing.T) {
	t.Parallel()

	path := dbCheckTestCopyWithHotJournal(t)
	dbBefore := dbCheckTestRead(t, path)
	journalPath := path + "-journal"
	journalBefore := dbCheckTestRead(t, journalPath)
	if len(journalBefore) == 0 {
		t.Fatalf("rollback journal is empty")
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("checkDatabase succeeded with an unrolled-back journal")
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("journal left by interrupted first startup was reported as corruption: %v", err)
	}
	text := err.Error()
	for _, want := range []string{path, journalPath, "interrupted", "Move"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q does not contain %q", text, want)
		}
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(dbBefore, after) {
		t.Errorf("database file bytes changed after check")
	}
	if after := dbCheckTestRead(t, journalPath); !bytes.Equal(journalBefore, after) {
		t.Errorf("rollback journal bytes changed after check")
	}
}

func dbCheckTestCopyWithHotJournal(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "state.db")
	dsn := (&url.URL{Scheme: "file", Path: src}).String() + "?mode=rwc&_pragma=journal_mode(DELETE)&_pragma=busy_timeout(5000)&_timezone=UTC"
	handle, pool := dbCheckTestOpenDSN(t, dsn)
	pool.SetMaxOpenConns(1)
	closed := false
	defer func() {
		if !closed {
			_ = pool.Close()
		}
	}()
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("create notes table: %v", err)
	}
	for i := range 20 {
		if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", fmt.Sprintf("%04d-%s", i, strings.Repeat("a", 1000))).Error; err != nil {
			t.Fatalf("insert notes: %v", err)
		}
	}
	if err := handle.Exec("PRAGMA cache_size=1").Error; err != nil {
		t.Fatalf("set cache_size: %v", err)
	}
	tx := handle.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	if err := tx.Exec("UPDATE notes SET body = ?", strings.Repeat("b", 4000)).Error; err != nil {
		t.Fatalf("insert in transaction: %v", err)
	}
	info, err := os.Stat(src + "-journal")
	if err != nil {
		t.Fatalf("no rollback journal while transaction is active: %v", err)
	}
	if info.Size() <= 512 {
		t.Fatalf("rollback journal during transaction is only %d bytes and does not include original page", info.Size())
	}
	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-journal", dst+"-journal")
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}
	dbCheckTestClose(t, pool)
	closed = true
	return dst
}

const dbCheckCancelProbeFunc = "devflow_dbcheck_cancel_probe"

var (
	dbCheckCancelProbeMu     sync.Mutex
	dbCheckCancelProbeCancel context.CancelFunc
)

func init() {
	if err := gosqlite.RegisterDeterministicScalarFunction(dbCheckCancelProbeFunc, 1, dbCheckCancelProbe); err != nil {
		panic(fmt.Sprintf("failed to register cancel test function %s: %v", dbCheckCancelProbeFunc, err))
	}
}

func dbCheckCancelProbe(_ *gosqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	dbCheckCancelProbeMu.Lock()
	cancel := dbCheckCancelProbeCancel
	dbCheckCancelProbeCancel = nil
	dbCheckCancelProbeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return nil, nil
}

// TestDBCheckCancelDuringIntegrityCheck checks that cancelling while the integrity check runs returns context.Canceled, not a corruption error, and leaves the database unchanged.
func TestDBCheckCancelDuringIntegrityCheck(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateCancelDB(t, path)
	before := dbCheckTestRead(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dbCheckCancelProbeMu.Lock()
	dbCheckCancelProbeCancel = cancel
	dbCheckCancelProbeMu.Unlock()
	t.Cleanup(func() {
		dbCheckCancelProbeMu.Lock()
		dbCheckCancelProbeCancel = nil
		dbCheckCancelProbeMu.Unlock()
	})

	start := time.Now()
	err := checkDatabase(ctx, path, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("checkDatabase succeeded after cancellation")
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("cancellation was reported as database corruption: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error after cancellation = %v, want context.Canceled", err)
	}
	if elapsed > 4*time.Second {
		t.Errorf("took %v to return after cancellation, want a quick return", elapsed)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("database file bytes changed after cancellation")
	}
}

func dbCheckTestCreateCancelDB(t *testing.T, path string) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	defer dbCheckTestClose(t, pool)
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("create notes table: %v", err)
	}
	if err := handle.Exec("WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x < 20) INSERT INTO notes(body) SELECT printf('%064d', x) FROM seq").Error; err != nil {
		t.Fatalf("insert notes: %v", err)
	}
	if err := handle.Exec("CREATE INDEX idx_notes_probe ON notes(" + dbCheckCancelProbeFunc + "(body))").Error; err != nil {
		t.Fatalf("create expression index: %v", err)
	}
}

// TestDBCheckUnsupportedFileFormatCorrupt checks that a damaged schema format number is reported as corruption.
func TestDBCheckUnsupportedFileFormatCorrupt(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	data := dbCheckTestRead(t, path)
	if len(data) <= 47 {
		t.Fatalf("database file is only %d bytes", len(data))
	}
	data[47] = 0xee
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("rewrite format number in file header: %v", err)
	}
	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("check succeeded on database with corrupt format number")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("corrupt format number returned %T: %v, want corruptError", err, err)
	}
	if corrupt.Path != path {
		t.Errorf("corruptError.Path = %q, want %q", corrupt.Path, path)
	}
	if !strings.Contains(strings.ToLower(corrupt.Reason), "unsupported file format") {
		t.Errorf("corruptError.Reason = %q, want it to mention unsupported file format", corrupt.Reason)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(data, after) {
		t.Errorf("corrupt database file bytes changed after check")
	}
}

// TestDBCheckSQLiteCorruptCodeClass pins which SQLite main error codes count as damage.
func TestDBCheckSQLiteCorruptCodeClass(t *testing.T) {
	t.Parallel()

	for _, code := range []int{11, 26, 267} {
		if !isSQLiteCorruptCode(code) {
			t.Errorf("isSQLiteCorruptCode(%d) = false, want true", code)
		}
	}
	for _, code := range []int{1, 5, 10, 14, 776, 8458} {
		if isSQLiteCorruptCode(code) {
			t.Errorf("isSQLiteCorruptCode(%d) = true, want false", code)
		}
	}
	if !isSQLiteCorruptError(1, "SQL logic error: unsupported file format (1)") {
		t.Errorf("unsupported file format was not classified as corruption")
	}
	if isSQLiteCorruptError(1, "SQL logic error: no such table: x (1)") {
		t.Errorf("other errors with primary code 1 were classified as corruption")
	}
}

// TestDBCheckIntegrityResultClassification checks that every non-ok result row is a damage candidate regardless of the wording SQLite puts in it.
func TestDBCheckIntegrityResultClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		rows        []string
		wantCorrupt bool
		wantReason  string
	}{
		{
			name:        "failed to get page",
			rows:        []string{"*** in database main ***\nTree 2 page 42: failed to get page 42"},
			wantCorrupt: true,
			wantReason:  "Tree 2 page 42: failed to get page 42",
		},
		{
			name:        "error code 8458",
			rows:        []string{"Tree 2 page 42: unable to get the page. error code=8458"},
			wantCorrupt: true,
			wantReason:  "Tree 2 page 42: unable to get the page. error code=8458",
		},
		{
			name:        "error code 1",
			rows:        []string{"read failure error code=1"},
			wantCorrupt: true,
			wantReason:  "read failure error code=1",
		},
		{
			name:        "code 11",
			rows:        []string{"*** in database main ***\nTree 2 page 4: btreeInitPage() returns error code 11"},
			wantCorrupt: true,
			wantReason:  "Tree 2 page 4: btreeInitPage() returns error code 11",
		},
		{
			name:        "code 26",
			rows:        []string{"not a database error code=26"},
			wantCorrupt: true,
			wantReason:  "not a database error code=26",
		},
		{
			name:        "first non-ok row wins",
			rows:        []string{"wrong # of entries in index tk", "Tree 2 page 4: btreeInitPage() returns error code 267"},
			wantCorrupt: true,
			wantReason:  "wrong # of entries in index tk",
		},
		{
			name:        "ok",
			rows:        []string{"ok"},
			wantCorrupt: false,
		},
		{
			name:        "empty rows",
			rows:        nil,
			wantCorrupt: false,
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reason, corrupt := firstIntegrityFailure(c.rows)
			if corrupt != c.wantCorrupt {
				t.Fatalf("firstIntegrityFailure = (%q, %v), want corrupt = %v", reason, corrupt, c.wantCorrupt)
			}
			if corrupt && reason != c.wantReason {
				t.Errorf("reason = %q, want %q", reason, c.wantReason)
			}
		})
	}
}

// TestDBCheckDirectoryPathNotCorrupt checks that a directory at the database path returns an ordinary error rather than corruption.
func TestDBCheckDirectoryPathNotCorrupt(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("checkDatabase succeeded when database path is a directory")
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("a directory database path was reported as corruption: %v", err)
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "directory") {
		t.Errorf("error %q does not name the directory path and reason", err.Error())
	}
}

// TestDBCheckWALDamageAccepted records that SQLite ignores damage in the WAL and the check still passes.
func TestDBCheckWALDamageAccepted(t *testing.T) {
	t.Parallel()

	path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
		if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
			t.Fatalf("create notes table: %v", err)
		}
		if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
			t.Fatalf("insert notes: %v", err)
		}
	})
	walPath := path + "-wal"
	wal := dbCheckTestRead(t, walPath)
	if len(wal) == 0 {
		t.Fatalf("WAL is empty")
	}
	wal[0] ^= 0xff
	if err := os.WriteFile(walPath, wal, 0o600); err != nil {
		t.Fatalf("corrupt WAL header: %v", err)
	}
	if err := checkDatabase(context.Background(), path, nil); err != nil {
		t.Fatalf("per ruling, integrity check should pass when WAL is corrupt: %v", err)
	}
}

// TestDBCheckWriteVersionDamageAccepted records that a damaged write-version header byte passes the check.
func TestDBCheckWriteVersionDamageAccepted(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	data := dbCheckTestRead(t, path)
	if len(data) <= 18 {
		t.Fatalf("database file is only %d bytes", len(data))
	}
	data[18] = 0xee
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("rewrite write version number: %v", err)
	}
	if err := checkDatabase(context.Background(), path, nil); err != nil {
		t.Fatalf("per ruling, integrity check should pass when write version number is corrupt: %v", err)
	}
}

// TestDBCheckUnreadableFileNotCorrupt checks that an unreadable database file returns an ordinary error rather than a corruption error.
func TestDBCheckUnreadableFileNotCorrupt(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("skipped when running as root: root is not limited by file permissions")
	}
	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("remove read permission from database file: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(path, 0o600)
	})

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("check succeeded on unreadable database")
	}
	dbCheckTestAssertOrdinaryPermissionError(t, err, path)
}

// TestDBCheckPermissionErrors checks that unreadable sidecars and an unwritable data directory return ordinary permission errors naming the failing path.
func TestDBCheckPermissionErrors(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("skipped when running as root: root is not limited by file permissions")
	}

	t.Run("unreadable WAL", func(t *testing.T) {
		t.Parallel()
		path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
			if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
				t.Fatalf("create notes table: %v", err)
			}
			if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
				t.Fatalf("insert notes: %v", err)
			}
		})
		walPath := path + "-wal"
		if err := os.Chmod(walPath, 0o000); err != nil {
			t.Fatalf("remove read permission from WAL: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(walPath, 0o600)
		})
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("checkDatabase succeeded when WAL is unreadable")
		}
		dbCheckTestAssertOrdinaryPermissionError(t, err, walPath)
	})

	t.Run("unwritable directory with clean database", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "state.db")
		dbCheckTestCreateDB(t, path, false, nil, 5)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("make data directory unwritable: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(dir, 0o700)
		})
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("checkDatabase succeeded when data directory is unwritable")
		}
		dbCheckTestAssertOrdinaryPermissionError(t, err, dir)
	})

	t.Run("unwritable directory with WAL", func(t *testing.T) {
		t.Parallel()
		path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
			if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
				t.Fatalf("create notes table: %v", err)
			}
			if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
				t.Fatalf("insert notes: %v", err)
			}
		})
		dir := filepath.Dir(path)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("make data directory unwritable: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(dir, 0o700)
		})
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("checkDatabase succeeded when data directory is unwritable and WAL exists")
		}
		dbCheckTestAssertOrdinaryPermissionError(t, err, dir)
	})
}

func dbCheckTestAssertOrdinaryPermissionError(t *testing.T, err error, wantPath string) {
	t.Helper()
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("permission error was reported as database corruption: %v", err)
	}
	text := err.Error()
	if !strings.Contains(text, wantPath) {
		t.Errorf("error %q does not contain the actually failing path %q", text, wantPath)
	}
	lower := strings.ToLower(text)
	if !errors.Is(err, fs.ErrPermission) && !strings.Contains(lower, "permission denied") {
		t.Errorf("error %q neither satisfies errors.Is(fs.ErrPermission) nor contains permission denied", text)
	}
	if strings.Contains(lower, "out of memory") {
		t.Errorf("error contains out of memory: %q", text)
	}
}

// TestDBCheckCanceledContext checks that a canceled context makes the check return its cancellation error rather than a corruption error.
func TestDBCheckCanceledContext(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := checkDatabase(ctx, path, nil)
	if err == nil {
		t.Fatalf("checkDatabase succeeded when ctx was already canceled")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("checkDatabase error = %v, want context.Canceled", err)
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("ctx cancellation was reported as database corruption: %v", err)
	}
}

func dbCheckTestCopyUncheckpointed(t *testing.T, setup func(handle *gorm.DB)) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "state.db")
	handle, pool := dbCheckTestOpenUncheckpointed(t, src)
	setup(handle)
	info, err := os.Stat(src + "-wal")
	if err != nil {
		t.Fatalf("source database left no WAL: %v", err)
	}
	if info.Size() == 0 {
		t.Fatalf("source database WAL is empty")
	}
	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, pool)
	return dst
}

func dbCheckTestOpenDSN(t *testing.T, dsn string) (*gorm.DB, *sql.DB) {
	t.Helper()
	handle, err := gorm.Open(sqlite.Dialector(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	pool, err := handle.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	return handle, pool
}

func dbCheckTestOpenUncheckpointed(t *testing.T, path string) (*gorm.DB, *sql.DB) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	pool.SetMaxOpenConns(1)
	if err := handle.Exec("PRAGMA wal_autocheckpoint=0").Error; err != nil {
		t.Fatalf("disable auto checkpoint: %v", err)
	}
	return handle, pool
}

func dbCheckTestClose(t *testing.T, pool *sql.DB) {
	t.Helper()
	if err := pool.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
}

func dbCheckTestCreateDB(t *testing.T, path string, withRecordTable bool, records []migrationID, notes int) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	defer dbCheckTestClose(t, pool)
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("create notes table: %v", err)
	}
	for i := range notes {
		if err := handle.Exec("INSERT INTO notes (body) VALUES (?)", fmt.Sprintf("note %d", i)).Error; err != nil {
			t.Fatalf("insert notes: %v", err)
		}
	}
	if withRecordTable {
		dbCheckTestInsertRecords(t, handle, records)
	}
}

func dbCheckTestCreateLargeDB(t *testing.T, path string, rows int) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	defer dbCheckTestClose(t, pool)
	if err := handle.Exec("CREATE TABLE big (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("create big table: %v", err)
	}
	for range rows {
		if err := handle.Exec("INSERT INTO big (body) VALUES (?)", strings.Repeat("x", 1000)).Error; err != nil {
			t.Fatalf("insert into big: %v", err)
		}
	}
}

func dbCheckTestInsertRecords(t *testing.T, handle *gorm.DB, records []migrationID) {
	t.Helper()
	err := handle.Exec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`).Error
	if err != nil {
		t.Fatalf("create db_migrations table: %v", err)
	}
	for _, record := range records {
		err := handle.Exec(
			"INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)",
			record.Module, record.File, time.Now().UTC(),
		).Error
		if err != nil {
			t.Fatalf("insert migration record: %v", err)
		}
	}
}

func dbCheckTestCopy(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func dbCheckTestRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func dbCheckTestReadIfExists(t *testing.T, path string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data, true
}
