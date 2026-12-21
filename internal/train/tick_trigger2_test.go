package train

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/metrics"
)

// wi5TriggerGitHub adds the checks and capacity methods the tick pipeline and
// capacity poller call to the shared tick GitHub fixture.
type wi5TriggerGitHub struct {
	*tickTestGitHub

	mu         sync.Mutex
	runners    github.RunnerStatus
	inProgress int
}

func (g *wi5TriggerGitHub) RequiredChecks(context.Context, string) (github.RequiredChecks, error) {
	return github.RequiredChecks{}, nil
}

func (g *wi5TriggerGitHub) CheckRuns(context.Context, string, github.CheckFilter) ([]github.CheckRun, error) {
	return nil, nil
}

func (g *wi5TriggerGitHub) CommitStatuses(context.Context, string, []string) ([]github.CommitStatus, error) {
	return nil, nil
}

func (g *wi5TriggerGitHub) Runners(context.Context, []string) (github.RunnerStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runners, nil
}

func (g *wi5TriggerGitHub) InProgressJobs(context.Context) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inProgress, nil
}

// wi5RequireProblemCode checks the shared error code suffix and HTTP status
// through the Problem() carrier implemented by both error contracts.
func wi5RequireProblemCode(t *testing.T, err error, wantCode apperr.Code, wantStatus int) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s (%d)", wantCode, wantStatus)
	}
	var carrier interface {
		Problem() speedhttp.Problem
	}
	if !errors.As(err, &carrier) {
		t.Fatalf("error = %v (%T), want an error with a problem document", err, err)
	}
	problem := carrier.Problem()
	code := problem.Type
	for i := len(code) - 1; i >= 0; i-- {
		if code[i] == ':' {
			code = code[i+1:]
			break
		}
	}
	if problem.Status != wantStatus || code != string(wantCode) {
		t.Fatalf("problem = %d %q (code %q), want %d %q", problem.Status, problem.Type, code, wantStatus, wantCode)
	}
}

// TestSecondTickWaitsForWorkLockBeforeReadingTargetHead checks a second round waits for the first round to finish before reading the target head, so a landing is not repeated or misclassified as external.
func TestSecondTickWaitsForWorkLockBeforeReadingTargetHead(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "base-11", tickTestBase.Add(-time.Hour))
	branch := "train/main/row11"
	seg := env.seedSegment("main", branch, "base-11", "head-11", "passed", nil)
	env.gh.setBranch("main", seg.Base)
	env.gh.setBranch(branch, seg.Head)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != branch {
			return "", nil, false
		}
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-releaseCh:
			return seg.Head, nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})

	firstDone := make(chan error, 1)
	go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("first tick did not block reading the segment branch head")
	}
	if calls := stopTickBranchHeadCount(env.gh, "main"); calls != 1 {
		t.Fatalf("target head reads before second tick = %d, want 1", calls)
	}
	env.gh.setBranch("main", seg.Head)

	secondDone := make(chan error, 1)
	go func() { secondDone <- env.svc.TickNow(context.Background(), "main") }()
	tickTestWaitWaiter(t, env.svc, "main")
	time.Sleep(200 * time.Millisecond)
	if calls := stopTickBranchHeadCount(env.gh, "main"); calls != 1 {
		t.Fatalf("second tick read the target head while the first held the work lock: calls = %d, want 1", calls)
	}
	release()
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
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	var landed, external int
	for _, event := range env.events("main") {
		switch event.Type {
		case "segment_landed":
			landed++
		case "target_changed_externally":
			external++
		}
	}
	if landed != 1 {
		t.Errorf("segment_landed events = %d, want 1; events = %+v", landed, env.events("main"))
	}
	if external != 0 {
		t.Errorf("target_changed_externally events = %d, want 0; events = %+v", external, env.events("main"))
	}
	row := env.loadTarget("main")
	if row.TargetHead != seg.Head || row.LastLandedHead != seg.Head || row.NextBase != seg.Head {
		t.Errorf("target after landing = %+v, want head %s", row, seg.Head)
	}
}

// TestSyncDuringTargetMissingCleanupUsesNewActor checks train.sync waiting on the work lock resolves against the target row after a target-missing round and uses the replacement actor.
func TestSyncDuringTargetMissingCleanupUsesNewActor(t *testing.T) {
	runCase := func(t *testing.T, restore bool) {
		env := newTickTestEnv(t)
		env.seedBaselineTarget("main", "old-head", tickTestBase.Add(-time.Hour))
		env.gh.setBranch("main", "old-head")
		oldActor := env.ensureActor("main")

		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var callsMu sync.Mutex
		calls := 0
		var enterOnce, releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			callsMu.Lock()
			calls++
			n := calls
			callsMu.Unlock()
			if n == 1 {
				enterOnce.Do(func() { close(entered) })
				select {
				case <-releaseCh:
				case <-ctx.Done():
					return "", ctx.Err(), true
				}
				return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "not found"}, true
			}
			return "", nil, false
		})

		var recoverMu sync.Mutex
		var recovered *targetActor
		var recoverErr error
		hook := &tickTestTargetMissingHook{}
		if restore {
			hook.fn = func(ctx context.Context, _ *targetActor, _ *tickState, _ voidOutcome) error {
				env.gh.setBranch("main", "back-head")
				recoverCtx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
				defer cancel()
				actor, perr := env.svc.actorFor(recoverCtx, "main", targetAutoRegister)
				recoverMu.Lock()
				recovered = actor
				recoverErr = nil
				if perr != nil {
					recoverErr = perr
				}
				recoverMu.Unlock()
				return nil
			}
		}
		env.svc.targetMissingHook = hook

		firstDone := make(chan error, 1)
		go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("first tick did not start reading target head")
		}
		type syncOutcome struct {
			resp SyncResponse
			err  error
		}
		syncDone := make(chan syncOutcome, 1)
		go func() {
			resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			syncDone <- syncOutcome{resp: resp, err: err}
		}()
		tickTestWaitWaiter(t, env.svc, "main")
		release()

		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("first TickNow did not finish")
		}
		var outcome syncOutcome
		select {
		case outcome = <-syncDone:
		case <-time.After(tickTestTimeout):
			t.Fatal("Sync did not finish")
		}

		if restore {
			if outcome.err != nil {
				t.Fatalf("Sync error = %v, want success", outcome.err)
			}
			recoverMu.Lock()
			rec := recovered
			recErr := recoverErr
			recoverMu.Unlock()
			if recErr != nil || rec == nil || rec == oldActor {
				t.Fatalf("recovery actor nil=%v same=%v err=%v, want distinct live actor", rec == nil, rec == oldActor, recErr)
			}
			if calls := stopTickBranchHeadCount(env.gh, "main"); calls != 3 {
				t.Errorf("target head reads = %d, want 3 (first tick, re-registration, replacement tick)", calls)
			}
			row := env.loadTarget("main")
			if row.InvalidAt != nil || row.TargetHead != "back-head" || row.NextBase != "back-head" || row.LastLandedHead != "back-head" {
				t.Errorf("target after restored Sync = %+v, want back-head baseline", row)
			}
		} else {
			if outcome.err == nil {
				t.Fatalf("Sync succeeded with %+v, want 404 target branch does not exist", outcome.resp)
			}
			wi5RequireProblemCode(t, outcome.err, apperr.NotFound, http.StatusNotFound)
			if calls := stopTickBranchHeadCount(env.gh, "main"); calls != 1 {
				t.Errorf("target head reads = %d, want 1 (no GitHub read after target missing)", calls)
			}
			if row := env.loadTarget("main"); row.InvalidAt == nil {
				t.Errorf("target invalid_at = nil, want marked invalid")
			}
			if actor, ok := env.svc.actorByTarget("main"); ok {
				t.Errorf("actor %p still registered after target missing", actor)
			}
		}
	}
	t.Run("restored", func(t *testing.T) { runCase(t, true) })
	t.Run("not restored", func(t *testing.T) { runCase(t, false) })
}

// TestCapacityPollSkipsBlockedTickAndExpiredReservationIsReconciledLater checks a capacity poll returns while the target tick is blocked and leaves the expired reservation for the next tick.
func TestCapacityPollSkipsBlockedTickAndExpiredReservationIsReconciledLater(t *testing.T) {
	limit := 1
	env := newTickTestEnv(t)
	env.svc.cfg.PollInterval = time.Minute
	env.svc.cfg.MaxConcurrentJobs = &limit
	arb := newArbiter(env.svc.cfg.SelfHostedLabels, env.svc.cfg.MaxConcurrentJobs)
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.arb = arb
	env.svc.act = act
	env.svc.stagesHook = checkLifecycleStages{}
	env.svc.tickExtension = newPipelineDeps(env.svc, arb, act)
	env.svc.githubClient = &wi5TriggerGitHub{tickTestGitHub: env.gh}

	env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
	seg := env.seedSegment("main", "train/main/row13", "base-13", "seg-13", "accepted", nil)
	env.gh.setBranch("main", "head-0")
	env.gh.setBranch(seg.Branch, seg.Head)

	arb.UpdateSnapshot(capacitySnapshot{
		SelfHosted:        map[string]runnerCapacity{},
		MaxConcurrentJobs: &limit,
		PoolConflicts:     map[string]bool{},
		ObservedAt:        tickTestBase,
	})
	arb.Submit(segmentCandidate{
		Target: "main", SegmentID: int(seg.ID), Kind: "segment", AcceptedAt: tickTestBase,
		Pools: map[string]int{arbiterHostedPool: 1},
	})
	if admissions := arb.Admit(tickTestBase); len(admissions) != 1 || !admissions[0].Granted {
		t.Fatalf("initial admission = %+v, want granted", admissions)
	}
	if _, ok := arbiterTestReservation(arb, "main", int(seg.ID), arbiterHostedPool); !ok {
		t.Fatal("reservation missing before expiry")
	}
	env.clk.Advance(4 * time.Minute)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-releaseCh:
			return "head-0", nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not block reading target head")
	}
	poller := newCapacityPoller(env.svc, arb)
	if err := poller.refreshOnce(context.Background()); err != nil {
		t.Fatalf("capacity poll error = %v, want nil", err)
	}
	reservation, ok := arbiterTestReservation(arb, "main", int(seg.ID), arbiterHostedPool)
	if !ok || !reservation.Expired {
		t.Fatalf("reservation after skipped poll = %+v ok=%v, want Expired", reservation, ok)
	}
	release()
	select {
	case err := <-tickDone:
		if err != nil {
			t.Fatalf("first TickNow: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("first TickNow did not finish")
	}
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("follow-up TickNow: %v", err)
	}
	expectedAt := tickTestBase.Add(4 * time.Minute)
	reservation, ok = arbiterTestReservation(arb, "main", int(seg.ID), arbiterHostedPool)
	if !ok || reservation.Expired || !reservation.CreatedAt.Equal(expectedAt) {
		t.Fatalf("reservation after reconcile = %+v ok=%v, want refreshed unexpired at %v", reservation, ok, expectedAt)
	}
}

// TestTickNowContextEndDoesNotStopRunningTick checks canceling TickNow's context returns early while WaitIdle still waits for the running tick.
func TestTickNowContextEndDoesNotStopRunningTick(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-15", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-15")

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-releaseCh:
			return "head-15", nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})
	waitCtx, cancelWait := context.WithCancel(context.Background())
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(waitCtx, "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not start")
	}
	cancelWait()
	select {
	case err := <-tickDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TickNow error = %v, want context canceled", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("TickNow did not return after its context ended")
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err := env.svc.WaitIdle(idleCtx)
	cancelIdle()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle while tick still running = %v, want deadline exceeded", err)
	}
	release()
	finalCtx, cancelFinal := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelFinal()
	if err := env.svc.WaitIdle(finalCtx); err != nil {
		t.Fatalf("WaitIdle after release: %v", err)
	}
}

// TestTickDurationExcludesWorkLockWait checks the first round's duration covers its blocked run and the waiting second round records a zero duration.
func TestTickDurationExcludesWorkLockWait(t *testing.T) {
	env := newTickTestEnv(t)
	recorder, reader := metrics.NewWithMeterProvider(nil)
	env.svc.recorder = projectMetricsRecorder{base: recorder, project: env.project.Name}
	env.seedBaselineTarget("main", "head-16", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-16")

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	var callsMu sync.Mutex
	calls := 0
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		callsMu.Lock()
		calls++
		n := calls
		callsMu.Unlock()
		if n == 1 {
			close(entered)
			select {
			case <-releaseCh:
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		}
		return "head-16", nil, true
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
	release()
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
	histograms := reader.Histograms()
	if len(histograms) != 1 {
		t.Fatalf("histograms = %+v, want one tick duration series", histograms)
	}
	got := histograms[0]
	if tickDurationMetricName != "devflow_tick_duration_seconds" {
		t.Errorf("tickDurationMetricName = %q, want devflow_tick_duration_seconds", tickDurationMetricName)
	}
	if got.Name != tickDurationMetricName {
		t.Errorf("histogram name = %q, want %q", got.Name, tickDurationMetricName)
	}
	if got.Labels["target"] != "main" || got.Labels["project"] != env.project.Name {
		t.Errorf("histogram labels = %v, want target=main project=%s", got.Labels, env.project.Name)
	}
	if got.Count != 2 {
		t.Errorf("histogram count = %d, want 2", got.Count)
	}
	if math.Abs(got.Sum-10) > 1e-6 {
		t.Errorf("histogram sum = %v, want 10s", got.Sum)
	}
	if len(got.Counts) == 0 || got.Counts[0] != 1 {
		t.Errorf("histogram first bucket count = %v, want 1 (the zero-duration second tick)", got.Counts)
	}
}

// TestPauseReturnsWhileUnknownLandingCompareCommitsBlocked checks pausing a target does not wait behind a blocked CompareCommits ancestry check.
func TestPauseReturnsWhileUnknownLandingCompareCommitsBlocked(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedTarget("main", "external-head", "seg-head", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/row17", "base-0", "seg-head", "passed", nil)
	env.gh.setBranch("main", "external-head")
	env.gh.setBranch(seg.Branch, seg.Head)
	env.seedLandAction(seg, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
	env.ext.err = errLocalAncestryUnavailable

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setCompareFn(func(context.Context, string, string) (github.CommitRelation, error) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-releaseCh
		return github.CommitDiverged, nil
	})
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not block in CompareCommits")
	}
	type pauseOutcome struct {
		resp PauseResponse
		err  error
	}
	pauseDone := make(chan pauseOutcome, 1)
	go func() {
		resp, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "hold", RequestedBy: "ops"})
		pauseDone <- pauseOutcome{resp: resp, err: err}
	}()
	var pause pauseOutcome
	select {
	case pause = <-pauseDone:
	case <-time.After(tickTestTimeout):
		release()
		t.Fatal("Pause did not return while CompareCommits was blocked")
	}
	if pause.err != nil {
		t.Fatalf("Pause: %v", pause.err)
	}
	if pause.resp.State != "paused" {
		t.Fatalf("Pause state = %q, want paused", pause.resp.State)
	}
	release()
	select {
	case err := <-tickDone:
		if err != nil {
			t.Fatalf("TickNow: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("TickNow did not finish after release")
	}
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Errorf("segment after ancestor-diverged external change = %q, want voided", got.State)
	}
	if target := env.loadTarget("main"); target.TargetHead != "external-head" {
		t.Errorf("target head = %q, want external-head", target.TargetHead)
	}
	if target := env.loadTarget("main"); !target.Paused {
		t.Errorf("target paused = false after Pause")
	}
}
