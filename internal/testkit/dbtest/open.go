// Package dbtest provides temporary SQLite databases for tests, a plugin that
// fails selected write statements, and a check that fails each write of a
// single-transaction operation.
package dbtest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// effect. The configuration loader's diagnostics go to t's log, and its
// slow-statement threshold is SlowStatementThreshold. The handle is
// closed when the test cleans up. Open fails the test when a module declares
// migrations without a sqlite directory, when a migration cannot be applied, or
// when closing the handle fails at cleanup.
func Open(t testing.TB, modules ...core.Module) *gorm.DB {
	t.Helper()
	return open(t, filepath.Join(t.TempDir(), "state.db"), modules...)
}

// Template is a closed SQLite database with migrations applied once, from which
// Template.Open creates an independent copy for each test. Tests sharing a
// template skip applying its migrations again while keeping a database of their
// own; the modules passed to Template.Open must declare the same migrations as
// the template's so the recorded migrations are recognized and skipped, and may
// add database plugins for that handle.
type Template struct {
	path string
}

// NewTemplate applies the migrations declared by modules to a SQLite database
// under dir, closes the database, and returns it as a Template. Modules are
// registered for their declarations alone, as in Open. The caller owns dir and
// removes it when finished. The configuration loader's diagnostics go to t's
// log, and t is not used after NewTemplate returns.
func NewTemplate(t testing.TB, dir string, modules ...core.Module) (*Template, error) {
	t.Helper()
	for _, module := range modules {
		if err := checkSQLiteMigrations(module); err != nil {
			return nil, err
		}
	}

	file, err := os.CreateTemp(dir, "template-*.db")
	if err != nil {
		return nil, fmt.Errorf("dbtest: creating the template database file: %w", err)
	}
	path := file.Name()
	if closeErr := file.Close(); closeErr != nil {
		return nil, fmt.Errorf("dbtest: closing the template database file: %w", closeErr)
	}

	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	declarations := make([]core.Declaration, 0, len(modules))
	for _, module := range modules {
		reg.Register(module)
		declarations = append(declarations, core.Declaration{Name: module.Name, AllResources: true})
	}
	reader, err := loadConfigReader(t, context.Background(), dbtx.DSN(path))
	if err != nil {
		return nil, err
	}
	reg.Supply(reader, config.ModuleName)

	err = reg.Drive(context.Background(), core.Drive{
		Depth:         core.StageMigrate,
		Participants:  []string{sqlite.ModuleName},
		DeclaringOnly: declarations,
		Action: func(_ context.Context, r *core.Registry) error {
			database, resolveErr := core.Resolve[db.Database](r)
			if resolveErr != nil {
				return resolveErr
			}
			if checkpointErr := database.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; checkpointErr != nil {
				return fmt.Errorf("dbtest: checkpointing the template database: %w", checkpointErr)
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	return &Template{path: path}, nil
}

// Open copies the template into the test's temporary directory and opens the
// copy with the connection parameters from dbtx.DSN and the modules passed,
// whose migrations the template already records and whose database plugins
// take effect. The handle is closed when the test cleans up, and Open fails the
// test on the same conditions as package function Open. The configuration
// loader's diagnostics go to t's log, and its slow-statement threshold is
// SlowStatementThreshold.
func (tpl *Template) Open(t testing.TB, modules ...core.Module) *gorm.DB {
	t.Helper()
	if tpl == nil || tpl.path == "" {
		t.Fatal("dbtest: Open called on an uninitialized Template")
		return nil
	}
	dst := filepath.Join(t.TempDir(), "state.db")
	copyTemplateFile(t, tpl.path, dst, false)
	copyTemplateFile(t, tpl.path+"-wal", dst+"-wal", true)
	return open(t, dst, modules...)
}

func copyTemplateFile(t testing.TB, src, dst string, optional bool) {
	t.Helper()
	data, err := os.ReadFile(src) //nolint:gosec // Reads a template database or journal created in the test's temporary directory.
	if errors.Is(err, os.ErrNotExist) && optional {
		return
	}
	if err != nil {
		t.Fatalf("dbtest: reading database template: %v", err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil { //nolint:gosec // Copies the template into the test's own temporary directory.
		t.Fatalf("dbtest: copying database template: %v", err)
	}
}

func open(t testing.TB, path string, modules ...core.Module) *gorm.DB {
	t.Helper()
	for _, module := range modules {
		if err := checkSQLiteMigrations(module); err != nil {
			t.Fatalf("%v", err)
		}
	}

	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	declarations := make([]core.Declaration, 0, len(modules))
	for _, module := range modules {
		reg.Register(module)
		declarations = append(declarations, core.Declaration{Name: module.Name, AllResources: true})
	}
	reg.Supply(ConfigReader(t, dbtx.DSN(path)), config.ModuleName)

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

func checkSQLiteMigrations(module core.Module) error {
	for _, resource := range module.Resources {
		migrations, ok := resource.(db.Migrations)
		if !ok {
			continue
		}
		if migrations.FS == nil {
			return fmt.Errorf("dbtest: module %q declares migrations but has no %s/ directory", module.Name, sqlite.Dialect)
		}
		dir, err := fs.Sub(migrations.FS, string(sqlite.Dialect))
		if err != nil {
			return fmt.Errorf("dbtest: module %q declares migrations but has no %s/ directory: %w", module.Name, sqlite.Dialect, err)
		}
		if _, err := fs.ReadDir(dir, "."); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("dbtest: module %q declares migrations but has no %s/ directory", module.Name, sqlite.Dialect)
			}
			return fmt.Errorf("dbtest: reading the %s/ migrations of module %q: %w", sqlite.Dialect, module.Name, err)
		}
	}
	return nil
}
