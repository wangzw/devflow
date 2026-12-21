package train

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

// TestTickTargetMissingStaleNotFoundDoesNotOverwriteConcurrentUpdate checks a
// target-missing read that becomes stale while another operation updates the
// target does not invalidate the target or retire its actor.
func TestTickTargetMissingStaleNotFoundDoesNotOverwriteConcurrentUpdate(t *testing.T) {
	t.Run("concurrent submit", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.external = &submitTestExternal{}
		base := strings.Repeat("a", 40)
		branch := "train/main/stale-missing"
		head := strings.Repeat("b", 40)
		env.gh.setBranch("main", base)
		env.gh.setBranch(branch, head)
		env.seedBaselineTarget("main", base, tickTestBase.Add(-time.Hour))

		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var (
			callsMu sync.Mutex
			calls   int
			release sync.Once
		)
		unblock := func() { release.Do(func() { close(releaseCh) }) }
		t.Cleanup(unblock)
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
				return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "not found"}, true
			}
			return "", nil, false
		})

		tickDone := make(chan error, 1)
		go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("tick did not start reading target head")
		}

		type submitOutcome struct {
			resp SubmitResponse
			err  error
		}
		submitDone := make(chan submitOutcome, 1)
		go func() {
			resp, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
			})
			submitDone <- submitOutcome{resp: resp, err: err}
		}()
		var outcome submitOutcome
		select {
		case outcome = <-submitDone:
		case <-time.After(tickTestTimeout):
			unblock()
			t.Fatal("Submit did not finish during stale target-missing read")
		}
		if outcome.err != nil {
			unblock()
			t.Fatalf("Submit: %v", outcome.err)
		}
		if outcome.resp.State != "accepted" {
			unblock()
			t.Fatalf("Submit state = %q, want accepted", outcome.resp.State)
		}
		unblock()
		select {
		case err := <-tickDone:
			if err != nil {
				t.Fatalf("TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("TickNow did not finish")
		}

		seg := env.loadSegment(outcome.resp.SegmentID)
		if seg.State != "accepted" {
			t.Errorf("segment state = %q, want accepted", seg.State)
		}
		targetRow := env.loadTarget("main")
		if targetRow.InvalidAt != nil {
			t.Errorf("target invalid_at = %v, want nil", targetRow.InvalidAt)
		}
		if targetRow.NextBase != head {
			t.Errorf("target next_base = %q, want %q", targetRow.NextBase, head)
		}
		for _, event := range env.events("main") {
			if event.Type == "target_missing" || event.Type == "segment_voided" {
				t.Errorf("unexpected stale target-missing event: %+v", event)
			}
		}
		actor, ok := env.svc.actorByTarget("main")
		if !ok || actor == nil || actor.isStopping() {
			t.Fatalf("actor after stale target-missing = ok=%v actor=%p, want live actor", ok, actor)
		}
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("follow-up TickNow: %v", err)
		}
	})

	t.Run("concurrent baseline registration", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "", "", "", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)

		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var (
			callsMu sync.Mutex
			calls   int
			release sync.Once
		)
		unblock := func() { release.Do(func() { close(releaseCh) }) }
		t.Cleanup(unblock)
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
				return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "not found"}, true
			}
			return "recovered-head", nil, true
		})

		type registerOutcome struct {
			actor *targetActor
			err   error
		}
		registerDone := make(chan registerOutcome, 1)
		tickDone := make(chan error, 1)
		go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("tick did not start reading target head")
		}
		go func() {
			actor, perr := env.svc.actorFor(context.Background(), "main", targetAutoRegister)
			var err error
			if perr != nil {
				err = perr
			}
			registerDone <- registerOutcome{actor: actor, err: err}
		}()
		var registered registerOutcome
		select {
		case registered = <-registerDone:
		case <-time.After(tickTestTimeout):
			t.Fatal("actorFor did not finish")
		}
		unblock()
		select {
		case err := <-tickDone:
			if err != nil {
				t.Fatalf("TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("TickNow did not finish")
		}
		if registered.err != nil {
			t.Fatalf("actorFor: %v", registered.err)
		}
		if registered.actor == nil {
			t.Fatal("actorFor returned nil actor")
		}
		targetRow := env.loadTarget("main")
		if targetRow.InvalidAt != nil {
			t.Errorf("target invalid_at = %v, want nil", targetRow.InvalidAt)
		}
		if targetRow.TargetHead != "recovered-head" || targetRow.NextBase != "recovered-head" || targetRow.LastLandedHead != "recovered-head" {
			t.Errorf("target after registration = %+v, want recovered-head baseline", targetRow)
		}
		for _, event := range env.events("main") {
			if event.Type == "target_missing" {
				t.Errorf("unexpected target_missing event: %+v", event)
			}
		}
		actor, ok := env.svc.actorByTarget("main")
		if !ok || actor != registered.actor || actor.isStopping() {
			t.Fatalf("actor after stale target-missing = ok=%v same=%v stopping=%v, want live registered actor",
				ok, actor == registered.actor, actor != nil && actor.isStopping())
		}
	})
}

// TestAcceptedSegmentReservationSurvivesExpiredReconcile checks an accepted segment waiting for startCheck keeps its reservation through expired-reservation reconciliation and blocks over-admission.
func TestAcceptedSegmentReservationSurvivesExpiredReconcile(t *testing.T) {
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

	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-main")
	segS := env.seedSegment("main", "train/main/accepted-s", "base-s", "head-s", "accepted", nil)
	segS.AcceptedAt = tickTestBase.Add(-time.Minute)
	if err := env.svc.store.updateSegment(env.db, segS); err != nil {
		t.Fatalf("updating segment S accepted_at: %v", err)
	}
	env.gh.setBranch(segS.Branch, segS.Head)

	arb.Submit(segmentCandidate{
		Target: "main", SegmentID: int(segS.ID), Kind: "segment", AcceptedAt: segS.AcceptedAt,
		Pools: map[string]int{arbiterHostedPool: 1},
	})
	admissions := arb.Admit(env.clk.Now())
	if len(admissions) != 1 || !admissions[0].Granted || admissions[0].SegmentID != int(segS.ID) {
		t.Fatalf("initial admissions = %+v, want granted for %d", admissions, segS.ID)
	}
	if reservation, ok := arbiterTestReservation(arb, "main", int(segS.ID), arbiterHostedPool); !ok || reservation.Expired {
		t.Fatalf("initial reservation = %+v ok=%v, want unexpired", reservation, ok)
	}

	segR := env.seedSegment("main", "train/main/accepted-r", "base-r", "head-r", "accepted", nil)
	segR.AcceptedAt = tickTestBase.Add(-2 * time.Minute)
	if err := env.svc.store.updateSegment(env.db, segR); err != nil {
		t.Fatalf("updating segment R accepted_at: %v", err)
	}
	env.gh.setBranch(segR.Branch, segR.Head)

	env.clk.Advance(4 * time.Minute)
	poller := newCapacityPoller(env.svc, arb)
	if err := poller.refreshOnce(context.Background()); err != nil {
		t.Fatalf("capacity refresh: %v", err)
	}
	reconciledAt := tickTestBase.Add(4 * time.Minute)

	if got := env.loadSegment(segS.ID); got.State != "accepted" {
		t.Fatalf("segment S state after reconcile = %q, want accepted", got.State)
	}
	if got := env.loadSegment(segR.ID); got.State != "accepted" {
		t.Fatalf("segment R state after reconcile = %q, want accepted", got.State)
	}
	reservation, ok := arbiterTestReservation(arb, "main", int(segS.ID), arbiterHostedPool)
	if !ok {
		t.Fatal("reservation for accepted segment S was released by expired reconciliation")
	}
	if reservation.Expired || !reservation.CreatedAt.Equal(reconciledAt) {
		t.Errorf("reservation for S = %+v, want refreshed at %v", reservation, reconciledAt)
	}
	if _, ok := arbiterTestReservation(arb, "main", int(segR.ID), arbiterHostedPool); ok {
		t.Fatal("segment R was over-admitted while S held the only slot")
	}
	if got := arbiterTestReservationCount(arb); got != 1 {
		t.Errorf("arbiter reservations = %d, want 1", got)
	}

	actor := env.ensureActor("main")
	if err := startCheck(context.Background(), env.svc, arb, act, actor, admissions[0], env.clk.Now()); err != nil {
		t.Fatalf("startCheck: %v", err)
	}
	if got := env.loadSegment(segS.ID); got.State != "checking" {
		t.Fatalf("segment S state after startCheck = %q, want checking", got.State)
	}
	if _, ok := arbiterTestReservation(arb, "main", int(segS.ID), arbiterHostedPool); !ok {
		t.Fatal("reservation for S missing after startCheck")
	}
	if got := env.loadSegment(segR.ID); got.State != "accepted" {
		t.Errorf("segment R state after startCheck = %q, want accepted (no over-admission)", got.State)
	}
	if _, ok := arbiterTestReservation(arb, "main", int(segR.ID), arbiterHostedPool); ok {
		t.Error("reservation for R appeared after startCheck")
	}
	if got := arbiterTestReservationCount(arb); got != 1 {
		t.Errorf("arbiter reservations after startCheck = %d, want 1", got)
	}
}

// TestStageScheduleAdmissionUsesCurrentClock checks a slow tick round stamps new reservations with the current clock rather than the round start time.
func TestStageScheduleAdmissionUsesCurrentClock(t *testing.T) {
	limit := 1
	env := newTickTestEnv(t)
	env.svc.cfg.PollInterval = time.Minute
	env.svc.cfg.MaxConcurrentJobs = &limit
	arb := newArbiter(env.svc.cfg.SelfHostedLabels, env.svc.cfg.MaxConcurrentJobs)
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.arb = arb
	env.svc.act = act

	env.seedBaselineTarget("main", "target-head", tickTestBase.Add(-time.Hour))
	seg := env.seedSegment("main", "train/main/slow-admit", "base-slow", "head-slow-admit", "accepted", nil)
	open, err := env.svc.store.openSegments(env.db, env.repo, "main")
	if err != nil {
		t.Fatalf("loading open segments: %v", err)
	}
	roundStart := tickTestBase.Add(-5 * time.Minute)
	st := &tickState{
		Target:     env.loadTarget("main"),
		Open:       open,
		At:         roundStart,
		ObservedAt: roundStart,
	}
	actor := env.ensureActor("main")
	if err := stageSchedule(context.Background(), env.svc, arb, act, actor, st, roundStart); err != nil {
		t.Fatalf("stageSchedule: %v", err)
	}
	if got := env.loadSegment(seg.ID); got.State != "checking" {
		t.Fatalf("segment state = %q, want checking", got.State)
	}
	reservation, ok := arbiterTestReservation(arb, "main", int(seg.ID), arbiterHostedPool)
	if !ok {
		t.Fatal("reservation missing after slow schedule")
	}
	if reservation.Expired {
		t.Errorf("reservation = %+v, want unexpired", reservation)
	}
	if !reservation.CreatedAt.Equal(env.clk.Now()) {
		t.Errorf("reservation created_at = %v, want current clock %v", reservation.CreatedAt, env.clk.Now())
	}
}

// TestStopInterruptsBlockedSyncRegistration checks Stop cancels a train.sync blocked on target registration, returns 500 with one service-stop INFO log, and leaves no new actor or baseline.
func TestStopInterruptsBlockedSyncRegistration(t *testing.T) {
	env := newTickTestEnv(t)
	capture := &stopTickLogHandler{}
	env.svc.logger = slog.New(capture)
	env.svc.cfg.PollInterval = time.Hour
	env.gh.setBranch("main", "old-head")
	env.seedBaselineTarget("main", "old-head", tickTestBase.Add(-time.Hour))
	invalid := tickTestBase
	row := env.loadTarget("main")
	row.InvalidAt = &invalid
	if err := env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("marking target invalid: %v", err)
	}

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var (
		enterOnce sync.Once
		release   sync.Once
	)
	unblock := func() { release.Do(func() { close(releaseCh) }) }
	t.Cleanup(unblock)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return "", ctx.Err(), true
		case <-releaseCh:
			return "head-main", nil, true
		}
	})

	results := make(chan stopTickSyncResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- stopTickSyncResult{resp: resp, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(stopTickReadWait):
		t.Fatal("Sync registration did not start reading target head")
	}
	started := time.Now()
	stopCtx, cancelStop := context.WithTimeout(context.Background(), stopTickReadWait)
	err := env.svc.Stop(stopCtx)
	cancelStop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(started); elapsed > stopTickReadWait {
		t.Fatalf("Stop took %s, want within %s", elapsed, stopTickReadWait)
	}
	result := waitForStopTickSyncResult(t, results)
	if result.err == nil {
		t.Fatal("Sync succeeded after Stop")
	}
	stopTickRequireInternal500(t, "Sync", result.err)
	records := waitForStopTickLogRecords(t, capture, "train sync interrupted by service stop", 1)
	if len(records) != 1 || records[0].level != slog.LevelInfo {
		t.Fatalf("service stop log records = %+v, want one INFO", records)
	}
	for _, rec := range capture.snapshot() {
		if rec.level == slog.LevelError {
			t.Errorf("unexpected ERROR log after Stop: %+v", rec)
		}
	}
	unblock()
	time.Sleep(50 * time.Millisecond)
	targetRow := env.loadTarget("main")
	if targetRow.InvalidAt == nil || !targetRow.InvalidAt.Equal(invalid) {
		t.Errorf("target invalid_at after Stop = %v, want %v", targetRow.InvalidAt, invalid)
	}
	if targetRow.TargetHead != "old-head" || targetRow.NextBase != "old-head" || targetRow.LastLandedHead != "old-head" {
		t.Errorf("target baseline after Stop = %+v, want old-head unchanged", targetRow)
	}
	if actor, ok := env.svc.actorByTarget("main"); ok {
		t.Errorf("actor created after Stop: %v", actor)
	}
}

// TestSyncWaitingLockDoesNotStartAfterDeadline checks releasing the work lock after the sync deadline has passed starts no new tick and returns 504.
func TestSyncWaitingLockDoesNotStartAfterDeadline(t *testing.T) {
	env := newTickTestEnv(t)
	capture := &stopTickLogHandler{}
	env.svc.logger = slog.New(capture)
	env.svc.cfg.PollInterval = time.Hour
	manual := newSubmitTestClock(tickTestBase)
	env.svc.clock = manual
	env.gh.setBranch("main", "head-deadline")
	env.seedBaselineTarget("main", "head-deadline", tickTestBase.Add(-time.Hour))

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var (
		callsMu sync.Mutex
		calls   int
		release sync.Once
	)
	unblock := func() { release.Do(func() { close(releaseCh) }) }
	t.Cleanup(unblock)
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
		return "head-deadline", nil, true
	})

	firstDone := make(chan error, 1)
	go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("first tick did not start")
	}
	results := make(chan stopTickSyncResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- stopTickSyncResult{resp: resp, err: err}
	}()
	tickTestWaitWaiter(t, env.svc, "main")
	manual.Advance(syncTimeout)
	unblock()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first TickNow: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("first TickNow did not finish")
	}
	result := waitForStopTickSyncResult(t, results)
	wi5RequireProblemCode(t, result.err, errorCodeTimeout, http.StatusGatewayTimeout)
	if got := stopTickBranchHeadCount(env.gh, "main"); got != 1 {
		t.Errorf("target head reads after expired sync deadline = %d, want 1", got)
	}
	if got := len(env.events("main")); got != 0 {
		t.Errorf("events after expired sync deadline = %d, want 0", got)
	}
	if env.svc.workLock("main").held() {
		t.Fatal("work lock still held after expired sync deadline")
	}
	wi5AssertSyncTimeoutLogs(t, capture)
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow after deadline refusal: %v", err)
	}
	if got := stopTickBranchHeadCount(env.gh, "main"); got != 2 {
		t.Errorf("target head reads after follow-up tick = %d, want 2", got)
	}
}

// TestRunTickContextEndAfterTickFinishedReturnsResult checks cancelling the caller context after a tick finishes but before its result handoff still yields the tick result.
func TestRunTickContextEndAfterTickFinishedReturnsResult(t *testing.T) {
	env := newTickTestEnv(t)
	env.gh.setBranch("main", "head-19")
	env.seedBaselineTarget("main", "head-19", tickTestBase.Add(-time.Hour))

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var (
		enterOnce sync.Once
		release   sync.Once
	)
	unblock := func() { release.Do(func() { close(releaseCh) }) }
	t.Cleanup(unblock)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-releaseCh:
			return "head-19", nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(ctx, "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not start")
	}
	env.svc.mu.Lock()
	unblock()
	deadline := time.Now().Add(tickTestTimeout)
	for env.svc.workLock("main").held() {
		if time.Now().After(deadline) {
			env.svc.mu.Unlock()
			t.Fatal("tick did not release the work lock")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	var earlyErr error
	early := false
	select {
	case earlyErr = <-tickDone:
		early = true
	case <-time.After(200 * time.Millisecond):
	}
	env.svc.mu.Unlock()
	if early {
		t.Fatalf("TickNow returned before completion handoff: error = %v", earlyErr)
	}
	select {
	case err := <-tickDone:
		if err != nil {
			t.Fatalf("TickNow error = %v, want nil result after tick finished", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("TickNow did not return after completion handoff")
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	if env.svc.workLock("main").held() {
		t.Fatal("work lock still held after WaitIdle")
	}
	if got := stopTickBranchHeadCount(env.gh, "main"); got != 1 {
		t.Errorf("target head reads = %d, want 1", got)
	}
}
