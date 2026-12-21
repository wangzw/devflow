package train

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const wi5Timeout = 5 * time.Second

type wi5CtxKey struct{}

func wi5WaitStartup(t *testing.T, svc *Service) {
	t.Helper()
	done := engineTestStartupDone(svc)
	if done == nil {
		t.Fatal("startupDone = nil while started")
	}
	select {
	case <-done:
	case <-time.After(wi5Timeout):
		t.Fatal("startup did not complete")
	}
}

func wi5FuncPointer(fn any) uintptr {
	if fn == nil {
		return 0
	}
	value := reflect.ValueOf(fn)
	if value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

type wi5Log struct {
	mu      sync.Mutex
	entries []string
}

func (l *wi5Log) add(entry string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	l.mu.Unlock()
}

func (l *wi5Log) snapshot() []string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

type wi5Background struct {
	name string
	log  *wi5Log

	mu                   sync.Mutex
	starts, stops, waits int
}

func newWI5Background(name string, log *wi5Log) *wi5Background {
	return &wi5Background{name: name, log: log}
}

func (b *wi5Background) Start(context.Context) error {
	b.mu.Lock()
	b.starts++
	b.mu.Unlock()
	b.log.add("start:" + b.name)
	return nil
}

func (b *wi5Background) Stop(context.Context) error {
	b.mu.Lock()
	b.stops++
	b.mu.Unlock()
	b.log.add("stop:" + b.name)
	return nil
}

func (b *wi5Background) WaitIdle(context.Context) error {
	b.mu.Lock()
	b.waits++
	b.mu.Unlock()
	b.log.add("wait:" + b.name)
	return nil
}

func (b *wi5Background) counts() (starts, stops, waits int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.stops, b.waits
}

type wi5LoggingAction struct {
	actionRuntime
	name string
	log  *wi5Log
}

func (a *wi5LoggingAction) Start(ctx context.Context) error {
	a.log.add("start:" + a.name)
	return a.actionRuntime.Start(ctx)
}

func (a *wi5LoggingAction) Stop(ctx context.Context) error {
	a.log.add("stop:" + a.name)
	return a.actionRuntime.Stop(ctx)
}

func (a *wi5LoggingAction) WaitIdle(ctx context.Context) error {
	a.log.add("wait:" + a.name)
	return a.actionRuntime.WaitIdle(ctx)
}

type wi5EnqueueCall struct {
	repo    string
	intent  actionIntent
	created time.Time
}

type wi5ActionRuntime struct {
	mu   sync.Mutex
	svc  *Service
	enq  []wi5EnqueueCall
	ckts struct {
		starts, stops, waits, kicks, reconciles int
	}
}

func (a *wi5ActionRuntime) bind(s *Service) {
	a.mu.Lock()
	a.svc = s
	a.mu.Unlock()
}

func (a *wi5ActionRuntime) Start(context.Context) error {
	a.mu.Lock()
	a.ckts.starts++
	a.mu.Unlock()
	return nil
}

func (a *wi5ActionRuntime) Stop(context.Context) error {
	a.mu.Lock()
	a.ckts.stops++
	a.mu.Unlock()
	return nil
}

func (a *wi5ActionRuntime) WaitIdle(context.Context) error {
	a.mu.Lock()
	a.ckts.waits++
	a.mu.Unlock()
	return nil
}

func (a *wi5ActionRuntime) Enqueue(_ context.Context, tx *gorm.DB, repo string, intent actionIntent) (int64, error) {
	a.mu.Lock()
	svc := a.svc
	a.mu.Unlock()
	created := tickTestBase
	if svc != nil {
		created = svc.clockNow()
	}
	return a.enqueueAction(context.Background(), tx, repo, intent, created)
}

func (a *wi5ActionRuntime) enqueueAction(_ context.Context, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error) {
	created = utcTime(created)
	a.mu.Lock()
	a.enq = append(a.enq, wi5EnqueueCall{repo: repo, intent: intent, created: created})
	svc := a.svc
	a.mu.Unlock()
	if svc == nil || svc.store == nil {
		return 0, nil
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		return 0, err
	}
	return svc.store.insertAction(tx, actionRow{
		Repo:    repo,
		Target:  intent.Target,
		Kind:    intent.Kind,
		Intent:  string(raw),
		Status:  string(actionPending),
		Created: created,
	})
}

func (a *wi5ActionRuntime) Register(string, actionHandler) {}

func (a *wi5ActionRuntime) Kick() {
	a.mu.Lock()
	a.ckts.kicks++
	a.mu.Unlock()
}

func (a *wi5ActionRuntime) ReconcilePending(context.Context) error {
	a.mu.Lock()
	a.ckts.reconciles++
	a.mu.Unlock()
	return nil
}

func (a *wi5ActionRuntime) writePendingResult(context.Context, int64, actionResult) error {
	return nil
}

func (a *wi5ActionRuntime) counts() (starts, stops, waits, kicks, reconciles int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ckts.starts, a.ckts.stops, a.ckts.waits, a.ckts.kicks, a.ckts.reconciles
}

func (a *wi5ActionRuntime) enqueuedSnapshot() []wi5EnqueueCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]wi5EnqueueCall(nil), a.enq...)
}

type wi5ReleaseCall struct {
	target    string
	segmentID int
}

type wi5RebuildCall struct {
	seeds    []reservationSeed
	snapshot capacitySnapshot
}

type wi5Arbiter struct {
	*seamTestArbiter

	mu        sync.Mutex
	releases  []wi5ReleaseCall
	cleaned   []string
	rebuilds  []wi5RebuildCall
	snapshots []capacitySnapshot
	queued    int
}

func newWI5Arbiter() *wi5Arbiter {
	return &wi5Arbiter{seamTestArbiter: &seamTestArbiter{}}
}

func wi5CloneSnapshot(in capacitySnapshot) capacitySnapshot {
	out := capacitySnapshot{
		SelfHosted:       make(map[string]runnerCapacity, len(in.SelfHosted)),
		HostedInProgress: in.HostedInProgress,
		PoolConflicts:    make(map[string]bool, len(in.PoolConflicts)),
		ObservedAt:       in.ObservedAt,
	}
	if in.MaxConcurrentJobs != nil {
		value := *in.MaxConcurrentJobs
		out.MaxConcurrentJobs = &value
	}
	for pool, capacity := range in.SelfHosted {
		out.SelfHosted[pool] = capacity
	}
	for pool, conflict := range in.PoolConflicts {
		out.PoolConflicts[pool] = conflict
	}
	return out
}

func (a *wi5Arbiter) Release(target string, segmentID int) {
	a.mu.Lock()
	a.releases = append(a.releases, wi5ReleaseCall{target: target, segmentID: segmentID})
	a.mu.Unlock()
}

func (a *wi5Arbiter) cleanupTarget(target string) {
	a.mu.Lock()
	a.cleaned = append(a.cleaned, target)
	a.mu.Unlock()
}

func (a *wi5Arbiter) Rebuild(seeds []reservationSeed, snapshot capacitySnapshot) {
	copied := append([]reservationSeed(nil), seeds...)
	a.mu.Lock()
	a.rebuilds = append(a.rebuilds, wi5RebuildCall{seeds: copied, snapshot: wi5CloneSnapshot(snapshot)})
	a.mu.Unlock()
}

func (a *wi5Arbiter) UpdateSnapshot(snapshot capacitySnapshot) {
	a.mu.Lock()
	a.snapshots = append(a.snapshots, wi5CloneSnapshot(snapshot))
	a.mu.Unlock()
}

func (a *wi5Arbiter) queuedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queued
}

func (a *wi5Arbiter) releaseSnapshot() []wi5ReleaseCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]wi5ReleaseCall(nil), a.releases...)
}

func (a *wi5Arbiter) cleanedSnapshot() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.cleaned...)
}

func (a *wi5Arbiter) rebuildSnapshot() []wi5RebuildCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]wi5RebuildCall, len(a.rebuilds))
	for i, rebuild := range a.rebuilds {
		out[i] = wi5RebuildCall{
			seeds:    append([]reservationSeed(nil), rebuild.seeds...),
			snapshot: wi5CloneSnapshot(rebuild.snapshot),
		}
	}
	return out
}

type wi5StageCall struct {
	kind  string
	ctx   context.Context
	svc   *Service
	arb   failureArbiterRuntime
	act   actionRuntime
	actor *targetActor
	state *tickState
	now   time.Time
}

type wi5Stages struct {
	mu          sync.Mutex
	calls       []wi5StageCall
	pollErr     error
	scheduleErr error
}

func (s *wi5Stages) record(kind string, ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	s.mu.Lock()
	s.calls = append(s.calls, wi5StageCall{kind: kind, ctx: ctx, svc: svc, arb: arb, act: act, actor: a, state: st, now: now})
	pollErr := s.pollErr
	scheduleErr := s.scheduleErr
	s.mu.Unlock()
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if kind == "pollChecks" {
		return pollErr
	}
	return scheduleErr
}

func (s *wi5Stages) pollChecks(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	return s.record("pollChecks", ctx, svc, arb, act, a, st, now)
}

func (s *wi5Stages) schedule(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	return s.record("schedule", ctx, svc, arb, act, a, st, now)
}

func (s *wi5Stages) reset() {
	s.mu.Lock()
	s.calls = nil
	s.pollErr = nil
	s.scheduleErr = nil
	s.mu.Unlock()
}

func (s *wi5Stages) setPollErr(err error) {
	s.mu.Lock()
	s.pollErr = err
	s.mu.Unlock()
}

func (s *wi5Stages) setScheduleErr(err error) {
	s.mu.Lock()
	s.scheduleErr = err
	s.mu.Unlock()
}

func (s *wi5Stages) snapshot() []wi5StageCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]wi5StageCall(nil), s.calls...)
}

var (
	_ backgroundService        = (*wi5Background)(nil)
	_ actionRuntime            = (*wi5ActionRuntime)(nil)
	_ actionRuntime            = (*wi5LoggingAction)(nil)
	_ failureArbiterRuntime    = (*wi5Arbiter)(nil)
	_ tickStages               = (*wi5Stages)(nil)
	_ voidedSegmentHook        = (*postCommitHooks)(nil)
	_ pendingActionHook        = (*postCommitHooks)(nil)
	_ targetMissingCleanupHook = (*postCommitHooks)(nil)
	_ landedSegmentHook        = (*postCommitHooks)(nil)
)

func wi5UseSeams(t *testing.T, configure func(*runtimeHooks)) runtimeHooks {
	t.Helper()
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	runtimeSeams = runtimeTestSkeletonSeams()
	registerTickSeams()
	if configure != nil {
		configure(&runtimeSeams)
	}
	return runtimeSeams
}

func wi5DefaultConfig(mutate func(*Config)) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"*"}
	if mutate != nil {
		mutate(&cfg)
	}
	return cfg
}

func wi5NewService(t *testing.T, db *gorm.DB, project external.Project, cfg Config, gh github.Client, ext external.Service, clk *tickTestClock) *Service {
	t.Helper()
	if clk == nil {
		clk = &tickTestClock{now: tickTestBase}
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
		t.Fatalf("New(project %d): %v", project.ID, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), wi5Timeout)
		defer cancel()
		_ = svc.Stop(ctx)
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return svc
}

type wi5Env struct {
	t       *testing.T
	svc     *Service
	db      *gorm.DB
	gh      *breakageTestGitHub
	ext     *tickTestExternal
	clk     *tickTestClock
	arb     *wi5Arbiter
	act     *wi5ActionRuntime
	project external.Project
	repo    string
	target  string
}

func wi5NewPair(t *testing.T, mutate func(*Config)) (*gorm.DB, *wi5Env, *wi5Env) {
	t.Helper()
	db := newStoreTestDB(t)
	projA := external.Project{ID: 5101, Name: "acme/wi5-a", Target: "main"}
	projB := external.Project{ID: 5102, Name: "acme/wi5-b", Target: "main"}
	arbA, arbB := newWI5Arbiter(), newWI5Arbiter()
	actA, actB := &wi5ActionRuntime{}, &wi5ActionRuntime{}
	wi5UseSeams(t, func(seams *runtimeHooks) {
		seams.newArbiter = func(s *Service) failureArbiterRuntime {
			if s != nil && s.project.ID == projB.ID {
				return arbB
			}
			return arbA
		}
		seams.newActionExecutor = func(s *Service) actionRuntime {
			if s != nil && s.project.ID == projB.ID {
				actB.bind(s)
				return actB
			}
			actA.bind(s)
			return actA
		}
	})
	ghA := newBreakageTestGitHub(newTickTestGitHub())
	ghB := newBreakageTestGitHub(newTickTestGitHub())
	extA, extB := &tickTestExternal{}, &tickTestExternal{}
	clkA := &tickTestClock{now: tickTestBase}
	clkB := &tickTestClock{now: tickTestBase}
	svcA := wi5NewService(t, db, projA, wi5DefaultConfig(mutate), ghA, extA, clkA)
	svcB := wi5NewService(t, db, projB, wi5DefaultConfig(mutate), ghB, extB, clkB)
	envA := &wi5Env{t: t, svc: svcA, db: db, gh: ghA, ext: extA, clk: clkA, arb: arbA, act: actA, project: projA, repo: svcA.repoKey(), target: "main"}
	envB := &wi5Env{t: t, svc: svcB, db: db, gh: ghB, ext: extB, clk: clkB, arb: arbB, act: actB, project: projB, repo: svcB.repoKey(), target: "main"}
	return db, envA, envB
}

func (e *wi5Env) seedTarget(target, targetHead, nextBase, lastLanded string, observed, invalid *time.Time) targetRow {
	e.t.Helper()
	row := targetRow{
		Repo:           e.repo,
		Target:         target,
		TargetHead:     targetHead,
		NextBase:       nextBase,
		LastLandedHead: lastLanded,
		ObservedAt:     observed,
		InvalidAt:      invalid,
		Updated:        tickTestBase.Add(-time.Hour),
	}
	if err := e.svc.store.createTarget(e.db, row); err != nil {
		e.t.Fatalf("creating target %s/%s: %v", e.repo, target, err)
	}
	return row
}

func (e *wi5Env) seedSegment(target, branch, base, head, state string, checkPR *int) segmentRow {
	e.t.Helper()
	row := segmentRow{
		Repo:        e.repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        base,
		Head:        head,
		RequestedBy: "tester",
		State:       state,
		CheckPR:     checkPR,
		AcceptedAt:  tickTestBase.Add(-5 * time.Second),
	}
	if err := e.svc.store.insertSegment(e.db, &row); err != nil {
		e.t.Fatalf("inserting segment %s: %v", branch, err)
	}
	return row
}

func (e *wi5Env) loadTarget(target string) targetRow {
	e.t.Helper()
	row, found, err := e.svc.store.targetByKey(e.db, e.repo, target)
	if err != nil || !found {
		e.t.Fatalf("loading target %s/%s: found=%v err=%v", e.repo, target, found, err)
	}
	return row
}

func (e *wi5Env) loadSegment(id int64) segmentRow {
	e.t.Helper()
	row, found, err := e.svc.store.segmentByID(e.db, e.repo, id)
	if err != nil || !found {
		e.t.Fatalf("loading segment %s/%d: found=%v err=%v", e.repo, id, found, err)
	}
	return row
}

func (e *wi5Env) actions(target string) []actionRow {
	e.t.Helper()
	var rows []actionRow
	if err := e.db.Table("train_actions").Where("repo = ? AND target = ?", e.repo, target).Order("id ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("listing actions for %s/%s: %v", e.repo, target, err)
	}
	return rows
}

func (e *wi5Env) events(target string) []Event {
	e.t.Helper()
	events, err := e.svc.store.eventsAfter(e.db, e.repo, target, 0, 0, 0)
	if err != nil {
		e.t.Fatalf("reading events for %s/%s: %v", e.repo, target, err)
	}
	return events
}

func (e *wi5Env) eventRows(target string) []eventRow {
	e.t.Helper()
	var rows []eventRow
	if err := e.db.Table("train_events").Where("repo = ? AND target = ?", e.repo, target).Order("id ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("listing raw events for %s/%s: %v", e.repo, target, err)
	}
	return rows
}

func (e *wi5Env) repoRowCount(table string) int64 {
	e.t.Helper()
	var count int64
	if err := e.db.Table(table).Where("repo = ?", e.repo).Count(&count).Error; err != nil {
		e.t.Fatalf("counting %s for %s: %v", table, e.repo, err)
	}
	return count
}

func (e *wi5Env) ensureActor(target string) *targetActor {
	e.t.Helper()
	actor, err := e.svc.ensureActor(target)
	if err != nil {
		e.t.Fatalf("ensureActor(%s): %v", target, err)
	}
	return actor
}

func (e *wi5Env) stageLanding(t *testing.T, st *tickState) error {
	t.Helper()
	actor := e.ensureActor("main")
	unlock, err := actor.lockWork(context.Background())
	if err != nil {
		t.Fatalf("acquiring work lock: %v", err)
	}
	defer unlock()
	return stageLanding(context.Background(), e.svc, e.svc.failureArbiter(), e.svc.failureActionExecutor(), actor, st)
}

func wi5SeedFailedSegment(t *testing.T, env *wi5Env, target, branch, base, head, state string, checkPR *int, failedAt *time.Time) segmentRow {
	t.Helper()
	seg := env.seedSegment(target, branch, base, head, state, checkPR)
	if failedAt != nil {
		row := env.loadSegment(seg.ID)
		row.FailedAt = failedAt
		if err := env.svc.store.updateSegment(env.db, row); err != nil {
			t.Fatalf("updating failed_at for segment %d: %v", seg.ID, err)
		}
		seg.FailedAt = failedAt
	}
	return seg
}

func TestTickSeamRegistration(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	t.Run("package init installs tick-owned hooks and keeps check seams", func(t *testing.T) {
		if saved.runTick == nil || saved.tryTick == nil || saved.newTickExtension == nil ||
			saved.newCapacityPoller == nil || saved.newPostCommitHooks == nil || saved.bootstrapRuntime == nil {
			t.Fatal("package init left tick-owned hooks nil")
		}
		checks := []struct {
			name string
			got  any
			want any
		}{
			{"runTick", saved.runTick, (*targetActor).runActorTick},
			{"tryTick", saved.tryTick, (*targetActor).tryActorTick},
			{"newTickExtension", saved.newTickExtension, newPipelineDeps},
			{"newCapacityPoller", saved.newCapacityPoller, newCapacityPollerSeam},
			{"bootstrapRuntime", saved.bootstrapRuntime, bootstrapRuntimeService},
			{"newPostCommitHooks", saved.newPostCommitHooks, buildPostCommitHooks},
		}
		for _, check := range checks {
			if got, want := wi5FuncPointer(check.got), wi5FuncPointer(check.want); got == 0 || got != want {
				t.Errorf("%s pointer = %x, want %x", check.name, got, want)
			}
		}
		if saved.newArbiter == nil || saved.newActionExecutor == nil || saved.registerCheckActions == nil ||
			saved.newStatusSource == nil || saved.stages == nil {
			t.Errorf("package init cleared sibling hooks: arb=%v act=%v check=%v status=%v stages=%v",
				saved.newArbiter != nil, saved.newActionExecutor != nil, saved.registerCheckActions != nil,
				saved.newStatusSource != nil, saved.stages != nil)
		}
		if _, ok := saved.stages.(checkLifecycleStages); !ok {
			t.Errorf("package init stages = %T, want checkLifecycleStages", saved.stages)
		}
	})

	t.Run("consolidated registration is idempotent, nil-safe and preserves siblings", func(t *testing.T) {
		runtimeSeams = runtimeHooks{}
		arbiterSentinel := func(*Service) failureArbiterRuntime { return nil }
		actionSentinel := func(*Service) actionRuntime { return nil }
		checkSentinel := func(*Service, failureArbiterRuntime, actionRuntime) {}
		cleanupSentinel := func(*Service) backgroundService { return nil }
		followerSentinel := func(*Service) backgroundService { return nil }
		statusSentinel := func(*Service) statusSource { return nil }
		stagesSentinel := &seamTestStages{}
		runtimeSeams.newArbiter = arbiterSentinel
		runtimeSeams.newActionExecutor = actionSentinel
		runtimeSeams.registerCheckActions = checkSentinel
		runtimeSeams.newCleanupLoop = cleanupSentinel
		runtimeSeams.newRunFollower = followerSentinel
		runtimeSeams.newStatusSource = statusSentinel
		runtimeSeams.stages = stagesSentinel

		registerTickSeams()
		firstOwned := map[string]uintptr{
			"runTick":           wi5FuncPointer(runtimeSeams.runTick),
			"tryTick":           wi5FuncPointer(runtimeSeams.tryTick),
			"newTickExtension":  wi5FuncPointer(runtimeSeams.newTickExtension),
			"newCapacityPoller": wi5FuncPointer(runtimeSeams.newCapacityPoller),
			"bootstrap":         wi5FuncPointer(runtimeSeams.bootstrapRuntime),
			"postHooks":         wi5FuncPointer(runtimeSeams.newPostCommitHooks),
		}
		registerTickSeams()
		if wi5FuncPointer(runtimeSeams.runTick) != firstOwned["runTick"] ||
			wi5FuncPointer(runtimeSeams.tryTick) != firstOwned["tryTick"] ||
			wi5FuncPointer(runtimeSeams.newTickExtension) != firstOwned["newTickExtension"] ||
			wi5FuncPointer(runtimeSeams.newCapacityPoller) != firstOwned["newCapacityPoller"] ||
			wi5FuncPointer(runtimeSeams.bootstrapRuntime) != firstOwned["bootstrap"] ||
			wi5FuncPointer(runtimeSeams.newPostCommitHooks) != firstOwned["postHooks"] {
			t.Error("registerTickSeams is not idempotent")
		}
		siblings := []struct {
			name string
			got  any
			want any
		}{
			{"newArbiter", runtimeSeams.newArbiter, arbiterSentinel},
			{"newActionExecutor", runtimeSeams.newActionExecutor, actionSentinel},
			{"registerCheckActions", runtimeSeams.registerCheckActions, checkSentinel},
			{"newCleanupLoop", runtimeSeams.newCleanupLoop, cleanupSentinel},
			{"newRunFollower", runtimeSeams.newRunFollower, followerSentinel},
			{"newStatusSource", runtimeSeams.newStatusSource, statusSentinel},
		}
		for _, sibling := range siblings {
			if wi5FuncPointer(sibling.got) != wi5FuncPointer(sibling.want) {
				t.Errorf("registerTickSeams overwrote sibling hook %s", sibling.name)
			}
		}
		if runtimeSeams.stages != tickStages(stagesSentinel) {
			t.Errorf("registerTickSeams overwrote stages: %T", runtimeSeams.stages)
		}

		runTickSentinel := func(*targetActor, context.Context) error { return nil }
		tryTickSentinel := func(*targetActor, context.Context) (bool, error) { return false, nil }
		postHooksSentinel := func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		}
		runtimeSeams.runTick = runTickSentinel
		runtimeSeams.tryTick = tryTickSentinel
		runtimeSeams.newPostCommitHooks = postHooksSentinel
		registerTickPipelineSeams()
		if wi5FuncPointer(runtimeSeams.runTick) != wi5FuncPointer(runTickSentinel) ||
			wi5FuncPointer(runtimeSeams.tryTick) != wi5FuncPointer(tryTickSentinel) ||
			wi5FuncPointer(runtimeSeams.newPostCommitHooks) != wi5FuncPointer(postHooksSentinel) {
			t.Error("registerTickPipelineSeams touched hooks outside its subset")
		}
		if wi5FuncPointer(runtimeSeams.newTickExtension) != wi5FuncPointer(newPipelineDeps) ||
			wi5FuncPointer(runtimeSeams.newCapacityPoller) != wi5FuncPointer(newCapacityPollerSeam) ||
			wi5FuncPointer(runtimeSeams.bootstrapRuntime) != wi5FuncPointer(bootstrapRuntimeService) {
			t.Error("registerTickPipelineSeams did not install its hooks")
		}

		extensionSentinel := func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil }
		pollerSentinel := func(*Service, failureArbiterRuntime) backgroundService { return nil }
		bootstrapSentinel := func(*Service, context.Context) {}
		runtimeSeams.newTickExtension = extensionSentinel
		runtimeSeams.newCapacityPoller = pollerSentinel
		runtimeSeams.bootstrapRuntime = bootstrapSentinel
		runtimeSeams.runTick = runTickSentinel
		runtimeSeams.tryTick = tryTickSentinel
		runtimeSeams.newPostCommitHooks = postHooksSentinel
		registerPostCommitHooks()
		if wi5FuncPointer(runtimeSeams.newPostCommitHooks) != wi5FuncPointer(buildPostCommitHooks) {
			t.Error("registerPostCommitHooks did not install newPostCommitHooks")
		}
		if wi5FuncPointer(runtimeSeams.newTickExtension) != wi5FuncPointer(extensionSentinel) ||
			wi5FuncPointer(runtimeSeams.newCapacityPoller) != wi5FuncPointer(pollerSentinel) ||
			wi5FuncPointer(runtimeSeams.bootstrapRuntime) != wi5FuncPointer(bootstrapSentinel) ||
			wi5FuncPointer(runtimeSeams.runTick) != wi5FuncPointer(runTickSentinel) ||
			wi5FuncPointer(runtimeSeams.tryTick) != wi5FuncPointer(tryTickSentinel) {
			t.Error("registerPostCommitHooks touched hooks outside its subset")
		}

		if got := runtimeSeams.newTickExtension(nil, nil, nil); got != nil {
			t.Errorf("newTickExtension(nil) = %v, want nil", got)
		}
		if got := runtimeSeams.newCapacityPoller(nil, nil); got != nil {
			t.Errorf("newCapacityPoller(nil) = %v, want nil", got)
		}
		runtimeSeams.bootstrapRuntime(nil, context.Background())
		bootstrapRuntimeService(nil, context.Background())
		bootstrapRuntimeService(&Service{}, context.Background())
		var nilSvc *Service
		nilSvc.bootstrapRuntime(context.Background())
		if empty := runtimeSeams.newPostCommitHooks(nil, nil, nil); empty.Voided != nil || empty.Pending != nil ||
			empty.TargetMissing != nil || empty.Landed != nil {
			t.Errorf("newPostCommitHooks(nil) = %+v, want empty hooks", empty)
		}
		ctx := context.Background()
		var nilActor *targetActor
		if err := nilActor.runActorTick(ctx); !errors.Is(err, errActorStopped) {
			t.Errorf("runActorTick(nil actor) = %v, want errActorStopped", err)
		}
		if ran, err := nilActor.tryActorTick(ctx); ran || !errors.Is(err, errActorStopped) {
			t.Errorf("tryActorTick(nil actor) = (%v, %v), want false, errActorStopped", ran, err)
		}
	})

	t.Run("baseline seams isolate Service.New to tick hooks", func(t *testing.T) {
		runtimeSeams = runtimeTestSkeletonSeams()
		registerTickSeams()
		if runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil ||
			runtimeSeams.registerCheckActions != nil || runtimeSeams.newCleanupLoop != nil ||
			runtimeSeams.newRunFollower != nil || runtimeSeams.newStatusSource != nil {
			t.Error("tick baseline populated sibling hooks")
		}
		if _, ok := runtimeSeams.stages.(noopTickStages); !ok {
			t.Errorf("tick baseline stages = %T, want noopTickStages", runtimeSeams.stages)
		}
		db := newStoreTestDB(t)
		cfg := wi5DefaultConfig(nil)
		svc, err := New(Options{
			Project: external.Project{ID: 63, Name: "acme/tick-base", Target: "main"},
			Config:  cfg,
			DB:      db,
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Clock:   &tickTestClock{now: tickTestBase},
			GitHub:  newTickTestGitHub(),
		})
		if err != nil {
			t.Fatalf("New under tick baseline: %v", err)
		}
		t.Cleanup(svc.workCancel)
		if svc.arb != nil || svc.act != nil || svc.statusSource != nil {
			t.Errorf("tick baseline wired sibling providers: arb=%v act=%v status=%v", svc.arb, svc.act, svc.statusSource)
		}
		if _, ok := svc.stages().(noopTickStages); !ok {
			t.Errorf("tick baseline stages() = %T, want noopTickStages", svc.stages())
		}
		if _, ok := svc.stages().(checkLifecycleStages); ok {
			t.Error("tick baseline leaked check stages")
		}
		deps, ok := svc.tickExtension.(*pipelineDeps)
		if !ok || deps == nil || deps.svc != svc || deps.arb != nil || deps.act != nil || deps.failureTimeout != cfg.FailureTimeout {
			t.Fatalf("tick baseline extension = %#v, want pipelineDeps bound to service with nil providers", svc.tickExtension)
		}
		hooks, ok := svc.voidSegmentHook.(*postCommitHooks)
		if !ok || hooks == nil || hooks.svc != svc || hooks.arb != nil || hooks.act != nil {
			t.Fatalf("tick baseline void hook = %T, want *postCommitHooks for service", svc.voidSegmentHook)
		}
		if svc.pendingActionHook != pendingActionHook(hooks) ||
			svc.targetMissingHook != targetMissingCleanupHook(hooks) ||
			svc.landedHook != landedSegmentHook(hooks) {
			t.Error("tick baseline post-commit hooks do not share one implementation")
		}
		if len(svc.extensions) != 0 {
			t.Errorf("tick baseline extensions = %d, want 0", len(svc.extensions))
		}
	})
}

func TestTickHookRegistrationPreservesSiblingHooks(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	arb := newWI5Arbiter()
	act := &wi5ActionRuntime{}
	stages := &wi5Stages{}
	cleanup := newWI5Background("cleanup", nil)
	follower := newWI5Background("follower", nil)
	status := &seamTestStatus{}
	var (
		mu    sync.Mutex
		calls = map[string]int{}
	)
	record := func(name string) {
		mu.Lock()
		calls[name]++
		mu.Unlock()
	}
	arbiterHook := func(*Service) failureArbiterRuntime {
		record("arbiter")
		return arb
	}
	actionHook := func(s *Service) actionRuntime {
		act.bind(s)
		record("action")
		return act
	}
	checkHook := func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) {
		record("checks")
		if s == nil || gotArb != failureArbiterRuntime(arb) || gotAct != actionRuntime(act) {
			t.Errorf("registerCheckActions args = svc:%v arb:%T act:%T", s != nil, gotArb, gotAct)
		}
	}
	cleanupHook := func(*Service) backgroundService {
		record("cleanup")
		return cleanup
	}
	followerHook := func(*Service) backgroundService {
		record("follower")
		return follower
	}
	statusHook := func(*Service) statusSource {
		record("status")
		return status
	}
	runtimeSeams = runtimeHooks{
		newArbiter:           arbiterHook,
		newActionExecutor:    actionHook,
		registerCheckActions: checkHook,
		newCleanupLoop:       cleanupHook,
		newRunFollower:       followerHook,
		newStatusSource:      statusHook,
		stages:               stages,
	}

	registerTickSeams()
	registerTickSeams()
	sentinels := []struct {
		name string
		got  any
		want any
	}{
		{"newArbiter", runtimeSeams.newArbiter, arbiterHook},
		{"newActionExecutor", runtimeSeams.newActionExecutor, actionHook},
		{"registerCheckActions", runtimeSeams.registerCheckActions, checkHook},
		{"newCleanupLoop", runtimeSeams.newCleanupLoop, cleanupHook},
		{"newRunFollower", runtimeSeams.newRunFollower, followerHook},
		{"newStatusSource", runtimeSeams.newStatusSource, statusHook},
	}
	for _, sentinel := range sentinels {
		if wi5FuncPointer(sentinel.got) != wi5FuncPointer(sentinel.want) {
			t.Errorf("registerTickSeams overwrote sibling hook %s", sentinel.name)
		}
	}
	if runtimeSeams.stages != tickStages(stages) {
		t.Errorf("registerTickSeams overwrote stages: %T", runtimeSeams.stages)
	}

	db := newStoreTestDB(t)
	svc := wi5NewService(t, db, external.Project{ID: 64, Name: "acme/tick-siblings", Target: "main"},
		wi5DefaultConfig(nil), newPipelineTestGitHub(), &pipelineTestExternal{}, &tickTestClock{now: tickTestBase})
	if svc.arb != failureArbiterRuntime(arb) || svc.act != actionRuntime(act) {
		t.Fatalf("service providers = %T/%T, want sibling fakes", svc.arb, svc.act)
	}
	if svc.statusSource != statusSource(status) {
		t.Fatalf("service statusSource = %T, want sibling fake", svc.statusSource)
	}
	if _, ok := svc.stages().(*wi5Stages); !ok {
		t.Fatalf("service stages() = %T, want sibling fake", svc.stages())
	}
	deps, ok := svc.tickExtension.(*pipelineDeps)
	if !ok || deps.svc != svc || deps.arb != failureArbiterRuntime(arb) || deps.act != actionRuntime(act) {
		t.Fatalf("tick extension = %#v, want pipelineDeps with sibling fakes", svc.tickExtension)
	}
	hooks, ok := svc.voidSegmentHook.(*postCommitHooks)
	if !ok || hooks.svc != svc || hooks.arb != failureArbiterRuntime(arb) || hooks.act != actionRuntime(act) {
		t.Fatalf("post-commit hooks = %T, want service hook providers", svc.voidSegmentHook)
	}
	if len(svc.extensions) != 4 ||
		svc.extensions[0] != backgroundService(cleanup) ||
		svc.extensions[1] != backgroundService(act) ||
		svc.extensions[3] != backgroundService(follower) {
		t.Fatalf("extensions = %#v, want cleanup, action, capacity, follower", svc.extensions)
	}
	poller, ok := svc.extensions[2].(*capacityPoller)
	if !ok || poller == nil || poller.svc != svc || poller.arb != failureArbiterRuntime(arb) {
		t.Fatalf("extensions[2] = %#v, want real capacityPoller wired to service and sibling arbiter", svc.extensions[2])
	}
	mu.Lock()
	gotCalls := make(map[string]int, len(calls))
	for key, value := range calls {
		gotCalls[key] = value
	}
	mu.Unlock()
	for _, name := range []string{"arbiter", "action", "checks", "cleanup", "follower", "status"} {
		if gotCalls[name] != 1 {
			t.Errorf("%s hook calls = %d, want 1", name, gotCalls[name])
		}
	}

	t.Run("tick registration extends check baseline without overwriting check seams", func(t *testing.T) {
		subSaved := runtimeSeams
		t.Cleanup(func() { runtimeSeams = subSaved })
		baseline := checkSeamsBaselineSeams()
		runtimeSeams = baseline
		checkRegister := wi5FuncPointer(baseline.registerCheckActions)
		checkStages := baseline.stages
		registerTickSeams()
		if wi5FuncPointer(runtimeSeams.registerCheckActions) != checkRegister {
			t.Error("registerTickSeams overwrote check registerCheckActions")
		}
		if runtimeSeams.stages != checkStages {
			t.Errorf("registerTickSeams overwrote check stages: %T", runtimeSeams.stages)
		}
		if _, ok := runtimeSeams.stages.(checkLifecycleStages); !ok {
			t.Errorf("check stages = %T, want checkLifecycleStages", runtimeSeams.stages)
		}
		if wi5FuncPointer(runtimeSeams.runTick) != wi5FuncPointer((*targetActor).runActorTick) ||
			wi5FuncPointer(runtimeSeams.tryTick) != wi5FuncPointer((*targetActor).tryActorTick) ||
			wi5FuncPointer(runtimeSeams.newTickExtension) != wi5FuncPointer(newPipelineDeps) ||
			wi5FuncPointer(runtimeSeams.newCapacityPoller) != wi5FuncPointer(newCapacityPollerSeam) ||
			wi5FuncPointer(runtimeSeams.bootstrapRuntime) != wi5FuncPointer(bootstrapRuntimeService) ||
			wi5FuncPointer(runtimeSeams.newPostCommitHooks) != wi5FuncPointer(buildPostCommitHooks) {
			t.Error("registerTickSeams did not install all tick hooks over check baseline")
		}
		db := newStoreTestDB(t)
		svc, err := New(Options{
			Project: external.Project{ID: 65, Name: "acme/check-tick", Target: "main"},
			Config:  wi5DefaultConfig(nil),
			DB:      db,
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Clock:   &tickTestClock{now: tickTestBase},
			GitHub:  newTickTestGitHub(),
		})
		if err != nil {
			t.Fatalf("New over check+tick baseline: %v", err)
		}
		t.Cleanup(svc.workCancel)
		if _, ok := svc.stages().(checkLifecycleStages); !ok {
			t.Errorf("service stages() = %T, want checkLifecycleStages", svc.stages())
		}
		if _, ok := svc.tickExtension.(*pipelineDeps); !ok {
			t.Errorf("service tickExtension = %T, want *pipelineDeps", svc.tickExtension)
		}
	})
}

func TestTickSeamExtensionOrderAndStop(t *testing.T) {
	t.Run("fake providers preserve extension order and stop once", func(t *testing.T) {
		log := &wi5Log{}
		cleanup := newWI5Background("cleanup", log)
		capacity := newWI5Background("capacity", log)
		follower := newWI5Background("follower", log)
		arb := newWI5Arbiter()
		act := &wi5ActionRuntime{}
		var actionWrap *wi5LoggingAction
		wi5UseSeams(t, func(seams *runtimeHooks) {
			seams.newArbiter = func(*Service) failureArbiterRuntime { return arb }
			seams.newActionExecutor = func(s *Service) actionRuntime {
				act.bind(s)
				actionWrap = &wi5LoggingAction{actionRuntime: act, name: "action", log: log}
				return actionWrap
			}
			seams.newCleanupLoop = func(*Service) backgroundService { return cleanup }
			seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService { return capacity }
			seams.newRunFollower = func(*Service) backgroundService { return follower }
		})
		db := newStoreTestDB(t)
		gh := newPipelineTestGitHub()
		svc := wi5NewService(t, db, external.Project{ID: 71, Name: "acme/order", Target: "main"},
			wi5DefaultConfig(nil), gh, &pipelineTestExternal{}, &tickTestClock{now: tickTestBase})
		if actionWrap == nil {
			t.Fatal("newActionExecutor hook not called during New")
		}
		wantExtensions := []backgroundService{cleanup, actionWrap, capacity, follower}
		if len(svc.extensions) != len(wantExtensions) {
			t.Fatalf("extensions = %#v, want cleanup/action/capacity/follower", svc.extensions)
		}
		for i, want := range wantExtensions {
			if svc.extensions[i] != want {
				t.Errorf("extensions[%d] = %#v, want %#v", i, svc.extensions[i], want)
			}
		}
		baselineGoroutines := coreTestSettledGoroutines(t)
		ctx := context.Background()
		if err := svc.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if got, want := log.snapshot(), []string{
			"start:cleanup", "start:action", "start:capacity", "start:follower",
		}; !reflect.DeepEqual(got, want) {
			t.Errorf("start order = %v, want %v", got, want)
		}
		wi5WaitStartup(t, svc)
		if rebuilds := arb.rebuildSnapshot(); len(rebuilds) != 1 {
			t.Errorf("bootstrap Rebuild calls = %d, want 1", len(rebuilds))
		}
		if _, _, _, _, reconciles := act.counts(); reconciles != 1 {
			t.Errorf("bootstrap ReconcilePending calls = %d, want 1", reconciles)
		}
		actor, ok := svc.actorByTarget("main")
		if !ok {
			t.Fatal("default target actor missing after Start")
		}
		gh.setBranch("main", "head-start")
		if err := svc.TickNow(ctx, "main"); err != nil {
			t.Fatalf("TickNow via registered runTick hook: %v", err)
		}
		row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
		if err != nil || !found || row.TargetHead != "head-start" {
			t.Errorf("target after TickNow = (%+v, found=%v, err=%v), want head-start", row, found, err)
		}
		if waitErr := svc.WaitIdle(ctx); waitErr != nil {
			t.Fatalf("WaitIdle: %v", waitErr)
		}
		if got, want := log.snapshot(), []string{
			"start:cleanup", "start:action", "start:capacity", "start:follower",
			"wait:cleanup", "wait:action", "wait:capacity", "wait:follower",
		}; !reflect.DeepEqual(got, want) {
			t.Errorf("lifecycle after WaitIdle = %v, want %v", got, want)
		}
		stopCtx, cancel := context.WithTimeout(ctx, wi5Timeout)
		err = svc.Stop(stopCtx)
		cancel()
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if got, want := log.snapshot(), []string{
			"start:cleanup", "start:action", "start:capacity", "start:follower",
			"wait:cleanup", "wait:action", "wait:capacity", "wait:follower",
			"stop:cleanup", "stop:action", "stop:capacity", "stop:follower",
		}; !reflect.DeepEqual(got, want) {
			t.Errorf("lifecycle after Stop = %v, want %v", got, want)
		}
		for name, bg := range map[string]*wi5Background{"cleanup": cleanup, "capacity": capacity, "follower": follower} {
			starts, stops, waits := bg.counts()
			if starts != 1 || stops != 1 || waits != 1 {
				t.Errorf("%s lifecycle counts = (%d,%d,%d), want (1,1,1)", name, starts, stops, waits)
			}
		}
		if starts, stops, waits, _, _ := act.counts(); starts != 1 || stops != 1 || waits != 1 {
			t.Errorf("action lifecycle counts = (%d,%d,%d), want (1,1,1)", starts, stops, waits)
		}
		select {
		case <-actor.done:
		default:
			t.Error("actor goroutine did not exit after Stop")
		}
		svc.mu.Lock()
		started, stopping, actors, tickDone := svc.started, svc.stopping, len(svc.actors), svc.tickDone
		svc.mu.Unlock()
		if started || stopping || actors != 0 || tickDone != nil {
			t.Errorf("service state after Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
		}
		coreTestWaitGoroutinesAtMost(t, baselineGoroutines, "after extension shutdown")
	})

	t.Run("real capacity poller and bootstrap run with fake providers", func(t *testing.T) {
		arb := newWI5Arbiter()
		act := &wi5ActionRuntime{}
		wi5UseSeams(t, func(seams *runtimeHooks) {
			seams.newArbiter = func(*Service) failureArbiterRuntime { return arb }
			seams.newActionExecutor = func(s *Service) actionRuntime {
				act.bind(s)
				return act
			}
		})
		max := 2
		cfg := wi5DefaultConfig(func(cfg *Config) {
			cfg.SelfHostedLabels = []string{"linux"}
			cfg.MaxConcurrentJobs = &max
			cfg.PollInterval = time.Minute
		})
		db := newStoreTestDB(t)
		gh := newPipelineTestGitHub()
		gh.setBranch("main", "head-0")
		gh.setBranch("train/main/1", "head-1")
		gh.setRunners(github.RunnerStatus{Total: 2, ByLabel: map[string]github.LabelCount{"linux": {Online: 2, Busy: 1}}})
		gh.setInProgress(1)
		gh.setJobs(902, github.Job{ID: 1, RunID: 902, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}})
		svc := wi5NewService(t, db, external.Project{ID: 72, Name: "acme/bootstrap-poller", Target: "main"},
			cfg, gh, &pipelineTestExternal{}, &tickTestClock{now: tickTestBase})
		repo := svc.repoKey()
		old := tickTestBase.Add(-time.Hour)
		if err := svc.store.createTarget(db, targetRow{
			Repo: repo, Target: "main", TargetHead: "head-0", NextBase: "head-0",
			LastLandedHead: "head-0", ObservedAt: &old, Updated: old,
		}); err != nil {
			t.Fatalf("seeding target: %v", err)
		}
		seg := segmentRow{
			Repo: repo, Target: "main", Branch: "train/main/1", Kind: "segment",
			Base: "head-0", Head: "head-1", RequestedBy: "tester", State: "checking",
			AcceptedAt: tickTestBase.Add(-time.Minute),
		}
		if err := svc.store.insertSegment(db, &seg); err != nil {
			t.Fatalf("seeding segment: %v", err)
		}
		if err := svc.store.insertRun(db, &runRow{
			Repo: repo, SegmentID: seg.ID, GitHubRunID: 902, RunAttempt: 1,
			URL: "https://example.test/runs/902", DemandJSON: `{"hosted":1,"linux":1}`, Started: &old,
		}); err != nil {
			t.Fatalf("seeding run: %v", err)
		}
		if len(svc.extensions) != 2 || svc.extensions[0] != backgroundService(act) {
			t.Fatalf("extensions = %#v, want action and capacity poller", svc.extensions)
		}
		poller, ok := svc.extensions[1].(*capacityPoller)
		if !ok || poller == nil {
			t.Fatalf("extensions[1] = %T, want *capacityPoller", svc.extensions[1])
		}
		if poller.svc != svc || poller.arb != failureArbiterRuntime(arb) || poller.interval != time.Minute {
			t.Errorf("poller wiring = %+v, want svc/arb/minute interval", poller)
		}
		poller.mu.Lock()
		startedBefore := poller.started
		poller.mu.Unlock()
		if startedBefore {
			t.Error("capacity poller started during New")
		}
		baselineGoroutines := coreTestSettledGoroutines(t)
		if err := svc.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		wi5WaitStartup(t, svc)
		rebuilds := arb.rebuildSnapshot()
		if len(rebuilds) != 1 {
			t.Fatalf("bootstrap Rebuild calls = %d, want 1", len(rebuilds))
		}
		rebuild := rebuilds[0]
		if len(rebuild.seeds) != 2 {
			t.Fatalf("bootstrap seeds = %+v, want hosted and linux", rebuild.seeds)
		}
		pools := make(map[string]bool, 2)
		for _, seed := range rebuild.seeds {
			pools[seed.Pool] = true
			if seed.Target != "main" || seed.SegmentID != int(seg.ID) || seed.Demand != 1 ||
				seed.State != arbiterPendingState || seed.RunID != 902 || len(seed.Jobs) != 1 {
				t.Errorf("bootstrap seed = %+v, want main/segment %d/demand 1/run 902/jobs 1", seed, seg.ID)
			}
		}
		if !pools[arbiterHostedPool] || !pools["linux"] {
			t.Errorf("bootstrap seed pools = %v, want hosted and linux", pools)
		}
		if rebuild.snapshot.HostedInProgress != 1 || rebuild.snapshot.MaxConcurrentJobs == nil ||
			*rebuild.snapshot.MaxConcurrentJobs != max || rebuild.snapshot.SelfHosted["linux"] != (runnerCapacity{Online: 2, Busy: 1}) {
			t.Errorf("bootstrap snapshot = %+v, want in-progress 1, max 2, linux 2/1", rebuild.snapshot)
		}
		if _, _, _, _, reconciles := act.counts(); reconciles != 1 {
			t.Errorf("bootstrap ReconcilePending calls = %d, want 1", reconciles)
		}
		poller.mu.Lock()
		startedAfter := poller.started
		poller.mu.Unlock()
		if !startedAfter {
			t.Error("capacity poller not started after Start")
		}
		waitCtx, waitCancel := context.WithTimeout(context.Background(), wi5Timeout)
		err := svc.WaitIdle(waitCtx)
		waitCancel()
		if err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), wi5Timeout)
		err = svc.Stop(stopCtx)
		stopCancel()
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		poller.mu.Lock()
		startedAfterStop := poller.started
		poller.mu.Unlock()
		if startedAfterStop {
			t.Error("capacity poller still started after Stop")
		}
		coreTestWaitGoroutinesAtMost(t, baselineGoroutines, "after capacity poller shutdown")
	})
}

func TestTickStageContractFakeStagesAndExtension(t *testing.T) {
	t.Run("fake stages receive actor and tick state in order", func(t *testing.T) {
		arb := newWI5Arbiter()
		act := &wi5ActionRuntime{}
		stages := &wi5Stages{}
		wi5UseSeams(t, func(seams *runtimeHooks) {
			seams.newArbiter = func(*Service) failureArbiterRuntime { return arb }
			seams.newActionExecutor = func(s *Service) actionRuntime {
				act.bind(s)
				return act
			}
			seams.stages = stages
		})
		db := newStoreTestDB(t)
		svc := wi5NewService(t, db, external.Project{ID: 73, Name: "acme/stage-contract", Target: "main"},
			wi5DefaultConfig(nil), newPipelineTestGitHub(), &pipelineTestExternal{}, &tickTestClock{now: tickTestBase})
		repo := svc.repoKey()
		old := tickTestBase.Add(-time.Hour)
		if err := svc.store.createTarget(db, targetRow{
			Repo: repo, Target: "main", TargetHead: "head-0", NextBase: "head-0",
			LastLandedHead: "head-0", ObservedAt: &old, Updated: old,
		}); err != nil {
			t.Fatalf("seeding target: %v", err)
		}
		seg := segmentRow{
			Repo: repo, Target: "main", Branch: "train/main/stage", Kind: "segment",
			Base: "head-0", Head: "head-1", RequestedBy: "tester", State: "checking",
			AcceptedAt: tickTestBase.Add(-time.Minute),
		}
		if err := svc.store.insertSegment(db, &seg); err != nil {
			t.Fatalf("seeding segment: %v", err)
		}
		if svc.failureArbiter() != failureArbiterRuntime(arb) || svc.failureActionExecutor() != actionRuntime(act) {
			t.Fatal("service providers do not match seam fakes")
		}
		deps, ok := svc.tickExtension.(*pipelineDeps)
		if !ok || deps.svc != svc || deps.arb != failureArbiterRuntime(arb) || deps.act != actionRuntime(act) {
			t.Fatalf("tickExtension = %#v, want pipelineDeps with fakes", svc.tickExtension)
		}
		actor, err := svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		st, err := actor.committedTickState(tickTestBase)
		if err != nil {
			t.Fatalf("committedTickState: %v", err)
		}
		if len(st.Open) != 1 || st.Open[0].ID != seg.ID || st.Target.Target != "main" {
			t.Fatalf("tick state = %+v, want open segment %d on main", st, seg.ID)
		}
		ctx := context.WithValue(context.Background(), wi5CtxKey{}, "stage")
		if err := svc.tickExtension.ExtendTick(ctx, actor, st); err != nil {
			t.Fatalf("ExtendTick: %v", err)
		}
		calls := stages.snapshot()
		if len(calls) != 2 || calls[0].kind != "pollChecks" || calls[1].kind != "schedule" {
			t.Fatalf("stage calls = %+v, want pollChecks then schedule", calls)
		}
		for i, call := range calls {
			if call.ctx == nil || call.ctx.Value(wi5CtxKey{}) != "stage" {
				t.Errorf("stage call %d lost caller context", i)
			}
			if call.svc != svc || call.arb != failureArbiterRuntime(arb) || call.act != actionRuntime(act) ||
				call.actor != actor || call.state != st || !call.now.Equal(tickTestBase) {
				t.Errorf("stage call %d = %+v, want wired svc/arb/act/actor/state/now", i, call)
			}
			if len(call.state.Open) != 1 || call.state.Open[0].ID != seg.ID || call.state.Target.Target != "main" {
				t.Errorf("stage call %d state = %+v, want segment %d on main", i, call.state, seg.ID)
			}
		}

		stages.reset()
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := svc.tickExtension.ExtendTick(canceled, actor, st); !errors.Is(err, context.Canceled) {
			t.Fatalf("ExtendTick canceled = %v, want context.Canceled", err)
		}
		if calls := stages.snapshot(); len(calls) != 1 || calls[0].kind != "pollChecks" {
			t.Errorf("canceled stage calls = %+v, want pollChecks only", calls)
		}

		stages.reset()
		stages.setPollErr(errors.New("poll failed"))
		if err := svc.tickExtension.ExtendTick(context.Background(), actor, st); err == nil || err.Error() != "poll failed" {
			t.Fatalf("ExtendTick poll error = %v, want poll failed", err)
		}
		if calls := stages.snapshot(); len(calls) != 1 || calls[0].kind != "pollChecks" {
			t.Errorf("poll error stage calls = %+v, want pollChecks only", calls)
		}

		stages.reset()
		stages.setScheduleErr(errors.New("schedule failed"))
		if err := svc.tickExtension.ExtendTick(context.Background(), actor, st); err == nil || err.Error() != "schedule failed" {
			t.Fatalf("ExtendTick schedule error = %v, want schedule failed", err)
		}
		if calls := stages.snapshot(); len(calls) != 2 {
			t.Errorf("schedule error stage calls = %d, want 2", len(calls))
		}

		if err := (*pipelineDeps)(nil).ExtendTick(context.Background(), actor, st); err != nil {
			t.Errorf("nil pipelineDeps ExtendTick = %v, want nil", err)
		}
		if err := (&pipelineDeps{}).ExtendTick(context.Background(), actor, st); err != nil {
			t.Errorf("empty pipelineDeps ExtendTick = %v, want nil", err)
		}
		if err := deps.ExtendTick(context.Background(), nil, st); err != nil {
			t.Errorf("nil actor ExtendTick = %v, want nil", err)
		}
		if err := deps.ExtendTick(context.Background(), actor, nil); err != nil {
			t.Errorf("nil state ExtendTick = %v, want nil", err)
		}
	})

	t.Run("fake tick extension replaces pipeline extension", func(t *testing.T) {
		arb := newWI5Arbiter()
		act := &wi5ActionRuntime{}
		fakeExt := &tickTestExtension{}
		wi5UseSeams(t, func(seams *runtimeHooks) {
			seams.newArbiter = func(*Service) failureArbiterRuntime { return arb }
			seams.newActionExecutor = func(s *Service) actionRuntime {
				act.bind(s)
				return act
			}
			seams.newTickExtension = func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) tickExtension {
				if s == nil || gotArb != failureArbiterRuntime(arb) || gotAct != actionRuntime(act) {
					t.Errorf("newTickExtension args = svc:%v arb:%T act:%T", s != nil, gotArb, gotAct)
				}
				return fakeExt
			}
		})
		db := newStoreTestDB(t)
		svc := wi5NewService(t, db, external.Project{ID: 74, Name: "acme/fake-ext", Target: "main"},
			wi5DefaultConfig(nil), newPipelineTestGitHub(), &pipelineTestExternal{}, &tickTestClock{now: tickTestBase})
		if svc.tickExtension != tickExtension(fakeExt) {
			t.Fatalf("tickExtension = %T, want fake extension", svc.tickExtension)
		}
		actor, err := svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		st := &tickState{Target: targetRow{Repo: svc.repoKey(), Target: "main"}, At: tickTestBase}
		if err := svc.tickExtension.ExtendTick(context.Background(), actor, st); err != nil {
			t.Fatalf("fake extension ExtendTick: %v", err)
		}
		calls, states := fakeExt.snapshot()
		if calls != 1 || len(states) != 1 || states[0].Target.Target != "main" || !states[0].At.Equal(tickTestBase) {
			t.Errorf("fake extension calls = %d states = %+v, want one state for main", calls, states)
		}
	})
}

func TestTickIsolationTwoProjectServices(t *testing.T) {
	_, envA, envB := wi5NewPair(t, nil)
	old := tickTestBase.Add(-time.Hour)
	envA.seedTarget("main", "head-a0", "head-a0", "head-a0", &old, nil)
	envB.seedTarget("main", "head-b0", "head-b0", "head-b0", &old, nil)
	segA := envA.seedSegment("main", "train/main/shared-tick", "head-a0", "head-a", "accepted", nil)
	segB := envB.seedSegment("main", "train/main/shared-tick", "head-b0", "head-b", "accepted", nil)

	if envA.svc == envB.svc || envA.repo == envB.repo {
		t.Fatalf("services or repo keys collided: %q/%q", envA.repo, envB.repo)
	}
	if envA.svc.failureArbiter() != failureArbiterRuntime(envA.arb) ||
		envB.svc.failureArbiter() != failureArbiterRuntime(envB.arb) ||
		envA.svc.failureActionExecutor() != actionRuntime(envA.act) ||
		envB.svc.failureActionExecutor() != actionRuntime(envB.act) {
		t.Fatal("services did not receive distinct arbiter/action providers")
	}
	hooksA, okA := envA.svc.voidSegmentHook.(*postCommitHooks)
	hooksB, okB := envB.svc.voidSegmentHook.(*postCommitHooks)
	if !okA || !okB || hooksA == hooksB || hooksA.svc != envA.svc || hooksB.svc != envB.svc ||
		hooksA.arb != failureArbiterRuntime(envA.arb) || hooksB.arb != failureArbiterRuntime(envB.arb) ||
		hooksA.act != actionRuntime(envA.act) || hooksB.act != actionRuntime(envB.act) {
		t.Fatalf("post-commit hooks not project isolated: A=%T B=%T", envA.svc.voidSegmentHook, envB.svc.voidSegmentHook)
	}
	if envA.arb == envB.arb || envA.act == envB.act {
		t.Fatal("arbiter or action runtime instances shared across projects")
	}

	envA.gh.setBranch("main", "new-a")
	envA.gh.setBranch(segA.Branch, segA.Head)
	envB.gh.setBranch("main", "new-b")
	envB.gh.setBranch(segB.Branch, segB.Head)

	if err := envA.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("envA TickNow: %v", err)
	}
	if row := envA.loadTarget("main"); row.TargetHead != "new-a" || row.InvalidAt != nil {
		t.Errorf("envA target = %+v, want new-a", row)
	}
	if got := envA.loadSegment(segA.ID); got.State != "voided" || got.Ended == nil {
		t.Errorf("envA segment = %+v, want voided", got)
	}
	eventsA := envA.events("main")
	if len(eventsA) == 0 {
		t.Fatal("envA events = empty, want target_changed_externally/segment_voided")
	}
	for _, ev := range eventsA {
		if ev.Target != "main" {
			t.Errorf("envA event target = %q, want main", ev.Target)
		}
	}
	eventRowsA := envA.eventRows("main")
	if len(eventRowsA) != len(eventsA) {
		t.Errorf("envA raw event rows = %d, want %d", len(eventRowsA), len(eventsA))
	}
	for _, row := range eventRowsA {
		if row.Repo != envA.repo {
			t.Errorf("envA raw event row repo = %q, want %q", row.Repo, envA.repo)
		}
	}

	if row := envB.loadTarget("main"); row.TargetHead != "head-b0" || row.InvalidAt != nil {
		t.Errorf("envB target changed by envA: %+v", row)
	}
	if got := envB.loadSegment(segB.ID); got.State != "accepted" || got.Ended != nil {
		t.Errorf("envB segment changed by envA: %+v", got)
	}
	if events := envB.events("main"); len(events) != 0 {
		t.Errorf("envB events after envA tick = %+v, want none", events)
	}
	if rows := envB.eventRows("main"); len(rows) != 0 {
		t.Errorf("envB raw event rows after envA tick = %+v, want none", rows)
	}
	if actions := envB.actions("main"); len(actions) != 0 {
		t.Errorf("envB actions after envA tick = %+v, want none", actions)
	}
	if calls := envB.gh.branchHeads(); len(calls) != 0 {
		t.Errorf("envB GitHub called by envA tick: %v", calls)
	}
	if releases := envA.arb.releaseSnapshot(); !reflect.DeepEqual(releases, []wi5ReleaseCall{{target: "main", segmentID: int(segA.ID)}}) {
		t.Errorf("envA releases = %+v, want segment %d", releases, segA.ID)
	}
	if releasesB := envB.arb.releaseSnapshot(); len(releasesB) != 0 {
		t.Errorf("envB arbiter released by envA tick: %+v", releasesB)
	}

	branchCallsA := len(envA.gh.branchHeads())
	if err := envB.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("envB TickNow: %v", err)
	}
	if row := envB.loadTarget("main"); row.TargetHead != "new-b" || row.InvalidAt != nil {
		t.Errorf("envB target = %+v, want new-b", row)
	}
	if got := envB.loadSegment(segB.ID); got.State != "voided" {
		t.Errorf("envB segment = %+v, want voided", got)
	}
	eventsB := envB.events("main")
	if len(eventsB) == 0 {
		t.Fatal("envB events = empty after own tick")
	}
	if len(envA.events("main")) != len(eventsA) {
		t.Errorf("envA events changed after envB tick: %+v", envA.events("main"))
	}
	if row := envA.loadTarget("main"); row.TargetHead != "new-a" {
		t.Errorf("envA target changed after envB tick: %+v", row)
	}
	if len(envA.gh.branchHeads()) != branchCallsA {
		t.Errorf("envA GitHub calls changed after envB tick: %v", envA.gh.branchHeads())
	}
	if releasesB := envB.arb.releaseSnapshot(); !reflect.DeepEqual(releasesB, []wi5ReleaseCall{{target: "main", segmentID: int(segB.ID)}}) {
		t.Errorf("envB releases = %+v, want segment %d", releasesB, segB.ID)
	}
	if releasesA := envA.arb.releaseSnapshot(); len(releasesA) != 1 || releasesA[0].segmentID != int(segA.ID) {
		t.Errorf("envA releases changed after envB tick: %+v", releasesA)
	}

	envA.gh.setBranchError("main", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch removed"})
	if err := envA.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("envA missing target tick: %v", err)
	}
	if row := envA.loadTarget("main"); row.InvalidAt == nil {
		t.Errorf("envA target after missing branch = %+v, want invalidated", row)
	}
	foundMissingEvent := false
	for _, ev := range envA.events("main") {
		if ev.Type == "target_missing" {
			foundMissingEvent = true
		}
	}
	if !foundMissingEvent {
		t.Errorf("envA events after missing branch = %+v, want target_missing", envA.events("main"))
	}
	if cleaned := envA.arb.cleanedSnapshot(); !reflect.DeepEqual(cleaned, []string{"main"}) {
		t.Errorf("envA target-missing cleanup calls = %v, want [main]", cleaned)
	}
	if cleanedB := envB.arb.cleanedSnapshot(); len(cleanedB) != 0 {
		t.Errorf("envB target-missing cleanup calls = %v, want none", cleanedB)
	}
	if row := envB.loadTarget("main"); row.InvalidAt != nil || row.TargetHead != "new-b" {
		t.Errorf("envB target changed by envA missing branch: %+v", row)
	}
	if len(envB.events("main")) != len(eventsB) {
		t.Errorf("envB events changed by envA missing branch: %+v", envB.events("main"))
	}
}

func TestLandingIsolationTwoProjectServices(t *testing.T) {
	_, envA, envB := wi5NewPair(t, nil)
	old := tickTestBase.Add(-time.Hour)
	envA.seedTarget("main", "base-0", "base-0", "base-0", &old, nil)
	envB.seedTarget("main", "base-0", "base-0", "base-0", &old, nil)
	prA, prB := 501, 502
	segA := envA.seedSegment("main", "train/main/landing-shared", "base-0", "head-1", "passed", &prA)
	segB := envB.seedSegment("main", "train/main/landing-shared", "base-0", "head-1", "passed", &prB)
	st := &tickState{Target: targetRow{Target: "main"}, At: tickTestBase}

	if err := envA.stageLanding(t, st); err != nil {
		t.Fatalf("envA stageLanding: %v", err)
	}
	if row := envA.loadTarget("main"); row.TargetHead != "head-1" || row.LastLandedHead != "head-1" || row.NextBase != "head-1" {
		t.Errorf("envA target after landing = %+v, want head-1", row)
	}
	if got := envA.loadSegment(segA.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("envA segment after landing = %+v, want landed", got)
	}
	eventsA := envA.events("main")
	if len(eventsA) != 1 || eventsA[0].Type != "segment_landed" || eventsA[0].SegmentID != segA.ID || eventsA[0].Target != "main" {
		t.Fatalf("envA events after landing = %+v, want segment_landed", eventsA)
	}
	actionsA := envA.actions("main")
	if len(actionsA) != 3 {
		t.Fatalf("envA actions = %+v, want land, close_check_request, delete_branch", actionsA)
	}
	byKindA := make(map[string]actionRow, len(actionsA))
	for _, row := range actionsA {
		if row.Repo != envA.repo || row.Target != "main" {
			t.Errorf("envA action = %+v, want repo %s target main", row, envA.repo)
		}
		byKindA[row.Kind] = row
	}
	landA := byKindA[actionKindLand]
	if landA.Status != string(actionDone) || landA.ID == 0 {
		t.Errorf("envA land action = %+v, want done", landA)
	}
	if closeA := byKindA[actionKindCloseCheckRequest]; closeA.Status != string(actionPending) || closeA.ID == 0 {
		t.Errorf("envA close_check_request action = %+v, want pending", closeA)
	}
	if deleteA := byKindA[actionKindDeleteBranch]; deleteA.Status != string(actionPending) || deleteA.ID == 0 {
		t.Errorf("envA delete_branch action = %+v, want pending", deleteA)
	}
	if attempts := envA.gh.updateAttempts(); len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != "head-1" {
		t.Errorf("envA UpdateRef attempts = %+v, want main/head-1", attempts)
	}
	if releases := envA.arb.releaseSnapshot(); !reflect.DeepEqual(releases, []wi5ReleaseCall{{target: "main", segmentID: int(segA.ID)}}) {
		t.Errorf("envA releases = %+v, want segment %d", releases, segA.ID)
	}
	if _, _, _, kicksA, _ := envA.act.counts(); kicksA != 1 {
		t.Errorf("envA action kicks = %d, want 1", kicksA)
	}
	enqA := envA.act.enqueuedSnapshot()
	if len(enqA) != 1 || enqA[0].repo != envA.repo || enqA[0].intent.Kind != actionKindDeleteBranch || enqA[0].intent.SegmentID != segA.ID {
		t.Errorf("envA enqueued actions = %+v, want delete_branch for segment %d in %s", enqA, segA.ID, envA.repo)
	}
	if rows := envA.eventRows("main"); len(rows) != 1 || rows[0].Repo != envA.repo {
		t.Errorf("envA raw event rows = %+v, want one in %s", rows, envA.repo)
	}

	rowB := envB.loadTarget("main")
	if rowB.TargetHead != "base-0" || rowB.LastLandedHead != "base-0" || rowB.NextBase != "base-0" {
		t.Errorf("envB target changed by envA landing: %+v", rowB)
	}
	if got := envB.loadSegment(segB.ID); got.State != "passed" || got.Ended != nil {
		t.Errorf("envB segment changed by envA landing: %+v", got)
	}
	if actions := envB.actions("main"); len(actions) != 0 {
		t.Errorf("envB actions after envA landing = %+v, want none", actions)
	}
	if events := envB.events("main"); len(events) != 0 {
		t.Errorf("envB events after envA landing = %+v, want none", events)
	}
	if rows := envB.eventRows("main"); len(rows) != 0 {
		t.Errorf("envB raw event rows after envA landing = %+v, want none", rows)
	}
	if attempts := envB.gh.updateAttempts(); len(attempts) != 0 {
		t.Errorf("envB UpdateRef called by envA: %+v", attempts)
	}
	if releasesB := envB.arb.releaseSnapshot(); len(releasesB) != 0 {
		t.Errorf("envB arbiter released by envA: %+v", releasesB)
	}
	if enqB := envB.act.enqueuedSnapshot(); len(enqB) != 0 {
		t.Errorf("envB actions enqueued by envA: %+v", enqB)
	}
	if _, _, _, kicksB, _ := envB.act.counts(); kicksB != 0 {
		t.Errorf("envB action kicks after envA landing = %d, want 0", kicksB)
	}
	if _, found, err := envA.svc.store.segmentByID(envA.db, envA.repo, segB.ID); err != nil || found {
		t.Errorf("envA store sees envB segment: found=%v err=%v", found, err)
	}
	if _, found, err := envB.svc.store.segmentByID(envB.db, envB.repo, segA.ID); err != nil || found {
		t.Errorf("envB store sees envA segment: found=%v err=%v", found, err)
	}
	if pending, err := findPendingLandAction(envB.svc.store, envB.db, envB.repo, "main", segB.ID, segB.Head); err != nil || pending != nil {
		t.Errorf("envB pending land action = %+v err=%v, want nil", pending, err)
	}

	if err := envB.stageLanding(t, st); err != nil {
		t.Fatalf("envB stageLanding: %v", err)
	}
	if row := envB.loadTarget("main"); row.TargetHead != "head-1" || row.LastLandedHead != "head-1" || row.NextBase != "head-1" {
		t.Errorf("envB target after landing = %+v, want head-1", row)
	}
	if got := envB.loadSegment(segB.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("envB segment after landing = %+v, want landed", got)
	}
	eventsB := envB.events("main")
	if len(eventsB) != 1 || eventsB[0].Type != "segment_landed" || eventsB[0].SegmentID != segB.ID || eventsB[0].Target != "main" {
		t.Fatalf("envB events after landing = %+v, want segment_landed", eventsB)
	}
	actionsB := envB.actions("main")
	if len(actionsB) != 3 {
		t.Fatalf("envB actions = %+v, want land, close_check_request, delete_branch", actionsB)
	}
	for _, row := range actionsB {
		if row.Repo != envB.repo || row.Target != "main" || row.ID == landA.ID {
			t.Errorf("envB action = %+v, want own repo/target/id distinct from %d", row, landA.ID)
		}
	}
	if attempts := envB.gh.updateAttempts(); len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != "head-1" {
		t.Errorf("envB UpdateRef attempts = %+v, want main/head-1", attempts)
	}
	if attempts := envA.gh.updateAttempts(); len(attempts) != 1 || attempts[0].SHA != "head-1" {
		t.Errorf("envA UpdateRef attempts changed after envB landing: %+v", attempts)
	}
	if releases := envB.arb.releaseSnapshot(); !reflect.DeepEqual(releases, []wi5ReleaseCall{{target: "main", segmentID: int(segB.ID)}}) {
		t.Errorf("envB releases = %+v, want segment %d", releases, segB.ID)
	}
	if releases := envA.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(segA.ID) {
		t.Errorf("envA releases changed after envB landing: %+v", releases)
	}
	if _, _, _, kicksB, _ := envB.act.counts(); kicksB != 1 {
		t.Errorf("envB action kicks = %d, want 1", kicksB)
	}
	if _, _, _, kicksA, _ := envA.act.counts(); kicksA != 1 {
		t.Errorf("envA action kicks changed after envB landing: %d, want 1", kicksA)
	}
	if enqB := envB.act.enqueuedSnapshot(); len(enqB) != 1 || enqB[0].repo != envB.repo || enqB[0].intent.SegmentID != segB.ID {
		t.Errorf("envB enqueued actions = %+v, want one delete_branch for segment %d", enqB, segB.ID)
	}
	if enqA := envA.act.enqueuedSnapshot(); len(enqA) != 1 || enqA[0].repo != envA.repo {
		t.Errorf("envA enqueued actions changed after envB landing: %+v", enqA)
	}
	if len(envA.events("main")) != len(eventsA) || len(envA.actions("main")) != 3 {
		t.Errorf("envA rows changed after envB landing: events=%d actions=%d", len(envA.events("main")), len(envA.actions("main")))
	}
	for _, tc := range []struct {
		env   *wi5Env
		table string
		want  int64
	}{
		{envA, "train_targets", 1},
		{envA, "train_segments", 1},
		{envA, "train_actions", 3},
		{envA, "train_events", 1},
		{envB, "train_targets", 1},
		{envB, "train_segments", 1},
		{envB, "train_actions", 3},
		{envB, "train_events", 1},
	} {
		if got := tc.env.repoRowCount(tc.table); got != tc.want {
			t.Errorf("%s rows in %s = %d, want %d", tc.table, tc.env.repo, got, tc.want)
		}
	}
}

func TestVoidIsolationTwoProjectServices(t *testing.T) {
	t.Run("post-commit hooks and target missing cleanup stay on owning project", func(t *testing.T) {
		_, envA, envB := wi5NewPair(t, nil)
		hooksA, okA := envA.svc.voidSegmentHook.(*postCommitHooks)
		hooksB, okB := envB.svc.voidSegmentHook.(*postCommitHooks)
		if !okA || !okB || hooksA == hooksB || hooksA.svc != envA.svc || hooksB.svc != envB.svc ||
			hooksA.arb != failureArbiterRuntime(envA.arb) || hooksB.arb != failureArbiterRuntime(envB.arb) ||
			hooksA.act != actionRuntime(envA.act) || hooksB.act != actionRuntime(envB.act) {
			t.Fatalf("post-commit hooks not project isolated: A=%T B=%T", envA.svc.voidSegmentHook, envB.svc.voidSegmentHook)
		}
		for _, env := range []*wi5Env{envA, envB} {
			hooks, ok := env.svc.voidSegmentHook.(*postCommitHooks)
			if !ok {
				t.Fatalf("void hook = %T, want *postCommitHooks", env.svc.voidSegmentHook)
			}
			if env.svc.pendingActionHook != pendingActionHook(hooks) ||
				env.svc.targetMissingHook != targetMissingCleanupHook(hooks) ||
				env.svc.landedHook != landedSegmentHook(hooks) {
				t.Errorf("service %s post-commit hooks do not share one implementation", env.repo)
			}
		}

		outcomeA := voidOutcome{VoidedSegments: []int64{11, 12}, ActionIDs: []int64{21, 22}, NextBase: "base"}
		if err := envA.svc.runVoidHooks(context.Background(), "main", outcomeA); err != nil {
			t.Fatalf("envA runVoidHooks: %v", err)
		}
		wantReleasesA := []wi5ReleaseCall{{target: "main", segmentID: 11}, {target: "main", segmentID: 12}}
		if got := envA.arb.releaseSnapshot(); !reflect.DeepEqual(got, wantReleasesA) {
			t.Errorf("envA releases = %+v, want %+v", got, wantReleasesA)
		}
		if got := envB.arb.releaseSnapshot(); len(got) != 0 {
			t.Errorf("envB releases after envA void hooks = %+v, want none", got)
		}
		if _, _, _, kicksA, _ := envA.act.counts(); kicksA != 1 {
			t.Errorf("envA action kicks = %d, want 1", kicksA)
		}
		if _, _, _, kicksB, _ := envB.act.counts(); kicksB != 0 {
			t.Errorf("envB action kicks after envA void hooks = %d, want 0", kicksB)
		}

		outcomeB := voidOutcome{VoidedSegments: []int64{31}, ActionIDs: []int64{41}, NextBase: "other-base"}
		if err := voidTargetAfterCommit(context.Background(), envB.svc, "other", outcomeB); err != nil {
			t.Fatalf("envB voidTargetAfterCommit: %v", err)
		}
		if got, want := envB.arb.releaseSnapshot(), []wi5ReleaseCall{{target: "other", segmentID: 31}}; !reflect.DeepEqual(got, want) {
			t.Errorf("envB releases = %+v, want %+v", got, want)
		}
		if got := envA.arb.releaseSnapshot(); !reflect.DeepEqual(got, wantReleasesA) {
			t.Errorf("envA releases changed after envB void hooks: %+v", got)
		}
		if _, _, _, kicksB, _ := envB.act.counts(); kicksB != 1 {
			t.Errorf("envB action kicks = %d, want 1", kicksB)
		}
		if _, _, _, kicksA, _ := envA.act.counts(); kicksA != 1 {
			t.Errorf("envA action kicks changed after envB void hooks = %d, want 1", kicksA)
		}

		if err := envA.svc.runTargetMissingHook(context.Background(), envA.ensureActor("main"),
			&tickState{Target: targetRow{Target: "main"}}, voidOutcome{}); err != nil {
			t.Fatalf("envA target missing hook: %v", err)
		}
		if got := envA.arb.cleanedSnapshot(); !reflect.DeepEqual(got, []string{"main"}) {
			t.Errorf("envA cleanup targets = %v, want [main]", got)
		}
		if got := envB.arb.cleanedSnapshot(); len(got) != 0 {
			t.Errorf("envB cleanup targets after envA hook = %v, want none", got)
		}
		if err := envB.svc.runTargetMissingHook(context.Background(), envB.ensureActor("other"),
			&tickState{Target: targetRow{Target: "other"}}, voidOutcome{}); err != nil {
			t.Fatalf("envB target missing hook: %v", err)
		}
		if got := envB.arb.cleanedSnapshot(); !reflect.DeepEqual(got, []string{"other"}) {
			t.Errorf("envB cleanup targets = %v, want [other]", got)
		}
		if got := envA.arb.cleanedSnapshot(); !reflect.DeepEqual(got, []string{"main"}) {
			t.Errorf("envA cleanup targets changed after envB hook = %v, want [main]", got)
		}
	})

	t.Run("failure timeout voiding stays on owning project", func(t *testing.T) {
		_, envA, envB := wi5NewPair(t, nil)
		old := tickTestBase.Add(-time.Hour)
		envA.seedTarget("main", "target-head", "target-head", "target-head", &old, nil)
		envB.seedTarget("main", "target-head", "target-head", "target-head", &old, nil)
		failedAt := tickTestBase.Add(-31 * time.Minute)
		prA, prB := 71, 72
		segA := wi5SeedFailedSegment(t, envA, "main", "train/main/vt-shared", "target-head", "head-fail-a", "failed", &prA, &failedAt)
		segB := wi5SeedFailedSegment(t, envB, "main", "train/main/vt-shared", "target-head", "head-fail-b", "failed", &prB, &failedAt)
		now := tickTestBase

		voidedA, err := stageFailureTimeout(context.Background(), envA.svc, envA.arb, envA.act,
			envA.ensureActor("main"), &tickState{Target: envA.loadTarget("main"), At: now, ObservedAt: now}, now, 30*time.Minute)
		if err != nil {
			t.Fatalf("envA stageFailureTimeout: %v", err)
		}
		if want := []int64{segA.ID}; !reflect.DeepEqual(voidedA, want) {
			t.Fatalf("envA voided = %v, want %v", voidedA, want)
		}
		if got := envA.loadSegment(segA.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("envA segment = %+v, want voided", got)
		}
		if got := envA.loadTarget("main"); got.NextBase != "target-head" {
			t.Errorf("envA target next_base = %q, want target-head", got.NextBase)
		}
		eventsA := envA.events("main")
		if len(eventsA) != 1 || eventsA[0].Type != "segment_voided" || eventsA[0].SegmentID != segA.ID || eventsA[0].Target != "main" {
			t.Fatalf("envA events = %+v, want segment_voided", eventsA)
		}
		if rows := envA.eventRows("main"); len(rows) != 1 || rows[0].Repo != envA.repo {
			t.Errorf("envA raw event rows = %+v, want one in %s", rows, envA.repo)
		}
		actionsA := envA.actions("main")
		if len(actionsA) != 1 || actionsA[0].Kind != actionKindCloseCheckRequest || actionsA[0].Repo != envA.repo {
			t.Errorf("envA actions = %+v, want one close_check_request in %s", actionsA, envA.repo)
		}
		if releases := envA.arb.releaseSnapshot(); !reflect.DeepEqual(releases, []wi5ReleaseCall{{target: "main", segmentID: int(segA.ID)}}) {
			t.Errorf("envA releases = %+v, want segment %d", releases, segA.ID)
		}
		if _, _, _, kicksA, _ := envA.act.counts(); kicksA != 1 {
			t.Errorf("envA action kicks = %d, want 1", kicksA)
		}

		if got := envB.loadSegment(segB.ID); got.State != "failed" || got.Ended != nil {
			t.Errorf("envB segment changed by envA timeout: %+v", got)
		}
		if events := envB.events("main"); len(events) != 0 {
			t.Errorf("envB events after envA timeout = %+v, want none", events)
		}
		if actions := envB.actions("main"); len(actions) != 0 {
			t.Errorf("envB actions after envA timeout = %+v, want none", actions)
		}
		if releases := envB.arb.releaseSnapshot(); len(releases) != 0 {
			t.Errorf("envB arbiter released by envA timeout: %+v", releases)
		}
		if _, _, _, kicksB, _ := envB.act.counts(); kicksB != 0 {
			t.Errorf("envB action kicks after envA timeout = %d, want 0", kicksB)
		}

		voidedB, err := stageFailureTimeout(context.Background(), envB.svc, envB.arb, envB.act,
			envB.ensureActor("main"), &tickState{Target: envB.loadTarget("main"), At: now, ObservedAt: now}, now, 30*time.Minute)
		if err != nil {
			t.Fatalf("envB stageFailureTimeout: %v", err)
		}
		if want := []int64{segB.ID}; !reflect.DeepEqual(voidedB, want) {
			t.Fatalf("envB voided = %v, want %v", voidedB, want)
		}
		if got := envB.loadSegment(segB.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("envB segment = %+v, want voided", got)
		}
		eventsB := envB.events("main")
		if len(eventsB) != 1 || eventsB[0].Type != "segment_voided" || eventsB[0].SegmentID != segB.ID {
			t.Fatalf("envB events = %+v, want segment_voided", eventsB)
		}
		actionsB := envB.actions("main")
		if len(actionsB) != 1 || actionsB[0].Kind != actionKindCloseCheckRequest || actionsB[0].Repo != envB.repo {
			t.Errorf("envB actions = %+v, want one close_check_request in %s", actionsB, envB.repo)
		}
		if releases := envB.arb.releaseSnapshot(); !reflect.DeepEqual(releases, []wi5ReleaseCall{{target: "main", segmentID: int(segB.ID)}}) {
			t.Errorf("envB releases = %+v, want segment %d", releases, segB.ID)
		}
		if _, _, _, kicksB, _ := envB.act.counts(); kicksB != 1 {
			t.Errorf("envB action kicks = %d, want 1", kicksB)
		}
		if len(envA.events("main")) != 1 || len(envA.actions("main")) != 1 {
			t.Errorf("envA rows changed after envB timeout: events=%d actions=%d", len(envA.events("main")), len(envA.actions("main")))
		}
		if releases := envA.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(segA.ID) {
			t.Errorf("envA releases changed after envB timeout: %+v", releases)
		}
		if _, _, _, kicksA, _ := envA.act.counts(); kicksA != 1 {
			t.Errorf("envA action kicks changed after envB timeout = %d, want 1", kicksA)
		}
	})
}

func wi5SeedFailureChecks(g *breakageTestGitHub, head, testName string, runID, jobID int64) {
	g.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	g.setCheckRuns(head, github.CheckRun{
		ID: 11, Name: "ci", Status: "completed", Conclusion: "failure",
		CheckSuiteID: 77, HeadSHA: head, StartedAt: tickTestBase.Add(-time.Minute),
		DetailsURL: "https://example.test/details/11",
	})
	g.setWorkflowRuns(head, github.WorkflowRun{
		ID: runID, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure",
		HeadSHA: head, CheckSuiteID: 77, URL: "https://example.test/runs/failure",
	})
	g.setJobs(runID, github.Job{
		ID: jobID, RunID: runID, Name: "ci", Status: "completed", Conclusion: "failure",
		URL: "https://example.test/jobs/failure",
	})
	g.setJobLog(jobID, "=== RUN   "+testName+"\n--- FAIL: "+testName+" (0.01s)\n")
}

func wi5SeedHealthyChecks(g *breakageTestGitHub, head string) {
	g.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	g.setCheckRuns(head, github.CheckRun{
		ID: 12, Name: "ci", Status: "completed", Conclusion: "success",
		CheckSuiteID: 77, HeadSHA: head, StartedAt: tickTestBase.Add(-time.Minute),
	})
}

func TestBreakageIsolationTwoProjectServices(t *testing.T) {
	_, envA, envB := wi5NewPair(t, nil)
	old := tickTestBase.Add(-time.Hour)
	envA.seedTarget("main", "head-1", "head-1", "head-1", &old, nil)
	envB.seedTarget("main", "head-1", "head-1", "head-1", &old, nil)
	wi5SeedFailureChecks(envA.gh, "head-1", "TestProjectA", 900, 77)
	wi5SeedHealthyChecks(envB.gh, "head-1")

	if err := stageBreakage(context.Background(), envA.svc, envA.ensureActor("main")); err != nil {
		t.Fatalf("envA stageBreakage: %v", err)
	}
	rowA := envA.loadTarget("main")
	if rowA.BrokenAt == nil || !rowA.BrokenAt.Equal(tickTestBase) || rowA.BrokenHead != "head-1" || rowA.BrokenDetail == "" {
		t.Fatalf("envA target after breakage = %+v, want broken head-1 at %v", rowA, tickTestBase)
	}
	checks := wi4DecodeFailureChecks(t, rowA.BrokenDetail)
	if len(checks) != 1 || checks[0].Check != "ci" || !reflect.DeepEqual(checks[0].Tests, []string{"TestProjectA"}) {
		t.Errorf("envA broken detail = %+v, want ci with TestProjectA", checks)
	}
	eventsA := envA.events("main")
	if len(eventsA) != 1 || eventsA[0].Type != "target_breakage_opened" || eventsA[0].Target != "main" {
		t.Fatalf("envA events = %+v, want target_breakage_opened", eventsA)
	}
	if rows := envA.eventRows("main"); len(rows) != 1 || rows[0].Repo != envA.repo {
		t.Errorf("envA raw event rows = %+v, want one in %s", rows, envA.repo)
	}
	if calls := envA.gh.requiredSnapshot(); !reflect.DeepEqual(calls, []string{"main"}) {
		t.Errorf("envA RequiredChecks calls = %v, want [main]", calls)
	}

	rowB := envB.loadTarget("main")
	if rowB.BrokenAt != nil || rowB.BrokenHead != "" || rowB.BrokenDetail != "" || rowB.BrokenLastPassed != "" {
		t.Errorf("envB target changed by envA breakage: %+v", rowB)
	}
	if events := envB.events("main"); len(events) != 0 {
		t.Errorf("envB events after envA breakage = %+v, want none", events)
	}
	if rows := envB.eventRows("main"); len(rows) != 0 {
		t.Errorf("envB raw event rows after envA breakage = %+v, want none", rows)
	}
	if calls := envB.gh.requiredSnapshot(); len(calls) != 0 {
		t.Errorf("envB GitHub called by envA breakage: %v", calls)
	}

	if err := stageBreakage(context.Background(), envB.svc, envB.ensureActor("main")); err != nil {
		t.Fatalf("envB stageBreakage: %v", err)
	}
	rowB = envB.loadTarget("main")
	if rowB.BrokenAt != nil || rowB.BrokenHead != "" || rowB.BrokenDetail != "" || rowB.BrokenLastPassed != "head-1" {
		t.Errorf("envB target after healthy breakage = %+v, want healthy with last_passed head-1", rowB)
	}
	if events := envB.events("main"); len(events) != 0 {
		t.Errorf("envB events after healthy breakage = %+v, want none", events)
	}
	if calls := envB.gh.requiredSnapshot(); !reflect.DeepEqual(calls, []string{"main"}) {
		t.Errorf("envB RequiredChecks calls = %v, want [main]", calls)
	}
	rowA2 := envA.loadTarget("main")
	if rowA2.BrokenAt == nil || !rowA2.BrokenAt.Equal(*rowA.BrokenAt) || rowA2.BrokenHead != rowA.BrokenHead || rowA2.BrokenDetail != rowA.BrokenDetail {
		t.Errorf("envA target changed by envB breakage: before=%+v after=%+v", rowA, rowA2)
	}
	if len(envA.events("main")) != 1 {
		t.Errorf("envA events changed by envB breakage: %+v", envA.events("main"))
	}
	if n := envA.repoRowCount("train_targets"); n != 1 {
		t.Errorf("envA target rows = %d, want 1", n)
	}
	if n := envB.repoRowCount("train_targets"); n != 1 {
		t.Errorf("envB target rows = %d, want 1", n)
	}
}

func TestTickIsolationStaticImportGuard(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed to locate internal/train")
	}
	dir := filepath.Dir(thisFile)
	files := []string{
		"tick.go", "landing.go", "tick_pipeline.go", "voiding.go",
		"breakage.go", "failure_timeout.go", "tick_seams.go",
	}
	ownedSeams := map[string]bool{
		"runTick":            true,
		"tryTick":            true,
		"newTickExtension":   true,
		"newCapacityPoller":  true,
		"newPostCommitHooks": true,
		"bootstrapRuntime":   true,
	}
	var assignments []string
	for _, name := range files {
		path := filepath.Join(dir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		if violations, scanErr := runtimeImportScanSource(name, string(src)); scanErr != nil {
			t.Fatalf("scanning %s: %v", name, scanErr)
		} else {
			for _, v := range violations {
				t.Errorf("%s: legacy/forbidden runtime usage %s: %s", name, v.pos, v.msg)
			}
		}
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if parseErr != nil {
			t.Fatalf("parsing %s: %v", name, parseErr)
		}
		initCount := 0
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.ImportSpec:
				importPath, unquoteErr := strconv.Unquote(n.Path.Value)
				if unquoteErr != nil {
					t.Errorf("%s: unquoting import %s: %v", name, n.Path.Value, unquoteErr)
					return true
				}
				if importPath == "os" || importPath == "os/exec" || importPath == "syscall" {
					t.Errorf("%s imports %q; tick code must use external interfaces", name, importPath)
				}
			case *ast.FuncDecl:
				if n.Name.Name == "init" {
					initCount++
				}
			case *ast.CallExpr:
				sel, isSel := n.Fun.(*ast.SelectorExpr)
				if !isSel || sel.Sel.Name != "Table" || len(n.Args) == 0 {
					return true
				}
				lit, isLit := n.Args[0].(*ast.BasicLit)
				if !isLit || lit.Kind != token.STRING {
					t.Errorf("%s uses non-literal Table argument", name)
					return true
				}
				table, unquoteErr := strconv.Unquote(lit.Value)
				if unquoteErr != nil {
					t.Errorf("%s: unquoting table %s: %v", name, lit.Value, unquoteErr)
					return true
				}
				if !strings.HasPrefix(table, "train_") {
					t.Errorf("%s Table(%q) must use a train_* table", name, table)
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					sel, isSel := lhs.(*ast.SelectorExpr)
					if !isSel {
						continue
					}
					ident, isIdent := sel.X.(*ast.Ident)
					if !isIdent || ident.Name != "runtimeSeams" {
						continue
					}
					assignments = append(assignments, name+":"+sel.Sel.Name)
					if !ownedSeams[sel.Sel.Name] {
						t.Errorf("%s assigns runtimeSeams.%s, not a tick-owned hook", name, sel.Sel.Name)
					}
				}
			}
			return true
		})
		if name == "tick_seams.go" {
			if initCount != 1 {
				t.Errorf("tick_seams.go init functions = %d, want 1", initCount)
			}
		} else if initCount != 0 {
			t.Errorf("%s defines init(), want consolidated registration in tick_seams.go", name)
		}
	}
	assignedFields := make(map[string]bool, len(ownedSeams))
	for _, entry := range assignments {
		parts := strings.SplitN(entry, ":", 2)
		if len(parts) != 2 {
			t.Errorf("malformed seam assignment %q", entry)
			continue
		}
		if parts[0] != "tick_seams.go" {
			t.Errorf("tick-owned seam assignment outside tick_seams.go: %s", entry)
		}
		assignedFields[parts[1]] = true
	}
	for field := range ownedSeams {
		if !assignedFields[field] {
			t.Errorf("tick_seams.go missing assignment for %s", field)
		}
	}
	if len(assignments) != len(ownedSeams) {
		t.Errorf("tick seam assignments = %v, want exactly %d unique hooks", assignments, len(ownedSeams))
	}
}
