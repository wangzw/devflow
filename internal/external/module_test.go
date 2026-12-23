package external

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

var testModuleNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func newTestModule(t *testing.T) *module {
	t.Helper()
	handle := dbtest.Open(t, Module(Options{}))
	return newModule(Options{
		Clock:        testclock.New(testModuleNow),
		PollInterval: time.Minute,
	}, handle)
}

// TestModuleDeclaration checks the module's name, dependencies, provision,
// migration resource and constructed module fields.
func TestModuleDeclaration(t *testing.T) {
	t.Parallel()

	m := Module(Options{})
	if ModuleName != "external" || m.Name != ModuleName {
		t.Fatalf("ModuleName = %q, module name = %q, want %q", ModuleName, m.Name, "external")
	}
	wantRequires := []core.Requirement{
		{Token: (*speeddb.Database)(nil)},
		{Token: (*speedlog.Logger)(nil), Optional: true},
	}
	if !reflect.DeepEqual(m.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", m.Requires, wantRequires)
	}
	wantProvides := []core.Provision{
		{Token: (*Service)(nil)},
		{Token: (*worker.Idler)(nil)},
	}
	if !reflect.DeepEqual(m.Provides, wantProvides) {
		t.Errorf("Provides = %#v, want %#v", m.Provides, wantProvides)
	}
	if m.New == nil {
		t.Error("New is nil")
	}
	if m.Start == nil {
		t.Error("Start is nil")
	}
	if m.Stop == nil {
		t.Error("Stop is nil")
	}
	if len(m.Resources) != 1 {
		t.Fatalf("len(Resources) = %d, want 1", len(m.Resources))
	}
	migrations, ok := m.Resources[0].(speeddb.Migrations)
	if !ok || migrations.FS == nil {
		t.Fatalf("Resources[0] = %#v, want db.Migrations with a filesystem", m.Resources[0])
	}
	for _, name := range []string{
		"sqlite/0001_projects.sql",
		"sqlite/0002_observation.sql",
		"sqlite/0003_issue_metadata.sql",
		"sqlite/0004_external_issue_comments.sql",
		"sqlite/0005_external_ci_history.sql",
		"sqlite/0006_external_ci_upgrade_seed.sql",
	} {
		if _, err := fs.Stat(migrations.FS, name); err != nil {
			t.Errorf("migration file %s is missing: %v", name, err)
		}
	}

	clk := testclock.New(testModuleNow)
	constructed := newModule(Options{Clock: clk, PollInterval: 2 * time.Minute}, nil)
	if constructed.db != nil {
		t.Errorf("newModule stored db = %v, want nil", constructed.db)
	}
	if constructed.clock != clk {
		t.Errorf("newModule stored clock = %v, want %v", constructed.clock, clk)
	}
	if constructed.pollInterval != 2*time.Minute {
		t.Errorf("newModule stored pollInterval = %v, want %v", constructed.pollInterval, 2*time.Minute)
	}
	if constructed.slots != 4 {
		t.Errorf("newModule stored slots = %d, want 4", constructed.slots)
	}
}

// TestModuleTables checks that the migration creates projects, clones and
// external_issue_comments with the expected columns, primary keys and
// constraints.
func TestModuleTables(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	want := map[string][]string{
		"projects":                {"id", "repo_id", "name", "target", "baseline", "clone", "registered_at"},
		"clones":                  {"project_id", "path", "registered_by_user"},
		"external_issue_comments": {"project_id", "comment_id", "issue", "created_at", "seq"},
	}
	for table, wantColumns := range want {
		if !m.db.Migrator().HasTable(table) {
			t.Fatalf("table %q was not created", table)
		}
		got := testTableColumns(t, m.db, table)
		if !reflect.DeepEqual(got, wantColumns) {
			t.Errorf("columns of %s = %v, want %v", table, got, wantColumns)
		}
	}

	if got := testTablePrimaryKey(t, m.db, "projects"); !reflect.DeepEqual(got, []string{"id"}) {
		t.Errorf("primary key of projects = %v, want [id]", got)
	}
	if got := testTablePrimaryKey(t, m.db, "clones"); !reflect.DeepEqual(got, []string{"project_id", "path"}) {
		t.Errorf("primary key of clones = %v, want [project_id path]", got)
	}
	if got := testTablePrimaryKey(t, m.db, "external_issue_comments"); !reflect.DeepEqual(got, []string{"project_id", "comment_id"}) {
		t.Errorf("primary key of external_issue_comments = %v, want [project_id comment_id]", got)
	}
}

// TestModuleConstraints checks repo_id and name uniqueness, case-insensitive
// name uniqueness, AUTOINCREMENT ids, clone path uniqueness across projects and
// the foreign key.
func TestModuleConstraints(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	insertProject := func(repoID int64, name string) error {
		return m.db.Exec(
			`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, 'main', 'base', '/repo', ?)`,
			repoID, name, testModuleNow,
		).Error
	}
	if err := insertProject(100, "Example/App"); err != nil {
		t.Fatalf("insert first project: %v", err)
	}
	if err := insertProject(100, "Other/Repo"); err == nil {
		t.Error("inserting a duplicate repo_id succeeded")
	}
	if err := insertProject(101, "example/app"); err == nil {
		t.Error("inserting a case-insensitive duplicate name succeeded")
	}
	if err := insertProject(102, "zeta/z"); err != nil {
		t.Fatalf("insert second project: %v", err)
	}

	var firstID, secondID ProjectID
	if err := m.db.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 100).Row().Scan(&firstID); err != nil {
		t.Fatalf("read first project id: %v", err)
	}
	if err := m.db.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 102).Row().Scan(&secondID); err != nil {
		t.Fatalf("read second project id: %v", err)
	}
	if err := m.db.Exec(`DELETE FROM projects WHERE id = ?`, secondID).Error; err != nil {
		t.Fatalf("delete second project: %v", err)
	}
	if err := insertProject(103, "gamma/g"); err != nil {
		t.Fatalf("insert third project: %v", err)
	}
	var thirdID ProjectID
	if err := m.db.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 103).Row().Scan(&thirdID); err != nil {
		t.Fatalf("read third project id: %v", err)
	}
	if thirdID <= secondID {
		t.Errorf("new project id = %d, want greater than deleted id %d", thirdID, secondID)
	}

	if err := m.db.Exec(`INSERT INTO clones (project_id, path, registered_by_user) VALUES (9999, '/missing', 0)`).Error; err == nil {
		t.Error("inserting a clone for a missing project succeeded")
	}
	insertClone := func(projectID ProjectID, path string) error {
		return m.db.Exec(
			`INSERT INTO clones (project_id, path, registered_by_user) VALUES (?, ?, 0)`,
			projectID, path,
		).Error
	}
	if err := insertClone(firstID, "/clone"); err != nil {
		t.Fatalf("insert clone: %v", err)
	}
	if err := insertClone(firstID, "/clone"); err == nil {
		t.Error("inserting a duplicate clone path for the same project succeeded")
	}
	if err := insertClone(thirdID, "/clone"); err == nil {
		t.Error("inserting the same clone path for another project succeeded")
	}
}

// TestModuleRegistry checks that the speed registry builds the module and
// resolves it through (*Service)(nil).
func TestModuleRegistry(t *testing.T) {
	t.Parallel()

	handle := newTestModule(t).db
	clk := testclock.New(testModuleNow)
	o := Options{
		Clock:        clk,
		PollInterval: 3 * time.Minute,
		GitHubAPI:    "http://127.0.0.1:1",
		GH:           "/bin/gh",
		Git:          "/bin/git",
	}
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-external-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Supply(externalModuleTestDB{handle: handle}, "test-external-db")
	reg.Register(Module(o))

	var (
		got    Service
		idlers []worker.Idler
	)
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{ModuleName},
		Action: func(_ context.Context, r *core.Registry) error {
			var resolveErr error
			got, resolveErr = core.Resolve[Service](r)
			if resolveErr != nil {
				return resolveErr
			}
			idlers = core.ResolveAll[worker.Idler](r)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("drive registry: %v", err)
	}
	m, ok := got.(*module)
	if !ok {
		t.Fatalf("resolved service = %T, want *module", got)
	}
	if len(idlers) != 1 || idlers[0] != m {
		t.Errorf("ResolveAll[worker.Idler] = %v, want only the external module instance", idlers)
	}
	if m.db != handle {
		t.Errorf("resolved module db = %v, want %v", m.db, handle)
	}
	if m.clock != clk {
		t.Errorf("resolved module clock = %v, want %v", m.clock, clk)
	}
	if m.pollInterval != o.PollInterval {
		t.Errorf("resolved module pollInterval = %v, want %v", m.pollInterval, o.PollInterval)
	}
}

// TestModuleNewRegistersReadParts checks that Module.New registers the remote
// and clone parts with matching sources.
func TestModuleNewRegistersReadParts(t *testing.T) {
	t.Parallel()

	handle := newTestModule(t).db
	o := Options{
		Clock:        testclock.New(testModuleNow),
		PollInterval: time.Minute,
		GitHubAPI:    "http://127.0.0.1:1",
		GH:           "/bin/gh",
		Git:          "/bin/git",
	}
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-external-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Supply(externalModuleTestDB{handle: handle}, "test-external-db")
	reg.Register(Module(o))

	var got Service
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{ModuleName},
		Action: func(_ context.Context, r *core.Registry) error {
			var resolveErr error
			got, resolveErr = core.Resolve[Service](r)
			return resolveErr
		},
	})
	if err != nil {
		t.Fatalf("drive registry: %v", err)
	}
	m, ok := got.(*module)
	if !ok {
		t.Fatalf("resolved service = %T, want *module", got)
	}
	want := []struct {
		name   string
		source Source
	}{
		{name: "remote", source: SourceRemote},
		{name: "clone", source: SourceClone},
	}
	for _, expected := range want {
		found := 0
		for _, p := range m.parts {
			if p.name != expected.name {
				continue
			}
			found++
			if p.source != expected.source {
				t.Errorf("%s part source = %q, want %q", expected.name, p.source, expected.source)
			}
			if p.read == nil {
				t.Errorf("%s part read is nil", expected.name)
			}
		}
		if found != 1 {
			t.Errorf("%s parts = %d, want 1 (parts = %+v)", expected.name, found, m.parts)
		}
	}
}

type externalModuleTestDB struct {
	handle *gorm.DB
}

func (d externalModuleTestDB) DB() *gorm.DB {
	return d.handle
}

func (d externalModuleTestDB) Dialect() speeddb.Dialect {
	return speeddb.SQLite
}

func (d externalModuleTestDB) BlindIndex(plaintext string) string {
	return plaintext
}

func (d externalModuleTestDB) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("externalModuleTestDB.Open is not used")
}

type externalModuleTestRedaction struct {
	mu       sync.Mutex
	patterns []externalModuleTestPattern
}

type externalModuleTestPattern struct {
	name  string
	match speedlog.Matcher
}

func (*externalModuleTestRedaction) AddKeys(...string) {}

func (r *externalModuleTestRedaction) AddPattern(name string, match speedlog.Matcher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.patterns = append(r.patterns, externalModuleTestPattern{name: name, match: match})
}

func (r *externalModuleTestRedaction) snapshot() []externalModuleTestPattern {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]externalModuleTestPattern(nil), r.patterns...)
}

type externalModuleTestLogProvider struct {
	logger    *slog.Logger
	redaction *externalModuleTestRedaction
}

func (p *externalModuleTestLogProvider) Named(string) *slog.Logger {
	if p.logger != nil {
		return p.logger
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func (p *externalModuleTestLogProvider) Redaction() speedlog.Redaction {
	return p.redaction
}

func driveExternalModuleNew(t *testing.T, handle *gorm.DB, logger speedlog.Logger) {
	t.Helper()
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-external-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Supply(externalModuleTestDB{handle: handle}, "test-external-db")
	if logger != nil {
		reg.Register(core.Module{
			Name:     "test-external-log",
			Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		})
		reg.Supply(logger, "test-external-log")
	}
	reg.Register(Module(Options{
		Clock:        testclock.New(testModuleNow),
		PollInterval: time.Minute,
		GitHubAPI:    "http://127.0.0.1:1",
		GH:           "/bin/gh",
		Git:          "/bin/git",
	}))
	if err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{ModuleName},
	}); err != nil {
		t.Fatalf("drive registry: %v", err)
	}
}

// TestModuleRegistersGitHubTokenRedaction checks Module.New registers the fixed
// GitHub token-shape rule once per Redaction instance and skips a missing
// logger or nil redaction.
func TestModuleRegistersGitHubTokenRedaction(t *testing.T) {
	t.Parallel()

	handle := newTestModule(t).db
	capture := &externalModuleTestRedaction{}
	provider := &externalModuleTestLogProvider{redaction: capture}
	driveExternalModuleNew(t, handle, provider)
	driveExternalModuleNew(t, handle, provider)

	patterns := capture.snapshot()
	if len(patterns) != 1 {
		t.Fatalf("AddPattern calls = %d, want 1", len(patterns))
	}
	if patterns[0].name != "github-token-shape" {
		t.Errorf("pattern name = %q, want github-token-shape", patterns[0].name)
	}
	if patterns[0].match == nil {
		t.Fatal("pattern matcher = nil")
	}
	const prefix = "token "
	for _, token := range []string{"ghp_abc123", "gho_abc123", "ghu_abc123", "ghs_abc123", "ghr_abc123", "github_pat_abc_123"} {
		value := prefix + token + " end"
		spans := patterns[0].match(value)
		want := speedlog.Span{Start: len(prefix), End: len(prefix) + len(token)}
		if len(spans) != 1 || spans[0] != want {
			t.Errorf("matcher(%q) = %v, want %v", value, spans, want)
		}
	}
	if spans := patterns[0].match("ghx_abc github_pat"); len(spans) != 0 {
		t.Errorf("matcher on non-token text = %v, want none", spans)
	}

	other := &externalModuleTestRedaction{}
	driveExternalModuleNew(t, handle, &externalModuleTestLogProvider{redaction: other})
	if got := len(other.snapshot()); got != 1 {
		t.Errorf("distinct Redaction AddPattern calls = %d, want 1", got)
	}

	driveExternalModuleNew(t, handle, nil)
	driveExternalModuleNew(t, handle, &externalModuleTestLogProvider{})
}

// TestModulePlaceholders checks that unimplemented service methods report an
// internal error naming the method, and that Subscribe returns fresh channels.
func TestModulePlaceholders(t *testing.T) {
	t.Parallel()

	m := &module{}
	cases := []struct {
		name string
		call func() error
	}{}
	for _, tc := range cases {
		err := tc.call()
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.Internal {
			t.Errorf("%s error code = %q, %v; want internal", tc.name, code, ok)
		}
		var appErr *apperr.Error
		if !errors.As(err, &appErr) {
			t.Errorf("%s error = %v, want *apperr.Error", tc.name, err)
			continue
		}
		if !strings.Contains(appErr.Detail, tc.name) || !strings.Contains(appErr.Detail, "not implemented yet") {
			t.Errorf("%s detail = %q, want method name and not implemented yet", tc.name, appErr.Detail)
		}
	}

	first := m.Subscribe()
	second := m.Subscribe()
	if first == nil || cap(first) != 1 {
		t.Errorf("Subscribe() = %v with capacity %d, want non-nil capacity 1", first, cap(first))
	}
	if first == second {
		t.Error("Subscribe returned the same channel twice")
	}
	select {
	case _, open := <-first:
		t.Errorf("Subscribe channel delivered or closed (open=%v)", open)
	default:
	}
}

func testTableColumns(t *testing.T, db *gorm.DB, table string) []string {
	t.Helper()
	rows, err := db.Raw("PRAGMA table_info(" + table + ")").Rows()
	if err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal any
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan column of %s: %v", table, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	return names
}

func testTablePrimaryKey(t *testing.T, db *gorm.DB, table string) []string {
	t.Helper()
	rows, err := db.Raw("PRAGMA table_info(" + table + ")").Rows()
	if err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	defer rows.Close()
	type keyed struct {
		order int
		name  string
	}
	var keys []keyed
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal any
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan column of %s: %v", table, err)
		}
		if pk > 0 {
			keys = append(keys, keyed{order: pk, name: name})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	slices.SortFunc(keys, func(a, b keyed) int {
		return a.order - b.order
	})
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	return names
}
