package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

func migrateTestWriteConfig(t *testing.T, dir, extra string) (configPath, dataDir string) {
	t.Helper()
	dataDir = filepath.Join(dir, "data")
	rules := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rules, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}
	content := fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\n%s",
		strconv.Quote(dataDir), strconv.Quote(rules), extra)
	configPath = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return configPath, dataDir
}

func migrateTestModules(name string, files fstest.MapFS, recorder *startTestRecorder) []core.Module {
	return []core.Module{newStartTestModule(startTestModuleSpec{
		name:      name,
		requires:  []core.Requirement{{Token: (*speeddb.Database)(nil)}},
		resources: []any{speeddb.Migrations{FS: files}},
		instance:  &struct{}{},
		recorder:  recorder,
		cb: startTestCallbacks{
			init:  startTestNoopStage,
			start: startTestNoopStage,
			serve: startTestNoopStage,
			stop:  startTestNoopStage,
			close: startTestNoopStage,
		},
	})}
}

func migrateTestModulesFunc(name string, files fstest.MapFS, recorder *startTestRecorder) migrateModulesFunc {
	return func(Config, clock.Clock) []core.Module {
		return migrateTestModules(name, files, recorder)
	}
}

func migrateTestRunModules(t *testing.T, configPath string, modules migrateModulesFunc) error {
	t.Helper()
	var diagnostics bytes.Buffer
	err := runMigrateWithModules(context.Background(), configPath, modules, &diagnostics)
	startTestLogDiagnostics(t, &diagnostics)
	return err
}

func migrateTestRun(t *testing.T, configPath string) (int, string) {
	t.Helper()
	var stderr strings.Builder
	var diagnostics bytes.Buffer
	err := runMigrate(context.Background(), configPath, &stderr, &diagnostics)
	startTestLogDiagnostics(t, &diagnostics)
	if err == nil {
		return cliExitSuccess, stderr.String()
	}
	code, _ := cliFailure(err)
	return code, stderr.String()
}

func migrateTestOverrideModules(t *testing.T, modules migrateModulesFunc) {
	t.Helper()
	original := migrateModuleList
	migrateModuleList = modules
	t.Cleanup(func() { migrateModuleList = original })
}

func migrateTestOverrideClock(t *testing.T, clk clock.Clock) {
	t.Helper()
	original := migrateClock
	migrateClock = func() clock.Clock { return clk }
	t.Cleanup(func() { migrateClock = original })
}

func migrateTestBackupNames(t *testing.T, backupDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(backupDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read backup directory %s: %v", backupDir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func migrateTestBackupPath(t *testing.T, backupDir string) string {
	t.Helper()
	names := migrateTestBackupNames(t, backupDir)
	if len(names) != 1 {
		t.Fatalf("backups = %v, want exactly one", names)
	}
	if !regexp.MustCompile(`^state-\d{8}T\d{6}Z\.db$`).MatchString(names[0]) {
		t.Fatalf("backup name = %q, want state-<UTC>.db", names[0])
	}
	return filepath.Join(backupDir, names[0])
}

func migrateTestFingerprint(t *testing.T, modules []core.Module) string {
	t.Helper()
	fingerprint, err := computeFingerprintModules(modules)
	if err != nil {
		t.Fatalf("computeFingerprintModules: %v", err)
	}
	return fingerprint
}

// TestMigrateFreshDataDir checks offline migration creates every declared
// module table, migration record and fingerprint without binding a listener,
// requiring GitHub credentials or taking a backup for a fresh database.
func TestMigrateFreshDataDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	binDir := t.TempDir()
	ghMarker := filepath.Join(t.TempDir(), "gh-invoked")
	ghScript := "#!/bin/sh\nprintf 'invoked\\n' > " + strconv.Quote(ghMarker) + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(ghScript), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy listener: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	extra := fmt.Sprintf("http:\n  listeners:\n    main: {address: %s, write-timeout: 5m, drain-timeout: 10s}\n",
		strconv.Quote(occupied.Addr().String()))

	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, extra)
	if code, stderr := migrateTestRun(t, configPath); code != cliExitSuccess || stderr != "" {
		t.Fatalf("migrate = exit %d, stderr %q; want success and empty stderr", code, stderr)
	}

	paths := pathsOf(dataDir)
	c, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	modules := DefaultModules(c, clock.Real())
	wantFingerprint := migrateTestFingerprint(t, modules)
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")

	declared, err := declaredMigrations(modules)
	if err != nil {
		t.Fatalf("declaredMigrations: %v", err)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations"); got != len(declared) {
		t.Errorf("db_migrations rows = %d, want %d", got, len(declared))
	}
	for _, module := range []string{"external", "session", "ledger", changelogdb.ModuleName, "notify", "reconcile", "telemetry"} {
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", module); got == 0 {
			t.Errorf("db_migrations has no records for module %q", module)
		}
	}
	for _, table := range []string{
		"projects", "sessions", "items", "notifications", "anomalies", "telemetry_runs",
		"external_issue_comments", "external_ci_attempts", "external_ci_tracked", "external_ci_carried",
		"notify_shelved", "notify_issue_marks", "notify_reads",
		"changelog_streams", "changelog_entries", "changelog_positions",
	} {
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table); got != 1 {
			t.Errorf("table %q count = %d, want 1", table, got)
		}
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM notify_issue_marks WHERE project_id = 0 AND issue = 0 AND seq = 0"); got != 1 {
		t.Errorf("notify_issue_marks fresh marker count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM notify_issue_marks"); got != 1 {
		t.Errorf("notify_issue_marks rows = %d, want 1 fresh marker", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM notify_reads WHERE session_id = 0 AND acked = 0 AND offered = 0 AND queried_at IS NULL"); got != 1 {
		t.Errorf("notify_reads fresh marker count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM notify_reads"); got != 1 {
		t.Errorf("notify_reads rows = %d, want 1 fresh marker", got)
	}
	for _, table := range []string{"notify_shelved", "external_issue_comments", "external_ci_attempts", "external_ci_tracked", "external_ci_carried", "changelog_streams", "changelog_entries", "changelog_positions"} {
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM "+table); got != 0 {
			t.Errorf("fresh table %s rows = %d, want 0", table, got)
		}
	}
	if _, err := os.Stat(paths.Backups); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("fresh migrate created backup directory: %v", err)
	}
	if _, err := os.Stat(ghMarker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("migrate invoked gh: marker %s exists", ghMarker)
	}
	startTestAssertLockFree(t, dataDir)

	// A second run sees the same fingerprint and is a no-op with no backup.
	firstFingerprint := dbCheckTestRead(t, paths.Fingerprint)
	if code, stderr := migrateTestRun(t, configPath); code != cliExitSuccess || stderr != "" {
		t.Fatalf("second migrate = exit %d, stderr %q; want success", code, stderr)
	}
	if got := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(got, firstFingerprint) {
		t.Errorf("fingerprint after second migrate = %q, want %q", got, firstFingerprint)
	}
	if _, err := os.Stat(paths.Backups); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("second migrate created backup directory: %v", err)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations"); got != len(declared) {
		t.Errorf("db_migrations rows after second run = %d, want %d", got, len(declared))
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateChangelogDBOnExistingBaselineDatabase checks that adding
// changelog.db to an existing non-empty baseline database takes one safety
// snapshot without the changelog tables, applies the changelog migration,
// updates the fingerprint, and leaves repeated migration a no-op with no stream
// data.
func TestMigrateChangelogDBOnExistingBaselineDatabase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)
	migrateTestOverrideClock(t, testclock.New(startTestFixedTime))

	withoutChangelog := func(c Config, clk clock.Clock) []core.Module {
		return slices.DeleteFunc(DefaultModules(c, clk), func(module core.Module) bool {
			return module.Name == changelogdb.ModuleName
		})
	}
	if err := migrateTestRunModules(t, configPath, withoutChangelog); err != nil {
		t.Fatalf("baseline migrate: %v", err)
	}
	oldFingerprint := dbCheckTestRead(t, paths.Fingerprint)
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("fresh baseline migrate backups = %v, want none", backups)
	}

	if err := migrateTestRunModules(t, configPath, DefaultModules); err != nil {
		t.Fatalf("migrate with changelog.db: %v", err)
	}

	backupPath := migrateTestBackupPath(t, paths.Backups)
	changelogTables := []string{"changelog_streams", "changelog_entries", "changelog_positions"}
	for _, table := range changelogTables {
		if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table); got != 0 {
			t.Errorf("backup %s table count = %d, want 0 before migration", table, got)
		}
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table); got != 1 {
			t.Errorf("current %s table count = %d, want 1", table, got)
		}
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", changelogdb.ModuleName, "0001_changelog.sql"); got != 1 {
		t.Errorf("changelog.db migration record count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM db_migrations WHERE module = ?", changelogdb.ModuleName); got != 0 {
		t.Errorf("backup changelog.db migration records = %d, want 0", got)
	}

	c, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	wantFingerprint := migrateTestFingerprint(t, DefaultModules(c, clock.Real()))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")
	if wantFingerprint+"\n" == string(oldFingerprint) {
		t.Errorf("fingerprint was not updated from %q", oldFingerprint)
	}

	firstFingerprint := dbCheckTestRead(t, paths.Fingerprint)
	if err := migrateTestRunModules(t, configPath, DefaultModules); err != nil {
		t.Fatalf("second migrate with changelog.db: %v", err)
	}
	if got := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(got, firstFingerprint) {
		t.Errorf("fingerprint after second migrate = %q, want %q", got, firstFingerprint)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("backups after second migrate = %v, want one unchanged snapshot", backups)
	}
	for _, table := range changelogTables {
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM "+table); got != 0 {
			t.Errorf("final %s rows = %d, want 0", table, got)
		}
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateNoopWithMatchingFingerprint checks a repeat run with an injected
// module is a no-op and leaves the stored fingerprint unchanged.
func TestMigrateNoopWithMatchingFingerprint(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE migrate_items (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO migrate_items (id, note) VALUES (1, 'one');",
		)},
	}
	modules := migrateTestModulesFunc("fake-migrate", files, nil)
	if err := migrateTestRunModules(t, configPath, modules); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	firstFingerprint := dbCheckTestRead(t, paths.Fingerprint)
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("migrate_items count = %d, want 1", got)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("fresh migrate backups = %v, want none", backups)
	}
	if err := migrateTestRunModules(t, configPath, modules); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(got, firstFingerprint) {
		t.Errorf("fingerprint after second migrate = %q, want %q", got, firstFingerprint)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("matching fingerprint backups = %v, want none", backups)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("migrate_items count after second run = %d, want 1", got)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateExistingDBChangedMigrationBacksUp checks a changed migration set
// takes a safety snapshot before migrating and updates the fingerprint.
func TestMigrateExistingDBChangedMigrationBacksUp(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)
	initSQL := "CREATE TABLE migrate_items (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO migrate_items (id, note) VALUES (1, 'one');"
	v1 := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-migrate", v1, nil)); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	oldFingerprint := dbCheckTestRead(t, paths.Fingerprint)

	v2 := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
		"sqlite/0002_more.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE migrate_more (id INTEGER PRIMARY KEY); INSERT INTO migrate_more (id) VALUES (7);",
		)},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-migrate", v2, nil)); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	backupPath := migrateTestBackupPath(t, paths.Backups)
	dataDirTestCheckDir(t, paths.Backups, 0o700)
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("backup permissions = %04o, want 0600", info.Mode().Perm())
	}
	if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("backup migrate_items count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'migrate_more'"); got != 0 {
		t.Errorf("backup migrate_more table count = %d, want 0 before migration", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_more WHERE id = 7"); got != 1 {
		t.Errorf("current migrate_more rows = %d, want 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "fake-migrate", "0002_more.sql"); got != 1 {
		t.Errorf("migrate record for 0002_more.sql = %d, want 1", got)
	}
	newFingerprint := migrateTestFingerprint(t, migrateTestModules("fake-migrate", v2, nil))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, newFingerprint+"\n")
	if newFingerprint+"\n" == string(oldFingerprint) {
		t.Errorf("fingerprint was not updated from %q", oldFingerprint)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateFailureIncludesBackupAndRecovers checks a failed migration names
// the backup, keeps the old fingerprint and database usable, and recovers once
// the failure is removed.
func TestMigrateFailureIncludesBackupAndRecovers(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)
	initSQL := "CREATE TABLE migrate_items (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO migrate_items (id, note) VALUES (1, 'one');"
	v1 := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-migrate", v1, nil)); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	oldFingerprint := dbCheckTestRead(t, paths.Fingerprint)

	broken := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
		"sqlite/0002_bad.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE migrate_bad (id INTEGER PRIMARY KEY); INSERT INTO no_such_table (id) VALUES (1);",
		)},
	}
	migrateTestOverrideModules(t, migrateTestModulesFunc("fake-migrate", broken, nil))
	var stderr strings.Builder
	var diagnostics bytes.Buffer
	err := runMigrate(context.Background(), configPath, &stderr, &diagnostics)
	startTestLogDiagnostics(t, &diagnostics)
	if err == nil {
		t.Fatal("migrate succeeded with a broken migration")
	}
	code, _ := cliFailure(err)
	if code != cliExitRuntime {
		t.Errorf("migrate exit code = %d, want %d; stderr %q", code, cliExitRuntime, stderr.String())
	}
	backupPath := migrateTestBackupPath(t, paths.Backups)
	for _, want := range []string{backupPath, "0002_bad.sql", "migration failed"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q does not contain %q", stderr.String(), want)
		}
	}
	if got := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(got, oldFingerprint) {
		t.Errorf("fingerprint after failed migration = %q, want %q", got, oldFingerprint)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("original migrate_items count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'migrate_bad'"); got != 0 {
		t.Errorf("failed migration left migrate_bad table behind, count = %d", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "fake-migrate", "0002_bad.sql"); got != 0 {
		t.Errorf("failed migration recorded 0002_bad.sql %d times, want 0", got)
	}
	if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("backup migrate_items count = %d, want 1", got)
	}
	startTestAssertLockFree(t, dataDir)

	// Removing the failure lets the old database migrate forward.
	good := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
		"sqlite/0002_good.sql": &fstest.MapFile{Data: []byte("CREATE TABLE migrate_more (id INTEGER PRIMARY KEY); INSERT INTO migrate_more (id) VALUES (7);")},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-migrate", good, nil)); err != nil {
		t.Fatalf("migrate after removing failure: %v", err)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("migrate_items count after recovery = %d, want 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_more WHERE id = 7"); got != 1 {
		t.Errorf("migrate_more rows after recovery = %d, want 1", got)
	}
	recoveredFingerprint := migrateTestFingerprint(t, migrateTestModules("fake-migrate", good, nil))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, recoveredFingerprint+"\n")
	names := migrateTestBackupNames(t, paths.Backups)
	if len(names) != 2 || names[0] == names[1] {
		t.Errorf("backups after recovery = %v, want two distinct snapshots", names)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateDeclaringOnlyNoLifecycle checks an injected migration-declaring
// module is only read for declarations: its lifecycle callbacks never run and
// the configured port stays unbound.
func TestMigrateDeclaringOnlyNoLifecycle(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy listener: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	extra := fmt.Sprintf("http:\n  listeners:\n    main: {address: %s, write-timeout: 5m, drain-timeout: 10s}\n",
		strconv.Quote(occupied.Addr().String()))
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, extra)
	paths := pathsOf(dataDir)
	recorder := &startTestRecorder{}
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE declare_only (id INTEGER PRIMARY KEY);")},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-declaring", files, recorder)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := recorder.snapshot(); len(got) != 0 {
		t.Errorf("lifecycle callbacks ran for declaring-only module: %v", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM declare_only"); got != 0 {
		t.Errorf("declare_only table rows = %d, want 0", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'declare_only'"); got != 1 {
		t.Errorf("declare_only table count = %d, want 1", got)
	}
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, migrateTestFingerprint(t, migrateTestModules("fake-declaring", files, nil))+"\n")
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("fresh migrate backups = %v, want none", backups)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateZeroByteDatabaseSkipsBackup checks an existing zero-byte database
// file is treated as fresh and does not trigger a backup.
func TestMigrateZeroByteDatabaseSkipsBackup(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)
	if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	if err := os.WriteFile(paths.Database, nil, 0o600); err != nil {
		t.Fatalf("write empty database: %v", err)
	}
	if err := writeFingerprint(paths.Fingerprint, "sha256:stale"); err != nil {
		t.Fatalf("write stale fingerprint: %v", err)
	}
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE zero_items (id INTEGER PRIMARY KEY);")},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-zero", files, nil)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("zero-byte database migrate backups = %v, want none", backups)
	}
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, migrateTestFingerprint(t, migrateTestModules("fake-zero", files, nil))+"\n")
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'zero_items'"); got != 1 {
		t.Errorf("zero_items table count = %d, want 1", got)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateRejectsCorruptAndUnknownDatabase checks offline migration applies
// the same integrity and unknown-migration guards as startup before any backup.
func TestMigrateRejectsCorruptAndUnknownDatabase(t *testing.T) {
	good := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE keep_items (id INTEGER PRIMARY KEY);")},
	}

	t.Run("corrupt database", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "")
		paths := pathsOf(dataDir)
		if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
			t.Fatalf("create data dir: %v", err)
		}
		dbCheckTestCreateDB(t, paths.Database, false, nil, 5)
		data := dbCheckTestRead(t, paths.Database)
		copy(data, bytes.Repeat([]byte("not sqlite "), len(data)/len("not sqlite ")+1))
		if err := os.WriteFile(paths.Database, data, 0o600); err != nil {
			t.Fatalf("corrupt database: %v", err)
		}
		before := dbCheckTestRead(t, paths.Database)
		err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-keep", good, nil))
		startErr := startTestExpectStartError(t, err, StartCorrupt)
		if !strings.Contains(startErr.Detail, paths.Database) {
			t.Errorf("corrupt detail %q does not contain database path %q", startErr.Detail, paths.Database)
		}
		if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(before, after) {
			t.Error("migrate changed a corrupt database")
		}
		if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
			t.Errorf("corrupt migrate backups = %v, want none", backups)
		}
		if _, statErr := os.Stat(paths.Fingerprint); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("corrupt migrate wrote fingerprint: %v", statErr)
		}
		startTestAssertLockFree(t, dataDir)
	})

	t.Run("unknown migration", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "")
		paths := pathsOf(dataDir)
		if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
			t.Fatalf("create data dir: %v", err)
		}
		records := []migrationID{{Module: "future-module", File: "0002_later.sql"}}
		dbCheckTestCreateDB(t, paths.Database, true, records, 2)
		before := dbCheckTestRead(t, paths.Database)
		err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-keep", good, nil))
		startErr := startTestExpectStartError(t, err, StartUnknownMigration)
		for _, want := range []string{paths.Database, "future-module", "0002_later.sql", "newer version"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("unknown-migration detail %q does not contain %q", startErr.Detail, want)
			}
		}
		if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(before, after) {
			t.Error("migrate changed database with unknown migration")
		}
		if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
			t.Errorf("unknown-migration migrate backups = %v, want none", backups)
		}
		if _, statErr := os.Stat(paths.Fingerprint); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("unknown-migration migrate wrote fingerprint: %v", statErr)
		}
		startTestAssertLockFree(t, dataDir)
	})
}

// TestMigrateLockHeldAndReleased checks migrate shares the data directory lock
// with serve, reports the existing occupant, and releases the lock on success
// and failure.
func TestMigrateLockHeldAndReleased(t *testing.T) {
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE lock_items (id INTEGER PRIMARY KEY);")},
	}
	migrateTestOverrideModules(t, migrateTestModulesFunc("fake-lock", files, nil))

	t.Run("lock held", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "")
		paths := pathsOf(dataDir)
		holder, err := acquireLock(paths, startTestFixedTime)
		if err != nil {
			t.Fatalf("acquireLock: %v", err)
		}
		const holderAddress = "127.0.0.1:40991"
		if setErr := holder.SetAddress(holderAddress); setErr != nil {
			t.Fatalf("SetAddress: %v", setErr)
		}
		t.Cleanup(func() {
			if releaseErr := holder.Release(); releaseErr != nil {
				t.Errorf("release holder: %v", releaseErr)
			}
		})

		code, stderr := migrateTestRun(t, configPath)
		if code != cliExitRuntime {
			t.Errorf("migrate exit code = %d, want %d; stderr %q", code, cliExitRuntime, stderr)
		}
		for _, want := range []string{"devflow.lock", strconv.Itoa(os.Getpid()), holderAddress} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr %q does not contain %q", stderr, want)
			}
		}
		if _, err := os.Stat(paths.Database); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("migrate touched database while lock was held: %v", err)
		}
		if _, err := acquireLock(paths, startTestFixedTime); err == nil {
			t.Error("migrate released another process's lock")
		} else {
			var locked *lockedError
			if !errors.As(err, &locked) {
				t.Errorf("acquireLock returned %T %v, want lockedError", err, err)
			}
		}
		if releaseErr := holder.Release(); releaseErr != nil {
			t.Fatalf("release holder: %v", releaseErr)
		}
		if code, stderr := migrateTestRun(t, configPath); code != cliExitSuccess || stderr != "" {
			t.Fatalf("migrate after releasing lock = exit %d, stderr %q; want success", code, stderr)
		}
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'lock_items'"); got != 1 {
			t.Errorf("lock_items table count = %d, want 1", got)
		}
		startTestAssertLockFree(t, dataDir)
	})

	t.Run("invalid config releases lock", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "")
		if err := os.WriteFile(configPath, []byte(fmt.Sprintf(
			"host:\n  data-dir: %s\ntrain:\n  max-targets: 0\nreconcile:\n  rules: %s\n",
			strconv.Quote(dataDir), strconv.Quote(filepath.Join(dir, "rules.yaml")))), 0o600); err != nil {
			t.Fatalf("write invalid config: %v", err)
		}
		code, stderr := migrateTestRun(t, configPath)
		if code != cliExitUsage {
			t.Errorf("invalid config exit code = %d, want %d; stderr %q", code, cliExitUsage, stderr)
		}
		if !strings.Contains(stderr, "train.max-targets") {
			t.Errorf("stderr %q does not name the invalid train key", stderr)
		}
		paths := pathsOf(dataDir)
		if _, err := os.Stat(paths.Database); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("invalid config migrate created database: %v", err)
		}
		startTestAssertLockFree(t, dataDir)
	})
}

// TestMigrateExistingSameSecondSnapshotUsesNextSecond checks that migrate with
// a fixed clock creates the backup at the next second when a valid snapshot
// already exists at the current second and leaves the original untouched.
func TestMigrateExistingSameSecondSnapshotUsesNextSecond(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)
	now := startTestFixedTime
	migrateTestOverrideClock(t, testclock.New(now))
	initSQL := "CREATE TABLE migrate_items (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO migrate_items (id, note) VALUES (1, 'one');"
	v1 := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-same-second", v1, nil)); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	oldFingerprint := dbCheckTestRead(t, paths.Fingerprint)

	if err := os.MkdirAll(paths.Backups, 0o700); err != nil {
		t.Fatalf("creating backup directory: %v", err)
	}
	existingPath := backupPathForTime(paths.Backups, now)
	backupTestSeed(t, existingPath)
	if err := os.Chmod(existingPath, 0o600); err != nil {
		t.Fatalf("chmod existing backup: %v", err)
	}
	existingBefore := backupTestReadFile(t, existingPath)

	v2 := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(initSQL)},
		"sqlite/0002_more.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE migrate_more (id INTEGER PRIMARY KEY); INSERT INTO migrate_more (id) VALUES (7);",
		)},
	}
	if err := migrateTestRunModules(t, configPath, migrateTestModulesFunc("fake-same-second", v2, nil)); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	nextPath := backupPathForTime(paths.Backups, now.Add(time.Second))
	info, err := os.Stat(nextPath)
	if err != nil {
		t.Fatalf("stat next-second backup: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("next-second backup permissions = %04o, want 0600", info.Mode().Perm())
	}
	if got := startTestQueryInt(t, nextPath, "SELECT count(*) FROM migrate_items"); got != 1 {
		t.Errorf("next-second backup migrate_items count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, nextPath, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'migrate_more'"); got != 0 {
		t.Errorf("next-second backup migrate_more table count = %d, want 0 before migration", got)
	}
	if after := backupTestReadFile(t, existingPath); !slices.Equal(after, existingBefore) {
		t.Error("existing same-second snapshot was modified")
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM migrate_more WHERE id = 7"); got != 1 {
		t.Errorf("current migrate_more rows = %d, want 1", got)
	}
	newFingerprint := migrateTestFingerprint(t, migrateTestModules("fake-same-second", v2, nil))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, newFingerprint+"\n")
	if newFingerprint+"\n" == string(oldFingerprint) {
		t.Errorf("fingerprint was not updated from %q", oldFingerprint)
	}
	names := migrateTestBackupNames(t, paths.Backups)
	wantNames := []string{filepath.Base(existingPath), filepath.Base(nextPath)}
	sort.Strings(wantNames)
	if !slices.Equal(names, wantNames) {
		t.Errorf("backups = %v, want %v", names, wantNames)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestMigrateDeclaredModulesMatchStart checks the modules registered for
// offline migration are the migration-declaring subset of DefaultModules and
// that their migration ordering matches the serve fingerprints.
func TestMigrateDeclaredModulesMatchStart(t *testing.T) {
	clk := clock.Real()
	modules := DefaultModules(Config{}, clk)
	var names []string
	for _, module := range modules {
		if moduleDeclaresMigrations(module) {
			names = append(names, module.Name)
		}
	}
	sort.Strings(names)
	want := []string{"changelog.db", "external", "ledger", "notify", "reconcile", "session", "telemetry"}
	if !slices.Equal(names, want) {
		t.Errorf("migration-declaring modules = %v, want %v", names, want)
	}
	if len(names) == len(modules) {
		t.Error("expected non-migration modules to be excluded from declarations")
	}
	declared, err := declaredMigrations(modules)
	if err != nil {
		t.Fatalf("declaredMigrations: %v", err)
	}
	for _, want := range []migrationID{
		{Module: "changelog.db", File: "0001_changelog.sql"},
		{Module: "external", File: "0004_external_issue_comments.sql"},
		{Module: "external", File: "0005_external_ci_history.sql"},
		{Module: "external", File: "0006_external_ci_upgrade_seed.sql"},
		{Module: "notify", File: "0002_notify_positions_shelved.sql"},
		{Module: "notify", File: "0003_notify_issue_marks.sql"},
		{Module: "notify", File: "0004_notify_reads.sql"},
		{Module: "notify", File: "0005_notify_read_positions.sql"},
	} {
		if !slices.Contains(declared, want) {
			t.Errorf("declared migrations = %v, want %+v", declared, want)
		}
	}
}

func migrateTestOverrideDormantTrain(t *testing.T, files fstest.MapFS) {
	t.Helper()
	original := dormantTrainMigrationModule
	dormantTrainMigrationModule = func() core.Module {
		return core.Module{
			Name:      train.ModuleName,
			Resources: []any{speeddb.Migrations{FS: files}},
		}
	}
	t.Cleanup(func() { dormantTrainMigrationModule = original })
}

func migrateTestFixedModules(modules ...core.Module) migrateModulesFunc {
	return func(Config, clock.Clock) []core.Module {
		return slices.Clone(modules)
	}
}

// TestDormantTrainMigrationSelectionAndFingerprint checks fresh and baseline
// disabled databases stay baseline-only, while a database recording a shipped
// train migration keeps the train migration descriptor dormant for checks,
// fingerprints and fingerprint-stable repeated migration.
func TestDormantTrainMigrationSelectionAndFingerprint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	baseFiles := fstest.MapFS{
		"sqlite/0001_base.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE dormant_base (id INTEGER PRIMARY KEY);",
		)},
	}
	trainFiles := fstest.MapFS{
		"sqlite/0001_train.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE dormant_train (id INTEGER PRIMARY KEY); INSERT INTO dormant_train (id) VALUES (1);",
		)},
	}
	migrateTestOverrideDormantTrain(t, trainFiles)
	baseModule := core.Module{Name: "dormant-base", Resources: []any{speeddb.Migrations{FS: baseFiles}}}
	trainModule := core.Module{Name: train.ModuleName, Resources: []any{speeddb.Migrations{FS: trainFiles}}}
	baseModules := []core.Module{baseModule}
	enabledModules := []core.Module{baseModule, trainModule}

	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "train:\n  enabled: false\nobserve:\n  enabled: false\n")
	paths := pathsOf(dataDir)
	run := func(modules []core.Module) error {
		return migrateTestRunModules(t, configPath, migrateTestFixedModules(modules...))
	}

	if err := run(baseModules); err != nil {
		t.Fatalf("fresh disabled migrate: %v", err)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); got != 0 {
		t.Errorf("fresh disabled train migration rows = %d, want 0", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'dormant_train'"); got != 0 {
		t.Errorf("fresh disabled dormant_train table count = %d, want 0", got)
	}
	baselineFingerprint := migrateTestFingerprint(t, baseModules)
	stored, exists, err := readFingerprint(paths.Fingerprint)
	if err != nil || !exists || stored != baselineFingerprint {
		t.Errorf("fresh disabled fingerprint = %q (exists=%v err=%v), want %q", stored, exists, err, baselineFingerprint)
	}
	expanded, err := withDormantTrainMigrations(context.Background(), paths, baseModules)
	if err != nil {
		t.Fatalf("withDormantTrainMigrations fresh: %v", err)
	}
	if hasModuleNamed(expanded, train.ModuleName) {
		t.Error("fresh disabled database selected dormant train migrations")
	}
	if runErr := run(baseModules); runErr != nil {
		t.Fatalf("existing baseline disabled migrate: %v", runErr)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("existing baseline disabled backups = %v, want none", backups)
	}
	expanded, err = withDormantTrainMigrations(context.Background(), paths, baseModules)
	if err != nil {
		t.Fatalf("withDormantTrainMigrations baseline: %v", err)
	}
	if hasModuleNamed(expanded, train.ModuleName) {
		t.Error("existing baseline disabled database selected dormant train migrations")
	}

	if runErr := run(enabledModules); runErr != nil {
		t.Fatalf("enabled migrate over baseline: %v", runErr)
	}
	enabledFingerprint := migrateTestFingerprint(t, enabledModules)
	stored, exists, err = readFingerprint(paths.Fingerprint)
	if err != nil || !exists || stored != enabledFingerprint {
		t.Errorf("enabled fingerprint = %q (exists=%v err=%v), want %q", stored, exists, err, enabledFingerprint)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("enabled migrate over baseline backups = %v, want one", backups)
	}
	if runErr := run(enabledModules); runErr != nil {
		t.Fatalf("repeat enabled migrate: %v", runErr)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("repeat enabled migrate backups = %v, want unchanged one", backups)
	}

	expanded, err = withDormantTrainMigrations(context.Background(), paths, baseModules)
	if err != nil {
		t.Fatalf("withDormantTrainMigrations dormant: %v", err)
	}
	if !hasModuleNamed(expanded, train.ModuleName) {
		t.Fatal("recorded shipped train migration did not select dormant train migrations")
	}
	dormantFingerprint := migrateTestFingerprint(t, expanded)
	if dormantFingerprint != enabledFingerprint {
		t.Errorf("dormant fingerprint = %s, want enabled %s", dormantFingerprint, enabledFingerprint)
	}
	baseDeclared, err := declaredMigrations(baseModules)
	if err != nil {
		t.Fatalf("declaredMigrations(base): %v", err)
	}
	var unknownErr *unknownMigrationError
	if checkErr := checkDatabase(context.Background(), paths.Database, baseDeclared); !errors.As(checkErr, &unknownErr) {
		t.Errorf("checkDatabase without dormant train = %v, want unknownMigrationError", checkErr)
	}
	dormantDeclared, err := declaredMigrations(expanded)
	if err != nil {
		t.Fatalf("declaredMigrations(dormant): %v", err)
	}
	if checkErr := checkDatabase(context.Background(), paths.Database, dormantDeclared); checkErr != nil {
		t.Errorf("checkDatabase with dormant train: %v", checkErr)
	}

	if runErr := run(baseModules); runErr != nil {
		t.Fatalf("dormant disabled migrate: %v", runErr)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM dormant_train WHERE id = 1"); got != 1 {
		t.Errorf("dormant_train rows after dormant migrate = %d, want retained 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); got != 1 {
		t.Errorf("dormant train migration rows = %d, want 1", got)
	}
	stored, exists, err = readFingerprint(paths.Fingerprint)
	if err != nil || !exists || stored != enabledFingerprint {
		t.Errorf("dormant fingerprint = %q (exists=%v err=%v), want %q", stored, exists, err, enabledFingerprint)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("dormant migrate backups = %v, want unchanged one", backups)
	}
	if runErr := run(baseModules); runErr != nil {
		t.Fatalf("repeat dormant disabled migrate: %v", runErr)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("repeat dormant migrate backups = %v, want unchanged one", backups)
	}
}

// TestDormantTrainMigrationKeepsUnknownFailure checks unknown train migration
// records still fail as unknown even when a shipped record selects dormant
// train migrations.
func TestDormantTrainMigrationKeepsUnknownFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	shipped := fstest.MapFS{
		"sqlite/0001_train.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE dormant_known (id INTEGER PRIMARY KEY);",
		)},
	}
	future := fstest.MapFS{
		"sqlite/0001_train.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE dormant_known (id INTEGER PRIMARY KEY);",
		)},
		"sqlite/0002_future.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE dormant_future (id INTEGER PRIMARY KEY);",
		)},
	}
	migrateTestOverrideDormantTrain(t, shipped)

	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "train:\n  enabled: false\nobserve:\n  enabled: false\n")
	paths := pathsOf(dataDir)
	if err := migrateTestRunModules(t, configPath, migrateTestFixedModules(core.Module{
		Name:      train.ModuleName,
		Resources: []any{speeddb.Migrations{FS: future}},
	})); err != nil {
		t.Fatalf("future train migrate: %v", err)
	}
	baseModules := []core.Module{{
		Name: "dormant-base",
		Resources: []any{speeddb.Migrations{FS: fstest.MapFS{
			"sqlite/0001_base.sql": &fstest.MapFile{Data: []byte("CREATE TABLE dormant_base (id INTEGER PRIMARY KEY);")},
		}}},
	}}
	expanded, err := withDormantTrainMigrations(context.Background(), paths, baseModules)
	if err != nil {
		t.Fatalf("withDormantTrainMigrations: %v", err)
	}
	if !hasModuleNamed(expanded, train.ModuleName) {
		t.Fatal("shipped train migration record did not select dormant train migrations")
	}
	err = migrateTestRunModules(t, configPath, migrateTestFixedModules(baseModules...))
	var startErr *StartError
	if !errors.As(err, &startErr) || startErr.Kind != StartUnknownMigration {
		t.Fatalf("disabled migrate with unknown future train migration = %v, want StartUnknownMigration", err)
	}
	var unknown *unknownMigrationError
	if !errors.As(err, &unknown) || len(unknown.Unknown) != 1 || unknown.Unknown[0].File != "0002_future.sql" {
		t.Errorf("unknown migration error = %#v, want only 0002_future.sql", unknown)
	}
	if !strings.Contains(err.Error(), "0002_future.sql") {
		t.Errorf("error %q does not name the unknown migration", err)
	}
}

// TestDormantTrainMigrationAppliesPending checks a pending shipped train
// migration applies while train runtime is disabled, with one safety backup
// and the enabled fingerprint, and a repeat run creates no additional backup.
func TestDormantTrainMigrationAppliesPending(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	baseFiles := fstest.MapFS{
		"sqlite/0001_base.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE pending_base (id INTEGER PRIMARY KEY);",
		)},
	}
	trainV1 := fstest.MapFS{
		"sqlite/0001_train.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE pending_train (id INTEGER PRIMARY KEY); INSERT INTO pending_train (id) VALUES (1);",
		)},
	}
	trainV2 := fstest.MapFS{
		"sqlite/0001_train.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE pending_train (id INTEGER PRIMARY KEY); INSERT INTO pending_train (id) VALUES (1);",
		)},
		"sqlite/0002_train_more.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE pending_train_more (id INTEGER PRIMARY KEY); INSERT INTO pending_train_more (id) VALUES (2);",
		)},
	}
	migrateTestOverrideDormantTrain(t, trainV2)
	baseModule := core.Module{Name: "pending-base", Resources: []any{speeddb.Migrations{FS: baseFiles}}}
	trainV1Module := core.Module{Name: train.ModuleName, Resources: []any{speeddb.Migrations{FS: trainV1}}}
	trainV2Module := core.Module{Name: train.ModuleName, Resources: []any{speeddb.Migrations{FS: trainV2}}}

	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "train:\n  enabled: false\nobserve:\n  enabled: false\n")
	paths := pathsOf(dataDir)
	run := func(modules ...core.Module) error {
		return migrateTestRunModules(t, configPath, migrateTestFixedModules(modules...))
	}

	if err := run(baseModule, trainV1Module); err != nil {
		t.Fatalf("initial v1 migrate: %v", err)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("fresh enabled migrate backups = %v, want none", backups)
	}
	if err := run(baseModule); err != nil {
		t.Fatalf("dormant pending migrate: %v", err)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM pending_train_more WHERE id = 2"); got != 1 {
		t.Errorf("pending_train_more rows = %d, want 1", got)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); got != 2 {
		t.Errorf("train migration rows = %d, want 2", got)
	}
	wantFingerprint := migrateTestFingerprint(t, []core.Module{baseModule, trainV2Module})
	stored, exists, err := readFingerprint(paths.Fingerprint)
	if err != nil || !exists || stored != wantFingerprint {
		t.Errorf("pending dormant fingerprint = %q (exists=%v err=%v), want %q", stored, exists, err, wantFingerprint)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("pending dormant migrate backups = %v, want one safety backup", backups)
	}
	if runErr := run(baseModule); runErr != nil {
		t.Fatalf("repeat dormant migrate: %v", runErr)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("repeat dormant migrate backups = %v, want unchanged one", backups)
	}
	stored, exists, err = readFingerprint(paths.Fingerprint)
	if err != nil || !exists || stored != wantFingerprint {
		t.Errorf("repeat dormant fingerprint = %q (exists=%v err=%v), want %q", stored, exists, err, wantFingerprint)
	}
}
