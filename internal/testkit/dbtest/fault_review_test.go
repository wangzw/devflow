package dbtest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestFailEachWriteChecksFinalRunWriteCount checks that a run where the fault
// did not fire is rejected unless it executed exactly the expected number of
// write statements.
func TestFailEachWriteChecksFinalRunWriteCount(t *testing.T) {
	t.Parallel()

	t.Run("memory state completed before first failure", func(t *testing.T) {
		t.Parallel()
		f := dbtest.NewWriteFault()
		db := faultOpenDB(t, f)
		faultCreateSchema(t, db)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		completed := false
		do := func() error {
			if completed {
				return nil
			}
			completed = true
			return dbtx.Write(ctx, db, func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "one", 1).Error; err != nil {
					return err
				}
				return tx.Exec("INSERT INTO notes(item_id, body) VALUES (?, ?)", 1, "two").Error
			})
		}

		capture := runFaultCaptured(t, func(tb testing.TB) {
			dbtest.FailEachWrite(tb, db, f, do)
		})
		if !capture.Failed() {
			t.Fatal("FailEachWrite accepted a retry that completed without writing")
		}
		messages := strings.Join(capture.messages, "\n")
		if !strings.Contains(messages, "expected 1, got 0") {
			t.Fatalf("failure messages %q do not state expected 1 and got 0", messages)
		}
	})

	t.Run("partial retry", func(t *testing.T) {
		t.Parallel()
		f := dbtest.NewWriteFault()
		db := faultOpenDB(t, f)
		faultCreateSchema(t, db)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		calls := 0
		do := func() error {
			calls++
			writes := 1
			switch calls {
			case 1:
				writes = 3
			case 2:
				writes = 2
			}
			return dbtx.Write(ctx, db, func(tx *gorm.DB) error {
				for i := 0; i < writes; i++ {
					if err := tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", fmt.Sprintf("w-%d", i), i).Error; err != nil {
						return err
					}
				}
				return nil
			})
		}

		capture := runFaultCaptured(t, func(tb testing.TB) {
			dbtest.FailEachWrite(tb, db, f, do)
		})
		if !capture.Failed() {
			t.Fatal("FailEachWrite accepted a final retry that wrote only part of the expected statements")
		}
		messages := strings.Join(capture.messages, "\n")
		if !strings.Contains(messages, "expected 2, got 1") {
			t.Fatalf("failure messages %q do not state expected 2 and got 1", messages)
		}
	})
}

// TestFailEachWriteReportsFinalRunError checks that when the final run
// executes the wrong number of writes and do returns an error, the failure
// message includes both the count and the error.
func TestFailEachWriteReportsFinalRunError(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	retryErr := errors.New("retry failed before writing")
	calls := 0
	do := func() error {
		calls++
		if calls == 1 {
			return dbtx.Write(ctx, db, func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "one", 1).Error; err != nil {
					return err
				}
				return tx.Exec("INSERT INTO notes(item_id, body) VALUES (?, ?)", 1, "two").Error
			})
		}
		return retryErr
	}

	capture := runFaultCaptured(t, func(tb testing.TB) {
		dbtest.FailEachWrite(tb, db, f, do)
	})
	if !capture.Failed() {
		t.Fatal("FailEachWrite accepted a final run that wrote nothing and returned an error")
	}
	messages := strings.Join(capture.messages, "\n")
	if !strings.Contains(messages, "expected 1, got 0") {
		t.Fatalf("failure messages %q do not state expected 1 and got 0", messages)
	}
	if !strings.Contains(messages, retryErr.Error()) {
		t.Fatalf("failure messages %q do not include the error returned by do", messages)
	}
}

// TestWriteFaultIgnoresGORMStatementsWithoutSQL checks that GORM update,
// delete and no-op update calls that emit no SQL do not consume the armed
// write.
func TestWriteFaultIgnoresGORMStatementsWithoutSQL(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	if err := db.Exec("INSERT INTO items(id, name, qty) VALUES (?, ?, ?)", 1, "seed", 1).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	noops := []struct {
		name string
		run  func() error
	}{
		{
			name: "empty map updates",
			run: func() error {
				return db.Model(&faultItem{}).Where("id = ?", 1).Updates(map[string]any{}).Error
			},
		},
		{
			name: "zero struct updates",
			run: func() error {
				return db.Model(&faultItem{}).Where("id = ?", 1).Updates(faultItem{}).Error
			},
		},
	}
	for _, tc := range noops {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			f.Arm(1)
			if err := tc.run(); err != nil {
				t.Fatalf("no-op update returned error: %v", err)
			}
			if f.Fired() {
				t.Fatal("no-op update fired the write fault")
			}
		})
	}

	f.Arm(1)
	err := db.Model(&faultItem{}).Update("qty", 5).Error
	if err == nil {
		t.Fatal("conditionless update returned nil")
	}
	if !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Fatalf("conditionless update error = %v, want gorm.ErrMissingWhereClause", err)
	}
	if f.Fired() {
		t.Fatal("conditionless update fired the write fault")
	}

	f.Arm(1)
	err = db.Delete(&faultItem{}).Error
	if err == nil {
		t.Fatal("conditionless delete returned nil")
	}
	if !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Fatalf("conditionless delete error = %v, want gorm.ErrMissingWhereClause", err)
	}
	if f.Fired() {
		t.Fatal("conditionless delete fired the write fault")
	}

	var qty int
	if err := db.Raw("SELECT qty FROM items WHERE id = ?", 1).Scan(&qty).Error; err != nil {
		t.Fatalf("read qty: %v", err)
	}
	if qty != 1 {
		t.Fatalf("qty = %d, want 1", qty)
	}
}

// TestFailEachWriteFailsOnNoopGORMUpdates checks that a do performing only
// GORM updates without SQL fails the per-write check.
func TestFailEachWriteFailsOnNoopGORMUpdates(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	if err := db.Exec("INSERT INTO items(id, name, qty) VALUES (?, ?, ?)", 1, "seed", 1).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	capture := runFaultCaptured(t, func(tb testing.TB) {
		dbtest.FailEachWrite(tb, db, f, func() error {
			if err := db.Model(&faultItem{}).Where("id = ?", 1).Updates(map[string]any{}).Error; err != nil {
				return err
			}
			return db.Model(&faultItem{}).Where("id = ?", 1).Updates(faultItem{}).Error
		})
	})
	if !capture.Failed() {
		t.Fatal("FailEachWrite accepted updates that emitted no SQL")
	}
	if messages := strings.Join(capture.messages, "\n"); !strings.Contains(messages, "no write statement") {
		t.Fatalf("failure messages %q do not report no write statement", messages)
	}
}

// TestWriteFaultMultiStatementSQL checks that armed multi-statement SQL
// containing writes is rejected with a clear error, while a trailing
// semicolon, a leading empty statement and trigger definitions are handled.
func TestWriteFaultMultiStatementSQL(t *testing.T) {
	t.Parallel()

	multi := []struct {
		name string
		exec func(db *gorm.DB) error
	}{
		{
			name: "two inserts",
			exec: func(db *gorm.DB) error {
				return db.Exec("INSERT INTO items(name, qty) VALUES (?, ?); INSERT INTO items(name, qty) VALUES (?, ?)", "a", 1, "b", 2).Error
			},
		},
		{
			name: "select then insert",
			exec: func(db *gorm.DB) error {
				return db.Exec("SELECT 1; INSERT INTO items(name, qty) VALUES (?, ?)", "c", 3).Error
			},
		},
		{
			name: "raw scan two inserts",
			exec: func(db *gorm.DB) error {
				var id int64
				return db.Raw("INSERT INTO items(name, qty) VALUES (?, ?); INSERT INTO items(name, qty) VALUES (?, ?) RETURNING id", "d", 4, "e", 5).Scan(&id).Error
			},
		},
		{
			name: "raw row two inserts",
			exec: func(db *gorm.DB) error {
				var id int64
				return db.Raw("INSERT INTO items(name, qty) VALUES (?, ?); INSERT INTO items(name, qty) VALUES (?, ?) RETURNING id", "f", 6, "g", 7).Row().Scan(&id)
			},
		},
	}
	for _, tc := range multi {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := dbtest.NewWriteFault()
			db := faultOpenDB(t, f)
			faultCreateSchema(t, db)
			before := dbtest.Dump(t, db)

			f.Arm(1)
			err := tc.exec(db)
			if err == nil {
				t.Fatal("armed multi-statement SQL returned nil")
			}
			if !strings.Contains(err.Error(), "multi-statement") {
				t.Fatalf("armed multi-statement SQL error = %v, want a multi-statement error", err)
			}
			if f.Fired() {
				t.Fatal("Fired() is true for a rejected multi-statement SQL")
			}
			if after := dbtest.Dump(t, db); after != before {
				t.Fatalf("rejected multi-statement SQL changed database:\nbefore:\n%s\nafter:\n%s", before, after)
			}

			f.Arm(0)
			if err := tc.exec(db); err != nil {
				t.Fatalf("unarmed multi-statement SQL: %v", err)
			}
			if after := dbtest.Dump(t, db); after == before {
				t.Fatalf("unarmed multi-statement SQL did not change database:\n%s", after)
			}
		})
	}

	t.Run("leading semicolon counts one", func(t *testing.T) {
		t.Parallel()
		f := dbtest.NewWriteFault()
		db := faultOpenDB(t, f)
		faultCreateSchema(t, db)
		before := dbtest.Dump(t, db)

		f.Arm(1)
		err := db.Exec("; INSERT INTO items(name, qty) VALUES (?, ?)", "lead", 1).Error
		if !errors.Is(err, dbtest.ErrInjected) {
			t.Fatalf("leading semicolon insert: err = %v, want ErrInjected", err)
		}
		if !f.Fired() {
			t.Fatal("Fired() is false after leading semicolon insert")
		}
		if after := dbtest.Dump(t, db); after != before {
			t.Fatalf("failed leading semicolon insert changed database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("trailing semicolon counts one", func(t *testing.T) {
		t.Parallel()
		f := dbtest.NewWriteFault()
		db := faultOpenDB(t, f)
		faultCreateSchema(t, db)
		before := dbtest.Dump(t, db)

		f.Arm(1)
		err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?);", "trail", 1).Error
		if !errors.Is(err, dbtest.ErrInjected) {
			t.Fatalf("trailing semicolon insert: err = %v, want ErrInjected", err)
		}
		if !f.Fired() {
			t.Fatal("Fired() is false after trailing semicolon insert")
		}
		if after := dbtest.Dump(t, db); after != before {
			t.Fatalf("failed trailing semicolon insert changed database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("create trigger is one statement", func(t *testing.T) {
		t.Parallel()
		f := dbtest.NewWriteFault()
		db := faultOpenDB(t, f)
		faultCreateSchema(t, db)

		f.Arm(1)
		err := db.Exec(`CREATE TRIGGER items_after_insert AFTER INSERT ON items
BEGIN
	UPDATE items SET qty = qty + 1 WHERE id = NEW.id;
	INSERT INTO notes(item_id, body) VALUES (NEW.id, 'triggered');
END;`).Error
		if err != nil {
			t.Fatalf("create trigger: %v", err)
		}
		if f.Fired() {
			t.Fatal("create trigger fired the write fault")
		}
		err = db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "trig", 1).Error
		if !errors.Is(err, dbtest.ErrInjected) {
			t.Fatalf("armed insert: err = %v, want ErrInjected", err)
		}
		if !f.Fired() {
			t.Fatal("Fired() is false after armed insert")
		}
		if err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "trig", 1).Error; err != nil {
			t.Fatalf("retry insert: %v", err)
		}
		var qty int
		if err := db.Raw("SELECT qty FROM items WHERE name = ?", "trig").Scan(&qty).Error; err != nil {
			t.Fatalf("read qty: %v", err)
		}
		if qty != 2 {
			t.Fatalf("qty = %d, want 2", qty)
		}
		if got := faultCount(t, db, "notes"); got != 1 {
			t.Fatalf("notes count = %d, want 1", got)
		}
	})
}

// TestFailEachWriteFailsOnMultiStatementExecOutsideTransaction checks that
// two inserts in one Exec without a transaction fail the per-write check.
func TestFailEachWriteFailsOnMultiStatementExecOutsideTransaction(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)

	capture := runFaultCaptured(t, func(tb testing.TB) {
		dbtest.FailEachWrite(tb, db, f, func() error {
			return db.Exec("INSERT INTO items(name, qty) VALUES (?, ?); INSERT INTO items(name, qty) VALUES (?, ?)", "one", 1, "two", 2).Error
		})
	})
	if !capture.Failed() {
		t.Fatal("FailEachWrite accepted two inserts in one Exec outside a transaction")
	}
	if messages := strings.Join(capture.messages, "\n"); !strings.Contains(messages, "multi-statement") {
		t.Fatalf("failure messages %q do not mention multi-statement SQL", messages)
	}
}

// TestFailEachWriteFailsOnSwallowedMultiStatementError checks that when do
// swallows the error returned for multi-statement SQL while the write fault
// is armed, the per-write check fails and reports multi-statement SQL.
func TestFailEachWriteFailsOnSwallowedMultiStatementError(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	capture := runFaultCaptured(t, func(tb testing.TB) {
		dbtest.FailEachWrite(tb, db, f, func() error {
			return dbtx.Write(ctx, db, func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "one", 1).Error; err != nil {
					return err
				}
				_ = tx.Exec("INSERT INTO notes(item_id, body) VALUES (?, ?); INSERT INTO notes(item_id, body) VALUES (?, ?)", 1, "a", 1, "b").Error
				return nil
			})
		})
	})
	if !capture.Failed() {
		t.Fatal("FailEachWrite accepted a do that swallowed a rejected multi-statement error")
	}
	messages := strings.Join(capture.messages, "\n")
	if !strings.Contains(messages, "multi-statement") {
		t.Fatalf("failure messages %q do not mention multi-statement SQL", messages)
	}
}

// TestWriteFaultRowInsertReturning checks that injecting a failure into an
// INSERT RETURNING executed through Row surfaces ErrInjected from Scan
// without panicking and leaves the database unchanged.
func TestWriteFaultRowInsertReturning(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	before := dbtest.Dump(t, db)

	f.Arm(1)
	var id int64
	err := db.Raw("INSERT INTO items(name, qty) VALUES (?, ?) RETURNING id", "row", 1).Row().Scan(&id)
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("Row scan: err = %v, want ErrInjected", err)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after Row scan failure")
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Fatalf("failed Row scan changed database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if err := db.Raw("INSERT INTO items(name, qty) VALUES (?, ?) RETURNING id", "row", 1).Row().Scan(&id); err != nil {
		t.Fatalf("retry Row scan: %v", err)
	}
	if id <= 0 {
		t.Fatalf("retry returned id = %d, want positive", id)
	}
	if got := faultCount(t, db, "items"); got != 1 {
		t.Fatalf("items count after retry = %d, want 1", got)
	}
}

type reviewOwner struct {
	ID   int64 `gorm:"primaryKey"`
	Name string
}

func (reviewOwner) TableName() string { return "review_owners" }

type reviewChild struct {
	ID       int64 `gorm:"primaryKey"`
	ParentID int64
	Name     string
}

func (reviewChild) TableName() string { return "review_children" }

type reviewParent struct {
	ID       int64 `gorm:"primaryKey"`
	OwnerID  int64
	Owner    reviewOwner `gorm:"foreignKey:OwnerID"`
	Name     string
	Children []reviewChild `gorm:"foreignKey:ParentID"`
}

func (reviewParent) TableName() string { return "review_parents" }

func createReviewAssociationSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE review_owners (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL)`,
		`CREATE TABLE review_parents (id INTEGER PRIMARY KEY AUTOINCREMENT, owner_id INTEGER NOT NULL, name TEXT NOT NULL)`,
		`CREATE TABLE review_children (id INTEGER PRIMARY KEY AUTOINCREMENT, parent_id INTEGER NOT NULL, name TEXT NOT NULL)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
}

func reviewTxCount(t *testing.T, tx *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := tx.Raw("SELECT COUNT(*) FROM " + table).Scan(&count).Error; err != nil {
		t.Fatalf("count %s in transaction: %v", table, err)
	}
	return count
}

// TestWriteFaultAssociationFailureMatchesExecutionOrder checks that when a
// Create with Owner and Children associations fails on its second write, the
// belongs-to owner has been inserted, while the parent and children have not.
func TestWriteFaultAssociationFailureMatchesExecutionOrder(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	createReviewAssociationSchema(t, db)

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	defer func() {
		_ = tx.Rollback().Error
	}()

	f.Arm(2)
	parent := reviewParent{
		Name:     "parent",
		Owner:    reviewOwner{Name: "owner"},
		Children: []reviewChild{{Name: "child-1"}, {Name: "child-2"}},
	}
	err := tx.Create(&parent).Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("Create with associations: err = %v, want ErrInjected", err)
	}
	if !f.Fired() {
		t.Fatal("Fired() is false after second write failure")
	}
	if got := reviewTxCount(t, tx, "review_owners"); got != 1 {
		t.Fatalf("owners count in transaction = %d, want 1", got)
	}
	if got := reviewTxCount(t, tx, "review_parents"); got != 0 {
		t.Fatalf("parents count in transaction = %d, want 0", got)
	}
	if got := reviewTxCount(t, tx, "review_children"); got != 0 {
		t.Fatalf("children count in transaction = %d, want 0", got)
	}
}
