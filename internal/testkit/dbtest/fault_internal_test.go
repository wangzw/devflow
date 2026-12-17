package dbtest

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
)

type limitTB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	messages []string
}

func (l *limitTB) record(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = true
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
}

func (l *limitTB) Error(args ...any) {
	l.record("%s", fmt.Sprint(args...))
}

func (l *limitTB) Errorf(format string, args ...any) {
	l.record(format, args...)
}

func (l *limitTB) Fail() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = true
}

func (l *limitTB) FailNow() {
	l.Fail()
	runtime.Goexit()
}

func (l *limitTB) Fatal(args ...any) {
	l.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (l *limitTB) Fatalf(format string, args ...any) {
	l.record(format, args...)
	runtime.Goexit()
}

func (l *limitTB) output() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.messages, "\n")
}

func openLimitDB(t *testing.T, fault *WriteFault) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Dialector(dbtx.DSN(filepath.Join(t.TempDir(), "limit.db"))), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	plugin := fault.Plugin()
	if err = db.Use(plugin.Plugin); err != nil {
		t.Fatalf("install write fault plugin: %v", err)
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
	return db
}

// TestFailEachWriteStopsAtLimit checks that FailEachWrite stops at its write
// limit when do executes more write statements on each call and reports both
// the tried count and the growing write count.
func TestFailEachWriteStopsAtLimit(t *testing.T) {
	t.Parallel()
	fault := NewWriteFault()
	db := openLimitDB(t, fault)
	const limit = 10
	calls := 0
	do := func() error {
		calls++
		return dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
			for i := 0; i < calls; i++ {
				if err := tx.Exec("UPDATE items SET n = n WHERE id = ?", i).Error; err != nil {
					return err
				}
			}
			return nil
		})
	}

	capture := &limitTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				capture.Errorf("panic: %v", recovered)
			}
		}()
		failEachWrite(capture, db, fault, do, limit)
	}()
	<-done

	if !capture.failed {
		t.Fatal("FailEachWrite did not fail at its write limit")
	}
	if calls != limit {
		t.Fatalf("do calls = %d, want %d", calls, limit)
	}
	output := capture.output()
	if !strings.Contains(output, fmt.Sprintf("trying %d writes", limit)) {
		t.Fatalf("failure messages %q do not mention the tried count %d", output, limit)
	}
	if !strings.Contains(output, "more write statements") {
		t.Fatalf("failure messages %q do not mention growing write statements", output)
	}
}
