// Package dbtest provides temporary SQLite databases for tests, a plugin that
// fails selected write statements, and a check that fails each write of a
// single-transaction operation.
package dbtest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

// MigrationsModule is the module name of the module returned by Migrations.
const MigrationsModule = "test-migrations"

// Open opens a temporary SQLite database in the test's temporary directory,
// with the connection parameters from dbtx.DSN, and applies the migrations
// declared by modules. Modules are registered for their declarations alone:
// their callbacks do not run, while their migrations and database plugins take
// effect. The handle is closed when the test cleans up. Open fails the test
// when a module declares migrations without a sqlite directory, when a
// migration cannot be applied, or when closing the handle fails at cleanup.
func Open(t testing.TB, modules ...core.Module) *gorm.DB {
	t.Helper()
	for _, module := range modules {
		requireSQLiteMigrations(t, module)
	}

	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	declarations := make([]core.Declaration, 0, len(modules))
	for _, module := range modules {
		reg.Register(module)
		declarations = append(declarations, core.Declaration{Name: module.Name, AllResources: true})
	}
	path := filepath.Join(t.TempDir(), "state.db")
	reg.Supply(dsnReader{dsn: dbtx.DSN(path)}, config.ModuleName)

	ctx := t.Context()
	opened := make(chan *gorm.DB, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(ctx, core.Drive{
			Depth:         core.StageMigrate,
			Participants:  []string{sqlite.ModuleName},
			DeclaringOnly: declarations,
			Action: func(_ context.Context, r *core.Registry) error {
				database, err := core.Resolve[db.Database](r)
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
		t.Cleanup(func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("%v", err)
				}
			})
		})
		return handle
	case err := <-finished:
		t.Fatalf("%v", err)
		return nil
	}
}

// Migrations returns a module named MigrationsModule whose migrations are
// files, keyed by file name and placed under the sqlite directory. A registry
// can hold only one module with that name.
func Migrations(t testing.TB, files map[string]string) core.Module {
	t.Helper()
	fsys := make(fstest.MapFS, len(files))
	for name, body := range files {
		fsys[string(sqlite.Dialect)+"/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return core.Module{
		Name:      MigrationsModule,
		Resources: []any{db.Migrations{FS: fsys}},
	}
}

func requireSQLiteMigrations(t testing.TB, module core.Module) {
	t.Helper()
	for _, resource := range module.Resources {
		migrations, ok := resource.(db.Migrations)
		if !ok {
			continue
		}
		if migrations.FS == nil {
			t.Fatalf("dbtest: module %q declares migrations but has no %s/ directory", module.Name, sqlite.Dialect)
			return
		}
		dir, err := fs.Sub(migrations.FS, string(sqlite.Dialect))
		if err != nil {
			t.Fatalf("dbtest: module %q declares migrations but has no %s/ directory: %v", module.Name, sqlite.Dialect, err)
			return
		}
		if _, err := fs.ReadDir(dir, "."); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("dbtest: module %q declares migrations but has no %s/ directory", module.Name, sqlite.Dialect)
				return
			}
			t.Fatalf("dbtest: reading the %s/ migrations of module %q: %v", sqlite.Dialect, module.Name, err)
			return
		}
	}
}

type dsnReader struct {
	dsn string
}

func (r dsnReader) Decode(path string, into any) error {
	if path != sqlite.ConfigNamespace {
		return fmt.Errorf("dbtest: configuration path %q is not the SQLite database configuration", path)
	}
	value := reflect.ValueOf(into)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("dbtest: configuration target for %q is not a non-nil pointer", path)
	}
	field := value.Elem().FieldByName("DSN")
	if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.String {
		return fmt.Errorf("dbtest: configuration target for %q has no settable DSN field", path)
	}
	field.SetString(r.dsn)
	return nil
}
