package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

func init() {
	gin.SetMode(gin.TestMode)
}

type moduleExternal struct {
	*dataFakeExternal
}

// Find matches the external.Find contract on unknown projects by listing the
// registered project names.
func (f *moduleExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	f.log.add("external.Find", tx)
	f.findNames = append(f.findNames, name)
	if f.errFind != nil {
		return external.Project{}, f.errFind
	}
	for _, p := range f.projects {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	names := make([]string, 0, len(f.projects))
	for _, p := range f.projects {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return external.Project{}, apperr.New(apperr.UnknownProject, "no projects registered")
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "available projects: %s", strings.Join(names, ", "))
}

type moduleCountingClock struct {
	inner clock.Clock
	mu    sync.Mutex
	calls int
}

func (c *moduleCountingClock) Now() time.Time {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.inner.Now()
}

func (c *moduleCountingClock) After(d time.Duration) <-chan time.Time {
	return c.inner.After(d)
}

func (c *moduleCountingClock) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type moduleFakeDatabase struct {
	handle *gorm.DB
}

func (d *moduleFakeDatabase) DB() *gorm.DB             { return d.handle }
func (d *moduleFakeDatabase) Dialect() db.Dialect      { return db.SQLite }
func (d *moduleFakeDatabase) BlindIndex(string) string { return "" }
func (d *moduleFakeDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("unused")
}

type moduleFakeRoute struct {
	method   string
	path     string
	handlers []gin.HandlerFunc
}

type moduleFakeEndpoint struct {
	routes []moduleFakeRoute
	uses   []speedhttp.Middleware
}

func (e *moduleFakeEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.routes = append(e.routes, moduleFakeRoute{
		method:   method,
		path:     path,
		handlers: append([]gin.HandlerFunc(nil), handlers...),
	})
}

func (e *moduleFakeEndpoint) Use(mw speedhttp.Middleware) {
	e.uses = append(e.uses, mw)
}

func (e *moduleFakeEndpoint) Accepting() bool { return true }

type moduleFakeRouter struct {
	endpoints map[string]*moduleFakeEndpoint
}

func (r *moduleFakeRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	endpoint, ok := r.endpoints[name]
	if !ok {
		return nil, fmt.Errorf("endpoint %q not found", name)
	}
	return endpoint, nil
}

func (r *moduleFakeRouter) Endpoints() []string {
	names := make([]string, 0, len(r.endpoints))
	for name := range r.endpoints {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func moduleTestRegistry(t *testing.T, f *dataFixture, router speedhttp.Router, omit ...string) *core.Registry {
	t.Helper()
	reg := core.New()
	skipped := make(map[string]bool, len(omit))
	for _, name := range omit {
		skipped[name] = true
	}
	add := func(name string, token, instance any) {
		if skipped[name] {
			return
		}
		reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
		reg.Supply(instance, name)
	}
	add("test-db", (*db.Database)(nil), &moduleFakeDatabase{handle: f.db})
	add("test-router", (*speedhttp.Router)(nil), router)
	add("test-external", (*external.Service)(nil), f.reader.external)
	add("test-session", (*session.Service)(nil), f.reader.session)
	add("test-ledger", (*ledger.Service)(nil), f.reader.ledger)
	add("test-reconcile", (*reconcile.Service)(nil), f.reader.reconcile)
	add("test-telemetry", (*telemetry.Service)(nil), f.reader.telemetry)
	add("test-notify", (*notify.Service)(nil), f.reader.notify)
	return reg
}

func moduleTestRouter() (*moduleFakeRouter, *moduleFakeEndpoint) {
	api := &moduleFakeEndpoint{}
	return &moduleFakeRouter{endpoints: map[string]*moduleFakeEndpoint{"api": api}}, api
}

func moduleEngine(m *module) *gin.Engine {
	engine := gin.New()
	engine.GET(dashboardPath, m.handle)
	return engine
}

func moduleGet(t *testing.T, engine *gin.Engine, target string, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func moduleAssertNoStore(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
}

func moduleAssertSingleTx(t *testing.T, f *dataFixture) *gorm.DB {
	t.Helper()
	calls := f.log.snapshot()
	if len(calls) == 0 {
		t.Fatal("no lower service calls recorded")
	}
	tx := calls[0].tx
	if tx == nil || tx == f.db {
		t.Fatalf("first call used %p, want a transaction handle", tx)
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		t.Errorf("lower service call used %T, want a transaction", tx.Statement.ConnPool)
	}
	for _, call := range calls {
		if call.tx != tx {
			t.Errorf("%s used tx %p, want %p", call.method, call.tx, tx)
		}
	}
	return tx
}

func moduleDecode(t *testing.T, rec *httptest.ResponseRecorder) response {
	t.Helper()
	var resp response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return resp
}

type moduleProblemBody struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func moduleDecodeProblem(t *testing.T, rec *httptest.ResponseRecorder) moduleProblemBody {
	t.Helper()
	var problem moduleProblemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	return problem
}

func moduleAssertNoSections(t *testing.T, body []byte) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode body %q: %v", string(body), err)
	}
	for _, key := range []string{"now", "projects", "waiting", "active", "anomalies", "anomaly_summary", "stats", "finished", "decisions", "sessions", "shelved_changes"} {
		if _, ok := raw[key]; ok {
			t.Errorf("response contains section %q: %s", key, string(body))
		}
	}
}

func moduleAssertTopLevelKeys(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode body %q: %v", string(body), err)
	}
	want := []string{"now", "projects", "waiting", "active", "anomalies", "anomaly_summary", "stats", "finished", "decisions", "sessions", "shelved_changes"}
	if len(raw) != len(want) {
		t.Errorf("top-level keys = %d, want %d: %s", len(raw), len(want), string(body))
	}
	for _, key := range want {
		if _, ok := raw[key]; !ok {
			t.Errorf("top-level key %q is missing", key)
		}
	}
	return raw
}

func moduleDate(at time.Time) string {
	return at.In(time.Local).Format("2006-01-02")
}

// TestModuleDescriptor checks the exported module name, options, dependency
// tokens and lifecycle callbacks.
func TestModuleDescriptor(t *testing.T) {
	t.Parallel()

	if ModuleName != "dashboard" {
		t.Fatalf("ModuleName = %q, want %q", ModuleName, "dashboard")
	}
	clk := testclock.New(dataNow)
	desc := Module(Options{Clock: clk})
	if desc.Name != ModuleName {
		t.Errorf("Name = %q, want %q", desc.Name, ModuleName)
	}
	wantRequires := []core.Requirement{
		{Token: (*db.Database)(nil)},
		{Token: (*speedhttp.Router)(nil)},
		{Token: (*external.Service)(nil)},
		{Token: (*session.Service)(nil)},
		{Token: (*ledger.Service)(nil)},
		{Token: (*reconcile.Service)(nil)},
		{Token: (*telemetry.Service)(nil)},
		{Token: (*notify.Service)(nil)},
		{Token: (*train.CheckDurationReader)(nil), Optional: true},
	}
	if !reflect.DeepEqual(desc.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", desc.Requires, wantRequires)
	}
	if len(desc.Provides) != 0 {
		t.Errorf("Provides = %#v, want empty", desc.Provides)
	}
	if len(desc.Resources) != 0 {
		t.Errorf("Resources = %#v, want empty", desc.Resources)
	}
	for name, set := range map[string]bool{
		"Prepare": desc.Prepare != nil,
		"Migrate": desc.Migrate != nil,
		"Start":   desc.Start != nil,
		"Serve":   desc.Serve != nil,
		"Stop":    desc.Stop != nil,
		"Close":   desc.Close != nil,
	} {
		if set {
			t.Errorf("%s is set, want nil", name)
		}
	}
	if desc.New == nil || desc.Init == nil {
		t.Fatal("New and Init must be set")
	}
}

// TestModuleCallbacks checks New resolves the eight dependencies and the optional check duration reader, and Init
// registers GET /api/v1/dashboard, GET /api/v1/replay and
// GET /api/v1/replay/telemetry on the api endpoint.
func TestModuleCallbacks(t *testing.T) {
	t.Parallel()

	clk := &moduleCountingClock{inner: testclock.New(dataNow)}
	desc := Module(Options{Clock: clk})
	f := newScopeFixture(t)
	router, api := moduleTestRouter()
	reg := moduleTestRegistry(t, f, router)

	instance, err := desc.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("New returned %T, want *module", instance)
	}
	if m.db != f.db {
		t.Errorf("module.db = %p, want database handle %p", m.db, f.db)
	}
	if m.clock != clk {
		t.Errorf("module.clock = %v, want supplied clock", m.clock)
	}
	if m.reader == nil {
		t.Fatal("module.reader = nil")
	}
	if m.reader.external != f.reader.external || m.reader.session != f.reader.session ||
		m.reader.ledger != f.reader.ledger || m.reader.reconcile != f.reader.reconcile ||
		m.reader.telemetry != f.reader.telemetry || m.reader.notify != f.notif {
		t.Errorf("module.reader services do not match the resolved instances: %+v", m.reader)
	}
	if m.reader.loc != time.Local {
		t.Errorf("module.reader.loc = %v, want time.Local", m.reader.loc)
	}
	if m.reader.checks != nil {
		t.Errorf("module.reader.checks = %v, want nil without a provider", m.reader.checks)
	}

	if err := desc.Init(t.Context(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	wantRoutes := map[string]bool{
		http.MethodGet + " " + "/api/v1/dashboard":        true,
		http.MethodGet + " " + "/api/v1/replay":           true,
		http.MethodGet + " " + "/api/v1/replay/telemetry": true,
	}
	if len(api.routes) != len(wantRoutes) {
		t.Fatalf("registered routes = %d, want %d: %+v", len(api.routes), len(wantRoutes), api.routes)
	}
	seen := make(map[string]bool, len(api.routes))
	for _, route := range api.routes {
		key := route.method + " " + route.path
		if !wantRoutes[key] {
			t.Errorf("unexpected route %s", key)
		}
		if seen[key] {
			t.Errorf("duplicate route %s", key)
		}
		seen[key] = true
		if len(route.handlers) != 1 || route.handlers[0] == nil {
			t.Errorf("route %s handlers = %#v, want one non-nil handler", key, route.handlers)
		}
	}
	for key := range wantRoutes {
		if !seen[key] {
			t.Errorf("route %s is missing", key)
		}
	}

	t.Run("check duration reader is resolved when provided", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		checks := f.useChecks()
		router, _ := moduleTestRouter()
		trainReg := moduleTestRegistry(t, f, router)
		trainReg.Register(core.Module{Name: "test-train", Provides: []core.Provision{{Token: (*train.CheckDurationReader)(nil)}}})
		trainReg.Supply(checks, "test-train")
		instance, err := desc.New(t.Context(), trainReg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		m, ok := instance.(*module)
		if !ok || m == nil || m.reader.checks != train.CheckDurationReader(checks) {
			t.Errorf("New returned %#v, want a module with the provided check duration reader", instance)
		}
	})

	t.Run("nil clock uses the real clock", func(t *testing.T) {
		t.Parallel()
		nilDesc := Module(Options{})
		nilInstance, err := nilDesc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("New with nil clock: %v", err)
		}
		nilModule, ok := nilInstance.(*module)
		if !ok || nilModule == nil || nilModule.clock == nil {
			t.Fatalf("New with nil clock returned %#v, want a module with a clock", nilInstance)
		}
	})

	t.Run("missing provider fails New", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		router, _ := moduleTestRouter()
		reg := moduleTestRegistry(t, f, router, "test-ledger")
		if _, err := desc.New(t.Context(), reg); !errors.Is(err, core.ErrMissingProvider) {
			t.Errorf("New error = %v, want ErrMissingProvider", err)
		}
	})

	t.Run("missing api endpoint fails Init", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		reg := moduleTestRegistry(t, f, &moduleFakeRouter{endpoints: map[string]*moduleFakeEndpoint{}})
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := desc.Init(t.Context(), reg, instance); err == nil {
			t.Error("Init succeeded without an api endpoint")
		}
	})

	t.Run("wrong instance fails Init", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		router, _ := moduleTestRouter()
		reg := moduleTestRegistry(t, f, router)
		if err := desc.Init(t.Context(), reg, struct{}{}); err == nil {
			t.Error("Init succeeded with a non-module instance")
		}
	})
}

// TestModuleRequestAllProjects checks one whole HTTP request returns every
// section from the reader and statistics over a single transaction.
func TestModuleRequestAllProjects(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	f.reader.external = &moduleExternal{dataFakeExternal: f.ext}
	f.led.summaries = map[ledger.ItemID]string{100: "app summary", 200: "other summary"}
	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
		101: {
			Step:         ledger.StepStart,
			Dependencies: []ledger.Dependency{{On: 201, Until: ledger.EventLanded, Blocks: ledger.StepStart}},
		},
	}
	f.led.usual = map[dataUsualKey]dataUsualResult{
		{project: appID(1), kind: ledger.KindUnit, from: ledger.EventReturned}: {median: 45 * time.Minute, count: 7},
	}
	f.led.metrics = append(f.led.metrics,
		dataFakeMetric{
			project: appID(1),
			metric: ledger.Metric{
				Item: 102, Kind: ledger.KindUnit, Name: "started..submitted",
				Value: 3600, At: dataNow.Add(-24 * time.Hour),
			},
		},
	)
	f.useChecks().add(appID(1), 600, dataNow.Add(-48*time.Hour))
	f.led.events = append(f.led.events, dataFakeEvent{
		project: appID(1),
		record:  ledger.EventRecord{ID: 1, Item: 102, Event: ledger.EventReturned, At: dataNow.Add(-24 * time.Hour)},
	})

	clk := &moduleCountingClock{inner: testclock.New(dataNow)}
	m := &module{db: f.db, reader: f.reader, clock: clk}
	rec := moduleGet(t, moduleEngine(m), dashboardPath, nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := clk.count(); got != 1 {
		t.Errorf("clock.Now calls = %d, want 1", got)
	}
	moduleAssertNoStore(t, rec)
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	raw := moduleAssertTopLevelKeys(t, rec.Body.Bytes())
	var nowText string
	if err := json.Unmarshal(raw["now"], &nowText); err != nil {
		t.Fatalf("decode now: %v", err)
	}
	if want := clock.Local(dataNow).Format(time.RFC3339); nowText != want {
		t.Errorf("now = %q, want %q", nowText, want)
	}

	resp := moduleDecode(t, rec)
	if got, want := []string(resp.Projects), []string{"example/app", "owner/other"}; !reflect.DeepEqual(got, want) {
		t.Errorf("projects = %v, want %v", got, want)
	}
	if len(resp.Waiting) != 2 {
		t.Fatalf("waiting len = %d, want 2", len(resp.Waiting))
	}
	if resp.Waiting[0].ID != 1 || resp.Waiting[0].Project != "example/app" ||
		resp.Waiting[1].ID != 2 || resp.Waiting[1].Project != "owner/other" {
		t.Errorf("waiting = %+v", resp.Waiting)
	}
	if resp.Waiting[0].Item == nil || resp.Waiting[0].Item.ID != 101 ||
		resp.Waiting[1].Item == nil || resp.Waiting[1].Item.ID != 201 {
		t.Errorf("waiting items = %+v, %+v", resp.Waiting[0].Item, resp.Waiting[1].Item)
	}
	if got, want := dataTaskIDs(resp.Active.Tasks), []ledger.ItemID{100, 200}; !reflect.DeepEqual(got, want) {
		t.Errorf("active task IDs = %v, want %v", got, want)
	}
	if got, want := dataUnitIDs(resp.Active.Units), []ledger.ItemID{101, 201}; !reflect.DeepEqual(got, want) {
		t.Errorf("active unit IDs = %v, want %v", got, want)
	}
	if resp.Active.Tasks[0].Summary != "app summary" || resp.Active.Tasks[1].Summary != "other summary" {
		t.Errorf("task summaries = %q, %q", resp.Active.Tasks[0].Summary, resp.Active.Tasks[1].Summary)
	}
	if resp.Active.Tasks[0].Project != "example/app" || resp.Active.Tasks[1].Project != "owner/other" {
		t.Errorf("task projects = %q, %q", resp.Active.Tasks[0].Project, resp.Active.Tasks[1].Project)
	}
	if resp.Active.Tasks[0].Owner == nil || *resp.Active.Tasks[0].Owner != "architect" {
		t.Errorf("task owner = %v, want architect", resp.Active.Tasks[0].Owner)
	}

	unit101 := dataFindUnit(t, resp.Active, 101)
	if unit101.Project != "example/app" || unit101.SessionRole != sessionRoleAssignee {
		t.Errorf("unit101 = %+v", unit101)
	}
	if unit101.Session == nil || *unit101.Session != "engineer-a" {
		t.Errorf("unit101 session = %v, want engineer-a", unit101.Session)
	}
	if unit101.UsualSeconds == nil || *unit101.UsualSeconds != 2700 || unit101.UsualCount != 7 {
		t.Errorf("unit101 usual = %v/%d, want 2700/7", unit101.UsualSeconds, unit101.UsualCount)
	}
	dataAssertBlocked(t, "unit101 blocked", unit101.Blocked, []blockedEntry{
		{Kind: blockedKindDependency, Text: "waiting for Unit 201 in owner/other to land", Until: dataEventPtr(ledger.EventLanded)},
		{Kind: blockedKindPending, Text: "Waiting for a decision: app question"},
	})
	unit201 := dataFindUnit(t, resp.Active, 201)
	if unit201.Project != "owner/other" || unit201.SessionRole != sessionRoleAssignee {
		t.Errorf("unit201 = %+v", unit201)
	}
	if unit201.Session == nil || *unit201.Session != "engineer-b" {
		t.Errorf("unit201 session = %v, want engineer-b", unit201.Session)
	}
	if unit201.UsualSeconds != nil || unit201.UsualCount != 0 {
		t.Errorf("unit201 usual = %v/%d, want nil/0", unit201.UsualSeconds, unit201.UsualCount)
	}
	dataAssertBlocked(t, "unit201 blocked", unit201.Blocked, []blockedEntry{
		{Kind: blockedKindPending, Text: "Waiting for someone to resolve: other blocker"},
	})

	if len(resp.Anomalies) != 2 {
		t.Fatalf("anomalies len = %d, want 2", len(resp.Anomalies))
	}
	if resp.Anomalies[0].ID != 10 || resp.Anomalies[0].Project != "example/app" ||
		resp.Anomalies[1].ID != 11 || resp.Anomalies[1].Project != "owner/other" {
		t.Errorf("anomalies = %+v", resp.Anomalies)
	}
	dataAssertStrings(t, "anomaly 0 recipients", resp.Anomalies[0].Recipients, []string{"engineer-a"})
	dataAssertStrings(t, "anomaly 1 recipients", resp.Anomalies[1].Recipients, []string{"engineer-b"})

	if len(resp.Stats) != 2 {
		t.Fatalf("stats len = %d, want 2", len(resp.Stats))
	}
	appStats := resp.Stats[0]
	if appStats.Project != "example/app" {
		t.Errorf("stats[0].Project = %q, want example/app", appStats.Project)
	}
	if len(appStats.Phases) != 1 {
		t.Fatalf("app phases len = %d, want 1", len(appStats.Phases))
	}
	phase := appStats.Phases[0]
	if phase.Kind != ledger.KindUnit || phase.From != ledger.EventStarted || phase.FromLabel != "In progress" ||
		phase.MedianSeconds != 3600 || phase.Count != 1 {
		t.Errorf("app phase = %+v", phase)
	}
	if len(phase.Trend) != 1 || phase.Trend[0].Date != moduleDate(dataNow.Add(-24*time.Hour)) ||
		phase.Trend[0].MedianSeconds != 3600 || phase.Trend[0].Count != 1 {
		t.Errorf("app phase trend = %+v", phase.Trend)
	}
	if appStats.CI.MedianSeconds == nil || *appStats.CI.MedianSeconds != 600 || appStats.CI.Count != 1 {
		t.Errorf("app ci = %+v, want 600/1", appStats.CI)
	}
	if appStats.Outcomes.UnitsLanded != 1 || appStats.Outcomes.UnitsCompleted != 0 ||
		appStats.Outcomes.WorkItemsCompleted != 0 || appStats.Outcomes.TasksCompleted != 0 ||
		len(appStats.Outcomes.Trend) != 30 {
		t.Errorf("app outcomes = %+v, want one landed unit and 30 trend dates", appStats.Outcomes)
	}
	if len(appStats.CI.Trend) != 1 || appStats.CI.Trend[0].Date != moduleDate(dataNow.Add(-48*time.Hour)) ||
		appStats.CI.Trend[0].MedianSeconds != 600 || appStats.CI.Trend[0].Count != 1 {
		t.Errorf("app ci trend = %+v", appStats.CI.Trend)
	}
	if appStats.Returned.Count != 1 || len(appStats.Returned.Trend) != 30 {
		t.Errorf("app returned = count %d, trend len %d, want 1 and 30", appStats.Returned.Count, len(appStats.Returned.Trend))
	} else {
		wantDate := moduleDate(dataNow.Add(-24 * time.Hour))
		found := false
		for _, point := range appStats.Returned.Trend {
			if point.Date == wantDate {
				found = true
				if point.Count != 1 {
					t.Errorf("returned trend point on %s = %d, want 1", wantDate, point.Count)
				}
			}
		}
		if !found {
			t.Errorf("returned trend has no point for %s", wantDate)
		}
	}
	if appStats.Tokens.Sum != 100 || appStats.Tokens.Input != 60 || appStats.Tokens.Output != 40 ||
		appStats.Tokens.CacheRead != 0 || appStats.Tokens.CacheCreation != 0 || len(appStats.Tokens.Trend) != 30 {
		t.Errorf("app tokens = %+v, want sum 100 with 60/40, trend len %d", appStats.Tokens, 30)
	} else {
		wantDate := moduleDate(dataNow.Add(-time.Hour))
		found := false
		for _, point := range appStats.Tokens.Trend {
			if point.Date == wantDate {
				found = true
				if point.Sum != 100 || point.Input != 60 || point.Output != 40 {
					t.Errorf("tokens trend point on %s = %+v, want sum 100 with 60/40", wantDate, point)
				}
			}
		}
		if !found {
			t.Errorf("tokens trend has no point for %s", wantDate)
		}
	}
	otherStats := resp.Stats[1]
	if otherStats.Project != "owner/other" || len(otherStats.Phases) != 0 ||
		otherStats.CI.MedianSeconds != nil || otherStats.CI.Count != 0 || otherStats.CI.Trend == nil ||
		otherStats.Tokens.Sum != 200 || otherStats.Tokens.CacheRead != 120 || otherStats.Tokens.CacheCreation != 80 ||
		otherStats.Tokens.Input != 0 || otherStats.Tokens.Output != 0 || otherStats.Returned.Count != 0 ||
		otherStats.Outcomes.UnitsLanded != 1 || len(otherStats.Outcomes.Trend) != 30 {
		t.Errorf("other stats = %+v", otherStats)
	}

	if len(resp.Finished) != 2 || resp.Finished[0].Item.ID != 102 || resp.Finished[1].Item.ID != 202 {
		t.Errorf("finished = %+v, want items 102 then 202", resp.Finished)
	}
	if resp.Finished[0].Project != "example/app" || resp.Finished[1].Project != "owner/other" {
		t.Errorf("finished projects = %q, %q", resp.Finished[0].Project, resp.Finished[1].Project)
	}
	if len(resp.Decisions) != 2 || resp.Decisions[0].ID != 2 || resp.Decisions[1].ID != 1 {
		t.Errorf("decisions = %+v, want IDs 2 then 1", resp.Decisions)
	}
	if resp.Decisions[0].Project != "owner/other" || resp.Decisions[0].By != "engineer-b" {
		t.Errorf("decision[0] = %+v", resp.Decisions[0])
	}
	if resp.Decisions[1].Project != "example/app" || resp.Decisions[1].By != "architect" ||
		resp.Decisions[1].Item == nil || resp.Decisions[1].Item.ID != 101 {
		t.Errorf("decision[1] = %+v", resp.Decisions[1])
	}
	if got, want := dataSessionNames(resp.Sessions), []string{"architect", "engineer-a", "engineer-b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sessions = %v, want %v", got, want)
	}
	if resp.Sessions[0].LastRecorded != nil {
		t.Errorf("architect last_recorded = %v, want nil", resp.Sessions[0].LastRecorded)
	}
	for _, entry := range resp.Sessions {
		if entry.LastQueriedAt != nil || entry.Wake != "none" {
			t.Errorf("session %s read state = %v/%q, want nil/none", entry.Name, entry.LastQueriedAt, entry.Wake)
		}
	}
	if got, want := moduleProjectItemIDs(resp.Sessions[0].OwnerUnits), []ledger.ItemID{101, 201}; !reflect.DeepEqual(got, want) {
		t.Errorf("architect owner units = %v, want %v", got, want)
	}
	if got, want := moduleProjectItemIDs(resp.Sessions[1].AssigneeUnits), []ledger.ItemID{101}; !reflect.DeepEqual(got, want) {
		t.Errorf("engineer-a assignee units = %v, want %v", got, want)
	}

	moduleAssertSingleTx(t, f)
	if got := f.log.count("external.Find"); got != 0 {
		t.Errorf("external.Find calls = %d, want 0 without project", got)
	}
}

func moduleProjectItemIDs(entries wireSlice[projectItemView]) []ledger.ItemID {
	out := make([]ledger.ItemID, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Item.ID)
	}
	return out
}

// TestModuleProjectParameter checks scoped and empty project query parameters.
func TestModuleProjectParameter(t *testing.T) {
	t.Parallel()

	t.Run("project scopes every section", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		f.reader.external = &moduleExternal{dataFakeExternal: f.ext}
		m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
		rec := moduleGet(t, moduleEngine(m), dashboardPath+"?project=example%2Fapp", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		moduleAssertNoStore(t, rec)
		resp := moduleDecode(t, rec)
		if got, want := []string(resp.Projects), []string{"example/app", "owner/other"}; !reflect.DeepEqual(got, want) {
			t.Errorf("projects = %v, want all projects %v", got, want)
		}
		if len(resp.Waiting) != 1 || resp.Waiting[0].Project != "example/app" || resp.Waiting[0].ID != 1 {
			t.Errorf("waiting = %+v, want only app pending 1", resp.Waiting)
		}
		if got, want := dataTaskIDs(resp.Active.Tasks), []ledger.ItemID{100}; !reflect.DeepEqual(got, want) {
			t.Errorf("active tasks = %v, want %v", got, want)
		}
		if got, want := dataUnitIDs(resp.Active.Units), []ledger.ItemID{101}; !reflect.DeepEqual(got, want) {
			t.Errorf("active units = %v, want %v", got, want)
		}
		if len(resp.Anomalies) != 1 || resp.Anomalies[0].Project != "example/app" || resp.Anomalies[0].ID != 10 {
			t.Errorf("anomalies = %+v, want only app anomaly 10", resp.Anomalies)
		}
		if len(resp.Stats) != 1 || resp.Stats[0].Project != "example/app" {
			t.Errorf("stats = %+v, want only app stats", resp.Stats)
		}
		if len(resp.Finished) != 1 || resp.Finished[0].Project != "example/app" || resp.Finished[0].Item.ID != 102 {
			t.Errorf("finished = %+v, want only app unit 102", resp.Finished)
		}
		if len(resp.Decisions) != 1 || resp.Decisions[0].Project != "example/app" || resp.Decisions[0].ID != 1 {
			t.Errorf("decisions = %+v, want only app decision 1", resp.Decisions)
		}
		if got, want := dataSessionNames(resp.Sessions), []string{"architect", "engineer-a"}; !reflect.DeepEqual(got, want) {
			t.Errorf("sessions = %v, want %v", got, want)
		}
		for _, entry := range resp.Sessions {
			for _, item := range append(append([]projectItemView(nil), entry.OwnerUnits...), entry.AssigneeUnits...) {
				if item.Project != "example/app" {
					t.Errorf("session %s item project = %q, want example/app", entry.Name, item.Project)
				}
			}
			if entry.LastQueriedAt != nil || entry.Wake != "none" {
				t.Errorf("session %s read state = %v/%q, want nil/none", entry.Name, entry.LastQueriedAt, entry.Wake)
			}
		}
		moduleAssertSingleTx(t, f)
		if got := f.log.count("external.Find"); got != 1 {
			t.Errorf("external.Find calls = %d, want 1", got)
		}
		if !reflect.DeepEqual(f.ext.findNames, []string{"example/app"}) {
			t.Errorf("Find names = %v, want [example/app]", f.ext.findNames)
		}
	})

	t.Run("empty project equals absent", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		f.reader.external = &moduleExternal{dataFakeExternal: f.ext}
		m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
		engine := moduleEngine(m)

		without := moduleGet(t, engine, dashboardPath, nil)
		if without.Code != http.StatusOK {
			t.Fatalf("without project: status = %d: %s", without.Code, without.Body.String())
		}
		f.log.reset()
		f.ext.findNames = nil
		empty := moduleGet(t, engine, dashboardPath+"?project=", nil)
		if empty.Code != http.StatusOK {
			t.Fatalf("empty project: status = %d: %s", empty.Code, empty.Body.String())
		}
		if without.Body.String() != empty.Body.String() {
			t.Errorf("responses differ:\nwithout: %s\nempty:   %s", without.Body.String(), empty.Body.String())
		}
		moduleAssertNoStore(t, without)
		moduleAssertNoStore(t, empty)
		if got := f.log.count("external.Find"); got != 0 {
			t.Errorf("external.Find calls = %d, want 0 for empty project", got)
		}
	})
}

// TestModuleUnknownProject checks an unregistered project returns 404
// unknown-project with the registered projects listed.
func TestModuleUnknownProject(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	f.reader.external = &moduleExternal{dataFakeExternal: f.ext}
	m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
	rec := moduleGet(t, moduleEngine(m), dashboardPath+"?project=missing%2Frepo", nil)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	problem := moduleDecodeProblem(t, rec)
	if problem.Type != "urn:devflow:unknown-project" || problem.Status != http.StatusNotFound {
		t.Errorf("problem = %+v, want urn:devflow:unknown-project with status 404", problem)
	}
	const wantDetail = "available projects: example/app, owner/other"
	if problem.Detail != wantDetail {
		t.Errorf("detail = %q, want %q", problem.Detail, wantDetail)
	}
	if !strings.Contains(problem.Detail, "example/app") || !strings.Contains(problem.Detail, "owner/other") {
		t.Errorf("detail = %q, want both registered projects", problem.Detail)
	}
	moduleAssertNoSections(t, rec.Body.Bytes())
	moduleAssertSingleTx(t, f)
}

// TestModuleLowerErrors checks an error from a lower service becomes a 500
// internal problem with no sections and no cause text.
func TestModuleLowerErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		method string
		set    func(f *dataFixture, err error)
	}{
		{"external.List", func(f *dataFixture, err error) { f.ext.errList = err }},
		{"external.Find", func(f *dataFixture, err error) { f.ext.errFind = err }},
		{"session.All", func(f *dataFixture, err error) { f.sess.errAll = err }},
		{"ledger.List", func(f *dataFixture, err error) { f.led.errList = err }},
		{"ledger.GetMany", func(f *dataFixture, err error) { f.led.errGetMany = err }},
		{"ledger.Summary", func(f *dataFixture, err error) { f.led.errSummary = err }},
		{"ledger.EventsMany", func(f *dataFixture, err error) { f.led.errEventsMany = err }},
		{"ledger.BlockedMany", func(f *dataFixture, err error) { f.led.errBlockedMany = err }},
		{"ledger.Pendings", func(f *dataFixture, err error) { f.led.errPendings = err }},
		{"ledger.Decisions", func(f *dataFixture, err error) { f.led.errDecisions = err }},
		{"ledger.Metrics", func(f *dataFixture, err error) { f.led.errMetrics = err }},
		{"ledger.AgentLinks", func(f *dataFixture, err error) { f.led.errAgentLinks = err }},
		{"ledger.Usual", func(f *dataFixture, err error) { f.led.errUsual = err }},
		{"ledger.LastRecorded", func(f *dataFixture, err error) { f.led.errLastRecord = err }},
		{"reconcile.Current", func(f *dataFixture, err error) { f.rec.errCurrent = err }},
		{"reconcile.ContentQuality", func(f *dataFixture, err error) { f.rec.errQuality = err }},
		{"reconcile.ContentQualityFingerprint", func(f *dataFixture, err error) { f.rec.errFingerprint = err }},
		{"telemetry.LastReceived", func(f *dataFixture, err error) { f.tel.errLastReceived = err }},
		{"telemetry.LinkTokensByDay", func(f *dataFixture, err error) { f.tel.errLinkTokens = err }},
		{"telemetry.SessionTokensByDay", func(f *dataFixture, err error) { f.tel.errSessionTokens = err }},
		{"notify.ReadStates", func(f *dataFixture, err error) { f.notif.errReadStates = err }},
		{"notify.Shelved", func(f *dataFixture, err error) { f.notif.errShelved = err }},
	}

	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			f := dataErrorFixture(t)
			f.reader.external = &moduleExternal{dataFakeExternal: f.ext}
			sentinel := errors.New("sentinel cause " + tc.method)
			tc.set(f, sentinel)
			m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
			rec := moduleGet(t, moduleEngine(m), dashboardPath+"?project=example%2Fapp", nil)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
			}
			moduleAssertNoStore(t, rec)
			problem := moduleDecodeProblem(t, rec)
			if problem.Type != "urn:devflow:internal" || problem.Status != http.StatusInternalServerError {
				t.Errorf("problem = %+v, want urn:devflow:internal with status 500", problem)
			}
			if want := apperr.Problem(sentinel).Detail; problem.Detail != want {
				t.Errorf("detail = %q, want %q", problem.Detail, want)
			}
			if strings.Contains(rec.Body.String(), sentinel.Error()) {
				t.Errorf("response contains the cause %q: %s", sentinel.Error(), rec.Body.String())
			}
			moduleAssertNoSections(t, rec.Body.Bytes())
			if got := f.log.count(tc.method); got == 0 {
				t.Errorf("lower service method %s was not called", tc.method)
			}
			moduleAssertSingleTx(t, f)
		})
	}
}

// TestModuleClockOnce checks the request time comes from the injected clock
// and is read once on both success and failure.
func TestModuleClockOnce(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{{ID: 1, Name: "example/app"}})
		want := dataNow.Add(2 * time.Hour)
		clk := &moduleCountingClock{inner: testclock.New(want)}
		m := &module{db: f.db, reader: f.reader, clock: clk}
		rec := moduleGet(t, moduleEngine(m), dashboardPath, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := clk.count(); got != 1 {
			t.Errorf("clock.Now calls = %d, want 1", got)
		}
		resp := moduleDecode(t, rec)
		if !resp.Now.Equal(want) {
			t.Errorf("response now = %v, want %v", resp.Now, want)
		}
		raw := moduleAssertTopLevelKeys(t, rec.Body.Bytes())
		var nowText string
		if err := json.Unmarshal(raw["now"], &nowText); err != nil {
			t.Fatalf("decode now: %v", err)
		}
		if wantText := clock.Local(want).Format(time.RFC3339); nowText != wantText {
			t.Errorf("now = %q, want %q", nowText, wantText)
		}
	})

	t.Run("failure after reading", func(t *testing.T) {
		t.Parallel()
		f := dataErrorFixture(t)
		f.rec.errCurrent = errors.New("reconcile failed")
		clk := &moduleCountingClock{inner: testclock.New(dataNow.Add(3 * time.Hour))}
		m := &module{db: f.db, reader: f.reader, clock: clk}
		rec := moduleGet(t, moduleEngine(m), dashboardPath+"?project=example%2Fapp", nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		if got := clk.count(); got != 1 {
			t.Errorf("clock.Now calls = %d, want 1", got)
		}
	})
}

// TestModuleHeldWriteLock checks the request succeeds while another
// connection holds a write lock on the database.
func TestModuleHeldWriteLock(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	f.reader.external = &moduleExternal{dataFakeExternal: f.ext}
	if err := f.db.Exec("CREATE TABLE module_lock_probe (id INTEGER PRIMARY KEY, body TEXT NOT NULL)").Error; err != nil {
		t.Fatalf("create lock probe table: %v", err)
	}
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatalf("sqlDB.Conn: %v", err)
	}
	holder, err := conn.BeginTx(ctx, nil)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("begin lock holder: %v", err)
	}
	t.Cleanup(func() {
		_ = holder.Rollback()
		_ = conn.Close()
	})
	if _, err := holder.ExecContext(ctx, "INSERT INTO module_lock_probe (id, body) VALUES (1, 'held')"); err != nil {
		t.Fatalf("insert while holding write lock: %v", err)
	}

	m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
	rec := moduleGet(t, moduleEngine(m), dashboardPath, ctx)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 while a write lock is held: %s", rec.Code, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	resp := moduleDecode(t, rec)
	if len(resp.Projects) != 2 {
		t.Errorf("projects = %v, want both registered projects", resp.Projects)
	}
	var held int
	if err := holder.QueryRowContext(ctx, "SELECT count(*) FROM module_lock_probe").Scan(&held); err != nil {
		t.Fatalf("query lock holder transaction: %v", err)
	}
	if held != 1 {
		t.Errorf("lock holder rows = %d, want 1", held)
	}
}

type moduleCancelExternal struct {
	*dataFakeExternal
	cancel context.CancelFunc
}

func (f *moduleCancelExternal) List(tx *gorm.DB) ([]external.Project, error) {
	projects, err := f.dataFakeExternal.List(tx)
	if err != nil {
		return nil, err
	}
	f.cancel()
	return projects, nil
}

type moduleCancelSession struct {
	*dataFakeSession
	queryErr error
	called   bool
}

func (f *moduleCancelSession) All(tx *gorm.DB) ([]session.Session, error) {
	f.called = true
	f.log.add("session.All", tx)
	var one int
	if err := tx.Raw("SELECT 1").Scan(&one).Error; err != nil {
		f.queryErr = err
		return nil, err
	}
	if f.errAll != nil {
		return nil, f.errAll
	}
	return append([]session.Session(nil), f.sessions...), nil
}

// TestModuleRequestCancellation checks that canceling the request context stops
// the read: a query on the transaction returns context.Canceled and the
// response carries no sections.
func TestModuleRequestCancellation(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.reader.external = &moduleCancelExternal{dataFakeExternal: f.ext, cancel: cancel}
	sess := &moduleCancelSession{dataFakeSession: f.sess}
	f.reader.session = sess

	m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
	rec := moduleGet(t, moduleEngine(m), dashboardPath, ctx)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	moduleAssertNoSections(t, rec.Body.Bytes())
	if !sess.called {
		t.Fatal("session.All was not called after the request context was canceled")
	}
	if !errors.Is(sess.queryErr, context.Canceled) {
		t.Errorf("query on the transaction after cancellation returned %v, want context.Canceled", sess.queryErr)
	}
	if got := f.log.count("session.All"); got != 1 {
		t.Errorf("session.All calls = %d, want 1", got)
	}
}

type moduleLogEntry struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Error string `json:"error"`
}

func moduleDecodeLogs(t *testing.T, data []byte) []moduleLogEntry {
	t.Helper()
	var entries []moduleLogEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry moduleLogEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %v; line %q", err, line)
		}
		entries = append(entries, entry)
	}
	return entries
}

// TestModuleCancellationDuringRowScan checks that a canceled Dashboard request
// whose transaction callback returns a wrapped closed-rows error logs only one
// DEBUG request canceled and returns no partial sections.
func TestModuleCancellationDuringRowScan(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(speedlog.WithLogger(context.Background(), logger))
	defer cancel()
	f.reader.external = &moduleCancelExternal{dataFakeExternal: f.ext, cancel: cancel}
	f.sess.errAll = fmt.Errorf("ledger: loading events: %w", errors.New("sql: Rows are closed"))

	m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
	rec := moduleGet(t, moduleEngine(m), dashboardPath, ctx)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	moduleAssertNoSections(t, rec.Body.Bytes())
	if got := f.log.count("session.All"); got != 1 {
		t.Errorf("session.All calls = %d, want 1", got)
	}

	entries := moduleDecodeLogs(t, buf.Bytes())
	if len(entries) != 1 {
		t.Fatalf("log entries = %+v, want exactly one DEBUG request canceled", entries)
	}
	entry := entries[0]
	if entry.Level != "DEBUG" || entry.Msg != "request canceled" {
		t.Errorf("log entry = %+v, want DEBUG request canceled", entry)
	}
	if !strings.Contains(entry.Error, "context canceled") {
		t.Errorf("log error = %q, want it to contain context canceled", entry.Error)
	}
	if strings.Contains(entry.Error, "Rows are closed") {
		t.Errorf("log error = %q, must not mention closed rows", entry.Error)
	}
	for _, entry := range entries {
		if entry.Level == "ERROR" || entry.Msg == "request handling failed" {
			t.Errorf("unexpected error log entry: %+v", entry)
		}
	}
	if strings.Contains(buf.String(), `"level":"ERROR"`) || strings.Contains(buf.String(), "request handling failed") {
		t.Errorf("logs contain an error record: %s", buf.String())
	}
}

const moduleRegistrationTable = "module_registrations"

func moduleCreateRegistrations(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec("CREATE TABLE " + moduleRegistrationTable + " (id INTEGER PRIMARY KEY, name TEXT NOT NULL)").Error; err != nil {
		t.Fatalf("create registrations table: %v", err)
	}
	if err := db.Exec("INSERT INTO "+moduleRegistrationTable+" (id, name) VALUES (1, ?)", "before/repo").Error; err != nil {
		t.Fatalf("insert initial registration: %v", err)
	}
}

func moduleRegistrationNames(tx *gorm.DB) ([]string, error) {
	var rows []struct{ Name string }
	if err := tx.Raw("SELECT name FROM " + moduleRegistrationTable + " ORDER BY id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names, nil
}

type moduleSnapshotExternal struct {
	*dataFakeExternal
	db          *gorm.DB
	pendingName string
	calls       int
	firstTx     *gorm.DB
	firstNames  []string
	commitErr   error
}

func (f *moduleSnapshotExternal) List(tx *gorm.DB) ([]external.Project, error) {
	f.calls++
	names, err := moduleRegistrationNames(tx)
	if err != nil {
		return nil, err
	}
	f.firstTx = tx
	f.firstNames = names
	if f.pendingName != "" {
		name := f.pendingName
		f.pendingName = ""
		if err := f.db.Exec("INSERT INTO "+moduleRegistrationTable+" (id, name) VALUES (2, ?)", name).Error; err != nil {
			f.commitErr = err
			return nil, err
		}
	}
	projects := make([]external.Project, 0, len(names))
	for i, name := range names {
		projects = append(projects, external.Project{ID: external.ProjectID(i + 1), Name: name})
	}
	return projects, nil
}

type moduleSnapshotSession struct {
	*dataFakeSession
	db      *gorm.DB
	tx      *gorm.DB
	names   []string
	readErr error
}

func (f *moduleSnapshotSession) All(tx *gorm.DB) ([]session.Session, error) {
	names, err := moduleRegistrationNames(tx)
	f.tx = tx
	f.names = names
	f.log.add("session.All", tx)
	if err != nil {
		f.readErr = err
		return nil, err
	}
	sessions := make([]session.Session, 0, len(names))
	for i, name := range names {
		sessions = append(sessions, session.Session{
			ID:           session.SessionID(i + 1),
			Name:         name,
			RegisteredAt: dataNow.Add(-time.Hour),
		})
	}
	return sessions, nil
}

// TestModuleReadSnapshot checks a registration committed on another connection
// mid-read is absent from later lower calls and the response.
func TestModuleReadSnapshot(t *testing.T) {
	t.Parallel()

	f := dataNewFixture(t, []external.Project{{ID: 1, Name: "before/repo"}})
	f.led.items = []ledger.Item{{
		ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "unit", Issue: 11,
		Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
	}}
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)
	moduleCreateRegistrations(t, f.db)

	ext := &moduleSnapshotExternal{
		dataFakeExternal: f.ext,
		db:               f.db,
		pendingName:      "after/repo",
	}
	sess := &moduleSnapshotSession{dataFakeSession: f.sess, db: f.db}
	f.reader.external = ext
	f.reader.session = sess

	m := &module{db: f.db, reader: f.reader, clock: testclock.New(dataNow)}
	rec := moduleGet(t, moduleEngine(m), dashboardPath, context.Background())

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	if ext.commitErr != nil {
		t.Fatalf("commit on the second connection: %v", ext.commitErr)
	}
	if ext.calls != 1 {
		t.Errorf("external.List calls = %d, want 1", ext.calls)
	}
	if want := []string{"before/repo"}; !reflect.DeepEqual(ext.firstNames, want) {
		t.Errorf("first query saw %v, want %v", ext.firstNames, want)
	}
	if sess.readErr != nil {
		t.Fatalf("session read: %v", sess.readErr)
	}
	if want := []string{"before/repo"}; !reflect.DeepEqual(sess.names, want) {
		t.Errorf("later query in the same transaction saw %v, want %v", sess.names, want)
	}
	if ext.firstTx == nil || sess.tx != ext.firstTx {
		t.Errorf("first tx = %p, later tx = %p, want the same transaction", ext.firstTx, sess.tx)
	}
	tx := moduleAssertSingleTx(t, f)
	if tx != ext.firstTx {
		t.Errorf("fake calls used tx %p, want the snapshot transaction %p", tx, ext.firstTx)
	}

	resp := moduleDecode(t, rec)
	if got, want := []string(resp.Projects), []string{"before/repo"}; !reflect.DeepEqual(got, want) {
		t.Errorf("projects = %v, want %v", got, want)
	}
	if got, want := dataSessionNames(resp.Sessions), []string{"before/repo"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sessions = %v, want %v", got, want)
	}
	if strings.Contains(rec.Body.String(), "after/repo") {
		t.Errorf("response contains the registration committed mid-read: %s", rec.Body.String())
	}
	stored, err := moduleRegistrationNames(sess.db)
	if err != nil {
		t.Fatalf("read registrations after request: %v", err)
	}
	if want := []string{"before/repo", "after/repo"}; !reflect.DeepEqual(stored, want) {
		t.Errorf("stored registrations = %v, want %v", stored, want)
	}
}
