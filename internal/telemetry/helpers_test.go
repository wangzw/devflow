package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var telemetryTestDBTemplateDir string

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	dir, err := os.MkdirTemp("", "devflow-telemetry-test-db-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "telemetry tests: creating database template directory: %v\n", err)
		os.Exit(1)
	}
	telemetryTestDBTemplateDir = dir
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "telemetry tests: removing database template directory: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

func readMigrationFiles() (map[string]string, error) {
	entries, err := os.ReadDir(filepath.Join("migrations", "sqlite"))
	if err != nil {
		return nil, fmt.Errorf("read migration directory: %w", err)
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join("migrations", "sqlite", entry.Name()))
		if readErr != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), readErr)
		}
		files[entry.Name()] = string(data)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no migration files found")
	}
	return files, nil
}

func loadMigrationFiles(t testing.TB) map[string]string {
	t.Helper()
	files, err := readMigrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func telemetryTestMigrationsModule(files map[string]string) core.Module {
	fsys := make(fstest.MapFS, len(files))
	for name, body := range files {
		fsys["sqlite/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return core.Module{
		Name:      dbtest.MigrationsModule,
		Resources: []any{speeddb.Migrations{FS: fsys}},
	}
}

var (
	telemetryTestDBTemplateOnce sync.Once
	telemetryTestDBTemplate     *dbtest.Template
	telemetryTestDBTemplateErr  error
)

func telemetryTestDB(t testing.TB) *dbtest.Template {
	t.Helper()
	telemetryTestDBTemplateOnce.Do(func() {
		files, err := readMigrationFiles()
		if err != nil {
			telemetryTestDBTemplateErr = err
			return
		}
		telemetryTestDBTemplate, telemetryTestDBTemplateErr = dbtest.NewTemplate(
			t,
			telemetryTestDBTemplateDir,
			telemetryTestMigrationsModule(files),
		)
	})
	if telemetryTestDBTemplateErr != nil {
		t.Fatalf("prepare telemetry test database template: %v", telemetryTestDBTemplateErr)
	}
	return telemetryTestDBTemplate
}

func openTelemetryTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return telemetryTestDB(t).Open(t, telemetryTestMigrationsModule(loadMigrationFiles(t)))
}

func openTelemetryTestDBWithFault(t *testing.T) (*gorm.DB, *dbtest.WriteFault) {
	t.Helper()
	fault := dbtest.NewWriteFault()
	module := core.Module{
		Name:      "test-telemetry-fault",
		Resources: []any{fault.Plugin()},
	}
	return telemetryTestDB(t).Open(t, telemetryTestMigrationsModule(loadMigrationFiles(t)), module), fault
}

func openTelemetryLedgerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return dbtest.Open(t, dbtest.Migrations(t, loadMigrationFiles(t)), ledger.Module(ledger.Options{}))
}

type ledgerTestDB struct {
	handle *gorm.DB
}

func (d ledgerTestDB) DB() *gorm.DB           { return d.handle }
func (ledgerTestDB) Dialect() speeddb.Dialect { return speeddb.SQLite }
func (ledgerTestDB) BlindIndex(string) string { return "" }
func (ledgerTestDB) Open(context.Context, string) (*gorm.DB, error) {
	return nil, fmt.Errorf("ledger test: Open is not used")
}

type ledgerTestExternal struct {
	external.Service
}

func (ledgerTestExternal) Get(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
	return external.Project{ID: id, Name: "example/app"}, nil
}

func (ledgerTestExternal) Find(_ *gorm.DB, name string) (external.Project, error) {
	return external.Project{ID: 1, Name: name}, nil
}

func (ledgerTestExternal) ChangeSize(context.Context, external.ProjectID, string, string) (external.Size, error) {
	return external.Size{}, nil
}

func (ledgerTestExternal) ChangeIdentity(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
	return external.ChangeIdentity{}, nil
}

type ledgerTestSessions struct {
	session.Service
}

func (ledgerTestSessions) Require(context.Context, *gorm.DB) (session.Caller, error) {
	return session.Caller{
		Session: session.Session{ID: 1, Name: "engineer-ledger", Project: 1},
		Key:     "ledger-test-key",
	}, nil
}

func (ledgerTestSessions) ProjectOf(context.Context, *gorm.DB, string) (external.Project, error) {
	return external.Project{ID: 1, Name: "example/app"}, nil
}

func (ledgerTestSessions) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func (ledgerTestSessions) Names(_ *gorm.DB, ids []session.SessionID) (map[session.SessionID]string, error) {
	out := make(map[session.SessionID]string, len(ids))
	for _, id := range ids {
		if id == 1 {
			out[id] = "engineer-ledger"
		}
	}
	return out, nil
}

type ledgerTestEndpoint struct {
	routes map[string]gin.HandlerFunc
}

func (e *ledgerTestEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	if e.routes == nil {
		e.routes = make(map[string]gin.HandlerFunc)
	}
	e.routes[method+" "+path] = handlers[len(handlers)-1]
}

func (*ledgerTestEndpoint) Use(speedhttp.Middleware) {}
func (*ledgerTestEndpoint) Accepting() bool          { return true }

type ledgerTestRouter struct {
	endpoint *ledgerTestEndpoint
}

func (r *ledgerTestRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	if name != "api" {
		return nil, fmt.Errorf("ledger test: unknown endpoint %q", name)
	}
	if r.endpoint == nil {
		r.endpoint = &ledgerTestEndpoint{}
	}
	return r.endpoint, nil
}

func (*ledgerTestRouter) Endpoints() []string { return []string{"api"} }

func supplyLedgerTest(reg *core.Registry, name string, token, instance any) {
	reg.Register(core.Module{
		Name:     name,
		Provides: []core.Provision{{Token: token}},
	})
	reg.Supply(instance, name)
}

func newLedgerTestRoutes(t *testing.T, handle *gorm.DB) map[string]gin.HandlerFunc {
	t.Helper()
	router := &ledgerTestRouter{}
	reg := core.New()
	supplyLedgerTest(reg, "ledger-test-db", (*speeddb.Database)(nil), ledgerTestDB{handle: handle})
	supplyLedgerTest(reg, "ledger-test-router", (*speedhttp.Router)(nil), router)
	supplyLedgerTest(reg, "ledger-test-external", (*external.Service)(nil), ledgerTestExternal{})
	supplyLedgerTest(reg, "ledger-test-session", (*session.Service)(nil), ledgerTestSessions{})
	mod := ledger.Module(ledger.Options{})
	instance, err := mod.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("ledger module New: %v", err)
	}
	if err := mod.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("ledger module Init: %v", err)
	}
	if router.endpoint == nil {
		t.Fatal("ledger module Init registered no routes")
	}
	return router.endpoint.routes
}

func callLedgerTestRoute(t *testing.T, routes map[string]gin.HandlerFunc, suffix string, body any) (int, []byte) {
	t.Helper()
	var handler gin.HandlerFunc
	for key, candidate := range routes {
		if strings.HasSuffix(key, suffix) {
			handler = candidate
			break
		}
	}
	if handler == nil {
		t.Fatalf("ledger route %q not found in %v", suffix, routes)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode ledger request %q: %v", suffix, err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1"+suffix, bytes.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = request
	handler(ctx)
	return recorder.Code, recorder.Body.Bytes()
}

func installTelemetryWriteFailure(t *testing.T, handle *gorm.DB) func() {
	t.Helper()
	var tables []string
	if err := handle.Raw(
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'telemetry_%' ORDER BY name`,
	).Scan(&tables).Error; err != nil {
		t.Fatalf("list telemetry tables: %v", err)
	}
	triggers := make([]string, 0, len(tables)*2)
	for i, table := range tables {
		for j, operation := range []string{"INSERT", "UPDATE"} {
			name := fmt.Sprintf("test_fail_telemetry_%d_%d", i, j)
			query := fmt.Sprintf(
				`CREATE TRIGGER %s BEFORE %s ON "%s" BEGIN SELECT RAISE(ABORT, 'injected telemetry write failure'); END`,
				name, operation, table,
			)
			if err := handle.Exec(query).Error; err != nil {
				t.Fatalf("create telemetry failure trigger %s: %v", name, err)
			}
			triggers = append(triggers, name)
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for _, name := range triggers {
				if err := handle.Exec("DROP TRIGGER " + name).Error; err != nil {
					t.Fatalf("drop telemetry failure trigger %s: %v", name, err)
				}
			}
		})
	}
}

func storeBatch(t testing.TB, db *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error) {
	t.Helper()
	var result WriteResult
	err := dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
		var storeErr error
		result, storeErr = StoreBatch(tx, batch, cached)
		return storeErr
	})
	return result, err
}

func mustStoreBatch(t testing.TB, db *gorm.DB, batch Batch, cached map[string]RunID) WriteResult {
	t.Helper()
	result, err := storeBatch(t, db, batch, cached)
	if err != nil {
		t.Fatalf("StoreBatch: %v", err)
	}
	return result
}

func mustWhitelistEvent(t testing.TB, record LogRecord) Event {
	t.Helper()
	event, kept := WhitelistEvent(record)
	if !kept {
		t.Fatalf("WhitelistEvent(%q) not kept", record.Name)
	}
	return event
}

func mustWhitelistPoint(t testing.TB, record MetricPoint) Point {
	t.Helper()
	point, kept := WhitelistPoint(record)
	if !kept {
		t.Fatalf("WhitelistPoint(%q) not kept", record.Name)
	}
	return point
}

func makeBatchEvent(t testing.TB, key string, sid session.SessionID, receivedAt time.Time, name string, sequence int64, at time.Time, attrs map[string]AttributeValue) BatchEvent {
	t.Helper()
	return BatchEvent{
		Key:        key,
		SessionID:  sid,
		ReceivedAt: receivedAt,
		Event: mustWhitelistEvent(t, LogRecord{
			Name:     name,
			Sequence: sequence,
			At:       at,
			Attrs:    attrs,
		}),
	}
}

func makeBatchPoint(t testing.TB, key string, sid session.SessionID, receivedAt time.Time, metric string, startAt, at time.Time, value float64, attrs map[string]AttributeValue) BatchPoint {
	t.Helper()
	return BatchPoint{
		Key:        key,
		SessionID:  sid,
		ReceivedAt: receivedAt,
		Point: mustWhitelistPoint(t, MetricPoint{
			Name:    metric,
			StartAt: startAt,
			At:      at,
			Value:   value,
			Attrs:   attrs,
		}),
	}
}

type fakeChangeCall struct {
	After int64
	Limit int
}

type fakeLedger struct {
	ledger.Service
	mu                sync.Mutex
	links             []ledger.AgentLink
	changes           []ledger.Change
	agentLinkFilters  []ledger.LinkFilter
	changeCalls       []fakeChangeCall
	agentLinkFailures []error
	changeFailures    []error

	agentLinksEnter   chan struct{}
	agentLinksRelease chan struct{}
	agentLinksHookErr error
}

func newFakeLedger() *fakeLedger { return &fakeLedger{} }

func (f *fakeLedger) setLinks(links []ledger.AgentLink) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.links = append([]ledger.AgentLink(nil), links...)
}

func (f *fakeLedger) setChanges(changes []ledger.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append([]ledger.Change(nil), changes...)
	sort.Slice(f.changes, func(i, j int) bool { return f.changes[i].Seq < f.changes[j].Seq })
}

func (f *fakeLedger) failNextAgentLinks(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentLinkFailures = append(f.agentLinkFailures, err)
}

func (f *fakeLedger) blockNextAgentLinks(entered, release chan struct{}, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentLinksEnter = entered
	f.agentLinksRelease = release
	f.agentLinksHookErr = err
}

func (f *fakeLedger) failNextChanges(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changeFailures = append(f.changeFailures, err)
}

func (f *fakeLedger) agentLinkFilterSnapshot() []ledger.LinkFilter {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ledger.LinkFilter(nil), f.agentLinkFilters...)
}

func (f *fakeLedger) changeCallSnapshot() []fakeChangeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeChangeCall(nil), f.changeCalls...)
}

func (f *fakeLedger) AgentLinks(_ *gorm.DB, filter ledger.LinkFilter) ([]ledger.AgentLink, error) {
	f.mu.Lock()
	f.agentLinkFilters = append(f.agentLinkFilters, filter)
	var fail error
	if len(f.agentLinkFailures) > 0 {
		fail = f.agentLinkFailures[0]
		f.agentLinkFailures = f.agentLinkFailures[1:]
	}
	enter, release, hookErr := f.agentLinksEnter, f.agentLinksRelease, f.agentLinksHookErr
	f.agentLinksEnter, f.agentLinksRelease, f.agentLinksHookErr = nil, nil, nil
	links := append([]ledger.AgentLink(nil), f.links...)
	f.mu.Unlock()
	if enter != nil {
		close(enter)
		<-release
		return nil, hookErr
	}
	if fail != nil {
		return nil, fail
	}
	out := make([]ledger.AgentLink, 0, len(links))
	for _, link := range links {
		if filter.Active && !link.RemovedAt.IsZero() {
			continue
		}
		if filter.Project != 0 && link.Project != filter.Project {
			continue
		}
		if filter.Kind != "" && link.Kind != filter.Kind {
			continue
		}
		if filter.Ref != "" && link.Ref != filter.Ref {
			continue
		}
		if filter.ID != 0 && link.ID != filter.ID {
			continue
		}
		if len(filter.Items) > 0 {
			found := false
			for _, item := range filter.Items {
				if item == link.Item {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, link)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeLedger) Changes(_ *gorm.DB, after int64, limit int) ([]ledger.Change, error) {
	f.mu.Lock()
	f.changeCalls = append(f.changeCalls, fakeChangeCall{After: after, Limit: limit})
	var fail error
	if len(f.changeFailures) > 0 {
		fail = f.changeFailures[0]
		f.changeFailures = f.changeFailures[1:]
	}
	changes := append([]ledger.Change(nil), f.changes...)
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	if limit <= 0 {
		return nil, fmt.Errorf("telemetry test: Changes limit %d must be positive", limit)
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Seq < changes[j].Seq })
	out := make([]ledger.Change, 0, limit)
	for _, change := range changes {
		if change.Seq <= after {
			continue
		}
		out = append(out, change)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
