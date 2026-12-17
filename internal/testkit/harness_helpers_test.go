package testkit

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/worker"
)

type harnessTB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	messages []string
	cleanups []func()
}

func newHarnessTB(tb testing.TB) *harnessTB {
	return &harnessTB{TB: tb}
}

func (r *harnessTB) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *harnessTB) Error(args ...any) {
	r.record("%s", fmt.Sprint(args...))
}

func (r *harnessTB) Errorf(format string, args ...any) {
	r.record(format, args...)
}

func (r *harnessTB) Fatal(args ...any) {
	r.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *harnessTB) Fatalf(format string, args ...any) {
	r.record(format, args...)
	runtime.Goexit()
}

func (r *harnessTB) Fail() { r.record("Fail called") }

func (r *harnessTB) FailNow() {
	r.record("FailNow called")
	runtime.Goexit()
}

func (r *harnessTB) Cleanup(fn func()) {
	r.mu.Lock()
	r.cleanups = append(r.cleanups, fn)
	r.mu.Unlock()
}

func (r *harnessTB) didFail() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *harnessTB) failureMessages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func (r *harnessTB) runCleanups() {
	for {
		r.mu.Lock()
		if len(r.cleanups) == 0 {
			r.mu.Unlock()
			return
		}
		fn := r.cleanups[len(r.cleanups)-1]
		r.cleanups = r.cleanups[:len(r.cleanups)-1]
		r.mu.Unlock()
		fn()
	}
}

func runInHarnessGoroutine(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	<-done
}

func harnessMigrations(tb testing.TB) core.Module {
	return dbtest.Migrations(tb, map[string]string{
		"0001_probe.sql": "CREATE TABLE probe (id INTEGER PRIMARY KEY AUTOINCREMENT, value TEXT NOT NULL);",
	})
}

type probeService interface {
	Insert(value string) error
	Values() ([]string, error)
	Trigger()
}

type probeState struct {
	stops    atomic.Int32
	runs     atomic.Int32
	idleN    atomic.Int32
	mu       sync.Mutex
	runTimes []time.Time
}

func (s *probeState) stopCount() int { return int(s.stops.Load()) }
func (s *probeState) runCount() int  { return int(s.runs.Load()) }

func (s *probeState) times() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.runTimes...)
}

type probeFactory struct {
	name       string
	every      time.Duration
	minBackoff time.Duration
	maxBackoff time.Duration
	state      *probeState
	run        func(context.Context, *loopProbe) error
}

func newProbeFactory(name string, every time.Duration, run func(context.Context, *loopProbe) error) *probeFactory {
	return &probeFactory{name: name, every: every, state: &probeState{}, run: run}
}

func (f *probeFactory) module(clk clock.Clock) core.Module {
	return core.Module{
		Name: f.name,
		Requires: []core.Requirement{
			{Token: (*speeddb.Database)(nil)},
		},
		Provides: []core.Provision{
			{Token: (*probeService)(nil)},
			{Token: (*worker.Idler)(nil)},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[speeddb.Database](reg)
			if err != nil {
				return nil, err
			}
			p := &loopProbe{factory: f, state: f.state, db: database.DB()}
			p.loop = worker.New(clk, worker.Options{
				Name:       f.name,
				Every:      f.every,
				MinBackoff: f.minBackoff,
				MaxBackoff: f.maxBackoff,
			}, func(ctx context.Context) error {
				f.state.runs.Add(1)
				f.state.mu.Lock()
				f.state.runTimes = append(f.state.runTimes, clk.Now())
				f.state.mu.Unlock()
				if f.run != nil {
					return f.run(ctx, p)
				}
				return nil
			})
			return p, nil
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			if p, ok := instance.(*loopProbe); ok && p != nil && p.loop != nil {
				p.loop.Start(ctx)
			}
			return nil
		},
		Stop: func(_ context.Context, _ *core.Registry, instance any) error {
			f.state.stops.Add(1)
			if p, ok := instance.(*loopProbe); ok && p != nil && p.loop != nil {
				p.loop.Stop()
			}
			return nil
		},
	}
}

type loopProbe struct {
	factory *probeFactory
	state   *probeState
	db      *gorm.DB
	loop    *worker.Loop
}

func (p *loopProbe) Insert(value string) error {
	return p.db.Exec("INSERT INTO probe (value) VALUES (?)", value).Error
}

func (p *loopProbe) Values() ([]string, error) {
	var rows []struct {
		Value string
	}
	if err := p.db.Raw("SELECT value FROM probe ORDER BY id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Value
	}
	return out, nil
}

func (p *loopProbe) Trigger() {
	if p.loop != nil {
		p.loop.Wake()
	}
}

func (p *loopProbe) Idle() bool {
	p.state.idleN.Add(1)
	return p.loop == nil || p.loop.Idle()
}

type lifecycleRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *lifecycleRecorder) add(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *lifecycleRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

func lifecycleModule(name string, rec *lifecycleRecorder, stopErr error) core.Module {
	return core.Module{
		Name: name,
		New: func(context.Context, *core.Registry) (any, error) {
			rec.add("new")
			return struct{}{}, nil
		},
		Start: func(context.Context, *core.Registry, any) error {
			rec.add("start")
			return nil
		},
		Stop: func(context.Context, *core.Registry, any) error {
			rec.add("stop")
			return stopErr
		},
	}
}

type testIdler struct {
	idle func() bool
}

func (i *testIdler) Idle() bool { return i.idle() }

func idlerModule(name string, idle func() bool) core.Module {
	return core.Module{
		Name: name,
		Provides: []core.Provision{
			{Token: (*worker.Idler)(nil)},
		},
		New: func(context.Context, *core.Registry) (any, error) {
			return &testIdler{idle: idle}, nil
		},
	}
}

type stuckIdler struct{}

func (*stuckIdler) Idle() bool { return false }

func stuckIdlerModule() core.Module {
	return core.Module{
		Name: "harness-stuck-idler",
		Provides: []core.Provision{
			{Token: (*worker.Idler)(nil)},
		},
		New: func(context.Context, *core.Registry) (any, error) {
			return &stuckIdler{}, nil
		},
	}
}

const sessionStubSpecDocument = `{
  "openapi": "3.1.0",
  "info": {"title": "devflow", "version": "v1"},
  "paths": {
    "/session/register": {
      "post": {
        "operationId": "session.register",
        "summary": "register a session",
        "description": "register a session",
        "requestBody": {
          "description": "registration body",
          "required": true,
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "additionalProperties": false,
                "properties": {
                  "name": {"type": "string"},
                  "directory": {"type": "string"},
                  "project": {"type": "string"},
                  "takeover": {"type": "boolean"}
                },
                "required": ["name"]
              }
            }
          }
        },
        "responses": {
          "200": {"description": "ok"}
        },
        "x-speed-mcp": {
          "servers": ["devflow"],
          "read_only": false,
          "destructive": false,
          "idempotent": false
        }
      }
    }
  }
}`

type stubSessionBody struct {
	Name      string  `json:"name"`
	Directory *string `json:"directory"`
	Project   *string `json:"project"`
	Takeover  *bool   `json:"takeover"`
}

type stubSessionResponse struct {
	Name      string  `json:"name"`
	Project   *string `json:"project"`
	Directory *string `json:"directory"`
}

var stubSessionRegisterOperation = speedhttp.NewOperation[stubSessionBody, stubSessionResponse](
	"session.register",
	http.MethodPost,
	"/session/register",
	"register a session",
	"register a session",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "registration body",
		Required:    true,
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "ok",
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

var sessionStubSpec = speedhttp.Spec{
	Endpoint: "api",
	Prefix:   "api",
	Version:  "v1",
	Document: []byte(sessionStubSpecDocument),
}

type stubRegisterCall struct {
	Path   string
	Target string
}

type stubSessionCall struct {
	Name      string
	Directory *string
	Project   *string
	Takeover  *bool
}

type scenarioStub struct {
	external.Service

	mu            sync.Mutex
	registerErr   error
	sessionErr    error
	registerCalls []stubRegisterCall
	sessionCalls  []stubSessionCall
	blockSession  <-chan struct{}
	entered       chan<- struct{}
	enteredOnce   sync.Once
}

func (s *scenarioStub) Register(_ context.Context, path, target string) (external.Project, error) {
	s.mu.Lock()
	s.registerCalls = append(s.registerCalls, stubRegisterCall{Path: path, Target: target})
	err := s.registerErr
	s.mu.Unlock()
	if err != nil {
		return external.Project{}, err
	}
	if target == "" {
		target = "main"
	}
	return external.Project{ID: 1, Name: projectFromClonePath(path), Target: target}, nil
}

func projectFromClonePath(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "clones" {
			return parts[i+1] + "/" + parts[i+2]
		}
	}
	return "unknown/repo"
}

func (s *scenarioStub) registerCallsCopy() []stubRegisterCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubRegisterCall(nil), s.registerCalls...)
}

func (s *scenarioStub) sessionCallsCopy() []stubSessionCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubSessionCall(nil), s.sessionCalls...)
}

func (s *scenarioStub) handleSessionRegister(ctx context.Context, in stubSessionBody) (stubSessionResponse, error) {
	s.mu.Lock()
	s.sessionCalls = append(s.sessionCalls, stubSessionCall{
		Name:      in.Name,
		Directory: cloneStringPtr(in.Directory),
		Project:   cloneStringPtr(in.Project),
		Takeover:  cloneBoolPtr(in.Takeover),
	})
	err := s.sessionErr
	block := s.blockSession
	entered := s.entered
	s.mu.Unlock()
	if entered != nil {
		s.enteredOnce.Do(func() { entered <- struct{}{} })
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return stubSessionResponse{}, ctx.Err()
		}
	}
	if err != nil {
		return stubSessionResponse{}, err
	}
	return stubSessionResponse{
		Name:      in.Name,
		Project:   cloneStringPtr(in.Project),
		Directory: cloneStringPtr(in.Directory),
	}, nil
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func scenarioModule(stub *scenarioStub) core.Module {
	return core.Module{
		Name: "harness-scenario",
		Requires: []core.Requirement{
			{Token: (*speedhttp.Router)(nil)},
		},
		Provides: []core.Provision{
			{Token: (*external.Service)(nil)},
		},
		Resources: []any{
			speedhttp.Operations{stubSessionRegisterOperation},
			sessionStubSpec,
		},
		New: func(context.Context, *core.Registry) (any, error) {
			return stub, nil
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			endpoint.Route(
				stubSessionRegisterOperation.Method,
				sessionStubSpec.ResolvePath(stubSessionRegisterOperation.Path),
				stubSessionRegisterOperation.Handle(apperr.Handler(stub.handleSessionRegister)),
			)
			return nil
		},
	}
}

type harnessMarkerPlugin struct {
	pluginName string
	installed  atomic.Bool
	db         atomic.Pointer[gorm.DB]
	initCount  atomic.Int32
}

func (p *harnessMarkerPlugin) Name() string {
	if p.pluginName != "" {
		return p.pluginName
	}
	return "harness-marker-plugin"
}

func (p *harnessMarkerPlugin) Initialize(db *gorm.DB) error {
	p.db.Store(db)
	p.installed.Store(true)
	p.initCount.Add(1)
	return nil
}

type closeFailPlugin struct {
	fail atomic.Bool
	pool atomic.Pointer[sql.DB]
}

func (p *closeFailPlugin) Name() string { return "harness-close-fail-plugin" }

func (p *closeFailPlugin) Initialize(db *gorm.DB) error {
	pool, ok := db.ConnPool.(*sql.DB)
	if !ok {
		return fmt.Errorf("testkit: database connection pool is %T, want *sql.DB", db.ConnPool)
	}
	p.pool.Store(pool)
	wrapped := &switchableConnPool{pool: pool, failClose: &p.fail}
	db.ConnPool = wrapped
	if db.Statement != nil {
		db.Statement.ConnPool = wrapped
	}
	return nil
}

type switchableConnPool struct {
	pool      *sql.DB
	failClose *atomic.Bool
	failCalls atomic.Int32
}

func (c *switchableConnPool) GetDBConn() (*sql.DB, error) {
	if c.failClose.Load() {
		// speed checks handle.DB() once before closing it, so the first call
		// after arming returns the pool and the closing call fails.
		if c.failCalls.Add(1) == 1 {
			return c.pool, nil
		}
		return nil, fmt.Errorf("testkit: injected connection pool close failure")
	}
	return c.pool, nil
}

func (c *switchableConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return c.pool.PrepareContext(ctx, query)
}

func (c *switchableConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return c.pool.ExecContext(ctx, query, args...)
}

func (c *switchableConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return c.pool.QueryContext(ctx, query, args...)
}

func (c *switchableConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return c.pool.QueryRowContext(ctx, query, args...)
}

func (c *switchableConnPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	return c.pool.BeginTx(ctx, opts)
}

type poolCapturePlugin struct {
	pool atomic.Pointer[sql.DB]
}

func (p *poolCapturePlugin) Name() string { return "harness-pool-capture-plugin" }

func (p *poolCapturePlugin) Initialize(db *gorm.DB) error {
	pool, ok := db.ConnPool.(*sql.DB)
	if !ok {
		return fmt.Errorf("testkit: database connection pool is %T, want *sql.DB", db.ConnPool)
	}
	p.pool.Store(pool)
	return nil
}

func withTestModules(modules ...func(host.Config, clock.Clock) []core.Module) Option {
	return withModules(func(c host.Config, clk clock.Clock) []core.Module {
		var out []core.Module
		for _, build := range modules {
			out = append(out, build(c, clk)...)
		}
		return out
	})
}

func staticModules(modules ...core.Module) func(host.Config, clock.Clock) []core.Module {
	return func(host.Config, clock.Clock) []core.Module {
		return modules
	}
}
