package train

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const actionSeamHang = 5 * time.Second

var actionSeamBaseTime = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

type actionSeamClock struct {
	mu  sync.Mutex
	now time.Time
}

func newActionSeamClock(now time.Time) *actionSeamClock {
	return &actionSeamClock{now: now}
}

func (c *actionSeamClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *actionSeamClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.Now()
	}
	return ch
}

type actionSeamLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *actionSeamLog) add(entry string) {
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	l.mu.Unlock()
}

func (l *actionSeamLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

func (l *actionSeamLog) count(entry string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, got := range l.entries {
		if got == entry {
			total++
		}
	}
	return total
}

type actionSeamBackground struct {
	name string
	log  *actionSeamLog

	mu                   sync.Mutex
	starts, stops, waits int
}

func (b *actionSeamBackground) Start(context.Context) error {
	b.mu.Lock()
	b.starts++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("start:" + b.name)
	}
	return nil
}

func (b *actionSeamBackground) Stop(context.Context) error {
	b.mu.Lock()
	b.stops++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("stop:" + b.name)
	}
	return nil
}

func (b *actionSeamBackground) WaitIdle(context.Context) error {
	b.mu.Lock()
	b.waits++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("wait:" + b.name)
	}
	return nil
}

func (b *actionSeamBackground) counts() (starts, stops, waits int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.stops, b.waits
}

type actionSeamCountingAction struct {
	actionRuntime
	name string
	log  *actionSeamLog

	mu                   sync.Mutex
	starts, stops, waits int
}

func (a *actionSeamCountingAction) Start(ctx context.Context) error {
	a.mu.Lock()
	a.starts++
	a.mu.Unlock()
	if a.log != nil {
		a.log.add("start:" + a.name)
	}
	return a.actionRuntime.Start(ctx)
}

func (a *actionSeamCountingAction) Stop(ctx context.Context) error {
	a.mu.Lock()
	a.stops++
	a.mu.Unlock()
	if a.log != nil {
		a.log.add("stop:" + a.name)
	}
	return a.actionRuntime.Stop(ctx)
}

func (a *actionSeamCountingAction) WaitIdle(ctx context.Context) error {
	a.mu.Lock()
	a.waits++
	a.mu.Unlock()
	if a.log != nil {
		a.log.add("wait:" + a.name)
	}
	return a.actionRuntime.WaitIdle(ctx)
}

func (a *actionSeamCountingAction) counts() (starts, stops, waits int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts, a.stops, a.waits
}

type actionSeamGitHub struct {
	github.Client

	mu          sync.Mutex
	branches    map[string]string
	branchHeads []string
	deleted     []string
	cancelled   []int64
	closed      []int
}

func newActionSeamGitHub() *actionSeamGitHub {
	return &actionSeamGitHub{branches: make(map[string]string)}
}

func (g *actionSeamGitHub) setBranch(branch, head string) {
	g.mu.Lock()
	g.branches[branch] = head
	g.mu.Unlock()
}

func (g *actionSeamGitHub) BranchHead(_ context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.branchHeads = append(g.branchHeads, branch)
	if head, ok := g.branches[branch]; ok {
		return head, nil
	}
	return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch not found"}
}

func (g *actionSeamGitHub) DeleteBranch(_ context.Context, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deleted = append(g.deleted, branch)
	return nil
}

func (g *actionSeamGitHub) CancelRun(_ context.Context, runID int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancelled = append(g.cancelled, runID)
	return nil
}

func (g *actionSeamGitHub) CloseCheckRequest(_ context.Context, number int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = append(g.closed, number)
	return nil
}

func (g *actionSeamGitHub) counts() (branchHeads, deleted []string, cancelled []int64, closed []int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.branchHeads...), append([]string(nil), g.deleted...),
		append([]int64(nil), g.cancelled...), append([]int(nil), g.closed...)
}

type actionSeamSentinelStages struct{}

func (*actionSeamSentinelStages) pollChecks(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	return nil
}

func (*actionSeamSentinelStages) schedule(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	return nil
}

var _ tickStages = (*actionSeamSentinelStages)(nil)

func actionSeamConfig(selfHosted []string, maxConcurrent *int) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	cfg.SelfHostedLabels = append([]string(nil), selfHosted...)
	cfg.MaxConcurrentJobs = maxConcurrent
	return cfg
}

func actionSeamProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func actionSeamLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func actionSeamNewService(t *testing.T, db *gorm.DB, project external.Project, cfg Config, clk *actionSeamClock, gh github.Client) *Service {
	t.Helper()
	if clk == nil {
		clk = newActionSeamClock(actionSeamBaseTime)
	}
	svc, err := New(Options{
		Project: project,
		Config:  cfg,
		DB:      db,
		Logger:  actionSeamLogger(),
		Clock:   clk,
		GitHub:  gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), actionSeamHang)
		defer cancel()
		_ = svc.Stop(ctx)
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return svc
}

func actionSeamWaitIdle(t *testing.T, act actionRuntime) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionSeamHang)
	defer cancel()
	if err := act.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle() error = %v", err)
	}
}

func actionSeamLoadActions(t *testing.T, db *gorm.DB, repo string) []actionRow {
	t.Helper()
	var rows []actionRow
	if err := db.Table("train_actions").Where("repo = ?", repo).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading actions for %s: %v", repo, err)
	}
	return rows
}

func actionSeamDecodeResult(t *testing.T, row actionRow) actionResult {
	t.Helper()
	if row.Result == "" {
		return actionResult{}
	}
	var res actionResult
	if err := json.Unmarshal([]byte(row.Result), &res); err != nil {
		t.Fatalf("decoding action %d result %q: %v", row.ID, row.Result, err)
	}
	return res
}

func actionSeamWorkerLoopCount() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "internal/train.(*actionExecutor).workerLoop")
}

func actionSeamFuncPointer(fn any) uintptr {
	return reflect.ValueOf(fn).Pointer()
}

// TestActionArbiterSeamRegistrationVisibleThroughServiceNew checks package
// init registration is used by Service.New, wires the concrete arbiter and
// action executor with project configuration, and starts no worker goroutine.
func TestActionArbiterSeamRegistrationVisibleThroughServiceNew(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newArbiter == nil || saved.newActionExecutor == nil {
		t.Fatal("init did not register newArbiter/newActionExecutor")
	}
	if _, ok := saved.stages.(noopTickStages); !ok {
		t.Fatalf("init changed stages hook to %T", saved.stages)
	}
	if saved.newTickExtension == nil || saved.runTick == nil || saved.tryTick == nil || saved.bootstrapRuntime == nil {
		t.Fatal("init cleared skeleton default hooks")
	}

	max := 2
	cfg := actionSeamConfig([]string{"linux", "gpu"}, &max)
	db := newStoreTestDB(t)
	beforeWorkers := actionSeamWorkerLoopCount()
	svc := actionSeamNewService(t, db, actionSeamProject(7, "acme/seams"), cfg, newActionSeamClock(actionSeamBaseTime), nil)

	arb, ok := svc.failureArbiter().(*arbiter)
	if !ok || arb == nil {
		t.Fatalf("failureArbiter() = %T, want *arbiter", svc.failureArbiter())
	}
	if got, want := arb.SelfHostedLabels(), []string{"linux", "gpu"}; !reflect.DeepEqual(got, want) {
		t.Errorf("SelfHostedLabels() = %v, want %v", got, want)
	}
	view := arb.ResourceView()
	for _, pool := range []string{arbiterHostedPool, "linux", "gpu"} {
		if _, found := view[pool]; !found {
			t.Errorf("ResourceView() missing pool %q: %+v", pool, view)
		}
	}
	if hosted := view[arbiterHostedPool]; hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != max {
		t.Errorf("hosted MaxConcurrentJobs = %v, want %d", hosted.MaxConcurrentJobs, max)
	}

	act, ok := svc.failureActionExecutor().(*actionExecutor)
	if !ok || act == nil {
		t.Fatalf("failureActionExecutor() = %T, want *actionExecutor", svc.failureActionExecutor())
	}
	if act.s != svc || act.repo != svc.repoKey() || act.db != db {
		t.Errorf("action executor wiring = svc:%v repo:%q db:%v", act.s == svc, act.repo, act.db == db)
	}
	for _, kind := range []string{actionKindCloseCheckRequest, actionKindDeleteBranch, actionKindCancelRun} {
		if _, custom := act.handlerFor(kind); custom {
			t.Errorf("default handler %q registered as custom", kind)
		}
	}
	if len(svc.extensions) != 1 || svc.extensions[0] != backgroundService(act) {
		t.Errorf("extensions = %#v, want only action executor", svc.extensions)
	}
	svc.mu.Lock()
	started, stopping, actors, tickDone := svc.started, svc.stopping, len(svc.actors), svc.tickDone
	svc.mu.Unlock()
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("New service state = started:%v stopping:%v actors:%d tickDone:%v, want idle", started, stopping, actors, tickDone)
	}
	act.mu.Lock()
	workerStarted, workerDone, active := act.workerStarted, act.workerDone, act.active
	act.mu.Unlock()
	if workerStarted || workerDone != nil || active != 0 {
		t.Errorf("New action worker = started:%v done:%v active:%d, want not started", workerStarted, workerDone, active)
	}
	if got := actionSeamWorkerLoopCount(); got != 0 || got != beforeWorkers {
		t.Errorf("workerLoop goroutines after New = %d (before %d), want 0", got, beforeWorkers)
	}
}

// TestActionArbiterSeamInitPreservesOtherHooks verifies registration only
// touches owned hooks, is idempotent, and returns nil from adapters on nil
// Services.
func TestActionArbiterSeamInitPreservesOtherHooks(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	runtimeSeams = runtimeHooks{}
	registerActionArbiterSeams()
	registerActionArbiterSeams()
	if runtimeSeams.newArbiter == nil || runtimeSeams.newActionExecutor == nil {
		t.Fatal("registerActionArbiterSeams did not install owned hooks")
	}
	if runtimeSeams.registerCheckActions != nil || runtimeSeams.newTickExtension != nil ||
		runtimeSeams.newCleanupLoop != nil || runtimeSeams.newCapacityPoller != nil ||
		runtimeSeams.newRunFollower != nil || runtimeSeams.newStatusSource != nil ||
		runtimeSeams.newPostCommitHooks != nil || runtimeSeams.stages != nil ||
		runtimeSeams.runTick != nil || runtimeSeams.tryTick != nil || runtimeSeams.bootstrapRuntime != nil {
		t.Error("registerActionArbiterSeams populated non-owned hooks")
	}

	sentinelCheck := func(*Service, failureArbiterRuntime, actionRuntime) {}
	sentinelTick := func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil }
	sentinelCleanup := func(*Service) backgroundService { return nil }
	sentinelCapacity := func(*Service, failureArbiterRuntime) backgroundService { return nil }
	sentinelFollower := func(*Service) backgroundService { return nil }
	sentinelStatus := func(*Service) statusSource { return nil }
	sentinelHooks := func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
		return runtimePostCommitHooks{}
	}
	sentinelRunTick := func(*targetActor, context.Context) error { return nil }
	sentinelTryTick := func(*targetActor, context.Context) (bool, error) { return false, nil }
	sentinelBootstrap := func(*Service, context.Context) {}
	stages := &actionSeamSentinelStages{}
	runtimeSeams = runtimeHooks{
		registerCheckActions: sentinelCheck,
		newTickExtension:     sentinelTick,
		newCleanupLoop:       sentinelCleanup,
		newCapacityPoller:    sentinelCapacity,
		newRunFollower:       sentinelFollower,
		newStatusSource:      sentinelStatus,
		newPostCommitHooks:   sentinelHooks,
		stages:               stages,
		runTick:              sentinelRunTick,
		tryTick:              sentinelTryTick,
		bootstrapRuntime:     sentinelBootstrap,
	}
	registerActionArbiterSeams()
	if runtimeSeams.newArbiter == nil || runtimeSeams.newActionExecutor == nil {
		t.Fatal("owned hooks not installed over sentinel set")
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{"registerCheckActions", runtimeSeams.registerCheckActions, sentinelCheck},
		{"newTickExtension", runtimeSeams.newTickExtension, sentinelTick},
		{"newCleanupLoop", runtimeSeams.newCleanupLoop, sentinelCleanup},
		{"newCapacityPoller", runtimeSeams.newCapacityPoller, sentinelCapacity},
		{"newRunFollower", runtimeSeams.newRunFollower, sentinelFollower},
		{"newStatusSource", runtimeSeams.newStatusSource, sentinelStatus},
		{"newPostCommitHooks", runtimeSeams.newPostCommitHooks, sentinelHooks},
		{"runTick", runtimeSeams.runTick, sentinelRunTick},
		{"tryTick", runtimeSeams.tryTick, sentinelTryTick},
		{"bootstrapRuntime", runtimeSeams.bootstrapRuntime, sentinelBootstrap},
	}
	for _, check := range checks {
		if actionSeamFuncPointer(check.got) != actionSeamFuncPointer(check.want) {
			t.Errorf("registerActionArbiterSeams overwrote %s", check.name)
		}
	}
	if runtimeSeams.stages != stages {
		t.Errorf("registerActionArbiterSeams overwrote stages: %T", runtimeSeams.stages)
	}

	if got := runtimeSeams.newArbiter(nil); got != nil {
		t.Errorf("newArbiter(nil) = %v, want nil", got)
	}
	if got := runtimeSeams.newActionExecutor(nil); got != nil {
		t.Errorf("newActionExecutor(nil) = %v, want nil", got)
	}
	max := 3
	svc := &Service{cfg: Config{SelfHostedLabels: []string{"linux", "linux", "gpu", ""}, MaxConcurrentJobs: &max}}
	arb, ok := runtimeSeams.newArbiter(svc).(*arbiter)
	if !ok || arb == nil {
		t.Fatalf("newArbiter(service) = %T, want *arbiter", runtimeSeams.newArbiter(svc))
	}
	if got, want := arb.SelfHostedLabels(), []string{"linux", "gpu"}; !reflect.DeepEqual(got, want) {
		t.Errorf("configured SelfHostedLabels = %v, want %v", got, want)
	}
	act, ok := runtimeSeams.newActionExecutor(svc).(*actionExecutor)
	if !ok || act == nil {
		t.Fatalf("newActionExecutor(service) = %T, want *actionExecutor", runtimeSeams.newActionExecutor(svc))
	}
	if act.s != svc {
		t.Error("newActionExecutor adapter did not bind the Service")
	}
}

// TestActionSeamExtensionOrderAndSingleStop verifies the real executor is
// wired in the fixed extension order, starts only with the Service, and stops
// exactly once.
func TestActionSeamExtensionOrderAndSingleStop(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newArbiter == nil || saved.newActionExecutor == nil {
		t.Fatal("init did not register newArbiter/newActionExecutor")
	}
	log := &actionSeamLog{}
	cleanup := &actionSeamBackground{name: "cleanup", log: log}
	capacity := &actionSeamBackground{name: "capacity", log: log}
	follower := &actionSeamBackground{name: "follower", log: log}
	var wrapped *actionSeamCountingAction
	seams := saved
	seams.newCleanupLoop = func(*Service) backgroundService { return cleanup }
	seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService { return capacity }
	seams.newRunFollower = func(*Service) backgroundService { return follower }
	seams.newActionExecutor = func(s *Service) actionRuntime {
		wrapped = &actionSeamCountingAction{actionRuntime: saved.newActionExecutor(s), name: "action", log: log}
		return wrapped
	}
	runtimeSeams = seams

	db := newStoreTestDB(t)
	svc := actionSeamNewService(t, db, actionSeamProject(9, "acme/order"), actionSeamConfig(nil, nil), newActionSeamClock(actionSeamBaseTime), nil)
	if wrapped == nil {
		t.Fatal("newActionExecutor hook was not called by Service.New")
	}
	if _, ok := svc.failureArbiter().(*arbiter); !ok {
		t.Fatalf("failureArbiter() = %T, want *arbiter", svc.failureArbiter())
	}
	if len(svc.extensions) != 4 ||
		svc.extensions[0] != backgroundService(cleanup) ||
		svc.extensions[1] != backgroundService(wrapped) ||
		svc.extensions[2] != backgroundService(capacity) ||
		svc.extensions[3] != backgroundService(follower) {
		t.Fatalf("extensions = %#v, want cleanup, action, capacity, follower", svc.extensions)
	}
	if got := actionSeamWorkerLoopCount(); got != 0 {
		t.Errorf("workerLoop goroutines before Start = %d, want 0", got)
	}

	ctx := context.Background()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if got, want := log.snapshot(), []string{
		"start:cleanup", "start:action", "start:capacity", "start:follower",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("start order = %v, want %v", got, want)
	}
	if err := svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle() error = %v", err)
	}
	stopCtx, cancel := context.WithTimeout(ctx, actionSeamHang)
	defer cancel()
	if err := svc.Stop(stopCtx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if got, want := log.snapshot(), []string{
		"start:cleanup", "start:action", "start:capacity", "start:follower",
		"wait:cleanup", "wait:action", "wait:capacity", "wait:follower",
		"stop:cleanup", "stop:action", "stop:capacity", "stop:follower",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("lifecycle order = %v, want %v", got, want)
	}
	for name, bg := range map[string]*actionSeamBackground{
		"cleanup": cleanup, "capacity": capacity, "follower": follower,
	} {
		starts, stops, waits := bg.counts()
		if starts != 1 || stops != 1 || waits != 1 {
			t.Errorf("%s lifecycle counts = (%d,%d,%d), want (1,1,1)", name, starts, stops, waits)
		}
	}
	starts, stops, waits := wrapped.counts()
	if starts != 1 || stops != 1 || waits != 1 {
		t.Errorf("action lifecycle counts = (%d,%d,%d), want (1,1,1)", starts, stops, waits)
	}
	if got := log.count("stop:action"); got != 1 {
		t.Errorf("action stop count = %d, want 1 (not double-stopped)", got)
	}
	realAct, ok := wrapped.actionRuntime.(*actionExecutor)
	if !ok {
		t.Fatalf("wrapped action = %T, want *actionExecutor", wrapped.actionRuntime)
	}
	if !realAct.isStopped() {
		t.Error("real action executor is not stopped after Service.Stop")
	}
	if got := actionSeamWorkerLoopCount(); got != 0 {
		t.Errorf("workerLoop goroutines after Stop = %d, want 0", got)
	}
}

// TestActionArbiterSeamIntegrationEnqueueAndAdmit exercises enqueue through
// enqueueActionIntent, default/custom handlers, fake REST call counts, DB
// results and arbiter admission through injected callbacks.
func TestActionArbiterSeamIntegrationEnqueueAndAdmit(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newArbiter == nil || saved.newActionExecutor == nil {
		t.Fatal("init did not register newArbiter/newActionExecutor")
	}

	db := newStoreTestDB(t)
	clk := newActionSeamClock(actionSeamBaseTime)
	gh := newActionSeamGitHub()
	gh.setBranch("topic/seam", "head-seam")
	max := 2
	cfg := actionSeamConfig([]string{"linux"}, &max)
	svc := actionSeamNewService(t, db, actionSeamProject(21, "acme/integration"), cfg, clk, gh)
	act := svc.failureActionExecutor()
	arb := svc.failureArbiter()
	if act == nil || arb == nil {
		t.Fatal("Service.New did not wire action executor and arbiter")
	}

	var handledMu sync.Mutex
	var handled []int64
	act.Register(actionKindCreateCheckRequest, func(_ context.Context, tx *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		if tx == nil {
			return actionResult{}, actionFailed, errors.New("custom handler missing tx")
		}
		if row.Repo != svc.repoKey() {
			t.Errorf("handler row repo = %q, want %q", row.Repo, svc.repoKey())
		}
		handledMu.Lock()
		handled = append(handled, row.ID)
		handledMu.Unlock()
		return actionResult{Number: 77, URL: "https://example.test/checks/77"}, actionDone, nil
	})

	arb.UpdateSnapshot(capacitySnapshot{
		SelfHosted:        map[string]runnerCapacity{"linux": {Online: 2, Busy: 0}},
		HostedInProgress:  0,
		MaxConcurrentJobs: &max,
		PoolConflicts:     map[string]bool{},
		ObservedAt:        actionSeamBaseTime,
	})
	arb.Submit(segmentCandidate{
		Target: "main", Kind: "urgent", SegmentID: 12,
		AcceptedAt: actionSeamBaseTime.Add(time.Second),
		Pools:      map[string]int{"linux": 5},
	})
	arb.Submit(segmentCandidate{
		Target: "main", Kind: "segment", SegmentID: 11,
		AcceptedAt: actionSeamBaseTime,
		Pools:      map[string]int{"linux": 1},
	})
	admissions := arb.Admit(actionSeamBaseTime)
	if len(admissions) != 2 {
		t.Fatalf("admissions = %+v, want 2", admissions)
	}
	bySegment := make(map[int]admission, len(admissions))
	for _, adm := range admissions {
		bySegment[adm.SegmentID] = adm
	}
	if adm := bySegment[11]; !adm.Granted || adm.Pools["linux"] != 1 {
		t.Errorf("segment 11 admission = %+v, want granted linux=1", adm)
	}
	if adm := bySegment[12]; adm.Granted || adm.BlockedDetail == "" {
		t.Errorf("segment 12 admission = %+v, want blocked with detail", adm)
	}

	ctx := context.Background()
	var callbackSegments []int
	onGranted := func(adm admission) error {
		callbackSegments = append(callbackSegments, adm.SegmentID)
		_, err := enqueueActionIntent(ctx, svc, act, nil, svc.repoKey(), actionIntent{
			Kind:      actionKindCreateCheckRequest,
			Target:    adm.Target,
			SegmentID: int64(adm.SegmentID),
			Head:      "head-check",
		}, actionSeamBaseTime)
		return err
	}
	var createdIDs []int64
	for _, adm := range admissions {
		if !adm.Granted {
			continue
		}
		before := len(actionSeamLoadActions(t, db, svc.repoKey()))
		if err := onGranted(adm); err != nil {
			t.Fatalf("onGranted(%d): %v", adm.SegmentID, err)
		}
		after := actionSeamLoadActions(t, db, svc.repoKey())
		if len(after) != before+1 {
			t.Fatalf("actions after onGranted(%d) = %d, want %d", adm.SegmentID, len(after), before+1)
		}
		createdIDs = append(createdIDs, after[len(after)-1].ID)
	}
	if !reflect.DeepEqual(callbackSegments, []int{11}) {
		t.Errorf("granted callbacks = %v, want [11]", callbackSegments)
	}

	deleteID, err := enqueueActionIntent(ctx, svc, act, nil, svc.repoKey(), actionIntent{
		Kind:   actionKindDeleteBranch,
		Target: "main",
		Branch: "topic/seam",
		Head:   "head-seam",
	}, actionSeamBaseTime.Add(time.Second))
	if err != nil {
		t.Fatalf("enqueue delete_branch: %v", err)
	}
	if err := act.Start(ctx); err != nil {
		t.Fatalf("action Start() error = %v", err)
	}
	act.Kick()
	actionSeamWaitIdle(t, act)

	rows := actionSeamLoadActions(t, db, svc.repoKey())
	if len(rows) != 2 {
		t.Fatalf("action rows = %d, want 2: %+v", len(rows), rows)
	}
	if len(createdIDs) != 1 || createdIDs[0] != rows[0].ID {
		t.Fatalf("created check action id = %v, want %d", createdIDs, rows[0].ID)
	}
	if rows[0].Kind != actionKindCreateCheckRequest || rows[0].Status != string(actionDone) || rows[0].Finished == nil {
		t.Errorf("check action row = %+v, want done with finished time", rows[0])
	}
	res := actionSeamDecodeResult(t, rows[0])
	if res.Number != 77 || res.URL != "https://example.test/checks/77" || res.HeadSHA != "head-check" {
		t.Errorf("check action result = %+v", res)
	}
	if rows[1].ID != deleteID || rows[1].Kind != actionKindDeleteBranch || rows[1].Status != string(actionDone) || rows[1].Finished == nil {
		t.Errorf("delete action row = %+v, want done row id %d", rows[1], deleteID)
	}
	handledMu.Lock()
	gotHandled := append([]int64(nil), handled...)
	handledMu.Unlock()
	if !reflect.DeepEqual(gotHandled, []int64{rows[0].ID}) {
		t.Errorf("handler calls = %v, want [%d]", gotHandled, rows[0].ID)
	}
	branchHeads, deleted, cancelled, closed := gh.counts()
	if !reflect.DeepEqual(branchHeads, []string{"topic/seam"}) ||
		!reflect.DeepEqual(deleted, []string{"topic/seam"}) ||
		len(cancelled) != 0 || len(closed) != 0 {
		t.Errorf("GitHub calls = branchHeads:%v deleted:%v cancelled:%v closed:%v", branchHeads, deleted, cancelled, closed)
	}
	for _, row := range rows {
		intent, err := decodeActionIntent(row)
		if err != nil {
			t.Fatalf("decode action %d intent: %v", row.ID, err)
		}
		if row.Kind == actionKindCreateCheckRequest && intent.SegmentID == 12 {
			t.Errorf("blocked segment 12 created an action row: %+v", row)
		}
	}
	view := arb.ResourceView()["linux"]
	if view.Pending != 1 || view.Available == nil || *view.Available != 1 {
		t.Errorf("linux resource view = %+v, want pending 1 available 1", view)
	}
}

// TestActionIsolationTwoProjectServices verifies two projects sharing one
// database keep action rows, handlers, results and GitHub clients separate.
func TestActionIsolationTwoProjectServices(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	db := newStoreTestDB(t)
	clk := newActionSeamClock(actionSeamBaseTime)
	ghA := newActionSeamGitHub()
	ghA.setBranch("branch/a", "head-a")
	ghB := newActionSeamGitHub()
	ghB.setBranch("branch/b", "head-b")
	svcA := actionSeamNewService(t, db, actionSeamProject(31, "acme/a"), actionSeamConfig(nil, nil), clk, ghA)
	svcB := actionSeamNewService(t, db, actionSeamProject(32, "acme/b"), actionSeamConfig(nil, nil), clk, ghB)
	actA, okA := svcA.failureActionExecutor().(*actionExecutor)
	actB, okB := svcB.failureActionExecutor().(*actionExecutor)
	if !okA || !okB || actA == actB || actA.s != svcA || actB.s != svcB {
		t.Fatalf("executors not isolated: A=%T %v B=%T %v", svcA.failureActionExecutor(), actA, svcB.failureActionExecutor(), actB)
	}
	if actA.repo != "project:31" || actB.repo != "project:32" {
		t.Fatalf("executor repos = %q/%q", actA.repo, actB.repo)
	}

	var callsA, callsB atomic.Int64
	actA.Register(actionKindCreateCheckRequest, func(_ context.Context, _ *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		if row.Repo != "project:31" {
			t.Errorf("A handler saw repo %q", row.Repo)
		}
		callsA.Add(1)
		return actionResult{Number: 31}, actionDone, nil
	})
	actB.Register(actionKindCreateCheckRequest, func(_ context.Context, _ *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		if row.Repo != "project:32" {
			t.Errorf("B handler saw repo %q", row.Repo)
		}
		callsB.Add(1)
		return actionResult{Number: 32}, actionDone, nil
	})

	ctx := context.Background()
	created := actionSeamBaseTime
	if _, err := enqueueActionIntent(ctx, svcA, actA, nil, svcA.repoKey(), actionIntent{
		Kind: actionKindCreateCheckRequest, Target: "main", Head: "a-check",
	}, created); err != nil {
		t.Fatalf("enqueue A check: %v", err)
	}
	if _, err := enqueueActionIntent(ctx, svcA, actA, nil, svcA.repoKey(), actionIntent{
		Kind: actionKindDeleteBranch, Target: "main", Branch: "branch/a", Head: "head-a",
	}, created.Add(time.Second)); err != nil {
		t.Fatalf("enqueue A delete: %v", err)
	}
	if _, err := enqueueActionIntent(ctx, svcB, actB, nil, svcB.repoKey(), actionIntent{
		Kind: actionKindCreateCheckRequest, Target: "main", Head: "b-check",
	}, created); err != nil {
		t.Fatalf("enqueue B check: %v", err)
	}
	if _, err := enqueueActionIntent(ctx, svcB, actB, nil, svcB.repoKey(), actionIntent{
		Kind: actionKindDeleteBranch, Target: "main", Branch: "branch/b", Head: "head-b",
	}, created.Add(time.Second)); err != nil {
		t.Fatalf("enqueue B delete: %v", err)
	}
	if _, err := actA.Enqueue(ctx, db, svcB.repoKey(), actionIntent{Kind: actionKindCreateCheckRequest, Target: "main"}); err == nil {
		t.Error("executor A accepted project B repo, want error")
	}

	if err := actA.Start(ctx); err != nil {
		t.Fatalf("A Start: %v", err)
	}
	actA.Kick()
	actionSeamWaitIdle(t, actA)
	rowsA := actionSeamLoadActions(t, db, svcA.repoKey())
	if len(rowsA) != 2 {
		t.Fatalf("A rows after A run = %d, want 2: %+v", len(rowsA), rowsA)
	}
	for _, row := range rowsA {
		if row.Repo != "project:31" || row.Status != string(actionDone) {
			t.Errorf("A row = %+v, want done project:31", row)
		}
	}
	if callsA.Load() != 1 || callsB.Load() != 0 {
		t.Fatalf("handler calls after A run = A:%d B:%d, want 1/0", callsA.Load(), callsB.Load())
	}
	rowsB := actionSeamLoadActions(t, db, svcB.repoKey())
	if len(rowsB) != 2 {
		t.Fatalf("B rows after A run = %d, want 2 pending", len(rowsB))
	}
	for _, row := range rowsB {
		if row.Status != string(actionPending) {
			t.Errorf("B row processed by A: %+v", row)
		}
	}

	if err := actB.Start(ctx); err != nil {
		t.Fatalf("B Start: %v", err)
	}
	actB.Kick()
	actionSeamWaitIdle(t, actB)
	rowsA = actionSeamLoadActions(t, db, svcA.repoKey())
	rowsB = actionSeamLoadActions(t, db, svcB.repoKey())
	for _, row := range append(append([]actionRow(nil), rowsA...), rowsB...) {
		if row.Status != string(actionDone) {
			t.Errorf("final row = %+v, want done", row)
		}
	}
	if callsA.Load() != 1 || callsB.Load() != 1 {
		t.Fatalf("handler calls = A:%d B:%d, want 1/1", callsA.Load(), callsB.Load())
	}
	if got := actionSeamDecodeResult(t, rowsA[0]); got.Number != 31 {
		t.Errorf("A check result = %+v, want number 31", got)
	}
	if got := actionSeamDecodeResult(t, rowsB[0]); got.Number != 32 {
		t.Errorf("B check result = %+v, want number 32", got)
	}
	branchHeadsA, deletedA, cancelledA, closedA := ghA.counts()
	branchHeadsB, deletedB, cancelledB, closedB := ghB.counts()
	if !reflect.DeepEqual(branchHeadsA, []string{"branch/a"}) || !reflect.DeepEqual(deletedA, []string{"branch/a"}) ||
		len(cancelledA) != 0 || len(closedA) != 0 {
		t.Errorf("client A calls = %v/%v/%v/%v", branchHeadsA, deletedA, cancelledA, closedA)
	}
	if !reflect.DeepEqual(branchHeadsB, []string{"branch/b"}) || !reflect.DeepEqual(deletedB, []string{"branch/b"}) ||
		len(cancelledB) != 0 || len(closedB) != 0 {
		t.Errorf("client B calls = %v/%v/%v/%v", branchHeadsB, deletedB, cancelledB, closedB)
	}
}

// TestArbiterIsolationTwoProjectServices verifies each Service owns an
// independent arbiter configured from its own labels and limits.
func TestArbiterIsolationTwoProjectServices(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	db := newStoreTestDB(t)
	maxA, maxB := 2, 1
	svcA := actionSeamNewService(t, db, actionSeamProject(41, "acme/arb-a"),
		actionSeamConfig([]string{"linux"}, &maxA), newActionSeamClock(actionSeamBaseTime), nil)
	svcB := actionSeamNewService(t, db, actionSeamProject(42, "acme/arb-b"),
		actionSeamConfig([]string{"windows"}, &maxB), newActionSeamClock(actionSeamBaseTime), nil)
	arbA, okA := svcA.failureArbiter().(*arbiter)
	arbB, okB := svcB.failureArbiter().(*arbiter)
	if !okA || !okB || arbA == arbB {
		t.Fatalf("arbiters not isolated: A=%T %v B=%T %v", svcA.failureArbiter(), arbA, svcB.failureArbiter(), arbB)
	}
	if got := arbA.SelfHostedLabels(); !reflect.DeepEqual(got, []string{"linux"}) {
		t.Errorf("A labels = %v, want [linux]", got)
	}
	if got := arbB.SelfHostedLabels(); !reflect.DeepEqual(got, []string{"windows"}) {
		t.Errorf("B labels = %v, want [windows]", got)
	}

	arbA.UpdateSnapshot(capacitySnapshot{
		SelfHosted:        map[string]runnerCapacity{"linux": {Online: 2, Busy: 0}},
		MaxConcurrentJobs: &maxA,
		ObservedAt:        actionSeamBaseTime,
	})
	arbB.UpdateSnapshot(capacitySnapshot{
		SelfHosted:        map[string]runnerCapacity{"windows": {Online: 1, Busy: 0}},
		MaxConcurrentJobs: &maxB,
		ObservedAt:        actionSeamBaseTime,
	})
	arbA.Submit(segmentCandidate{
		Target: "main", SegmentID: 9, Kind: "segment",
		AcceptedAt: actionSeamBaseTime,
		Pools:      map[string]int{"linux": 1},
	})
	admissionsA := arbA.Admit(actionSeamBaseTime)
	if len(admissionsA) != 1 || !admissionsA[0].Granted || admissionsA[0].SegmentID != 9 {
		t.Fatalf("A admissions = %+v, want granted segment 9", admissionsA)
	}
	if !arbA.TracksSegment("main", 9) {
		t.Error("A does not track its admitted segment")
	}
	if arbB.TracksSegment("main", 9) || arbB.queuedCount() != 0 {
		t.Error("A reservation leaked into B arbiter")
	}
	if view := arbB.ResourceView()["windows"]; view.Pending != 0 || view.Available == nil || *view.Available != 1 {
		t.Errorf("B windows view after A admission = %+v, want pending 0 available 1", view)
	}

	arbB.Submit(segmentCandidate{
		Target: "main", SegmentID: 9, Kind: "segment",
		AcceptedAt: actionSeamBaseTime,
		Pools:      map[string]int{"windows": 1},
	})
	admissionsB := arbB.Admit(actionSeamBaseTime)
	if len(admissionsB) != 1 || !admissionsB[0].Granted || admissionsB[0].SegmentID != 9 {
		t.Fatalf("B admissions = %+v, want granted segment 9", admissionsB)
	}
	if !arbB.TracksSegment("main", 9) {
		t.Error("B does not track its admitted segment")
	}
	if viewA := arbA.ResourceView()["linux"]; viewA.Pending != 1 || viewA.Available == nil || *viewA.Available != 1 {
		t.Errorf("A linux view = %+v, want pending 1 available 1", viewA)
	}
	if viewB := arbB.ResourceView()["windows"]; viewB.Pending != 1 || viewB.Available == nil || *viewB.Available != 0 {
		t.Errorf("B windows view = %+v, want pending 1 available 0", viewB)
	}

	arbA.cleanupTarget("main")
	if arbA.TracksSegment("main", 9) {
		t.Error("A still tracks segment after cleanupTarget")
	}
	if !arbB.TracksSegment("main", 9) {
		t.Error("A cleanupTarget removed B reservation")
	}
	if viewB := arbB.ResourceView()["windows"]; viewB.Pending != 1 {
		t.Errorf("B pending after A cleanup = %+v, want 1", viewB)
	}
}
