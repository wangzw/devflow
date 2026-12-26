package train

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

var lcBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type lcClock struct {
	now time.Time
}

func (c *lcClock) Now() time.Time { return c.now }

func (*lcClock) After(time.Duration) <-chan time.Time { return nil }

type lcGitHub struct {
	github.Client

	mu             sync.Mutex
	required       map[string]github.RequiredChecks
	requiredErr    error
	checkRuns      map[string][]github.CheckRun
	statuses       map[string][]github.CommitStatus
	workflowRuns   map[string][]github.WorkflowRun
	jobs           map[int64][]github.Job
	logs           map[int64]string
	ensureErr      error
	ensureCalls    int
	ensureRequests []github.CheckRequest
	findErr        error
	findFound      bool
	findRef        github.CheckRequestRef
	findCalls      int
	findRequests   []lcFindRequest
}

type lcFindRequest struct {
	headBranch string
	baseBranch string
}

func newLCGitHub() *lcGitHub {
	return &lcGitHub{
		required:     make(map[string]github.RequiredChecks),
		checkRuns:    make(map[string][]github.CheckRun),
		statuses:     make(map[string][]github.CommitStatus),
		workflowRuns: make(map[string][]github.WorkflowRun),
		jobs:         make(map[int64][]github.Job),
		logs:         make(map[int64]string),
	}
}

func (g *lcGitHub) setRequired(target string, checks ...github.RequiredCheck) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.required[target] = github.RequiredChecks{Checks: append([]github.RequiredCheck(nil), checks...)}
}

func (g *lcGitHub) setCheckRuns(sha string, runs ...github.CheckRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkRuns[sha] = append([]github.CheckRun(nil), runs...)
}

func (g *lcGitHub) setWorkflowRuns(sha string, runs ...github.WorkflowRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workflowRuns[sha] = append([]github.WorkflowRun(nil), runs...)
}

func (g *lcGitHub) setJobs(runID int64, jobs ...github.Job) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobs[runID] = append([]github.Job(nil), jobs...)
}

func (g *lcGitHub) setEnsureError(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureErr = err
}

func (g *lcGitHub) ensureSnapshot() (int, []github.CheckRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ensureCalls, append([]github.CheckRequest(nil), g.ensureRequests...)
}

func (g *lcGitHub) setFindResult(ref github.CheckRequestRef, found bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.findRef = ref
	g.findFound = found
}

func (g *lcGitHub) setFindError(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.findErr = err
}

func (g *lcGitHub) findSnapshot() (int, []lcFindRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.findCalls, append([]lcFindRequest(nil), g.findRequests...)
}

func (g *lcGitHub) RequiredChecks(ctx context.Context, target string) (github.RequiredChecks, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requiredErr != nil {
		return github.RequiredChecks{}, g.requiredErr
	}
	return g.required[target], nil
}

func (g *lcGitHub) CheckRuns(ctx context.Context, sha string, _ github.CheckFilter) ([]github.CheckRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]github.CheckRun(nil), g.checkRuns[sha]...), nil
}

func (g *lcGitHub) CommitStatuses(ctx context.Context, sha string, _ []string) ([]github.CommitStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]github.CommitStatus(nil), g.statuses[sha]...), nil
}

func (g *lcGitHub) WorkflowRuns(ctx context.Context, sha string, _ github.RunFilter) ([]github.WorkflowRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]github.WorkflowRun(nil), g.workflowRuns[sha]...), nil
}

func (g *lcGitHub) RunJobs(ctx context.Context, runID int64) ([]github.Job, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]github.Job(nil), g.jobs[runID]...), nil
}

func (g *lcGitHub) JobLog(ctx context.Context, jobID int64, _ int64) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.logs[jobID], nil
}

func (g *lcGitHub) FindCheckRequest(ctx context.Context, headBranch, baseBranch string) (github.CheckRequestRef, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.findCalls++
	g.findRequests = append(g.findRequests, lcFindRequest{headBranch: headBranch, baseBranch: baseBranch})
	if g.findErr != nil {
		return github.CheckRequestRef{}, false, g.findErr
	}
	return g.findRef, g.findFound, nil
}

func (g *lcGitHub) EnsureCheckRequest(ctx context.Context, req github.CheckRequest) (github.CheckRequestRef, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureCalls++
	g.ensureRequests = append(g.ensureRequests, req)
	if g.ensureErr != nil {
		return github.CheckRequestRef{}, g.ensureErr
	}
	head := req.HeadSHA
	return github.CheckRequestRef{Number: 101, URL: "https://example.test/pr/101", HeadSHA: head}, nil
}

type lcObservedJobs struct {
	target    string
	segmentID int64
	runID     int64
	jobs      []github.Job
	now       time.Time
}

type lcRelease struct {
	target    string
	segmentID int
}

type lcArbiter struct {
	mu            sync.Mutex
	labels        []string
	admissions    []admission
	submitted     []segmentCandidate
	observed      []lcObservedJobs
	releases      []lcRelease
	expired       []segmentCandidate
	reconciled    []int
	tracks        map[int64]bool
	reconcileErr  error
	resourceBlock func(segmentRow) (bool, string)
}

func newLCArbiter() *lcArbiter {
	return &lcArbiter{tracks: make(map[int64]bool)}
}

func (a *lcArbiter) Submit(candidate segmentCandidate) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.submitted = append(a.submitted, candidate)
}

func (a *lcArbiter) Admit(time.Time) []admission {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]admission(nil), a.admissions...)
}

func (a *lcArbiter) ObserveJobs(target string, segmentID, runID int64, jobs []github.Job, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.observed = append(a.observed, lcObservedJobs{target: target, segmentID: segmentID, runID: runID, jobs: append([]github.Job(nil), jobs...), now: now})
}

func (a *lcArbiter) RestoreReservation(string, int, string, time.Time, map[string]int, time.Time) {}

func (a *lcArbiter) ReconcileExpired(target string, candidates []segmentCandidate, now func() time.Time, active func(int) (bool, error)) error {
	a.mu.Lock()
	err := a.reconcileErr
	a.mu.Unlock()
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		ok, activeErr := active(candidate.SegmentID)
		if activeErr != nil {
			return activeErr
		}
		a.mu.Lock()
		a.reconciled = append(a.reconciled, candidate.SegmentID)
		if !ok {
			a.releases = append(a.releases, lcRelease{target: target, segmentID: candidate.SegmentID})
		}
		a.mu.Unlock()
	}
	return nil
}

func (a *lcArbiter) ExpiredCandidates(string) []segmentCandidate {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]segmentCandidate(nil), a.expired...)
}

func (a *lcArbiter) Release(target string, segmentID int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.releases = append(a.releases, lcRelease{target: target, segmentID: segmentID})
}

func (a *lcArbiter) ExpirePending(time.Time, time.Duration) []segmentCandidate { return nil }

func (a *lcArbiter) Rebuild([]reservationSeed, capacitySnapshot) {}

func (a *lcArbiter) UpdateSnapshot(capacitySnapshot) {}

func (a *lcArbiter) ResourceView() map[string]ResourceSnapshot { return nil }

func (a *lcArbiter) resourceBlocked(seg segmentRow) (bool, string) {
	if a.resourceBlock != nil {
		return a.resourceBlock(seg)
	}
	return false, ""
}

func (a *lcArbiter) cleanupTarget(string) {}

func (a *lcArbiter) queuedCount() int { return 0 }

func (a *lcArbiter) TracksSegment(_ string, segmentID int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tracks[int64(segmentID)]
}

func (a *lcArbiter) SelfHostedLabels() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.labels...)
}

func (a *lcArbiter) releaseSnapshot() []lcRelease {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]lcRelease(nil), a.releases...)
}

func (a *lcArbiter) submittedSnapshot() []segmentCandidate {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]segmentCandidate(nil), a.submitted...)
}

func (a *lcArbiter) observedSnapshot() []lcObservedJobs {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]lcObservedJobs(nil), a.observed...)
}

type lcEnqueuedAction struct {
	repo    string
	intent  actionIntent
	created time.Time
}

type lcActionRuntime struct {
	mu             sync.Mutex
	store          *store
	nextID         int64
	enqueued       []lcEnqueuedAction
	kicks          int
	handlers       map[string]actionHandler
	pendingResults map[int64]actionResult
}

func newLCActionRuntime(st *store) *lcActionRuntime {
	return &lcActionRuntime{store: st, handlers: make(map[string]actionHandler), pendingResults: make(map[int64]actionResult)}
}

func (*lcActionRuntime) Start(context.Context) error    { return nil }
func (*lcActionRuntime) Stop(context.Context) error     { return nil }
func (*lcActionRuntime) WaitIdle(context.Context) error { return nil }

func (a *lcActionRuntime) Enqueue(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent) (int64, error) {
	return a.enqueueAction(ctx, tx, repo, intent, lcBaseTime)
}

func (a *lcActionRuntime) enqueueAction(_ context.Context, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error) {
	raw, err := json.Marshal(intent)
	if err != nil {
		return 0, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.store != nil {
		id, err := a.store.insertAction(tx, actionRow{
			Repo:    repo,
			Target:  intent.Target,
			Kind:    intent.Kind,
			Intent:  string(raw),
			Status:  string(actionPending),
			Created: created,
		})
		if err != nil {
			return 0, err
		}
		a.nextID = id
		a.enqueued = append(a.enqueued, lcEnqueuedAction{repo: repo, intent: intent, created: created})
		return id, nil
	}
	a.nextID++
	a.enqueued = append(a.enqueued, lcEnqueuedAction{repo: repo, intent: intent, created: created})
	return a.nextID, nil
}

func (a *lcActionRuntime) Register(kind string, h actionHandler) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handlers[kind] = h
}

func (a *lcActionRuntime) Kick() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.kicks++
}

func (*lcActionRuntime) ReconcilePending(context.Context) error { return nil }

func (a *lcActionRuntime) writePendingResult(_ context.Context, id int64, res actionResult) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pendingResults[id] = res
	return nil
}

func (a *lcActionRuntime) enqueuedSnapshot() []lcEnqueuedAction {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]lcEnqueuedAction(nil), a.enqueued...)
}

func (a *lcActionRuntime) kickCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kicks
}

type lcEnv struct {
	t      *testing.T
	svc    *Service
	db     *gorm.DB
	st     *store
	gh     *lcGitHub
	clk    *lcClock
	cfg    Config
	repo   string
	target string
	now    time.Time
	arb    *lcArbiter
	act    *lcActionRuntime
	actor  *targetActor
}

func newLCEnv(t *testing.T, mutate func(*Config, *lcGitHub)) *lcEnv {
	t.Helper()
	return newLCEnvWith(t, 7, mutate, newStoreTestDB(t))
}

func newLCEnvWith(t *testing.T, projectID external.ProjectID, mutate func(*Config, *lcGitHub), db *gorm.DB) *lcEnv {
	t.Helper()
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "release"}
	gh := newLCGitHub()
	if mutate != nil {
		mutate(&cfg, gh)
	}
	clk := &lcClock{now: lcBaseTime}
	var svc *Service
	withIsolatedRuntimeSeams(t, func() {
		var err error
		svc, err = New(Options{
			Project: external.Project{ID: projectID, Name: "acme/app", Target: "main"},
			Config:  cfg,
			DB:      db,
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Clock:   clk,
			GitHub:  gh,
		})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
	})
	arb := newLCArbiter()
	act := newLCActionRuntime(svc.store)
	svc.arb = arb
	svc.act = act
	actor, err := svc.ensureActor(cfg.DefaultTarget)
	if err != nil {
		t.Fatalf("ensureActor: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	return &lcEnv{
		t:      t,
		svc:    svc,
		db:     db,
		st:     svc.store,
		gh:     gh,
		clk:    clk,
		cfg:    cfg,
		repo:   svc.repoKey(),
		target: cfg.DefaultTarget,
		now:    lcBaseTime,
		arb:    arb,
		act:    act,
		actor:  actor,
	}
}

func (e *lcEnv) seedTarget(mutate func(*targetRow)) targetRow {
	e.t.Helper()
	row := targetRow{
		Repo:           e.repo,
		Target:         e.target,
		TargetHead:     "target-head",
		NextBase:       "target-head",
		LastLandedHead: "target-head",
		ObservedAt:     lcTimePtr(e.now),
		Updated:        e.now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := e.st.createTarget(e.db, row); err != nil {
		e.t.Fatalf("createTarget: %v", err)
	}
	return row
}

func lcTimePtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func (e *lcEnv) seedSegment(branch, head, kind, state string, checkPR *int, mutate func(*segmentRow)) segmentRow {
	e.t.Helper()
	row := segmentRow{
		Repo:        e.repo,
		Target:      e.target,
		Branch:      branch,
		Kind:        kind,
		Base:        "base-" + branch,
		Head:        head,
		RequestedBy: "tester",
		State:       state,
		CheckPR:     checkPR,
		AcceptedAt:  e.now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := e.st.insertSegment(e.db, &row); err != nil {
		e.t.Fatalf("insertSegment: %v", err)
	}
	return row
}

func (e *lcEnv) tickState() *tickState {
	open, err := e.st.openSegments(e.db, e.repo, e.target)
	if err != nil {
		e.t.Fatalf("openSegments: %v", err)
	}
	row, _, err := e.st.targetByKey(e.db, e.repo, e.target)
	if err != nil {
		e.t.Fatalf("targetByKey: %v", err)
	}
	return &tickState{Target: row, Open: open, At: e.now, ObservedAt: e.now}
}

func (e *lcEnv) pollChecks() error {
	return stagePollChecks(context.Background(), e.svc, e.arb, e.act, e.actor, e.tickState(), e.now)
}

func (e *lcEnv) schedule() error {
	return stageSchedule(context.Background(), e.svc, e.arb, e.act, e.actor, e.tickState(), e.now)
}

func (e *lcEnv) segment(id int64) segmentRow {
	e.t.Helper()
	row, found, err := e.st.segmentByID(e.db, e.repo, id)
	if err != nil || !found {
		e.t.Fatalf("segmentByID(%d): found=%v err=%v", id, found, err)
	}
	return row
}

func (e *lcEnv) events() []Event {
	e.t.Helper()
	events, err := e.st.eventsAfter(e.db, e.repo, e.target, 0, 0, 0)
	if err != nil {
		e.t.Fatalf("eventsAfter: %v", err)
	}
	return events
}

func (e *lcEnv) runs(segID int64) []runRow {
	e.t.Helper()
	rows, err := e.st.runsForSegment(e.db, e.repo, segID)
	if err != nil {
		e.t.Fatalf("runsForSegment: %v", err)
	}
	return rows
}

func (e *lcEnv) failures(segID int64) []failureRecord {
	e.t.Helper()
	rows, err := e.st.failuresForSegment(e.db, e.repo, segID)
	if err != nil {
		e.t.Fatalf("failuresForSegment: %v", err)
	}
	return rows
}

func (e *lcEnv) actions() []actionRow {
	e.t.Helper()
	var rows []actionRow
	if err := e.db.Table("train_actions").Where("repo = ?", e.repo).Order("id ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("listing actions: %v", err)
	}
	return rows
}

func lcEventTypes(events []Event) []string {
	out := make([]string, len(events))
	for i, ev := range events {
		out[i] = ev.Type
	}
	return out
}

func lcSuccessfulRun(seg segmentRow, pr int, started, ended time.Time) github.WorkflowRun {
	return github.WorkflowRun{
		ID:           900,
		Name:         "ci",
		Event:        "pull_request",
		Status:       "completed",
		Conclusion:   "success",
		HeadSHA:      seg.Head,
		CheckSuiteID: 700,
		RunAttempt:   1,
		StartedAt:    started,
		UpdatedAt:    ended,
		URL:          "https://example.test/runs/900",
		PullRequests: []int{pr},
	}
}

func TestCheckLifecycleSeamRegistration(t *testing.T) {
	if _, ok := runtimeSeams.stages.(checkLifecycleStages); !ok {
		t.Fatalf("runtimeSeams.stages = %T, want checkLifecycleStages", runtimeSeams.stages)
	}
	svc := &Service{}
	if _, ok := svc.stages().(checkLifecycleStages); !ok {
		t.Fatalf("Service.stages() = %T, want checkLifecycleStages", svc.stages())
	}
	if err := svc.stages().pollChecks(context.Background(), svc, nil, nil, nil, nil, time.Time{}); err == nil {
		t.Fatal("stages.pollChecks on service without DB returned nil, want configured error")
	}
	if err := svc.stages().schedule(context.Background(), svc, nil, nil, nil, nil, time.Time{}); err == nil {
		t.Fatal("stages.schedule on service without DB returned nil, want configured error")
	}
}

func TestCheckLifecycleStagesDispatch(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/dispatch", "head-dispatch", "segment", "accepted", nil, nil)
	env.arb.admissions = []admission{{Target: env.target, SegmentID: int(seg.ID), Granted: true}}
	stages := env.svc.stages()
	if err := stages.schedule(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); err != nil {
		t.Fatalf("stages.schedule: %v", err)
	}
	if got := env.segment(seg.ID); got.State != "checking" {
		t.Fatalf("segment after stages.schedule = %q, want checking", got.State)
	}
	env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	started := env.now.Add(-2 * time.Minute)
	ended := env.now.Add(-time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 450, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 750, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
	})
	run := lcSuccessfulRun(seg, 101, started, ended)
	run.CheckSuiteID = 750
	env.gh.setWorkflowRuns(seg.Head, run)
	env.gh.setJobs(run.ID, github.Job{ID: 31, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})
	if err := stages.pollChecks(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); err != nil {
		t.Fatalf("stages.pollChecks: %v", err)
	}
	if got := env.segment(seg.ID); got.State != checkStatePassed {
		t.Fatalf("segment after stages.pollChecks = %q, want passed", got.State)
	}
}

func TestCheckLifecycleConcurrentPollsAreSerialized(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	pr := 101
	seg := env.seedSegment("train/main/concurrent", "head-concurrent", "segment", checkStateChecking, &pr, nil)
	env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	started := env.now.Add(-2 * time.Minute)
	ended := env.now.Add(-time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 451, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 751, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
	})
	run := lcSuccessfulRun(seg, pr, started, ended)
	run.CheckSuiteID = 751
	env.gh.setWorkflowRuns(seg.Head, run)
	env.gh.setJobs(run.ID, github.Job{ID: 32, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			errs <- env.pollChecks()
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent pollChecks error = %v", err)
		}
	}
	if got := env.segment(seg.ID); got.State != checkStatePassed {
		t.Fatalf("segment after concurrent polls = %+v, want passed", got)
	}
	if events := env.events(); len(events) != 3 {
		t.Fatalf("events after concurrent polls = %v, want 3", lcEventTypes(events))
	}
	if runs := env.runs(seg.ID); len(runs) != 1 {
		t.Fatalf("runs after concurrent polls = %d, want 1", len(runs))
	}
	if releases := env.arb.releaseSnapshot(); len(releases) != 1 {
		t.Fatalf("releases after concurrent polls = %+v, want 1", releases)
	}
}

func TestCheckLifecyclePollChecksTransitions(t *testing.T) {
	t.Run("pending to passed", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		pr := 101
		seg := env.seedSegment("train/main/pass", "head-pass", "segment", checkStateChecking, &pr, nil)
		env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
		started := env.now.Add(-2 * time.Minute)
		ended := env.now.Add(-time.Minute)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{
			ID: 501, Name: "unit", AppID: 1, Status: "in_progress",
			CheckSuiteID: 700, HeadSHA: seg.Head, StartedAt: started,
		})
		run := github.WorkflowRun{
			ID: 900, Name: "ci", Event: "pull_request", Status: "in_progress",
			HeadSHA: seg.Head, CheckSuiteID: 700, RunAttempt: 1,
			StartedAt: started, URL: "https://example.test/runs/900", PullRequests: []int{pr},
		}
		env.gh.setWorkflowRuns(seg.Head, run)
		env.gh.setJobs(run.ID, github.Job{
			ID: 11, RunID: run.ID, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"},
		})

		if err := env.pollChecks(); err != nil {
			t.Fatalf("first pollChecks: %v", err)
		}
		got := env.segment(seg.ID)
		if got.State != checkStateChecking || got.FailedAt != nil {
			t.Fatalf("segment after pending poll = %+v", got)
		}
		if got.CheckWaitCount != 1 || got.CheckWaitNames != `["unit"]` {
			t.Fatalf("check wait summary = %d %q, want 1 [unit]", got.CheckWaitCount, got.CheckWaitNames)
		}
		events := env.events()
		if types := lcEventTypes(events); !slices.Equal(types, []string{"run_started"}) {
			t.Fatalf("event types after pending poll = %v, want [run_started]", types)
		}
		if events[0].SegmentID != seg.ID || events[0].RunID != run.ID || events[0].RunURL != run.URL || events[0].Trigger != "initial" || !events[0].StartedAt.Equal(started) || events[0].SchemaVersion != 1 || !events[0].At.Equal(env.now) {
			t.Fatalf("run_started event = %+v", events[0])
		}
		runs := env.runs(seg.ID)
		if len(runs) != 1 {
			t.Fatalf("runs len = %d, want 1", len(runs))
		}
		stored := runs[0]
		if stored.Repo != env.repo || stored.GitHubRunID != run.ID || stored.RunAttempt != 1 || stored.URL != run.URL ||
			stored.Started == nil || !stored.Started.Equal(started) || stored.Ended != nil ||
			stored.Verdict != checkVerdictOther || stored.Conclusion != "" || stored.DemandJSON != `{"hosted":1}` ||
			stored.FailedJobs != "[]" || stored.FailedTests != "[]" {
			t.Fatalf("in-progress run = %+v", stored)
		}
		checkRows, err := env.st.checkRunsForRun(env.db, env.repo, stored.ID)
		if err != nil || len(checkRows) != 1 {
			t.Fatalf("checkRunsForRun = %v err=%v, want 1", checkRows, err)
		}
		if checkRows[0].CheckRunID != 501 || checkRows[0].Name != "unit" || checkRows[0].State != "in_progress" || checkRows[0].RunID == nil || *checkRows[0].RunID != stored.ID {
			t.Fatalf("check run row = %+v", checkRows[0])
		}
		if observed := env.arb.observedSnapshot(); len(observed) != 1 || observed[0].runID != run.ID || observed[0].segmentID != seg.ID || !observed[0].now.Equal(env.now) {
			t.Fatalf("ObserveJobs calls = %+v", observed)
		}

		env.gh.setCheckRuns(seg.Head, github.CheckRun{
			ID: 501, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
			CheckSuiteID: 700, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
			DetailsURL: "https://example.test/check/501",
		})
		run.Status = "completed"
		run.Conclusion = "success"
		run.UpdatedAt = ended
		env.gh.setWorkflowRuns(seg.Head, run)
		env.gh.setJobs(run.ID, github.Job{
			ID: 11, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"},
		})

		if err = env.pollChecks(); err != nil {
			t.Fatalf("second pollChecks: %v", err)
		}
		got = env.segment(seg.ID)
		if got.State != checkStatePassed || got.FailedAt != nil || got.CheckWaitCount != 0 || got.CheckWaitNames != "" {
			t.Fatalf("segment after pass = %+v", got)
		}
		events = env.events()
		if types := lcEventTypes(events); !slices.Equal(types, []string{"run_started", "run_finished", "segment_passed"}) {
			t.Fatalf("event types after pass = %v", types)
		}
		if events[1].SegmentID != seg.ID || events[1].RunID != run.ID || events[1].Verdict != "passed" || events[1].Conclusion != "success" ||
			!events[1].StartedAt.Equal(started) || !events[1].EndedAt.Equal(ended) || len(events[1].FailedJobs) != 0 || len(events[1].FailedTests) != 0 {
			t.Fatalf("run_finished event = %+v", events[1])
		}
		if events[2].SegmentID != seg.ID || !slices.Equal(events[2].RunIDs, []int64{run.ID}) || events[2].AcceptedFailure || events[2].Reason != "" {
			t.Fatalf("segment_passed event = %+v", events[2])
		}
		runs = env.runs(seg.ID)
		if len(runs) != 1 {
			t.Fatalf("runs len after pass = %d, want 1", len(runs))
		}
		stored = runs[0]
		if stored.Ended == nil || !stored.Ended.Equal(ended) || stored.Verdict != checkVerdictPassed || stored.Conclusion != "success" || stored.FailedJobs != "[]" || stored.FailedTests != "[]" {
			t.Fatalf("passed run = %+v", stored)
		}
		checkRows, err = env.st.checkRunsForRun(env.db, env.repo, stored.ID)
		if err != nil || len(checkRows) != 1 || checkRows[0].Conclusion != "success" || checkRows[0].State != "completed" || checkRows[0].Completed == nil || !checkRows[0].Completed.Equal(ended) {
			t.Fatalf("completed check run row = %+v err=%v", checkRows, err)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) || releases[0].target != env.target {
			t.Fatalf("releases after pass = %+v, want one for segment", releases)
		}

		if err = env.pollChecks(); err != nil {
			t.Fatalf("repeated pollChecks: %v", err)
		}
		if eventsAfter := env.events(); len(eventsAfter) != len(events) {
			t.Fatalf("events after repeated poll = %d, want %d", len(eventsAfter), len(events))
		}
		if runsAfter := env.runs(seg.ID); len(runsAfter) != 1 {
			t.Fatalf("runs after repeated poll = %d, want 1", len(runsAfter))
		}
		checkRowsAfter, err := env.st.checkRunsForRun(env.db, env.repo, stored.ID)
		if err != nil || len(checkRowsAfter) != 1 {
			t.Fatalf("check runs after repeated poll = %d err=%v, want 1", len(checkRowsAfter), err)
		}
	})

	t.Run("failed evidence and finish events", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		pr := 107
		seg := env.seedSegment("train/main/failure", "head-failure", "segment", checkStateChecking, &pr, nil)
		env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 9})
		started := env.now.Add(-2 * time.Minute)
		ended := env.now.Add(-time.Minute)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{
			ID: 561, Name: "unit", AppID: 9, Status: "completed", Conclusion: "failure",
			CheckSuiteID: 760, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
			DetailsURL: "https://example.test/check/561",
		})
		run := github.WorkflowRun{
			ID: 960, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
			HeadSHA: seg.Head, CheckSuiteID: 760, RunAttempt: 2,
			StartedAt: started, UpdatedAt: ended, URL: "https://example.test/runs/960", PullRequests: []int{pr},
		}
		env.gh.setWorkflowRuns(seg.Head, run)
		env.gh.setJobs(run.ID, github.Job{
			ID: 82, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "failure",
			URL: "https://example.test/jobs/82", Labels: []string{"ubuntu-latest"},
		})

		if err := env.pollChecks(); err != nil {
			t.Fatalf("pollChecks: %v", err)
		}
		got := env.segment(seg.ID)
		if got.State != checkStateFailed || got.FailedAt == nil || !got.FailedAt.Equal(env.now) || got.DiffFiles != "[]" {
			t.Fatalf("failed segment = %+v", got)
		}
		events := env.events()
		wantTypes := []string{"run_started", "run_finished", "segment_failed"}
		if types := lcEventTypes(events); !slices.Equal(types, wantTypes) {
			t.Fatalf("event types = %v, want %v", types, wantTypes)
		}
		if events[0].Trigger != checkTriggerRetry || events[0].RunID != run.ID {
			t.Fatalf("run_started = %+v, want retry", events[0])
		}
		if events[1].Verdict != checkVerdictFailed || events[1].Conclusion != "failure" || !slices.Equal(events[1].FailedJobs, []string{"unit"}) || len(events[1].FailedTests) != 0 {
			t.Fatalf("run_finished = %+v", events[1])
		}
		failedEvent := events[2]
		if !slices.Equal(failedEvent.RunIDs, []int64{run.ID}) || failedEvent.Failure == nil {
			t.Fatalf("segment_failed event = %+v", failedEvent)
		}
		failure := failedEvent.Failure
		if failure.Attempts != 2 || len(failure.Checks) != 1 || len(failure.DiffFiles) != 0 || failure.DiffFileCount != 0 {
			t.Fatalf("failure summary = %+v", failure)
		}
		check := failure.Checks[0]
		if check.Check != "unit" || check.AppID != 9 || check.Source != "check_run" ||
			check.RunID == nil || *check.RunID != run.ID ||
			check.Job == nil || *check.Job != "unit" ||
			check.Conclusion == nil || *check.Conclusion != "failure" ||
			check.State != nil || check.LogURL == nil || *check.LogURL != "https://example.test/jobs/82" ||
			check.TargetURL != nil || len(check.Tests) != 0 {
			t.Fatalf("failure check = %+v", check)
		}
		runs := env.runs(seg.ID)
		if len(runs) != 1 || runs[0].RunAttempt != 2 || runs[0].Verdict != checkVerdictFailed || runs[0].FailedJobs != `["unit"]` || runs[0].FailedTests != "[]" {
			t.Fatalf("stored failed run = %+v", runs)
		}
		rows := env.failures(seg.ID)
		if len(rows) != 1 {
			t.Fatalf("failure rows len = %d, want 1", len(rows))
		}
		row := rows[0]
		if row.RunID == nil || *row.RunID != runs[0].ID || row.Source != "check_run" || row.CheckName != "unit" || row.AppID != 9 ||
			row.Job != "unit" || row.Conclusion != "failure" || row.LogURL != "https://example.test/jobs/82" ||
			row.DiffFileCount != 0 || row.DiffFilesJSON != "[]" || row.Evidence == "" {
			t.Fatalf("failure row = %+v", row)
		}
		var evidence FailureCheck
		if err := json.Unmarshal([]byte(row.Evidence), &evidence); err != nil || evidence.Check != "unit" {
			t.Fatalf("failure row evidence = %q err=%v", row.Evidence, err)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases after failure = %+v", releases)
		}

		if err := env.pollChecks(); err != nil {
			t.Fatalf("repeated pollChecks: %v", err)
		}
		if eventsAfter := env.events(); len(eventsAfter) != len(events) {
			t.Fatalf("events after repeated failed poll = %d, want %d", len(eventsAfter), len(events))
		}
		if rowsAfter := env.failures(seg.ID); len(rowsAfter) != 1 {
			t.Fatalf("failure rows after repeated poll = %d, want 1", len(rowsAfter))
		}
	})

	for _, conclusion := range []string{"neutral", "skipped"} {
		t.Run("other conclusion "+conclusion, func(t *testing.T) {
			env := newLCEnv(t, nil)
			env.seedTarget(nil)
			pr := 111
			seg := env.seedSegment("train/main/other", "head-other", "segment", checkStateChecking, &pr, nil)
			env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
			started := env.now.Add(-2 * time.Minute)
			ended := env.now.Add(-time.Minute)
			env.gh.setCheckRuns(seg.Head, github.CheckRun{
				ID: 571, Name: "unit", AppID: 1, Status: "completed", Conclusion: conclusion,
				CheckSuiteID: 770, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
			})
			run := lcSuccessfulRun(seg, pr, started, ended)
			run.Conclusion = conclusion
			run.CheckSuiteID = 770
			env.gh.setWorkflowRuns(seg.Head, run)
			env.gh.setJobs(run.ID, github.Job{ID: 12, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: conclusion, Labels: []string{"ubuntu-latest"}})
			if err := env.pollChecks(); err != nil {
				t.Fatalf("pollChecks: %v", err)
			}
			got := env.segment(seg.ID)
			if got.State != checkStatePassed {
				t.Fatalf("segment state = %q, want passed", got.State)
			}
			events := env.events()
			if len(events) != 3 || events[1].Verdict != checkVerdictOther || events[1].Conclusion != conclusion || !events[1].EndedAt.Equal(ended) {
				t.Fatalf("events = %+v", events)
			}
		})
	}
}

func TestCheckLifecyclePollChecksSupersededRetry(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	pr := 108
	seg := env.seedSegment("train/main/retry", "head-retry", "segment", checkStateChecking, &pr, nil)
	env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	started := env.now.Add(-2 * time.Minute)
	ended := env.now.Add(-time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 562, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 761, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
	})
	run := github.WorkflowRun{
		ID: 961, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: seg.Head, CheckSuiteID: 761, RunAttempt: 2, StartedAt: started, UpdatedAt: ended,
		URL: "https://example.test/runs/961", PullRequests: []int{pr},
	}
	env.gh.setWorkflowRuns(seg.Head, run)
	env.gh.setJobs(run.ID, github.Job{ID: 83, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"ubuntu-latest"}})
	rawIntent, err := json.Marshal(actionIntent{Target: env.target, SegmentID: seg.ID, RunID: run.ID, PreviousAttempt: 2})
	if err != nil {
		t.Fatalf("marshal intent: %v", err)
	}
	if _, err := env.st.insertAction(env.db, actionRow{
		Repo: env.repo, Target: env.target, Kind: actionKindRerunFailedJobs, Intent: string(rawIntent),
		Status: string(actionDone), Created: env.now,
	}); err != nil {
		t.Fatalf("insert rerun action: %v", err)
	}
	if err := env.pollChecks(); err != nil {
		t.Fatalf("pollChecks: %v", err)
	}
	got := env.segment(seg.ID)
	if got.State != checkStateChecking || got.FailedAt != nil {
		t.Fatalf("superseded retry failure changed segment to %+v, want checking", got)
	}
	if rows := env.failures(seg.ID); len(rows) != 0 {
		t.Fatalf("failure rows = %d, want 0 for superseded retry", len(rows))
	}
	events := env.events()
	if types := lcEventTypes(events); !slices.Equal(types, []string{"run_started", "run_finished"}) {
		t.Fatalf("event types = %v, want run_started, run_finished", types)
	}
}

func TestPollChecksDemandAndObserveJobs(t *testing.T) {
	env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) {
		cfg.SelfHostedLabels = []string{"linux"}
	})
	env.arb.labels = []string{"linux"}
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/demand", "head-demand", "segment", checkStateChecking, nil, nil)
	pr := 111
	env.st.updateSegmentCheckPR(env.db, env.repo, seg.ID, pr)
	seg = env.segment(seg.ID)
	env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	started := env.now.Add(-2 * time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 581, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 780, HeadSHA: seg.Head, StartedAt: started,
	})
	run := github.WorkflowRun{
		ID: 980, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: seg.Head,
		CheckSuiteID: 780, RunAttempt: 1, StartedAt: started, URL: "https://example.test/runs/980", PullRequests: []int{pr},
	}
	env.gh.setWorkflowRuns(seg.Head, run)
	env.gh.setJobs(run.ID,
		github.Job{ID: 95, RunID: run.ID, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}},
		github.Job{ID: 96, RunID: run.ID, Name: "helper", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
	)
	if err := env.pollChecks(); err != nil {
		t.Fatalf("pollChecks: %v", err)
	}
	runs := env.runs(seg.ID)
	if len(runs) != 1 || runs[0].DemandJSON != `{"hosted":1,"linux":1}` || runs[0].Ended != nil {
		t.Fatalf("in-progress run = %+v, want hosted+linux demand", runs)
	}
	observed := env.arb.observedSnapshot()
	if len(observed) != 1 || observed[0].target != env.target || observed[0].runID != run.ID || len(observed[0].jobs) != 2 || !observed[0].now.Equal(env.now) {
		t.Fatalf("ObserveJobs = %+v", observed)
	}
}

func TestCheckLifecycleCheckDraftFinish(t *testing.T) {
	started := lcBaseTime.Add(-2 * time.Minute)
	ended := lcBaseTime.Add(-time.Minute)
	obs := runObservation{Run: github.WorkflowRun{
		ID: 900, URL: "https://example.test/runs/900", RunAttempt: 2,
		Status: "completed", Conclusion: "failure", StartedAt: started, UpdatedAt: ended,
	}}
	data := checkObservationData{
		obs: obs, attempt: 2, started: &started, ended: &ended, finished: true,
		failedJobs: []string{"unit"}, failedTests: []string{"TestAlpha"},
	}
	startedDraft := checkRunStartedDraft("main", 42, data, lcBaseTime)
	if startedDraft.Type != "run_started" || !startedDraft.At.Equal(lcBaseTime) {
		t.Fatalf("started draft envelope = %+v", startedDraft)
	}
	startedPayload, ok := startedDraft.Payload.(RunStartedPayload)
	if !ok || startedPayload.SchemaVersion != 1 || startedPayload.Target != "main" || startedPayload.SegmentID != 42 ||
		startedPayload.RunID != 900 || startedPayload.Trigger != checkTriggerRetry || !startedPayload.StartedAt.Equal(started) {
		t.Fatalf("started payload = %+v ok=%v", startedDraft.Payload, ok)
	}
	initial := data
	initial.attempt = 1
	if payload := checkRunStartedDraft("main", 42, initial, lcBaseTime).Payload.(RunStartedPayload); payload.Trigger != checkTriggerInitial {
		t.Fatalf("initial trigger = %q, want initial", payload.Trigger)
	}
	row := runRow{Verdict: checkConclusionVerdict("failure"), Conclusion: "failure"}
	finishedDraft := checkRunFinishedDraft("main", 42, data, row, lcBaseTime)
	finishedPayload, ok := finishedDraft.Payload.(RunFinishedPayload)
	if !ok || finishedDraft.Type != "run_finished" || finishedPayload.SegmentID != 42 || finishedPayload.RunID != 900 ||
		finishedPayload.Verdict != checkVerdictFailed || finishedPayload.Conclusion != "failure" ||
		!finishedPayload.StartedAt.Equal(started) || !finishedPayload.EndedAt.Equal(ended) ||
		!slices.Equal(finishedPayload.FailedJobs, []string{"unit"}) || !slices.Equal(finishedPayload.FailedTests, []string{"TestAlpha"}) {
		t.Fatalf("finished payload = %+v ok=%v", finishedDraft.Payload, ok)
	}
	empty := checkRunFinishedDraft("main", 42, checkObservationData{obs: obs}, runRow{Verdict: checkVerdictOther}, lcBaseTime)
	emptyPayload := empty.Payload.(RunFinishedPayload)
	if emptyPayload.FailedJobs == nil || emptyPayload.FailedTests == nil || len(emptyPayload.FailedJobs) != 0 || len(emptyPayload.FailedTests) != 0 {
		t.Fatalf("empty finished payload arrays = %#v/%#v", emptyPayload.FailedJobs, emptyPayload.FailedTests)
	}

	if got := workflowRunEndedAt(github.WorkflowRun{UpdatedAt: ended, StartedAt: started}, lcBaseTime); got == nil || !got.Equal(ended) {
		t.Fatalf("workflowRunEndedAt(updated) = %v, want %v", got, ended)
	}
	if got := workflowRunEndedAt(github.WorkflowRun{StartedAt: started}, lcBaseTime); got == nil || !got.Equal(started) {
		t.Fatalf("workflowRunEndedAt(started) = %v, want %v", got, started)
	}
	if got := workflowRunEndedAt(github.WorkflowRun{}, lcBaseTime); got == nil || !got.Equal(lcBaseTime) {
		t.Fatalf("workflowRunEndedAt(now) = %v, want %v", got, lcBaseTime)
	}
	loc := time.FixedZone("plus2", 2*3600)
	if got := workflowRunEndedAt(github.WorkflowRun{UpdatedAt: ended.In(loc)}, lcBaseTime); got == nil || got.Location() != time.UTC || !got.Equal(ended) {
		t.Fatalf("workflowRunEndedAt timezone = %v loc=%v", got, got.Location())
	}

	if count, names := checkWaitSummary(checkEvaluation{State: checkStateChecking, PendingCount: 1, PendingNames: []string{"unit", " unit ", "", "lint", "unit"}}); count != 2 || names != `["unit","lint"]` {
		t.Fatalf("checkWaitSummary = %d %q", count, names)
	}
	if count, names := checkWaitSummary(checkEvaluation{State: checkStatePassed, PendingCount: 2}); count != 0 || names != "" {
		t.Fatalf("checkWaitSummary non-checking = %d %q", count, names)
	}
	if !slices.Equal(observedRunIDs([]runObservation{{Run: github.WorkflowRun{ID: 2}}, {Run: github.WorkflowRun{ID: 0}}, {Run: github.WorkflowRun{ID: 2}}, {Run: github.WorkflowRun{ID: 1}}}), []int64{2, 1}) {
		t.Fatal("observedRunIDs deduplication failed")
	}
	if !slices.Equal(failedRunIDs([]failedCheck{{WorkflowRunID: 3}, {WorkflowRunID: 3}, {WorkflowRunID: 0}, {WorkflowRunID: 1}}), []int64{3, 1}) {
		t.Fatal("failedRunIDs deduplication failed")
	}
	if checkConclusionVerdict("success") != checkVerdictPassed || checkConclusionVerdict("timed_out") != checkVerdictFailed || checkConclusionVerdict("neutral") != checkVerdictOther {
		t.Fatal("checkConclusionVerdict classification mismatch")
	}
}

func TestCheckRequestTitle(t *testing.T) {
	longBranch := "train/main/" + strings.Repeat("b", 300)
	cases := []struct {
		name   string
		tag    string
		branch string
		want   string
	}{
		{name: "empty tag", tag: "", branch: "train/main/x", want: "Check merge segment train/main/x"},
		{name: "issue tag", tag: "#1097", branch: "train/main/x", want: "#1097 Check merge segment train/main/x"},
		{name: "control characters and repeated spaces", tag: "  #41 \n\t fix   it\r\n ", branch: "b", want: "#41 fix it Check merge segment b"},
		{name: "only whitespace", tag: " \n\t ", branch: "b", want: "Check merge segment b"},
		{name: "long multibyte tag", tag: strings.Repeat("标", 30), branch: "b", want: strings.Repeat("标", 20) + "… Check merge segment b"},
		{name: "long ascii tag", tag: strings.Repeat("a", 100), branch: "b", want: strings.Repeat("a", 61) + "… Check merge segment b"},
		{name: "tag at the limit", tag: strings.Repeat("a", 64), branch: "b", want: strings.Repeat("a", 64) + " Check merge segment b"},
		{name: "long branch", tag: "#1097", branch: longBranch, want: ("#1097 Check merge segment " + longBranch)[:256]},
		{name: "long branch cut inside a character", tag: "#1097", branch: "train/" + strings.Repeat("标", 100), want: "#1097 Check merge segment train/" + strings.Repeat("标", 74)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkRequestTitle(segmentRow{Tag: tc.tag, Branch: tc.branch})
			if got != tc.want {
				t.Fatalf("checkRequestTitle(%q, %q) = %q, want %q", tc.tag, tc.branch, got, tc.want)
			}
			if len(got) > 256 || !utf8.ValidString(got) {
				t.Fatalf("title has %d bytes, valid UTF-8 = %t, want at most 256 bytes and valid UTF-8", len(got), utf8.ValidString(got))
			}
		})
	}
}

func TestCheckRequestBody(t *testing.T) {
	const first = "Check request for merge segment 7: base1..head1 targeting main"
	cases := []struct {
		name string
		tag  string
		want string
	}{
		{name: "issue tag adds a link line", tag: "#1130", want: first + "\nIssue: #1130"},
		{name: "padded issue tag is cleaned first", tag: " #7 ", want: first + "\nIssue: #7"},
		{name: "empty tag", tag: "", want: first},
		{name: "zero is not an issue", tag: "#0", want: first},
		{name: "trailing letters", tag: "#12a", want: first},
		{name: "free text tag", tag: "issue-101", want: first},
		{name: "closing keyword is never copied", tag: "Fixes #5", want: first},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkRequestBody(segmentRow{ID: 7, Base: "base1", Head: "head1", Target: "main", Tag: tc.tag})
			if got != tc.want {
				t.Fatalf("checkRequestBody(tag %q) = %q, want %q", tc.tag, got, tc.want)
			}
		})
	}
}

func TestCheckLifecycleScheduleChecks(t *testing.T) {
	t.Run("capacity admits one segment and enqueues create", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		first := env.seedSegment("train/main/first", "head-first", "segment", "accepted", nil, func(row *segmentRow) {
			row.AcceptedAt = env.now.Add(-2 * time.Minute)
		})
		second := env.seedSegment("train/main/second", "head-second", "segment", "accepted", nil, func(row *segmentRow) {
			row.AcceptedAt = env.now.Add(-time.Minute)
		})
		env.arb.admissions = []admission{{Target: env.target, SegmentID: int(first.ID), Granted: true}}
		if err := env.schedule(); err != nil {
			t.Fatalf("stageSchedule: %v", err)
		}
		submitted := env.arb.submittedSnapshot()
		if len(submitted) != 2 {
			t.Fatalf("submitted candidates = %d, want 2", len(submitted))
		}
		for i, want := range []segmentRow{first, second} {
			if submitted[i].Target != env.target || submitted[i].SegmentID != int(want.ID) || submitted[i].Kind != "segment" || !submitted[i].AcceptedAt.Equal(want.AcceptedAt.UTC()) {
				t.Fatalf("candidate %d = %+v, want segment %d", i, submitted[i], want.ID)
			}
		}
		if got := env.segment(first.ID); got.State != "checking" {
			t.Fatalf("first segment state = %q, want checking", got.State)
		}
		if got := env.segment(second.ID); got.State != "accepted" {
			t.Fatalf("second segment state = %q, want accepted", got.State)
		}
		enqueued := env.act.enqueuedSnapshot()
		if len(enqueued) != 1 || enqueued[0].repo != env.repo {
			t.Fatalf("enqueued actions = %+v", enqueued)
		}
		intent := enqueued[0].intent
		if intent.Kind != actionKindCreateCheckRequest || intent.Target != env.target || intent.SegmentID != first.ID ||
			intent.Branch != first.Branch || intent.Base != first.Base || intent.Head != first.Head ||
			intent.Title != "Check merge segment train/main/first" || intent.Body != "Check request for merge segment 1: base-train/main/first..head-first targeting main" {
			t.Fatalf("create intent = %+v", intent)
		}
		if env.act.kickCount() != 1 {
			t.Fatalf("action kicks = %d, want 1", env.act.kickCount())
		}
		if events := env.events(); len(events) != 0 {
			t.Fatalf("startCheck emitted events %v, want none", lcEventTypes(events))
		}
		actions := env.actions()
		if len(actions) != 1 || actions[0].Kind != actionKindCreateCheckRequest || actions[0].Status != string(actionPending) || actions[0].Target != env.target {
			t.Fatalf("stored actions = %+v", actions)
		}
		var storedIntent actionIntent
		if err := json.Unmarshal([]byte(actions[0].Intent), &storedIntent); err != nil || storedIntent.SegmentID != first.ID {
			t.Fatalf("stored intent = %q err=%v", actions[0].Intent, err)
		}
	})

	t.Run("tagged segment puts the tag in the create title", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/tagged", "head-tagged", "segment", "accepted", nil, func(row *segmentRow) {
			row.Tag = "#41"
		})
		env.arb.admissions = []admission{{Target: env.target, SegmentID: int(seg.ID), Granted: true}}
		if err := env.schedule(); err != nil {
			t.Fatalf("stageSchedule: %v", err)
		}
		enqueued := env.act.enqueuedSnapshot()
		if len(enqueued) != 1 || enqueued[0].intent.Title != "#41 Check merge segment train/main/tagged" {
			t.Fatalf("enqueued actions = %+v, want one create with title %q", enqueued, "#41 Check merge segment train/main/tagged")
		}
		if !strings.HasSuffix(enqueued[0].intent.Body, "\nIssue: #41") {
			t.Fatalf("create body = %q, want a final line %q", enqueued[0].intent.Body, "Issue: #41")
		}
	})

	t.Run("paused and broken targets gate candidates", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(func(row *targetRow) {
			row.Paused = true
			row.PausedSince = lcTimePtr(env.now)
			row.PausedReason = "maintenance"
		})
		env.seedSegment("train/main/paused", "head-paused", "segment", "accepted", nil, nil)
		env.seedSegment("train/main/urgent-paused", "head-urgent-paused", "urgent", "accepted", nil, nil)
		if err := env.schedule(); err != nil {
			t.Fatalf("stageSchedule paused: %v", err)
		}
		if got := env.arb.submittedSnapshot(); len(got) != 0 {
			t.Fatalf("paused target submitted %+v, want none", got)
		}

		env2 := newLCEnv(t, nil)
		brokenAt := env2.now.Add(-time.Minute)
		env2.seedTarget(func(row *targetRow) {
			row.BrokenAt = &brokenAt
			row.BrokenHead = row.TargetHead
		})
		env2.seedSegment("train/main/normal", "head-normal", "segment", "accepted", nil, nil)
		urgent := env2.seedSegment("train/main/urgent", "head-urgent", "urgent", "accepted", nil, nil)
		if err := env2.schedule(); err != nil {
			t.Fatalf("stageSchedule broken: %v", err)
		}
		got := env2.arb.submittedSnapshot()
		if len(got) != 1 || got[0].SegmentID != int(urgent.ID) || got[0].Kind != "urgent" {
			t.Fatalf("broken target candidates = %+v, want urgent segment %d", got, urgent.ID)
		}
	})

	t.Run("admissions release stale and cross-target dispatch", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		if err := env.st.createTarget(env.db, targetRow{
			Repo: env.repo, Target: "release", TargetHead: "release-head", NextBase: "release-head",
			LastLandedHead: "release-head", ObservedAt: lcTimePtr(env.now), Updated: env.now,
		}); err != nil {
			t.Fatalf("create release target: %v", err)
		}
		current := env.seedSegment("train/main/current", "head-current", "segment", "accepted", nil, nil)
		other := segmentRow{
			Repo: env.repo, Target: "release", Branch: "train/release/other", Kind: "segment",
			Base: "base-other", Head: "head-other", RequestedBy: "tester", State: "accepted", AcceptedAt: env.now,
		}
		if err := env.st.insertSegment(env.db, &other); err != nil {
			t.Fatalf("insert other target segment: %v", err)
		}
		env.arb.admissions = []admission{
			{Target: env.target, SegmentID: int(current.ID), Granted: true},
			{Target: "release", SegmentID: int(other.ID), Granted: true},
		}
		if err := env.schedule(); err != nil {
			t.Fatalf("stageSchedule: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			got, found, err := env.st.segmentByID(env.db, env.repo, other.ID)
			if err != nil {
				t.Fatalf("segmentByID(other): %v", err)
			}
			if found && got.State == "checking" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("other target segment state = %q, want checking", got.State)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got := env.segment(current.ID); got.State != "checking" {
			t.Fatalf("current segment state = %q, want checking", got.State)
		}
		deadline = time.Now().Add(3 * time.Second)
		for len(env.act.enqueuedSnapshot()) < 2 {
			if time.Now().After(deadline) {
				t.Fatalf("enqueued actions = %d, want 2", len(env.act.enqueuedSnapshot()))
			}
			time.Sleep(5 * time.Millisecond)
		}
		enqueued := env.act.enqueuedSnapshot()
		if enqueued[0].intent.SegmentID != current.ID || enqueued[1].intent.SegmentID != other.ID || enqueued[1].intent.Target != "release" {
			t.Fatalf("enqueued intents = %+v", enqueued)
		}
		if env.act.kickCount() < 2 {
			t.Fatalf("action kicks = %d, want at least 2", env.act.kickCount())
		}
	})

	t.Run("expired reservations reconcile active segments", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		active := env.seedSegment("train/main/active", "head-active", "segment", "checking", nil, nil)
		ended := env.seedSegment("train/main/ended", "head-ended", "segment", "accepted", nil, func(row *segmentRow) {
			row.Ended = lcTimePtr(env.now.Add(-time.Minute))
		})
		env.arb.expired = []segmentCandidate{{Target: env.target, SegmentID: int(active.ID)}, {Target: env.target, SegmentID: int(ended.ID)}}
		if err := env.schedule(); err != nil {
			t.Fatalf("stageSchedule: %v", err)
		}
		releases := env.arb.releaseSnapshot()
		if !slices.Equal(env.arb.reconciled, []int{int(active.ID), int(ended.ID)}) {
			t.Fatalf("reconciled segments = %v", env.arb.reconciled)
		}
		if len(releases) != 1 || releases[0].segmentID != int(ended.ID) {
			t.Fatalf("releases after reconcile = %+v, want ended segment only", releases)
		}
	})
}

func TestCheckLifecycleStartCheckStaleRelease(t *testing.T) {
	t.Run("paused target releases without action", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/paused", "head-paused", "segment", "accepted", nil, nil)
		env.db.Table("train_targets").Where("repo = ? AND target = ?", env.repo, env.target).Update("paused", true)
		adm := admission{Target: env.target, SegmentID: int(seg.ID), Granted: true}
		if err := startCheck(context.Background(), env.svc, env.arb, env.act, env.actor, adm, env.now); err != nil {
			t.Fatalf("startCheck: %v", err)
		}
		if got := env.segment(seg.ID); got.State != "accepted" {
			t.Fatalf("segment state = %q, want accepted", got.State)
		}
		if len(env.act.enqueuedSnapshot()) != 0 || env.act.kickCount() != 0 {
			t.Fatalf("enqueued=%+v kicks=%d, want none", env.act.enqueuedSnapshot(), env.act.kickCount())
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
	})

	t.Run("missing segment releases", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		adm := admission{Target: env.target, SegmentID: 999, Granted: true}
		if err := startCheck(context.Background(), env.svc, env.arb, env.act, env.actor, adm, env.now); err != nil {
			t.Fatalf("startCheck: %v", err)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != 999 {
			t.Fatalf("releases = %+v, want missing segment release", releases)
		}
	})

	t.Run("already checking keeps reservation and does not duplicate action", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/checking", "head-checking", "segment", "checking", nil, nil)
		adm := admission{Target: env.target, SegmentID: int(seg.ID), Granted: true}
		if err := startCheck(context.Background(), env.svc, env.arb, env.act, env.actor, adm, env.now); err != nil {
			t.Fatalf("startCheck: %v", err)
		}
		if len(env.act.enqueuedSnapshot()) != 0 || env.act.kickCount() != 0 || len(env.arb.releaseSnapshot()) != 0 {
			t.Fatalf("enqueued=%+v kicks=%d releases=%+v, want none", env.act.enqueuedSnapshot(), env.act.kickCount(), env.arb.releaseSnapshot())
		}
	})

	t.Run("stopping service releases", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/stop", "head-stop", "segment", "accepted", nil, nil)
		env.svc.mu.Lock()
		env.svc.stopping = true
		env.svc.mu.Unlock()
		adm := admission{Target: env.target, SegmentID: int(seg.ID), Granted: true}
		if err := startCheck(context.Background(), env.svc, env.arb, env.act, env.actor, adm, env.now); err != nil {
			t.Fatalf("startCheck: %v", err)
		}
		if got := env.segment(seg.ID); got.State != "accepted" {
			t.Fatalf("segment state = %q, want accepted", got.State)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
	})

	t.Run("canceled context releases", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/ctx", "head-ctx", "segment", "accepted", nil, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		adm := admission{Target: env.target, SegmentID: int(seg.ID), Granted: true}
		if err := startCheck(ctx, env.svc, env.arb, env.act, env.actor, adm, env.now); !errors.Is(err, context.Canceled) {
			t.Fatalf("startCheck canceled error = %v, want context.Canceled", err)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
	})
}

func TestCreateCheckRequestHandlerFlow(t *testing.T) {
	newRow := func(env *lcEnv, seg segmentRow, intent actionIntent) actionRow {
		raw, err := json.Marshal(intent)
		if err != nil {
			t.Fatalf("marshal intent: %v", err)
		}
		return actionRow{ID: 7, Repo: env.repo, Target: env.target, Kind: actionKindCreateCheckRequest, Intent: string(raw), Status: string(actionPending), Created: env.now}
	}
	intentFor := func(env *lcEnv, seg segmentRow) actionIntent {
		return actionIntent{
			Kind: actionKindCreateCheckRequest, Target: env.target, SegmentID: seg.ID,
			Branch: seg.Branch, Base: seg.Base, Head: seg.Head,
			Title: "Check merge segment " + seg.Branch, Body: "body",
		}
	}

	t.Run("success updates check pr and persists result", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/create", "head-create", "segment", "checking", nil, nil)
		handler := createCheckRequestHandler(env.svc, env.arb)
		res, out, err := handler(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err != nil || out != actionDone || res.Number != 101 || res.URL != "https://example.test/pr/101" || res.HeadSHA != "head-create" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		calls, requests := env.gh.ensureSnapshot()
		if calls != 1 || len(requests) != 1 {
			t.Fatalf("EnsureCheckRequest calls = %d requests = %d, want 1/1", calls, len(requests))
		}
		if findCalls, _ := env.gh.findSnapshot(); findCalls != 0 {
			t.Fatalf("FindCheckRequest calls = %d, want 0 on active path", findCalls)
		}
		req := requests[0]
		if req.HeadBranch != seg.Branch || req.BaseBranch != env.target || req.HeadSHA != seg.Head || req.Title == "" || req.Body == "" {
			t.Fatalf("EnsureCheckRequest request = %+v", req)
		}
		got := env.segment(seg.ID)
		if got.CheckPR == nil || *got.CheckPR != 101 || got.State != "checking" {
			t.Fatalf("segment after create = %+v", got)
		}
		env.act.mu.Lock()
		pending := env.act.pendingResults[7]
		env.act.mu.Unlock()
		if pending.Number != 101 || pending.HeadSHA != "head-create" {
			t.Fatalf("writePendingResult = %+v", pending)
		}
		if actions := env.actions(); len(actions) != 0 {
			t.Fatalf("close actions len = %d, want 0", len(actions))
		}
		if len(env.arb.releaseSnapshot()) != 0 {
			t.Fatalf("releases = %+v, want none", env.arb.releaseSnapshot())
		}
	})

	t.Run("prior result reconciles without new request", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/recover", "head-recover", "segment", "checking", nil, nil)
		row := newRow(env, seg, intentFor(env, seg))
		prior, _ := json.Marshal(actionResult{Number: 101, URL: "https://example.test/pr/101"})
		row.Result = string(prior)
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, row)
		if err != nil || out != actionDone || res.Number != 101 || res.HeadSHA != seg.Head {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if calls, _ := env.gh.ensureSnapshot(); calls != 0 {
			t.Fatalf("EnsureCheckRequest calls = %d, want 0", calls)
		}
		if findCalls, _ := env.gh.findSnapshot(); findCalls != 0 {
			t.Fatalf("FindCheckRequest calls = %d, want 0 for prior result", findCalls)
		}
		if got := env.segment(seg.ID); got.CheckPR == nil || *got.CheckPR != 101 {
			t.Fatalf("segment after reconcile = %+v", got)
		}
	})

	t.Run("permanent conflict reverts accepted and releases", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/conflict", "head-conflict", "segment", "checking", nil, nil)
		env.gh.setEnsureError(&github.Error{Kind: github.Conflict, Status: 422, Message: "head differs", CurrentHead: "other-head"})
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err == nil || out != actionFailed || res.ErrorKind != "conflict" || res.ConflictHead != "other-head" || res.Error == "" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		got := env.segment(seg.ID)
		if got.State != "accepted" || got.CheckPR != nil {
			t.Fatalf("segment after conflict = %+v, want accepted no check pr", got)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
	})

	t.Run("transient failure keeps pending reservation", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/transient", "head-transient", "segment", "checking", nil, nil)
		env.gh.setEnsureError(&github.Error{Kind: github.GitHub, Status: 500, Message: "temporary"})
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err == nil || out != "" || res.ErrorKind != "github-error" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if got := env.segment(seg.ID); got.State != "checking" || got.CheckPR != nil {
			t.Fatalf("segment after transient failure = %+v", got)
		}
		if len(env.arb.releaseSnapshot()) != 0 {
			t.Fatalf("releases = %+v, want none", env.arb.releaseSnapshot())
		}
	})

	t.Run("auth failure reverts", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/auth", "head-auth", "segment", "checking", nil, nil)
		env.gh.setEnsureError(&github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err == nil || out != actionFailed || res.ErrorKind != "auth-error" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if got := env.segment(seg.ID); got.State != "accepted" {
			t.Fatalf("segment after auth failure = %+v, want accepted", got)
		}
	})

	t.Run("invalid intent reverts when segment known", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/invalid", "head-invalid", "segment", "checking", nil, nil)
		intent := intentFor(env, seg)
		intent.Branch = ""
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intent))
		if err != nil || out != actionFailed || res.ErrorKind != "invalid-request" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if got := env.segment(seg.ID); got.State != "accepted" || got.CheckPR != nil {
			t.Fatalf("segment after invalid intent = %+v, want accepted", got)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
	})

	t.Run("inactive found records result and enqueues close", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/inactive-found", "head-inactive-found", "segment", "failed", nil, nil)
		env.arb.tracks[seg.ID] = true
		env.gh.setFindResult(github.CheckRequestRef{Number: 202, URL: "https://example.test/pr/202", HeadSHA: "observed-head"}, true)
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err != nil || out != actionDone || res.Number != 202 || res.URL != "https://example.test/pr/202" || res.HeadSHA != "observed-head" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		findCalls, findRequests := env.gh.findSnapshot()
		if findCalls != 1 || len(findRequests) != 1 || findRequests[0].headBranch != seg.Branch || findRequests[0].baseBranch != env.target {
			t.Fatalf("FindCheckRequest calls = %d requests = %+v, want one lookup for %s -> %s", findCalls, findRequests, seg.Branch, env.target)
		}
		if calls, _ := env.gh.ensureSnapshot(); calls != 0 {
			t.Fatalf("EnsureCheckRequest calls = %d, want 0", calls)
		}
		env.act.mu.Lock()
		pending := env.act.pendingResults[7]
		env.act.mu.Unlock()
		if pending.Number != 202 || pending.URL != "https://example.test/pr/202" || pending.HeadSHA != "observed-head" {
			t.Fatalf("writePendingResult = %+v", pending)
		}
		actions := env.actions()
		if len(actions) != 1 || actions[0].Kind != actionKindCloseCheckRequest || actions[0].Status != string(actionPending) {
			t.Fatalf("close actions = %+v, want one pending", actions)
		}
		closeIntent, err := decodeActionIntent(actions[0])
		if err != nil {
			t.Fatalf("decode close intent: %v", err)
		}
		if closeIntent.Number != 202 || closeIntent.SegmentID != seg.ID || closeIntent.Branch != seg.Branch {
			t.Fatalf("close intent = %+v", closeIntent)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
		if got := env.segment(seg.ID); got.State != "failed" || got.CheckPR != nil {
			t.Fatalf("segment after inactive found = %+v, want failed without check pr", got)
		}
	})

	t.Run("inactive absent marks done and releases without creating pr", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/inactive", "head-inactive", "segment", "failed", nil, nil)
		env.arb.tracks[seg.ID] = true
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err != nil || out != actionDone || res.Number != 0 {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		findCalls, findRequests := env.gh.findSnapshot()
		if findCalls != 1 || len(findRequests) != 1 || findRequests[0].headBranch != seg.Branch || findRequests[0].baseBranch != env.target {
			t.Fatalf("FindCheckRequest calls = %d requests = %+v, want one lookup", findCalls, findRequests)
		}
		if calls, _ := env.gh.ensureSnapshot(); calls != 0 {
			t.Fatalf("EnsureCheckRequest calls = %d, want 0", calls)
		}
		if actions := env.actions(); len(actions) != 0 {
			t.Fatalf("actions = %+v, want none", actions)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one", releases)
		}
	})

	t.Run("inactive lookup transient error stays pending without close or create", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/inactive-error", "head-inactive-error", "segment", "failed", nil, nil)
		env.arb.tracks[seg.ID] = true
		env.gh.setFindError(&github.Error{Kind: github.GitHub, Status: 500, Message: "temporary"})
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err == nil || out != "" || res.ErrorKind != "github-error" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if findCalls, _ := env.gh.findSnapshot(); findCalls != 1 {
			t.Fatalf("FindCheckRequest calls = %d, want 1", findCalls)
		}
		if calls, _ := env.gh.ensureSnapshot(); calls != 0 {
			t.Fatalf("EnsureCheckRequest calls = %d, want 0", calls)
		}
		if actions := env.actions(); len(actions) != 0 {
			t.Fatalf("actions = %+v, want none", actions)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one for inactive lookup error", releases)
		}
	})

	t.Run("inactive lookup auth error fails without close or create", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/inactive-auth", "head-inactive-auth", "segment", "failed", nil, nil)
		env.arb.tracks[seg.ID] = true
		env.gh.setFindError(&github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err == nil || out != actionFailed || res.ErrorKind != "auth-error" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if findCalls, _ := env.gh.findSnapshot(); findCalls != 1 {
			t.Fatalf("FindCheckRequest calls = %d, want 1", findCalls)
		}
		if calls, _ := env.gh.ensureSnapshot(); calls != 0 {
			t.Fatalf("EnsureCheckRequest calls = %d, want 0", calls)
		}
		if actions := env.actions(); len(actions) != 0 {
			t.Fatalf("actions = %+v, want none", actions)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg.ID) {
			t.Fatalf("releases = %+v, want one for inactive lookup error", releases)
		}
	})

	t.Run("inactive missing client stays pending", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/inactive-noclient", "head-inactive-noclient", "segment", "failed", nil, nil)
		env.arb.tracks[seg.ID] = true
		env.svc.githubClient = nil
		res, out, err := createCheckRequestHandler(env.svc, env.arb)(context.Background(), nil, newRow(env, seg, intentFor(env, seg)))
		if err == nil || out != actionPending || res.ErrorKind != "github-error" || res.Error != "GitHub client is not configured" {
			t.Fatalf("handler result = %+v out=%q err=%v", res, out, err)
		}
		if findCalls, _ := env.gh.findSnapshot(); findCalls != 0 {
			t.Fatalf("FindCheckRequest calls = %d, want 0", findCalls)
		}
		if calls, _ := env.gh.ensureSnapshot(); calls != 0 {
			t.Fatalf("EnsureCheckRequest calls = %d, want 0", calls)
		}
		if actions := env.actions(); len(actions) != 0 {
			t.Fatalf("actions = %+v, want none", actions)
		}
		if releases := env.arb.releaseSnapshot(); len(releases) != 0 {
			t.Fatalf("releases = %+v, want none while client is missing", releases)
		}
	})
}

func TestCreateCheckRequestFinalizeCloseActions(t *testing.T) {
	t.Run("inactive segment enqueues one close action", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/closed", "head-closed", "segment", "failed", nil, nil)
		intent := actionIntent{Kind: actionKindCreateCheckRequest, Target: env.target, SegmentID: seg.ID, Branch: seg.Branch, Head: seg.Head}
		if err := finalizeCreatedCheckRequest(context.Background(), env.svc, env.arb, env.target, intent, 101); err != nil {
			t.Fatalf("finalizeCreatedCheckRequest: %v", err)
		}
		actions := env.actions()
		if len(actions) != 1 || actions[0].Kind != actionKindCloseCheckRequest || actions[0].Status != string(actionPending) {
			t.Fatalf("close actions = %+v", actions)
		}
		if env.act.kickCount() != 1 {
			t.Fatalf("actions kicked = %d, want 1", env.act.kickCount())
		}
		if err := finalizeCreatedCheckRequest(context.Background(), env.svc, env.arb, env.target, intent, 101); err != nil {
			t.Fatalf("second finalizeCreatedCheckRequest: %v", err)
		}
		if actions := env.actions(); len(actions) != 1 {
			t.Fatalf("close actions after replay = %d, want 1", len(actions))
		}
	})

	t.Run("active claim skips close action", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/ended", "head-ended", "segment", "failed", nil, nil)
		other := env.seedSegment("train/main/claim", "head-claim", "segment", "checking", nil, nil)
		if err := env.st.updateSegmentCheckPR(env.db, env.repo, other.ID, 101); err != nil {
			t.Fatalf("updateSegmentCheckPR: %v", err)
		}
		intent := actionIntent{Kind: actionKindCreateCheckRequest, Target: env.target, SegmentID: seg.ID, Branch: seg.Branch, Head: seg.Head}
		if err := finalizeCreatedCheckRequest(context.Background(), env.svc, env.arb, env.target, intent, 101); err != nil {
			t.Fatalf("finalizeCreatedCheckRequest: %v", err)
		}
		if actions := env.actions(); len(actions) != 0 {
			t.Fatalf("close actions = %+v, want none because active claim", actions)
		}
	})
}

func TestCheckLifecycleProjectScope(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newLCEnvWith(t, 7, nil, db)
	envB := newLCEnvWith(t, 8, nil, db)
	envA.seedTarget(nil)
	envB.seedTarget(nil)
	pr := 101
	segA := envA.seedSegment("train/main/shared", "head-shared", "segment", checkStateChecking, &pr, nil)
	segB := envB.seedSegment("train/main/shared", "head-shared", "segment", checkStateChecking, &pr, nil)
	envA.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	envB.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	started := envA.now.Add(-2 * time.Minute)
	ended := envA.now.Add(-time.Minute)
	envA.gh.setCheckRuns(segA.Head, github.CheckRun{
		ID: 600, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 800, HeadSHA: segA.Head, StartedAt: started, CompletedAt: ended,
	})
	runA := lcSuccessfulRun(segA, pr, started, ended)
	runA.CheckSuiteID = 800
	envA.gh.setWorkflowRuns(segA.Head, runA)
	envA.gh.setJobs(runA.ID, github.Job{ID: 21, RunID: runA.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})
	envB.gh.setCheckRuns(segB.Head, github.CheckRun{
		ID: 601, Name: "unit", AppID: 1, Status: "in_progress",
		CheckSuiteID: 801, HeadSHA: segB.Head, StartedAt: started,
	})
	runB := github.WorkflowRun{
		ID: 901, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: segB.Head,
		CheckSuiteID: 801, RunAttempt: 1, StartedAt: started, URL: "https://example.test/runs/901", PullRequests: []int{pr},
	}
	envB.gh.setWorkflowRuns(segB.Head, runB)
	envB.gh.setJobs(runB.ID, github.Job{ID: 22, RunID: runB.ID, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}})

	if err := envA.pollChecks(); err != nil {
		t.Fatalf("envA pollChecks: %v", err)
	}
	if got := envA.segment(segA.ID); got.State != checkStatePassed {
		t.Fatalf("envA segment state = %q, want passed", got.State)
	}
	if got := envB.segment(segB.ID); got.State != checkStateChecking {
		t.Fatalf("envB segment state = %q, want checking", got.State)
	}
	if events := envA.events(); len(events) != 3 {
		t.Fatalf("envA events = %d, want 3", len(events))
	}
	if events := envB.events(); len(events) != 0 {
		t.Fatalf("envB events = %d, want 0", len(events))
	}
	if runs := envB.runs(segB.ID); len(runs) != 0 {
		t.Fatalf("envB runs = %d, want 0", len(runs))
	}
	if runs := envA.runs(segA.ID); len(runs) != 1 || runs[0].Repo != envA.repo {
		t.Fatalf("envA runs = %+v", runs)
	}

	// startCheck on project A must not touch the same branch row in project B.
	segAStart := envA.seedSegment("train/main/start", "head-start", "segment", "accepted", nil, nil)
	segBStart := envB.seedSegment("train/main/start", "head-start", "segment", "accepted", nil, nil)
	adm := admission{Target: envA.target, SegmentID: int(segAStart.ID), Granted: true}
	if err := startCheck(context.Background(), envA.svc, envA.arb, envA.act, envA.actor, adm, envA.now); err != nil {
		t.Fatalf("envA startCheck: %v", err)
	}
	if got := envA.segment(segAStart.ID); got.State != "checking" {
		t.Fatalf("envA started segment state = %q, want checking", got.State)
	}
	if got := envB.segment(segBStart.ID); got.State != "accepted" {
		t.Fatalf("envB segment state after envA start = %q, want accepted", got.State)
	}
	if enqueued := envA.act.enqueuedSnapshot(); len(enqueued) != 1 || enqueued[0].repo != envA.repo || enqueued[0].intent.SegmentID != segAStart.ID {
		t.Fatalf("envA enqueued = %+v", enqueued)
	}
	if enqueued := envB.act.enqueuedSnapshot(); len(enqueued) != 0 {
		t.Fatalf("envB enqueued = %+v, want none", enqueued)
	}
	if actions := envB.actions(); len(actions) != 0 {
		t.Fatalf("envB actions = %+v, want none", actions)
	}
}

func TestCheckLifecycleContextAndStopping(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/ctx", "head-ctx", "segment", "checking", nil, nil)
	env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := stagePollChecks(ctx, env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); !errors.Is(err, context.Canceled) {
		t.Fatalf("stagePollChecks canceled error = %v, want context.Canceled", err)
	}
	if err := stageSchedule(ctx, env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); !errors.Is(err, context.Canceled) {
		t.Fatalf("stageSchedule canceled error = %v, want context.Canceled", err)
	}
	if got := env.segment(seg.ID); got.State != checkStateChecking {
		t.Fatalf("segment after canceled stages = %+v, want checking", got)
	}

	// Enqueue error from the action runtime releases the reservation.
	env2 := newLCEnv(t, nil)
	env2.seedTarget(nil)
	seg2 := env2.seedSegment("train/main/failenqueue", "head-failenqueue", "segment", "accepted", nil, nil)
	failing := &lcFailingAction{lcActionRuntime: newLCActionRuntime(env2.st)}
	adm := admission{Target: env2.target, SegmentID: int(seg2.ID), Granted: true}
	if err := startCheck(context.Background(), env2.svc, env2.arb, failing, env2.actor, adm, env2.now); err == nil {
		t.Fatal("startCheck with failing enqueue returned nil, want error")
	}
	if got := env2.segment(seg2.ID); got.State != "accepted" {
		t.Fatalf("segment after enqueue failure = %+v, want accepted", got)
	}
	if releases := env2.arb.releaseSnapshot(); len(releases) != 1 || releases[0].segmentID != int(seg2.ID) {
		t.Fatalf("releases = %+v, want one", releases)
	}
}

type lcFailingAction struct {
	*lcActionRuntime
}

func (a *lcFailingAction) Enqueue(context.Context, *gorm.DB, string, actionIntent) (int64, error) {
	return 0, errors.New("enqueue failed")
}
