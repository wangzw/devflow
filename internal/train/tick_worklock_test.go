package train

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestWorkLockRefusedOnActorGoroutine checks actor tasks cannot take the
// target work lock and still run later tasks.
func TestWorkLockRefusedOnActorGoroutine(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-main")
	actor := env.ensureActor("main")

	done := make(chan error, 1)
	go func() {
		done <- actor.run(context.Background(), func() error {
			if unlock, err := actor.lockWork(context.Background()); !errors.Is(err, errWorkLockOnActor) || unlock != nil {
				return fmt.Errorf("lockWork = (unlock %v, err %w), want errWorkLockOnActor", unlock != nil, err)
			}
			if unlock, ok := actor.tryLockWork(); ok || unlock != nil {
				return errors.New("tryLockWork succeeded on actor goroutine")
			}
			if ok, err := actor.tryTick(context.Background()); ok || !errors.Is(err, errWorkLockOnActor) {
				return fmt.Errorf("tryTick = (%v, %w), want (false, errWorkLockOnActor)", ok, err)
			}
			if err := actor.runTick(context.Background()); !errors.Is(err, errWorkLockOnActor) {
				return fmt.Errorf("runTick = %w, want errWorkLockOnActor", err)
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
		t.Fatal("work lock calls on actor goroutine did not return")
	}

	next := make(chan error, 1)
	go func() {
		next <- actor.run(context.Background(), func() error { return nil })
	}()
	select {
	case err := <-next:
		if err != nil {
			t.Fatalf("later actor task: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("actor did not process a later task")
	}
	if unlock, ok := actor.tryLockWork(); !ok {
		t.Fatal("work lock unexpectedly held after refused actor calls")
	} else {
		unlock()
	}
}

// TestWorkLockRefusedFromRetiringActorToNewActor checks an old actor task
// cannot take the work lock of a newly created actor for the same target.
func TestWorkLockRefusedFromRetiringActorToNewActor(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
	oldActor := env.ensureActor("main")
	gate := make(chan struct{})
	var gateOnce sync.Once
	releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
	t.Cleanup(releaseGate)
	started := make(chan struct{})
	var newActor *targetActor
	oldResult := make(chan error, 1)
	go func() {
		oldResult <- oldActor.run(context.Background(), func() error {
			close(started)
			<-gate
			if newActor == nil {
				return errors.New("new actor was not created")
			}
			if unlock, err := newActor.lockWork(context.Background()); !errors.Is(err, errWorkLockOnActor) || unlock != nil {
				return fmt.Errorf("lockWork on new actor = (unlock %v, err %w), want errWorkLockOnActor", unlock != nil, err)
			}
			if err := newActor.runTick(context.Background()); !errors.Is(err, errWorkLockOnActor) {
				return fmt.Errorf("runTick on new actor = %w, want errWorkLockOnActor", err)
			}
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(tickTestTimeout):
		t.Fatal("old actor task did not start")
	}
	env.svc.retireActor(oldActor)
	newActor = env.ensureActor("main")
	releaseGate()
	select {
	case err := <-oldResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("old actor task did not finish")
	}
}

// TestRunTickWaitingLockBlocksWaitIdleUntilActorStops checks a waiting round
// keeps WaitIdle waiting and fails once its actor is stopped.
func TestRunTickWaitingLockBlocksWaitIdleUntilActorStops(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-main")
	actor := env.ensureActor("main")
	unlock, ok := env.svc.workLock("main").tryLock()
	if !ok {
		t.Fatal("could not take work lock")
	}
	var unlockOnce sync.Once
	releaseLock := func() { unlockOnce.Do(unlock) }
	t.Cleanup(releaseLock)

	roundDone := make(chan error, 1)
	go func() { roundDone <- actor.runTick(context.Background()) }()
	tickTestWaitWaiter(t, env.svc, "main")

	env.svc.retireActor(actor)
	select {
	case <-actor.done:
	case <-time.After(tickTestTimeout):
		t.Fatal("retired actor did not exit")
	}

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err := env.svc.WaitIdle(waitCtx)
	cancelWait()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitIdle with waiting round error = %v, want deadline exceeded", err)
	}

	releaseLock()
	select {
	case err := <-roundDone:
		if !errors.Is(err, errActorStopped) {
			t.Fatalf("runTick after actor retirement error = %v, want errActorStopped", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("waiting runTick did not return after unlock")
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle after unlock: %v", err)
	}
}

// TestRunTickWaitingLockCancelDoesNotRunOnRelease checks canceling a waiting
// runTick returns its context error and runs no tick once the lock is released.
func TestRunTickWaitingLockCancelDoesNotRunOnRelease(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-main")
	actor := env.ensureActor("main")

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "main" {
			return "", nil, false
		}
		enteredOnce.Do(func() { close(entered) })
		<-release
		return "head-main", nil, true
	})

	firstDone := make(chan error, 1)
	go func() { firstDone <- actor.runTick(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("first tick did not start")
	}

	waitCtx, cancelWait := context.WithCancel(context.Background())
	secondDone := make(chan error, 1)
	go func() { secondDone <- actor.runTick(waitCtx) }()
	tickTestWaitWaiter(t, env.svc, "main")
	cancelWait()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting runTick error = %v, want context canceled", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("waiting runTick did not return after cancel")
	}

	unblock()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first runTick: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("first runTick did not finish")
	}
	if calls := env.gh.branchHeadCount(); calls != 1 {
		t.Fatalf("BranchHead calls after canceled waiting round = %d, want 1", calls)
	}
	if err := actor.runTick(context.Background()); err != nil {
		t.Fatalf("later runTick: %v", err)
	}
	if calls := env.gh.branchHeadCount(); calls != 2 {
		t.Fatalf("BranchHead calls after later round = %d, want 2", calls)
	}
}
