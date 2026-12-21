package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type checkTickClock struct {
	mu  sync.Mutex
	now time.Time
}

func newCheckTickClock(now time.Time) *checkTickClock {
	return &checkTickClock{now: now}
}

func (c *checkTickClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (*checkTickClock) After(time.Duration) <-chan time.Time { return nil }

func (c *checkTickClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func blockCheckTickActor(t *testing.T, actor *targetActor) func() {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	go func() {
		_ = actor.run(context.Background(), func() error {
			close(started)
			<-release
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(tickTestTimeout):
		t.Fatal("blocking actor task did not start")
	}
	return unblock
}

func checkTickUpdateTarget(t *testing.T, env *lcEnv, mutate func(*targetRow)) {
	t.Helper()
	row, found, err := env.st.targetByKey(env.db, env.repo, env.target)
	if err != nil || !found {
		t.Fatalf("loading target: found=%v err=%v", found, err)
	}
	mutate(&row)
	if err := env.st.updateTarget(env.db, row); err != nil {
		t.Fatalf("updating target: %v", err)
	}
}

func checkTickSetTargetPausedOrBroken(t *testing.T, env *lcEnv, broken bool, disabled bool) {
	t.Helper()
	checkTickUpdateTarget(t, env, func(row *targetRow) {
		if broken {
			if disabled {
				since := env.now
				row.BrokenAt = &since
				row.BrokenHead = row.TargetHead
			} else {
				row.BrokenAt = nil
				row.BrokenHead = ""
				row.BrokenDetail = ""
				row.FixSegmentID = nil
			}
			return
		}
		if disabled {
			since := env.now
			row.Paused = true
			row.PausedSince = &since
			row.PausedReason = "schedule test"
		} else {
			row.Paused = false
			row.PausedSince = nil
			row.PausedReason = ""
		}
	})
}

// TestStartCheckReservationPausedOrBrokenTarget checks a segment admitted before a pause or breakage keeps its reservation through a rejected scheduling pass and through startCheck once restored.
func TestStartCheckReservationPausedOrBrokenTarget(t *testing.T) {
	cases := []struct {
		name   string
		broken bool
	}{
		{name: "paused", broken: false},
		{name: "broken", broken: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit := 1
			env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) {
				cfg.MaxConcurrentJobs = &limit
			})
			arb := newArbiter(nil, &limit)
			env.seedTarget(nil)
			seg := env.seedSegment("train/main/reserve-"+tc.name, "head-"+tc.name, "segment", "accepted", nil, nil)
			ctx := context.Background()

			admissions, err := env.svc.collectScheduleAdmissions(ctx, arb, env.repo, env.now)
			if err != nil {
				t.Fatalf("first collectScheduleAdmissions: %v", err)
			}
			if len(admissions) != 1 || !admissions[0].Granted || admissions[0].Target != env.target || admissions[0].SegmentID != int(seg.ID) {
				t.Fatalf("first admissions = %+v, want one granted for segment %d", admissions, seg.ID)
			}
			if _, ok := arbiterTestReservation(arb, env.target, int(seg.ID), arbiterHostedPool); !ok {
				t.Fatal("reservation missing after first admission")
			}

			checkTickSetTargetPausedOrBroken(t, env, tc.broken, true)
			if _, err := env.svc.collectScheduleAdmissions(ctx, arb, env.repo, env.now); err != nil {
				t.Fatalf("collectScheduleAdmissions while disabled: %v", err)
			}
			if _, ok := arbiterTestReservation(arb, env.target, int(seg.ID), arbiterHostedPool); !ok {
				t.Fatal("reservation was released while target was paused or broken")
			}

			checkTickSetTargetPausedOrBroken(t, env, tc.broken, false)
			if err := startCheck(ctx, env.svc, arb, env.act, env.actor, admissions[0], env.now); err != nil {
				t.Fatalf("startCheck after restore: %v", err)
			}
			if got := env.segment(seg.ID); got.State != "checking" {
				t.Fatalf("segment state after restored startCheck = %q, want checking", got.State)
			}
			if _, ok := arbiterTestReservation(arb, env.target, int(seg.ID), arbiterHostedPool); !ok {
				t.Fatal("reservation missing after restored startCheck")
			}
		})

		t.Run(tc.name+"-not-restored", func(t *testing.T) {
			limit := 1
			env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) {
				cfg.MaxConcurrentJobs = &limit
			})
			arb := newArbiter(nil, &limit)
			env.seedTarget(nil)
			seg := env.seedSegment("train/main/reserve-"+tc.name+"-stay", "head-"+tc.name+"-stay", "segment", "accepted", nil, nil)
			ctx := context.Background()

			admissions, err := env.svc.collectScheduleAdmissions(ctx, arb, env.repo, env.now)
			if err != nil || len(admissions) != 1 || !admissions[0].Granted {
				t.Fatalf("first admissions = %+v err=%v, want one granted", admissions, err)
			}
			checkTickSetTargetPausedOrBroken(t, env, tc.broken, true)
			if _, err := env.svc.collectScheduleAdmissions(ctx, arb, env.repo, env.now); err != nil {
				t.Fatalf("collectScheduleAdmissions while disabled: %v", err)
			}
			if err := startCheck(ctx, env.svc, arb, env.act, env.actor, admissions[0], env.now); err != nil {
				t.Fatalf("startCheck while disabled: %v", err)
			}
			if got := env.segment(seg.ID); got.State != "accepted" {
				t.Fatalf("segment state after disabled startCheck = %q, want accepted", got.State)
			}
			if _, ok := arbiterTestReservation(arb, env.target, int(seg.ID), arbiterHostedPool); ok {
				t.Fatal("reservation remained after disabled startCheck")
			}
			for _, row := range env.actions() {
				if row.Kind == actionKindCreateCheckRequest {
					t.Fatalf("create_check_request action was enqueued while disabled: %+v", row)
				}
			}
		})
	}
}

// TestStageScheduleConcurrentTestAndActorGoroutine checks scheduling from the test goroutine and an actor task yields one action and one reservation per segment.
func TestStageScheduleConcurrentTestAndActorGoroutine(t *testing.T) {
	const rounds = 100
	limit := rounds
	env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) {
		cfg.MaxConcurrentJobs = &limit
	})
	arb := newArbiter(nil, &limit)
	env.seedTarget(nil)

	segmentIDs := make([]int64, 0, rounds)
	for round := 0; round < rounds; round++ {
		seg := env.seedSegment(
			fmt.Sprintf("train/main/concurrent-%d", round),
			fmt.Sprintf("head-concurrent-%d", round),
			"segment", "accepted", nil, nil,
		)
		segmentIDs = append(segmentIDs, seg.ID)
		ctx, cancel := context.WithTimeout(context.Background(), engineTestHang)
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs <- stageSchedule(ctx, env.svc, arb, env.act, env.actor, env.tickState(), env.now)
		}()
		go func() {
			defer wg.Done()
			errs <- env.actor.run(ctx, func() error {
				return stageSchedule(context.WithoutCancel(ctx), env.svc, arb, env.act, env.actor, env.tickState(), env.now)
			})
		}()
		wg.Wait()
		close(errs)
		cancel()
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d stageSchedule: %v", round, err)
			}
		}
		if got := env.segment(seg.ID); got.State != "checking" {
			t.Fatalf("round %d segment state = %q, want checking", round, got.State)
		}
		if _, ok := arbiterTestReservation(arb, env.target, int(seg.ID), arbiterHostedPool); !ok {
			t.Fatalf("round %d reservation missing", round)
		}
	}

	actions := env.actions()
	perSegment := make(map[int64]int)
	for _, row := range actions {
		if row.Kind != actionKindCreateCheckRequest {
			t.Fatalf("unexpected action kind %q", row.Kind)
		}
		var intent actionIntent
		if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil {
			t.Fatalf("decoding action intent %q: %v", row.Intent, err)
		}
		perSegment[intent.SegmentID]++
	}
	if len(perSegment) != rounds {
		t.Fatalf("segments with create actions = %d, want %d", len(perSegment), rounds)
	}
	for _, id := range segmentIDs {
		if perSegment[id] != 1 {
			t.Errorf("segment %d create_check_request actions = %d, want 1", id, perSegment[id])
		}
	}
	if got := arbiterTestReservationCount(arb); got != rounds {
		t.Errorf("arbiter reservations = %d, want %d", got, rounds)
	}
}

// TestTickCommitTimesAfterActorRelease checks tick stages sample event and state times inside the queued transaction.
func TestTickCommitTimesAfterActorRelease(t *testing.T) {
	const advance = 5 * time.Minute

	t.Run("failure timeout", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		failedAt := now.Add(-31 * time.Minute)
		seg := wi4SeedFailedSegment(t, env, "main", "train/main/commit-ft", "target-head", "head-commit-ft", "failed", nil, &failedAt)
		st := wi4FailureTimeoutState(env, "main", now)
		actor := env.ensureActor("main")
		release := blockCheckTickActor(t, actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			_, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor, st, now, 30*time.Minute)
			done <- err
		}()
		actorTestWaitPending(t, actor, 2)
		env.clk.Advance(advance)
		commitAt := now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("stageFailureTimeout: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("stageFailureTimeout did not finish")
		}
		got := env.loadSegment(seg.ID)
		if got.State != "voided" || got.Ended == nil || !got.Ended.Equal(commitAt) {
			t.Fatalf("segment after failure timeout = %+v, want voided ended %v", got, commitAt)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_voided" || !events[0].At.Equal(commitAt) {
			t.Fatalf("events after failure timeout = %+v, want segment_voided at %v", events, commitAt)
		}
	})

	t.Run("target missing", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		actor := env.ensureActor("main")
		row := env.loadTarget("main")
		release := blockCheckTickActor(t, actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			done <- actor.tickTargetMissing(context.Background(), newTargetSnapshot(row), now)
		}()
		actorTestWaitPending(t, actor, 2)
		env.clk.Advance(advance)
		commitAt := now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("tickTargetMissing: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("tickTargetMissing did not finish")
		}
		row = env.loadTarget("main")
		if row.InvalidAt == nil || !row.InvalidAt.Equal(commitAt) {
			t.Fatalf("target invalid_at = %v, want %v", row.InvalidAt, commitAt)
		}
		events := env.events("main")
		sawMissing := false
		for _, ev := range events {
			if ev.Type == "target_missing" {
				sawMissing = true
				if !ev.At.Equal(commitAt) {
					t.Fatalf("target_missing at = %v, want %v", ev.At, commitAt)
				}
			}
		}
		if !sawMissing {
			t.Fatalf("events = %+v, want target_missing", events)
		}
	})

	t.Run("external change", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "head-0", now.Add(-time.Hour))
		actor := env.ensureActor("main")
		release := blockCheckTickActor(t, actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			_, err := actor.judgeTargetHead(context.Background(), env.gh, "new-head", now)
			done <- err
		}()
		actorTestWaitPending(t, actor, 2)
		env.clk.Advance(advance)
		commitAt := now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("judgeTargetHead: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("judgeTargetHead did not finish")
		}
		row := env.loadTarget("main")
		if row.TargetHead != "new-head" || !row.Updated.Equal(commitAt) {
			t.Fatalf("target after external change = %+v, want head new-head updated %v", row, commitAt)
		}
		events := env.events("main")
		sawExternal := false
		for _, ev := range events {
			if ev.Type == "target_changed_externally" {
				sawExternal = true
				if !ev.At.Equal(commitAt) {
					t.Fatalf("target_changed_externally at = %v, want %v", ev.At, commitAt)
				}
			}
		}
		if !sawExternal {
			t.Fatalf("events = %+v, want target_changed_externally", events)
		}
	})

	t.Run("branch change", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "orig-head", now.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/commit-branch", "orig-head", "orig-head", "accepted", nil)
		env.gh.setBranch(seg.Branch, "changed-head")
		actor := env.ensureActor("main")
		release := blockCheckTickActor(t, actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			_, hookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "orig-head", now)
			done <- errors.Join(hookErr, err)
		}()
		actorTestWaitPending(t, actor, 2)
		env.clk.Advance(advance)
		commitAt := now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("tickBranchHeads: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("tickBranchHeads did not finish")
		}
		got := env.loadSegment(seg.ID)
		if got.State != "voided" || got.Ended == nil || !got.Ended.Equal(commitAt) {
			t.Fatalf("segment after branch change = %+v, want voided ended %v", got, commitAt)
		}
		row := env.loadTarget("main")
		if !row.Updated.Equal(commitAt) {
			t.Fatalf("target updated = %v, want %v", row.Updated, commitAt)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_voided" || !events[0].At.Equal(commitAt) {
			t.Fatalf("events after branch change = %+v, want segment_voided at %v", events, commitAt)
		}
	})

	t.Run("poll checks", func(t *testing.T) {
		env := newLCEnv(t, nil)
		clk := newCheckTickClock(env.now)
		env.svc.clock = clk
		env.seedTarget(func(row *targetRow) {
			row.Paused = true
			row.PausedSince = lcTimePtr(env.now)
			row.PausedReason = "time test"
		})
		pr := 131
		seg := env.seedSegment("train/main/commit-poll", "head-commit-poll", "segment", checkStateChecking, &pr, nil)
		env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
		started := env.now.Add(-2 * time.Minute)
		ended := env.now.Add(-time.Minute)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{
			ID: 631, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
			CheckSuiteID: 700, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
		})
		run := lcSuccessfulRun(seg, pr, started, ended)
		env.gh.setWorkflowRuns(seg.Head, run)
		env.gh.setJobs(run.ID, github.Job{ID: 131, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})
		st := env.tickState()
		release := blockCheckTickActor(t, env.actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			done <- stagePollChecks(context.Background(), env.svc, env.arb, env.act, env.actor, st, env.now)
		}()
		actorTestWaitPending(t, env.actor, 2)
		clk.Advance(advance)
		commitAt := env.now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("stagePollChecks: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("stagePollChecks did not finish")
		}
		events := env.events()
		wantTypes := []string{"run_started", "run_finished", "segment_passed"}
		if types := lcEventTypes(events); !slices.Equal(types, wantTypes) {
			t.Fatalf("event types = %v, want %v", types, wantTypes)
		}
		for i, ev := range events {
			if !ev.At.Equal(commitAt) {
				t.Errorf("event %d %s at = %v, want %v", i, ev.Type, ev.At, commitAt)
			}
		}
	})

	t.Run("finalize passed", func(t *testing.T) {
		env := newLCEnv(t, nil)
		clk := newCheckTickClock(env.now)
		env.svc.clock = clk
		env.seedTarget(nil)
		pr := 133
		seg := env.seedSegment("train/main/commit-final-pass", "head-final-pass", "segment", "checking", &pr, nil)
		st := env.tickState()
		release := blockCheckTickActor(t, env.actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			done <- finalizeCheckPassed(context.Background(), env.svc, env.arb, env.actor, env.target, seg, st, checkEvaluation{State: checkStatePassed}, env.now)
		}()
		actorTestWaitPending(t, env.actor, 2)
		clk.Advance(advance)
		commitAt := env.now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("finalizeCheckPassed: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("finalizeCheckPassed did not finish")
		}
		events := env.events()
		if len(events) != 1 || events[0].Type != "segment_passed" || !events[0].At.Equal(commitAt) {
			t.Fatalf("events after finalizeCheckPassed = %+v, want segment_passed at %v", events, commitAt)
		}
	})

	t.Run("finalize failed", func(t *testing.T) {
		env := newLCEnv(t, nil)
		clk := newCheckTickClock(env.now)
		env.svc.clock = clk
		env.svc.external = newEvidenceExternal("change.txt")
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/commit-final-fail", "head-final-fail", "segment", "checking", nil, nil)
		st := env.tickState()
		release := blockCheckTickActor(t, env.actor)
		defer release()
		done := make(chan error, 1)
		go func() {
			done <- finalizeCheckFailed(context.Background(), env.svc, env.arb, env.actor, env.target, seg, st, checkEvaluation{State: checkStateFailed}, nil, env.now)
		}()
		actorTestWaitPending(t, env.actor, 2)
		clk.Advance(advance)
		commitAt := env.now.Add(advance)
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("finalizeCheckFailed: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("finalizeCheckFailed did not finish")
		}
		got := env.segment(seg.ID)
		if got.State != "failed" || got.FailedAt == nil || !got.FailedAt.Equal(commitAt) {
			t.Fatalf("segment after finalizeCheckFailed = %+v, want failed_at %v", got, commitAt)
		}
		events := env.events()
		if len(events) != 1 || events[0].Type != "segment_failed" || !events[0].At.Equal(commitAt) {
			t.Fatalf("events after finalizeCheckFailed = %+v, want segment_failed at %v", events, commitAt)
		}
	})
}
