package train

import (
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const trainMigrationModuleName = "train"

func trainMigrationsModule() core.Module {
	return core.Module{
		Name:      trainMigrationModuleName,
		Resources: []any{trainMigrations()},
	}
}

func newStoreTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return dbtest.Open(t, trainMigrationsModule())
}

func newWALStoreTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	handle := newStoreTestDB(t)
	var mode string
	if err := handle.Raw("PRAGMA journal_mode").Scan(&mode).Error; err != nil {
		t.Fatalf("reading test database journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("test database journal_mode = %q, want wal", mode)
	}
	return handle
}
