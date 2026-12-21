package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const tickTestTimeout = 5 * time.Second

var tickTestBase = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type tickTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTickTestClock() *tickTestClock {
	return &tickTestClock{now: tickTestBase}
}

func (c *tickTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *tickTestClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *tickTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type tickTestSample struct {
	name    string
	labels  map[string]string
	seconds float64
}

type tickTestRecorder struct {
	mu      sync.Mutex
	samples []tickTestSample
}

func (r *tickTestRecorder) RecordHistogram(name string, labels map[string]string, seconds float64) {
	copied := make(map[string]string, len(labels))
	for k, v := range labels {
		copied[k] = v
	}
	r.mu.Lock()
	r.samples = append(r.samples, tickTestSample{name: name, labels: copied, seconds: seconds})
	r.mu.Unlock()
}

func (r *tickTestRecorder) snapshot() []tickTestSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]tickTestSample(nil), r.samples...)
}

type tickTestGitHub struct {
	github.Client

	mu           sync.Mutex
	branches     map[string]string
	errs         map[string]error
	calls        []string
	hook         func(ctx context.Context, branch string) (string, error, bool)
	compareFn    func(ctx context.Context, base, head string) (github.CommitRelation, error)
	compareCalls int
	compareBase  string
	compareHead  string
}

func newTickTestGitHub() *tickTestGitHub {
	return &tickTestGitHub{
		branches: make(map[string]string),
		errs:     make(map[string]error),
	}
}

func (g *tickTestGitHub) setBranch(branch, sha string) {
	g.mu.Lock()
	g.branches[branch] = sha
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *tickTestGitHub) removeBranch(branch string) {
	g.mu.Lock()
	delete(g.branches, branch)
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *tickTestGitHub) setBranchError(branch string, err error) {
	g.mu.Lock()
	g.errs[branch] = err
	g.mu.Unlock()
}

func (g *tickTestGitHub) setBranchHook(hook func(ctx context.Context, branch string) (string, error, bool)) {
	g.mu.Lock()
	g.hook = hook
	g.mu.Unlock()
}

func (g *tickTestGitHub) setCompareFn(fn func(ctx context.Context, base, head string) (github.CommitRelation, error)) {
	g.mu.Lock()
	g.compareFn = fn
	g.mu.Unlock()
}

func (g *tickTestGitHub) branchHeads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

func (g *tickTestGitHub) branchHeadCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func (g *tickTestGitHub) compareCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.compareCalls
}

func (g *tickTestGitHub) BranchHead(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	g.calls = append(g.calls, branch)
	hook := g.hook
	g.mu.Unlock()
	if hook != nil {
		if head, err, handled := hook(ctx, branch); handled {
			return head, err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.errs[branch]; err != nil {
		return "", err
	}
	if sha, ok := g.branches[branch]; ok {
		return sha, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

func (g *tickTestGitHub) CompareCommits(ctx context.Context, base, head string) (github.CommitRelation, error) {
	g.mu.Lock()
	g.compareCalls++
	g.compareBase = base
	g.compareHead = head
	fn := g.compareFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, base, head)
	}
	return github.CommitDiverged, nil
}

type tickTestExternal struct {
	external.Service

	mu       sync.Mutex
	relation external.CommitRelation
	err      error
	fn       func(ctx context.Context, id external.ProjectID, base, head string) (external.CommitRelation, error)
	calls    int
	lastID   external.ProjectID
	lastBase string
	lastHead string
}

func (e *tickTestExternal) LocalCommitRelation(ctx context.Context, id external.ProjectID, base, head string) (external.CommitRelation, error) {
	e.mu.Lock()
	e.calls++
	e.lastID = id
	e.lastBase = base
	e.lastHead = head
	fn := e.fn
	rel := e.relation
	err := e.err
	e.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, base, head)
	}
	if err != nil {
		return "", err
	}
	if rel == "" {
		return external.CommitDiverged, nil
	}
	return rel, nil
}

func (e *tickTestExternal) callSnapshot() (int, external.ProjectID, string, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls, e.lastID, e.lastBase, e.lastHead
}

type tickTestEnv struct {
	t       *testing.T
	svc     *Service
	db      *gorm.DB
	gh      *tickTestGitHub
	ext     *tickTestExternal
	clk     *tickTestClock
	rec     *tickTestRecorder
	repo    string
	project external.Project
}

func newTickTestEnv(t *testing.T) *tickTestEnv {
	t.Helper()
	return newTickTestEnvWithProject(t, newStoreTestDB(t), external.Project{ID: 7, Name: "acme/app", Target: "main"})
}

func newTickTestEnvWithProject(t *testing.T, db *gorm.DB, project external.Project) *tickTestEnv {
	t.Helper()
	savedSeams := runtimeSeams
	runtimeSeams = runtimeTestSkeletonSeams()
	runtimeSeams.runTick = (*targetActor).runActorTick
	runtimeSeams.tryTick = (*targetActor).tryActorTick
	t.Cleanup(func() { runtimeSeams = savedSeams })
	clk := newTickTestClock()
	rec := &tickTestRecorder{}
	gh := newTickTestGitHub()
	ext := &tickTestExternal{}
	cfg := DefaultConfig()
	cfg.DefaultTarget = project.Target
	cfg.AllowedTargets = []string{"*"}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: ext,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		Recorder: rec,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancel()
		_ = svc.Stop(ctx)
		svc.workCancel()
	})
	return &tickTestEnv{
		t:       t,
		svc:     svc,
		db:      db,
		gh:      gh,
		ext:     ext,
		clk:     clk,
		rec:     rec,
		repo:    svc.repoKey(),
		project: project,
	}
}

func tickTestTimePtr(at time.Time) *time.Time {
	return &at
}

func (env *tickTestEnv) seedTarget(target, targetHead, nextBase, lastLanded string, observed, invalid *time.Time) targetRow {
	env.t.Helper()
	row, found, err := env.svc.store.targetByKey(env.db, env.repo, target)
	if err != nil {
		env.t.Fatalf("loading target %s: %v", target, err)
	}
	if !found {
		row = targetRow{Repo: env.repo, Target: target}
	}
	row.TargetHead = targetHead
	row.NextBase = nextBase
	row.LastLandedHead = lastLanded
	row.ObservedAt = observed
	row.InvalidAt = invalid
	row.Updated = tickTestBase.Add(-time.Hour)
	if found {
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			env.t.Fatalf("updating target %s: %v", target, err)
		}
	} else {
		if err := env.svc.store.createTarget(env.db, row); err != nil {
			env.t.Fatalf("creating target %s: %v", target, err)
		}
	}
	return row
}

func (env *tickTestEnv) seedBaselineTarget(target, head string, observed time.Time) targetRow {
	env.t.Helper()
	return env.seedTarget(target, head, head, head, tickTestTimePtr(observed), nil)
}

func (env *tickTestEnv) seedSegment(target, branch, base, head, state string, checkPR *int) segmentRow {
	env.t.Helper()
	row := segmentRow{
		Repo:        env.repo,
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
	if err := env.svc.store.insertSegment(env.db, &row); err != nil {
		env.t.Fatalf("inserting segment %s: %v", branch, err)
	}
	return row
}

func (env *tickTestEnv) seedRun(segmentID, runID int64) runRow {
	env.t.Helper()
	row := runRow{
		Repo:        env.repo,
		SegmentID:   segmentID,
		GitHubRunID: runID,
		RunAttempt:  1,
		URL:         "https://example.test/runs",
		Started:     tickTestTimePtr(tickTestBase),
	}
	if err := env.svc.store.insertRun(env.db, &row); err != nil {
		env.t.Fatalf("inserting run %d: %v", runID, err)
	}
	return row
}

func (env *tickTestEnv) seedAction(target, kind, intentRaw, status, result string, created time.Time) int64 {
	env.t.Helper()
	id, err := env.svc.store.insertAction(env.db, actionRow{
		Repo:    env.repo,
		Target:  target,
		Kind:    kind,
		Intent:  intentRaw,
		Result:  result,
		Status:  status,
		Created: created,
	})
	if err != nil {
		env.t.Fatalf("inserting action %s: %v", kind, err)
	}
	return id
}

func (env *tickTestEnv) seedLandAction(seg segmentRow, unknownAt *time.Time, target string) int64 {
	env.t.Helper()
	rawIntent, err := json.Marshal(actionIntent{
		Kind:      actionKindLand,
		Target:    target,
		SegmentID: seg.ID,
		Branch:    seg.Branch,
		Base:      seg.Base,
		Head:      seg.Head,
		SHA:       seg.Head,
	})
	if err != nil {
		env.t.Fatalf("encoding land intent: %v", err)
	}
	var rawResult string
	if unknownAt != nil {
		raw, err := json.Marshal(actionResult{UnknownAt: unknownAt})
		if err != nil {
			env.t.Fatalf("encoding action result: %v", err)
		}
		rawResult = string(raw)
	}
	return env.seedAction(target, actionKindLand, string(rawIntent), string(actionPending), rawResult, tickTestBase.Add(-time.Minute))
}

func (env *tickTestEnv) loadTarget(target string) targetRow {
	env.t.Helper()
	row, found, err := env.svc.store.targetByKey(env.db, env.repo, target)
	if err != nil || !found {
		env.t.Fatalf("loading target %s: found=%v err=%v", target, found, err)
	}
	return row
}

func (env *tickTestEnv) loadSegment(id int64) segmentRow {
	env.t.Helper()
	row, found, err := env.svc.store.segmentByID(env.db, env.repo, id)
	if err != nil || !found {
		env.t.Fatalf("loading segment %d: found=%v err=%v", id, found, err)
	}
	return row
}

func (env *tickTestEnv) loadAction(id int64) actionRow {
	env.t.Helper()
	var row actionRow
	if err := env.db.Table("train_actions").Where("id = ? AND repo = ?", id, env.repo).Take(&row).Error; err != nil {
		env.t.Fatalf("loading action %d: %v", id, err)
	}
	return row
}

func (env *tickTestEnv) actions(target string) []actionRow {
	env.t.Helper()
	var rows []actionRow
	if err := env.db.Table("train_actions").Where("repo = ? AND target = ?", env.repo, target).Order("id ASC").Find(&rows).Error; err != nil {
		env.t.Fatalf("listing actions for %s: %v", target, err)
	}
	return rows
}

func (env *tickTestEnv) events(target string) []Event {
	env.t.Helper()
	events, err := env.svc.store.eventsAfter(env.db, env.repo, target, 0, 0, 0)
	if err != nil {
		env.t.Fatalf("reading events for %s: %v", target, err)
	}
	return events
}

func (env *tickTestEnv) openSegmentIDs(target string) []int64 {
	env.t.Helper()
	open, err := env.svc.store.openSegments(env.db, env.repo, target)
	if err != nil {
		env.t.Fatalf("listing open segments: %v", err)
	}
	ids := make([]int64, 0, len(open))
	for _, seg := range open {
		ids = append(ids, seg.ID)
	}
	return ids
}

func (env *tickTestEnv) ensureActor(target string) *targetActor {
	env.t.Helper()
	actor, err := env.svc.ensureActor(target)
	if err != nil {
		env.t.Fatalf("ensureActor(%s): %v", target, err)
	}
	return actor
}

func tickTestRequireProblem(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %d %s", status, code)
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error = %v, want *apperr.Error", err)
	}
	wantCode := apperr.Code(strings.TrimPrefix(code, ":"))
	p := apperr.Problem(perr)
	if p.Status != status || perr.Code != wantCode || p.Type != apperr.ProblemType(wantCode) {
		t.Fatalf("problem = %d %s, want %d %s", p.Status, p.Type, status, apperr.ProblemType(wantCode))
	}
}

func tickTestWaitWaiter(t *testing.T, svc *Service, target string) {
	t.Helper()
	lock := svc.workLock(target)
	deadline := time.Now().Add(tickTestTimeout)
	for lock.waiting() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for work lock waiter")
		}
		time.Sleep(time.Millisecond)
	}
}

func tickTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(tickTestTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

type tickTestExtension struct {
	mu     sync.Mutex
	calls  int
	states []tickState
	err    error
	fn     func(ctx context.Context, a *targetActor, st *tickState) error
}

func (e *tickTestExtension) ExtendTick(ctx context.Context, a *targetActor, st *tickState) error {
	e.mu.Lock()
	e.calls++
	copied := *st
	copied.Open = append([]segmentRow(nil), st.Open...)
	copied.BranchChanged = append([]int64(nil), st.BranchChanged...)
	e.states = append(e.states, copied)
	fn := e.fn
	err := e.err
	e.mu.Unlock()
	if fn != nil {
		if cbErr := fn(ctx, a, st); cbErr != nil {
			return cbErr
		}
	}
	return err
}

func (e *tickTestExtension) snapshot() (int, []tickState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls, append([]tickState(nil), e.states...)
}

type tickTestVoidHookCall struct {
	kind       string
	target     string
	segmentIDs []int64
	actionIDs  []int64
}

type tickTestVoidHooks struct {
	mu          sync.Mutex
	calls       []tickTestVoidHookCall
	segmentErr  error
	pendingErr  error
	onCall      func(kind, target string, segmentIDs, actionIDs []int64)
	segmentHook func(target string, ids []int64) error
	actionHook  func(target string, ids []int64) error
}

func (h *tickTestVoidHooks) SegmentsVoided(_ context.Context, target string, ids []int64) error {
	copied := append([]int64(nil), ids...)
	h.mu.Lock()
	h.calls = append(h.calls, tickTestVoidHookCall{kind: "segments", target: target, segmentIDs: copied})
	onCall := h.onCall
	err := h.segmentErr
	hook := h.segmentHook
	h.mu.Unlock()
	if onCall != nil {
		onCall("segments", target, copied, nil)
	}
	if hook != nil {
		if hookErr := hook(target, copied); hookErr != nil {
			return hookErr
		}
	}
	return err
}

func (h *tickTestVoidHooks) PendingActions(_ context.Context, target string, ids []int64) error {
	copied := append([]int64(nil), ids...)
	h.mu.Lock()
	h.calls = append(h.calls, tickTestVoidHookCall{kind: "actions", target: target, actionIDs: copied})
	onCall := h.onCall
	err := h.pendingErr
	hook := h.actionHook
	h.mu.Unlock()
	if onCall != nil {
		onCall("actions", target, nil, copied)
	}
	if hook != nil {
		if hookErr := hook(target, copied); hookErr != nil {
			return hookErr
		}
	}
	return err
}

func (h *tickTestVoidHooks) snapshot() []tickTestVoidHookCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]tickTestVoidHookCall(nil), h.calls...)
}

type tickTestTargetMissingHook struct {
	mu      sync.Mutex
	calls   int
	states  []tickState
	outcome []voidOutcome
	err     error
	fn      func(ctx context.Context, a *targetActor, st *tickState, outcome voidOutcome) error
}

func (h *tickTestTargetMissingHook) CleanupTargetMissing(ctx context.Context, a *targetActor, st *tickState, outcome voidOutcome) error {
	h.mu.Lock()
	h.calls++
	copiedState := *st
	copiedState.Open = append([]segmentRow(nil), st.Open...)
	h.states = append(h.states, copiedState)
	copiedOutcome := outcome
	copiedOutcome.VoidedSegments = append([]int64(nil), outcome.VoidedSegments...)
	copiedOutcome.ActionIDs = append([]int64(nil), outcome.ActionIDs...)
	h.outcome = append(h.outcome, copiedOutcome)
	fn := h.fn
	err := h.err
	h.mu.Unlock()
	if fn != nil {
		if cbErr := fn(ctx, a, st, outcome); cbErr != nil {
			return cbErr
		}
	}
	return err
}

type tickTestLandedHook struct {
	mu      sync.Mutex
	targets []string
	ids     []int64
	err     error
}

func (h *tickTestLandedHook) SegmentLanded(_ context.Context, target string, segmentID int64) error {
	h.mu.Lock()
	h.targets = append(h.targets, target)
	h.ids = append(h.ids, segmentID)
	err := h.err
	h.mu.Unlock()
	return err
}

type tickTestArbiter struct {
	failureArbiterRuntime
	mu       sync.Mutex
	releases []int
	queued   int
}

func (a *tickTestArbiter) Release(_ string, segmentID int) {
	a.mu.Lock()
	a.releases = append(a.releases, segmentID)
	a.mu.Unlock()
}

func (a *tickTestArbiter) queuedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queued
}

type tickTestAction struct {
	actionRuntime
	mu   sync.Mutex
	kick int
}

func (*tickTestAction) Start(context.Context) error    { return nil }
func (*tickTestAction) Stop(context.Context) error     { return nil }
func (*tickTestAction) WaitIdle(context.Context) error { return nil }

func (a *tickTestAction) Kick() {
	a.mu.Lock()
	a.kick++
	a.mu.Unlock()
}

type tickTestWatcher struct {
	mu     sync.Mutex
	closed bool
	events []Event
}

func (w *tickTestWatcher) enqueue(event Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.events = append(w.events, event)
	return true
}

func (w *tickTestWatcher) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

func (w *tickTestWatcher) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func (w *tickTestWatcher) snapshot() []Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Event(nil), w.events...)
}

type tickTestLogWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *tickTestLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *tickTestLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// TestTickTargetInitializeAndObserve checks the first tick initializes the
// target baseline, extends the tick state and records the tick duration label.
func TestTickTargetInitializeAndObserve(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedTarget("main", "", "", "", nil, nil)
	env.gh.setBranch("main", "head-init")
	ext := &tickTestExtension{}
	env.svc.tickExtension = ext
	watcher := &tickTestWatcher{}
	actor := env.ensureActor("main")
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow: %v", err)
	}
	row := env.loadTarget("main")
	if row.TargetHead != "head-init" || row.NextBase != "head-init" || row.LastLandedHead != "head-init" {
		t.Errorf("target baseline = %q/%q/%q, want head-init", row.TargetHead, row.NextBase, row.LastLandedHead)
	}
	if row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) || !row.Updated.Equal(tickTestBase) {
		t.Errorf("target timestamps observed=%v updated=%v, want %v", row.ObservedAt, row.Updated, tickTestBase)
	}
	if row.InvalidAt != nil {
		t.Errorf("invalid_at = %v, want nil", row.InvalidAt)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
	if watcher.isClosed() || len(watcher.snapshot()) != 0 {
		t.Errorf("watcher closed=%v events=%+v, want open empty", watcher.isClosed(), watcher.snapshot())
	}
	calls, states := ext.snapshot()
	if calls != 1 || len(states) != 1 {
		t.Fatalf("extension calls=%d states=%d, want 1", calls, len(states))
	}
	if states[0].Target.TargetHead != "head-init" || len(states[0].Open) != 0 ||
		!states[0].At.Equal(tickTestBase) || !states[0].ObservedAt.Equal(tickTestBase) {
		t.Errorf("extension state = %+v", states[0])
	}
	if heads := env.gh.branchHeads(); len(heads) != 1 || heads[0] != "main" {
		t.Errorf("BranchHead calls = %v, want [main]", heads)
	}
	samples := env.rec.snapshot()
	if len(samples) != 1 {
		t.Fatalf("recorder samples = %+v, want 1", samples)
	}
	if samples[0].name != tickDurationMetricName || samples[0].labels["target"] != "main" || samples[0].seconds != 0 {
		t.Errorf("recorder sample = %+v, want %s target=main 0s", samples[0], tickDurationMetricName)
	}
}

// TestTickActorTickValidationAndDeadline checks nil, missing, invalid, stop,
// deadline and GitHub error paths of the tick runner.
func TestTickActorTickValidationAndDeadline(t *testing.T) {
	t.Run("nil actor and nil service", func(t *testing.T) {
		var nilActor *targetActor
		if err := nilActor.runActorTick(context.Background()); !errors.Is(err, errActorStopped) {
			t.Errorf("nil actor runActorTick = %v, want errActorStopped", err)
		}
		if ran, err := nilActor.tryActorTick(context.Background()); ran || !errors.Is(err, errActorStopped) {
			t.Errorf("nil actor tryActorTick = (%v, %v), want (false, errActorStopped)", ran, err)
		}
		actor := &targetActor{target: "main"}
		if err := actor.runActorTick(context.Background()); !errors.Is(err, errActorStopped) {
			t.Errorf("nil service runActorTick = %v, want errActorStopped", err)
		}
		if ran, err := actor.tryActorTick(context.Background()); ran || !errors.Is(err, errActorStopped) {
			t.Errorf("nil service tryActorTick = (%v, %v), want (false, errActorStopped)", ran, err)
		}
	})

	t.Run("database not configured", func(t *testing.T) {
		actor := &targetActor{s: &Service{}, target: "main", repo: "project:7"}
		if err := actor.tick(context.Background()); err == nil || !strings.Contains(err.Error(), "database is not configured") {
			t.Errorf("tick without database = %v, want not configured error", err)
		}
	})

	t.Run("unknown target and missing github client", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor := &targetActor{s: env.svc, target: "main", repo: env.repo}
		if err := actor.tick(context.Background()); err == nil {
			t.Fatal("tick with unknown target succeeded")
		} else {
			tickTestRequireProblem(t, err, http.StatusNotFound, string(apperr.NotFound))
		}
		if env.gh.branchHeadCount() != 0 {
			t.Errorf("unknown target called BranchHead %d times", env.gh.branchHeadCount())
		}

		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.svc.githubClient = nil
		err := env.svc.TickNow(context.Background(), "main")
		tickTestRequireProblem(t, err, http.StatusBadGateway, string(apperr.GitHubError))
		if row := env.loadTarget("main"); row.TargetHead != "head-0" {
			t.Errorf("target changed on missing github client: %+v", row)
		}
	})

	t.Run("github branch head error maps and keeps state", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.gh.setBranchError("main", &github.Error{Kind: github.GitHub, Status: 500, Message: "upstream boom"})
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext
		err := env.svc.TickNow(context.Background(), "main")
		tickTestRequireProblem(t, err, http.StatusBadGateway, string(apperr.GitHubError))
		row := env.loadTarget("main")
		if row.TargetHead != "head-0" || row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase.Add(-time.Hour)) ||
			!row.Updated.Equal(tickTestBase.Add(-time.Hour)) {
			t.Errorf("target changed on branch head error: %+v", row)
		}
		if calls, _ := ext.snapshot(); calls != 0 {
			t.Errorf("extension called %d times on read error", calls)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}

		env.gh.setBranchError("main", &github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})
		err = env.svc.TickNow(context.Background(), "main")
		tickTestRequireProblem(t, err, http.StatusBadGateway, string(apperr.AuthError))

		env.gh.setBranchError("main", context.Canceled)
		if err = env.svc.TickNow(context.Background(), "main"); !errors.Is(err, context.Canceled) {
			t.Errorf("context canceled BranchHead error = %v, want context.Canceled", err)
		}
	})

	t.Run("invalid target skips github and recorder", func(t *testing.T) {
		env := newTickTestEnv(t)
		invalid := tickTestBase.Add(-time.Hour)
		env.seedTarget("main", "head-0", "head-0", "head-0", tickTestTimePtr(tickTestBase.Add(-2*time.Hour)), &invalid)
		env.gh.setBranch("main", "new-head")
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow invalid target: %v", err)
		}
		if env.gh.branchHeadCount() != 0 {
			t.Errorf("invalid target called BranchHead %d times", env.gh.branchHeadCount())
		}
		if samples := env.rec.snapshot(); len(samples) != 0 {
			t.Errorf("invalid target recorded samples = %+v, want none", samples)
		}
	})

	t.Run("sync deadline and service stopping contexts", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.gh.setBranch("main", "head-0")
		actor := env.ensureActor("main")

		deadlineCtx := withSyncDeadline(context.Background(), tickTestBase.Add(-time.Second))
		if err := actor.runActorTick(deadlineCtx); !errors.Is(err, errSyncDeadline) {
			t.Errorf("expired deadline runActorTick = %v, want errSyncDeadline", err)
		}
		if env.gh.branchHeadCount() != 0 {
			t.Errorf("expired deadline called BranchHead %d times", env.gh.branchHeadCount())
		}

		stopCtx, cancelStop := context.WithCancelCause(context.Background())
		cancelStop(errServiceStopping)
		if err := actor.runActorTick(stopCtx); !errors.Is(err, context.Canceled) {
			t.Errorf("pre-canceled stopping runActorTick = %v, want context.Canceled", err)
		}

		if err := actor.runActorTick(context.Background()); err != nil {
			t.Fatalf("normal runActorTick: %v", err)
		}
		if env.gh.branchHeadCount() != 1 {
			t.Errorf("normal run tick BranchHead calls = %d, want 1", env.gh.branchHeadCount())
		}
		env.svc.workCancel()
		if err := actor.runActorTick(context.Background()); !errors.Is(err, errServiceStopping) {
			t.Errorf("stopped service runActorTick = %v, want errServiceStopping", err)
		}
	})

	t.Run("actor stopping and work lock on actor goroutine", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.gh.setBranch("main", "head-0")
		actor := env.ensureActor("main")

		done := make(chan error, 1)
		go func() {
			done <- actor.run(context.Background(), func() error {
				if err := actor.runActorTick(context.Background()); !errors.Is(err, errWorkLockOnActor) {
					return fmt.Errorf("runActorTick on actor = %w, want errWorkLockOnActor", err)
				}
				if ran, err := actor.tryActorTick(context.Background()); ran || !errors.Is(err, errWorkLockOnActor) {
					return fmt.Errorf("tryActorTick on actor = (%v, %w), want (false, errWorkLockOnActor)", ran, err)
				}
				return nil
			})
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("work lock verification on actor timed out")
		}

		actor.beginStop()
		select {
		case <-actor.done:
		case <-time.After(tickTestTimeout):
			t.Fatal("stopped actor did not exit")
		}
		if err := actor.runActorTick(context.Background()); !errors.Is(err, errActorStopped) {
			t.Errorf("stopped actor runActorTick = %v, want errActorStopped", err)
		}
		if ran, err := actor.tryActorTick(context.Background()); ran || err != nil {
			t.Errorf("stopped actor tryActorTick = (%v, %v), want (false, nil)", ran, err)
		}
	})
}

// TestTickWorkLockRoundDeadlineAndDuration checks work lock waiting, tryTick,
// round tracking, caller cancellation and duration measurement.
func TestTickWorkLockRoundDeadlineAndDuration(t *testing.T) {
	t.Run("tryTick skips busy lock and runs when free", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.gh.setBranch("main", "head-0")
		actor := env.ensureActor("main")
		unlock, ok := env.svc.workLock("main").tryLock()
		if !ok {
			t.Fatal("could not take work lock")
		}
		if ran, err := actor.tryActorTick(context.Background()); ran || err != nil {
			t.Errorf("tryActorTick busy = (%v, %v), want (false, nil)", ran, err)
		}
		if env.gh.branchHeadCount() != 0 {
			t.Errorf("busy tryActorTick called BranchHead %d times", env.gh.branchHeadCount())
		}
		unlock()
		if ran, err := actor.tryActorTick(context.Background()); !ran || err != nil {
			t.Errorf("tryActorTick free = (%v, %v), want (true, nil)", ran, err)
		}
		if env.gh.branchHeadCount() != 1 {
			t.Errorf("free tryActorTick BranchHead calls = %d, want 1", env.gh.branchHeadCount())
		}
		if rounds, _ := env.svc.roundState(); rounds != 0 {
			t.Errorf("rounds after tryTick = %d, want 0", rounds)
		}

		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if ran, err := actor.tryActorTick(canceled); ran || !errors.Is(err, context.Canceled) {
			t.Errorf("tryActorTick canceled ctx = (%v, %v), want (false, context.Canceled)", ran, err)
		}
	})

	t.Run("waiting runActorTick cancels without running on release", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.gh.setBranch("main", "head-0")
		actor := env.ensureActor("main")
		unlock, ok := env.svc.workLock("main").tryLock()
		if !ok {
			t.Fatal("could not take work lock")
		}
		waitCtx, cancelWait := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- actor.runActorTick(waitCtx) }()
		tickTestWaitWaiter(t, env.svc, "main")
		if rounds, _ := env.svc.roundState(); rounds != 1 {
			t.Errorf("rounds while waiting lock = %d, want 1", rounds)
		}
		cancelWait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting runActorTick error = %v, want context.Canceled", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("waiting runActorTick did not return after cancel")
		}
		unlock()
		if env.gh.branchHeadCount() != 0 {
			t.Errorf("canceled waiting run tick called BranchHead %d times", env.gh.branchHeadCount())
		}
		if rounds, _ := env.svc.roundState(); rounds != 0 {
			t.Errorf("rounds after canceled wait = %d, want 0", rounds)
		}
		if err := actor.runActorTick(context.Background()); err != nil {
			t.Fatalf("later runActorTick: %v", err)
		}
		if env.gh.branchHeadCount() != 1 {
			t.Errorf("BranchHead calls after later tick = %d, want 1", env.gh.branchHeadCount())
		}
	})

	t.Run("caller cancel returns early while tick keeps running", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
			if branch != "main" {
				return "", nil, false
			}
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-release
			return "head-0", nil, true
		})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- env.svc.TickNow(ctx, "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("tick did not start")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("TickNow canceled error = %v, want context.Canceled", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("TickNow did not return after context cancel")
		}
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), 100*time.Millisecond)
		err := env.svc.WaitIdle(idleCtx)
		cancelIdle()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitIdle while tick still running = %v, want deadline exceeded", err)
		}
		unblock()
		finalCtx, cancelFinal := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelFinal()
		if err := env.svc.WaitIdle(finalCtx); err != nil {
			t.Fatalf("WaitIdle after release: %v", err)
		}
		if calls, _ := ext.snapshot(); calls != 1 {
			t.Errorf("extension calls = %d, want 1 after tick finished", calls)
		}
	})

	t.Run("duration excludes work lock wait and records label", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		var mu sync.Mutex
		calls := 0
		env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
			if branch != "main" {
				return "", nil, false
			}
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				close(entered)
				<-release
			}
			return "head-0", nil, true
		})
		firstDone := make(chan error, 1)
		go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("first tick did not block")
		}
		secondDone := make(chan error, 1)
		go func() { secondDone <- env.svc.TickNow(context.Background(), "main") }()
		tickTestWaitWaiter(t, env.svc, "main")
		env.clk.Advance(10 * time.Second)
		unblock()
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("first TickNow did not finish")
		}
		select {
		case err := <-secondDone:
			if err != nil {
				t.Fatalf("second TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("second TickNow did not finish")
		}
		samples := env.rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("recorder samples = %+v, want 2", samples)
		}
		if samples[0].name != tickDurationMetricName || samples[0].labels["target"] != "main" || samples[0].seconds != 10 {
			t.Errorf("first sample = %+v, want %s target main 10s", samples[0], tickDurationMetricName)
		}
		if samples[1].name != tickDurationMetricName || samples[1].labels["target"] != "main" || samples[1].seconds != 0 {
			t.Errorf("second sample = %+v, want %s target main 0s", samples[1], tickDurationMetricName)
		}
	})

	t.Run("record duration clamps negative and tolerates nil receiver", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.recordTickDuration("main", tickTestBase.Add(time.Second))
		env.svc.recordTickDuration("", tickTestBase)
		samples := env.rec.snapshot()
		if len(samples) != 1 || samples[0].seconds != 0 {
			t.Errorf("samples = %+v, want one clamped zero sample", samples)
		}
		var nilSvc *Service
		nilSvc.recordTickDuration("main", tickTestBase)
	})
}

// TestTickErrorLogging checks a tick failure after the caller stopped waiting
// is logged once as a warning with the target and error.
func TestTickErrorLogging(t *testing.T) {
	env := newTickTestEnv(t)
	logs := &tickTestLogWriter{}
	env.svc.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "main" {
			return "", nil, false
		}
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-release
		return "", &github.Error{Kind: github.GitHub, Status: 500, Message: "tick boom"}, true
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- env.svc.TickNow(ctx, "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TickNow canceled error = %v, want context.Canceled", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("TickNow did not return after cancel")
	}
	unblock()
	tickTestWaitFor(t, "tick failure warning", func() bool {
		return strings.Contains(logs.String(), "train target tick failed")
	})
	text := logs.String()
	if !strings.Contains(text, "target=main") || !strings.Contains(text, "tick boom") {
		t.Errorf("failure log = %q, want target main and tick boom", text)
	}
	if strings.Count(text, "train target tick failed") != 1 {
		t.Errorf("failure log count = %d, want 1; logs=%q", strings.Count(text, "train target tick failed"), text)
	}
}

// TestTickTargetMissing checks target_missing updates state, voids segments,
// runs hooks, closes watchers and records events.
func TestTickTargetMissing(t *testing.T) {
	t.Run("voids segments runs hooks and closes watchers", func(t *testing.T) {
		env := newTickTestEnv(t)
		oldObserved := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
		checkPR := 101
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &checkPR)
		run := env.seedRun(seg2.ID, 902)
		env.gh.removeBranch("main")
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext
		hooks := &tickTestVoidHooks{}
		cleanup := &tickTestTargetMissingHook{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		env.svc.targetMissingHook = cleanup
		watcher := &tickTestWatcher{}
		actor := env.ensureActor("main")
		if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
			t.Fatal("subscribeWatch returned false")
		}
		signal := actor.eventSignal()
		cleanup.fn = func(_ context.Context, _ *targetActor, st *tickState, outcome voidOutcome) error {
			if !watcher.isClosed() {
				t.Error("watcher was not closed before cleanup hook")
			}
			if st.Target.InvalidAt == nil || st.Target.NextBase != "head-0" || len(st.Open) != 0 {
				t.Errorf("cleanup state = %+v", st)
			}
			return nil
		}

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow missing target: %v", err)
		}
		row := env.loadTarget("main")
		if row.InvalidAt == nil || !row.InvalidAt.Equal(tickTestBase) || !row.Updated.Equal(tickTestBase) {
			t.Errorf("target invalid_at=%v updated=%v, want %v", row.InvalidAt, row.Updated, tickTestBase)
		}
		if row.TargetHead != "head-0" || row.NextBase != "head-0" || row.LastLandedHead != "head-0" {
			t.Errorf("target heads = %q/%q/%q, want head-0", row.TargetHead, row.NextBase, row.LastLandedHead)
		}
		if row.ObservedAt == nil || !row.ObservedAt.Equal(oldObserved) {
			t.Errorf("observed_at = %v, want unchanged %v", row.ObservedAt, oldObserved)
		}
		for _, id := range []int64{seg1.ID, seg2.ID} {
			seg := env.loadSegment(id)
			if seg.State != "voided" || seg.Ended == nil || !seg.Ended.Equal(tickTestBase) || seg.Why != "" {
				t.Errorf("segment %d = state %q ended %v why %q", id, seg.State, seg.Ended, seg.Why)
			}
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 0 {
			t.Errorf("open segments = %v, want none", ids)
		}
		events := env.events("main")
		wantTypes := []string{"segment_voided", "segment_voided", "target_missing"}
		if len(events) != len(wantTypes) {
			t.Fatalf("events = %+v, want %d", events, len(wantTypes))
		}
		for i, want := range wantTypes {
			if events[i].Type != want || events[i].Target != "main" || events[i].SchemaVersion != 1 {
				t.Errorf("event %d = %+v, want %s", i, events[i], want)
			}
		}
		if events[0].SegmentID != seg1.ID || events[0].Reason != "target_missing" || events[0].NextBase != "head-0" ||
			events[1].SegmentID != seg2.ID || events[1].Reason != "target_missing" || events[1].NextBase != "head-0" {
			t.Errorf("void events = %+v", events[:2])
		}
		missing := events[2]
		if missing.LastHead != "head-0" || len(missing.VoidedSegments) != 2 ||
			missing.VoidedSegments[0] != seg1.ID || missing.VoidedSegments[1] != seg2.ID {
			t.Errorf("target_missing event = %+v", missing)
		}
		actions := env.actions("main")
		if len(actions) != 2 {
			t.Fatalf("actions = %+v, want 2", actions)
		}
		if actions[0].Kind != actionKindCloseCheckRequest || actions[0].Status != string(actionPending) || !actions[0].Created.Equal(tickTestBase) {
			t.Errorf("action 0 = %+v", actions[0])
		}
		var closeIntent closeCheckRequestIntent
		if err := json.Unmarshal([]byte(actions[0].Intent), &closeIntent); err != nil || closeIntent.Number != checkPR || closeIntent.Branch != seg2.Branch || closeIntent.Head != seg2.Head {
			t.Errorf("close intent = %+v err=%v", closeIntent, err)
		}
		if actions[1].Kind != actionKindCancelRun || actions[1].Status != string(actionPending) {
			t.Errorf("action 1 = %+v", actions[1])
		}
		var cancelIntent cancelRunIntent
		if err := json.Unmarshal([]byte(actions[1].Intent), &cancelIntent); err != nil || cancelIntent.RunID != run.GitHubRunID || cancelIntent.SegmentID != seg2.ID {
			t.Errorf("cancel intent = %+v err=%v", cancelIntent, err)
		}
		calls := hooks.snapshot()
		if len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
			t.Fatalf("void hook calls = %+v, want segments then actions", calls)
		}
		if len(calls[0].segmentIDs) != 2 || calls[0].segmentIDs[0] != seg1.ID || calls[0].segmentIDs[1] != seg2.ID {
			t.Errorf("segment hook IDs = %v", calls[0].segmentIDs)
		}
		if len(calls[1].actionIDs) != 2 {
			t.Errorf("action hook IDs = %v, want 2", calls[1].actionIDs)
		}
		cleanup.mu.Lock()
		cleanupCalls := cleanup.calls
		cleanupOutcomes := append([]voidOutcome(nil), cleanup.outcome...)
		cleanup.mu.Unlock()
		if cleanupCalls != 1 || len(cleanupOutcomes) != 1 ||
			len(cleanupOutcomes[0].VoidedSegments) != 2 || len(cleanupOutcomes[0].ActionIDs) != 2 {
			t.Errorf("cleanup calls=%d outcomes=%+v", cleanupCalls, cleanupOutcomes)
		}
		if received := watcher.snapshot(); len(received) != 3 || received[2].Type != "target_missing" {
			t.Errorf("watcher events = %+v, want three ending target_missing", received)
		}
		select {
		case <-signal:
		default:
			t.Error("event waiter was not woken")
		}
		if calls, _ := ext.snapshot(); calls != 0 {
			t.Errorf("extension calls = %d, want 0", calls)
		}
		if heads := env.gh.branchHeads(); len(heads) != 1 || heads[0] != "main" {
			t.Errorf("BranchHead calls = %v, want [main]", heads)
		}
		if _, ok := env.svc.actorByTarget("main"); ok {
			t.Error("retired actor still registered after target missing")
		}
	})

	t.Run("empty queue keeps empty voided segments", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		env.gh.removeBranch("main")
		cleanup := &tickTestTargetMissingHook{}
		env.svc.targetMissingHook = cleanup
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_missing" {
			t.Fatalf("events = %+v, want one target_missing", events)
		}
		if events[0].LastHead != "head-0" || events[0].VoidedSegments == nil || len(events[0].VoidedSegments) != 0 {
			t.Errorf("target_missing event = %+v, want empty non-nil voided list", events[0])
		}
		if cleanup.calls != 1 {
			t.Errorf("cleanup calls = %d, want 1", cleanup.calls)
		}
	})

	t.Run("uninitialized default target missing", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "", "", "", nil, nil)
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("first TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.InvalidAt == nil || !row.InvalidAt.Equal(tickTestBase) || !row.Updated.Equal(tickTestBase) {
			t.Errorf("target = invalid_at %v updated %v, want %v", row.InvalidAt, row.Updated, tickTestBase)
		}
		if row.TargetHead != "" || row.NextBase != "" || row.ObservedAt != nil {
			t.Errorf("uninitialized target changed heads/observed: %+v", row)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_missing" || events[0].LastHead != "" ||
			events[0].VoidedSegments == nil || len(events[0].VoidedSegments) != 0 {
			t.Errorf("events = %+v", events)
		}
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("second TickNow: %v", err)
		}
		if env.gh.branchHeadCount() != 1 {
			t.Errorf("invalid skip called BranchHead %d times, want 1", env.gh.branchHeadCount())
		}
	})

	t.Run("cleanup hook error keeps committed state", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		checkPR := 108
		seg := env.seedSegment("main", "train/main/108", "base-108", "seg-head-108", "checking", &checkPR)
		env.seedRun(seg.ID, 908)
		env.gh.removeBranch("main")
		hookErr := errors.New("cleanup failed")
		cleanup := &tickTestTargetMissingHook{err: hookErr}
		env.svc.targetMissingHook = cleanup
		env.svc.pendingActionHook = nil
		watcher := &tickTestWatcher{}
		actor := env.ensureActor("main")
		if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
			t.Fatal("subscribeWatch returned false")
		}
		err := env.svc.TickNow(context.Background(), "main")
		if !errors.Is(err, hookErr) {
			t.Fatalf("TickNow error = %v, want %v", err, hookErr)
		}
		row := env.loadTarget("main")
		if row.InvalidAt == nil || !row.InvalidAt.Equal(tickTestBase) {
			t.Errorf("invalid_at = %v, want %v", row.InvalidAt, tickTestBase)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "voided" || got.Ended == nil || !got.Ended.Equal(tickTestBase) {
			t.Errorf("segment = %+v, want voided", got)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_missing" {
			t.Errorf("events = %+v, want segment_voided then target_missing", events)
		}
		if received := watcher.snapshot(); len(received) != 2 || !watcher.isClosed() {
			t.Errorf("watcher events=%+v closed=%v", received, watcher.isClosed())
		}
		if _, ok := env.svc.actorByTarget("main"); ok {
			t.Error("actor still registered after cleanup hook error")
		}
	})

	t.Run("stale snapshot skips write", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		oldObserved := tickTestBase.Add(-time.Hour)
		row := env.seedTarget("main", "head-0", "head-0", "head-0", tickTestTimePtr(oldObserved), nil)
		actor := env.ensureActor("main")
		snapshot := newTargetSnapshot(row)
		changed := env.loadTarget("main")
		changed.TargetHead = "changed-head"
		if err := env.svc.store.updateTarget(env.db, changed); err != nil {
			t.Fatalf("updating target concurrently: %v", err)
		}
		if err := actor.tickTargetMissing(context.Background(), snapshot, tickTestBase); err != nil {
			t.Fatalf("tickTargetMissing stale snapshot: %v", err)
		}
		got := env.loadTarget("main")
		if got.InvalidAt != nil || got.TargetHead != "changed-head" {
			t.Errorf("target = %+v, want concurrent update preserved", got)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		if _, ok := env.svc.actorByTarget("main"); !ok {
			t.Error("stale target_missing retired the actor")
		}
	})
}

// TestTickJudgeTargetHead checks judgeTargetHead pass, unknown-landing
// relations, fallback wait, stale path and external target changes.
func TestTickJudgeTargetHead(t *testing.T) {
	t.Run("passed segment head completes landing and cleanup intents", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		checkPR := 202
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", &checkPR)
		landID := env.seedLandAction(seg, nil, "main")
		env.gh.setBranch("main", seg.Head)
		env.gh.setBranch(seg.Branch, seg.Head)
		landedHook := &tickTestLandedHook{}
		env.svc.landedHook = landedHook
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.TargetHead != "head-1" || row.LastLandedHead != "head-1" || row.NextBase != "head-1" {
			t.Errorf("target = %q/%q/%q, want head-1", row.TargetHead, row.LastLandedHead, row.NextBase)
		}
		if row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) {
			t.Errorf("observed_at = %v, want %v", row.ObservedAt, tickTestBase)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "landed" || got.Ended == nil || !got.Ended.Equal(tickTestBase) {
			t.Errorf("segment = %+v, want landed", got)
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 0 {
			t.Errorf("open segments = %v, want none", ids)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" || events[0].SegmentID != seg.ID ||
			events[0].Base != "base-0" || events[0].Head != "head-1" || !events[0].At.Equal(tickTestBase) ||
			events[0].DurationSeconds != 5 {
			t.Errorf("events = %+v, want segment_landed duration 5", events)
		}
		landRow := env.loadAction(landID)
		if landRow.Status != string(actionDone) || landRow.Finished == nil || !landRow.Finished.Equal(tickTestBase) {
			t.Errorf("land action = %+v, want done", landRow)
		}
		if res := decodeActionResult(landRow.Result); res.HeadSHA != "head-1" {
			t.Errorf("land result = %+v, want head_sha head-1", res)
		}
		actions := env.actions("main")
		kinds := map[string]actionRow{}
		for _, action := range actions {
			kinds[action.Kind] = action
		}
		if closeAction, ok := kinds[actionKindCloseCheckRequest]; !ok || closeAction.Status != string(actionPending) {
			t.Errorf("close check action missing or wrong: %+v", closeAction)
		}
		if deleteAction, ok := kinds[actionKindDeleteBranch]; !ok || deleteAction.Status != string(actionPending) {
			t.Errorf("delete branch action missing or wrong: %+v", deleteAction)
		}
		if landedHook.ids == nil || len(landedHook.ids) != 1 || landedHook.ids[0] != seg.ID || landedHook.targets[0] != "main" {
			t.Errorf("landed hook = %v/%v, want main/%d", landedHook.targets, landedHook.ids, seg.ID)
		}
		calls, states := ext.snapshot()
		if calls != 1 || len(states[0].Open) != 0 || states[0].Target.NextBase != "head-1" {
			t.Errorf("extension calls=%d state=%+v", calls, states)
		}
		if heads := env.gh.branchHeads(); len(heads) != 1 || heads[0] != "main" {
			t.Errorf("BranchHead calls = %v, want [main]", heads)
		}
	})

	t.Run("external target change voids segments and hooks", func(t *testing.T) {
		env := newTickTestEnv(t)
		oldObserved := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
		checkPR := 304
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &checkPR)
		run := env.seedRun(seg2.ID, 905)
		env.gh.setBranch("main", "new-head")
		env.gh.setBranch(seg1.Branch, seg1.Head)
		env.gh.setBranch(seg2.Branch, seg2.Head)
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext
		hooks := &tickTestVoidHooks{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		watcher := &tickTestWatcher{}
		actor := env.ensureActor("main")
		if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
			t.Fatal("subscribeWatch returned false")
		}

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.TargetHead != "new-head" || row.LastLandedHead != "new-head" || row.NextBase != "new-head" {
			t.Errorf("target baseline = %q/%q/%q, want new-head", row.TargetHead, row.LastLandedHead, row.NextBase)
		}
		if row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) || !row.Updated.Equal(tickTestBase) {
			t.Errorf("target timestamps = %v/%v, want %v", row.ObservedAt, row.Updated, tickTestBase)
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 0 {
			t.Errorf("open segments = %v, want none", ids)
		}
		if heads := env.gh.branchHeads(); len(heads) != 1 || heads[0] != "main" {
			t.Errorf("BranchHead calls = %v, want [main]", heads)
		}
		events := env.events("main")
		wantTypes := []string{"segment_voided", "segment_voided", "target_changed_externally"}
		if len(events) != len(wantTypes) {
			t.Fatalf("events = %+v, want %d", events, len(wantTypes))
		}
		for i, want := range wantTypes {
			if events[i].Type != want || events[i].At.UTC() != tickTestBase {
				t.Errorf("event %d = %+v, want %s at %v", i, events[i], want, tickTestBase)
			}
		}
		if events[0].SegmentID != seg1.ID || events[0].Reason != "target_changed" || events[0].NextBase != "new-head" ||
			events[1].SegmentID != seg2.ID || events[1].Reason != "target_changed" || events[1].NextBase != "new-head" {
			t.Errorf("void events = %+v", events[:2])
		}
		changed := events[2]
		if changed.PreviousHead != "head-0" || changed.NewHead != "new-head" ||
			len(changed.VoidedSegments) != 2 || changed.VoidedSegments[0] != seg1.ID || changed.VoidedSegments[1] != seg2.ID {
			t.Errorf("external event = %+v", changed)
		}
		actions := env.actions("main")
		if len(actions) != 2 || actions[0].Kind != actionKindCloseCheckRequest || actions[1].Kind != actionKindCancelRun {
			t.Fatalf("actions = %+v, want close_check_request and cancel_run", actions)
		}
		var closeIntent closeCheckRequestIntent
		if err := json.Unmarshal([]byte(actions[0].Intent), &closeIntent); err != nil || closeIntent.Number != checkPR {
			t.Errorf("close intent = %+v err=%v", closeIntent, err)
		}
		var cancelIntent cancelRunIntent
		if err := json.Unmarshal([]byte(actions[1].Intent), &cancelIntent); err != nil || cancelIntent.RunID != run.GitHubRunID {
			t.Errorf("cancel intent = %+v err=%v", cancelIntent, err)
		}
		if watcher.isClosed() {
			t.Error("watcher closed on external change")
		}
		if received := watcher.snapshot(); len(received) != 3 || received[2].Type != "target_changed_externally" {
			t.Errorf("watcher events = %+v", received)
		}
		if calls := hooks.snapshot(); len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
			t.Errorf("void hook calls = %+v", calls)
		}
		calls, states := ext.snapshot()
		if calls != 1 || len(states[0].Open) != 0 || states[0].Target.NextBase != "new-head" ||
			!states[0].ObservedAt.Equal(tickTestBase) || !states[0].At.Equal(tickTestBase) {
			t.Errorf("extension calls=%d state=%+v", calls, states)
		}
	})

	t.Run("unknown landing ahead completes then external change", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.ext.relation = external.CommitAhead
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		landID := env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		env.gh.setBranch(seg.Branch, seg.Head)
		landedHook := &tickTestLandedHook{}
		env.svc.landedHook = landedHook
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.TargetHead != "observed-head" || row.LastLandedHead != "observed-head" || row.NextBase != "observed-head" {
			t.Errorf("target heads = %q/%q/%q, want observed-head", row.TargetHead, row.LastLandedHead, row.NextBase)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "landed" || got.Ended == nil || !got.Ended.Equal(tickTestBase) {
			t.Errorf("segment = %+v, want landed", got)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_landed" || events[1].Type != "target_changed_externally" {
			t.Fatalf("events = %+v, want segment_landed then target_changed_externally", events)
		}
		if events[0].SegmentID != seg.ID || events[1].PreviousHead != "head-1" || events[1].NewHead != "observed-head" {
			t.Errorf("events = %+v", events)
		}
		if landRow := env.loadAction(landID); landRow.Status != string(actionDone) || decodeActionResult(landRow.Result).HeadSHA != "head-1" {
			t.Errorf("land action = %+v", landRow)
		}
		if len(landedHook.ids) != 1 || landedHook.ids[0] != seg.ID {
			t.Errorf("landed hook ids = %v, want [%d]", landedHook.ids, seg.ID)
		}
		calls, projectID, base, head := env.ext.callSnapshot()
		if calls != 1 || projectID != env.project.ID || base != "head-1" || head != "observed-head" {
			t.Errorf("LocalCommitRelation calls=%d id=%d base=%q head=%q", calls, projectID, base, head)
		}
		if env.gh.compareCount() != 0 {
			t.Errorf("CompareCommits calls = %d, want 0 on local success", env.gh.compareCount())
		}
		if heads := env.gh.branchHeads(); len(heads) != 1 || heads[0] != "main" {
			t.Errorf("BranchHead calls = %v, want [main]", heads)
		}
		extCalls, states := ext.snapshot()
		if extCalls != 1 || len(states[0].Open) != 0 || states[0].Target.NextBase != "observed-head" {
			t.Errorf("extension calls=%d state=%+v", extCalls, states)
		}
	})

	t.Run("unknown landing diverged fails intent and voids", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.ext.relation = external.CommitDiverged
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		checkPR := 505
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", &checkPR)
		env.seedRun(seg.ID, 906)
		landID := env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-50*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		hooks := &tickTestVoidHooks{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		landRow := env.loadAction(landID)
		if landRow.Status != string(actionFailed) {
			t.Fatalf("land action status = %q, want failed", landRow.Status)
		}
		res := decodeActionResult(landRow.Result)
		if res.ErrorKind != "unconfirmed" || res.Error != "target head diverged from the landing segment head" {
			t.Errorf("land result = %+v", res)
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("segment = %+v, want voided", got)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_changed_externally" {
			t.Fatalf("events = %+v, want segment_voided then target_changed_externally", events)
		}
		if events[1].PreviousHead != "base-0" || events[1].NewHead != "observed-head" ||
			len(events[1].VoidedSegments) != 1 || events[1].VoidedSegments[0] != seg.ID {
			t.Errorf("external event = %+v", events[1])
		}
		if calls := hooks.snapshot(); len(calls) != 2 {
			t.Errorf("void hook calls = %+v, want segments and actions", calls)
		}
		if calls, states := ext.snapshot(); calls != 1 || len(states[0].Open) != 0 {
			t.Errorf("extension calls=%d state=%+v", calls, states)
		}
	})

	t.Run("unknown landing behind waits then fails", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.ext.relation = external.CommitBehind
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		landID := env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		ext := &tickTestExtension{}
		env.svc.tickExtension = ext

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if landRow := env.loadAction(landID); landRow.Status != string(actionPending) {
			t.Errorf("land action status = %q, want pending within wait", landRow.Status)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" {
			t.Errorf("segment state = %q, want passed", got.State)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		if heads := env.gh.branchHeads(); len(heads) != 1 || heads[0] != "main" {
			t.Errorf("BranchHead calls = %v, want [main]", heads)
		}
		if calls, _ := ext.snapshot(); calls != 0 {
			t.Errorf("extension calls = %d, want 0", calls)
		}
	})

	t.Run("unknown landing behind after wait fails and voids", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.ext.relation = external.CommitBehind
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		landID := env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-50*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		hooks := &tickTestVoidHooks{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		landRow := env.loadAction(landID)
		if landRow.Status != string(actionFailed) {
			t.Fatalf("land action status = %q, want failed", landRow.Status)
		}
		res := decodeActionResult(landRow.Result)
		if res.ErrorKind != "unconfirmed" || res.Error != "target head is an ancestor of the landing segment head" {
			t.Errorf("land result = %+v", res)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_changed_externally" {
			t.Fatalf("events = %+v, want segment_voided then target_changed_externally", events)
		}
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("second TickNow: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" {
			t.Errorf("segment state = %q, want voided", got.State)
		}
	})

	t.Run("unknown landing ancestry error waits then fails with reason", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.ext.err = errLocalAncestryUnavailable
		env.gh.setCompareFn(func(context.Context, string, string) (github.CommitRelation, error) {
			return "", errors.New("compare boom")
		})
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		landID := env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-50*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if env.gh.compareCount() != 1 {
			t.Errorf("CompareCommits calls = %d, want 1 on local failure", env.gh.compareCount())
		}
		landRow := env.loadAction(landID)
		if landRow.Status != string(actionFailed) {
			t.Fatalf("land action status = %q, want failed", landRow.Status)
		}
		res := decodeActionResult(landRow.Result)
		if res.ErrorKind != "unconfirmed" || !strings.Contains(res.Error, "landing ancestry could not be determined") ||
			!strings.Contains(res.Error, "compare boom") {
			t.Errorf("land result = %+v", res)
		}
	})

	t.Run("unknown landing behind aborts when dependency changes during compare", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.ext.err = errLocalAncestryUnavailable
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		landID := env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		entered := make(chan struct{})
		release := make(chan struct{})
		var enterOnce, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		env.gh.setCompareFn(func(context.Context, string, string) (github.CommitRelation, error) {
			enterOnce.Do(func() { close(entered) })
			<-release
			return github.CommitDiverged, nil
		})
		done := make(chan error, 1)
		go func() { done <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("CompareCommits did not start")
		}
		row := env.loadTarget("main")
		row.LastLandedHead = "changed-head"
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("updating target dependency: %v", err)
		}
		unblock()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("TickNow did not finish")
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none after dependency change", events)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = %+v, want passed", got)
		}
		if action := env.loadAction(landID); action.Status != string(actionPending) {
			t.Errorf("land action status = %q, want pending", action.Status)
		}
	})
}

// TestTickAncestry checks compareLandingAncestry relation results, fallback,
// timeouts, cancellation and absence of local git subprocess usage.
func TestTickAncestry(t *testing.T) {
	newActor := func(t *testing.T) (*tickTestEnv, *targetActor) {
		t.Helper()
		env := newTickTestEnv(t)
		actor := &targetActor{s: env.svc, target: "main", repo: env.repo}
		return env, actor
	}

	t.Run("identical short circuits", func(t *testing.T) {
		env, actor := newActor(t)
		rel, err := actor.compareLandingAncestry(context.Background(), env.gh, "abc", "abc")
		if err != nil || rel != github.CommitIdentical {
			t.Errorf("compare identical = (%q, %v), want identical", rel, err)
		}
		if calls, _, _, _ := env.ext.callSnapshot(); calls != 0 {
			t.Errorf("LocalCommitRelation calls = %d, want 0", calls)
		}
		if env.gh.compareCount() != 0 {
			t.Errorf("CompareCommits calls = %d, want 0", env.gh.compareCount())
		}
	})

	t.Run("local relation results", func(t *testing.T) {
		cases := []struct {
			name string
			rel  external.CommitRelation
			want github.CommitRelation
		}{
			{name: "identical", rel: external.CommitIdentical, want: github.CommitIdentical},
			{name: "ahead", rel: external.CommitAhead, want: github.CommitAhead},
			{name: "behind", rel: external.CommitBehind, want: github.CommitBehind},
			{name: "diverged", rel: external.CommitDiverged, want: github.CommitDiverged},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env, actor := newActor(t)
				env.ext.relation = tc.rel
				rel, err := actor.compareLandingAncestry(context.Background(), env.gh, "base", "head")
				if err != nil || rel != tc.want {
					t.Errorf("compare = (%q, %v), want %q", rel, err, tc.want)
				}
				calls, projectID, base, head := env.ext.callSnapshot()
				if calls != 1 || projectID != env.project.ID || base != "base" || head != "head" {
					t.Errorf("LocalCommitRelation calls=%d id=%d base=%q head=%q", calls, projectID, base, head)
				}
				if env.gh.compareCount() != 0 {
					t.Errorf("CompareCommits calls = %d, want 0", env.gh.compareCount())
				}
			})
		}
	})

	t.Run("local error falls back to compare", func(t *testing.T) {
		env, actor := newActor(t)
		env.ext.err = errors.New("external unavailable")
		env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
			if base != "base" || head != "head" {
				t.Errorf("CompareCommits args = %q/%q, want base/head", base, head)
			}
			return github.CommitBehind, nil
		})
		rel, err := actor.compareLandingAncestry(context.Background(), env.gh, "base", "head")
		if err != nil || rel != github.CommitBehind {
			t.Errorf("compare fallback = (%q, %v), want behind", rel, err)
		}
		if env.gh.compareCount() != 1 {
			t.Errorf("CompareCommits calls = %d, want 1", env.gh.compareCount())
		}
	})

	t.Run("nil external falls back to compare", func(t *testing.T) {
		env, actor := newActor(t)
		env.svc.external = nil
		env.gh.setCompareFn(func(context.Context, string, string) (github.CommitRelation, error) {
			return github.CommitAhead, nil
		})
		rel, err := actor.compareLandingAncestry(context.Background(), env.gh, "base", "head")
		if err != nil || rel != github.CommitAhead {
			t.Errorf("compare without external = (%q, %v), want ahead", rel, err)
		}
		if env.gh.compareCount() != 1 {
			t.Errorf("CompareCommits calls = %d, want 1", env.gh.compareCount())
		}
	})

	t.Run("both sources fail wraps local ancestry error", func(t *testing.T) {
		env, actor := newActor(t)
		env.ext.err = errors.New("external unavailable")
		env.gh.setCompareFn(func(context.Context, string, string) (github.CommitRelation, error) {
			return "", errors.New("compare boom")
		})
		_, err := actor.compareLandingAncestry(context.Background(), env.gh, "base", "head")
		if !errors.Is(err, errLocalAncestryUnavailable) || !strings.Contains(err.Error(), "compare boom") {
			t.Errorf("compare error = %v, want wrapped local ancestry error with compare boom", err)
		}
	})

	t.Run("local timeout does not call compare", func(t *testing.T) {
		env, actor := newActor(t)
		env.svc.judgmentTimeout = 20 * time.Millisecond
		env.ext.fn = func(ctx context.Context, _ external.ProjectID, _, _ string) (external.CommitRelation, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}
		started := time.Now()
		_, err := actor.compareLandingAncestry(context.Background(), env.gh, "base", "head")
		if !errors.Is(err, errLocalAncestryUnavailable) || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
			t.Errorf("local timeout error = %v, want wrapped deadline", err)
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Errorf("local timeout took %v, want bounded", elapsed)
		}
		if env.gh.compareCount() != 0 {
			t.Errorf("CompareCommits calls = %d, want 0 after judgment timeout", env.gh.compareCount())
		}
	})

	t.Run("compare timeout returns wrapped deadline", func(t *testing.T) {
		env, actor := newActor(t)
		env.svc.judgmentTimeout = 20 * time.Millisecond
		env.ext.err = errors.New("external unavailable")
		env.gh.setCompareFn(func(ctx context.Context, _, _ string) (github.CommitRelation, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		started := time.Now()
		_, err := actor.compareLandingAncestry(context.Background(), env.gh, "base", "head")
		if !errors.Is(err, errLocalAncestryUnavailable) || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
			t.Errorf("compare timeout error = %v, want wrapped deadline", err)
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Errorf("compare timeout took %v, want bounded", elapsed)
		}
	})

	t.Run("caller cancellation returns context error", func(t *testing.T) {
		env, actor := newActor(t)
		env.ext.fn = func(ctx context.Context, _ external.ProjectID, _, _ string) (external.CommitRelation, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(10 * time.Millisecond)
			cancel()
		}()
		_, err := actor.compareLandingAncestry(ctx, env.gh, "base", "head")
		if !errors.Is(err, context.Canceled) || errors.Is(err, errLocalAncestryUnavailable) {
			t.Errorf("canceled compare error = %v, want plain context.Canceled", err)
		}
		if env.gh.compareCount() != 0 {
			t.Errorf("CompareCommits calls = %d, want 0", env.gh.compareCount())
		}
	})

	t.Run("no local git subprocess usage", func(t *testing.T) {
		source, err := os.ReadFile("tick.go")
		if err != nil {
			t.Fatalf("reading tick.go: %v", err)
		}
		text := string(source)
		if !strings.Contains(text, "LocalCommitRelation") {
			t.Error("tick.go does not use LocalCommitRelation")
		}
		for _, forbidden := range []string{"os/exec", "exec.Command", "MERGE_TRAIN_GITHUB_TOKEN", "gh auth token"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("tick.go contains forbidden local process/token reference %q", forbidden)
			}
		}
	})
}

// TestTickBranchHeads checks branch head reads, updates, voiding, errors and
// unknown-landing branch changes.
func TestTickBranchHeads(t *testing.T) {
	t.Run("unchanged branches update target and preserve queue", func(t *testing.T) {
		env := newTickTestEnv(t)
		oldObserved := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "passed", nil)
		row := env.loadTarget("main")
		row.NextBase = seg2.Head
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("updating queued target: %v", err)
		}
		env.gh.setBranch(seg1.Branch, seg1.Head)
		env.gh.setBranch(seg2.Branch, seg2.Head)
		actor := env.ensureActor("main")

		changed, hookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now())
		if err != nil || hookErr != nil || len(changed) != 0 {
			t.Fatalf("tickBranchHeads = (%v, %v, %v), want no changes/errors", changed, hookErr, err)
		}
		got := env.loadTarget("main")
		if got.TargetHead != "head-0" || got.LastLandedHead != "head-0" || got.NextBase != seg2.Head {
			t.Errorf("target = %q/%q/%q, want head-0/head-0/%s", got.TargetHead, got.LastLandedHead, got.NextBase, seg2.Head)
		}
		if got.ObservedAt == nil || !got.ObservedAt.Equal(tickTestBase) || !got.Updated.Equal(tickTestBase) {
			t.Errorf("target timestamps = %v/%v, want %v", got.ObservedAt, got.Updated, tickTestBase)
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 2 || ids[0] != seg1.ID || ids[1] != seg2.ID {
			t.Errorf("open ids = %v, want [%d %d]", ids, seg1.ID, seg2.ID)
		}
		wantCalls := []string{seg1.Branch, seg2.Branch}
		calls := env.gh.branchHeads()
		if len(calls) != len(wantCalls) || calls[0] != wantCalls[0] || calls[1] != wantCalls[1] {
			t.Errorf("BranchHead calls = %v, want %v", calls, wantCalls)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("changed branch voids mismatch and successors", func(t *testing.T) {
		env := newTickTestEnv(t)
		oldObserved := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
		checkPR := 504
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &checkPR)
		run := env.seedRun(seg2.ID, 905)
		seg3 := env.seedSegment("main", "train/main/3", "base-3", "seg-head-3", "passed", nil)
		env.gh.setBranch(seg1.Branch, seg1.Head)
		env.gh.setBranch(seg2.Branch, "changed-seg-head")
		env.gh.setBranch(seg3.Branch, seg3.Head)
		hooks := &tickTestVoidHooks{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		actor := env.ensureActor("main")

		changed, hookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now())
		if err != nil || hookErr != nil || len(changed) != 0 {
			t.Fatalf("tickBranchHeads = (%v, %v, %v)", changed, hookErr, err)
		}
		row := env.loadTarget("main")
		if row.TargetHead != "head-0" || row.LastLandedHead != "head-0" || row.NextBase != seg1.Head {
			t.Errorf("target = %q/%q/%q, want head-0/head-0/%s", row.TargetHead, row.LastLandedHead, row.NextBase, seg1.Head)
		}
		if row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) || !row.Updated.Equal(tickTestBase) {
			t.Errorf("target timestamps = %v/%v, want %v", row.ObservedAt, row.Updated, tickTestBase)
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 1 || ids[0] != seg1.ID {
			t.Errorf("open ids = %v, want [%d]", ids, seg1.ID)
		}
		wantCalls := []string{seg1.Branch, seg2.Branch}
		calls := env.gh.branchHeads()
		if len(calls) != len(wantCalls) || calls[0] != wantCalls[0] || calls[1] != wantCalls[1] {
			t.Errorf("BranchHead calls = %v, want %v", calls, wantCalls)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "segment_voided" {
			t.Fatalf("events = %+v, want two segment_voided", events)
		}
		if events[0].SegmentID != seg2.ID || events[0].Reason != "branch_changed" || events[0].NextBase != seg1.Head ||
			events[1].SegmentID != seg3.ID || events[1].Reason != "superseded" || events[1].NextBase != seg1.Head {
			t.Errorf("void events = %+v", events)
		}
		actions := env.actions("main")
		if len(actions) != 2 || actions[0].Kind != actionKindCloseCheckRequest || actions[1].Kind != actionKindCancelRun {
			t.Fatalf("actions = %+v", actions)
		}
		var closeIntent closeCheckRequestIntent
		if err := json.Unmarshal([]byte(actions[0].Intent), &closeIntent); err != nil || closeIntent.Number != checkPR {
			t.Errorf("close intent = %+v err=%v", closeIntent, err)
		}
		var cancelIntent cancelRunIntent
		if err := json.Unmarshal([]byte(actions[1].Intent), &cancelIntent); err != nil || cancelIntent.RunID != run.GitHubRunID {
			t.Errorf("cancel intent = %+v err=%v", cancelIntent, err)
		}
		if hookCalls := hooks.snapshot(); len(hookCalls) != 2 || hookCalls[0].kind != "segments" || hookCalls[1].kind != "actions" {
			t.Errorf("void hook calls = %+v", hookCalls)
		}
	})

	t.Run("missing branch falls back to target head", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		checkPR := 506
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "checking", &checkPR)
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "accepted", nil)
		env.gh.setBranch(seg2.Branch, seg2.Head)
		actor := env.ensureActor("main")

		if _, _, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now()); err != nil {
			t.Fatalf("tickBranchHeads: %v", err)
		}
		row := env.loadTarget("main")
		if row.TargetHead != "head-0" || row.LastLandedHead != "head-0" || row.NextBase != "head-0" {
			t.Errorf("target = %q/%q/%q, want head-0", row.TargetHead, row.LastLandedHead, row.NextBase)
		}
		calls := env.gh.branchHeads()
		if len(calls) != 1 || calls[0] != seg1.Branch {
			t.Errorf("BranchHead calls = %v, want [%s]", calls, seg1.Branch)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Reason != "branch_changed" || events[1].Reason != "superseded" ||
			events[0].NextBase != "head-0" || events[1].NextBase != "head-0" {
			t.Errorf("events = %+v", events)
		}
		if events[0].SegmentID != seg1.ID || events[1].SegmentID != seg2.ID {
			t.Errorf("voided segment ids = %d/%d, want %d/%d", events[0].SegmentID, events[1].SegmentID, seg1.ID, seg2.ID)
		}
		if actions := env.actions("main"); len(actions) != 1 || actions[0].Kind != actionKindCloseCheckRequest {
			t.Errorf("actions = %+v, want one close_check_request", actions)
		}
	})

	t.Run("unknown landing branch change reports changed without voiding", func(t *testing.T) {
		cases := []struct {
			name    string
			missing bool
		}{
			{name: "changed"},
			{name: "missing", missing: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newTickTestEnv(t)
				env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
				seg := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "passed", nil)
				env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
				if !tc.missing {
					env.gh.setBranch(seg.Branch, "changed-head")
				}
				actor := env.ensureActor("main")
				changed, hookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now())
				if err != nil || hookErr != nil {
					t.Fatalf("tickBranchHeads = (%v, %v), want no error", hookErr, err)
				}
				if len(changed) != 1 || changed[0] != seg.ID {
					t.Errorf("changed = %v, want [%d]", changed, seg.ID)
				}
				if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
					t.Errorf("segment = %+v, want passed", got)
				}
				if events := env.events("main"); len(events) != 0 {
					t.Errorf("events = %+v, want none", events)
				}
				row := env.loadTarget("main")
				if row.TargetHead != "head-0" || row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) ||
					!row.Updated.Equal(tickTestBase) {
					t.Errorf("target = %+v", row)
				}
			})
		}
	})

	t.Run("branch head error maps and keeps state", func(t *testing.T) {
		env := newTickTestEnv(t)
		oldObserved := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", nil)
		env.gh.setBranch(seg1.Branch, seg1.Head)
		env.gh.setBranchError(seg2.Branch, &github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})
		actor := env.ensureActor("main")

		_, _, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now())
		tickTestRequireProblem(t, err, http.StatusBadGateway, string(apperr.AuthError))
		row := env.loadTarget("main")
		if row.TargetHead != "head-0" || row.NextBase != "head-0" || row.ObservedAt == nil ||
			!row.ObservedAt.Equal(oldObserved) || !row.Updated.Equal(oldObserved) {
			t.Errorf("target changed on branch head error: %+v", row)
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 2 {
			t.Errorf("open ids = %v, want both segments", ids)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		if len(env.gh.branchHeads()) != 2 {
			t.Errorf("BranchHead calls = %v, want two reads", env.gh.branchHeads())
		}

		env.gh.setBranchError(seg1.Branch, context.Canceled)
		if _, _, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now()); !errors.Is(err, context.Canceled) {
			t.Errorf("context canceled branch error = %v, want context.Canceled", err)
		}
	})

	t.Run("hook error returned without rollback", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		pr1 := 512
		pr2 := 513
		seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", &pr1)
		seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &pr2)
		env.gh.setBranch(seg1.Branch, "different-head-1")
		env.gh.setBranch(seg2.Branch, seg2.Head)
		hookErr := errors.New("segments hook failed")
		hooks := &tickTestVoidHooks{segmentErr: hookErr}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		actor := env.ensureActor("main")

		_, gotHookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "head-0", env.clk.Now())
		if err != nil {
			t.Fatalf("tickBranchHeads error = %v, want nil", err)
		}
		if !errors.Is(gotHookErr, hookErr) {
			t.Fatalf("hook error = %v, want %v", gotHookErr, hookErr)
		}
		if got := env.loadSegment(seg1.ID); got.State != "voided" {
			t.Errorf("segment = %+v, want voided", got)
		}
		if ids := env.openSegmentIDs("main"); len(ids) != 0 {
			t.Errorf("open ids = %v, want none", ids)
		}
		if events := env.events("main"); len(events) != 2 {
			t.Errorf("events = %+v, want two", events)
		}
		if calls := hooks.snapshot(); len(calls) != 2 {
			t.Errorf("hook calls = %+v, want both segments and actions", calls)
		}
	})
}

// TestTickStaleLandIntent checks finishStaleLandIntents ends later, landed and
// unparseable intents while keeping the active first-passed intent.
func TestTickStaleLandIntent(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
	row := env.loadTarget("main")
	row.NextBase = "head-2"
	if err := env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("updating target: %v", err)
	}
	seg1 := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	seg2 := env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
	activeID := env.seedLandAction(seg1, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
	staleID := env.seedLandAction(seg2, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
	unparseableID := env.seedAction("main", actionKindLand, "{not-json", string(actionPending), "", tickTestBase.Add(-time.Minute))
	nonLandID := env.seedAction("main", actionKindCancelRun, `{"run_id":1}`, string(actionPending), "", tickTestBase.Add(-time.Minute))
	ended := tickTestBase.Add(-time.Second)
	landedSeg := segmentRow{
		Repo:        env.repo,
		Target:      "main",
		Branch:      "train/main/old",
		Kind:        "segment",
		Base:        "base-0",
		Head:        "old-head",
		RequestedBy: "tester",
		State:       "landed",
		AcceptedAt:  tickTestBase.Add(-time.Minute),
		Ended:       &ended,
	}
	if err := env.svc.store.insertSegment(env.db, &landedSeg); err != nil {
		t.Fatalf("inserting landed segment: %v", err)
	}
	rawIntent, _ := json.Marshal(actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: landedSeg.ID,
		Branch: landedSeg.Branch, Base: landedSeg.Base, Head: landedSeg.Head, SHA: landedSeg.Head,
	})
	landedIntentID := env.seedAction("main", actionKindLand, string(rawIntent), string(actionPending), "", tickTestBase.Add(-time.Minute))
	rawNoHead, _ := json.Marshal(actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: landedSeg.ID,
	})
	landedNoHeadID := env.seedAction("main", actionKindLand, string(rawNoHead), string(actionPending), "", tickTestBase.Add(-time.Minute))
	// A same-id action in another project must remain untouched.
	foreignID, err := env.svc.store.insertAction(env.db, actionRow{
		Repo:    "project:999",
		Target:  "main",
		Kind:    actionKindLand,
		Intent:  string(rawIntent),
		Status:  string(actionPending),
		Created: tickTestBase.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("inserting foreign action: %v", err)
	}
	actor := env.ensureActor("main")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := actor.finishStaleLandIntents(ctx); err != nil {
		t.Fatalf("finishStaleLandIntents: %v", err)
	}

	if active := env.loadAction(activeID); active.Status != string(actionPending) || active.Finished != nil {
		t.Errorf("active land intent = %+v, want pending", active)
	}
	if stale := env.loadAction(staleID); stale.Status != string(actionFailed) {
		t.Fatalf("stale land intent status = %q, want failed", stale.Status)
	} else if res := decodeActionResult(stale.Result); res.ErrorKind != "segment-ended" {
		t.Errorf("stale result = %+v, want segment-ended", res)
	}
	if bad := env.loadAction(unparseableID); bad.Status != string(actionFailed) {
		t.Fatalf("unparseable land intent status = %q, want failed", bad.Status)
	} else if res := decodeActionResult(bad.Result); res.ErrorKind != "segment-ended" {
		t.Errorf("unparseable result = %+v, want segment-ended", res)
	}
	if nonLand := env.loadAction(nonLandID); nonLand.Status != string(actionPending) {
		t.Errorf("non-land action = %+v, want pending", nonLand)
	}
	if landed := env.loadAction(landedIntentID); landed.Status != string(actionDone) {
		t.Fatalf("landed intent status = %q, want done", landed.Status)
	} else if res := decodeActionResult(landed.Result); res.HeadSHA != "old-head" {
		t.Errorf("landed result = %+v, want head_sha old-head", res)
	}
	if noHead := env.loadAction(landedNoHeadID); noHead.Status != string(actionDone) {
		t.Fatalf("landed fallback intent status = %q, want done", noHead.Status)
	} else if res := decodeActionResult(noHead.Result); res.HeadSHA != landedSeg.Head {
		t.Errorf("landed fallback result = %+v, want head_sha %s", res, landedSeg.Head)
	}
	var foreign actionRow
	if err := env.db.Table("train_actions").Where("id = ? AND repo = ?", foreignID, "project:999").Take(&foreign).Error; err != nil {
		t.Fatalf("loading foreign action: %v", err)
	}
	if foreign.Status != string(actionPending) || foreign.Finished != nil {
		t.Errorf("foreign action changed: %+v", foreign)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
}

// TestTickProjectIsolation checks two Services sharing a database keep tick
// state, events, actions and branch tracking scoped to their own project.
func TestTickProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newTickTestEnvWithProject(t, db, external.Project{ID: 7, Name: "acme/a", Target: "main"})
	envB := newTickTestEnvWithProject(t, db, external.Project{ID: 8, Name: "acme/b", Target: "main"})
	oldObserved := tickTestBase.Add(-time.Hour)
	envA.seedBaselineTarget("main", "head-0", oldObserved)
	envB.seedBaselineTarget("main", "head-b", oldObserved)
	segA := envA.seedSegment("main", "train/a/1", "base-a", "seg-a", "accepted", nil)
	segB := envB.seedSegment("main", "train/b/1", "base-b", "seg-b", "accepted", nil)
	envA.gh.setBranch("main", "new-a")
	envA.gh.setBranch(segA.Branch, segA.Head)
	envB.gh.setBranch("main", "new-b")
	envB.gh.setBranch(segB.Branch, segB.Head)

	if err := envA.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("envA TickNow: %v", err)
	}
	if rowB := envB.loadTarget("main"); rowB.TargetHead != "head-b" || rowB.InvalidAt != nil {
		t.Errorf("project B target changed by project A: %+v", rowB)
	}
	if got := envB.loadSegment(segB.ID); got.State != "accepted" || got.Ended != nil {
		t.Errorf("project B segment changed by project A: %+v", got)
	}
	if events := envB.events("main"); len(events) != 0 {
		t.Errorf("project B events = %+v, want none", events)
	}
	if actions := envB.actions("main"); len(actions) != 0 {
		t.Errorf("project B actions = %+v, want none", actions)
	}
	if len(envB.gh.branchHeads()) != 0 {
		t.Errorf("project B GitHub called by project A: %v", envB.gh.branchHeads())
	}
	if rowA := envA.loadTarget("main"); rowA.TargetHead != "new-a" || rowA.InvalidAt != nil {
		t.Errorf("project A target = %+v, want new-a", rowA)
	}
	if got := envA.loadSegment(segA.ID); got.State != "voided" {
		t.Errorf("project A segment = %+v, want voided", got)
	}
	if len(envA.events("main")) != 2 {
		t.Errorf("project A events = %+v, want two", envA.events("main"))
	}

	if err := envB.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("envB TickNow: %v", err)
	}
	if rowB := envB.loadTarget("main"); rowB.TargetHead != "new-b" {
		t.Errorf("project B target = %+v, want new-b", rowB)
	}
	if got := envB.loadSegment(segB.ID); got.State != "voided" {
		t.Errorf("project B segment = %+v, want voided", got)
	}
	if len(envA.events("main")) != 2 {
		t.Errorf("project A events changed after project B tick: %+v", envA.events("main"))
	}
	if rowA := envA.loadTarget("main"); rowA.TargetHead != "new-a" {
		t.Errorf("project A target changed after project B tick: %+v", rowA)
	}
}

// TestTickEventTimesSampledAtCommit checks observed_at uses read time while
// target updates and events use commit time, including missing targets.
func TestTickEventTimesSampledAtCommit(t *testing.T) {
	const advance = time.Minute
	oldObserved := tickTestBase.Add(-time.Hour)

	t.Run("branch head advanced during read", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg := env.seedSegment("main", "train/main/time-branch", "base-time", "seg-head-time", "accepted", nil)
		env.gh.setBranch("main", "head-0")
		env.gh.setBranch(seg.Branch, seg.Head)
		env.svc.tickExtension = &tickTestExtension{}
		commitAt := tickTestBase.Add(advance)
		var advanced sync.Once
		env.gh.setBranchHook(func(_ context.Context, branch string) (string, error, bool) {
			if branch == seg.Branch {
				advanced.Do(func() { env.clk.Advance(advance) })
				return "changed-head", nil, true
			}
			return "", nil, false
		})
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) {
			t.Errorf("observed_at = %v, want tick start %v", row.ObservedAt, tickTestBase)
		}
		if !row.Updated.Equal(commitAt) {
			t.Errorf("updated = %v, want commit time %v", row.Updated, commitAt)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "voided" || got.Ended == nil || !got.Ended.Equal(commitAt) {
			t.Errorf("segment = state %q ended %v, want voided at %v", got.State, got.Ended, commitAt)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_voided" || !events[0].At.Equal(commitAt) {
			t.Errorf("events = %+v, want segment_voided at %v", events, commitAt)
		}
	})

	t.Run("target head externally changed during read", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		seg := env.seedSegment("main", "train/main/time-external", "base-time", "seg-head-ext", "accepted", nil)
		env.gh.setBranch(seg.Branch, seg.Head)
		env.svc.tickExtension = &tickTestExtension{}
		commitAt := tickTestBase.Add(advance)
		var advanced sync.Once
		env.gh.setBranchHook(func(_ context.Context, branch string) (string, error, bool) {
			if branch == "main" {
				advanced.Do(func() { env.clk.Advance(advance) })
				return "new-head", nil, true
			}
			return "", nil, false
		})
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.ObservedAt == nil || !row.ObservedAt.Equal(tickTestBase) || !row.Updated.Equal(commitAt) {
			t.Errorf("target observed=%v updated=%v, want observed %v updated %v", row.ObservedAt, row.Updated, tickTestBase, commitAt)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_changed_externally" {
			t.Fatalf("events = %+v, want voided then target_changed_externally", events)
		}
		for i, event := range events {
			if !event.At.Equal(commitAt) {
				t.Errorf("event %d at = %v, want %v", i, event.At, commitAt)
			}
		}
	})

	t.Run("target head branch missing during read", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "head-0", oldObserved)
		env.svc.tickExtension = &tickTestExtension{}
		commitAt := tickTestBase.Add(advance)
		var advanced sync.Once
		env.gh.setBranchHook(func(_ context.Context, branch string) (string, error, bool) {
			if branch == "main" {
				advanced.Do(func() { env.clk.Advance(advance) })
				return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch main not found"}, true
			}
			return "", nil, false
		})
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		row := env.loadTarget("main")
		if row.InvalidAt == nil || !row.InvalidAt.Equal(commitAt) || !row.Updated.Equal(commitAt) {
			t.Errorf("target invalid_at=%v updated=%v, want %v", row.InvalidAt, row.Updated, commitAt)
		}
		if row.ObservedAt == nil || !row.ObservedAt.Equal(oldObserved) {
			t.Errorf("observed_at = %v, want unchanged %v", row.ObservedAt, oldObserved)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_missing" || !events[0].At.Equal(commitAt) {
			t.Errorf("events = %+v, want target_missing at %v", events, commitAt)
		}
	})

	t.Run("observed_at keeps later landing value", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(oldObserved), nil)
		seg := env.seedSegment("main", "train/main/landed-time", "base-0", "head-1", "passed", nil)
		env.gh.setBranch("main", seg.Head)
		env.gh.setBranch(seg.Branch, seg.Head)
		var advanced sync.Once
		env.gh.setBranchHook(func(_ context.Context, branch string) (string, error, bool) {
			if branch == "main" {
				advanced.Do(func() { env.clk.Advance(10 * time.Second) })
			}
			return "", nil, false
		})
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		landedAt := tickTestBase.Add(10 * time.Second)
		got := env.loadSegment(seg.ID)
		if got.State != "landed" || got.Ended == nil || !got.Ended.Equal(landedAt) {
			t.Errorf("segment = state %q ended %v, want landed at %v", got.State, got.Ended, landedAt)
		}
		row := env.loadTarget("main")
		if row.ObservedAt == nil || !row.ObservedAt.Equal(landedAt) || !row.Updated.Equal(landedAt) {
			t.Errorf("target observed=%v updated=%v, want %v", row.ObservedAt, row.Updated, landedAt)
		}
	})

	t.Run("judgment timeout stops within wait", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.judgmentTimeout = 20 * time.Millisecond
		env.ext.err = errLocalAncestryUnavailable
		env.seedBaselineTarget("main", "base-0", oldObserved)
		seg := env.seedSegment("main", "train/main/timeout", "base-0", "head-1", "passed", nil)
		env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
		env.gh.setBranch("main", "observed-head")
		env.gh.setCompareFn(func(ctx context.Context, _, _ string) (github.CommitRelation, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		started := time.Now()
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Errorf("tick took %v, want bounded by judgment timeout", elapsed)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" {
			t.Errorf("segment = %q, want passed", got.State)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("landed fallback releases arbiter and kicks action", func(t *testing.T) {
		env := newTickTestEnv(t)
		arb := &tickTestArbiter{}
		act := &tickTestAction{}
		env.svc.arb = arb
		env.svc.act = act
		env.svc.landedHook = nil
		if err := env.svc.runLandedHook(context.Background(), "main", 42); err != nil {
			t.Fatalf("runLandedHook: %v", err)
		}
		arb.mu.Lock()
		releases := append([]int(nil), arb.releases...)
		arb.mu.Unlock()
		act.mu.Lock()
		kicks := act.kick
		act.mu.Unlock()
		if len(releases) != 1 || releases[0] != 42 || kicks != 1 {
			t.Errorf("fallback hook releases=%v kicks=%d, want [42]/1", releases, kicks)
		}
	})
}

// TestTickJudgeTargetHeadContextCancel checks a canceled caller context stops
// judgment before committing any external change.
func TestTickJudgeTargetHeadContextCancel(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
	seg := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
	env.gh.setBranch("main", "new-head")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	actor := env.ensureActor("main")
	if _, err := actor.judgeTargetHead(ctx, env.gh, "new-head", env.clk.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("judgeTargetHead canceled error = %v, want context.Canceled", err)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
	if got := env.loadSegment(seg.ID); got.State != "accepted" {
		t.Errorf("segment = %+v, want accepted", got)
	}
	if row := env.loadTarget("main"); row.TargetHead != "head-0" || row.LastLandedHead != "head-0" {
		t.Errorf("target changed on canceled judgment: %+v", row)
	}
}
