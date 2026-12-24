package stats

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type moduleCall struct {
	name string
	tx   *gorm.DB
}

type moduleFakeDatabase struct {
	handle *gorm.DB
}

func (d *moduleFakeDatabase) DB() *gorm.DB { return d.handle }

func (d *moduleFakeDatabase) Dialect() db.Dialect { return db.SQLite }

func (d *moduleFakeDatabase) BlindIndex(string) string {
	return ""
}

func (d *moduleFakeDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("module test: Open is not used")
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
		return nil, errors.New("endpoint " + name + " not found")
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

func moduleTestRouter() (*moduleFakeRouter, *moduleFakeEndpoint) {
	api := &moduleFakeEndpoint{}
	return &moduleFakeRouter{endpoints: map[string]*moduleFakeEndpoint{"api": api}}, api
}

type moduleFakeLedger struct {
	ledger.Service
	mu      sync.Mutex
	report  *reportFakeLedger
	origins *originsFakeLedger
	calls   []moduleCall
}

func (f *moduleFakeLedger) record(name string, tx *gorm.DB) {
	f.calls = append(f.calls, moduleCall{name: name, tx: tx})
}

func (f *moduleFakeLedger) snapshot() []moduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleCall(nil), f.calls...)
}

func (f *moduleFakeLedger) List(tx *gorm.DB, filter ledger.Filter) ([]ledger.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("List", tx)
	return f.report.List(tx, filter)
}

func (f *moduleFakeLedger) Events(tx *gorm.DB, id ledger.ItemID) ([]ledger.EventRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Events", tx)
	return f.report.Events(tx, id)
}

func (f *moduleFakeLedger) Metrics(tx *gorm.DB, filter ledger.Filter) ([]ledger.Metric, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Metrics", tx)
	return f.report.Metrics(tx, filter)
}

func (f *moduleFakeLedger) SizeOf(tx *gorm.DB, id ledger.EventID) ledger.Size {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SizeOf", tx)
	return f.report.SizeOf(tx, id)
}

func (f *moduleFakeLedger) SizeOfMany(tx *gorm.DB, ids []ledger.EventID) (map[ledger.EventID]ledger.Size, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SizeOfMany", tx)
	return f.report.SizeOfMany(tx, ids)
}

func (f *moduleFakeLedger) Waits(tx *gorm.DB, filter ledger.WaitFilter) ([]ledger.Wait, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Waits", tx)
	return f.report.Waits(tx, filter)
}

func (f *moduleFakeLedger) BlockedSpans(tx *gorm.DB, id ledger.ItemID, step ledger.Step, since time.Time) ([]ledger.Span, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("BlockedSpans", tx)
	return f.report.BlockedSpans(tx, id, step, since)
}

func (f *moduleFakeLedger) PendingSpans(tx *gorm.DB, id ledger.ItemID, since time.Time) ([]ledger.Span, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("PendingSpans", tx)
	return f.report.PendingSpans(tx, id, since)
}

func (f *moduleFakeLedger) AgentLinks(tx *gorm.DB, filter ledger.LinkFilter) ([]ledger.AgentLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("AgentLinks", tx)
	return f.report.AgentLinks(tx, filter)
}

func (f *moduleFakeLedger) EventsSince(tx *gorm.DB, project external.ProjectID, events []ledger.Event, since time.Time) ([]ledger.EventRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("EventsSince", tx)
	return f.origins.EventsSince(tx, project, events, since)
}

func (f *moduleFakeLedger) OriginsFrom(tx *gorm.DB) (ledger.ItemID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("OriginsFrom", tx)
	return f.origins.OriginsFrom(tx)
}

func (f *moduleFakeLedger) GetMany(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("GetMany", tx)
	return f.origins.GetMany(tx, ids)
}

func (f *moduleFakeLedger) Origins(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.DefectOrigin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Origins", tx)
	return f.origins.Origins(tx, ids)
}

func (f *moduleFakeLedger) Traces(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID][]ledger.OriginTrace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Traces", tx)
	return f.origins.Traces(tx, ids)
}

type moduleFakeExternal struct {
	external.Service
	mu        sync.Mutex
	projects  map[external.ProjectID]external.Project
	facts     external.Facts
	findErr   error
	factsErr  error
	getErr    error
	onFind    func(tx *gorm.DB) error
	calls     []moduleCall
	findNames []string
}

func (e *moduleFakeExternal) record(name string, tx *gorm.DB) {
	e.calls = append(e.calls, moduleCall{name: name, tx: tx})
}

func (e *moduleFakeExternal) snapshot() []moduleCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]moduleCall(nil), e.calls...)
}

func (e *moduleFakeExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	e.mu.Lock()
	e.record("Find", tx)
	e.findNames = append(e.findNames, name)
	hook := e.onFind
	e.mu.Unlock()
	if hook != nil {
		if err := hook(tx); err != nil {
			return external.Project{}, err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.findErr != nil {
		return external.Project{}, e.findErr
	}
	for _, project := range e.projects {
		if strings.EqualFold(project.Name, name) {
			return project, nil
		}
	}
	names := make([]string, 0, len(e.projects))
	for _, project := range e.projects {
		names = append(names, project.Name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return external.Project{}, apperr.New(apperr.UnknownProject, "no projects registered")
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "available projects: %s", strings.Join(names, ", "))
}

func (e *moduleFakeExternal) Facts(tx *gorm.DB, _ external.ProjectID) (external.Facts, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.record("Facts", tx)
	if e.factsErr != nil {
		return external.Facts{}, e.factsErr
	}
	return e.facts, nil
}

func (e *moduleFakeExternal) Get(tx *gorm.DB, id external.ProjectID) (external.Project, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.record("Get", tx)
	if e.getErr != nil {
		return external.Project{}, e.getErr
	}
	project, ok := e.projects[id]
	if !ok {
		return external.Project{}, apperr.New(apperr.UnknownProject, "unknown project %d", id)
	}
	return project, nil
}

type moduleFakeSession struct {
	session.Service
	mu     sync.Mutex
	report *reportFakeSession
	calls  []moduleCall
}

func (f *moduleFakeSession) Names(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, moduleCall{name: "Names", tx: tx})
	return f.report.Names(tx, ids)
}

func (f *moduleFakeSession) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func (f *moduleFakeSession) snapshot() []moduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleCall(nil), f.calls...)
}

type moduleFakeTelemetry struct {
	telemetry.Service
	mu     sync.Mutex
	report *reportFakeTelemetry
	calls  []moduleCall
}

func (f *moduleFakeTelemetry) LinkTokens(tx *gorm.DB, links []ledger.LinkID) (map[ledger.LinkID]telemetry.Tokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, moduleCall{name: "LinkTokens", tx: tx})
	return f.report.LinkTokens(tx, links)
}

func (f *moduleFakeTelemetry) SessionUsage(tx *gorm.DB, sessions []session.SessionID, from, to telemetry.Day) (map[session.SessionID]telemetry.Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, moduleCall{name: "SessionUsage", tx: tx})
	return f.report.SessionUsage(tx, sessions, from, to)
}

func (f *moduleFakeTelemetry) snapshot() []moduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleCall(nil), f.calls...)
}

type moduleFakeReconcile struct {
	reconcile.Service
	mu      sync.Mutex
	origins *originsFakeReconcile
	calls   []moduleCall
}

func (f *moduleFakeReconcile) OriginConflicts(tx *gorm.DB, items []ledger.ItemID) (map[ledger.ItemID]reconcile.OriginConflict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, moduleCall{name: "OriginConflicts", tx: tx})
	return f.origins.OriginConflicts(tx, items)
}

func (f *moduleFakeReconcile) snapshot() []moduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleCall(nil), f.calls...)
}

type moduleFixture struct {
	t         *testing.T
	db        *gorm.DB
	loc       *time.Location
	project   external.Project
	clock     *testclock.Clock
	external  *moduleFakeExternal
	session   *moduleFakeSession
	ledger    *moduleFakeLedger
	reconcile *moduleFakeReconcile
	telemetry *moduleFakeTelemetry
	m         *module
}

func moduleOpenDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := dbtx.DSN(filepath.Join(t.TempDir(), "stats.db"))
	handle, err := gorm.Open(sqlite.Dialector(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("sql handle: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close sqlite: %v", err)
		}
	})
	return handle
}

func newModuleFixture(t *testing.T) *moduleFixture {
	t.Helper()
	loc := time.FixedZone("UTC+8", 8*3600)
	rangeSetLocal(t, loc)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	handle := moduleOpenDB(t)
	clk := testclock.New(time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC))
	f := &moduleFixture{
		t:       t,
		db:      handle,
		loc:     loc,
		project: project,
		clock:   clk,
	}
	f.external = &moduleFakeExternal{
		projects: map[external.ProjectID]external.Project{project.ID: project},
	}
	f.session = &moduleFakeSession{
		report: &reportFakeSession{names: map[session.SessionID]string{}},
	}
	f.ledger = &moduleFakeLedger{
		report: &reportFakeLedger{
			workItems: make(map[ledger.ItemID][]ledger.Item),
			events:    make(map[ledger.ItemID][]ledger.EventRecord),
			metrics:   make([]ledger.Metric, 0),
			sizes:     make(map[ledger.EventID]ledger.Size),
			waits:     make(map[ledger.ItemID][]ledger.Wait),
			blocked:   make(map[reportBlockedKey][]ledger.Span),
			pending:   make(map[ledger.ItemID][]ledger.Span),
		},
		origins: &originsFakeLedger{
			items:      make(map[ledger.ItemID]ledger.Item),
			originsMap: make(map[ledger.ItemID]ledger.DefectOrigin),
			tracesMap:  make(map[ledger.ItemID][]ledger.OriginTrace),
		},
	}
	f.reconcile = &moduleFakeReconcile{
		origins: &originsFakeReconcile{conflicts: make(map[ledger.ItemID]reconcile.OriginConflict)},
	}
	f.telemetry = &moduleFakeTelemetry{
		report: &reportFakeTelemetry{
			linkTokens: make(map[ledger.LinkID]telemetry.Tokens),
			usage:      make(map[session.SessionID]telemetry.Usage),
		},
	}
	f.m = &module{db: handle, deps: f.deps(), clock: clk}
	return f
}

func (f *moduleFixture) deps() readerDeps {
	return readerDeps{
		external:  f.external,
		session:   f.session,
		ledger:    f.ledger,
		reconcile: f.reconcile,
		telemetry: f.telemetry,
	}
}

func (f *moduleFixture) local(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, f.loc)
}

func (f *moduleFixture) seedStats() {
	unit := reportUnitItem(15, ledger.EventLanded, f.local(2026, 12, 5, 15, 0), "Build stats", 60, 1, 2)
	f.ledger.report.units = []ledger.Item{unit}
	f.ledger.report.workItems = map[ledger.ItemID][]ledger.Item{
		15: {{
			ID:      41,
			Parent:  15,
			Project: 1,
			Kind:    ledger.KindWorkItem,
			Title:   "Add HTTP handlers",
			Status:  ledger.EventCompleted,
		}},
	}
	f.ledger.report.events = map[ledger.ItemID][]ledger.EventRecord{
		15: {
			reportEvent(101, 15, 1, ledger.EventCreated, f.local(2026, 12, 2, 9, 0), nil),
			reportEvent(102, 15, 2, ledger.EventDispatched, f.local(2026, 12, 2, 10, 0), map[string]float64{
				reportPlanWorkItems:     6,
				reportPlanLongestChain:  3,
				reportPlanFirstBatch:    3,
				reportPlanDeclaredItems: 6,
				reportPlanCodeLines:     900,
				reportPlanFiles:         14,
			}),
			reportEvent(103, 15, 3, ledger.EventSubmitted, f.local(2026, 12, 3, 10, 0), map[string]float64{
				reportHandledItems: 2,
			}),
			reportEvent(104, 15, 4, ledger.EventReturned, f.local(2026, 12, 4, 10, 0), map[string]float64{
				reportReturnedItems: 1,
			}),
			reportEvent(105, 15, 5, ledger.EventSubmitted, f.local(2026, 12, 5, 10, 0), map[string]float64{
				reportHandledItems: 1,
			}),
			reportEvent(106, 15, 6, ledger.EventLanded, f.local(2026, 12, 5, 15, 0), nil),
		},
	}
	f.ledger.report.metrics = []ledger.Metric{
		{Item: 15, Name: "started..submitted", Value: 3600},
		{Item: 15, Name: "submitted..landed", Value: 1800},
	}
	f.ledger.report.sizes = map[ledger.EventID]ledger.Size{
		105: {
			State:       ledger.SizeReady,
			Base:        "base-sub",
			BaseDerived: true,
			Commits:     2,
			Code:        external.Lines{Files: 2, Added: 80, Deleted: 10},
			Test:        external.Lines{Files: 2, Added: 40, Deleted: 5},
			Docs:        external.Lines{Files: 1, Added: 3, Deleted: 0},
		},
		106: {
			State:       ledger.SizeReady,
			Base:        "base-land",
			BaseDerived: false,
			Commits:     3,
			Code:        external.Lines{Files: 3, Added: 120, Deleted: 15},
			Test:        external.Lines{Files: 2, Added: 60, Deleted: 8},
			Docs:        external.Lines{Files: 1, Added: 5, Deleted: 0},
			Generated:   external.Lines{Files: 1, Added: 30, Deleted: 0},
		},
	}
	f.ledger.report.waits = map[ledger.ItemID][]ledger.Wait{
		15: {{
			ID:        1,
			Item:      15,
			Kind:      ledger.WaitLoad,
			StartedAt: f.local(2026, 12, 2, 11, 0),
			EndedAt:   f.local(2026, 12, 2, 11, 25),
		}},
		41: {{
			ID:        2,
			Item:      41,
			Kind:      ledger.WaitAnswer,
			StartedAt: f.local(2026, 12, 3, 11, 0),
			EndedAt:   f.local(2026, 12, 3, 11, 40),
		}},
	}
	f.ledger.report.blocked = map[reportBlockedKey][]ledger.Span{
		{id: 15, step: ledger.StepStart}: {{
			From: f.local(2026, 12, 2, 11, 0),
			To:   f.local(2026, 12, 2, 13, 0),
		}},
	}
	f.ledger.report.pending = map[ledger.ItemID][]ledger.Span{
		15: {{
			From: f.local(2026, 12, 3, 9, 0),
			To:   f.local(2026, 12, 3, 10, 0),
		}},
	}
	f.ledger.report.links = []ledger.AgentLink{
		{ID: 1, Project: 1, Item: 15, Kind: ledger.LinkWorkflow, Ref: "wf"},
		{ID: 2, Project: 1, Item: 41, Kind: ledger.LinkAgent, Ref: "agent"},
		{ID: 3, Project: 1, Item: 41, Kind: ledger.LinkAgent, Ref: "removed", RemovedAt: f.local(2026, 12, 4, 12, 0)},
	}
	f.telemetry.report.linkTokens = map[ledger.LinkID]telemetry.Tokens{
		1: {Input: 100, Output: 20, CacheRead: 5, CacheCreation: 1},
		2: {Input: 50, Output: 10, CacheRead: 2},
	}
	f.session.report.names = map[session.SessionID]string{1: "zoe", 2: "alice"}
	f.telemetry.report.usage = map[session.SessionID]telemetry.Usage{
		1: {
			Overhead:     telemetry.Tokens{Input: 10, Output: 5, CacheRead: 2, CacheCreation: 1},
			Attributed:   telemetry.Tokens{Input: 100, Output: 20, CacheRead: 5, CacheCreation: 1},
			Unattributed: telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
			Requests:     3,
			Tools: []telemetry.ToolUse{
				{Name: "Read", Calls: 4, Failures: 1},
				{Name: "Bash", Calls: 2, Failures: 0},
			},
		},
		2: {
			Attributed: telemetry.Tokens{Input: 7, Output: 3},
			Requests:   1,
		},
	}
}

func (f *moduleFixture) seedOrigins() {
	f.ledger.origins.items = map[ledger.ItemID]ledger.Item{
		70: originsUnitItem(70, 1, 60, "Fix stats bug", ledger.EventLanded),
		15: originsUnitItem(15, 1, 60, "Build stats", ledger.EventLanded),
	}
	f.ledger.origins.eventsSinceRecords = []ledger.EventRecord{
		originsLanding(701, 70, 1, f.local(2026, 12, 3, 12, 0)),
	}
	f.ledger.origins.originsMap = map[ledger.ItemID]ledger.DefectOrigin{
		70: {Item: 70, Items: []ledger.ItemID{15}, At: f.local(2026, 12, 1, 10, 0)},
	}
	f.ledger.origins.tracesMap = map[ledger.ItemID][]ledger.OriginTrace{
		70: {{
			Event:    701,
			Item:     70,
			Current:  true,
			State:    ledger.TraceReady,
			TracedAt: f.local(2026, 12, 5, 12, 0),
			Fixes: []ledger.TraceFix{{
				Commit:   "9c1",
				State:    ledger.TraceReady,
				TracedAt: f.local(2026, 12, 5, 12, 0),
			}},
			Lines: []ledger.TraceLine{
				{Fix: "9c1", Commit: "write111", Unit: 15, Lines: 12},
				{Fix: "9c1", Commit: "push222", Unit: 0, Lines: 2},
			},
		}},
	}
	f.external.facts = external.Facts{Issues: []external.Issue{{
		Number:    60,
		Title:     "Stats bug",
		Type:      "Bug",
		CreatedAt: f.local(2026, 11, 20, 9, 0),
	}}}
}

func moduleAllCalls(f *moduleFixture) []moduleCall {
	var all []moduleCall
	all = append(all, f.external.snapshot()...)
	all = append(all, f.session.snapshot()...)
	all = append(all, f.ledger.snapshot()...)
	all = append(all, f.reconcile.snapshot()...)
	all = append(all, f.telemetry.snapshot()...)
	return all
}

func moduleAssertSingleTx(t *testing.T, f *moduleFixture) *gorm.DB {
	t.Helper()
	calls := moduleAllCalls(f)
	if len(calls) == 0 {
		t.Fatal("no lower service calls recorded")
	}
	tx := calls[0].tx
	if tx == nil || tx == f.db {
		t.Fatalf("first call %s used %p, want a transaction handle", calls[0].name, tx)
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		t.Errorf("%s tx conn = %T, want a transaction", calls[0].name, tx.Statement.ConnPool)
	}
	for _, call := range calls {
		if call.tx != tx {
			t.Errorf("%s used tx %p, want %p", call.name, call.tx, tx)
		}
	}
	return tx
}

func moduleAssertNoLowerCalls(t *testing.T, f *moduleFixture) {
	t.Helper()
	if calls := moduleAllCalls(f); len(calls) != 0 {
		t.Errorf("lower service calls = %v, want none", calls)
	}
}

func moduleTestRegistry(t *testing.T, f *moduleFixture, router speedhttp.Router, omit ...string) *core.Registry {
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
	add("test-external", (*external.Service)(nil), f.external)
	add("test-session", (*session.Service)(nil), f.session)
	add("test-ledger", (*ledger.Service)(nil), f.ledger)
	add("test-reconcile", (*reconcile.Service)(nil), f.reconcile)
	add("test-telemetry", (*telemetry.Service)(nil), f.telemetry)
	return reg
}

// TestModuleDescriptor checks the module name, requirements, empty resources
// (no operations, specs or MCP tools), and lifecycle callbacks.
func TestModuleDescriptor(t *testing.T) {
	if ModuleName != "stats" {
		t.Fatalf("ModuleName = %q, want %q", ModuleName, "stats")
	}
	desc := Module(Options{})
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
	}
	if !reflect.DeepEqual(desc.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", desc.Requires, wantRequires)
	}
	if len(desc.Provides) != 0 {
		t.Errorf("Provides = %#v, want empty", desc.Provides)
	}
	if len(desc.Resources) != 0 {
		t.Errorf("Resources = %#v, want empty so no operations or specs are exposed as MCP tools", desc.Resources)
	}
	if desc.Stop == nil {
		t.Error("Stop is nil, want the stopping flag setter")
	}
	for name, set := range map[string]bool{
		"Prepare": desc.Prepare != nil,
		"Migrate": desc.Migrate != nil,
		"Start":   desc.Start != nil,
		"Serve":   desc.Serve != nil,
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

// TestModuleCallbacks checks New resolves all seven dependencies and Init
// registers only the two GET report routes on the api endpoint.
func TestModuleCallbacks(t *testing.T) {
	f := newModuleFixture(t)
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	desc := Module(Options{Clock: clk})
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
	if m.deps.external != f.external || m.deps.session != f.session ||
		m.deps.ledger != f.ledger || m.deps.reconcile != f.reconcile ||
		m.deps.telemetry != f.telemetry {
		t.Errorf("module dependencies do not match the resolved instances: %+v", m.deps)
	}

	if err := desc.Init(t.Context(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	wantRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, statsPath},
		{http.MethodGet, originsPath},
	}
	if len(api.routes) != len(wantRoutes) {
		t.Fatalf("registered routes = %d, want %d: %+v", len(api.routes), len(wantRoutes), api.routes)
	}
	for i, want := range wantRoutes {
		route := api.routes[i]
		if route.method != want.method || route.path != want.path {
			t.Errorf("route[%d] = %s %s, want %s %s", i, route.method, route.path, want.method, want.path)
		}
		if len(route.handlers) != 1 || route.handlers[0] == nil {
			t.Errorf("route[%d] handlers = %#v, want one non-nil handler", i, route.handlers)
		}
	}
	if len(api.uses) != 0 {
		t.Errorf("api endpoint middleware = %#v, want none", api.uses)
	}

	t.Run("nil clock uses the real clock", func(t *testing.T) {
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
		missingReg := moduleTestRegistry(t, f, router, "test-ledger")
		if _, err := desc.New(t.Context(), missingReg); !errors.Is(err, core.ErrMissingProvider) {
			t.Errorf("New error = %v, want ErrMissingProvider", err)
		}
	})

	t.Run("missing api endpoint fails Init", func(t *testing.T) {
		emptyRouter := &moduleFakeRouter{endpoints: map[string]*moduleFakeEndpoint{}}
		emptyReg := moduleTestRegistry(t, f, emptyRouter)
		emptyInstance, err := desc.New(t.Context(), emptyReg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := desc.Init(t.Context(), emptyReg, emptyInstance); err == nil {
			t.Error("Init succeeded without an api endpoint")
		}
	})

	t.Run("wrong instance fails Init", func(t *testing.T) {
		if err := desc.Init(t.Context(), reg, struct{}{}); err == nil {
			t.Error("Init succeeded with a non-module instance")
		}
	})
}

// TestModuleStoppingFlag checks the Stop callback sets the module stopping
// flag and ignores other instances.
func TestModuleStoppingFlag(t *testing.T) {
	f := newModuleFixture(t)
	desc := Module(Options{Clock: f.clock})
	if err := desc.Stop(t.Context(), nil, f.m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !f.m.isStopping(context.Background()) {
		t.Error("module is not stopping after Stop")
	}
	for _, instance := range []any{struct{}{}, (*module)(nil)} {
		if err := desc.Stop(t.Context(), nil, instance); err != nil {
			t.Errorf("Stop(%T): %v", instance, err)
		}
	}
}
