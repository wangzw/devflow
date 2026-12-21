package train

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const engineTestHang = 5 * time.Second

var engineTestBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type engineTestTimer struct {
	at time.Time
	ch chan time.Time
}

type engineTestClock struct {
	mu      sync.Mutex
	now     time.Time
	afterCh chan time.Duration
	timers  []*engineTestTimer
}

func newEngineTestClock() *engineTestClock {
	return &engineTestClock{now: engineTestBaseTime, afterCh: make(chan time.Duration, 16)}
}

func (c *engineTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *engineTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, &engineTestTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	select {
	case c.afterCh <- d:
	default:
	}
	return ch
}

func (c *engineTestClock) waitAfter(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.afterCh:
		return d
	case <-time.After(engineTestHang):
		t.Fatal("timed out waiting for clock.After")
		return 0
	}
}

func (c *engineTestClock) fireNext() bool {
	c.mu.Lock()
	if len(c.timers) == 0 {
		c.mu.Unlock()
		return false
	}
	timer := c.timers[0]
	c.timers = c.timers[1:]
	now := c.now
	c.mu.Unlock()
	timer.ch <- now
	return true
}

type engineTestExternal struct {
	external.Service
	tokenCalls atomic.Int64
}

func (e *engineTestExternal) Token(context.Context) (string, error) {
	e.tokenCalls.Add(1)
	return "", errors.New("engine_test: unexpected token access")
}

type engineTestGitHub struct {
	github.Client
	mu       sync.Mutex
	branches map[string]string
	errs     map[string]error
	calls    map[string]int
}

func newEngineTestGitHub(branches map[string]string) *engineTestGitHub {
	g := &engineTestGitHub{
		branches: make(map[string]string, len(branches)),
		errs:     make(map[string]error),
		calls:    make(map[string]int),
	}
	for branch, sha := range branches {
		g.branches[branch] = sha
	}
	return g
}

func (g *engineTestGitHub) setBranch(branch, sha string) {
	g.mu.Lock()
	g.branches[branch] = sha
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *engineTestGitHub) callCount(branch string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[branch]
}

func (g *engineTestGitHub) totalCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, count := range g.calls {
		total += count
	}
	return total
}

func (g *engineTestGitHub) BranchHead(_ context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.calls == nil {
		g.calls = make(map[string]int)
	}
	g.calls[branch]++
	if err := g.errs[branch]; err != nil {
		return "", err
	}
	if sha, ok := g.branches[branch]; ok {
		return sha, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

type engineTestPanicGitHub struct {
	github.Client
}

func (*engineTestPanicGitHub) BranchHead(context.Context, string) (string, error) {
	panic("engine_test: BranchHead called during Start")
}

type engineTestPanicFactory struct {
	github.Factory
}

func (*engineTestPanicFactory) View(string) github.Client {
	panic("engine_test: GitHub factory View called during Start")
}

type engineTestLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *engineTestLog) add(entry string) {
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	l.mu.Unlock()
}

func (l *engineTestLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

type engineTestBackground struct {
	name string
	log  *engineTestLog

	mu         sync.Mutex
	startErr   error
	stopErr    error
	startFn    func(context.Context) error
	stopFn     func(context.Context) error
	waitIdleFn func(context.Context) error
	starts     int
	stops      int
	waits      int
}

func (b *engineTestBackground) Start(ctx context.Context) error {
	b.mu.Lock()
	b.starts++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("start:" + b.name)
	}
	if b.startFn != nil {
		return b.startFn(ctx)
	}
	return b.startErr
}

func (b *engineTestBackground) Stop(ctx context.Context) error {
	b.mu.Lock()
	b.stops++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("stop:" + b.name)
	}
	if b.stopFn != nil {
		return b.stopFn(ctx)
	}
	return b.stopErr
}

func (b *engineTestBackground) WaitIdle(ctx context.Context) error {
	b.mu.Lock()
	b.waits++
	b.mu.Unlock()
	if b.waitIdleFn != nil {
		return b.waitIdleFn(ctx)
	}
	return nil
}

func (b *engineTestBackground) counts() (starts, stops, waits int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.stops, b.waits
}

type engineTestAction struct {
	actionRuntime
	mu    sync.Mutex
	stops int
}

func (*engineTestAction) Start(context.Context) error    { return nil }
func (*engineTestAction) WaitIdle(context.Context) error { return nil }

func (a *engineTestAction) Stop(context.Context) error {
	a.mu.Lock()
	a.stops++
	a.mu.Unlock()
	return nil
}

func (a *engineTestAction) stopCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stops
}

type engineTestArbiter struct {
	failureArbiterRuntime
	mu     sync.Mutex
	queued int
}

func (a *engineTestArbiter) queuedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queued
}

func (a *engineTestArbiter) setQueued(n int) {
	a.mu.Lock()
	a.queued = n
	a.mu.Unlock()
}

type engineTestWatcher struct {
	mu       sync.Mutex
	closed   bool
	closedCh chan struct{}
	events   int
}

func newEngineTestWatcher() *engineTestWatcher {
	return &engineTestWatcher{closedCh: make(chan struct{})}
}

func (w *engineTestWatcher) enqueue(Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.events++
	return true
}

func (w *engineTestWatcher) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	close(w.closedCh)
}

func (w *engineTestWatcher) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func engineTestProject() external.Project {
	return external.Project{ID: 7, Name: "acme/app", Target: "main"}
}

func engineTestProjectWithID(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func engineTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func engineTestDefaultSeams() runtimeHooks {
	return runtimeHooks{
		stages:           noopTickStages{},
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
}

func engineTestSetSeams(t *testing.T, seams runtimeHooks) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
}

func engineTestNewServiceWithSeams(t *testing.T, project external.Project, cfg Config, db *gorm.DB, ext external.Service, gh github.Client, clk *engineTestClock, seams runtimeHooks) *Service {
	t.Helper()
	engineTestSetSeams(t, seams)
	if clk == nil {
		clk = newEngineTestClock()
	}
	if ext == nil {
		ext = &engineTestExternal{}
	}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: ext,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	return svc
}

func engineTestNewServiceForProject(t *testing.T, project external.Project, cfg Config, db *gorm.DB, gh github.Client) *Service {
	t.Helper()
	return engineTestNewServiceWithSeams(t, project, cfg, db, nil, gh, nil, engineTestDefaultSeams())
}

func engineTestNewService(t *testing.T, cfg Config, db *gorm.DB, gh github.Client) *Service {
	t.Helper()
	return engineTestNewServiceForProject(t, engineTestProject(), cfg, db, gh)
}

func engineTestStart(t *testing.T, svc *Service) {
	t.Helper()
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
}

func engineTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(engineTestHang)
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

func engineTestSeedTarget(t *testing.T, svc *Service, db *gorm.DB, target string, baseline bool, invalid *time.Time) targetRow {
	t.Helper()
	row := targetRow{
		Repo:      svc.repoKey(),
		Target:    target,
		InvalidAt: invalid,
		Updated:   engineTestBaseTime,
	}
	if baseline {
		head := "1111111111111111111111111111111111111111"
		row.TargetHead = head
		row.NextBase = head
		row.LastLandedHead = head
	}
	if err := svc.store.createTarget(db, row); err != nil {
		t.Fatalf("createTarget(%s): %v", target, err)
	}
	return row
}

func engineTestServiceState(svc *Service) (started, stopping bool, actors int, tickDone chan struct{}) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.started, svc.stopping, len(svc.actors), svc.tickDone
}

func engineTestStartupDone(svc *Service) chan struct{} {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.startupDone
}

func engineTestWaitIdle(t *testing.T, svc *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
	defer cancel()
	if err := svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle() error = %v", err)
	}
}

func engineTestRequireProblem(t *testing.T, perr *apperr.Error, status int, codeSuffix string) {
	t.Helper()
	if perr == nil {
		t.Fatalf("problem = nil, want %s/%d", codeSuffix, status)
	}
	p := apperr.Problem(perr)
	wantType := ""
	if codeSuffix != "" {
		wantType = apperr.ProblemType(apperr.Code(codeSuffix))
	}
	if p.Status != status || (wantType != "" && p.Type != wantType) {
		t.Errorf("problem = %s/%d, want %s/%d", p.Type, p.Status, wantType, status)
	}
}

// TestServiceStartCreatesDefaultTargetAndBootstrap checks Start creates the
// project target row, brings up its actor, runs the bootstrap hook once during
// startup and is idempotent while started.
func TestServiceStartCreatesDefaultTargetAndBootstrap(t *testing.T) {
	var bootstrapCalls atomic.Int64
	seams := engineTestDefaultSeams()
	seams.bootstrapRuntime = func(*Service, context.Context) { bootstrapCalls.Add(1) }
	db := newStoreTestDB(t)
	clk := newEngineTestClock()
	ext := &engineTestExternal{}
	gh := newEngineTestGitHub(map[string]string{"main": "head-main"})
	svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db, ext, gh, clk, seams)

	engineTestStart(t, svc)
	engineTestWaitIdle(t, svc)

	if got := bootstrapCalls.Load(); got != 1 {
		t.Errorf("bootstrapRuntime calls = %d, want 1", got)
	}
	if gh.totalCalls() != 0 || ext.tokenCalls.Load() != 0 {
		t.Errorf("Start accessed GitHub/token: branch calls=%d token calls=%d", gh.totalCalls(), ext.tokenCalls.Load())
	}
	started, stopping, actors, tickDone := engineTestServiceState(svc)
	if !started || stopping || actors != 1 || tickDone == nil {
		t.Errorf("service state = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
	if startupDone := engineTestStartupDone(svc); startupDone == nil {
		t.Error("startupDone = nil while started")
	}
	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("default target lookup: found=%v err=%v", found, err)
	}
	if row.Repo != "project:7" || row.Target != "main" || row.TargetHead != "" || row.NextBase != "" || row.LastLandedHead != "" {
		t.Errorf("default target row = %+v, want empty baseline in project:7", row)
	}
	if !row.Updated.Equal(engineTestBaseTime) {
		t.Errorf("default target updated = %v, want %v", row.Updated, engineTestBaseTime)
	}
	workCtx := svc.workContext()
	if workCtx == nil || workCtx.Err() != nil {
		t.Errorf("workContext while started = %v", workCtx)
	}
	actor, ok := svc.actorByTarget("main")
	if !ok || actor.repo != "project:7" || actor.target != "main" {
		t.Fatalf("default actor = %+v ok=%v, want target main in project:7", actor, ok)
	}

	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("second Start() error = %v", err)
	}
	if got := bootstrapCalls.Load(); got != 1 {
		t.Errorf("bootstrapRuntime calls after second Start = %d, want 1", got)
	}

	if err := svc.Stop(context.Background()); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := svc.workContext().Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("workContext error after Stop = %v, want context canceled", err)
	}
	started, stopping, actors, tickDone = engineTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
	if startupDone := engineTestStartupDone(svc); startupDone != nil {
		t.Errorf("startupDone after Stop = %v, want nil", startupDone)
	}

	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("third Start() error = %v", err)
	}
	engineTestWaitIdle(t, svc)
	if got := bootstrapCalls.Load(); got != 2 {
		t.Errorf("bootstrapRuntime calls after restart = %d, want 2", got)
	}
	started, _, actors, _ = engineTestServiceState(svc)
	if !started || actors != 1 {
		t.Errorf("state after restart = started:%v actors:%d, want true/1", started, actors)
	}
}

// TestServiceStartBootstrapIsAsyncAndCancellable checks Start returns before a
// blocked bootstrap hook finishes, WaitIdle includes the pending startup work,
// Stop cancels the bootstrap context, and a timed-out Stop keeps startup state
// tracked for retry.
func TestServiceStartBootstrapIsAsyncAndCancellable(t *testing.T) {
	t.Run("start async and stop cancels bootstrap", func(t *testing.T) {
		entered := make(chan struct{})
		canceled := make(chan struct{})
		seams := engineTestDefaultSeams()
		seams.bootstrapRuntime = func(_ *Service, ctx context.Context) {
			close(entered)
			<-ctx.Done()
			close(canceled)
		}
		svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), newStoreTestDB(t), nil, nil, nil, seams)

		startDone := make(chan error, 1)
		go func() { startDone <- svc.Start(context.Background()) }()
		select {
		case err := <-startDone:
			if err != nil {
				t.Fatalf("Start() error = %v", err)
			}
		case <-time.After(engineTestHang):
			t.Fatal("Start blocked on bootstrap")
		}
		select {
		case <-entered:
		case <-time.After(engineTestHang):
			t.Fatal("bootstrap hook never ran")
		}

		idleCtx, cancelIdle := context.WithTimeout(context.Background(), 20*time.Millisecond)
		err := svc.WaitIdle(idleCtx)
		cancelIdle()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitIdle while bootstrap pending error = %v, want deadline exceeded", err)
		}

		stopCtx, cancelStop := context.WithTimeout(context.Background(), engineTestHang)
		err = svc.Stop(stopCtx)
		cancelStop()
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
		select {
		case <-canceled:
		case <-time.After(engineTestHang):
			t.Fatal("bootstrap context was not canceled by Stop")
		}
		started, stopping, actors, tickDone := engineTestServiceState(svc)
		if started || stopping || actors != 0 || tickDone != nil {
			t.Errorf("state after Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
		}
		if startupDone := engineTestStartupDone(svc); startupDone != nil {
			t.Errorf("startupDone after Stop = %v, want nil", startupDone)
		}
	})

	t.Run("timed out stop leaves startup tracked for retry", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		seams := engineTestDefaultSeams()
		seams.bootstrapRuntime = func(*Service, context.Context) {
			close(entered)
			<-release
		}
		svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), newStoreTestDB(t), nil, nil, nil, seams)

		engineTestStart(t, svc)
		select {
		case <-entered:
		case <-time.After(engineTestHang):
			t.Fatal("bootstrap hook never ran")
		}
		stopCtx, cancelStop := context.WithTimeout(context.Background(), 20*time.Millisecond)
		err := svc.Stop(stopCtx)
		cancelStop()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed-out Stop error = %v, want deadline exceeded", err)
		}
		started, stopping, _, tickDone := engineTestServiceState(svc)
		if !started || !stopping || tickDone == nil {
			t.Errorf("state after timed-out Stop = started:%v stopping:%v tickDone:%v, want true/true/non-nil",
				started, stopping, tickDone)
		}
		if startupDone := engineTestStartupDone(svc); startupDone == nil {
			t.Error("startupDone after timed-out Stop = nil, want tracked")
		}

		unblock()
		engineTestWaitIdle(t, svc)
		freshCtx, cancelFresh := context.WithTimeout(context.Background(), engineTestHang)
		defer cancelFresh()
		if err := svc.Stop(freshCtx); err != nil {
			t.Fatalf("retry Stop() error = %v", err)
		}
		started, stopping, actors, tickDone := engineTestServiceState(svc)
		if started || stopping || actors != 0 || tickDone != nil {
			t.Errorf("state after retry Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
		}
		if startupDone := engineTestStartupDone(svc); startupDone != nil {
			t.Errorf("startupDone after retry Stop = %v, want nil", startupDone)
		}
	})
}

// TestServiceStartNoGitHubOrTokenAccess checks Start performs no GitHub,
// factory or token access.
func TestServiceStartNoGitHubOrTokenAccess(t *testing.T) {
	engineTestSetSeams(t, engineTestDefaultSeams())
	db := newStoreTestDB(t)
	ext := &engineTestExternal{}
	svc, err := New(Options{
		Project:       engineTestProject(),
		Config:        engineTestConfig(),
		DB:            db,
		External:      ext,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:         newEngineTestClock(),
		GitHub:        &engineTestPanicGitHub{},
		GitHubFactory: &engineTestPanicFactory{},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	engineTestStart(t, svc)
	if ext.tokenCalls.Load() != 0 {
		t.Errorf("token calls during Start = %d, want 0", ext.tokenCalls.Load())
	}
}

// TestServiceStartRejectsMissingDBAndInvalidConfig checks Start validates its
// prerequisites before starting goroutines or touching GitHub.
func TestServiceStartRejectsMissingDBAndInvalidConfig(t *testing.T) {
	engineTestSetSeams(t, engineTestDefaultSeams())

	noDB, err := New(Options{
		Project: engineTestProject(),
		Config:  engineTestConfig(),
		Clock:   newEngineTestClock(),
	})
	if err != nil {
		t.Fatalf("New() without DB error = %v", err)
	}
	t.Cleanup(noDB.workCancel)
	startErr := noDB.Start(context.Background())
	if startErr == nil || !strings.Contains(startErr.Error(), "database is not configured") {
		t.Errorf("Start() without DB error = %v, want database is not configured", startErr)
	}
	started, _, _, tickDone := engineTestServiceState(noDB)
	if started || tickDone != nil {
		t.Errorf("service state after failed Start = started:%v tickDone:%v, want false/nil", started, tickDone)
	}

	db := newStoreTestDB(t)
	invalid := engineTestNewService(t, engineTestConfig(), db, &engineTestPanicGitHub{})
	invalid.mu.Lock()
	invalid.cfg = Config{}
	invalid.mu.Unlock()
	err = invalid.Start(context.Background())
	var configErr *apperr.Error
	if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
		t.Fatalf("Start() with invalid config error = %T %v, want *apperr.Error config-error", err, err)
	}
	key, _, _, ok := configErr.ConfigParts()
	if !ok || key != "train.default-target" {
		t.Errorf("ConfigParts key = %q (ok=%v), want train.default-target", key, ok)
	}
	started, _, _, tickDone = engineTestServiceState(invalid)
	if started || tickDone != nil {
		t.Errorf("invalid-config service state = started:%v tickDone:%v, want false/nil", started, tickDone)
	}

	stopping := engineTestNewService(t, engineTestConfig(), db, &engineTestPanicGitHub{})
	stopping.mu.Lock()
	stopping.stopping = true
	stopping.mu.Unlock()
	if err := stopping.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "stopping") {
		t.Errorf("Start() while stopping error = %v, want stopping", err)
	}
}

// TestServiceStartExtensionFailureRollsBack checks a failing extension start
// stops earlier extensions in reverse order and releases actors.
func TestServiceStartExtensionFailureRollsBack(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, nil)
	log := &engineTestLog{}
	extA := &engineTestBackground{name: "a", log: log}
	extB := &engineTestBackground{name: "b", log: log, startErr: errors.New("start failed")}
	svc.extensions = []backgroundService{extA, extB}

	err := svc.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "start failed") {
		t.Fatalf("Start() error = %v, want start failed", err)
	}
	if got := log.snapshot(); !reflect.DeepEqual(got, []string{"start:a", "start:b", "stop:a"}) {
		t.Errorf("lifecycle log = %v, want [start:a start:b stop:a]", got)
	}
	if starts, stops, _ := extA.counts(); starts != 1 || stops != 1 {
		t.Errorf("extA counts = starts:%d stops:%d, want 1/1", starts, stops)
	}
	started, stopping, actors, tickDone := engineTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after failed Start = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
	if len(svc.startedExtensions) != 0 {
		t.Errorf("startedExtensions = %d, want 0", len(svc.startedExtensions))
	}
}

// TestServiceStopBeforeStartAndIdempotent checks Stop before Start is safe and
// repeated Stop calls are idempotent.
func TestServiceStopBeforeStartAndIdempotent(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	ext := &engineTestBackground{name: "ext"}
	act := &engineTestAction{}
	svc.extensions = []backgroundService{ext}
	svc.act = act

	if err := svc.Stop(context.Background()); err != nil {
		t.Fatalf("Stop before Start error = %v", err)
	}
	if starts, stops, _ := ext.counts(); starts != 0 || stops != 0 {
		t.Errorf("extension counts before Start = starts:%d stops:%d, want 0/0", starts, stops)
	}
	if act.stopCount() != 1 {
		t.Errorf("action stop count after Stop before Start = %d, want 1", act.stopCount())
	}
	started, stopping, actors, tickDone := engineTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after Stop before Start = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}

	if err := svc.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop before Start error = %v", err)
	}

	engineTestStart(t, svc)
	if starts, stops, _ := ext.counts(); starts != 1 || stops != 0 {
		t.Errorf("extension counts after Start = starts:%d stops:%d, want 1/0", starts, stops)
	}
	if err := svc.Stop(context.Background()); err != nil {
		t.Fatalf("Stop after Start error = %v", err)
	}
	if starts, stops, _ := ext.counts(); starts != 1 || stops != 1 {
		t.Errorf("extension counts after Stop = starts:%d stops:%d, want 1/1", starts, stops)
	}
	if err := svc.Stop(context.Background()); err != nil {
		t.Fatalf("repeated Stop error = %v", err)
	}
	started, stopping, actors, tickDone = engineTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after repeated Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
}

// TestServiceStopDrainsActorsAndClosesWaiters checks Stop refuses new actor
// work, waits for in-flight work, closes watchers and wakes event waiters.
func TestServiceStopDrainsActorsAndClosesWaiters(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}
	watcher := newEngineTestWatcher()
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}
	signal := actor.eventSignal()

	taskStarted := make(chan struct{})
	taskRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(taskRelease) }) }
	t.Cleanup(release)
	taskDone := make(chan error, 1)
	go func() {
		taskDone <- actor.run(context.Background(), func() error {
			close(taskStarted)
			<-taskRelease
			return nil
		})
	}()
	select {
	case <-taskStarted:
	case <-time.After(engineTestHang):
		t.Fatal("actor task did not start")
	}

	stopDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
		defer cancel()
		stopDone <- svc.Stop(ctx)
	}()
	engineTestWaitFor(t, "actor to start stopping", actor.isStopping)
	select {
	case err := <-stopDone:
		t.Fatalf("Stop returned before actor drained: %v", err)
	default:
	}
	if err := actor.run(context.Background(), func() error { return nil }); !errors.Is(err, errActorStopped) {
		t.Errorf("actor run during Stop error = %v, want errActorStopped", err)
	}
	release()
	if err := <-taskDone; err != nil {
		t.Fatalf("draining task error = %v", err)
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("Stop did not return after actor drained")
	}
	if !watcher.isClosed() {
		t.Error("watcher was not closed by Stop")
	}
	select {
	case <-signal:
	default:
		t.Error("event waiter was not woken by Stop")
	}
	select {
	case <-actor.done:
	default:
		t.Error("actor loop not finished after Stop")
	}
	if _, ok := svc.actorByTarget("main"); ok {
		t.Error("actor remained registered after Stop")
	}
	if err := svc.Stop(context.Background()); err != nil {
		t.Errorf("second Stop() error = %v", err)
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelIdle()
	if err := svc.WaitIdle(idleCtx); err != nil {
		t.Errorf("WaitIdle after Stop error = %v", err)
	}
}

// TestServiceStopTimeoutKeepsActorTracked checks a timed-out Stop leaves the
// service and running actor tracked so a later Stop can finish cleanly.
func TestServiceStopTimeoutKeepsActorTracked(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}

	started := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	taskDone := make(chan error, 1)
	go func() {
		taskDone <- actor.run(context.Background(), func() error {
			close(started)
			<-releaseCh
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(engineTestHang):
		t.Fatal("actor task did not start")
	}

	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	err := svc.Stop(expired)
	cancelExpired()
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop with expired context error = %v, want context deadline exceeded", err)
	}
	startedFlag, stoppingFlag, actorCount, _ := engineTestServiceState(svc)
	if !startedFlag || !stoppingFlag || actorCount != 1 {
		t.Errorf("state after timed-out Stop = started:%v stopping:%v actors:%d, want true/true/1", startedFlag, stoppingFlag, actorCount)
	}

	release()
	if err := <-taskDone; err != nil {
		t.Fatalf("actor task error = %v", err)
	}
	select {
	case <-actor.done:
	case <-time.After(engineTestHang):
		t.Fatal("actor did not stop after release")
	}

	fresh, cancelFresh := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelFresh()
	if err := svc.Stop(fresh); err != nil {
		t.Fatalf("second Stop() error = %v", err)
	}
	startedFlag, stoppingFlag, actorCount, tickDone := engineTestServiceState(svc)
	if startedFlag || stoppingFlag || actorCount != 0 || tickDone != nil {
		t.Errorf("state after second Stop = started:%v stopping:%v actors:%d tickDone:%v", startedFlag, stoppingFlag, actorCount, tickDone)
	}
}

// TestWaitIdleActorExtensionRoundAndArbiterWork checks WaitIdle covers actor
// watchers, actor tasks, extensions, tracked rounds and arbiter queue work.
func TestWaitIdleActorExtensionRoundAndArbiterWork(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}

	quickCtx, cancelQuick := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelQuick()
	if err := svc.WaitIdle(quickCtx); err != nil {
		t.Fatalf("WaitIdle on idle service error = %v", err)
	}

	watcher := newEngineTestWatcher()
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}
	blockedCtx, cancelBlocked := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err := svc.WaitIdle(blockedCtx)
	cancelBlocked()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle with witness watcher error = %v, want deadline exceeded", err)
	}
	actor.unsubscribeWatch(watcher)

	blockerStarted := make(chan struct{})
	blockerRelease := make(chan struct{})
	var blockerOnce sync.Once
	releaseBlocker := func() { blockerOnce.Do(func() { close(blockerRelease) }) }
	t.Cleanup(releaseBlocker)
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- actor.run(context.Background(), func() error {
			close(blockerStarted)
			<-blockerRelease
			return nil
		})
	}()
	select {
	case <-blockerStarted:
	case <-time.After(engineTestHang):
		t.Fatal("actor blocker did not start")
	}
	taskCtx, cancelTask := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err = svc.WaitIdle(taskCtx)
	cancelTask()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle with actor task error = %v, want deadline exceeded", err)
	}
	releaseBlocker()
	if blockerErr := <-blockerDone; blockerErr != nil {
		t.Fatalf("actor blocker error = %v", blockerErr)
	}

	extEntered := make(chan struct{})
	extRelease := make(chan struct{})
	var extOnce sync.Once
	releaseExt := func() { extOnce.Do(func() { close(extRelease) }) }
	t.Cleanup(releaseExt)
	ext := &engineTestBackground{
		name: "idle-ext",
		waitIdleFn: func(ctx context.Context) error {
			select {
			case <-extEntered:
			default:
				close(extEntered)
			}
			select {
			case <-extRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	svc.extensions = []backgroundService{ext}
	extCtx, cancelExt := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelExt()
	idleDone := make(chan error, 1)
	go func() { idleDone <- svc.WaitIdle(extCtx) }()
	select {
	case <-extEntered:
	case <-time.After(engineTestHang):
		t.Fatal("extension WaitIdle did not run")
	}
	select {
	case idleErr := <-idleDone:
		t.Fatalf("WaitIdle returned while extension wait was blocked: %v", idleErr)
	default:
	}
	releaseExt()
	select {
	case idleErr := <-idleDone:
		if idleErr != nil {
			t.Fatalf("WaitIdle after extension release error = %v", idleErr)
		}
	case <-time.After(engineTestHang):
		t.Fatal("WaitIdle did not return after extension released")
	}
	svc.extensions = nil

	roundDone := svc.trackRound()
	roundCtx, cancelRound := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err = svc.WaitIdle(roundCtx)
	cancelRound()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle with tracked round error = %v, want deadline exceeded", err)
	}
	roundDone()
	roundIdleCtx, cancelRoundIdle := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelRoundIdle()
	if roundIdleErr := svc.WaitIdle(roundIdleCtx); roundIdleErr != nil {
		t.Fatalf("WaitIdle after round done error = %v", roundIdleErr)
	}

	arb := &engineTestArbiter{}
	arb.setQueued(1)
	svc.mu.Lock()
	svc.arb = arb
	svc.mu.Unlock()
	arbCtx, cancelArb := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err = svc.WaitIdle(arbCtx)
	cancelArb()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle with queued arbiter work error = %v, want deadline exceeded", err)
	}
	arb.setQueued(0)
	arbIdleCtx, cancelArbIdle := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelArbIdle()
	if arbIdleErr := svc.WaitIdle(arbIdleCtx); arbIdleErr != nil {
		t.Fatalf("WaitIdle after arbiter drained error = %v", arbIdleErr)
	}
}

// TestServiceStopConcurrentWithWaitIdle exercises concurrent Stop and WaitIdle
// calls while an actor task is blocked, then verifies clean shutdown.
func TestServiceStopConcurrentWithWaitIdle(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}
	watcher := newEngineTestWatcher()
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	taskStarted := make(chan struct{})
	taskRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(taskRelease) }) }
	t.Cleanup(release)
	taskDone := make(chan error, 1)
	go func() {
		taskDone <- actor.run(context.Background(), func() error {
			close(taskStarted)
			<-taskRelease
			return nil
		})
	}()
	select {
	case <-taskStarted:
	case <-time.After(engineTestHang):
		t.Fatal("actor task did not start")
	}

	stopResults := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
			defer cancel()
			stopResults <- svc.Stop(ctx)
		}()
	}
	engineTestWaitFor(t, "service to start stopping", func() bool {
		_, stopping, _, _ := engineTestServiceState(svc)
		return stopping && actor.isStopping()
	})

	shortCtx, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err := svc.WaitIdle(shortCtx)
	cancelShort()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle during Stop error = %v, want deadline exceeded", err)
	}

	longDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
		defer cancel()
		longDone <- svc.WaitIdle(ctx)
	}()
	select {
	case err := <-longDone:
		t.Fatalf("WaitIdle returned before actor task drained: %v", err)
	default:
	}

	release()
	if err := <-taskDone; err != nil {
		t.Fatalf("actor task error = %v", err)
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-stopResults:
			if err != nil {
				t.Errorf("Stop() error = %v", err)
			}
		case <-time.After(engineTestHang):
			t.Fatal("Stop did not return")
		}
	}
	select {
	case err := <-longDone:
		if err != nil {
			t.Errorf("concurrent WaitIdle error = %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("WaitIdle did not return after Stop")
	}
	if !watcher.isClosed() {
		t.Error("watcher was not closed by Stop")
	}
	started, stopping, actors, tickDone := engineTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after concurrent Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
}

// TestServiceStartTickerHonorsPollIntervalAndCancellation checks the ticker
// uses PollInterval, invokes periodic ticks and exits on Stop and context cancel.
func TestServiceStartTickerHonorsPollIntervalAndCancellation(t *testing.T) {
	t.Run("poll interval and stop cancel", func(t *testing.T) {
		var ticks atomic.Int64
		seams := engineTestDefaultSeams()
		seams.tryTick = func(*targetActor, context.Context) (bool, error) {
			ticks.Add(1)
			return true, nil
		}
		cfg := engineTestConfig()
		cfg.PollInterval = 250 * time.Millisecond
		db := newStoreTestDB(t)
		clk := newEngineTestClock()
		svc := engineTestNewServiceWithSeams(t, engineTestProject(), cfg, db, nil, nil, clk, seams)
		engineTestStart(t, svc)

		if got := clk.waitAfter(t); got != cfg.PollInterval {
			t.Errorf("clock.After duration = %s, want %s", got, cfg.PollInterval)
		}
		if ticks.Load() != 0 {
			t.Errorf("ticks before first timer = %d, want 0", ticks.Load())
		}
		if !clk.fireNext() {
			t.Fatal("no pending ticker timer to fire")
		}
		engineTestWaitFor(t, "periodic tick to run", func() bool { return ticks.Load() >= 1 })
		if got := clk.waitAfter(t); got != cfg.PollInterval {
			t.Errorf("second clock.After duration = %s, want %s", got, cfg.PollInterval)
		}

		_, _, _, tickDone := engineTestServiceState(svc)
		if tickDone == nil {
			t.Fatal("tickDone = nil while started")
		}
		if err := svc.Stop(context.Background()); err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
		select {
		case <-tickDone:
		case <-time.After(engineTestHang):
			t.Fatal("ticker goroutine did not exit on Stop")
		}
		engineTestWaitFor(t, "ticker goroutine completion", func() bool {
			_, _, _, done := engineTestServiceState(svc)
			return done == nil
		})
	})

	t.Run("start context cancel stops ticker", func(t *testing.T) {
		cfg := engineTestConfig()
		cfg.PollInterval = time.Hour
		db := newStoreTestDB(t)
		clk := newEngineTestClock()
		svc := engineTestNewServiceWithSeams(t, engineTestProject(), cfg, db, nil, nil, clk, engineTestDefaultSeams())
		startCtx, cancelStart := context.WithCancel(context.Background())
		if err := svc.Start(startCtx); err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		if got := clk.waitAfter(t); got != cfg.PollInterval {
			t.Errorf("clock.After duration = %s, want %s", got, cfg.PollInterval)
		}
		_, _, _, tickDone := engineTestServiceState(svc)
		cancelStart()
		select {
		case <-tickDone:
		case <-time.After(engineTestHang):
			t.Fatal("ticker goroutine did not exit on Start context cancel")
		}
		if err := svc.Stop(context.Background()); err != nil {
			t.Errorf("Stop() after Start cancel error = %v", err)
		}
	})
}

// TestTickNowPresentMissingInvalidTargets checks TickNow dispatch for a
// registered target, unknown targets, disallowed targets and invalid targets.
func TestTickNowPresentMissingInvalidTargets(t *testing.T) {
	var runTicks atomic.Int64
	seams := engineTestDefaultSeams()
	seams.runTick = func(a *targetActor, _ context.Context) error {
		runTicks.Add(1)
		return nil
	}
	db := newStoreTestDB(t)
	clk := newEngineTestClock()
	gh := newEngineTestGitHub(map[string]string{
		"main":          "head-main",
		"integ/present": "head-present",
	})
	svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db, nil, gh, clk, seams)
	invalidAt := engineTestBaseTime.Add(-time.Minute)
	engineTestSeedTarget(t, svc, db, "integ/invalid", true, &invalidAt)
	engineTestStart(t, svc)

	if err := svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow(main) error = %v", err)
	}
	if got := runTicks.Load(); got != 1 {
		t.Errorf("runTick calls after main = %d, want 1", got)
	}

	if _, perr := svc.actorFor(context.Background(), "integ/present", targetAutoRegister); perr != nil {
		t.Fatalf("actorFor(integ/present) error = %v", perr)
	}
	if err := svc.TickNow(context.Background(), "integ/present"); err != nil {
		t.Fatalf("TickNow(integ/present) error = %v", err)
	}
	if got := runTicks.Load(); got != 2 {
		t.Errorf("runTick calls after present target = %d, want 2", got)
	}

	err := svc.TickNow(context.Background(), "integ/missing")
	var perr *apperr.Error
	if !errors.As(err, &perr) {
		t.Fatalf("TickNow(integ/missing) error = %T %v, want *apperr.Error", err, err)
	}
	engineTestRequireProblem(t, perr, 404, "not-found")

	err = svc.TickNow(context.Background(), "feature/disallowed")
	perr = nil
	if !errors.As(err, &perr) {
		t.Fatalf("TickNow(disallowed) error = %T %v, want *apperr.Error", err, err)
	}
	engineTestRequireProblem(t, perr, 404, "not-found")

	if err := svc.TickNow(context.Background(), "integ/invalid"); err != nil {
		t.Fatalf("TickNow(invalid) error = %v, want nil", err)
	}
	if got := runTicks.Load(); got != 2 {
		t.Errorf("runTick calls after invalid target = %d, want 2", got)
	}
	if _, ok := svc.actorByTarget("integ/invalid"); ok {
		t.Error("TickNow created an actor for an invalid target")
	}
}

// TestActorForValidationAndRegistrationTransitions checks target validation,
// auto-registration, baseline updates, missing-branch invalidation and recovery.
func TestActorForValidationAndRegistrationTransitions(t *testing.T) {
	db := newStoreTestDB(t)
	clk := newEngineTestClock()
	gh := newEngineTestGitHub(map[string]string{
		"main":            "head-main",
		"integ/release-1": "head-rel-1",
	})
	svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db, nil, gh, clk, engineTestDefaultSeams())
	engineTestStart(t, svc)
	ctx := context.Background()

	_, perr := svc.actorFor(ctx, "", targetAutoRegister)
	engineTestRequireProblem(t, perr, 400, "invalid-argument")
	if perr != nil && perr.Extensions["target"] != "" {
		t.Errorf("empty target extension = %v, want empty", perr.Extensions["target"])
	}

	_, perr = svc.actorFor(ctx, "feature/x", targetAutoRegister)
	engineTestRequireProblem(t, perr, 400, "invalid-argument")
	if perr != nil {
		if perr.Extensions["target"] != "feature/x" {
			t.Errorf("disallowed target extension = %v", perr.Extensions["target"])
		}
		allowed, ok := perr.Extensions["allowed_targets"].([]string)
		if !ok || !reflect.DeepEqual(allowed, []string{"main", "integ/*"}) {
			t.Errorf("allowed_targets extension = %#v, want configured patterns", perr.Extensions["allowed_targets"])
		}
	}
	_, perr = svc.actorFor(ctx, "main", targetEntryMode(99))
	engineTestRequireProblem(t, perr, 500, "internal")
	if gh.totalCalls() != 0 {
		t.Fatalf("validation called GitHub %d times, want 0", gh.totalCalls())
	}

	mainActor, perr := svc.actorFor(ctx, "main", targetAutoRegister)
	if perr != nil {
		t.Fatalf("actorFor(main) error = %v", perr)
	}
	if mainActor == nil || mainActor.target != "main" || mainActor.repo != svc.repoKey() {
		t.Fatalf("main actor = %+v, want target main in %s", mainActor, svc.repoKey())
	}
	if got := gh.callCount("main"); got != 1 {
		t.Errorf("BranchHead(main) calls = %d, want 1", got)
	}
	mainRow, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading main target: found=%v err=%v", found, err)
	}
	if mainRow.TargetHead != "head-main" || mainRow.NextBase != "head-main" || mainRow.LastLandedHead != "head-main" {
		t.Errorf("main baseline = %q/%q/%q, want head-main", mainRow.TargetHead, mainRow.NextBase, mainRow.LastLandedHead)
	}
	if mainRow.InvalidAt != nil || mainRow.ObservedAt == nil || !mainRow.ObservedAt.Equal(engineTestBaseTime) || !mainRow.Updated.Equal(engineTestBaseTime) {
		t.Errorf("main timestamps = invalid:%v observed:%v updated:%v", mainRow.InvalidAt, mainRow.ObservedAt, mainRow.Updated)
	}
	again, perr := svc.actorFor(ctx, "main", targetAutoRegister)
	if perr != nil || again != mainActor {
		t.Fatalf("second actorFor(main) = %p err %v, want %p", again, perr, mainActor)
	}
	if got := gh.callCount("main"); got != 1 {
		t.Errorf("BranchHead(main) calls after valid lookup = %d, want 1", got)
	}

	relActor, perr := svc.actorFor(ctx, "integ/release-1", targetAutoRegister)
	if perr != nil || relActor == nil {
		t.Fatalf("actorFor(integ/release-1) = %v/%v", relActor, perr)
	}
	if got := gh.callCount("integ/release-1"); got != 1 {
		t.Errorf("BranchHead(integ/release-1) calls = %d, want 1", got)
	}
	relRow, found, err := svc.store.targetByKey(db, svc.repoKey(), "integ/release-1")
	if err != nil || !found {
		t.Fatalf("loading auto-registered target: found=%v err=%v", found, err)
	}
	if relRow.TargetHead != "head-rel-1" || relRow.NextBase != "head-rel-1" || relRow.LastLandedHead != "head-rel-1" {
		t.Errorf("auto-registered baseline = %q/%q/%q, want head-rel-1", relRow.TargetHead, relRow.NextBase, relRow.LastLandedHead)
	}
	if count, countErr := svc.countTargets(); countErr != nil || count != 2 {
		t.Errorf("countTargets = %d err=%v, want 2", count, countErr)
	}
	svc.regMu.Lock()
	reserved := len(svc.reservedTargets)
	svc.regMu.Unlock()
	if reserved != 0 {
		t.Errorf("reservedTargets after registration = %d, want 0", reserved)
	}

	existing, perr := svc.actorFor(ctx, "integ/release-1", targetExistingOnly)
	if perr != nil || existing != relActor {
		t.Fatalf("existingOnly registered target = %p err %v, want %p", existing, perr, relActor)
	}
	if got := gh.callCount("integ/release-1"); got != 1 {
		t.Errorf("existingOnly called GitHub: calls = %d, want 1", got)
	}
	_, perr = svc.actorFor(ctx, "integ/unknown", targetExistingOnly)
	engineTestRequireProblem(t, perr, 404, "not-found")
	if _, loaded, loadErr := svc.store.targetByKey(db, svc.repoKey(), "integ/unknown"); loadErr != nil || loaded {
		t.Errorf("existingOnly unknown created row: found=%v err=%v", loaded, loadErr)
	}

	_, perr = svc.actorFor(ctx, "integ/missing", targetAutoRegister)
	engineTestRequireProblem(t, perr, 404, "not-found")
	if got := gh.callCount("integ/missing"); got != 1 {
		t.Errorf("BranchHead(integ/missing) calls = %d, want 1", got)
	}
	if _, loaded, loadErr := svc.store.targetByKey(db, svc.repoKey(), "integ/missing"); loadErr != nil || loaded {
		t.Errorf("missing branch created row: found=%v err=%v", loaded, loadErr)
	}
	svc.regMu.Lock()
	reserved = len(svc.reservedTargets)
	svc.regMu.Unlock()
	if reserved != 0 {
		t.Errorf("reservedTargets after missing branch = %d, want 0", reserved)
	}

	engineTestSeedTarget(t, svc, db, "integ/nohead", false, nil)
	_, perr = svc.actorFor(ctx, "integ/nohead", targetAutoRegister)
	engineTestRequireProblem(t, perr, 404, "not-found")
	noheadRow, found, err := svc.store.targetByKey(db, svc.repoKey(), "integ/nohead")
	if err != nil || !found {
		t.Fatalf("loading invalid target: found=%v err=%v", found, err)
	}
	if noheadRow.InvalidAt == nil || !noheadRow.InvalidAt.Equal(engineTestBaseTime) {
		t.Errorf("invalid_at = %v, want %v", noheadRow.InvalidAt, engineTestBaseTime)
	}
	invalidActor, ok := svc.actorByTarget("integ/nohead")
	if !ok || invalidActor == nil {
		t.Fatal("missing-branch registration did not keep an actor for events")
	}
	if _, invalidPerr := svc.actorFor(ctx, "integ/nohead", targetExistingOnly); invalidPerr == nil || invalidPerr.Code != apperr.NotFound {
		t.Errorf("existingOnly invalid target problem = %v, want not-found", invalidPerr)
	}
	if got := gh.callCount("integ/nohead"); got != 1 {
		t.Errorf("existingOnly on invalid target called GitHub: calls = %d, want 1", got)
	}

	gh.setBranch("integ/nohead", "head-recovered")
	recovered, perr := svc.actorFor(ctx, "integ/nohead", targetAutoRegister)
	if perr != nil || recovered != invalidActor {
		t.Fatalf("recover invalid target = actor %p err %v, want %p", recovered, perr, invalidActor)
	}
	recoveredRow, found, err := svc.store.targetByKey(db, svc.repoKey(), "integ/nohead")
	if err != nil || !found {
		t.Fatalf("loading recovered target: found=%v err=%v", found, err)
	}
	if recoveredRow.InvalidAt != nil || recoveredRow.TargetHead != "head-recovered" ||
		recoveredRow.NextBase != "head-recovered" || recoveredRow.LastLandedHead != "head-recovered" {
		t.Errorf("recovered row = %+v, want valid baseline head-recovered", recoveredRow)
	}
	recoveredAgain, perr := svc.actorFor(ctx, "integ/nohead", targetAutoRegister)
	if perr != nil || recoveredAgain != recovered {
		t.Fatalf("second recovery lookup = actor %p err %v, want %p", recoveredAgain, perr, recovered)
	}
	if got := gh.callCount("integ/nohead"); got != 2 {
		t.Errorf("BranchHead(integ/nohead) calls = %d, want 2", got)
	}

	noClient := engineTestNewServiceForProject(t, engineTestProjectWithID(8, "acme/other"), engineTestConfig(), db, nil)
	_, perr = noClient.actorFor(ctx, "integ/no-client", targetAutoRegister)
	engineTestRequireProblem(t, perr, 502, "github-error")
	if _, found, err := noClient.store.targetByKey(db, noClient.repoKey(), "integ/no-client"); err != nil || found {
		t.Errorf("missing client created row: found=%v err=%v", found, err)
	}
}

// TestActorForStoppingContext checks actorFor maps a stopping context or
// stopping service to the base 500 problem before touching GitHub or rows.
func TestActorForStoppingContext(t *testing.T) {
	db := newStoreTestDB(t)
	gh := newEngineTestGitHub(map[string]string{
		"main":       "head-main",
		"integ/same": "head-same",
	})
	svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db, nil, gh, newEngineTestClock(), engineTestDefaultSeams())
	engineTestStart(t, svc)

	stopCtx, cancel := context.WithCancelCause(context.Background())
	cancel(errServiceStopping)
	wrappedCtx, cancelWrapped := context.WithCancelCause(context.Background())
	cancelWrapped(fmt.Errorf("stop requested: %w", errServiceStopping))

	cases := []struct {
		name   string
		ctx    context.Context
		mode   targetEntryMode
		target string
	}{
		{name: "auto register new target", ctx: stopCtx, mode: targetAutoRegister, target: "integ/same"},
		{name: "existing only", ctx: stopCtx, mode: targetExistingOnly, target: "main"},
		{name: "missing target", ctx: stopCtx, mode: targetAutoRegister, target: "integ/missing"},
		{name: "wrapped service stopping cause", ctx: wrappedCtx, mode: targetAutoRegister, target: "integ/same"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actor, perr := svc.actorFor(tc.ctx, tc.target, tc.mode)
			if actor != nil {
				t.Errorf("actorFor returned actor %p, want nil", actor)
			}
			engineTestRequireProblem(t, perr, 500, "internal")
			if perr != nil {
				p := apperr.Problem(perr)
				if perr.Detail != "internal server error" || p.Title != http.StatusText(http.StatusInternalServerError) {
					t.Errorf("problem = title=%q detail=%q, want base server problem", p.Title, perr.Detail)
				}
			}
		})
	}
	if calls := gh.totalCalls(); calls != 0 {
		t.Errorf("BranchHead calls with stopping context = %d, want 0", calls)
	}
	if _, found, err := svc.store.targetByKey(db, svc.repoKey(), "integ/same"); err != nil || found {
		t.Errorf("stopping context created target row: found=%v err=%v", found, err)
	}
}

// TestRegistrationLockAndSlotReservation checks per-target registration lock
// exclusivity/cancellation and max-target slot reservation and counting.
func TestRegistrationLockAndSlotReservation(t *testing.T) {
	cfg := engineTestConfig()
	cfg.MaxTargets = 2
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, cfg, db, nil)
	other := engineTestNewServiceForProject(t, engineTestProjectWithID(8, "acme/other"), engineTestConfig(), db, nil)

	engineTestSeedTarget(t, svc, db, "main", true, nil)
	engineTestSeedTarget(t, other, db, "main", true, nil)

	ctx := context.Background()
	unlockMain, err := svc.lockTargetRegistration(ctx, "main")
	if err != nil {
		t.Fatalf("lockTargetRegistration(main) error = %v", err)
	}
	shortCtx, cancelShort := context.WithTimeout(ctx, 40*time.Millisecond)
	unlockTimedOut, err := svc.lockTargetRegistration(shortCtx, "main")
	cancelShort()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended lock error = %v, want deadline exceeded", err)
	}
	if unlockTimedOut != nil {
		t.Fatal("contended lock returned unlock function on error")
	}

	unlockOther, err := svc.lockTargetRegistration(ctx, "integ/other")
	if err != nil {
		t.Fatalf("independent target lock error = %v", err)
	}
	unlockOther()

	acquired := make(chan func(), 1)
	go func() {
		unlock, lockErr := svc.lockTargetRegistration(ctx, "main")
		if lockErr != nil {
			t.Errorf("waiting lock error = %v", lockErr)
			return
		}
		acquired <- unlock
	}()
	engineTestWaitFor(t, "registration lock waiter", func() bool {
		svc.regMu.Lock()
		defer svc.regMu.Unlock()
		entry := svc.regLocks["main"]
		return entry != nil && entry.lock.waiting() > 0
	})
	select {
	case unlock := <-acquired:
		if unlock != nil {
			unlock()
		}
		t.Fatal("waiting lock acquired while main lock held")
	default:
	}
	unlockMain()
	select {
	case unlock := <-acquired:
		if unlock == nil {
			t.Fatal("waiting lock returned nil unlock")
		}
		unlock()
	case <-time.After(engineTestHang):
		t.Fatal("waiting lock did not acquire after unlock")
	}
	engineTestWaitFor(t, "registration locks cleanup", func() bool {
		svc.regMu.Lock()
		defer svc.regMu.Unlock()
		return len(svc.regLocks) == 0
	})

	ok, err := svc.reserveTargetSlot("integ/a")
	if err != nil || !ok {
		t.Fatalf("reserveTargetSlot(integ/a) = %v err=%v, want true/nil", ok, err)
	}
	ok, err = svc.reserveTargetSlot("integ/a")
	if err != nil || !ok {
		t.Fatalf("idempotent reserveTargetSlot(integ/a) = %v err=%v, want true/nil", ok, err)
	}
	ok, err = svc.reserveTargetSlot("integ/b")
	if err != nil || ok {
		t.Fatalf("reserveTargetSlot(integ/b) = %v err=%v, want false/nil", ok, err)
	}
	svc.releaseTargetSlot("integ/a")
	ok, err = svc.reserveTargetSlot("integ/b")
	if err != nil || !ok {
		t.Fatalf("reserveTargetSlot(integ/b) after release = %v err=%v, want true/nil", ok, err)
	}
	svc.releaseTargetSlot("integ/b")

	row := targetRow{
		Repo:           svc.repoKey(),
		Target:         "integ/c",
		TargetHead:     "head-c",
		NextBase:       "head-c",
		LastLandedHead: "head-c",
		Updated:        engineTestBaseTime,
	}
	if err := svc.createReservedTarget(svc.repoKey(), "integ/c", row); err != nil {
		t.Fatalf("createReservedTarget(integ/c) error = %v", err)
	}
	if err := svc.createReservedTarget(svc.repoKey(), "integ/c", row); !errors.Is(err, errTargetAlreadyExists) {
		t.Errorf("duplicate createReservedTarget error = %v, want errTargetAlreadyExists", err)
	}
	limitRow := row
	limitRow.Target = "integ/d"
	if err := svc.createReservedTarget(svc.repoKey(), "integ/d", limitRow); !errors.Is(err, errRegistrationLimitReached) {
		t.Errorf("over-limit createReservedTarget error = %v, want errRegistrationLimitReached", err)
	}
	if count, err := svc.countTargets(); err != nil || count != 2 {
		t.Errorf("countTargets = %d err=%v, want 2", count, err)
	}
}

// TestRegistrationConcurrentMaxTargets checks concurrent auto-registration of
// distinct targets never exceeds MaxTargets in this project.
func TestRegistrationConcurrentMaxTargets(t *testing.T) {
	const (
		maxTargets = 3
		workers    = 8
	)
	cfg := engineTestConfig()
	cfg.MaxTargets = maxTargets
	branches := map[string]string{"main": "head-main"}
	targets := make([]string, workers)
	for i := 0; i < workers; i++ {
		target := "integ/t" + string(rune('a'+i))
		targets[i] = target
		branches[target] = "head-" + target
	}
	db := newStoreTestDB(t)
	gh := newEngineTestGitHub(branches)
	svc := engineTestNewService(t, cfg, db, gh)
	engineTestStart(t, svc)

	begin := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]*apperr.Error, workers)
	actors := make([]*targetActor, workers)
	for i := range targets {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-begin
			actors[i], results[i] = svc.actorFor(context.Background(), targets[i], targetAutoRegister)
		}(i)
	}
	close(begin)
	wg.Wait()

	successes := 0
	conflicts := 0
	for i, perr := range results {
		if perr == nil {
			successes++
			if actors[i] == nil {
				t.Errorf("success %d has nil actor", i)
			}
			continue
		}
		conflicts++
		engineTestRequireProblem(t, perr, 409, "conflict")
		if perr.Extensions["max_targets"] != maxTargets {
			t.Errorf("target %s max_targets extension = %v, want %d", targets[i], perr.Extensions["max_targets"], maxTargets)
		}
	}
	if successes != maxTargets-1 {
		t.Errorf("successful registrations = %d, want %d", successes, maxTargets-1)
	}
	if conflicts != workers-successes {
		t.Errorf("conflicts = %d, want %d", conflicts, workers-successes)
	}
	if count, err := svc.countTargets(); err != nil || count != maxTargets {
		t.Errorf("countTargets = %d err=%v, want %d", count, err, maxTargets)
	}
	if calls := gh.totalCalls(); calls != successes {
		t.Errorf("BranchHead calls = %d, want %d", calls, successes)
	}
	svc.regMu.Lock()
	reserved := len(svc.reservedTargets)
	svc.regMu.Unlock()
	if reserved != 0 {
		t.Errorf("reservedTargets = %d, want 0", reserved)
	}
}

// TestRegistrationConcurrentSameTarget checks concurrent auto-registration of
// one target invokes BranchHead once and returns the same actor to all callers.
func TestRegistrationConcurrentSameTarget(t *testing.T) {
	const workers = 8
	cfg := engineTestConfig()
	cfg.MaxTargets = 4
	gh := newEngineTestGitHub(map[string]string{
		"main":       "head-main",
		"integ/same": "head-same",
	})
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, cfg, db, gh)
	engineTestStart(t, svc)

	begin := make(chan struct{})
	var wg sync.WaitGroup
	actors := make([]*targetActor, workers)
	results := make([]*apperr.Error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-begin
			actors[i], results[i] = svc.actorFor(context.Background(), "integ/same", targetAutoRegister)
		}(i)
	}
	close(begin)
	wg.Wait()

	for i, perr := range results {
		if perr != nil {
			t.Fatalf("worker %d actorFor: %v", i, perr)
		}
		if actors[i] == nil {
			t.Fatalf("worker %d actor = nil", i)
		}
		if actors[i] != actors[0] {
			t.Errorf("worker %d got a different actor", i)
		}
	}
	if calls := gh.callCount("integ/same"); calls != 1 {
		t.Errorf("BranchHead calls for same target = %d, want 1", calls)
	}
	if calls := gh.totalCalls(); calls != 1 {
		t.Errorf("total BranchHead calls = %d, want 1", calls)
	}
	if count, err := svc.countTargets(); err != nil || count != 2 {
		t.Errorf("countTargets = %d err=%v, want 2", count, err)
	}
}

// TestTargetScanProjectScopeAndStartupWork checks Start, countTargets and
// startupWorkPending only read rows belonging to this Service's project repo.
func TestTargetScanProjectScopeAndStartupWork(t *testing.T) {
	db := newStoreTestDB(t)
	seams := engineTestDefaultSeams()
	svc7 := engineTestNewServiceWithSeams(t, engineTestProjectWithID(7, "acme/app"), engineTestConfig(), db, nil, nil, newEngineTestClock(), seams)
	svc8 := engineTestNewServiceWithSeams(t, engineTestProjectWithID(8, "acme/other"), engineTestConfig(), db, nil, nil, newEngineTestClock(), seams)

	engineTestSeedTarget(t, svc8, db, "main", true, nil)
	engineTestSeedTarget(t, svc8, db, "integ/shared", true, nil)
	engineTestSeedTarget(t, svc7, db, "integ/own", true, nil)

	engineTestStart(t, svc7)
	engineTestStart(t, svc8)

	if _, ok := svc7.actorByTarget("integ/own"); !ok {
		t.Error("svc7 did not start actor for its own target")
	}
	if _, ok := svc7.actorByTarget("main"); !ok {
		t.Error("svc7 did not start actor for default target")
	}
	if _, ok := svc7.actorByTarget("integ/shared"); ok {
		t.Error("svc7 started actor for another project's target row")
	}
	if _, ok := svc8.actorByTarget("integ/shared"); !ok {
		t.Error("svc8 did not start actor for its own target")
	}
	if _, ok := svc8.actorByTarget("integ/own"); ok {
		t.Error("svc8 started actor for another project's target row")
	}
	if count, err := svc7.countTargets(); err != nil || count != 2 {
		t.Errorf("svc7 countTargets = %d err=%v, want 2", count, err)
	}
	if count, err := svc8.countTargets(); err != nil || count != 2 {
		t.Errorf("svc8 countTargets = %d err=%v, want 2", count, err)
	}
	rows7, err := svc7.store.listTargets(db, svc7.repoKey())
	if err != nil || len(rows7) != 2 {
		t.Fatalf("svc7 listTargets = %d err=%v, want 2", len(rows7), err)
	}
	for _, row := range rows7 {
		if row.Repo != svc7.repoKey() {
			t.Errorf("svc7 listTargets returned row for %q", row.Repo)
		}
	}

	if svc7.startupWorkPending() || svc8.startupWorkPending() {
		t.Fatal("startupWorkPending = true with no open segments or pending actions")
	}

	action8ID, err := svc8.store.insertAction(db, actionRow{
		Repo:    svc8.repoKey(),
		Target:  "main",
		Kind:    actionKindLand,
		Intent:  "{}",
		Status:  string(actionPending),
		Created: engineTestBaseTime,
	})
	if err != nil {
		t.Fatalf("inserting pending action for svc8: %v", err)
	}
	if svc7.startupWorkPending() {
		t.Error("svc7 startupWorkPending saw svc8 pending action")
	}
	if !svc8.startupWorkPending() {
		t.Error("svc8 startupWorkPending missed own pending action")
	}
	if err := db.Table("train_actions").Where("id = ?", action8ID).Update("status", string(actionDone)).Error; err != nil {
		t.Fatalf("finishing svc8 action: %v", err)
	}
	if svc8.startupWorkPending() {
		t.Error("svc8 startupWorkPending counted done action")
	}

	endedAt := engineTestBaseTime.Add(time.Hour)
	seg8 := storeTestSegmentRow(svc8.repoKey(), "main", "train/main/seg8")
	if err := svc8.store.insertSegment(db, &seg8); err != nil {
		t.Fatalf("inserting svc8 segment: %v", err)
	}
	if svc7.startupWorkPending() {
		t.Error("svc7 startupWorkPending saw svc8 open segment")
	}
	if !svc8.startupWorkPending() {
		t.Error("svc8 startupWorkPending missed own open segment")
	}
	seg7Ended := storeTestSegmentRow(svc7.repoKey(), "main", "train/main/ended")
	seg7Ended.State = "landed"
	seg7Ended.Ended = &endedAt
	if err := svc7.store.insertSegment(db, &seg7Ended); err != nil {
		t.Fatalf("inserting svc7 ended segment: %v", err)
	}
	if svc7.startupWorkPending() {
		t.Error("svc7 startupWorkPending counted ended segment")
	}
	if err := db.Table("train_segments").Where("id = ?", seg8.ID).Update("ended", endedAt).Error; err != nil {
		t.Fatalf("ending svc8 segment: %v", err)
	}
	if svc8.startupWorkPending() {
		t.Error("svc8 startupWorkPending counted ended segment")
	}

	seg7 := storeTestSegmentRow(svc7.repoKey(), "main", "train/main/open")
	if err := svc7.store.insertSegment(db, &seg7); err != nil {
		t.Fatalf("inserting svc7 open segment: %v", err)
	}
	if !svc7.startupWorkPending() || svc8.startupWorkPending() {
		t.Errorf("startupWorkPending after svc7 open segment = svc7:%v svc8:%v, want true/false",
			svc7.startupWorkPending(), svc8.startupWorkPending())
	}
}

// TestEngineRetireActorTracksRetiringUntilLoopExit checks retireActor removes
// the actor from the active map, tracks it as retiring and stops it.
func TestEngineRetireActorTracksRetiringUntilLoopExit(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}
	watcher := newEngineTestWatcher()
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	svc.retireActor(actor)
	if _, ok := svc.actorByTarget("main"); ok {
		t.Error("actor remained in active map after retireActor")
	}
	svc.mu.Lock()
	_, retiring := svc.retiring[actor]
	svc.mu.Unlock()
	if !retiring {
		t.Error("actor not tracked in retiring map after retireActor")
	}
	engineTestWaitFor(t, "actor to stop", actor.isStopping)
	select {
	case <-actor.done:
	case <-time.After(engineTestHang):
		t.Fatal("retired actor loop did not exit")
	}
	if !watcher.isClosed() {
		t.Error("retired actor did not close watcher")
	}
	engineTestWaitFor(t, "retired actor cleanup", func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return len(svc.retiring) == 0
	})
}

// TestEngineStopWaitsForSyncWork checks Stop waits for tracked sync work
// before draining actors and completing.
func TestEngineStopWaitsForSyncWork(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)

	doneSync := svc.trackSyncWork()
	t.Cleanup(doneSync)
	stopDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
		defer cancel()
		stopDone <- svc.Stop(ctx)
	}()
	engineTestWaitFor(t, "service stopping", func() bool {
		_, stopping, _, _ := engineTestServiceState(svc)
		return stopping
	})
	select {
	case err := <-stopDone:
		t.Fatalf("Stop returned before sync work finished: %v", err)
	default:
	}
	doneSync()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("Stop did not return after sync work finished")
	}
	started, stopping, actors, tickDone := engineTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
}

// TestEngineProjectScopeTargetQueries checks actorFor reads and writes only
// this Service's project target rows when another project has the same target.
func TestEngineProjectScopeTargetQueries(t *testing.T) {
	db := newStoreTestDB(t)
	gh7 := newEngineTestGitHub(map[string]string{"integ/shared": "head-seven"})
	gh8 := newEngineTestGitHub(map[string]string{"integ/shared": "head-eight"})
	svc7 := engineTestNewServiceForProject(t, engineTestProjectWithID(7, "acme/app"), engineTestConfig(), db, gh7)
	svc8 := engineTestNewServiceForProject(t, engineTestProjectWithID(8, "acme/other"), engineTestConfig(), db, gh8)

	engineTestSeedTarget(t, svc8, db, "integ/shared", true, nil)
	engineTestSeedTarget(t, svc8, db, "main", true, nil)
	engineTestStart(t, svc7)
	engineTestStart(t, svc8)

	actor7, perr := svc7.actorFor(context.Background(), "integ/shared", targetAutoRegister)
	if perr != nil {
		t.Fatalf("svc7 actorFor(integ/shared) error = %v", perr)
	}
	if actor7.repo != svc7.repoKey() {
		t.Errorf("svc7 actor repo = %q, want %q", actor7.repo, svc7.repoKey())
	}
	if got := gh7.callCount("integ/shared"); got != 1 {
		t.Errorf("svc7 BranchHead calls = %d, want 1", got)
	}
	if got := gh8.callCount("integ/shared"); got != 0 {
		t.Errorf("svc8 BranchHead calls during svc7 registration = %d, want 0", got)
	}
	row7, found, err := svc7.store.targetByKey(db, svc7.repoKey(), "integ/shared")
	if err != nil || !found {
		t.Fatalf("loading svc7 target: found=%v err=%v", found, err)
	}
	if row7.TargetHead != "head-seven" || row7.NextBase != "head-seven" || row7.LastLandedHead != "head-seven" {
		t.Errorf("svc7 target row = %+v, want head-seven baseline", row7)
	}
	row8, found, err := svc8.store.targetByKey(db, svc8.repoKey(), "integ/shared")
	if err != nil || !found {
		t.Fatalf("loading svc8 target: found=%v err=%v", found, err)
	}
	if row8.TargetHead != "1111111111111111111111111111111111111111" {
		t.Errorf("svc8 target row changed by svc7: %+v", row8)
	}

	existing8, perr := svc8.actorFor(context.Background(), "integ/shared", targetExistingOnly)
	if perr != nil || existing8 == nil {
		t.Fatalf("svc8 existingOnly actorFor error = %v", perr)
	}
	if existing8.repo != svc8.repoKey() {
		t.Errorf("svc8 actor repo = %q, want %q", existing8.repo, svc8.repoKey())
	}
	if got := gh8.callCount("integ/shared"); got != 0 {
		t.Errorf("svc8 existingOnly called GitHub: calls = %d, want 0", got)
	}
}
