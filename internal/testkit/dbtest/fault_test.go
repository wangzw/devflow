package dbtest_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type faultItem struct {
	ID   int64 `gorm:"primaryKey"`
	Name string
	Qty  int
}

func (faultItem) TableName() string {
	return "items"
}

func faultOpenAt(t *testing.T, f *dbtest.WriteFault, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	if f != nil {
		plugin := f.Plugin()
		if plugin.Plugin == nil {
			t.Fatal("WriteFault.Plugin returned a nil gorm.Plugin")
		}
		if err = db.Use(plugin.Plugin); err != nil {
			t.Fatalf("install write fault plugin: %v", err)
		}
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
	return db
}

func faultOpenDB(t *testing.T, f *dbtest.WriteFault) *gorm.DB {
	t.Helper()
	return faultOpenAt(t, f, filepath.Join(t.TempDir(), "fault.db"))
}

func faultCreateSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, qty INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, item_id INTEGER NOT NULL, body TEXT NOT NULL)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
}

func faultCount(t *testing.T, db *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := db.Raw("SELECT COUNT(*) FROM " + table).Scan(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

type faultCaptureTB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	messages []string
	cleanups []func()
}

func (c *faultCaptureTB) record(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
	c.messages = append(c.messages, fmt.Sprintf(format, args...))
}

func (c *faultCaptureTB) Error(args ...any) {
	c.record("%s", fmt.Sprint(args...))
}

func (c *faultCaptureTB) Errorf(format string, args ...any) {
	c.record(format, args...)
}

func (c *faultCaptureTB) Fail() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
}

func (c *faultCaptureTB) FailNow() {
	c.mu.Lock()
	c.failed = true
	c.mu.Unlock()
	runtime.Goexit()
}

func (c *faultCaptureTB) Fatal(args ...any) {
	c.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (c *faultCaptureTB) Fatalf(format string, args ...any) {
	c.record(format, args...)
	runtime.Goexit()
}

func (c *faultCaptureTB) Failed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}

func (c *faultCaptureTB) Cleanup(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleanups = append(c.cleanups, f)
}

func runFaultCaptured(t *testing.T, fn func(testing.TB)) *faultCaptureTB {
	t.Helper()
	capture := &faultCaptureTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				capture.record("panic: %v", recovered)
			}
		}()
		fn(capture)
	}()
	<-done
	capture.mu.Lock()
	cleanups := append([]func(){}, capture.cleanups...)
	capture.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
	return capture
}

// TestWriteFaultArmAndFired checks that Arm fails exactly the selected write
// once, Fired reports it, and disarming or rearming resets the fault.
func TestWriteFaultArmAndFired(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	if f.Fired() {
		t.Fatal("Fired() is true before any Arm")
	}

	if err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "plain", 1).Error; err != nil {
		t.Fatalf("write without Arm: %v", err)
	}
	if f.Fired() {
		t.Fatal("Fired() is true without Arm")
	}
	if got := faultCount(t, db, "items"); got != 1 {
		t.Fatalf("items count = %d, want 1", got)
	}

	f.Arm(1)
	err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "fault", 2).Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("first armed write: err = %v, want ErrInjected", err)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after injected failure")
	}
	if got := faultCount(t, db, "items"); got != 1 {
		t.Fatalf("failed write changed items count to %d, want 1", got)
	}
	if err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "retry", 3).Error; err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after retry")
	}
	if got := faultCount(t, db, "items"); got != 2 {
		t.Fatalf("items count after retry = %d, want 2", got)
	}

	f.Arm(0)
	if f.Fired() {
		t.Fatal("Arm(0) did not reset Fired()")
	}
	if err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "disarmed", 4).Error; err != nil {
		t.Fatalf("write after Arm(0): %v", err)
	}
	if f.Fired() {
		t.Fatal("Fired() is true after Arm(0) write")
	}

	f.Arm(2)
	if err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "second-first", 5).Error; err != nil {
		t.Fatalf("write before nth: %v", err)
	}
	if f.Fired() {
		t.Fatal("Fired() is true before nth write")
	}
	err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "second-target", 6).Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("second armed write: err = %v, want ErrInjected", err)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after nth write")
	}
	if got := faultCount(t, db, "items"); got != 4 {
		t.Fatalf("items count after second failure = %d, want 4", got)
	}

	f.Arm(1)
	f.Arm(2)
	if err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "rearm-first", 7).Error; err != nil {
		t.Fatalf("write after rearm: %v", err)
	}
	if f.Fired() {
		t.Fatal("rearm fired early")
	}
	err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "rearm-second", 8).Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("second write after rearm: err = %v, want ErrInjected", err)
	}

	f.Arm(5)
	if err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "short-1", 9).Error; err != nil {
		t.Fatalf("first write of short arm: %v", err)
	}
	if err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "short-2", 10).Error; err != nil {
		t.Fatalf("second write of short arm: %v", err)
	}
	if f.Fired() {
		t.Fatal("Fired() is true when fewer writes than armed occurred")
	}
}

// TestWriteFaultCountsEveryWriteStatementKind checks that every supported
// write statement kind fails and leaves the database unchanged, and retries
// cleanly.
func TestWriteFaultCountsEveryWriteStatementKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(db *gorm.DB) error
	}{
		{
			name: "gorm create",
			run: func(db *gorm.DB) error {
				return db.Create(&faultItem{Name: "gorm-create", Qty: 2}).Error
			},
		},
		{
			name: "gorm update",
			run: func(db *gorm.DB) error {
				return db.Model(&faultItem{}).Where("id = ?", 1).Update("qty", 2).Error
			},
		},
		{
			name: "gorm delete",
			run: func(db *gorm.DB) error {
				return db.Where("id = ?", 1).Delete(&faultItem{}).Error
			},
		},
		{
			name: "exec insert",
			run: func(db *gorm.DB) error {
				return db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "exec-insert", 3).Error
			},
		},
		{
			name: "exec update",
			run: func(db *gorm.DB) error {
				return db.Exec("UPDATE items SET qty = qty + 1 WHERE id = ?", 1).Error
			},
		},
		{
			name: "exec delete",
			run: func(db *gorm.DB) error {
				return db.Exec("DELETE FROM items WHERE id = ?", 1).Error
			},
		},
		{
			name: "exec replace",
			run: func(db *gorm.DB) error {
				return db.Exec("REPLACE INTO items(id, name, qty) VALUES (?, ?, ?)", 1, "replaced", 4).Error
			},
		},
		{
			name: "exec with insert",
			run: func(db *gorm.DB) error {
				return db.Exec("WITH source(name, qty) AS (SELECT ?, ?) INSERT INTO items(name, qty) SELECT name, qty FROM source", "with-insert", 5).Error
			},
		},
		{
			name: "exec with update",
			run: func(db *gorm.DB) error {
				return db.Exec("WITH target(id) AS (SELECT ?) UPDATE items SET qty = qty + 2 WHERE id IN (SELECT id FROM target)", 1).Error
			},
		},
		{
			name: "exec with delete",
			run: func(db *gorm.DB) error {
				return db.Exec("WITH target(id) AS (SELECT ?) DELETE FROM items WHERE id IN (SELECT id FROM target)", 1).Error
			},
		},
		{
			name: "exec with replace",
			run: func(db *gorm.DB) error {
				return db.Exec("WITH target(id) AS (SELECT ?) REPLACE INTO items(id, name, qty) SELECT id, ?, ? FROM target", 1, "with-replace", 6).Error
			},
		},
		{
			name: "raw scan insert returning",
			run: func(db *gorm.DB) error {
				var id int64
				return db.Raw("INSERT INTO items(name, qty) VALUES (?, ?) RETURNING id", "returning", 7).Scan(&id).Error
			},
		},
		{
			name: "raw scan with insert returning",
			run: func(db *gorm.DB) error {
				var id int64
				return db.Raw("WITH source(name, qty) AS (SELECT ?, ?) INSERT INTO items(name, qty) SELECT name, qty FROM source RETURNING id", "with-returning", 8).Scan(&id).Error
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := dbtest.NewWriteFault()
			db := faultOpenDB(t, f)
			faultCreateSchema(t, db)
			if err := db.Exec("INSERT INTO items(id, name, qty) VALUES (?, ?, ?)", 1, "seed", 1).Error; err != nil {
				t.Fatalf("seed: %v", err)
			}
			before := dbtest.Dump(t, db)

			f.Arm(1)
			err := tc.run(db)
			if !errors.Is(err, dbtest.ErrInjected) {
				t.Fatalf("armed statement: err = %v, want ErrInjected", err)
			}
			if !f.Fired() {
				t.Fatal("Fired() is false after armed statement")
			}
			if after := dbtest.Dump(t, db); after != before {
				t.Fatalf("failed statement changed database:\nbefore:\n%s\nafter:\n%s", before, after)
			}

			if err := tc.run(db); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if after := dbtest.Dump(t, db); after == before {
				t.Fatalf("retry did not change database:\n%s", after)
			}
		})
	}
}

// TestWriteFaultIgnoresNonWriteStatements checks that queries, PRAGMA,
// savepoints, DDL and WITH SELECT do not consume the armed write.
func TestWriteFaultIgnoresNonWriteStatements(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	if err := db.Exec("INSERT INTO items(id, name, qty) VALUES (?, ?, ?)", 1, "seed", 1).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	cases := []struct {
		name string
		run  func() error
	}{
		{
			name: "gorm find",
			run: func() error {
				var items []faultItem
				return db.Find(&items).Error
			},
		},
		{
			name: "gorm count",
			run: func() error {
				var count int64
				return db.Model(&faultItem{}).Count(&count).Error
			},
		},
		{
			name: "raw select scan",
			run: func() error {
				var item faultItem
				return db.Raw("SELECT id, name, qty FROM items WHERE id = ?", 1).Scan(&item).Error
			},
		},
		{
			name: "raw with select",
			run: func() error {
				var value int
				return db.Raw("WITH source(value) AS (SELECT ?) SELECT value FROM source", 1).Scan(&value).Error
			},
		},
		{
			name: "exec select",
			run: func() error {
				return db.Exec("SELECT 1").Error
			},
		},
		{
			name: "pragma",
			run: func() error {
				return db.Exec("PRAGMA foreign_keys = ON").Error
			},
		},
		{
			name: "savepoints",
			run: func() error {
				return db.Transaction(func(tx *gorm.DB) error {
					if err := tx.Exec("SAVEPOINT fault_test").Error; err != nil {
						return err
					}
					return tx.Exec("RELEASE SAVEPOINT fault_test").Error
				})
			},
		},
		{
			name: "ddl",
			run: func() error {
				if err := db.Exec("CREATE TABLE ddl_test (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
					return err
				}
				if err := db.Exec("ALTER TABLE ddl_test ADD COLUMN note TEXT").Error; err != nil {
					return err
				}
				return db.Exec("DROP TABLE ddl_test").Error
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			f.Arm(1)
			if err := tc.run(); err != nil {
				t.Fatalf("non-write statement failed: %v", err)
			}
			if f.Fired() {
				t.Fatal("non-write statement fired the fault")
			}
			err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "trigger-"+tc.name, 2).Error
			if !errors.Is(err, dbtest.ErrInjected) {
				t.Fatalf("write after non-write: err = %v, want ErrInjected", err)
			}
			if !f.Fired() {
				t.Fatal("Fired() is false after trigger write")
			}
		})
	}
}

// TestWriteFaultRollsBackTransactionAndRetrySucceeds checks that failing the
// nth statement rolls back the whole transaction and an immediate retry
// succeeds.
func TestWriteFaultRollsBackTransactionAndRetrySucceeds(t *testing.T) {
	t.Parallel()
	for _, failAt := range []int{1, 2, 3} {
		failAt := failAt
		t.Run(fmt.Sprintf("statement %d", failAt), func(t *testing.T) {
			t.Parallel()
			f := dbtest.NewWriteFault()
			db := faultOpenDB(t, f)
			faultCreateSchema(t, db)
			before := dbtest.Dump(t, db)
			writeFn := func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "first", 1).Error; err != nil {
					return err
				}
				if err := tx.Exec("INSERT INTO notes(item_id, body) VALUES (?, ?)", 1, "second").Error; err != nil {
					return err
				}
				return tx.Exec("UPDATE items SET qty = qty + 1 WHERE name = ?", "first").Error
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			f.Arm(failAt)
			err := dbtx.Write(ctx, db, writeFn)
			if !errors.Is(err, dbtest.ErrInjected) {
				t.Fatalf("transaction: err = %v, want ErrInjected", err)
			}
			if !f.Fired() {
				t.Fatal("Fired() is false after transaction failure")
			}
			if after := dbtest.Dump(t, db); after != before {
				t.Fatalf("failed transaction changed database:\nbefore:\n%s\nafter:\n%s", before, after)
			}

			if err := dbtx.Write(ctx, db, writeFn); err != nil {
				t.Fatalf("retry transaction: %v", err)
			}
			if got := faultCount(t, db, "items"); got != 1 {
				t.Fatalf("items count = %d, want 1", got)
			}
			if got := faultCount(t, db, "notes"); got != 1 {
				t.Fatalf("notes count = %d, want 1", got)
			}
			var qty int
			if err := db.Raw("SELECT qty FROM items WHERE name = ?", "first").Scan(&qty).Error; err != nil {
				t.Fatalf("read qty: %v", err)
			}
			if qty != 2 {
				t.Fatalf("qty = %d, want 2", qty)
			}
			if after := dbtest.Dump(t, db); after == before {
				t.Fatalf("successful retry did not change database:\n%s", after)
			}
		})
	}
}

// TestWriteFaultCountsConcurrentWrites checks that concurrent writes through
// the plugin share one count and one write fails once.
func TestWriteFaultCountsConcurrentWrites(t *testing.T) {
	t.Parallel()
	const writers = 8
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(writers)
	sqlDB.SetMaxIdleConns(writers)

	f.Arm(writers)
	start := make(chan struct{})
	results := make(chan error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results <- db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", fmt.Sprintf("writer-%d", i), i).Error
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	injected := 0
	for err := range results {
		switch {
		case err == nil:
		case errors.Is(err, dbtest.ErrInjected):
			injected++
		default:
			t.Errorf("unexpected write error: %v", err)
		}
	}
	if injected != 1 {
		t.Fatalf("injected failures = %d, want 1", injected)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after concurrent failure")
	}
	if got := faultCount(t, db, "items"); got != writers-1 {
		t.Fatalf("items count = %d, want %d", got, writers-1)
	}
}

// TestWriteFaultCountsAcrossHandles checks that the fault count is shared by
// every GORM handle where the same WriteFault plugin is installed.
func TestWriteFaultCountsAcrossHandles(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	path := filepath.Join(t.TempDir(), "shared.db")
	db1 := faultOpenAt(t, f, path)
	db2 := faultOpenAt(t, f, path)
	faultCreateSchema(t, db1)

	f.Arm(2)
	if err := db1.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "one", 1).Error; err != nil {
		t.Fatalf("first write: %v", err)
	}
	if f.Fired() {
		t.Fatal("first handle fired early")
	}
	err := db2.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "two", 2).Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("second handle write: err = %v, want ErrInjected", err)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after second handle write")
	}
	if got := faultCount(t, db1, "items"); got != 1 {
		t.Fatalf("items count = %d, want 1", got)
	}
}

// TestFailEachWritePassesOnSingleTransactionFunction checks that a function
// writing several tables in one transaction passes the per-write check,
// including when it maps failures to a non-ErrInjected error.
func TestFailEachWritePassesOnSingleTransactionFunction(t *testing.T) {
	t.Parallel()
	for _, mapped := range []bool{false, true} {
		mapped := mapped
		name := "direct error"
		if mapped {
			name = "mapped error"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := dbtest.NewWriteFault()
			db := faultOpenDB(t, f)
			faultCreateSchema(t, db)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			writeAll := func() error {
				return dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					if err := tx.Create(&faultItem{Name: "one", Qty: 1}).Error; err != nil {
						return err
					}
					if err := tx.Exec("INSERT INTO notes(item_id, body) VALUES (?, ?)", 1, "n1").Error; err != nil {
						return err
					}
					if err := tx.Exec("UPDATE items SET qty = qty + 1 WHERE name = ?", "one").Error; err != nil {
						return err
					}
					return tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "two", 2).Error
				})
			}
			do := writeAll
			if mapped {
				do = func() error {
					if err := writeAll(); err != nil {
						return errors.New("mapped operation failure")
					}
					return nil
				}
			}
			dbtest.FailEachWrite(t, db, f, do)

			if got := faultCount(t, db, "items"); got != 2 {
				t.Fatalf("items count = %d, want 2", got)
			}
			if got := faultCount(t, db, "notes"); got != 1 {
				t.Fatalf("notes count = %d, want 1", got)
			}
			var qty int
			if err := db.Raw("SELECT qty FROM items WHERE name = ?", "one").Scan(&qty).Error; err != nil {
				t.Fatalf("read qty: %v", err)
			}
			if qty != 2 {
				t.Fatalf("qty = %d, want 2", qty)
			}
		})
	}
}

// TestFailEachWriteFails checks that functions splitting writes across
// transactions, swallowing errors, performing no write, or failing the final
// run fail the wrapped test.
func TestFailEachWriteFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
		do   func(ctx context.Context, db *gorm.DB) error
	}{
		{
			name: "two transactions",
			want: "database changed",
			do: func(ctx context.Context, db *gorm.DB) error {
				if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					return tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "first", 1).Error
				}); err != nil {
					return err
				}
				return dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					return tx.Exec("INSERT INTO notes(item_id, body) VALUES (?, ?)", 1, "second").Error
				})
			},
		},
		{
			name: "swallowed error",
			want: "returned nil",
			do: func(ctx context.Context, db *gorm.DB) error {
				_ = dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					return tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "ignored", 1).Error
				})
				return nil
			},
		},
		{
			name: "no write",
			want: "no write statement",
			do: func(ctx context.Context, db *gorm.DB) error {
				var count int64
				return db.Model(&faultItem{}).Count(&count).Error
			},
		},
		{
			name: "final retry fails",
			want: "returned error after",
			do: func(ctx context.Context, db *gorm.DB) error {
				if err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
					return tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "retry", 1).Error
				}); err != nil {
					return err
				}
				return errors.New("operation failed after write")
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := dbtest.NewWriteFault()
			db := faultOpenDB(t, f)
			faultCreateSchema(t, db)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			capture := runFaultCaptured(t, func(tb testing.TB) {
				dbtest.FailEachWrite(tb, db, f, func() error { return tc.do(ctx, db) })
			})
			if !capture.Failed() {
				t.Fatalf("FailEachWrite did not fail the wrapped test")
			}
			if messages := strings.Join(capture.messages, "\n"); !strings.Contains(messages, tc.want) {
				t.Fatalf("failure messages %q do not contain %q", messages, tc.want)
			}
		})
	}
}
