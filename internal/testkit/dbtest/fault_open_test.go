package dbtest_test

import (
	"errors"
	"testing"
	"testing/fstest"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestWriteFaultInstalledThroughOpen checks that a module declaring migrations
// and the write fault plugin migrates normally, leaves writes alone before Arm,
// and fails an armed write with ErrInjected before a retry succeeds.
func TestWriteFaultInstalledThroughOpen(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	module := core.Module{
		Name: "test-write-fault",
		Resources: []any{
			db.Migrations{FS: fstest.MapFS{
				"sqlite/0001_items.sql": &fstest.MapFile{Data: []byte(
					"CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL);\n" +
						"INSERT INTO items (label) VALUES ('migrated');",
				)},
			}},
			fault.Plugin(),
		},
	}
	handle := dbtest.Open(t, module)

	var migrated []struct{ Label string }
	if err := handle.Raw("SELECT label FROM items ORDER BY id").Scan(&migrated).Error; err != nil {
		t.Fatalf("read migrated items: %v", err)
	}
	if len(migrated) != 1 || migrated[0].Label != "migrated" {
		t.Fatalf("migrated items = %+v, want one item labelled migrated", migrated)
	}
	if fault.Fired() {
		t.Fatal("Fired() is true after Open without Arm")
	}

	if err := handle.Exec("INSERT INTO items (label) VALUES (?)", "before-arm").Error; err != nil {
		t.Fatalf("write before Arm: %v", err)
	}
	if fault.Fired() {
		t.Fatal("Fired() is true after unarmed write")
	}
	if got := faultCount(t, handle, "items"); got != 2 {
		t.Fatalf("items count before Arm = %d, want 2", got)
	}

	fault.Arm(1)
	err := handle.Exec("INSERT INTO items (label) VALUES (?)", "armed").Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("armed write: err = %v, want ErrInjected", err)
	}
	if !fault.Fired() {
		t.Fatal("Fired() is false after armed write")
	}
	if got := faultCount(t, handle, "items"); got != 2 {
		t.Fatalf("items count after failed write = %d, want 2", got)
	}

	if err := handle.Exec("INSERT INTO items (label) VALUES (?)", "retry").Error; err != nil {
		t.Fatalf("retry after injected failure: %v", err)
	}
	if got := faultCount(t, handle, "items"); got != 3 {
		t.Fatalf("items count after retry = %d, want 3", got)
	}
}
