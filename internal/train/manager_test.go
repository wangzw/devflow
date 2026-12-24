package train

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

const managerTestHang = 5 * time.Second

var managerTestNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

type managerTestClock struct {
	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
	timers []chan time.Time
}

func newManagerTestClock() *managerTestClock {
	return &managerTestClock{now: managerTestNow}
}

func (c *managerTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *managerTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.delays = append(c.delays, d)
		c.timers = append(c.timers, ch)
	}
	c.mu.Unlock()
	return ch
}

func (c *managerTestClock) durations() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.delays...)
}

func (c *managerTestClock) timerCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

func (c *managerTestClock) fireLast() bool {
	c.mu.Lock()
	if len(c.timers) == 0 {
		c.mu.Unlock()
		return false
	}
	ch := c.timers[len(c.timers)-1]
	now := c.now
	c.mu.Unlock()
	ch <- now
	return true
}

type managerTestExternal struct {
	external.Service
	mu         sync.Mutex
	projects   []external.Project
	listErr    error
	listCalls  int
	tokenCalls int
}

func (e *managerTestExternal) List(tx *gorm.DB) ([]external.Project, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if tx == nil {
		return nil, errors.New("manager_test: List called with nil transaction")
	}
	e.listCalls++
	if e.listErr != nil {
		return nil, e.listErr
	}
	return append([]external.Project(nil), e.projects...), nil
}

func (e *managerTestExternal) Token(context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tokenCalls++
	return "manager-test-token", nil
}

func (e *managerTestExternal) setProjects(projects ...external.Project) {
	e.mu.Lock()
	e.projects = append([]external.Project(nil), projects...)
	e.mu.Unlock()
}

func (e *managerTestExternal) setListErr(err error) {
	e.mu.Lock()
	e.listErr = err
	e.mu.Unlock()
}

func (e *managerTestExternal) projectSnapshot() []external.Project {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]external.Project(nil), e.projects...)
}

func (e *managerTestExternal) counts() (listCalls, tokenCalls int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.listCalls, e.tokenCalls
}

type managerTestSessions struct {
	session.Service
}

func (*managerTestSessions) Require(context.Context, *gorm.DB) (session.Caller, error) {
	return session.Caller{}, apperr.New(apperr.NoSessionKey, "session has no identifier; start it with the startup script")
}

func (*managerTestSessions) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

type managerTestRecorder struct {
	mu      sync.Mutex
	names   []string
	labels  []map[string]string
	seconds []float64
}

func (r *managerTestRecorder) RecordHistogram(name string, labels map[string]string, seconds float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
	r.labels = append(r.labels, labels)
	r.seconds = append(r.seconds, seconds)
}

var _ metrics.Recorder = (*managerTestRecorder)(nil)

func (r *managerTestRecorder) snapshot() ([]string, []map[string]string, []float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...), append([]map[string]string(nil), r.labels...), append([]float64(nil), r.seconds...)
}

type managerTestFactory struct {
	github.Factory
	views []string
}

func (f *managerTestFactory) View(target string) github.Client {
	f.views = append(f.views, target)
	return nil
}

type managerTestFactoryHook struct {
	mu      sync.Mutex
	configs []github.Config
	factory github.Factory
	errFor  func(github.Config) error
}

func (h *managerTestFactoryHook) install(t *testing.T) {
	t.Helper()
	saved := newManagerGitHubFactory
	newManagerGitHubFactory = func(cfg github.Config) (github.Factory, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.configs = append(h.configs, cfg)
		if h.errFor != nil {
			if err := h.errFor(cfg); err != nil {
				return nil, err
			}
		}
		if h.factory != nil {
			return h.factory, nil
		}
		return &managerTestFactory{}, nil
	}
	t.Cleanup(func() { newManagerGitHubFactory = saved })
}

func (h *managerTestFactoryHook) snapshot() []github.Config {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]github.Config(nil), h.configs...)
}

type managerTestEventLog struct {
	mu     sync.Mutex
	events []string
	svcs   map[external.ProjectID]*Service
}

func newManagerTestEventLog() *managerTestEventLog {
	return &managerTestEventLog{svcs: make(map[external.ProjectID]*Service)}
}

func (l *managerTestEventLog) add(event string) {
	l.mu.Lock()
	l.events = append(l.events, event)
	l.mu.Unlock()
}

func (l *managerTestEventLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

func (l *managerTestEventLog) service(id external.ProjectID) *Service {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.svcs[id]
}

type managerTestBackground struct {
	log       *managerTestEventLog
	id        external.ProjectID
	failStart bool
}

func (b *managerTestBackground) Start(context.Context) error {
	b.log.add("start:" + strconv.Itoa(int(b.id)))
	if b.failStart {
		return errors.New("manager_test: background start failed")
	}
	return nil
}

func (b *managerTestBackground) Stop(context.Context) error {
	b.log.add("stop:" + strconv.Itoa(int(b.id)))
	return nil
}

func (*managerTestBackground) WaitIdle(context.Context) error { return nil }

// managerTestUseBaselineSeams resets runtimeSeams to the skeleton defaults
// while keeping the status source hook owned by this unit. It isolates manager
// tests from sibling units' init registrations and restores the prior hooks on
// cleanup.
func managerTestUseBaselineSeams(t *testing.T) {
	t.Helper()
	statusSource := runtimeSeams.newStatusSource
	runtimeTestUseSkeletonSeams(t)
	if statusSource != nil {
		runtimeSeams.newStatusSource = statusSource
	}
	managerTestAssertSiblingSeamsAbsent(t)
}

func managerTestAssertSiblingSeamsAbsent(t *testing.T) {
	t.Helper()
	if runtimeSeams.newArbiter != nil ||
		runtimeSeams.newActionExecutor != nil ||
		runtimeSeams.registerCheckActions != nil ||
		runtimeSeams.newCleanupLoop != nil ||
		runtimeSeams.newCapacityPoller != nil ||
		runtimeSeams.newRunFollower != nil ||
		runtimeSeams.newPostCommitHooks != nil {
		t.Fatal("manager baseline still has sibling runtime seams installed")
	}
}

func managerTestInstallBackground(t *testing.T, log *managerTestEventLog, failFor external.ProjectID) {
	t.Helper()
	managerTestUseBaselineSeams(t)
	saved := runtimeSeams
	seams := saved
	seams.newCleanupLoop = func(s *Service) backgroundService {
		log.mu.Lock()
		log.svcs[s.project.ID] = s
		log.mu.Unlock()
		log.add("new:" + strconv.Itoa(int(s.project.ID)))
		return &managerTestBackground{log: log, id: s.project.ID, failStart: s.project.ID == failFor}
	}
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
}

type managerTestHookBackground struct {
	start func(context.Context) error
	stop  func(context.Context) error
}

func (b *managerTestHookBackground) Start(ctx context.Context) error {
	if b.start != nil {
		return b.start(ctx)
	}
	return nil
}

func (b *managerTestHookBackground) Stop(ctx context.Context) error {
	if b.stop != nil {
		return b.stop(ctx)
	}
	return nil
}

func (*managerTestHookBackground) WaitIdle(context.Context) error { return nil }

func managerTestInstallBackgroundHooks(t *testing.T, newLoop func(*Service) backgroundService) {
	t.Helper()
	managerTestUseBaselineSeams(t)
	saved := runtimeSeams
	seams := saved
	seams.newCleanupLoop = newLoop
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
}

// TestManagerBaselineSeamsIgnoreSiblingHooks simulates sibling units' init
// hooks being present and checks the baseline clears them before a runtime is
// created.
func TestManagerBaselineSeamsIgnoreSiblingHooks(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	var calls atomic.Int64
	log := newManagerTestEventLog()
	runtimeSeams = runtimeHooks{
		newArbiter: func(*Service) failureArbiterRuntime {
			calls.Add(1)
			return &seamTestArbiter{}
		},
		newActionExecutor: func(*Service) actionRuntime {
			calls.Add(1)
			return &seamTestAction{}
		},
		registerCheckActions: func(*Service, failureArbiterRuntime, actionRuntime) { calls.Add(1) },
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension {
			calls.Add(1)
			return noopTickExtension{}
		},
		newCleanupLoop: func(*Service) backgroundService {
			calls.Add(1)
			return &managerTestBackground{log: log, id: 1}
		},
		newCapacityPoller: func(*Service, failureArbiterRuntime) backgroundService {
			calls.Add(1)
			return &managerTestBackground{log: log, id: 2}
		},
		newRunFollower: func(*Service) backgroundService {
			calls.Add(1)
			return &managerTestBackground{log: log, id: 3}
		},
		newStatusSource: newDefaultStatusSource,
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			calls.Add(1)
			return runtimePostCommitHooks{}
		},
		stages:           seamTestStages{},
		runTick:          func(*targetActor, context.Context) error { calls.Add(1); return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { calls.Add(1); return false, nil },
		bootstrapRuntime: func(*Service, context.Context) { calls.Add(1) },
	}
	managerTestUseBaselineSeams(t)
	if runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil ||
		runtimeSeams.registerCheckActions != nil || runtimeSeams.newCleanupLoop != nil ||
		runtimeSeams.newCapacityPoller != nil || runtimeSeams.newRunFollower != nil ||
		runtimeSeams.newPostCommitHooks != nil {
		t.Fatal("baseline left sibling hooks set")
	}
	if runtimeSeams.newStatusSource == nil {
		t.Fatal("baseline dropped the status source hook")
	}

	ext := &managerTestExternal{}
	ext.setProjects(managerTestProject(121, "acme/baseline"))
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	rt := managerTestRuntimeSnapshot(m)[121]
	if rt == nil || !rt.svc.started {
		t.Fatal("runtime not started under baseline seams")
	}
	if calls.Load() != 0 {
		t.Fatalf("sibling hooks called %d times, want 0", calls.Load())
	}
	managerTestStop(t, m)
}

func managerTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main", Clone: "/tmp/" + name}
}

func managerTestConfig(project external.Project) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = project.Target
	if cfg.DefaultTarget == "" {
		cfg.DefaultTarget = "main"
	}
	cfg.AllowedTargets = []string{"main", "release"}
	return cfg
}

func managerTestOptions(t *testing.T, ext *managerTestExternal, clk *managerTestClock) ManagerOptions {
	t.Helper()
	if ext == nil {
		ext = &managerTestExternal{}
	}
	if clk == nil {
		clk = newManagerTestClock()
	}
	return ManagerOptions{
		DB:       newStoreTestDB(t),
		External: ext,
		Sessions: &managerTestSessions{},
		Clock:    clk,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ConfigFor: func(project external.Project) (Config, error) {
			return managerTestConfig(project), nil
		},
		ProjectSyncInterval: time.Hour,
	}
}

func managerTestStart(t *testing.T, m *Manager, ctx context.Context) {
	t.Helper()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Manager.Start() error = %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), managerTestHang)
		defer cancel()
		_ = m.Stop(cleanupCtx)
	})
}

func managerTestStop(t *testing.T, m *Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
	defer cancel()
	if err := m.Stop(ctx); err != nil {
		t.Fatalf("Manager.Stop() error = %v", err)
	}
}

func managerTestRuntimeSnapshot(m *Manager) map[external.ProjectID]*managerRuntime {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[external.ProjectID]*managerRuntime, len(m.runtimes))
	for id, rt := range m.runtimes {
		out[id] = rt
	}
	return out
}

func managerTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(managerTestHang)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestManagerStopClosesSubscribers checks that Stop closes every current
// subscriber channel and clears the subscribe table.
func TestManagerStopClosesSubscribers(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(77, "acme/app"))
	first := m.Subscribe()
	second := m.Subscribe()
	if first == second {
		t.Fatal("Subscribe returned the same channel twice")
	}
	managerTestStart(t, m, nil)
	managerTestStop(t, m)
	subscribeTestExpectClosed(t, first, "first subscriber after Stop")
	subscribeTestExpectClosed(t, second, "second subscriber after Stop")

	m.subMu.Lock()
	remaining := len(m.subs)
	m.subMu.Unlock()
	if remaining != 0 {
		t.Fatalf("subscriber table size after Stop = %d, want 0", remaining)
	}

	addedAfterStop := m.Subscribe()
	managerTestStop(t, m)
	subscribeTestExpectClosed(t, addedAfterStop, "subscriber added after Stop closed by next Stop")
}

func TestManagerNewValidatesOptionsAndDefaults(t *testing.T) {
	base := managerTestOptions(t, nil, nil)

	cases := []struct {
		name   string
		mutate func(*ManagerOptions)
		check  func(error) bool
	}{
		{name: "missing db", mutate: func(o *ManagerOptions) { o.DB = nil }, check: func(err error) bool { return err != nil && strings.Contains(err.Error(), "database") }},
		{name: "missing external", mutate: func(o *ManagerOptions) { o.External = nil }, check: func(err error) bool { return err != nil && strings.Contains(err.Error(), "external") }},
		{name: "missing sessions", mutate: func(o *ManagerOptions) { o.Sessions = nil }, check: func(err error) bool { return err != nil && strings.Contains(err.Error(), "session") }},
		{name: "missing config provider", mutate: func(o *ManagerOptions) { o.ConfigFor = nil }, check: func(err error) bool {
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
				return false
			}
			key, _, _, ok := configErr.ConfigParts()
			return ok && key == "train.config"
		}},
		{name: "negative interval", mutate: func(o *ManagerOptions) { o.ProjectSyncInterval = -time.Second }, check: func(err error) bool { return err != nil && strings.Contains(err.Error(), "interval") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := base
			tc.mutate(&opts)
			m, err := NewManager(opts)
			if m != nil || !tc.check(err) {
				t.Fatalf("NewManager() = (%v, %v), want error matching check", m, err)
			}
		})
	}

	ext := &managerTestExternal{}
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	opts.ProjectSyncInterval = 0
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	if m == nil {
		t.Fatal("NewManager() = nil, want manager")
	}
	if m.state != managerStateNew {
		t.Errorf("initial state = %v, want new", m.state)
	}
	if m.runtimes == nil || len(m.runtimes) != 0 {
		t.Errorf("runtimes = %v, want empty initialized map", m.runtimes)
	}
	if m.clock != clk || m.logger != opts.Logger || m.githubAPI != defaultGitHubAPI || m.syncInterval != defaultProjectSyncInterval {
		t.Errorf("defaults = clock:%v logger:%v api:%q interval:%s", m.clock != clk, m.logger != opts.Logger, m.githubAPI, m.syncInterval)
	}
	serviceTestRequireMetricsNoop(t, m.recorder)
	if listCalls, tokenCalls := ext.counts(); listCalls != 0 || tokenCalls != 0 {
		t.Errorf("NewManager performed external work: list=%d token=%d", listCalls, tokenCalls)
	}
	if len(clk.durations()) != 0 {
		t.Errorf("NewManager registered timers: %v", clk.durations())
	}

	customClock := newManagerTestClock()
	customLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	customRecorder := &managerTestRecorder{}
	opts.Clock = customClock
	opts.Logger = customLogger
	opts.Recorder = customRecorder
	opts.GitHubAPI = "http://127.0.0.1:9999"
	opts.ProjectSyncInterval = 25 * time.Millisecond
	m, err = NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager(custom) error = %v", err)
	}
	if m.clock != customClock || m.logger != customLogger || m.recorder != customRecorder ||
		m.githubAPI != "http://127.0.0.1:9999" || m.syncInterval != 25*time.Millisecond {
		t.Errorf("custom options not preserved: clock=%v logger=%v recorder=%v api=%q interval=%s",
			m.clock == customClock, m.logger == customLogger, m.recorder == customRecorder, m.githubAPI, m.syncInterval)
	}
}

// TestManagerDefaultRecorderUsesMetricsNoop checks a Manager built without a
// recorder defaults to the shared metrics no-op recorder and reader.
func TestManagerDefaultRecorderUsesMetricsNoop(t *testing.T) {
	ext := &managerTestExternal{}
	m, err := NewManager(managerTestOptions(t, ext, newManagerTestClock()))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	serviceTestRequireMetricsNoop(t, m.recorder)
}

// TestManagerWithoutMetricsRecorderRecordsNoHistograms checks a started
// Manager propagates project wrappers around its no-op recorder to Services
// and the REST factory without producing readable histograms.
func TestManagerWithoutMetricsRecorderRecordsNoHistograms(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	ext.setProjects(managerTestProject(131, "acme/noop"))
	opts := managerTestOptions(t, ext, newManagerTestClock())
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	reader := serviceTestRequireMetricsNoop(t, m.recorder)
	rt := managerTestRuntimeSnapshot(m)[131]
	if rt == nil || rt.svc == nil {
		t.Fatal("project runtime missing after Start")
	}
	configs := hook.snapshot()
	if len(configs) != 1 || configs[0].Recorder == nil {
		t.Fatalf("factory configs = %+v, want one config with recorder", configs)
	}
	svcWrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
	if !ok || svcWrapper.base != m.recorder || svcWrapper.project != rt.project.Name {
		t.Errorf("Service recorder = %#v, want project wrapper for %s", rt.svc.recorder, rt.project.Name)
	}
	factoryWrapper, ok := configs[0].Recorder.(projectMetricsRecorder)
	if !ok || factoryWrapper != svcWrapper {
		t.Errorf("factory recorder = %#v, want Service project wrapper %#v", configs[0].Recorder, svcWrapper)
	}
	configs[0].Recorder.RecordHistogram("devflow_github_request_duration_seconds", github.Labels{
		"method": "BranchHead", "outcome": "ok",
	}, 0.1)
	rt.svc.recordTickDuration("main", opts.Clock.Now())
	if got := reader.Histograms(); len(got) != 0 {
		t.Fatalf("histograms = %v, want none", got)
	}
	managerTestStop(t, m)
}

// TestManagerMetricsNoopRecorderInjectedFromSharedMetrics checks
// metrics.NewNoop can be injected into ManagerOptions.Recorder and flows
// through project wrappers to Service and REST factory without histograms.
func TestManagerMetricsNoopRecorderInjectedFromSharedMetrics(t *testing.T) {
	managerTestUseBaselineSeams(t)
	noop, reader := metrics.NewNoop()
	shared := noop
	restRecorder := shared
	ext := &managerTestExternal{}
	project := managerTestProject(141, "acme/noop-explicit")
	ext.setProjects(project)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Recorder = restRecorder
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	if m.recorder != noop {
		t.Fatalf("manager recorder = %#v, want injected metrics.NewNoop recorder", m.recorder)
	}
	managerTestStart(t, m, nil)
	rt := managerTestRuntimeSnapshot(m)[project.ID]
	if rt == nil || rt.svc == nil {
		t.Fatal("project runtime missing after Start")
	}
	configs := hook.snapshot()
	if len(configs) != 1 || configs[0].Recorder == nil {
		t.Fatalf("factory configs = %+v, want one config with recorder", configs)
	}
	svcWrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
	if !ok || svcWrapper.base != noop || svcWrapper.project != project.Name {
		t.Errorf("Service recorder = %#v, want project wrapper around noop for %s", rt.svc.recorder, project.Name)
	}
	if _, nested := svcWrapper.base.(projectMetricsRecorder); nested {
		t.Errorf("Service recorder base = %#v, want unwrapped noop recorder", svcWrapper.base)
	}
	factoryWrapper, ok := configs[0].Recorder.(projectMetricsRecorder)
	if !ok || factoryWrapper != svcWrapper {
		t.Errorf("factory recorder = %#v, want Service project wrapper %#v", configs[0].Recorder, svcWrapper)
	}
	rt.svc.recordTickDuration("main", opts.Clock.Now())
	configs[0].Recorder.RecordHistogram("devflow_github_request_duration_seconds", github.Labels{
		"method": "BranchHead", "outcome": "ok",
	}, 0.2)
	if got := reader.Histograms(); got == nil || len(got) != 0 {
		t.Fatalf("histograms = %v, want empty slice", got)
	}
	managerTestStop(t, m)
}

func TestManagerProjectRecorderExplicitNoopBase(t *testing.T) {
	noop, reader := metrics.NewNoop()
	base := noop
	rec := projectMetricsRecorder{base: base, project: "acme/app"}
	rec.RecordHistogram("devflow_github_request_duration_seconds", github.Labels{
		"method": "BranchHead", "outcome": "ok",
	}, 0.25)
	rec.RecordHistogram("devflow_tick_duration_seconds", nil, 0)
	if got := reader.Histograms(); got == nil || len(got) != 0 {
		t.Fatalf("histograms = %v, want empty slice", got)
	}
}

// TestManagerProjectRecorderSingleWrapRecordsOnce checks manager project
// wrappers stay one level deep and each service or REST call records one
// sample with the project label added once.
func TestManagerProjectRecorderSingleWrapRecordsOnce(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	project := managerTestProject(142, "acme/single")
	ext.setProjects(project)
	recorder := &managerTestRecorder{}
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Recorder = recorder
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	rt := managerTestRuntimeSnapshot(m)[project.ID]
	if rt == nil || rt.svc == nil {
		t.Fatal("project runtime missing after Start")
	}
	configs := hook.snapshot()
	if len(configs) != 1 || configs[0].Recorder == nil {
		t.Fatalf("factory configs = %+v, want one config with recorder", configs)
	}
	svcWrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
	if !ok || svcWrapper.base != recorder || svcWrapper.project != project.Name {
		t.Fatalf("Service recorder = %#v, want project wrapper around recorder for %s", rt.svc.recorder, project.Name)
	}
	if _, nested := svcWrapper.base.(projectMetricsRecorder); nested {
		t.Errorf("Service recorder base = %#v, want unwrapped recorder", svcWrapper.base)
	}
	factoryWrapper, ok := configs[0].Recorder.(projectMetricsRecorder)
	if !ok || factoryWrapper != svcWrapper {
		t.Fatalf("factory recorder = %#v, want Service project wrapper %#v", configs[0].Recorder, svcWrapper)
	}

	rt.svc.recordTickDuration("main", opts.Clock.Now())
	names, labels, seconds := recorder.snapshot()
	if len(names) != 1 || names[0] != "devflow_tick_duration_seconds" || len(seconds) != 1 || seconds[0] != 0 {
		t.Fatalf("tick samples = %v/%v, want one zero-second tick sample", names, seconds)
	}
	if len(labels[0]) != 2 || labels[0]["target"] != "main" || labels[0]["project"] != project.Name {
		t.Errorf("tick labels = %v, want target=main project=%s", labels[0], project.Name)
	}

	configs[0].Recorder.RecordHistogram("devflow_github_request_duration_seconds", github.Labels{
		"method": "BranchHead", "outcome": "ok",
	}, 0.2)
	names, labels, seconds = recorder.snapshot()
	if len(names) != 2 || names[1] != "devflow_github_request_duration_seconds" ||
		len(seconds) != 2 || seconds[1] != 0.2 {
		t.Fatalf("request samples = %v/%v, want second request sample of 0.2s", names, seconds)
	}
	if len(labels[1]) != 3 || labels[1]["method"] != "BranchHead" ||
		labels[1]["outcome"] != "ok" || labels[1]["project"] != project.Name {
		t.Errorf("request labels = %v, want method/outcome/project=%s", labels[1], project.Name)
	}
	managerTestStop(t, m)
}

func TestManagerStartZeroProjectsIdempotentAndStopsCleanly(t *testing.T) {
	ext := &managerTestExternal{}
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	opts.ProjectSyncInterval = 25 * time.Millisecond
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	if listCalls, tokenCalls := ext.counts(); listCalls != 1 || tokenCalls != 0 {
		t.Errorf("after Start counts = list:%d token:%d, want 1/0", listCalls, tokenCalls)
	}
	if got := clk.durations(); len(got) != 1 || got[0] != 25*time.Millisecond {
		t.Errorf("sync loop timers = %v, want [25ms]", got)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("second Start() error = %v", err)
	}
	if listCalls, _ := ext.counts(); listCalls != 1 {
		t.Errorf("second Start listed projects %d times, want 1", listCalls)
	}
	if len(managerTestRuntimeSnapshot(m)) != 0 {
		t.Error("runtimes non-empty with zero projects")
	}
	managerTestStop(t, m)
	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop() error = %v", err)
	}
	m.mu.Lock()
	state, cancel, done := m.state, m.syncCancel, m.syncDone
	m.mu.Unlock()
	if state != managerStateStopped || cancel != nil || done != nil {
		t.Errorf("after Stop state=%v cancel=%v done=%v, want stopped/nil/nil", state, cancel != nil, done)
	}
}

func TestManagerStartTwoProjectsStableKeys(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	ext.setProjects(
		managerTestProject(11, "acme/one"),
		managerTestProject(12, "acme/two"),
	)
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	runtimes := managerTestRuntimeSnapshot(m)
	if len(runtimes) != 2 {
		t.Fatalf("runtimes = %d, want 2", len(runtimes))
	}
	p1 := runtimes[11]
	p2 := runtimes[12]
	if p1 == nil || p2 == nil || p1.svc == p2.svc {
		t.Fatalf("runtimes not distinct: p1=%v p2=%v", p1, p2)
	}
	for id, rt := range map[external.ProjectID]*managerRuntime{11: p1, 12: p2} {
		wantKey := fmt.Sprintf("project:%d", id)
		if got := rt.svc.repoKey(); got != wantKey {
			t.Errorf("project %d repoKey = %q, want %q", id, got, wantKey)
		}
		if !rt.svc.started || rt.svc.isStopping() {
			t.Errorf("project %d service not started cleanly: started=%v stopping=%v", id, rt.svc.started, rt.svc.isStopping())
		}
		if rt.project.ID != id || rt.svc.project.ID != id {
			t.Errorf("project %d stored IDs = %d/%d", id, rt.project.ID, rt.svc.project.ID)
		}
		if rt.cfg.DefaultTarget != "main" || rt.svc.cfg.DefaultTarget != "main" {
			t.Errorf("project %d cfg default target = %q/%q", id, rt.cfg.DefaultTarget, rt.svc.cfg.DefaultTarget)
		}
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 1 || tokenCalls != 0 {
		t.Errorf("counts = list:%d token:%d, want 1/0", listCalls, tokenCalls)
	}
	for _, id := range []external.ProjectID{11, 12} {
		key := fmt.Sprintf("project:%d", id)
		var count int64
		if err := opts.DB.Table("train_targets").Where("repo = ? AND target = ?", key, "main").Count(&count).Error; err != nil {
			t.Fatalf("counting target for %s: %v", key, err)
		}
		if count != 1 {
			t.Errorf("target rows for %s = %d, want 1", key, count)
		}
	}

	managerTestStop(t, m)
	for id, rt := range map[external.ProjectID]*managerRuntime{11: p1, 12: p2} {
		rt.svc.mu.Lock()
		started, actors, tickDone := rt.svc.started, len(rt.svc.actors), rt.svc.tickDone
		rt.svc.mu.Unlock()
		if started || actors != 0 || tickDone != nil {
			t.Errorf("project %d service after Stop: started=%v actors=%d tickDone=%v", id, started, actors, tickDone)
		}
	}
	if len(managerTestRuntimeSnapshot(m)) != 0 {
		t.Error("runtime map not cleared by Stop")
	}
}

func TestManagerFactoryBuildsSharedRestConfig(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	ext.setProjects(
		managerTestProject(21, "acme/app"),
		managerTestProject(22, "borg/tool"),
	)
	clk := newManagerTestClock()
	recorder := &managerTestRecorder{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts := managerTestOptions(t, ext, clk)
	opts.Logger = logger
	opts.Recorder = recorder
	opts.GitHubAPI = "http://127.0.0.1:9123"
	opts.ConfigFor = func(project external.Project) (Config, error) {
		cfg := managerTestConfig(project)
		if project.ID == 21 {
			cfg.PollInterval = 5 * time.Second
		} else {
			cfg.PollInterval = time.Minute
		}
		return cfg, nil
	}
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	configs := hook.snapshot()
	if len(configs) != 2 {
		t.Fatalf("factory configs = %d, want 2", len(configs))
	}
	byOwner := make(map[string]github.Config, len(configs))
	for _, cfg := range configs {
		byOwner[cfg.Owner] = cfg
	}
	first, ok := byOwner["acme"]
	if !ok {
		t.Fatalf("missing acme factory config: %+v", configs)
	}
	if first.Repo != "app" || first.BaseURL != "http://127.0.0.1:9123" {
		t.Errorf("acme config = repo:%q base:%q", first.Repo, first.BaseURL)
	}
	if first.BackoffMax != 5*time.Second {
		t.Errorf("acme BackoffMax = %s, want 5s", first.BackoffMax)
	}
	if first.Token != "" || first.TokenSource == nil {
		t.Errorf("acme token config = Token:%q TokenSource:%v, want empty token with TokenSource", first.Token, first.TokenSource != nil)
	}
	if first.Now == nil || first.After == nil || first.Recorder == nil {
		t.Errorf("acme hooks missing: Now=%v After=%v Recorder=%v", first.Now != nil, first.After != nil, first.Recorder != nil)
	}
	if first.APIVersion != "" || first.UserAgent != "" || first.RequestTimeout != 0 || first.ETagCapacity != 0 {
		t.Errorf("acme should use github defaults, got %+v", first)
	}
	second, ok := byOwner["borg"]
	if !ok {
		t.Fatalf("missing borg factory config: %+v", configs)
	}
	if second.Repo != "tool" || second.BackoffMax != 20*time.Second {
		t.Errorf("borg config = repo:%q backoff:%s, want tool/20s", second.Repo, second.BackoffMax)
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 1 || tokenCalls != 0 {
		t.Errorf("counts after Start = list:%d token:%d, want 1/0 (lazy auth)", listCalls, tokenCalls)
	}
	if first.Now().IsZero() {
		t.Error("Now returned zero time")
	}
	if first.After == nil {
		t.Error("After is nil")
	}

	requestLabels := map[string]string{"op": "get"}
	first.Recorder.RecordHistogram("devflow_github_request_duration_seconds", requestLabels, 0.5)
	names, labels, seconds := recorder.snapshot()
	if len(names) != 1 || names[0] != "devflow_github_request_duration_seconds" ||
		len(labels) != 1 || len(labels[0]) != 2 || labels[0]["op"] != "get" ||
		labels[0]["project"] != "acme/app" || len(seconds) != 1 || seconds[0] != 0.5 {
		t.Errorf("recorder sample = %v/%v/%v, want devflow_github_request_duration_seconds op=get project=acme/app 0.5", names, labels, seconds)
	}
	if _, ok := requestLabels["project"]; ok {
		t.Errorf("caller labels mutated: %v", requestLabels)
	}

	token, err := first.TokenSource.Token(context.Background())
	if err != nil || token != "manager-test-token" {
		t.Fatalf("TokenSource.Token() = (%q, %v), want external token", token, err)
	}
	if _, tokenCalls := ext.counts(); tokenCalls != 1 {
		t.Errorf("token calls after explicit Token() = %d, want 1", tokenCalls)
	}

	runtimes := managerTestRuntimeSnapshot(m)
	for id, rt := range runtimes {
		if rt.svc.githubClient != nil {
			t.Errorf("project %d githubClient = %v, want nil", id, rt.svc.githubClient)
		}
		if rt.svc.githubFactory == nil {
			t.Errorf("project %d githubFactory = nil", id)
		}
		if rt.svc.clock != clk || rt.svc.logger != logger || rt.svc.external != ext || rt.svc.db != opts.DB {
			t.Errorf("project %d Service options not propagated", id)
		}
		wrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
		if !ok || wrapper.base != recorder || wrapper.project != rt.project.Name {
			t.Errorf("project %d Service recorder = %#v, want project wrapper for %q", id, rt.svc.recorder, rt.project.Name)
		}
	}
	managerTestStop(t, m)
}

func TestManagerFactoryDefaultAPIAndFailureCleanup(t *testing.T) {
	t.Run("default api uses github.New", func(t *testing.T) {
		managerTestUseBaselineSeams(t)
		ext := &managerTestExternal{}
		ext.setProjects(managerTestProject(31, "acme/default"))
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.GitHubAPI = ""
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		if m.githubAPI != defaultGitHubAPI {
			t.Errorf("githubAPI = %q, want %q", m.githubAPI, defaultGitHubAPI)
		}
		managerTestStart(t, m, nil)
		rt := managerTestRuntimeSnapshot(m)[31]
		if rt == nil || rt.svc.githubFactory == nil {
			t.Fatal("Service missing github factory from default github.New")
		}
		if rt.svc.githubFactory.View("main") == nil {
			t.Error("github factory View returned nil client")
		}
		if _, tokenCalls := ext.counts(); tokenCalls != 0 {
			t.Errorf("default Start accessed token %d times", tokenCalls)
		}
		managerTestStop(t, m)
	})

	t.Run("factory error cleans up earlier project", func(t *testing.T) {
		ext := &managerTestExternal{}
		ext.setProjects(
			managerTestProject(32, "acme/ok"),
			managerTestProject(33, "acme/bad"),
		)
		log := newManagerTestEventLog()
		managerTestInstallBackground(t, log, 0)
		hook := &managerTestFactoryHook{
			factory: &managerTestFactory{},
			errFor: func(cfg github.Config) error {
				if cfg.Owner == "acme" && cfg.Repo == "bad" {
					return errors.New("factory boom")
				}
				return nil
			},
		}
		hook.install(t)
		opts := managerTestOptions(t, ext, newManagerTestClock())
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		err = m.Start(context.Background())
		if err == nil || !strings.Contains(err.Error(), "acme/bad") || !strings.Contains(err.Error(), "factory boom") {
			t.Fatalf("Start() error = %v, want project header and factory error", err)
		}
		if len(managerTestRuntimeSnapshot(m)) != 0 {
			t.Error("runtime map not cleaned after factory failure")
		}
		if svc := log.service(32); svc == nil || svc.started {
			t.Errorf("earlier project service = %v, want stopped", svc)
		}
	})
}

func TestManagerStartupInvalidConfigNamesProjectAndKey(t *testing.T) {
	cases := []struct {
		name    string
		cfgerr  func(external.Project) (Config, error)
		wantKey string
	}{
		{
			name: "invalid config value",
			cfgerr: func(project external.Project) (Config, error) {
				cfg := managerTestConfig(project)
				if project.ID == 42 {
					cfg.PollInterval = 0
				}
				return cfg, nil
			},
			wantKey: "train.poll-interval",
		},
		{
			name: "config provider error",
			cfgerr: func(project external.Project) (Config, error) {
				if project.ID == 42 {
					return Config{}, apperr.NewConfigError("train.cleanup-interval", "1s", "must be at least 1m")
				}
				return managerTestConfig(project), nil
			},
			wantKey: "train.cleanup-interval",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext := &managerTestExternal{}
			ext.setProjects(
				managerTestProject(41, "acme/good"),
				managerTestProject(42, "acme/broken"),
			)
			log := newManagerTestEventLog()
			managerTestInstallBackground(t, log, 0)
			hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
			hook.install(t)
			opts := managerTestOptions(t, ext, newManagerTestClock())
			opts.ConfigFor = tc.cfgerr
			m, err := NewManager(opts)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			before := coreTestSettledGoroutines(t)
			err = m.Start(context.Background())
			if err == nil {
				t.Fatal("Start() error = nil, want config error")
			}
			if !strings.Contains(err.Error(), "acme/broken") || !strings.Contains(err.Error(), tc.wantKey) {
				t.Errorf("Start() error = %v, want project name and key %q", err, tc.wantKey)
			}
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
				t.Errorf("Start() error does not wrap apperr config error: %v", err)
			} else if key, _, _, ok := configErr.ConfigParts(); !ok || key != tc.wantKey {
				t.Errorf("Start() error config key = %q (ok=%v), want %q: %v", key, ok, tc.wantKey, err)
			}
			if len(managerTestRuntimeSnapshot(m)) != 0 {
				t.Error("runtime map not empty after startup config failure")
			}
			if got := log.snapshot(); len(got) != 3 || got[0] != "new:41" || got[1] != "start:41" || got[2] != "stop:41" {
				t.Errorf("background events = %v, want [new:41 start:41 stop:41]", got)
			}
			if svc := log.service(41); svc == nil {
				t.Fatal("project 41 service not created")
			} else {
				svc.mu.Lock()
				started, actors := svc.started, len(svc.actors)
				svc.mu.Unlock()
				if started || actors != 0 {
					t.Errorf("project 41 service after cleanup: started=%v actors=%d", started, actors)
				}
			}
			if log.service(42) != nil {
				t.Error("invalid project 42 service was created")
			}
			m.mu.Lock()
			state := m.state
			m.mu.Unlock()
			if state != managerStateNew {
				t.Errorf("state after failed Start = %v, want new", state)
			}
			coreTestWaitGoroutinesAtMost(t, before+1, "startup config failure cleanup")
		})
	}
}

func TestManagerStartFailureStopsOtherRuntimes(t *testing.T) {
	ext := &managerTestExternal{}
	ext.setProjects(
		managerTestProject(51, "acme/first"),
		managerTestProject(52, "acme/failing"),
	)
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 52)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	before := coreTestSettledGoroutines(t)
	err = m.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "acme/failing") || !strings.Contains(err.Error(), "starting service") {
		t.Fatalf("Start() error = %v, want failing project start error", err)
	}
	if len(managerTestRuntimeSnapshot(m)) != 0 {
		t.Error("runtime map not cleaned after start failure")
	}
	events := log.snapshot()
	if len(events) < 5 || events[0] != "new:51" || events[1] != "start:51" || events[2] != "new:52" || events[3] != "start:52" || events[4] != "stop:51" {
		t.Errorf("background events = %v, want first started, failing attempted, first stopped", events)
	}
	if svc := log.service(51); svc == nil || svc.started {
		t.Errorf("first project service = %v, want stopped", svc)
	}
	coreTestWaitGoroutinesAtMost(t, before+1, "start failure cleanup")
}

func TestManagerProjectSyncUnchangedKeepsRuntime(t *testing.T) {
	ext := &managerTestExternal{}
	ext.setProjects(managerTestProject(61, "acme/steady"))
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	configCalls := 0
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.ConfigFor = func(project external.Project) (Config, error) {
		configCalls++
		cfg := managerTestConfig(project)
		limit := 3
		cfg.MaxConcurrentJobs = &limit
		cfg.SelfHostedLabels = []string{"gpu"}
		cfg.AllowedTargets = []string{"main", "release"}
		return cfg, nil
	}
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	rt := managerTestRuntimeSnapshot(m)[61]
	if rt == nil {
		t.Fatal("project runtime missing after Start")
	}
	eventsBefore := log.snapshot()
	configBefore := configCalls
	factoryBefore := len(hook.snapshot())

	// Equivalent normalized configs with fresh slices/pointers must not restart.
	if err := m.ensureProjectRuntime(context.Background(), managerTestProject(61, "acme/steady")); err != nil {
		t.Fatalf("ensureProjectRuntime() error = %v", err)
	}
	if got := managerTestRuntimeSnapshot(m)[61]; got != rt {
		t.Errorf("equivalent config replaced runtime: %p vs %p", got, rt)
	}
	if configCalls <= configBefore {
		t.Error("sync did not consult ConfigFor")
	}
	if len(hook.snapshot()) != factoryBefore {
		t.Error("unchanged sync rebuilt GitHub factory")
	}
	if got := log.snapshot(); len(got) != len(eventsBefore) {
		t.Errorf("unchanged sync events = %v, want %v", got, eventsBefore)
	}
	managerTestStop(t, m)
}

func TestManagerProjectSyncMetadataRestartOrder(t *testing.T) {
	ext := &managerTestExternal{}
	project := managerTestProject(71, "acme/app")
	ext.setProjects(project)
	clk := newManagerTestClock()
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	var configOverride Config
	opts := managerTestOptions(t, ext, clk)
	opts.ConfigFor = func(p external.Project) (Config, error) {
		cfg := managerTestConfig(p)
		if configOverride.PollInterval > 0 {
			cfg.PollInterval = configOverride.PollInterval
		}
		if len(configOverride.SelfHostedLabels) > 0 {
			cfg.SelfHostedLabels = append([]string(nil), configOverride.SelfHostedLabels...)
		}
		return cfg, nil
	}
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	first := managerTestRuntimeSnapshot(m)[71]
	if first == nil {
		t.Fatal("initial runtime missing")
	}
	repoKey := first.svc.repoKey()
	if repoKey != "project:71" {
		t.Fatalf("repoKey = %q, want project:71", repoKey)
	}
	head := "abcdef0123456789abcdef0123456789abcdef01"
	seg := &segmentRow{
		Repo:       repoKey,
		Target:     "main",
		Branch:     "train/main/feature",
		Kind:       "segment",
		Base:       head,
		Head:       head,
		State:      "accepted",
		AcceptedAt: managerTestNow,
	}
	if err := first.svc.store.insertSegment(opts.DB, seg); err != nil {
		t.Fatalf("insertSegment() error = %v", err)
	}

	runRestart := func(name string, change func(*external.Project), mutateConfig func(*Config), verify func(*managerRuntime)) {
		t.Run(name, func(t *testing.T) {
			prev := managerTestRuntimeSnapshot(m)[71]
			if prev == nil {
				t.Fatal("previous runtime missing")
			}
			beforeEvents := log.snapshot()
			current := ext.projectSnapshot()[0]
			updated := current
			if change != nil {
				change(&updated)
			}
			ext.setProjects(updated)
			if mutateConfig != nil {
				mutateConfig(&configOverride)
			}
			m.syncRegisteredProjects(context.Background())
			after := managerTestRuntimeSnapshot(m)[71]
			if after == nil {
				t.Fatal("runtime missing after metadata change")
			}
			if after.svc == prev.svc {
				t.Fatal("metadata change did not replace runtime")
			}
			prev.svc.mu.Lock()
			oldStarted, oldActors := prev.svc.started, len(prev.svc.actors)
			prev.svc.mu.Unlock()
			if oldStarted || oldActors != 0 {
				t.Errorf("old service still running: started=%v actors=%d", oldStarted, oldActors)
			}
			after.svc.mu.Lock()
			newStarted := after.svc.started
			after.svc.mu.Unlock()
			if !newStarted {
				t.Error("new service not started")
			}
			events := log.snapshot()[len(beforeEvents):]
			if len(events) < 3 || events[0] != "stop:71" || events[1] != "new:71" || events[2] != "start:71" {
				t.Errorf("restart events = %v, want stop:71 before new:71/start:71", events)
			}
			if after.svc.repoKey() != "project:71" {
				t.Errorf("repoKey after rename = %q, want project:71", after.svc.repoKey())
			}
			verify(after)
		})
	}

	runRestart("clone", func(p *external.Project) { p.Clone = "/tmp/clone-moved" }, nil, func(rt *managerRuntime) {
		if rt.svc.project.Clone != "/tmp/clone-moved" {
			t.Errorf("clone = %q, want moved", rt.svc.project.Clone)
		}
	})
	runRestart("name", func(p *external.Project) { p.Name = "acme/renamed" }, nil, func(rt *managerRuntime) {
		if rt.svc.project.Name != "acme/renamed" {
			t.Errorf("name = %q, want acme/renamed", rt.svc.project.Name)
		}
		found, ok, err := rt.svc.store.segmentByID(opts.DB, "project:71", seg.ID)
		if err != nil || !ok || found.Branch != seg.Branch {
			t.Errorf("segment state not preserved across rename: found=%v ok=%v err=%v", found, ok, err)
		}
	})
	runRestart("target", func(p *external.Project) { p.Target = "release" }, nil, func(rt *managerRuntime) {
		if rt.svc.project.Target != "release" || rt.svc.cfg.DefaultTarget != "release" {
			t.Errorf("target change not applied: project=%q cfg=%q", rt.svc.project.Target, rt.svc.cfg.DefaultTarget)
		}
	})
	runRestart("config", nil, func(cfg *Config) {
		cfg.PollInterval = 30 * time.Second
		cfg.SelfHostedLabels = []string{"arm64"}
	}, func(rt *managerRuntime) {
		if rt.svc.cfg.PollInterval != 30*time.Second || len(rt.svc.cfg.SelfHostedLabels) != 1 || rt.svc.cfg.SelfHostedLabels[0] != "arm64" {
			t.Errorf("config change not applied: %+v", rt.svc.cfg)
		}
	})

	last := managerTestRuntimeSnapshot(m)[71]
	before := log.snapshot()
	if err := m.ensureProjectRuntime(context.Background(), ext.projectSnapshot()[0]); err != nil {
		t.Fatalf("unchanged ensure error = %v", err)
	}
	if got := managerTestRuntimeSnapshot(m)[71]; got != last {
		t.Error("unchanged ensure replaced runtime")
	}
	if len(log.snapshot()) != len(before) {
		t.Error("unchanged ensure emitted lifecycle events")
	}
	if len(hook.snapshot()) < 4 {
		t.Errorf("factory configs = %d, want rebuilt on each metadata change", len(hook.snapshot()))
	}
	managerTestStop(t, m)
}

func TestManagerProjectSyncAddRemoveAndErrors(t *testing.T) {
	ext := &managerTestExternal{}
	ext.setProjects(managerTestProject(81, "acme/one"))
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	var configMu sync.Mutex
	var configErrFor external.ProjectID
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.ConfigFor = func(project external.Project) (Config, error) {
		configMu.Lock()
		failing := configErrFor
		configMu.Unlock()
		if project.ID == failing {
			return Config{}, apperr.NewConfigError("train.poll-interval", "0", "must be greater than 0")
		}
		return managerTestConfig(project), nil
	}
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	first := managerTestRuntimeSnapshot(m)[81]
	if first == nil {
		t.Fatal("project 81 missing")
	}

	ext.setProjects(managerTestProject(81, "acme/one"), managerTestProject(82, "acme/two"))
	m.syncRegisteredProjects(context.Background())
	runtimes := managerTestRuntimeSnapshot(m)
	if runtimes[81] != first {
		t.Error("unchanged project 81 runtime replaced while adding project 82")
	}
	if runtimes[82] == nil || !runtimes[82].svc.started {
		t.Fatal("new project 82 runtime not started")
	}
	if runtimes[82].svc.repoKey() != "project:82" {
		t.Errorf("project 82 repoKey = %q", runtimes[82].svc.repoKey())
	}
	second := runtimes[82]

	// List errors are logged and leave existing runtimes unchanged.
	ext.setListErr(errors.New("list unavailable"))
	m.syncRegisteredProjects(context.Background())
	if got := managerTestRuntimeSnapshot(m); got[81] != first || got[82] != second {
		t.Error("list error disturbed existing runtimes")
	}
	ext.setListErr(nil)

	// Config error on a new project logs and retries without creating it.
	ext.setProjects(
		managerTestProject(81, "acme/one"),
		managerTestProject(82, "acme/two"),
		managerTestProject(83, "acme/three"),
	)
	configMu.Lock()
	configErrFor = 83
	configMu.Unlock()
	m.syncRegisteredProjects(context.Background())
	if managerTestRuntimeSnapshot(m)[83] != nil {
		t.Error("project 83 started despite config error")
	}
	if managerTestRuntimeSnapshot(m)[82] != second {
		t.Error("project 82 runtime disturbed by new project config error")
	}
	configMu.Lock()
	configErrFor = 0
	configMu.Unlock()
	m.syncRegisteredProjects(context.Background())
	if rt := managerTestRuntimeSnapshot(m)[83]; rt == nil || !rt.svc.started {
		t.Error("project 83 not started after config recovered")
	}

	// Config error on an existing project keeps its last valid runtime.
	configMu.Lock()
	configErrFor = 82
	configMu.Unlock()
	m.syncRegisteredProjects(context.Background())
	if managerTestRuntimeSnapshot(m)[82] != second {
		t.Error("existing runtime replaced or stopped during config error")
	}
	if !second.svc.started {
		t.Error("existing runtime stopped during config error")
	}
	configMu.Lock()
	configErrFor = 0
	configMu.Unlock()

	// Removing a project stops and removes its runtime.
	ext.setProjects(managerTestProject(81, "acme/one"), managerTestProject(83, "acme/three"))
	m.syncRegisteredProjects(context.Background())
	runtimes = managerTestRuntimeSnapshot(m)
	if runtimes[82] != nil {
		t.Error("removed project 82 still in runtime map")
	}
	if runtimes[81] != first {
		t.Error("project 81 runtime changed on removal of 82")
	}
	second.svc.mu.Lock()
	started, actors := second.svc.started, len(second.svc.actors)
	second.svc.mu.Unlock()
	if started || actors != 0 {
		t.Errorf("removed project 82 service running: started=%v actors=%d", started, actors)
	}

	// Removed project 82 is not resurrected by ensure of another project.
	if err := m.ensureProjectRuntime(context.Background(), managerTestProject(81, "acme/one")); err != nil {
		t.Fatalf("ensure project 81 error = %v", err)
	}
	if managerTestRuntimeSnapshot(m)[82] != nil {
		t.Error("removed project 82 resurrected")
	}
	managerTestStop(t, m)
}

func TestManagerStopIdempotentRefusesNewRuntimeAndNoLeak(t *testing.T) {
	ext := &managerTestExternal{}
	ext.setProjects(managerTestProject(91, "acme/one"))
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	configCalls := 0
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.ConfigFor = func(project external.Project) (Config, error) {
		configCalls++
		return managerTestConfig(project), nil
	}
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	before := coreTestSettledGoroutines(t)
	managerTestStart(t, m, nil)
	callsAfterStart := configCalls
	rt := managerTestRuntimeSnapshot(m)[91]
	if rt == nil {
		t.Fatal("project 91 runtime missing")
	}
	managerTestStop(t, m)
	rt.svc.mu.Lock()
	started, actors := rt.svc.started, len(rt.svc.actors)
	rt.svc.mu.Unlock()
	if started || actors != 0 {
		t.Errorf("service after Stop: started=%v actors=%d", started, actors)
	}
	if len(managerTestRuntimeSnapshot(m)) != 0 {
		t.Error("runtimes not cleared")
	}
	if stopErr := m.Stop(context.Background()); stopErr != nil {
		t.Fatalf("second Stop() error = %v", stopErr)
	}
	if ensureErr := m.ensureProjectRuntime(context.Background(), managerTestProject(92, "acme/two")); !errors.Is(ensureErr, errManagerStopping) {
		t.Fatalf("ensure after Stop error = %v, want errManagerStopping", ensureErr)
	}
	if configCalls != callsAfterStart || managerTestRuntimeSnapshot(m)[92] != nil {
		t.Error("new runtime created after Stop")
	}
	coreTestWaitGoroutinesAtMost(t, before+1, "manager stop")

	// A reconcile already in progress when Stop begins must not install a runtime.
	ext2 := &managerTestExternal{}
	ext2.setProjects(managerTestProject(93, "acme/three"))
	entered := make(chan struct{})
	release := make(chan struct{})
	opts2 := managerTestOptions(t, ext2, newManagerTestClock())
	opts2.ConfigFor = func(project external.Project) (Config, error) {
		if project.ID == 94 {
			close(entered)
			<-release
		}
		return managerTestConfig(project), nil
	}
	m2, err := NewManager(opts2)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m2, nil)
	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- m2.ensureProjectRuntime(context.Background(), managerTestProject(94, "acme/four"))
	}()
	select {
	case <-entered:
	case <-time.After(managerTestHang):
		t.Fatal("ensure did not reach ConfigFor")
	}
	stopDone := make(chan error, 1)
	go func() { stopDone <- m2.Stop(context.Background()) }()
	managerTestWaitFor(t, "manager stopping state", func() bool { return m2.managerStopping() })
	close(release)
	select {
	case err := <-ensureDone:
		if !errors.Is(err, errManagerStopping) {
			t.Errorf("racing ensure error = %v, want errManagerStopping", err)
		}
	case <-time.After(managerTestHang):
		t.Fatal("ensure did not finish during Stop")
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Errorf("Stop() error = %v", err)
		}
	case <-time.After(managerTestHang):
		t.Fatal("Stop did not finish")
	}
	if managerTestRuntimeSnapshot(m2)[94] != nil {
		t.Error("runtime 94 installed during Stop")
	}
	if rt := managerTestRuntimeSnapshot(m2)[93]; rt != nil {
		t.Error("project 93 runtime not cleared")
	}
}

// TestManagerStartWithBlockedGitHubDoesNotBlock checks Manager.Start returns
// while a project's startup bootstrap is blocked and Stop cancels it when the
// hook honors context.
func TestManagerStartWithBlockedGitHubDoesNotBlock(t *testing.T) {
	managerTestUseBaselineSeams(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	saved := runtimeSeams
	seams := saved
	seams.bootstrapRuntime = func(_ *Service, ctx context.Context) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })

	ext := &managerTestExternal{}
	project := managerTestProject(201, "acme/blocked")
	ext.setProjects(project)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	startDone := make(chan error, 1)
	go func() { startDone <- m.Start(context.Background()) }()
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Manager.Start() error = %v", err)
		}
	case <-time.After(managerTestHang):
		t.Fatal("Manager.Start blocked on GitHub bootstrap")
	}
	select {
	case <-entered:
	case <-time.After(managerTestHang):
		t.Fatal("bootstrap hook never ran")
	}
	m.mu.Lock()
	state := m.state
	m.mu.Unlock()
	if state != managerStateRunning {
		t.Fatalf("manager state after Start = %v, want running", state)
	}
	if rt := managerTestRuntimeSnapshot(m)[project.ID]; rt == nil || !rt.svc.started {
		t.Fatalf("runtime after Start = %+v, want started runtime", rt)
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 1 || tokenCalls != 0 {
		t.Errorf("external counts after Start = list:%d token:%d, want 1/0", listCalls, tokenCalls)
	}

	managerTestStop(t, m)
	m.mu.Lock()
	state = m.state
	m.mu.Unlock()
	if state != managerStateStopped {
		t.Fatalf("manager state after Stop = %v, want stopped", state)
	}
}

// TestManagerStopCancelsLifecycleBeforeWaiting checks Stop cancels the
// lifecycle context and active project-operation contexts before waiting, so
// an operation blocked on its context unblocks instead of timing Stop out.
func TestManagerStopCancelsLifecycleBeforeWaiting(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	m, err := NewManager(managerTestOptions(t, ext, newManagerTestClock()))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	m.mu.Lock()
	lifeCtx := m.lifecycleCtx
	m.mu.Unlock()
	if lifeCtx == nil || lifeCtx.Err() != nil {
		t.Fatalf("lifecycle context after Start = %v, want live", lifeCtx)
	}

	entered := make(chan struct{})
	opCanceled := make(chan struct{})
	opDone := make(chan error, 1)
	go func() {
		opDone <- m.runProjectOp(context.Background(), 202, "acme/op", func(opCtx context.Context) error {
			close(entered)
			<-opCtx.Done()
			close(opCanceled)
			return opCtx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(managerTestHang):
		t.Fatal("project operation did not start")
	}

	stopCtx, cancelStop := context.WithTimeout(context.Background(), managerTestHang)
	err = m.Stop(stopCtx)
	cancelStop()
	if err != nil {
		t.Fatalf("Manager.Stop() error = %v, want nil", err)
	}
	select {
	case <-opCanceled:
	case <-time.After(managerTestHang):
		t.Fatal("project operation context was not canceled by Stop")
	}
	select {
	case opErr := <-opDone:
		if !errors.Is(opErr, context.Canceled) {
			t.Errorf("project operation error = %v, want context canceled", opErr)
		}
	case <-time.After(managerTestHang):
		t.Fatal("project operation did not finish")
	}
	if !errors.Is(lifeCtx.Err(), context.Canceled) {
		t.Errorf("lifecycle context error after Stop = %v, want context canceled", lifeCtx.Err())
	}
	m.mu.Lock()
	state, ops := m.state, len(m.ops)
	m.mu.Unlock()
	if state != managerStateStopped || ops != 0 {
		t.Errorf("manager after Stop = state:%v ops:%d, want stopped/0", state, ops)
	}
}

// TestManagerStopBoundedWhenGitHubIgnoresContext checks Stop returns within a
// shortened cleanup timeout with a deadline error when a startup call ignores
// context, leaving the manager stopping with the runtime tracked for retry.
func TestManagerStopBoundedWhenGitHubIgnoresContext(t *testing.T) {
	managerTestUseBaselineSeams(t)
	oldTimeout := managerCleanupTimeout
	managerCleanupTimeout = 150 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		unblock()
		managerCleanupTimeout = oldTimeout
	})
	saved := runtimeSeams
	seams := saved
	seams.bootstrapRuntime = func(*Service, context.Context) {
		close(entered)
		<-release
	}
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })

	ext := &managerTestExternal{}
	project := managerTestProject(203, "acme/stuck")
	ext.setProjects(project)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	select {
	case <-entered:
	case <-time.After(managerTestHang):
		t.Fatal("bootstrap hook never ran")
	}
	if rt := managerTestRuntimeSnapshot(m)[project.ID]; rt == nil {
		t.Fatal("project runtime missing after Start")
	}

	stopDone := make(chan error, 1)
	started := time.Now()
	go func() { stopDone <- m.Stop(context.Background()) }()
	select {
	case err := <-stopDone:
		elapsed := time.Since(started)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("bounded Stop error = %v, want context deadline exceeded", err)
		}
		if elapsed > time.Second {
			t.Fatalf("bounded Stop took %s, want within cleanup timeout", elapsed)
		}
	case <-time.After(managerTestHang):
		t.Fatal("Manager.Stop hung while startup ignored context")
	}
	m.mu.Lock()
	state := m.state
	m.mu.Unlock()
	if state != managerStateStopping {
		t.Fatalf("manager state after timed-out Stop = %v, want stopping", state)
	}
	if rt := managerTestRuntimeSnapshot(m)[project.ID]; rt == nil {
		t.Fatal("undrained runtime was dropped from manager tracking")
	}

	unblock()
	retryCtx, cancelRetry := context.WithTimeout(context.Background(), managerTestHang)
	defer cancelRetry()
	if err := m.Stop(retryCtx); err != nil {
		t.Fatalf("retry Stop() error = %v", err)
	}
	m.mu.Lock()
	state, lifeCtx := m.state, m.lifecycleCtx
	m.mu.Unlock()
	if state != managerStateStopped || lifeCtx != nil {
		t.Errorf("manager after retry Stop = state:%v lifecycleCtx:%v, want stopped/nil", state, lifeCtx)
	}
	if remaining := managerTestRuntimeSnapshot(m); len(remaining) != 0 {
		t.Errorf("runtimes after retry Stop = %d, want 0", len(remaining))
	}
}

func TestManagerProjectSyncLoopIntervalAndCancellation(t *testing.T) {
	t.Run("default and custom interval", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			interval time.Duration
			want     time.Duration
		}{
			{name: "default", interval: 0, want: 2 * time.Second},
			{name: "custom", interval: 25 * time.Millisecond, want: 25 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ext := &managerTestExternal{}
				clk := newManagerTestClock()
				opts := managerTestOptions(t, ext, clk)
				opts.ProjectSyncInterval = tc.interval
				m, err := NewManager(opts)
				if err != nil {
					t.Fatalf("NewManager() error = %v", err)
				}
				managerTestStart(t, m, nil)
				if got := clk.durations(); len(got) != 1 || got[0] != tc.want {
					t.Errorf("clock durations = %v, want [%s]", got, tc.want)
				}
				managerTestStop(t, m)
			})
		}
	})

	t.Run("start context cancellation stops loop", func(t *testing.T) {
		ext := &managerTestExternal{}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		managerTestStart(t, m, ctx)
		m.mu.Lock()
		done := m.syncDone
		m.mu.Unlock()
		if done == nil {
			t.Fatal("syncDone = nil while running")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(managerTestHang):
			t.Fatal("sync loop did not exit after Start context cancellation")
		}
		managerTestStop(t, m)
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("second Stop() after context cancel error = %v", err)
		}
	})
}

func TestManagerRuntimeSyncLoopPeriodicScan(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	opts.ProjectSyncInterval = 40 * time.Millisecond
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	if timerCount := clk.timerCount(); timerCount != 1 {
		t.Fatalf("timers = %d, want 1 manager timer", timerCount)
	}
	if listCalls, _ := ext.counts(); listCalls != 1 {
		t.Fatalf("list calls after Start = %d, want 1", listCalls)
	}

	ext.setProjects(managerTestProject(101, "acme/periodic"))
	if !clk.fireLast() {
		t.Fatal("no manager timer to fire")
	}
	managerTestWaitFor(t, "periodic project addition", func() bool {
		listCalls, _ := ext.counts()
		return listCalls >= 2 && len(managerTestRuntimeSnapshot(m)) == 1 && clk.timerCount() >= 3
	})
	rt := managerTestRuntimeSnapshot(m)[101]
	if rt == nil || !rt.svc.started {
		t.Fatal("project 101 not started by periodic scan")
	}

	ext.setProjects()
	if !clk.fireLast() {
		t.Fatal("no next manager timer to fire")
	}
	managerTestWaitFor(t, "periodic project removal", func() bool {
		return len(managerTestRuntimeSnapshot(m)) == 0
	})
	rt.svc.mu.Lock()
	started, actors := rt.svc.started, len(rt.svc.actors)
	rt.svc.mu.Unlock()
	if started || actors != 0 {
		t.Errorf("removed service running: started=%v actors=%d", started, actors)
	}
	managerTestStop(t, m)
}

func TestManagerProjectSyncDirectNoopAndCollapseState(t *testing.T) {
	managerTestUseBaselineSeams(t)
	// syncRegisteredProjectsForTest exercises the same reconciles without holding a timer.
	ext := &managerTestExternal{}
	ext.setProjects(managerTestProject(111, "acme/direct"))
	opts := managerTestOptions(t, ext, newManagerTestClock())
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	m.syncRegisteredProjects(context.Background())
	if rt := managerTestRuntimeSnapshot(m)[111]; rt == nil || !rt.svc.started {
		t.Error("direct sync did not start runtime")
	}
	managerTestStop(t, m)
}
