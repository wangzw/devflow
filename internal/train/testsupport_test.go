package train

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const trainMigrationModuleName = "train"

type trainFixedDSN struct {
	dsn string
}

func (r trainFixedDSN) Decode(path string, into any) error {
	if path != sqlite.ConfigNamespace {
		return fmt.Errorf("fixed DSN: configuration path %q is not the SQLite database configuration", path)
	}
	value := reflect.ValueOf(into)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("fixed DSN: configuration target for %q is not a non-nil pointer", path)
	}
	field := value.Elem().FieldByName("DSN")
	if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.String {
		return fmt.Errorf("fixed DSN: configuration target for %q has no settable DSN field", path)
	}
	field.SetString(r.dsn)
	return nil
}

func trainMigrationsModule() core.Module {
	return core.Module{
		Name:      trainMigrationModuleName,
		Resources: []any{trainMigrations()},
	}
}

func openTrainMigrationsAt(t *testing.T, path string, mod core.Module) (*gorm.DB, func()) {
	t.Helper()
	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	reg.Register(mod)
	declarations := []core.Declaration{{Name: mod.Name, AllResources: true}}
	reg.Supply(trainFixedDSN{dsn: dbtx.DSN(path)}, config.ModuleName)

	opened := make(chan *gorm.DB, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(t.Context(), core.Drive{
			Depth:         core.StageMigrate,
			Participants:  []string{sqlite.ModuleName},
			DeclaringOnly: declarations,
			Action: func(_ context.Context, r *core.Registry) error {
				database, err := core.Resolve[speeddb.Database](r)
				if err != nil {
					return err
				}
				opened <- database.DB()
				<-release
				return nil
			},
		})
	}()

	select {
	case handle := <-opened:
		var once sync.Once
		closePool := func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("%v", err)
				}
			})
		}
		t.Cleanup(closePool)
		return handle, closePool
	case err := <-finished:
		t.Fatalf("%v", err)
		return nil, nil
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
