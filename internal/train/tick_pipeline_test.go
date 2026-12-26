package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

const pipelineTestTimeout = 5 * time.Second

var pipelineTestBase = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

type pipelineTestContextKey struct{}

type pipelineTestTimer struct {
	at time.Time
	ch chan time.Time
}

type pipelineTestClock struct {
	mu             sync.Mutex
	now            time.Time
	timers         []pipelineTestTimer
	afterDurations []time.Duration
}

func newPipelineTestClock(now time.Time) *pipelineTestClock {
	return &pipelineTestClock{now: now}
}

func (c *pipelineTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *pipelineTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	c.afterDurations = append(c.afterDurations, d)
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, pipelineTestTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	return ch
}

func (c *pipelineTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	kept := c.timers[:0]
	var due []chan time.Time
	for _, timer := range c.timers {
		if !timer.at.After(now) {
			due = append(due, timer.ch)
		} else {
			kept = append(kept, timer)
		}
	}
	c.timers = kept
	c.mu.Unlock()
	for _, ch := range due {
		select {
		case ch <- now:
		default:
		}
	}
}

func (c *pipelineTestClock) afterSnapshot() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.afterDurations...)
}

func (c *pipelineTestClock) waitAfter(t *testing.T, n int) []time.Duration {
	t.Helper()
	deadline := time.Now().Add(pipelineTestTimeout)
	for {
		durations := c.afterSnapshot()
		if len(durations) >= n {
			return durations
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d clock.After calls, have %d", n, len(durations))
		}
		time.Sleep(time.Millisecond)
	}
}

type pipelineTestGitHub struct {
	github.Client

	mu            sync.Mutex
	branches      map[string]string
	runnerStatus  github.RunnerStatus
	inProgress    int
	runnerErr     error
	inProgressErr error
	runJobsErr    error
	updateErr     error
	deleteErr     error
	runnerCalls   [][]string
	inProgressN   int
	runJobsCalls  []int64
	updateCalls   []pipelineTestRefCall
	deleteCalls   []string
	onUpdate      func(branch, sha string) error
	jobs          map[int64][]github.Job
	blockStart    chan struct{}
	blockRelease  chan struct{}
}

type pipelineTestRefCall struct {
	branch string
	sha    string
}

func newPipelineTestGitHub() *pipelineTestGitHub {
	return &pipelineTestGitHub{
		branches: make(map[string]string),
		jobs:     make(map[int64][]github.Job),
	}
}

func (g *pipelineTestGitHub) setBranch(branch, sha string) {
	g.mu.Lock()
	g.branches[branch] = sha
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setRunners(status github.RunnerStatus) {
	g.mu.Lock()
	g.runnerStatus = status
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setInProgress(count int) {
	g.mu.Lock()
	g.inProgress = count
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setJobs(runID int64, jobs ...github.Job) {
	g.mu.Lock()
	g.jobs[runID] = append([]github.Job(nil), jobs...)
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setOnUpdate(fn func(branch, sha string) error) {
	g.mu.Lock()
	g.onUpdate = fn
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setUpdateErr(err error) {
	g.mu.Lock()
	g.updateErr = err
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setRunnerErr(err error) {
	g.mu.Lock()
	g.runnerErr = err
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setRunJobsErr(err error) {
	g.mu.Lock()
	g.runJobsErr = err
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) setInProgressBlock(start, release chan struct{}) {
	g.mu.Lock()
	g.blockStart = start
	g.blockRelease = release
	g.mu.Unlock()
}

func (g *pipelineTestGitHub) BranchHead(_ context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if sha, ok := g.branches[branch]; ok {
		return sha, nil
	}
	return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch not found"}
}

func (g *pipelineTestGitHub) CompareCommits(context.Context, string, string) (github.CommitRelation, error) {
	return github.CommitDiverged, nil
}

func (g *pipelineTestGitHub) RequiredChecks(context.Context, string) (github.RequiredChecks, error) {
	return github.RequiredChecks{}, nil
}

func (g *pipelineTestGitHub) CheckRuns(context.Context, string, github.CheckFilter) ([]github.CheckRun, error) {
	return nil, nil
}

func (g *pipelineTestGitHub) CommitStatuses(context.Context, string, []string) ([]github.CommitStatus, error) {
	return nil, nil
}

func (g *pipelineTestGitHub) WorkflowRuns(context.Context, string, github.RunFilter) ([]github.WorkflowRun, error) {
	return nil, nil
}

func (g *pipelineTestGitHub) Runners(_ context.Context, labels []string) (github.RunnerStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runnerCalls = append(g.runnerCalls, append([]string(nil), labels...))
	if g.runnerErr != nil {
		return github.RunnerStatus{}, g.runnerErr
	}
	return g.runnerStatus, nil
}

func (g *pipelineTestGitHub) InProgressJobs(ctx context.Context) (int, error) {
	g.mu.Lock()
	g.inProgressN++
	start := g.blockStart
	release := g.blockRelease
	g.mu.Unlock()
	if start != nil {
		select {
		case start <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inProgressErr != nil {
		return 0, g.inProgressErr
	}
	return g.inProgress, nil
}

func (g *pipelineTestGitHub) RunJobs(_ context.Context, runID int64) ([]github.Job, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runJobsCalls = append(g.runJobsCalls, runID)
	if g.runJobsErr != nil {
		return nil, g.runJobsErr
	}
	return append([]github.Job(nil), g.jobs[runID]...), nil
}

func (g *pipelineTestGitHub) UpdateRef(_ context.Context, branch, sha string) error {
	g.mu.Lock()
	g.updateCalls = append(g.updateCalls, pipelineTestRefCall{branch: branch, sha: sha})
	hook := g.onUpdate
	err := g.updateErr
	g.mu.Unlock()
	if hook != nil {
		if hookErr := hook(branch, sha); hookErr != nil {
			return hookErr
		}
	}
	return err
}

func (g *pipelineTestGitHub) DeleteBranch(_ context.Context, branch string) error {
	g.mu.Lock()
	g.deleteCalls = append(g.deleteCalls, branch)
	err := g.deleteErr
	g.mu.Unlock()
	return err
}

func (g *pipelineTestGitHub) CloseCheckRequest(context.Context, int) error { return nil }
func (g *pipelineTestGitHub) CancelRun(context.Context, int64) error       { return nil }

func (g *pipelineTestGitHub) snapshotInProgress() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inProgressN
}

func (g *pipelineTestGitHub) runnersCalls() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	result := make([][]string, 0, len(g.runnerCalls))
	for _, call := range g.runnerCalls {
		result = append(result, append([]string(nil), call...))
	}
	return result
}

func (g *pipelineTestGitHub) runJobsSnapshot() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.runJobsCalls...)
}

func (g *pipelineTestGitHub) updateSnapshot() []pipelineTestRefCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]pipelineTestRefCall(nil), g.updateCalls...)
}

func (g *pipelineTestGitHub) deleteSnapshot() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.deleteCalls...)
}

type pipelineTestExternal struct {
	external.Service
}

type pipelineTestStages struct {
	mu          sync.Mutex
	log         []string
	nows        []time.Time
	pollErr     error
	scheduleErr error
	args        []any
}

func (s *pipelineTestStages) record(name string, ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) {
	s.mu.Lock()
	s.log = append(s.log, name)
	s.nows = append(s.nows, now)
	s.args = append(s.args, ctx, svc, arb, act, a, st)
	s.mu.Unlock()
}

func (s *pipelineTestStages) pollChecks(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	s.record("poll", ctx, svc, arb, act, a, st, now)
	return s.pollErr
}

func (s *pipelineTestStages) schedule(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	s.record("schedule", ctx, svc, arb, act, a, st, now)
	return s.scheduleErr
}

func (s *pipelineTestStages) snapshot() ([]string, []time.Time, []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...), append([]time.Time(nil), s.nows...), append([]any(nil), s.args...)
}

func (s *pipelineTestStages) add(name string) {
	s.mu.Lock()
	s.log = append(s.log, name)
	s.mu.Unlock()
}

type pipelineTestBackground struct {
	name string
}

func (*pipelineTestBackground) Start(context.Context) error    { return nil }
func (*pipelineTestBackground) Stop(context.Context) error     { return nil }
func (*pipelineTestBackground) WaitIdle(context.Context) error { return nil }

type pipelineTestArbiter struct {
	failureArbiterRuntime

	mu             sync.Mutex
	queued         int
	expired        []segmentCandidate
	expireCalls    int
	expireNow      time.Time
	expireInterval time.Duration
	updates        []capacitySnapshot
	updateCall     int
}

func (a *pipelineTestArbiter) queuedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queued
}

func (a *pipelineTestArbiter) setQueued(n int) {
	a.mu.Lock()
	a.queued = n
	a.mu.Unlock()
}

func (a *pipelineTestArbiter) ExpirePending(now time.Time, interval time.Duration) []segmentCandidate {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expireCalls++
	a.expireNow = now
	a.expireInterval = interval
	return append([]segmentCandidate(nil), a.expired...)
}

func (a *pipelineTestArbiter) expireSnapshot() (int, time.Time, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.expireCalls, a.expireNow, a.expireInterval
}

func (a *pipelineTestArbiter) UpdateSnapshot(s capacitySnapshot) {
	a.mu.Lock()
	a.updateCall++
	a.updates = append(a.updates, s)
	a.mu.Unlock()
}

func (a *pipelineTestArbiter) updateSnapshot() (int, []capacitySnapshot) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.updateCall, append([]capacitySnapshot(nil), a.updates...)
}

type pipelineTestActionRuntime struct {
	actionRuntime

	mu           sync.Mutex
	reconcileErr error
	starts       int
	stops        int
	waits        int
	reconciles   int
}

func (a *pipelineTestActionRuntime) Start(context.Context) error { a.addStart(); return nil }
func (a *pipelineTestActionRuntime) Stop(context.Context) error  { a.addStop(); return nil }
func (a *pipelineTestActionRuntime) WaitIdle(context.Context) error {
	a.mu.Lock()
	a.waits++
	a.mu.Unlock()
	return nil
}

func (a *pipelineTestActionRuntime) ReconcilePending(ctx context.Context) error {
	a.mu.Lock()
	a.reconciles++
	err := a.reconcileErr
	a.mu.Unlock()
	return err
}

func (a *pipelineTestActionRuntime) addStart() {
	a.mu.Lock()
	a.starts++
	a.mu.Unlock()
}

func (a *pipelineTestActionRuntime) addStop() {
	a.mu.Lock()
	a.stops++
	a.mu.Unlock()
}

func (a *pipelineTestActionRuntime) reconcileCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reconciles
}

type pipelineTestEnv struct {
	t       *testing.T
	svc     *Service
	db      *gorm.DB
	gh      *pipelineTestGitHub
	clk     *pipelineTestClock
	repo    string
	project external.Project
	logs    *bytes.Buffer
}

func pipelineTestUseSeams(t *testing.T, configure func(*runtimeHooks)) runtimeHooks {
	t.Helper()
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	runtimeSeams = runtimeTestSkeletonSeams()
	registerActionArbiterSeams()
	registerTickPipelineSeams()
	if configure != nil {
		configure(&runtimeSeams)
	}
	return runtimeSeams
}

func newPipelineTestEnv(t *testing.T, mutate func(*Config), configure func(*runtimeHooks)) *pipelineTestEnv {
	t.Helper()
	pipelineTestUseSeams(t, configure)
	project := external.Project{ID: 7, Name: "acme/app", Target: "main"}
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	if mutate != nil {
		mutate(&cfg)
	}
	db := newStoreTestDB(t)
	clk := newPipelineTestClock(pipelineTestBase)
	gh := newPipelineTestGitHub()
	logs := &bytes.Buffer{}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: &pipelineTestExternal{},
		Logger:   slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
		defer cancel()
		_ = svc.Stop(ctx)
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return &pipelineTestEnv{
		t:       t,
		svc:     svc,
		db:      db,
		gh:      gh,
		clk:     clk,
		repo:    svc.repoKey(),
		project: project,
		logs:    logs,
	}
}

func pipelineTestTimePtr(at time.Time) *time.Time { return &at }

func (env *pipelineTestEnv) seedTarget(target string, mutate func(*targetRow)) targetRow {
	env.t.Helper()
	row := targetRow{
		Repo:           env.repo,
		Target:         target,
		TargetHead:     "head-0",
		NextBase:       "head-0",
		LastLandedHead: "head-0",
		ObservedAt:     pipelineTestTimePtr(pipelineTestBase.Add(-time.Hour)),
		Updated:        pipelineTestBase.Add(-time.Hour),
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.svc.store.createTarget(env.db, row); err != nil {
		env.t.Fatalf("creating target %s: %v", target, err)
	}
	return row
}

func (env *pipelineTestEnv) seedSegment(repo, target, branch, base, head, state string, mutate func(*segmentRow)) segmentRow {
	env.t.Helper()
	row := segmentRow{
		Repo:        repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        base,
		Head:        head,
		RequestedBy: "tester",
		State:       state,
		AcceptedAt:  pipelineTestBase.Add(-5 * time.Second),
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.svc.store.insertSegment(env.db, &row); err != nil {
		env.t.Fatalf("inserting segment %s: %v", branch, err)
	}
	return row
}

func (env *pipelineTestEnv) seedRun(repo string, segmentID, runID int64, demand string) runRow {
	env.t.Helper()
	row := runRow{
		Repo:        repo,
		SegmentID:   segmentID,
		GitHubRunID: runID,
		RunAttempt:  1,
		URL:         "https://example.test/runs",
		Started:     pipelineTestTimePtr(pipelineTestBase),
		DemandJSON:  demand,
	}
	if err := env.svc.store.insertRun(env.db, &row); err != nil {
		env.t.Fatalf("inserting run %d: %v", runID, err)
	}
	return row
}

func pipelineTestFindPoller(svc *Service) *capacityPoller {
	for _, ext := range svc.extensions {
		if p, ok := ext.(*capacityPoller); ok {
			return p
		}
	}
	return nil
}

func pipelineTestCountPollers(svc *Service) int {
	count := 0
	for _, ext := range svc.extensions {
		if _, ok := ext.(*capacityPoller); ok {
			count++
		}
	}
	return count
}

func pipelineTestWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(pipelineTestTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func pipelineTestSeedPassedSegment(t *testing.T, env *pipelineTestEnv) (segmentRow, targetRow) {
	t.Helper()
	target := env.seedTarget("main", func(row *targetRow) {
		row.TargetHead = "base-0"
		row.NextBase = "base-0"
		row.LastLandedHead = "base-0"
	})
	seg := env.seedSegment(env.repo, "main", "train/main/1", "base-0", "head-1", "passed", nil)
	return seg, target
}

func TestTickPipelineExtendTickStageOrderAndErrors(t *testing.T) {
	t.Run("poll landing then schedule with tick time", func(t *testing.T) {
		stages := &pipelineTestStages{}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.stages = stages
		})
		seg, target := pipelineTestSeedPassedSegment(t, env)
		grantedAt := pipelineTestBase.Add(-10 * time.Minute)
		expiresAt := pipelineTestBase.Add(-time.Minute)
		heldWindow := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
			Target:      "main",
			SessionID:   901,
			Tag:         "window-a",
			RequestedBy: "alice",
			Segments:    1,
			State:       string(submitWindowHeld),
			ClaimedAt:   pipelineTestBase.Add(-10 * time.Minute),
			GrantedAt:   &grantedAt,
			ExpiresAt:   &expiresAt,
		})
		waitingWindow := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
			Target:      "main",
			SessionID:   902,
			Tag:         "window-b",
			RequestedBy: "bob",
			Segments:    1,
			State:       string(submitWindowWaiting),
			ClaimedAt:   pipelineTestBase.Add(-5 * time.Minute),
		})
		var expiryLogged atomic.Bool
		env.svc.onEventsCommitted = func() {
			var count int64
			if err := env.db.Table("train_events").
				Where("repo = ? AND target = ? AND type = ?", env.repo, "main", eventTypeSubmitWindowEnded).
				Count(&count).Error; err != nil {
				return
			}
			if count > 0 && expiryLogged.CompareAndSwap(false, true) {
				stages.add("expiry")
			}
		}
		env.gh.setOnUpdate(func(branch, sha string) error {
			stages.add("land")
			return nil
		})
		actor, err := env.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		at := pipelineTestBase.Add(15 * time.Second)
		st := &tickState{Target: target, Open: []segmentRow{seg}, At: at, ObservedAt: at}
		deps, ok := env.svc.tickExtension.(*pipelineDeps)
		if !ok {
			t.Fatalf("tickExtension = %T, want *pipelineDeps", env.svc.tickExtension)
		}
		ctx := context.WithValue(context.Background(), pipelineTestContextKey{}, "ctx")
		if err := deps.ExtendTick(ctx, actor, st); err != nil {
			t.Fatalf("ExtendTick: %v", err)
		}
		log, nows, args := stages.snapshot()
		if !reflect.DeepEqual(log, []string{"poll", "expiry", "land", "schedule"}) {
			t.Errorf("stage order = %v, want poll, expiry, land, schedule", log)
		}
		if len(nows) != 2 || !nows[0].Equal(at) || !nows[1].Equal(at) {
			t.Errorf("stage times = %v, want both %v", nows, at)
		}
		for _, index := range []int{0, 1} {
			offset := index * 6
			if args[offset] != ctx || args[offset+1] != env.svc || args[offset+2] != deps.arb ||
				args[offset+3] != deps.act || args[offset+4] != actor || args[offset+5] != st {
				t.Errorf("stage %d args = %#v, want ctx/svc/arb/act/actor/st", index, args[offset:offset+6])
			}
		}
		updates := env.gh.updateSnapshot()
		if len(updates) != 1 || updates[0].branch != "main" || updates[0].sha != "head-1" {
			t.Errorf("UpdateRef calls = %+v, want main head-1", updates)
		}
		if got := env.loadSegmentState(seg.ID); got != "landed" {
			t.Errorf("segment state = %q, want landed", got)
		}
		ended := loadSubmitWindowForTest(t, env.db, heldWindow.ID)
		if ended.State != string(submitWindowEnded) || ended.EndReason == nil || *ended.EndReason != string(submitWindowEndReasonExpired) {
			t.Errorf("expired window = %+v, want ended with reason expired", ended)
		}
		if ended.EndedAt == nil || !ended.EndedAt.Equal(pipelineTestBase) {
			t.Errorf("expired window ended_at = %v, want commit time %v", ended.EndedAt, pipelineTestBase)
		}
		granted := loadSubmitWindowForTest(t, env.db, waitingWindow.ID)
		if granted.State != string(submitWindowHeld) {
			t.Errorf("handover window state = %q, want held", granted.State)
		}
		wantExpires := pipelineTestBase.Add(env.svc.cfg.SubmitWindowTimeout)
		if granted.GrantedAt == nil || !granted.GrantedAt.Equal(pipelineTestBase) ||
			granted.ExpiresAt == nil || !granted.ExpiresAt.Equal(wantExpires) {
			t.Errorf("handover granted_at/expires_at = %v/%v, want %v/%v", granted.GrantedAt, granted.ExpiresAt, pipelineTestBase, wantExpires)
		}
	})

	t.Run("zero tick time uses service clock", func(t *testing.T) {
		stages := &pipelineTestStages{}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.stages = stages
		})
		env.clk.Advance(7 * time.Second)
		target := env.seedTarget("main", nil)
		actor, err := env.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		deps := &pipelineDeps{svc: env.svc, arb: env.svc.failureArbiter(), act: env.svc.failureActionExecutor()}
		if err := deps.ExtendTick(context.Background(), actor, &tickState{Target: target}); err != nil {
			t.Fatalf("ExtendTick: %v", err)
		}
		_, nows, _ := stages.snapshot()
		want := pipelineTestBase.Add(7 * time.Second)
		if len(nows) != 2 || !nows[0].Equal(want) || !nows[1].Equal(want) {
			t.Errorf("stage times = %v, want both %v", nows, want)
		}
	})

	t.Run("poll error skips landing and schedule", func(t *testing.T) {
		pollErr := errors.New("poll failed")
		stages := &pipelineTestStages{pollErr: pollErr}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.stages = stages
		})
		seg, target := pipelineTestSeedPassedSegment(t, env)
		actor, err := env.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		deps := &pipelineDeps{svc: env.svc, arb: env.svc.failureArbiter(), act: env.svc.failureActionExecutor()}
		st := &tickState{Target: target, Open: []segmentRow{seg}, At: pipelineTestBase}
		err = deps.ExtendTick(context.Background(), actor, st)
		if !errors.Is(err, pollErr) {
			t.Fatalf("ExtendTick error = %v, want poll error", err)
		}
		log, _, _ := stages.snapshot()
		if !reflect.DeepEqual(log, []string{"poll"}) {
			t.Errorf("stage calls = %v, want only poll", log)
		}
		if updates := env.gh.updateSnapshot(); len(updates) != 0 {
			t.Errorf("UpdateRef calls = %+v, want none", updates)
		}
	})

	t.Run("landing and schedule errors are joined", func(t *testing.T) {
		scheduleErr := errors.New("schedule failed")
		stages := &pipelineTestStages{scheduleErr: scheduleErr}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.stages = stages
		})
		seg, target := pipelineTestSeedPassedSegment(t, env)
		env.gh.setUpdateErr(&github.Error{Kind: github.BranchProtected, Status: 403, Message: "protected", MayHaveSucceeded: false})
		actor, err := env.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		deps := &pipelineDeps{svc: env.svc, arb: env.svc.failureArbiter(), act: env.svc.failureActionExecutor()}
		st := &tickState{Target: target, Open: []segmentRow{seg}, At: pipelineTestBase}
		err = deps.ExtendTick(context.Background(), actor, st)
		if err == nil {
			t.Fatal("ExtendTick error = nil, want joined errors")
		}
		if !errors.Is(err, scheduleErr) {
			t.Errorf("ExtendTick error = %v, want schedule error joined", err)
		}
		if !strings.Contains(err.Error(), "protected") {
			t.Errorf("ExtendTick error = %v, want branch protection error present", err)
		}
		log, _, _ := stages.snapshot()
		if !reflect.DeepEqual(log, []string{"poll", "schedule"}) {
			t.Errorf("stage calls = %v, want poll, schedule", log)
		}
		if updates := env.gh.updateSnapshot(); len(updates) != 1 {
			t.Errorf("UpdateRef calls = %+v, want one attempt", updates)
		}
	})

	t.Run("schedule error alone is returned", func(t *testing.T) {
		scheduleErr := errors.New("schedule only")
		stages := &pipelineTestStages{scheduleErr: scheduleErr}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.stages = stages
		})
		env.seedTarget("main", nil)
		actor, err := env.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor: %v", err)
		}
		deps := &pipelineDeps{svc: env.svc, arb: env.svc.failureArbiter(), act: env.svc.failureActionExecutor()}
		err = deps.ExtendTick(context.Background(), actor, &tickState{At: pipelineTestBase})
		if !errors.Is(err, scheduleErr) {
			t.Fatalf("ExtendTick error = %v, want schedule error", err)
		}
	})

	t.Run("nil guards", func(t *testing.T) {
		var nilDeps *pipelineDeps
		if err := nilDeps.ExtendTick(context.Background(), nil, nil); err != nil {
			t.Errorf("nil deps ExtendTick = %v, want nil", err)
		}
		if err := (&pipelineDeps{}).ExtendTick(context.Background(), &targetActor{}, &tickState{}); err != nil {
			t.Errorf("empty deps ExtendTick = %v, want nil", err)
		}
	})
}

func (env *pipelineTestEnv) loadSegmentState(id int64) string {
	env.t.Helper()
	seg, found, err := env.svc.store.segmentByID(env.db, env.repo, id)
	if err != nil || !found {
		env.t.Fatalf("loading segment %d: found=%v err=%v", id, found, err)
	}
	return seg.State
}

func TestTickExtensionRegistrationAndWiring(t *testing.T) {
	t.Run("registration touches only owned hooks and is idempotent", func(t *testing.T) {
		saved := runtimeSeams
		t.Cleanup(func() { runtimeSeams = saved })
		runtimeSeams = runtimeHooks{}
		registerTickPipelineSeams()
		registerTickPipelineSeams()
		if runtimeSeams.newTickExtension == nil || runtimeSeams.newCapacityPoller == nil || runtimeSeams.bootstrapRuntime == nil {
			t.Fatal("registerTickPipelineSeams did not install all owned hooks")
		}
		if runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil ||
			runtimeSeams.registerCheckActions != nil || runtimeSeams.newCleanupLoop != nil ||
			runtimeSeams.newRunFollower != nil || runtimeSeams.newStatusSource != nil ||
			runtimeSeams.newPostCommitHooks != nil || runtimeSeams.stages != nil ||
			runtimeSeams.runTick != nil || runtimeSeams.tryTick != nil {
			t.Error("registerTickPipelineSeams populated non-owned hooks")
		}
		if newPipelineDeps(nil, nil, nil) != nil {
			t.Error("newPipelineDeps(nil) = non-nil, want nil")
		}
		arb := newArbiter(nil, nil)
		if newCapacityPoller(nil, arb) != nil || newCapacityPoller(&Service{}, nil) != nil {
			t.Error("newCapacityPoller with nil service or arbiter = non-nil, want nil")
		}
		if newCapacityPollerSeam(nil, nil) != nil {
			t.Error("newCapacityPollerSeam(nil) = non-nil, want nil")
		}
		bootstrapRuntimeService(nil, context.Background())
		var nilSvc *Service
		nilSvc.bootstrapRuntime(context.Background())
	})

	t.Run("wireRuntime constructs extension and poller in order", func(t *testing.T) {
		cleanup := &pipelineTestBackground{name: "cleanup"}
		follower := &pipelineTestBackground{name: "follower"}
		pipelineTestUseSeams(t, func(seams *runtimeHooks) {
			seams.newCleanupLoop = func(*Service) backgroundService { return cleanup }
			seams.newRunFollower = func(*Service) backgroundService { return follower }
		})
		max := 2
		cfg := DefaultConfig()
		cfg.DefaultTarget = "main"
		cfg.AllowedTargets = []string{"main"}
		cfg.SelfHostedLabels = []string{"linux", "gpu"}
		cfg.MaxConcurrentJobs = &max
		svc, err := New(Options{
			Project: external.Project{ID: 7, Name: "acme/app", Target: "main"},
			Config:  cfg,
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Clock:   newPipelineTestClock(pipelineTestBase),
		})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		t.Cleanup(svc.workCancel)
		deps, ok := svc.tickExtension.(*pipelineDeps)
		if !ok || deps == nil {
			t.Fatalf("tickExtension = %T, want *pipelineDeps", svc.tickExtension)
		}
		if deps.svc != svc || deps.arb != svc.arb || deps.act != svc.act {
			t.Errorf("pipelineDeps = %+v, want svc/arb/act wired", deps)
		}
		if deps.failureTimeout != cfg.FailureTimeout {
			t.Errorf("pipelineDeps failureTimeout = %s, want %s", deps.failureTimeout, cfg.FailureTimeout)
		}
		if deps.submitWindowTimeout != cfg.SubmitWindowTimeout {
			t.Errorf("pipelineDeps submitWindowTimeout = %s, want %s", deps.submitWindowTimeout, cfg.SubmitWindowTimeout)
		}
		if len(svc.extensions) != 4 {
			t.Fatalf("extensions = %d, want 4", len(svc.extensions))
		}
		if svc.extensions[0] != backgroundService(cleanup) || svc.extensions[1] != backgroundService(svc.act) ||
			svc.extensions[2] != backgroundService(pipelineTestFindPoller(svc)) || svc.extensions[3] != backgroundService(follower) {
			t.Errorf("extensions order = %#v, want cleanup, action, capacity, follower", svc.extensions)
		}
		poller := pipelineTestFindPoller(svc)
		if poller == nil {
			t.Fatal("capacity poller missing from extensions")
		}
		if poller.interval != cfg.PollInterval || poller.arb != svc.arb || poller.clk != svc.clock {
			t.Errorf("poller wiring = %+v, want configured interval/arb/clock", poller)
		}
		poller.mu.Lock()
		started := poller.started
		poller.mu.Unlock()
		if started {
			t.Error("poller started during New")
		}
		if act, ok := svc.act.(*actionExecutor); ok {
			act.mu.Lock()
			workerStarted := act.workerStarted
			act.mu.Unlock()
			if workerStarted {
				t.Error("action worker started during New")
			}
		}
	})

	t.Run("default configuration includes poller without startup I/O", func(t *testing.T) {
		env := newPipelineTestEnv(t, nil, nil)
		poller := pipelineTestFindPoller(env.svc)
		if poller == nil {
			t.Fatal("default config poller = nil, want present")
		}
		if count := pipelineTestCountPollers(env.svc); count != 1 {
			t.Errorf("default config poller count = %d, want 1", count)
		}
		if poller.interval != defaultPollInterval || poller.arb != env.svc.arb || poller.clk != env.svc.clock {
			t.Errorf("default poller wiring = %+v, want default interval/arb/clock", poller)
		}
		if calls := env.gh.runnersCalls(); len(calls) != 0 {
			t.Errorf("Runners calls during New = %v, want none", calls)
		}
		if calls := env.gh.snapshotInProgress(); calls != 0 {
			t.Errorf("InProgressJobs calls during New = %d, want 0", calls)
		}
	})
}

func TestCapacityPollerDisabledConfiguration(t *testing.T) {
	max := 1
	maxTwo := 2
	cases := []struct {
		name       string
		labels     []string
		max        *int
		wantPoller bool
	}{
		{name: "default config", wantPoller: true},
		{name: "labels config", labels: []string{"linux"}, wantPoller: true},
		{name: "max concurrent config", max: &max, wantPoller: true},
		{name: "both config", labels: []string{"linux"}, max: &maxTwo, wantPoller: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.DefaultTarget = "main"
			cfg.AllowedTargets = []string{"main"}
			cfg.SelfHostedLabels = tc.labels
			cfg.MaxConcurrentJobs = tc.max
			cfg.PollInterval = 30 * time.Second
			clk := newPipelineTestClock(pipelineTestBase)
			pipelineTestUseSeams(t, nil)
			svc, err := New(Options{
				Project: external.Project{ID: 7, Name: "acme/app", Target: "main"},
				Config:  cfg,
				Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
				Clock:   clk,
			})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			t.Cleanup(svc.workCancel)
			got := pipelineTestFindPoller(svc)
			if (got != nil) != tc.wantPoller {
				t.Fatalf("poller = %v, want present=%v", got, tc.wantPoller)
			}
			if got != nil {
				if got.interval != cfg.PollInterval || got.clk != clk || got.arb != svc.arb {
					t.Errorf("poller config = %+v, want interval %s and wired clock/arb", got, cfg.PollInterval)
				}
			}
		})
	}

	t.Run("nil service guards", func(t *testing.T) {
		arb := newArbiter(nil, &max)
		if newCapacityPoller(nil, arb) != nil {
			t.Error("newCapacityPoller(nil service) = non-nil")
		}
		if newCapacityPoller(&Service{cfg: Config{MaxConcurrentJobs: &max}}, nil) != nil {
			t.Error("newCapacityPoller(nil arbiter) = non-nil")
		}
		p := newCapacityPoller(&Service{cfg: Config{MaxConcurrentJobs: &max}}, arb)
		if p == nil || p.interval != defaultPollInterval || p.clk == nil {
			t.Errorf("manual poller = %+v, want default interval and real clock", p)
		}
		if defaultPoller := newCapacityPoller(&Service{}, arb); defaultPoller == nil ||
			defaultPoller.interval != defaultPollInterval || defaultPoller.clk == nil {
			t.Errorf("default-config poller = %+v, want present with default interval and real clock", defaultPoller)
		}
		var nilPoller *capacityPoller
		if err := nilPoller.Start(context.Background()); err != nil {
			t.Errorf("nil Start = %v, want nil", err)
		}
		if err := nilPoller.Stop(context.Background()); err != nil {
			t.Errorf("nil Stop = %v, want nil", err)
		}
		if err := nilPoller.WaitIdle(context.Background()); err != nil {
			t.Errorf("nil WaitIdle = %v, want nil", err)
		}
		unconfigured := &capacityPoller{}
		if err := unconfigured.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Errorf("unconfigured Start = %v, want not configured error", err)
		}
	})
}

func TestCapacityPollerRefreshUpdateAndStop(t *testing.T) {
	max := 2
	pollInterval := 2 * time.Minute
	env := newPipelineTestEnv(t, func(cfg *Config) {
		cfg.MaxConcurrentJobs = &max
		cfg.SelfHostedLabels = []string{"linux"}
		cfg.PollInterval = pollInterval
	}, nil)
	env.gh.setRunners(github.RunnerStatus{
		Total:   3,
		ByLabel: map[string]github.LabelCount{"linux": {Online: 3, Busy: 1}},
	})
	env.gh.setInProgress(1)
	poller := pipelineTestFindPoller(env.svc)
	if poller == nil {
		t.Fatal("capacity poller missing from extensions")
	}
	if err := poller.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	durations := env.clk.waitAfter(t, 1)
	if durations[0] != pollInterval {
		t.Errorf("poller interval = %s, want %s", durations[0], pollInterval)
	}
	if err := poller.Start(context.Background()); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if got := env.clk.afterSnapshot(); len(got) != 1 {
		t.Errorf("clock.After calls after duplicate Start = %d, want 1", len(got))
	}
	env.clk.Advance(pollInterval)
	pipelineTestWait(t, "poll refresh", func() bool {
		return env.gh.snapshotInProgress() >= 1
	})
	if err := poller.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	env.clk.waitAfter(t, 2)
	view := env.svc.failureArbiter().ResourceView()
	hosted := view[arbiterHostedPool]
	if hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != max ||
		hosted.InProgress == nil || *hosted.InProgress != 1 ||
		hosted.Pending != 0 || hosted.Available == nil || *hosted.Available != 1 {
		t.Errorf("hosted view = %+v, want max=2 in_progress=1 pending=0 available=1", hosted)
	}
	linux := view["linux"]
	if linux.Online != 3 || linux.Busy != 1 || linux.Pending != 0 || linux.Available == nil || *linux.Available != 2 {
		t.Errorf("linux view = %+v, want online=3 busy=1 pending=0 available=2", linux)
	}
	if calls := env.gh.runnersCalls(); len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"linux"}) {
		t.Errorf("Runners calls = %v, want one [linux]", calls)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
	defer cancel()
	if err := poller.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := poller.Stop(ctx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if err := poller.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle after Stop: %v", err)
	}
	poller.mu.Lock()
	started := poller.started
	done := poller.done
	cancelFn := poller.cancel
	poller.mu.Unlock()
	if started || done != nil || cancelFn != nil {
		t.Errorf("poller state after Stop = started:%v done:%v cancel:%v, want cleared", started, done, cancelFn)
	}

	t.Run("refresh error keeps previous snapshot and recovers", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
			cfg.PollInterval = time.Minute
		}, nil)
		env.gh.setRunners(github.RunnerStatus{
			Total:   2,
			ByLabel: map[string]github.LabelCount{"linux": {Online: 2, Busy: 1}},
		})
		env.gh.setInProgress(1)
		poller := pipelineTestFindPoller(env.svc)
		if poller == nil {
			t.Fatal("capacity poller missing")
		}
		if err := poller.refreshOnce(context.Background()); err != nil {
			t.Fatalf("initial refreshOnce: %v", err)
		}
		if view := env.svc.failureArbiter().ResourceView()["linux"]; view.Online != 2 || view.Busy != 1 {
			t.Errorf("initial linux view = %+v, want online=2 busy=1", view)
		}
		env.gh.setRunnerErr(errors.New("runner api down"))
		if err := poller.refreshOnce(context.Background()); err == nil {
			t.Fatal("refreshOnce with error = nil, want error")
		}
		view := env.svc.failureArbiter().ResourceView()
		if linux := view["linux"]; linux.Online != 2 || linux.Busy != 1 {
			t.Errorf("linux view after error = %+v, want previous online=2 busy=1", linux)
		}
		if hosted := view[arbiterHostedPool]; hosted.InProgress == nil || *hosted.InProgress != 1 {
			t.Errorf("hosted view after error = %+v, want previous in_progress=1", hosted)
		}
		if !strings.Contains(env.logs.String(), "train capacity snapshot failed") {
			t.Errorf("logs = %q, want capacity snapshot failure warning", env.logs.String())
		}
		env.gh.setRunnerErr(nil)
		env.gh.setRunners(github.RunnerStatus{
			Total:   4,
			ByLabel: map[string]github.LabelCount{"linux": {Online: 4, Busy: 0}},
		})
		env.gh.setInProgress(2)
		if err := poller.refreshOnce(context.Background()); err != nil {
			t.Fatalf("recovered refreshOnce: %v", err)
		}
		view = env.svc.failureArbiter().ResourceView()
		if linux := view["linux"]; linux.Online != 4 || linux.Busy != 0 || linux.Available == nil || *linux.Available != 4 {
			t.Errorf("recovered linux view = %+v, want online=4 available=4", linux)
		}
		if hosted := view[arbiterHostedPool]; hosted.InProgress == nil || *hosted.InProgress != 2 || hosted.Available == nil || *hosted.Available != -1 {
			t.Errorf("recovered hosted view = %+v, want in_progress=2 available=-1", hosted)
		}
	})

	t.Run("canceled context stops loop", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.PollInterval = time.Hour
		}, nil)
		poller := pipelineTestFindPoller(env.svc)
		if poller == nil {
			t.Fatal("capacity poller missing")
		}
		ctx, cancel := context.WithCancel(context.Background())
		if err := poller.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		env.clk.waitAfter(t, 1)
		cancel()
		pipelineTestWait(t, "poller loop exit", func() bool {
			poller.mu.Lock()
			done := poller.done
			poller.mu.Unlock()
			if done == nil {
				return false
			}
			select {
			case <-done:
				return true
			default:
				return false
			}
		})
		stopCtx, stopCancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
		defer stopCancel()
		if err := poller.Stop(stopCtx); err != nil {
			t.Fatalf("Stop after cancel: %v", err)
		}
	})
}

func TestCapacityPollerWaitIdleAndHandBackExpired(t *testing.T) {
	t.Run("wait idle blocks on refresh and queue then releases", func(t *testing.T) {
		max := 1
		gh := newPipelineTestGitHub()
		start := make(chan struct{}, 1)
		release := make(chan struct{})
		gh.setInProgressBlock(start, release)
		gh.setInProgress(1)
		svc := &Service{
			cfg:          Config{DefaultTarget: "main", PollInterval: time.Minute, MaxConcurrentJobs: &max},
			githubClient: gh,
			logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		arb := &pipelineTestArbiter{}
		poller := &capacityPoller{
			svc:      svc,
			arb:      arb,
			clk:      newPipelineTestClock(pipelineTestBase),
			interval: time.Minute,
		}
		releaseOnce := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		refreshErr := make(chan error, 1)
		go func() { refreshErr <- poller.refreshOnce(context.Background()) }()
		select {
		case <-start:
		case <-time.After(pipelineTestTimeout):
			t.Fatal("refresh did not reach InProgressJobs")
		}
		shortCtx, shortCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		if err := poller.WaitIdle(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
			shortCancel()
			t.Fatalf("WaitIdle during refresh = %v, want deadline exceeded", err)
		}
		shortCancel()
		releaseOnce()
		if err := <-refreshErr; err != nil {
			t.Fatalf("refreshOnce: %v", err)
		}
		if err := poller.WaitIdle(context.Background()); err != nil {
			t.Fatalf("WaitIdle after refresh: %v", err)
		}
		if calls, updates := arb.updateSnapshot(); calls != 1 || len(updates) != 1 || updates[0].HostedInProgress != 1 {
			t.Errorf("snapshot updates = %d/%+v, want one with in_progress=1", calls, updates)
		}

		arb.setQueued(1)
		queueCtx, queueCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		if err := poller.WaitIdle(queueCtx); !errors.Is(err, context.DeadlineExceeded) {
			queueCancel()
			t.Fatalf("WaitIdle with queued work = %v, want deadline exceeded", err)
		}
		queueCancel()
		go func() {
			time.Sleep(5 * time.Millisecond)
			arb.setQueued(0)
		}()
		waitCtx, waitCancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
		defer waitCancel()
		if err := poller.WaitIdle(waitCtx); err != nil {
			t.Fatalf("WaitIdle after queue drain: %v", err)
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := poller.WaitIdle(canceled); !errors.Is(err, context.Canceled) {
			t.Errorf("WaitIdle canceled = %v, want context.Canceled", err)
		}
	})

	t.Run("hand back expired sorts targets and ignores stopping errors", func(t *testing.T) {
		var mu sync.Mutex
		var handed []string
		tryErr := map[string]error{}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.tryTick = func(a *targetActor, ctx context.Context) (bool, error) {
				mu.Lock()
				handed = append(handed, a.target)
				err := tryErr[a.target]
				mu.Unlock()
				return true, err
			}
		})
		poller := &capacityPoller{
			svc:      env.svc,
			arb:      &pipelineTestArbiter{},
			clk:      env.clk,
			interval: time.Minute,
		}
		expired := []segmentCandidate{
			{Target: "b", SegmentID: 2},
			{Target: "a", SegmentID: 1},
			{Target: "a", SegmentID: 3},
			{Target: "", SegmentID: 4},
		}
		if err := poller.handBackExpired(context.Background(), expired); err != nil {
			t.Fatalf("handBackExpired: %v", err)
		}
		if !reflect.DeepEqual(handed, []string{"a", "b"}) {
			t.Errorf("handed targets = %v, want [a b]", handed)
		}
		actors := env.svc.trackedActorsSnapshot()
		if len(actors) != 2 || actors[0].target != "a" || actors[1].target != "b" {
			t.Errorf("actors = %#v, want a and b", actors)
		}

		handed = nil
		tryErr["a"] = errServiceStopping
		if err := poller.handBackExpired(context.Background(), expired); err != nil {
			t.Errorf("handBackExpired with stopping target = %v, want nil", err)
		}
		tryErr["a"] = errors.New("tick failed")
		if err := poller.handBackExpired(context.Background(), expired); err == nil || !strings.Contains(err.Error(), "tick failed") {
			t.Errorf("handBackExpired error = %v, want tick failure", err)
		}
		if !strings.Contains(env.logs.String(), "train expired segment reconcile failed") {
			t.Errorf("logs = %q, want reconcile warning", env.logs.String())
		}
		if err := poller.handBackExpired(context.Background(), nil); err != nil {
			t.Errorf("empty expired = %v, want nil", err)
		}
	})
}

func TestCapacityPollerDefaultConfigHandsBackExpired(t *testing.T) {
	t.Run("default config polls hosted jobs and hands back expired", func(t *testing.T) {
		var mu sync.Mutex
		var handed []string
		arb := &pipelineTestArbiter{
			expired: []segmentCandidate{{Target: "main", SegmentID: 9}},
		}
		env := newPipelineTestEnv(t, nil, func(seams *runtimeHooks) {
			seams.newArbiter = func(*Service) failureArbiterRuntime { return arb }
			seams.tryTick = func(a *targetActor, ctx context.Context) (bool, error) {
				mu.Lock()
				handed = append(handed, a.target)
				mu.Unlock()
				return true, nil
			}
		})
		if len(env.svc.cfg.SelfHostedLabels) != 0 || env.svc.cfg.MaxConcurrentJobs != nil {
			t.Fatalf("default config has labels=%v max=%v, want neither", env.svc.cfg.SelfHostedLabels, env.svc.cfg.MaxConcurrentJobs)
		}
		env.gh.setInProgress(3)
		poller := pipelineTestFindPoller(env.svc)
		if poller == nil {
			t.Fatal("default config poller missing from extensions")
		}
		interval := poller.interval
		if err := poller.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		env.clk.waitAfter(t, 1)
		env.clk.Advance(interval)
		pipelineTestWait(t, "hosted in-progress poll", func() bool {
			return env.gh.snapshotInProgress() >= 1
		})
		pipelineTestWait(t, "expired handback tick", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(handed) > 0
		})
		if err := poller.WaitIdle(context.Background()); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		if calls := env.gh.snapshotInProgress(); calls != 1 {
			t.Errorf("InProgressJobs calls = %d, want 1", calls)
		}
		if calls := env.gh.runnersCalls(); len(calls) != 0 {
			t.Errorf("Runners calls = %v, want none", calls)
		}
		updates, snapshots := arb.updateSnapshot()
		wantNow := pipelineTestBase.Add(interval)
		if updates != 1 || len(snapshots) != 1 || snapshots[0].HostedInProgress != 3 ||
			snapshots[0].MaxConcurrentJobs != nil || len(snapshots[0].SelfHosted) != 0 ||
			!snapshots[0].ObservedAt.Equal(wantNow) {
			t.Errorf("snapshot updates = %d/%+v, want one hosted in_progress=3 at %v", updates, snapshots, wantNow)
		}
		expireCalls, expireNow, expireInterval := arb.expireSnapshot()
		if expireCalls != 1 || !expireNow.Equal(wantNow) || expireInterval != interval {
			t.Errorf("ExpirePending calls = %d at %v interval %s, want 1 at %v interval %s",
				expireCalls, expireNow, expireInterval, wantNow, interval)
		}
		mu.Lock()
		gotHanded := append([]string(nil), handed...)
		mu.Unlock()
		if !reflect.DeepEqual(gotHanded, []string{"main"}) {
			t.Errorf("handed targets = %v, want [main]", gotHanded)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
		defer cancel()
		if err := poller.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})

	t.Run("default config service still constructs poller", func(t *testing.T) {
		max := 1
		arb := newArbiter(nil, &max)
		if newCapacityPoller(nil, arb) != nil {
			t.Error("newCapacityPoller(nil service) = non-nil")
		}
		if newCapacityPoller(&Service{}, nil) != nil {
			t.Error("newCapacityPoller(nil arbiter) = non-nil")
		}
		p := newCapacityPoller(&Service{}, arb)
		if p == nil {
			t.Fatal("newCapacityPoller(default config service) = nil, want present")
		}
		if p.svc == nil || p.arb != failureArbiterRuntime(arb) || p.interval != defaultPollInterval || p.clk == nil {
			t.Errorf("default-config poller = %+v, want service/arbiter/default interval/real clock", p)
		}
	})
}

func TestReservationSeedsProjectScopeAndFilters(t *testing.T) {
	max := 2
	env := newPipelineTestEnv(t, func(cfg *Config) {
		cfg.MaxConcurrentJobs = &max
		cfg.SelfHostedLabels = []string{"linux"}
	}, nil)
	env.seedTarget("main", nil)
	env.seedTarget("invalid", func(row *targetRow) {
		row.InvalidAt = pipelineTestTimePtr(pipelineTestBase)
	})
	env.seedTarget("idle", nil)

	foreignTarget := targetRow{
		Repo: "project:999", Target: "main", TargetHead: "h-0", NextBase: "h-0",
		LastLandedHead: "h-0", Updated: pipelineTestBase,
	}
	if err := env.svc.store.createTarget(env.db, foreignTarget); err != nil {
		t.Fatalf("creating foreign target: %v", err)
	}

	s1 := env.seedSegment(env.repo, "main", "train/main/1", "h-0", "h-1", "checking", nil)
	env.seedRun(env.repo, s1.ID, 100, "")
	env.seedRun(env.repo, s1.ID, 902, `{"hosted":1,"linux":1}`)
	env.seedRun(env.repo, s1.ID, 0, "")
	s2 := env.seedSegment(env.repo, "main", "train/main/2", "h-1", "h-2", "checking", nil)
	env.seedSegment(env.repo, "main", "train/main/passed", "h-2", "h-3", "passed", nil)
	env.seedSegment(env.repo, "main", "train/main/accepted", "h-3", "h-4", "accepted", nil)
	ended := pipelineTestBase
	env.seedSegment(env.repo, "main", "train/main/ended", "h-4", "h-5", "checking", func(row *segmentRow) {
		row.Ended = &ended
	})
	invalidSeg := env.seedSegment(env.repo, "invalid", "train/invalid/1", "i-0", "i-1", "checking", func(row *segmentRow) {
		row.Ended = nil
	})
	_ = invalidSeg
	foreignSeg := env.seedSegment("project:999", "main", "train/foreign/1", "f-0", "f-1", "checking", nil)
	env.seedRun("project:999", foreignSeg.ID, 777, `{"hosted":9,"linux":9}`)
	env.gh.setJobs(902,
		github.Job{ID: 1, RunID: 902, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}},
		github.Job{ID: 2, RunID: 902, Name: "native", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
	)
	now := pipelineTestBase.Add(time.Minute)
	seeds, err := env.svc.reservationSeeds(context.Background(), now)
	if err != nil {
		t.Fatalf("reservationSeeds: %v", err)
	}
	wantJobs := []github.Job{
		{ID: 1, RunID: 902, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}},
		{ID: 2, RunID: 902, Name: "native", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
	}
	want := []reservationSeed{
		{Target: "main", SegmentID: int(s1.ID), Pool: "hosted", Demand: 1, State: arbiterPendingState, RunID: 902, CreatedAt: now.UTC(), Jobs: wantJobs},
		{Target: "main", SegmentID: int(s1.ID), Pool: "linux", Demand: 1, State: arbiterPendingState, RunID: 902, CreatedAt: now.UTC(), Jobs: wantJobs},
		{Target: "main", SegmentID: int(s2.ID), Pool: "hosted", Demand: 1, State: arbiterPendingState, RunID: 0, CreatedAt: now.UTC()},
		{Target: "main", SegmentID: int(s2.ID), Pool: "linux", Demand: 1, State: arbiterPendingState, RunID: 0, CreatedAt: now.UTC()},
	}
	if !reflect.DeepEqual(seeds, want) {
		t.Errorf("reservationSeeds = %+v, want %+v", seeds, want)
	}
	if calls := env.gh.runJobsSnapshot(); !reflect.DeepEqual(calls, []int64{902}) {
		t.Errorf("RunJobs calls = %v, want [902]", calls)
	}
	for _, seed := range seeds {
		if seed.Target == "invalid" || seed.Target == "idle" {
			t.Errorf("unexpected seed for target %q", seed.Target)
		}
	}

	t.Run("run jobs error still yields seeds", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
		}, nil)
		env.seedTarget("main", nil)
		seg := env.seedSegment(env.repo, "main", "train/main/1", "h-0", "h-1", "checking", nil)
		env.seedRun(env.repo, seg.ID, 500, `{"hosted":1}`)
		env.gh.setRunJobsErr(errors.New("jobs unavailable"))
		seeds, err := env.svc.reservationSeeds(context.Background(), pipelineTestBase)
		if err != nil {
			t.Fatalf("reservationSeeds: %v", err)
		}
		if len(seeds) != 1 || seeds[0].RunID != 500 || seeds[0].Jobs != nil {
			t.Errorf("seeds = %+v, want one seed with run 500 and nil jobs", seeds)
		}
		if !strings.Contains(env.logs.String(), "train startup job snapshot failed") {
			t.Errorf("logs = %q, want startup job snapshot warning", env.logs.String())
		}
	})

	t.Run("nil and empty guards", func(t *testing.T) {
		var nilSvc *Service
		seeds, err := nilSvc.reservationSeeds(context.Background(), pipelineTestBase)
		if err != nil || seeds == nil || len(seeds) != 0 {
			t.Errorf("nil service seeds = %#v, %v, want empty non-nil", seeds, err)
		}
		empty := &Service{}
		seeds, err = empty.reservationSeeds(context.Background(), pipelineTestBase)
		if err != nil || seeds == nil || len(seeds) != 0 {
			t.Errorf("empty service seeds = %#v, %v, want empty non-nil", seeds, err)
		}
	})
}

func TestEstimateCapacityPoolsMath(t *testing.T) {
	max := 3
	if got := estimateCapacityPools(nil); len(got) != 0 {
		t.Errorf("nil service pools = %v, want empty", got)
	}
	if got := estimateCapacityPools(&Service{}); len(got) != 0 {
		t.Errorf("default pools = %v, want empty", got)
	}
	if got := estimateCapacityPools(&Service{cfg: Config{MaxConcurrentJobs: &max}}); !reflect.DeepEqual(got, map[string]int{arbiterHostedPool: 1}) {
		t.Errorf("hosted pools = %v, want hosted 1", got)
	}
	if got := estimateCapacityPools(&Service{cfg: Config{SelfHostedLabels: []string{"linux", "", "gpu", "linux"}}}); !reflect.DeepEqual(got, map[string]int{"linux": 1, "gpu": 1}) {
		t.Errorf("label pools = %v, want linux 1 gpu 1", got)
	}
	if got := estimateCapacityPools(&Service{cfg: Config{
		MaxConcurrentJobs: &max,
		SelfHostedLabels:  []string{"linux", "gpu", ""},
	}}); !reflect.DeepEqual(got, map[string]int{arbiterHostedPool: 1, "linux": 1, "gpu": 1}) {
		t.Errorf("combined pools = %v, want hosted/linux/gpu", got)
	}
}

func TestBootstrapRuntimeRebuildReconcileAndIdempotence(t *testing.T) {
	max := 2
	env := newPipelineTestEnv(t, func(cfg *Config) {
		cfg.MaxConcurrentJobs = &max
		cfg.SelfHostedLabels = []string{"linux"}
		cfg.PollInterval = time.Minute
	}, nil)
	env.gh.setRunners(github.RunnerStatus{
		Total:   2,
		ByLabel: map[string]github.LabelCount{"linux": {Online: 2, Busy: 1}},
	})
	env.gh.setInProgress(1)
	env.gh.setBranch("train/main/old", "old-head")
	env.gh.setJobs(902,
		github.Job{ID: 1, RunID: 902, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}},
		github.Job{ID: 2, RunID: 902, Name: "native", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
	)
	env.seedTarget("main", nil)
	seg := env.seedSegment(env.repo, "main", "train/main/1", "h-0", "h-1", "checking", nil)
	env.seedRun(env.repo, seg.ID, 902, `{"hosted":1,"linux":1}`)
	intentRaw, err := json.Marshal(actionIntent{Kind: actionKindDeleteBranch, Target: "main", Branch: "train/main/old"})
	if err != nil {
		t.Fatalf("encoding intent: %v", err)
	}
	actionID, err := env.svc.store.insertAction(env.db, actionRow{
		Repo: env.repo, Target: "main", Kind: actionKindDeleteBranch, Intent: string(intentRaw),
		Status: string(actionPending), Created: pipelineTestBase,
	})
	if err != nil {
		t.Fatalf("inserting action: %v", err)
	}

	env.svc.bootstrapRuntime(context.Background())
	assertBootstrapped := func(label string, wantRunners, wantInProgress, wantRunJobs, wantDelete int) {
		t.Helper()
		if got := len(env.gh.runnersCalls()); got != wantRunners {
			t.Errorf("%s Runners calls = %d, want %d", label, got, wantRunners)
		}
		if got := env.gh.snapshotInProgress(); got != wantInProgress {
			t.Errorf("%s InProgressJobs calls = %d, want %d", label, got, wantInProgress)
		}
		if calls := env.gh.runJobsSnapshot(); len(calls) != wantRunJobs {
			t.Errorf("%s RunJobs calls = %v, want %d", label, calls, wantRunJobs)
		}
		if deletes := env.gh.deleteSnapshot(); len(deletes) != wantDelete {
			t.Errorf("%s DeleteBranch calls = %v, want %d", label, deletes, wantDelete)
		}
		arb, ok := env.svc.failureArbiter().(*arbiter)
		if !ok || arb == nil {
			t.Fatalf("%s arbiter = %T, want *arbiter", label, env.svc.failureArbiter())
		}
		arb.mu.Lock()
		reservationCount := len(arb.reservations)
		states := make(map[arbiterReservationKey]string)
		runIDs := make(map[arbiterReservationKey]int64)
		for key, reservation := range arb.reservations {
			states[key] = reservation.State
			runIDs[key] = reservation.RunID
		}
		arb.mu.Unlock()
		if reservationCount != 2 {
			t.Errorf("%s reservations = %d, want 2", label, reservationCount)
		}
		for _, pool := range []string{arbiterHostedPool, "linux"} {
			key := arbiterReservationKey{Target: "main", SegmentID: int(seg.ID), Pool: pool}
			if states[key] != arbiterVisibleState || runIDs[key] != 902 {
				t.Errorf("%s reservation %+v state=%q run=%d, want visible/902", label, key, states[key], runIDs[key])
			}
		}
		view := arb.ResourceView()
		hosted := view[arbiterHostedPool]
		if hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != max ||
			hosted.InProgress == nil || *hosted.InProgress != 1 ||
			hosted.Pending != 0 || hosted.Available == nil || *hosted.Available != 1 {
			t.Errorf("%s hosted view = %+v, want max=2 in_progress=1 pending=0 available=1", label, hosted)
		}
		linux := view["linux"]
		if linux.Online != 2 || linux.Busy != 1 || linux.Pending != 0 || linux.Available == nil || *linux.Available != 1 {
			t.Errorf("%s linux view = %+v, want online=2 busy=1 pending=0 available=1", label, linux)
		}
	}
	assertBootstrapped("first", 1, 1, 1, 1)
	var row actionRow
	if err := env.db.Table("train_actions").Where("id = ? AND repo = ?", actionID, env.repo).Take(&row).Error; err != nil {
		t.Fatalf("loading action: %v", err)
	}
	if row.Status != string(actionDone) {
		t.Errorf("action status = %q, want done", row.Status)
	}
	if actors := env.svc.trackedActorsSnapshot(); len(actors) != 0 {
		t.Errorf("bootstrap created actors = %d, want 0", len(actors))
	}
	if count := pipelineTestCountPollers(env.svc); count != 1 {
		t.Errorf("poller count after bootstrap = %d, want 1", count)
	}

	env.svc.bootstrapRuntime(context.Background())
	assertBootstrapped("second", 2, 2, 2, 1)
	if count := pipelineTestCountPollers(env.svc); count != 1 {
		t.Errorf("poller count after second bootstrap = %d, want 1", count)
	}
}

func TestBootstrapRuntimeErrorPathsAndStartLifecycle(t *testing.T) {
	t.Run("snapshot failure keeps fallback snapshot and rebuilds seeds", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
		}, nil)
		env.gh.setRunnerErr(errors.New("runners down"))
		env.seedTarget("main", nil)
		seg := env.seedSegment(env.repo, "main", "train/main/1", "h-0", "h-1", "checking", nil)
		env.seedRun(env.repo, seg.ID, 0, `{"hosted":1,"linux":1}`)
		env.svc.bootstrapRuntime(context.Background())
		arb, ok := env.svc.failureArbiter().(*arbiter)
		if !ok || arb == nil {
			t.Fatalf("arbiter = %T, want *arbiter", env.svc.failureArbiter())
		}
		if !arb.TracksSegment("main", int(seg.ID)) {
			t.Error("arbiter did not rebuild segment reservations after snapshot failure")
		}
		view := arb.ResourceView()
		hosted := view[arbiterHostedPool]
		if hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != max ||
			hosted.InProgress == nil || *hosted.InProgress != 0 || hosted.Pending != 1 {
			t.Errorf("fallback hosted view = %+v, want max=1 in_progress=0 pending=1", hosted)
		}
		linux := view["linux"]
		if linux.Online != 0 || linux.Busy != 0 || linux.Pending != 1 {
			t.Errorf("fallback linux view = %+v, want online=0 busy=0 pending=1", linux)
		}
		if !strings.Contains(env.logs.String(), "train startup capacity snapshot failed") {
			t.Errorf("logs = %q, want snapshot failure warning", env.logs.String())
		}
	})

	t.Run("missing github client logs and still rebuilds", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
		}, nil)
		env.svc.githubClient = nil
		env.svc.githubFactory = nil
		env.seedTarget("main", nil)
		seg := env.seedSegment(env.repo, "main", "train/main/1", "h-0", "h-1", "checking", nil)
		env.svc.bootstrapRuntime(context.Background())
		arb, ok := env.svc.failureArbiter().(*arbiter)
		if !ok || arb == nil {
			t.Fatalf("arbiter = %T, want *arbiter", env.svc.failureArbiter())
		}
		if !arb.TracksSegment("main", int(seg.ID)) {
			t.Error("arbiter did not rebuild estimate reservations without GitHub")
		}
		if count := env.gh.snapshotInProgress(); count != 0 {
			t.Errorf("InProgressJobs calls = %d, want 0", count)
		}
		if !strings.Contains(env.logs.String(), "train startup capacity snapshot unavailable") {
			t.Errorf("logs = %q, want unavailable warning", env.logs.String())
		}
	})

	t.Run("action reconcile error is logged", func(t *testing.T) {
		act := &pipelineTestActionRuntime{reconcileErr: errors.New("reconcile failed")}
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
		}, func(seams *runtimeHooks) {
			seams.newActionExecutor = func(*Service) actionRuntime { return act }
		})
		env.svc.bootstrapRuntime(context.Background())
		if got := act.reconcileCount(); got != 1 {
			t.Errorf("ReconcilePending calls = %d, want 1", got)
		}
		if !strings.Contains(env.logs.String(), "train startup action reconciliation failed") {
			t.Errorf("logs = %q, want reconcile warning", env.logs.String())
		}
	})

	t.Run("reservation seed error rebuilds empty seeds", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
		}, nil)
		env.gh.setRunners(github.RunnerStatus{Total: 1, ByLabel: map[string]github.LabelCount{"linux": {Online: 1}}})
		env.gh.setInProgress(0)
		env.seedTarget("main", nil)
		env.seedSegment(env.repo, "main", "train/main/1", "h-0", "h-1", "checking", nil)
		if err := env.db.Exec("DROP TABLE train_targets").Error; err != nil {
			t.Fatalf("dropping targets table: %v", err)
		}
		env.svc.bootstrapRuntime(context.Background())
		if !strings.Contains(env.logs.String(), "train startup reservation rebuild failed") {
			t.Errorf("logs = %q, want reservation rebuild warning", env.logs.String())
		}
		if view := env.svc.failureArbiter().ResourceView(); view[arbiterHostedPool].InProgress == nil || *view[arbiterHostedPool].InProgress != 0 {
			t.Errorf("hosted view = %+v, want fallback in_progress=0", view[arbiterHostedPool])
		}
	})

	t.Run("start lifecycle does not duplicate pollers or actors", func(t *testing.T) {
		max := 1
		env := newPipelineTestEnv(t, func(cfg *Config) {
			cfg.MaxConcurrentJobs = &max
			cfg.SelfHostedLabels = []string{"linux"}
			cfg.PollInterval = 5 * time.Minute
		}, nil)
		env.gh.setBranch("main", "head-0")
		env.gh.setRunners(github.RunnerStatus{Total: 1, ByLabel: map[string]github.LabelCount{"linux": {Online: 1}}})
		env.seedTarget("main", nil)
		startCtx, startCancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
		defer startCancel()
		if err := env.svc.Start(startCtx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		extensions := len(env.svc.extensions)
		// Wait for the ticker and capacity poller timers before snapshotting.
		env.clk.waitAfter(t, 2)
		afterCalls := len(env.clk.afterSnapshot())
		if count := pipelineTestCountPollers(env.svc); count != 1 {
			t.Errorf("poller count after Start = %d, want 1", count)
		}
		actors := env.svc.trackedActorsSnapshot()
		if len(actors) != 1 || actors[0].target != "main" {
			t.Errorf("actors after Start = %#v, want main", actors)
		}
		if err := env.svc.Start(startCtx); err != nil {
			t.Fatalf("second Start: %v", err)
		}
		if len(env.svc.extensions) != extensions || pipelineTestCountPollers(env.svc) != 1 {
			t.Errorf("second Start changed extensions: %d/%d", extensions, pipelineTestCountPollers(env.svc))
		}
		if len(env.clk.afterSnapshot()) != afterCalls {
			t.Errorf("second Start added clock waiters: %d -> %d", afterCalls, len(env.clk.afterSnapshot()))
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), pipelineTestTimeout)
		defer stopCancel()
		if err := env.svc.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if actors := env.svc.trackedActorsSnapshot(); len(actors) != 0 {
			t.Errorf("actors after Stop = %d, want 0", len(actors))
		}
		if poller := pipelineTestFindPoller(env.svc); poller != nil {
			poller.mu.Lock()
			started := poller.started
			poller.mu.Unlock()
			if started {
				t.Error("poller still started after Stop")
			}
		}
		env.svc.mu.Lock()
		started := env.svc.started
		stopping := env.svc.stopping
		env.svc.mu.Unlock()
		if started || stopping {
			t.Errorf("service state after Stop = started:%v stopping:%v, want idle", started, stopping)
		}
	})
}
