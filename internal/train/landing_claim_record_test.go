package train

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type landingClaimOutcome struct {
	claim *landingClaim
	err   error
}

func landingBlockActorTask(t *testing.T, actor *targetActor) func() {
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

func landingStartClaim(actor *targetActor) <-chan landingClaimOutcome {
	done := make(chan landingClaimOutcome, 1)
	go func() {
		unlock, err := actor.lockWork(context.Background())
		if err != nil {
			done <- landingClaimOutcome{err: err}
			return
		}
		defer unlock()
		claim, err := actor.claimLanding(context.Background(), &tickState{})
		done <- landingClaimOutcome{claim: claim, err: err}
	}()
	return done
}

func landingEventCounts(events []Event) map[string]int {
	counts := map[string]int{}
	for _, event := range events {
		counts[event.Type]++
	}
	return counts
}

// TestClaimLandingChecksConditionsInTransaction checks queued cancel and pause commits run before a claim and make it skip.
func TestClaimLandingChecksConditionsInTransaction(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		release := landingBlockActorTask(t, actor)

		cancelDone := make(chan error, 1)
		go func() {
			_, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
			cancelDone <- err
		}()
		actorTestWaitPending(t, actor, 2)
		claimDone := landingStartClaim(actor)
		actorTestWaitPending(t, actor, 3)
		release()

		if err := <-cancelDone; err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		result := <-claimDone
		if result.err != nil || result.claim != nil {
			t.Fatalf("claimLanding = (%+v, %v), want nil, nil", result.claim, result.err)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 0 {
			t.Errorf("land actions = %+v, want none", lands)
		}
	})

	t.Run("pause", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		release := landingBlockActorTask(t, actor)

		pauseDone := make(chan error, 1)
		go func() {
			_, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
			pauseDone <- err
		}()
		actorTestWaitPending(t, actor, 2)
		claimDone := landingStartClaim(actor)
		actorTestWaitPending(t, actor, 3)
		release()

		if err := <-pauseDone; err != nil {
			t.Fatalf("Pause: %v", err)
		}
		result := <-claimDone
		if result.err != nil || result.claim != nil {
			t.Fatalf("claimLanding = (%+v, %v), want nil, nil", result.claim, result.err)
		}
		if !env.loadTarget("main").Paused {
			t.Error("target is not paused after Pause returned")
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 0 {
			t.Errorf("land actions = %+v, want none", lands)
		}
	})
}

// TestClaimLandingSamplesUnknownAtInTransaction checks a queued claim samples the clock when its transaction runs.
func TestClaimLandingSamplesUnknownAtInTransaction(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	actor := env.ensureActor("main")
	release := landingBlockActorTask(t, actor)

	claimDone := landingStartClaim(actor)
	actorTestWaitPending(t, actor, 2)
	const advance = 7 * time.Second
	env.clk.Advance(advance)
	release()

	result := <-claimDone
	if result.err != nil || result.claim == nil {
		t.Fatalf("claimLanding = (%+v, %v), want claim", result.claim, result.err)
	}
	if result.claim.PrevUnknownAt != nil {
		t.Errorf("PrevUnknownAt = %v, want nil", result.claim.PrevUnknownAt)
	}
	wantAt := tickTestBase.Add(advance)
	row := env.loadAction(result.claim.ActionID)
	if row.Status != string(actionPending) {
		t.Fatalf("action status = %q, want pending", row.Status)
	}
	res := decodeActionResult(row.Result)
	if res.UnknownAt == nil || !res.UnknownAt.Equal(wantAt) {
		t.Errorf("unknown_at = %v, want %v", res.UnknownAt, wantAt)
	}
	if !row.Created.Equal(wantAt) {
		t.Errorf("action created = %v, want %v", row.Created, wantAt)
	}
	if result.claim.SegmentID != seg.ID || result.claim.Base != seg.Base || result.claim.Head != seg.Head {
		t.Errorf("claim = %+v, want segment %d base %s head %s", result.claim, seg.ID, seg.Base, seg.Head)
	}
}

// TestRecordLandingRows checks landing success rows, previous-unknown success and the no-write unknown path.
func TestRecordLandingRows(t *testing.T) {
	t.Run("success records landed", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, _ := landingClaimFresh(t, env, nil)
		if err := landingRecordWithLock(t, actor, claim, nil); err != nil {
			t.Fatalf("recordLanding success: %v", err)
		}
		if got := env.loadSegment(claim.SegmentID); got.State != "landed" || got.Ended == nil {
			t.Errorf("segment = state %q ended %v, want landed", got.State, got.Ended)
		}
		if target := env.loadTarget("main"); target.TargetHead != "head-1" || target.LastLandedHead != "head-1" {
			t.Errorf("target = %+v, want head-1", target)
		}
		if row := env.loadAction(claim.ActionID); row.Status != string(actionDone) {
			t.Errorf("intent status = %q, want done", row.Status)
		}
		if counts := landingEventCounts(env.events("main")); counts["segment_landed"] != 1 || counts["segment_voided"] != 0 || counts["target_changed_externally"] != 0 {
			t.Errorf("event counts = %v, want one segment_landed", counts)
		}
	})

	t.Run("success after previous unknown", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		oldUnknown := tickTestBase.Add(-20 * time.Second)
		landingSeedPendingLandAction(t, env, seg, "main", tickTestBase.Add(-time.Minute), &actionResult{UnknownAt: &oldUnknown})
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil || claim.PrevUnknownAt == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim with PrevUnknownAt", claim, err)
		}
		if err := landingRecordWithLock(t, actor, *claim, nil); err != nil {
			t.Fatalf("recordLanding success: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" {
			t.Errorf("segment state = %q, want landed", got.State)
		}
		if row := env.loadAction(claim.ActionID); row.Status != string(actionDone) {
			t.Errorf("intent status = %q, want done", row.Status)
		}
		if target := env.loadTarget("main"); target.TargetHead != "head-1" || target.LastLandedHead != "head-1" {
			t.Errorf("target = %+v, want head-1", target)
		}
		if counts := landingEventCounts(env.events("main")); counts["segment_landed"] != 1 || counts["segment_voided"] != 0 || counts["target_changed_externally"] != 0 {
			t.Errorf("event counts = %v, want one segment_landed", counts)
		}
	})

	t.Run("unknown result does not commit", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, _ := landingClaimFresh(t, env, nil)
		var writes atomic.Int32
		const callback = "test:count_landing_unknown_writes"
		recordWrite := func(*gorm.DB) { writes.Add(1) }
		_ = env.db.Callback().Query().Before("gorm:query").Register(callback, recordWrite)
		_ = env.db.Callback().Create().Before("gorm:create").Register(callback, recordWrite)
		_ = env.db.Callback().Update().Before("gorm:update").Register(callback, recordWrite)
		_ = env.db.Callback().Delete().Before("gorm:delete").Register(callback, recordWrite)
		removeCallbacks := func() {
			env.db.Callback().Query().Remove(callback)
			env.db.Callback().Create().Remove(callback)
			env.db.Callback().Update().Remove(callback)
			env.db.Callback().Delete().Remove(callback)
		}
		t.Cleanup(removeCallbacks)
		env.clk.Advance(10 * time.Second)
		pushErr := &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		if err := landingRecordWithLock(t, actor, claim, pushErr); err != nil {
			t.Fatalf("recordLanding unknown: %v", err)
		}
		if writes.Load() != 0 {
			t.Errorf("database writes during unknown result = %d, want 0", writes.Load())
		}
		removeCallbacks()
		row := env.loadAction(claim.ActionID)
		if row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("intent = status %q finished %v, want pending", row.Status, row.Finished)
		}
		if res := decodeActionResult(row.Result); res.UnknownAt == nil || !res.UnknownAt.Equal(tickTestBase) {
			t.Errorf("unknown_at = %v, want claim time %v", res.UnknownAt, tickTestBase)
		}
		if got := env.loadSegment(claim.SegmentID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = state %q ended %v, want passed", got.State, got.Ended)
		}
		if counts := landingEventCounts(env.events("main")); counts["segment_landed"] != 0 || counts["segment_voided"] != 0 || counts["target_changed_externally"] != 0 {
			t.Errorf("event counts = %v, want none", counts)
		}
	})
}

// TestRecordLandingDeterminateFailureReturnsError checks a determinate push failure returns a non-canceled error and fails the intent.
func TestRecordLandingDeterminateFailureReturnsError(t *testing.T) {
	env := newTickTestEnv(t)
	actor, claim, _ := landingClaimFresh(t, env, nil)
	err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.Auth, Status: 403, Message: "Forbidden"})
	if err == nil {
		t.Fatal("recordLanding auth failure = nil, want error")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("recordLanding auth failure = %v, want non-canceled error", err)
	}
	if row := env.loadAction(claim.ActionID); row.Status != string(actionFailed) {
		t.Errorf("intent status = %q, want failed", row.Status)
	}
}
