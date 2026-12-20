package train

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type lockTestManualContext struct {
	context.Context
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func newLockTestManualContext() *lockTestManualContext {
	return &lockTestManualContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *lockTestManualContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *lockTestManualContext) Done() <-chan struct{} { return c.done }

func (c *lockTestManualContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *lockTestManualContext) expire(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	close(c.done)
}

func lockTestWaitForWaiters(t *testing.T, lock *cancelableLock, want int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := lock.waiting(); got == want {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("lock waiters = %d, want %d", got, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCancelableLockExclusivity(t *testing.T) {
	lock := newCancelableLock()
	unlock, ok := lock.tryLock()
	if !ok || unlock == nil {
		t.Fatalf("first tryLock = (unlock %v, ok %v), want success", unlock != nil, ok)
	}
	if !lock.held() {
		t.Fatal("lock held() = false after tryLock, want true")
	}
	if second, ok := lock.tryLock(); ok || second != nil {
		t.Fatal("second tryLock succeeded while the lock was held")
	}

	acquired := make(chan func(), 1)
	errCh := make(chan error, 1)
	go func() {
		next, err := lock.lock(context.Background())
		if err != nil {
			errCh <- err
			return
		}
		acquired <- next
	}()
	lockTestWaitForWaiters(t, lock, 1)
	select {
	case <-acquired:
		t.Fatal("waiting lock acquired while the first holder still held it")
	case err := <-errCh:
		t.Fatalf("waiting lock failed early: %v", err)
	default:
	}

	unlock()
	var next func()
	select {
	case next = <-acquired:
	case err := <-errCh:
		t.Fatalf("waiting lock error = %v, want nil", err)
	case <-time.After(2 * time.Second):
		t.Fatal("waiting lock did not acquire after release")
	}
	if !lock.held() {
		t.Fatal("lock held() = false while the waiter held it")
	}
	if got := lock.waiting(); got != 0 {
		t.Fatalf("lock waiters after acquisition = %d, want 0", got)
	}
	next()
	if lock.held() {
		t.Fatal("lock held() = true after release")
	}

	var nilLock *cancelableLock
	if unlock, ok := nilLock.tryLock(); ok || unlock != nil {
		t.Fatal("nil lock tryLock succeeded")
	}
	if nilLock.waiting() != 0 || nilLock.held() {
		t.Fatal("nil lock reported waiters or held")
	}
}

func TestCancelableLockHonorsContext(t *testing.T) {
	t.Run("free lock with ended context", func(t *testing.T) {
		lock := newCancelableLock()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		unlock, err := lock.lock(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("lock error = %v, want context.Canceled", err)
		}
		if unlock != nil {
			t.Fatal("lock returned unlock for an ended context")
		}
		unlock, err = lock.lock(context.Background())
		if err != nil || unlock == nil {
			t.Fatalf("lock after ended context = (unlock %v, err %v), want success", unlock != nil, err)
		}
		unlock()
	})

	t.Run("waiting context deadline", func(t *testing.T) {
		lock := newCancelableLock()
		held, err := lock.lock(context.Background())
		if err != nil || held == nil {
			t.Fatalf("initial lock = (unlock %v, err %v), want success", held != nil, err)
		}
		ctx := newLockTestManualContext()
		defer ctx.expire(context.DeadlineExceeded)
		errCh := make(chan error, 1)
		go func() {
			unlock, lockErr := lock.lock(ctx)
			if unlock != nil {
				unlock()
			}
			errCh <- lockErr
		}()
		lockTestWaitForWaiters(t, lock, 1)
		ctx.expire(context.DeadlineExceeded)
		select {
		case lockErr := <-errCh:
			if !errors.Is(lockErr, context.DeadlineExceeded) {
				t.Fatalf("waiting lock error = %v, want context.DeadlineExceeded", lockErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiting lock did not return after context deadline")
		}
		if got := lock.waiting(); got != 0 {
			t.Fatalf("lock waiters after cancel = %d, want 0", got)
		}
		held()
		next, err := lock.lock(context.Background())
		if err != nil || next == nil {
			t.Fatalf("lock after release = (unlock %v, err %v), want success", next != nil, err)
		}
		next()
	})
}

func TestWorkLockPerTargetRegistry(t *testing.T) {
	svc := &Service{}
	first := svc.workLock("main")
	second := svc.workLock("main")
	if first == nil || first != second {
		t.Fatal("workLock did not return one stable lock per target")
	}
	other := svc.workLock("integ")
	if other == nil || other == first {
		t.Fatal("workLock reused a lock across targets")
	}
	unlock, ok := first.tryLock()
	if !ok {
		t.Fatal("first target lock tryLock failed")
	}
	otherUnlock, ok := other.tryLock()
	if !ok {
		t.Fatal("second target lock tryLock failed while first target was held")
	}
	otherUnlock()
	unlock()

	var nilService *Service
	if nilService.workLock("main") != nil {
		t.Fatal("nil Service workLock returned a lock")
	}
}

func TestWorkLockActorEntry(t *testing.T) {
	svc := &Service{}
	actor := &targetActor{s: svc, target: "main", repo: svc.repoKey()}
	unlock, ok := actor.tryLockWork()
	if !ok {
		t.Fatal("first tryLockWork failed")
	}
	if second, ok := actor.tryLockWork(); ok || second != nil {
		t.Fatal("second tryLockWork succeeded while the target work lock was held")
	}
	unlock()

	var nilActor *targetActor
	if unlock, err := nilActor.lockWork(context.Background()); unlock != nil || !errors.Is(err, errActorStopped) {
		t.Fatalf("nil actor lockWork = (unlock %v, err %v), want errActorStopped", unlock != nil, err)
	}

	onGoroutine := &targetActor{s: svc, target: "integ", goid: currentGoroutineID()}
	svc.mu.Lock()
	svc.actors = map[string]*targetActor{"integ": onGoroutine}
	svc.mu.Unlock()
	if unlock, err := onGoroutine.lockWork(context.Background()); unlock != nil || !errors.Is(err, errWorkLockOnActor) {
		t.Fatalf("actor goroutine lockWork = (unlock %v, err %v), want errWorkLockOnActor", unlock != nil, err)
	}
	if unlock, ok := onGoroutine.tryLockWork(); ok || unlock != nil {
		t.Fatal("actor goroutine tryLockWork succeeded")
	}

	waitCtx := newLockTestManualContext()
	waiterActor := &targetActor{s: svc, target: "integ"}
	holding, err := svc.workLock("integ").lock(context.Background())
	if err != nil || holding == nil {
		t.Fatalf("seeding held work lock failed: %v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		unlock, err := waiterActor.lockWork(waitCtx)
		if unlock != nil {
			unlock()
		}
		errCh <- err
	}()
	lockTestWaitForWaiters(t, svc.workLock("integ"), 1)
	waitCtx.expire(context.Canceled)
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled lockWork error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled lockWork did not return")
	}
	holding()
	lockTestWaitForWaiters(t, svc.workLock("integ"), 0)
}
