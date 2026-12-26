package dbtest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
)

type warningRecorder struct {
	mu       sync.Mutex
	warnings []string
}

func (r *warningRecorder) LogMode(logger.LogLevel) logger.Interface { return r }

func (r *warningRecorder) Info(context.Context, string, ...any) {}

func (r *warningRecorder) Warn(_ context.Context, msg string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warnings = append(r.warnings, strings.TrimSpace(fmt.Sprintf(msg, args...)))
}

func (r *warningRecorder) Error(context.Context, string, ...any) {}

func (r *warningRecorder) Trace(context.Context, time.Time, func() (string, int64), error) {}

func (r *warningRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.warnings...)
}

func openCallbackDB(t *testing.T) (*gorm.DB, *warningRecorder) {
	t.Helper()
	recorder := &warningRecorder{}
	db, err := gorm.Open(sqlite.Dialector(dbtx.DSN(filepath.Join(t.TempDir(), "callback.db"))), &gorm.Config{
		Logger: recorder,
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
	if err := db.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, n INTEGER)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	return db, recorder
}

func countCalls(calls *atomic.Int32) func(*gorm.DB) {
	return func(*gorm.DB) { calls.Add(1) }
}

func queryItems(t *testing.T, db *gorm.DB) {
	t.Helper()
	var n int64
	if err := db.Table("items").Count(&n).Error; err != nil {
		t.Fatalf("query items: %v", err)
	}
}

func createItem(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Table("items").Create(map[string]any{"n": 1}).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
}

func assertNoWarnings(t *testing.T, recorder *warningRecorder) {
	t.Helper()
	if warnings := recorder.recorded(); len(warnings) > 0 {
		t.Fatalf("gorm logged %d warnings:\n%s", len(warnings), strings.Join(warnings, "\n"))
	}
}

// TestTemporaryCallbackStopsAfterCleanup checks that a temporary callback runs
// while its test runs and no longer runs on the same handle after the test
// cleans up.
func TestTemporaryCallbackStopsAfterCleanup(t *testing.T) {
	t.Parallel()
	db, _ := openCallbackDB(t)
	var calls atomic.Int32
	t.Run("registered", func(t *testing.T) {
		TemporaryCallback(t, db.Callback().Query().Before("gorm:query"), "dbtest-count-queries", countCalls(&calls))
		queryItems(t, db)
		if got := calls.Load(); got != 1 {
			t.Fatalf("callback calls while registered = %d, want 1", got)
		}
	})
	queryItems(t, db)
	if got := calls.Load(); got != 1 {
		t.Fatalf("callback calls after cleanup = %d, want 1", got)
	}
}

// TestTemporaryCallbackOffStopsBeforeCleanup checks that off makes a temporary
// callback inert before its test cleans up and that calling off again is
// harmless.
func TestTemporaryCallbackOffStopsBeforeCleanup(t *testing.T) {
	t.Parallel()
	db, recorder := openCallbackDB(t)
	var calls atomic.Int32
	off := TemporaryCallback(t, db.Callback().Query().Before("gorm:query"), "dbtest-off-early", countCalls(&calls))
	queryItems(t, db)
	if got := calls.Load(); got != 1 {
		t.Fatalf("callback calls before off = %d, want 1", got)
	}
	off()
	queryItems(t, db)
	off()
	queryItems(t, db)
	if got := calls.Load(); got != 1 {
		t.Fatalf("callback calls after off = %d, want 1", got)
	}
	assertNoWarnings(t, recorder)
}

// TestTemporaryCallbackCleanupLogsNoWarning checks that registering,
// triggering and cleaning up a temporary callback logs no gorm warning.
func TestTemporaryCallbackCleanupLogsNoWarning(t *testing.T) {
	t.Parallel()
	db, recorder := openCallbackDB(t)
	var calls atomic.Int32
	t.Run("registered", func(t *testing.T) {
		TemporaryCallback(t, db.Callback().Query().Before("gorm:query"), "dbtest-quiet-cleanup", countCalls(&calls))
		queryItems(t, db)
	})
	if got := calls.Load(); got != 1 {
		t.Fatalf("callback calls = %d, want 1", got)
	}
	assertNoWarnings(t, recorder)
}

// TestTemporaryCallbackSameName checks that temporary callbacks registered
// under one name, in sequential subtests, twice in one subtest and on two
// processors, log no duplicate warning and run independently.
func TestTemporaryCallbackSameName(t *testing.T) {
	t.Parallel()
	db, recorder := openCallbackDB(t)
	const name = "dbtest-same-name"
	var first, before, after, created atomic.Int32
	t.Run("first", func(t *testing.T) {
		TemporaryCallback(t, db.Callback().Query().Before("gorm:query"), name, countCalls(&first))
		queryItems(t, db)
	})
	t.Run("second", func(t *testing.T) {
		TemporaryCallback(t, db.Callback().Query().Before("gorm:query"), name, countCalls(&before))
		TemporaryCallback(t, db.Callback().Query().After("gorm:query"), name, countCalls(&after))
		TemporaryCallback(t, db.Callback().Create().Before("gorm:create"), name, countCalls(&created))
		queryItems(t, db)
		createItem(t, db)
	})
	for _, c := range []struct {
		label string
		calls *atomic.Int32
	}{
		{"first query callback", &first},
		{"second query callback before gorm:query", &before},
		{"second query callback after gorm:query", &after},
		{"create callback", &created},
	} {
		if got := c.calls.Load(); got != 1 {
			t.Errorf("%s calls = %d, want 1", c.label, got)
		}
	}
	assertNoWarnings(t, recorder)
}

type failingRegistrar struct{ err error }

func (r failingRegistrar) Register(string, func(*gorm.DB)) error { return r.err }

// TestTemporaryCallbackRegisterError checks that TemporaryCallback fails the
// test when registration fails.
func TestTemporaryCallbackRegisterError(t *testing.T) {
	t.Parallel()
	registerErr := errors.New("injected register failure")
	capture := &limitTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		TemporaryCallback(capture, failingRegistrar{err: registerErr}, "dbtest-register-error", func(*gorm.DB) {})
	}()
	<-done
	if !capture.failed {
		t.Fatal("TemporaryCallback did not fail the test when registration failed")
	}
	if output := capture.output(); !strings.Contains(output, registerErr.Error()) {
		t.Fatalf("failure messages %q do not mention the registration error %q", output, registerErr)
	}
}
