package dbtest_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type recordedTB struct {
	*testing.T
	mu       sync.Mutex
	failed   bool
	messages []string
	cleanups []func()
}

func (r *recordedTB) record(message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, message)
}

func (r *recordedTB) Errorf(format string, args ...any) {
	r.record(fmt.Sprintf(format, args...))
}

func (r *recordedTB) Error(args ...any) {
	r.record(fmt.Sprint(args...))
}

func (r *recordedTB) Fail() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
}

func (r *recordedTB) FailNow() {
	r.Fail()
	runtime.Goexit()
}

func (r *recordedTB) Fatalf(format string, args ...any) {
	r.record(fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func (r *recordedTB) Fatal(args ...any) {
	r.record(fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *recordedTB) Cleanup(cleanup func()) {
	r.mu.Lock()
	r.cleanups = append(r.cleanups, cleanup)
	r.mu.Unlock()
}

func (r *recordedTB) runCleanups() {
	for {
		r.mu.Lock()
		if len(r.cleanups) == 0 {
			r.mu.Unlock()
			return
		}
		last := len(r.cleanups) - 1
		cleanup := r.cleanups[last]
		r.cleanups = r.cleanups[:last]
		r.mu.Unlock()
		cleanup()
	}
}

func (r *recordedTB) failure() (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed, strings.Join(r.messages, "\n")
}

func openRecorded(rec *recordedTB, modules ...core.Module) *gorm.DB {
	var handle *gorm.DB
	done := make(chan struct{})
	go func() {
		defer close(done)
		handle = dbtest.Open(rec, modules...)
	}()
	<-done
	return handle
}

func openExpectingFailure(t *testing.T, modules ...core.Module) *recordedTB {
	t.Helper()
	rec := &recordedTB{T: t}
	defer rec.runCleanups()
	if handle := openRecorded(rec, modules...); handle != nil {
		t.Fatal("Open returned a handle, want a test failure")
	}
	rec.runCleanups()
	return rec
}

func requireFailure(t *testing.T, rec *recordedTB, wants ...string) {
	t.Helper()
	failed, output := rec.failure()
	if !failed {
		t.Fatal("Open did not fail the test")
	}
	for _, want := range wants {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output %q does not contain %q", output, want)
		}
	}
}

func sqliteModule(name string, requires []core.Requirement, provides []core.Provision, files map[string]string) core.Module {
	fsys := make(fstest.MapFS, len(files))
	for file, body := range files {
		fsys["sqlite/"+file] = &fstest.MapFile{Data: []byte(body)}
	}
	return core.Module{
		Name:      name,
		Requires:  requires,
		Provides:  provides,
		Resources: []any{db.Migrations{FS: fsys}},
	}
}

type providerCapability interface{ providerCapability() }

// TestOpenMigrationsModuleNameAndRecords checks that Migrations uses the fixed module name and applies files keyed by their file names.
func TestOpenMigrationsModuleNameAndRecords(t *testing.T) {
	t.Parallel()

	if dbtest.MigrationsModule != "test-migrations" {
		t.Fatalf("MigrationsModule = %q, want %q", dbtest.MigrationsModule, "test-migrations")
	}
	module := dbtest.Migrations(t, map[string]string{
		"0001_items.sql": "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL);",
	})
	if module.Name != dbtest.MigrationsModule {
		t.Fatalf("Migrations module name = %q, want %q", module.Name, dbtest.MigrationsModule)
	}
	handle := dbtest.Open(t, module)

	var records []struct {
		Module string
		File   string
	}
	if err := handle.Raw("SELECT module, file FROM db_migrations").Scan(&records).Error; err != nil {
		t.Fatalf("read migration records: %v", err)
	}
	if len(records) != 1 || records[0].Module != dbtest.MigrationsModule || records[0].File != "0001_items.sql" {
		t.Fatalf("migration records = %+v, want one record for %q and %q", records, dbtest.MigrationsModule, "0001_items.sql")
	}

	if err := handle.Exec("INSERT INTO items (label) VALUES (?)", "first").Error; err != nil {
		t.Fatalf("insert item: %v", err)
	}
	var rows []struct{ Label string }
	if err := handle.Raw("SELECT label FROM items ORDER BY id").Scan(&rows).Error; err != nil {
		t.Fatalf("read items: %v", err)
	}
	if len(rows) != 1 || rows[0].Label != "first" {
		t.Fatalf("items = %+v, want one item labelled first", rows)
	}
}

// TestOpenForeignKeysAndWAL checks that foreign key constraints are enforced and the journal mode is WAL.
func TestOpenForeignKeysAndWAL(t *testing.T) {
	t.Parallel()

	handle := dbtest.Open(t, dbtest.Migrations(t, map[string]string{
		"0001_schema.sql": `CREATE TABLE parents (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);
CREATE TABLE children (id INTEGER PRIMARY KEY AUTOINCREMENT, parent_id INTEGER NOT NULL REFERENCES parents(id), note TEXT NOT NULL);`,
	}))

	var mode string
	if err := handle.Raw("PRAGMA journal_mode").Scan(&mode).Error; err != nil {
		t.Fatalf("read journal mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}

	if err := handle.Exec("INSERT INTO parents (id, name) VALUES (1, 'parent')").Error; err != nil {
		t.Fatalf("insert parent: %v", err)
	}
	if err := handle.Exec("INSERT INTO children (id, parent_id, note) VALUES (1, 1, 'valid')").Error; err != nil {
		t.Fatalf("insert child with existing parent: %v", err)
	}
	err := handle.Exec("INSERT INTO children (id, parent_id, note) VALUES (2, 99, 'orphan')").Error
	if err == nil {
		t.Fatal("inserting a child with a missing parent succeeded")
	}
	if !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Fatalf("foreign key violation error = %v, want gorm.ErrForeignKeyViolated", err)
	}
}

// TestOpenReadSnapshotWhileWriteTransactionOpen checks that a read transaction sees the committed contents while a write transaction is uncommitted.
func TestOpenReadSnapshotWhileWriteTransactionOpen(t *testing.T) {
	t.Parallel()

	handle := dbtest.Open(t, dbtest.Migrations(t, map[string]string{
		"0001_items.sql": "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);",
	}))
	ctx := t.Context()
	err := dbtx.Write(ctx, handle, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO items (name) VALUES (?)", "before").Error
	})
	if err != nil {
		t.Fatalf("seed write: %v", err)
	}

	writeStarted := make(chan struct{})
	readDone := make(chan struct{})
	writeResult := make(chan error, 1)
	go func() {
		writeResult <- dbtx.Write(ctx, handle, func(tx *gorm.DB) error {
			if err := tx.Exec("INSERT INTO items (name) VALUES (?)", "in-transaction").Error; err != nil {
				return err
			}
			close(writeStarted)
			<-readDone
			return nil
		})
	}()
	select {
	case <-writeStarted:
	case err := <-writeResult:
		t.Fatalf("write transaction ended before announcing the uncommitted row: %v", err)
	}

	var count int
	readErr := dbtx.Read(ctx, handle, func(tx *gorm.DB) error {
		return tx.Raw("SELECT count(*) FROM items").Scan(&count).Error
	})
	close(readDone)
	if readErr != nil {
		t.Fatalf("read transaction: %v", readErr)
	}
	if count != 1 {
		t.Fatalf("read transaction saw %d rows, want 1", count)
	}
	if err := <-writeResult; err != nil {
		t.Fatalf("write transaction: %v", err)
	}

	var final int
	if err := handle.Raw("SELECT count(*) FROM items").Scan(&final).Error; err != nil {
		t.Fatalf("count after commit: %v", err)
	}
	if final != 2 {
		t.Fatalf("rows after commit = %d, want 2", final)
	}
}

// TestOpenOrdersMigrationsByModuleDependencies checks that migrations run in dependency order whatever order the modules are passed in, even when the dependent module's name sorts first.
func TestOpenOrdersMigrationsByModuleDependencies(t *testing.T) {
	t.Parallel()

	provides := []core.Provision{{Token: (*providerCapability)(nil)}}
	requires := []core.Requirement{{Token: (*providerCapability)(nil)}}
	cases := []struct {
		name    string
		modules func() []core.Module
	}{
		{
			name: "dependency order",
			modules: func() []core.Module {
				return []core.Module{
					sqliteModule("test-z-provider", nil, provides, map[string]string{
						"0001_provider.sql": "CREATE TABLE provider_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL); INSERT INTO provider_items (name) VALUES ('provider');",
					}),
					sqliteModule("test-a-consumer", requires, nil, map[string]string{
						"0001_consumer.sql": "INSERT INTO provider_items (name) VALUES ('consumer');",
					}),
				}
			},
		},
		{
			name: "reverse input order",
			modules: func() []core.Module {
				return []core.Module{
					sqliteModule("test-a-consumer", requires, nil, map[string]string{
						"0001_consumer.sql": "INSERT INTO provider_items (name) VALUES ('consumer');",
					}),
					sqliteModule("test-z-provider", nil, provides, map[string]string{
						"0001_provider.sql": "CREATE TABLE provider_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL); INSERT INTO provider_items (name) VALUES ('provider');",
					}),
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handle := dbtest.Open(t, tc.modules()...)
			var rows []struct{ Name string }
			if err := handle.Raw("SELECT name FROM provider_items ORDER BY id").Scan(&rows).Error; err != nil {
				t.Fatalf("read provider_items: %v", err)
			}
			if len(rows) != 2 || rows[0].Name != "provider" || rows[1].Name != "consumer" {
				t.Fatalf("provider_items = %+v, want provider then consumer", rows)
			}
		})
	}
}

// TestOpenAllowsMissingRequirementsAndSkipsCallbacks checks that a passed module needs none of its requirements and none of its callbacks runs.
func TestOpenAllowsMissingRequirementsAndSkipsCallbacks(t *testing.T) {
	t.Parallel()

	var newRan, initRan, startRan atomic.Bool
	module := sqliteModule("test-orphan", []core.Requirement{{Token: (*providerCapability)(nil)}}, nil, map[string]string{
		"0001_orphan.sql": "CREATE TABLE orphan_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);",
	})
	module.New = func(context.Context, *core.Registry) (any, error) {
		newRan.Store(true)
		return nil, nil
	}
	module.Init = func(context.Context, *core.Registry, any) error {
		initRan.Store(true)
		return nil
	}
	module.Start = func(context.Context, *core.Registry, any) error {
		startRan.Store(true)
		return nil
	}

	handle := dbtest.Open(t, module)
	if newRan.Load() || initRan.Load() || startRan.Load() {
		t.Fatalf("callbacks ran: New=%t Init=%t Start=%t", newRan.Load(), initRan.Load(), startRan.Load())
	}
	if err := handle.Exec("INSERT INTO orphan_items (name) VALUES (?)", "orphan").Error; err != nil {
		t.Fatalf("insert into migrated table: %v", err)
	}
}

// TestOpenFailsWithoutSQLiteDirectory checks that Open fails the test when a module with migrations has no sqlite directory.
func TestOpenFailsWithoutSQLiteDirectory(t *testing.T) {
	t.Parallel()

	const moduleName = "test-missing-sqlite"
	module := core.Module{
		Name: moduleName,
		Resources: []any{db.Migrations{FS: fstest.MapFS{
			"migrations/0001_items.sql": &fstest.MapFile{Data: []byte("CREATE TABLE items (id INTEGER PRIMARY KEY);")},
		}}},
	}
	rec := openExpectingFailure(t, module)
	requireFailure(t, rec, moduleName)
}

// TestOpenFailsOnInvalidMigration checks that Open reports the module and file of a failing migration verbatim.
func TestOpenFailsOnInvalidMigration(t *testing.T) {
	t.Parallel()

	const moduleName = "test-invalid-migration"
	const fileName = "0001_broken.sql"
	module := core.Module{
		Name: moduleName,
		Resources: []any{db.Migrations{FS: fstest.MapFS{
			"sqlite/" + fileName: &fstest.MapFile{Data: []byte("CREATE TABLE items (id INTEGER PRIMARY KEY);\nNOT VALID SQL;")},
		}}},
	}
	rec := openExpectingFailure(t, module)
	requireFailure(t, rec, moduleName, fileName, "db: migration could not be applied")
}

type countingPlugin struct {
	installed atomic.Bool
}

func (*countingPlugin) Name() string { return "dbtest-counting" }

func (p *countingPlugin) Initialize(*gorm.DB) error {
	p.installed.Store(true)
	return nil
}

// TestOpenInstallsDeclaredPlugins checks that plugins declared by passed modules are installed on the handle.
func TestOpenInstallsDeclaredPlugins(t *testing.T) {
	t.Parallel()

	plugin := &countingPlugin{}
	module := core.Module{
		Name:      "test-plugin",
		Resources: []any{db.Plugin{Plugin: plugin}},
	}
	_ = dbtest.Open(t, module)
	if !plugin.installed.Load() {
		t.Fatal("declared plugin was not installed")
	}
}

// TestOpenParallelTestsAreIsolated checks that parallel tests opening databases cannot see each other's rows.
func TestOpenParallelTestsAreIsolated(t *testing.T) {
	for i := 0; i < 4; i++ {
		t.Run(fmt.Sprintf("test-%d", i), func(t *testing.T) {
			t.Parallel()
			handle := dbtest.Open(t, dbtest.Migrations(t, map[string]string{
				"0001_items.sql": "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL);",
			}))
			label := fmt.Sprintf("label-%d", i)
			if err := handle.Exec("INSERT INTO items (label) VALUES (?)", label).Error; err != nil {
				t.Fatalf("insert item: %v", err)
			}
			var rows []struct{ Label string }
			if err := handle.Raw("SELECT label FROM items ORDER BY id").Scan(&rows).Error; err != nil {
				t.Fatalf("read items: %v", err)
			}
			if len(rows) != 1 || rows[0].Label != label {
				t.Fatalf("items = %+v, want only %q", rows, label)
			}
		})
	}
}

// TestTemplateOpenCopiesMigratedDatabasePerTest checks that each Template.Open call gets an isolated copy of the migrated template with the requested plugins installed and the template's migration records recognized.
func TestTemplateOpenCopiesMigratedDatabasePerTest(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"0001_items.sql": "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL);",
	}
	template, err := dbtest.NewTemplate(t, t.TempDir(), dbtest.Migrations(t, files))
	if err != nil {
		t.Fatalf("NewTemplate: %v", err)
	}
	plugin := &countingPlugin{}
	pluginModule := core.Module{
		Name:      "test-template-plugin",
		Resources: []any{db.Plugin{Plugin: plugin}},
	}
	first := template.Open(t, dbtest.Migrations(t, files), pluginModule)
	if !plugin.installed.Load() {
		t.Fatal("declared plugin was not installed on the template copy")
	}
	second := template.Open(t, dbtest.Migrations(t, files))
	if err := first.Exec("INSERT INTO items (label) VALUES (?)", "first").Error; err != nil {
		t.Fatalf("insert item: %v", err)
	}
	var count int
	if err := second.Raw("SELECT count(*) FROM items").Scan(&count).Error; err != nil {
		t.Fatalf("count items in second copy: %v", err)
	}
	if count != 0 {
		t.Fatalf("second template copy sees %d items, want 0", count)
	}
	var records int
	if err := second.Raw("SELECT count(*) FROM db_migrations").Scan(&records).Error; err != nil {
		t.Fatalf("count migrations in second copy: %v", err)
	}
	if records != 1 {
		t.Fatalf("second template copy has %d migration records, want 1", records)
	}
}

// TestOpenClosesHandleOnCleanup checks that the returned handle works until test cleanup runs and is closed afterwards.
func TestOpenClosesHandleOnCleanup(t *testing.T) {
	t.Parallel()

	rec := &recordedTB{T: t}
	defer rec.runCleanups()
	handle := openRecorded(rec, dbtest.Migrations(t, map[string]string{
		"0001_items.sql": "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL);",
	}))
	if handle == nil {
		_, output := rec.failure()
		t.Fatalf("Open failed: %s", output)
	}
	if failed, output := rec.failure(); failed {
		t.Fatalf("Open recorded a failure: %s", output)
	}
	if err := handle.Exec("INSERT INTO items (label) VALUES (?)", "before cleanup").Error; err != nil {
		t.Fatalf("insert before cleanup: %v", err)
	}

	rec.runCleanups()
	pool, err := handle.DB()
	if err != nil {
		t.Fatalf("get connection pool: %v", err)
	}
	if err := pool.Ping(); err == nil {
		t.Fatal("connection pool is still open after test cleanup")
	}
	if failed, output := rec.failure(); failed {
		t.Fatalf("cleanup recorded a failure: %s", output)
	}
}
